//go:build linux || darwin

package endpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/fsatomic"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/version"
)

const activatedGenerations = "activated-generations"

var (
	// ErrSupersededGeneration means an ordinary start cannot reselect a former owner.
	ErrSupersededGeneration = errors.New("endpoint: helper generation has been superseded")
	// ErrPreferredGeneration means another variant of this release owns new sessions.
	ErrPreferredGeneration = errors.New("endpoint: preferred helper variant already owns new sessions")
	// ErrSSHGenerationRequired means the account needs a helper with the SSH client.
	ErrSSHGenerationRequired = errors.New("endpoint: waiting for a helper generation that can open SSH sessions")
	// ErrGenerationChanged means the operation no longer names the selected owner.
	ErrGenerationChanged = errors.New("endpoint: selected helper generation changed")
)

// GenerationSelection separates provenance supplied by the installer from the
// executable identity proven by the endpoint. SSH is a fact of the daemon build.
type GenerationSelection struct {
	Generation proto.GenerationID    `json:"generation"`
	Release    version.BuildIdentity `json:"release"`
	SSH        bool                  `json:"ssh"`
}

// GenerationRollback identifies the exact selection exchanged by the updater.
// Transaction is the durable identity of the verified update journal.
type GenerationRollback struct {
	Transaction string             `json:"transaction"`
	Expected    proto.GenerationID `json:"expected"`
	Restored    proto.GenerationID `json:"restored"`
	// The release pair distinguishes rollbacks that can reuse identical
	// helper bytes, including when the restored bundle had no prior owner.
	ExpectedRelease version.BuildIdentity `json:"expectedRelease,omitzero"`
	RestoredRelease version.BuildIdentity `json:"restoredRelease,omitzero"`
}

type generationState struct {
	Current  GenerationSelection   `json:"current"`
	Previous []GenerationSelection `json:"previous,omitempty"`
	Rollback *GenerationRollback   `json:"rollback,omitempty"`
}

// GenerationAdmission coordinates session creation for one host account.
// Sessions and live processes remain in the daemon that owns them.
type GenerationAdmission struct {
	dir      string
	lockPath string
	state    storage.DocumentStore
}

func OpenGenerationAdmission(dir string) (*GenerationAdmission, error) {
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	lockDir, err := deploy.GenerationLockDir(dir)
	if err != nil {
		return nil, err
	}
	return &GenerationAdmission{
		dir:      dir,
		lockPath: filepath.Join(lockDir, "active.lock"),
		state:    storage.NewDocumentStore(lockDir),
	}, nil
}

// Current reads the selected endpoint under the same lock used for publication.
// Selection survives daemon exit. The caller may start that exact artifact.
func (a *GenerationAdmission) Current(ctx context.Context) (GenerationSelection, error) {
	lock, err := a.lock(ctx, unix.LOCK_SH)
	if err != nil {
		return GenerationSelection{}, err
	}
	defer func() { _ = lock.Close() }()
	state, err := a.read()
	if err != nil {
		return GenerationSelection{}, err
	}
	if state.Current.Generation == "" {
		return GenerationSelection{}, ErrNoEndpoint
	}
	return state.Current, nil
}

// ResolveSpawn chooses the installed candidate if it may publish, or the
// selected owner if it may not. The daemon still checks admission at spawn.
func (a *GenerationAdmission) ResolveSpawn(ctx context.Context, candidate GenerationSelection) (GenerationSelection, error) {
	lock, err := a.lock(ctx, unix.LOCK_SH)
	if err != nil {
		return GenerationSelection{}, err
	}
	defer func() { _ = lock.Close() }()
	state, err := a.read()
	if err != nil {
		return GenerationSelection{}, err
	}
	if state.Current.Generation == candidate.Generation {
		if state.canRefresh(candidate.Release) {
			state.Current.Release = candidate.Release
		}
		return state.Current, nil
	}
	if err := state.accepts(candidate); err != nil {
		if state.Current.Generation == "" {
			return GenerationSelection{}, err
		}
		return state.Current, nil
	}
	return candidate, nil
}

// Activate binds the ready daemon's endpoint, then selects that endpoint. A
// failed bind leaves the previous selection intact.
func (a *GenerationAdmission) Activate(ctx context.Context, candidate GenerationSelection, bind func() error) error {
	if _, err := Path(a.dir, candidate.Generation); err != nil {
		return err
	}
	lock, err := a.lock(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	state, err := a.read()
	if err != nil {
		return err
	}
	previous := state.Current
	if previous.Generation == candidate.Generation {
		if err := bind(); err != nil {
			return err
		}
		return a.refreshRelease(ctx, state, candidate.Release)
	}
	if err := state.accepts(candidate); err != nil {
		return err
	}
	if err := bind(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if previous.Generation != "" {
		state.Previous = append(state.Previous, previous)
	}
	if index := state.reusablePrevious(candidate.Generation, candidate.Release); index >= 0 {
		state.Previous = slices.Delete(state.Previous, index, index+1)
	} else if state.Rollback == nil || state.Rollback.Restored != "" ||
		!state.Rollback.RestoredRelease.Equal(candidate.Release) || previous.Generation != "" {
		state.Rollback = nil
	}
	state.Current = candidate
	return a.publish(ctx, state)
}

// RefreshRelease records a newer release after the caller authenticated the
// already serving endpoint. The helper process and its sessions stay in place.
func (a *GenerationAdmission) RefreshRelease(ctx context.Context, generation proto.GenerationID, release version.BuildIdentity) error {
	if release == (version.BuildIdentity{}) {
		return nil
	}
	current, err := a.Current(ctx)
	if err != nil && !errors.Is(err, ErrNoEndpoint) {
		return err
	}
	if current.Generation != "" && current.Generation != generation {
		return ErrGenerationChanged
	}
	if current.Generation != "" && !newerRelease(release, current.Release) {
		return nil
	}
	lock, err := a.lock(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	state, err := a.read()
	if err != nil {
		return err
	}
	if index := state.reusablePrevious(generation, release); index >= 0 {
		// The caller authenticated the serving endpoint before asking to
		// reuse it. Its bytes are also the restored bundle's installed bytes.
		state.Current = state.Previous[index]
		state.Current.Release = release
		state.Previous = slices.Delete(state.Previous, index, index+1)
		return a.publish(ctx, state)
	}
	if state.Current.Generation != generation {
		return ErrGenerationChanged
	}
	return a.refreshRelease(ctx, state, release)
}

func (a *GenerationAdmission) refreshRelease(ctx context.Context, state generationState, release version.BuildIdentity) error {
	if !state.canRefresh(release) {
		return nil
	}
	state.Current.Release = release
	state.Rollback = nil
	return a.publish(ctx, state)
}

func newerRelease(candidate, current version.BuildIdentity) bool {
	next, nextErr := time.Parse(time.RFC3339, candidate.BuiltAt)
	last, lastErr := time.Parse(time.RFC3339, current.BuiltAt)
	return candidate.Commit != "" && nextErr == nil && (lastErr != nil || next.After(last))
}

func (s generationState) accepts(candidate GenerationSelection) error {
	if s.reusablePrevious(candidate.Generation, candidate.Release) >= 0 {
		return nil
	}
	if s.previousIndex(candidate.Generation) >= 0 {
		return ErrSupersededGeneration
	}
	previous := s.Current
	oldTime, oldErr := time.Parse(time.RFC3339, previous.Release.BuiltAt)
	newTime, newErr := time.Parse(time.RFC3339, candidate.Release.BuiltAt)
	if oldErr == nil && newErr == nil && newTime.Before(oldTime) {
		return ErrSupersededGeneration
	}
	sameRelease := oldErr == nil && previous.Release.Commit != "" && previous.Release.Equal(candidate.Release)
	if sameRelease && (previous.SSH || !candidate.SSH) {
		return ErrPreferredGeneration
	}
	if previous.SSH && !candidate.SSH {
		return ErrSSHGenerationRequired
	}
	return nil
}

// BindForRollback prepares a previously selected endpoint without changing
// admission. Call it before Restore, which verifies readiness under the lock.
// The current generation is also eligible so journal recovery can restart
// the endpoint after an already published rollback.
func (a *GenerationAdmission) BindForRollback(ctx context.Context, candidate GenerationSelection, bind func() error) error {
	lock, err := a.lock(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	state, err := a.read()
	if err != nil {
		return err
	}
	if state.Current.Generation != candidate.Generation && state.previousIndex(candidate.Generation) < 0 {
		return ErrGenerationChanged
	}
	return bind()
}

// Restore is called by the updater after verifying its bundle exchange. The
// readiness check must verify the restored endpoint and must not call Activate:
// the selection remains exclusively locked until the check and write finish.
func (a *GenerationAdmission) Restore(ctx context.Context, transition GenerationRollback, verifyReady func(context.Context, GenerationSelection) error) error {
	return a.RestoreBuilds(ctx, transition, version.BuildIdentity{}, version.BuildIdentity{}, verifyReady)
}

// RestoreBuilds also checks the two exact release identities from the journal
// under the admission lock, even when an endpoint's bytes were reused.
func (a *GenerationAdmission) RestoreBuilds(ctx context.Context, transition GenerationRollback, expected, restoredBuild version.BuildIdentity, verifyReady func(context.Context, GenerationSelection) error) error {
	if transition.Transaction == "" || transition.Expected == "" || transition.Restored == "" ||
		transition.Expected == transition.Restored || verifyReady == nil {
		return errors.New("endpoint: incomplete rollback selection")
	}
	lock, err := a.lock(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	state, err := a.read()
	if err != nil {
		return err
	}
	if state.Rollback != nil && *state.Rollback == transition && state.Current.Generation == transition.Restored {
		if restoredBuild != (version.BuildIdentity{}) && !state.Current.Release.Equal(restoredBuild) {
			return ErrGenerationChanged
		}
		if readyErr := verifyReady(ctx, state.Current); readyErr != nil {
			return readyErr
		}
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		// A previous write may have renamed the record but failed to sync
		// the directory. Confirm the same state durably before journal cleanup.
		return a.state.Write(activatedGenerations, state)
	}
	if state.Current.Generation != transition.Expected || (expected != (version.BuildIdentity{}) && !state.Current.Release.Equal(expected)) {
		return ErrGenerationChanged
	}
	index := state.previousIndex(transition.Restored)
	if index < 0 {
		return errors.New("endpoint: restored helper was never selected on this account")
	}
	restored := state.Previous[index]
	if restoredBuild != (version.BuildIdentity{}) && !restored.Release.Equal(restoredBuild) {
		return ErrGenerationChanged
	}
	if state.Current.SSH && !restored.SSH {
		return ErrSSHGenerationRequired
	}
	if readyErr := verifyReady(ctx, restored); readyErr != nil {
		return readyErr
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	state.Previous[index] = state.Current
	state.Current = restored
	state.Rollback = &transition
	return a.state.Write(activatedGenerations, state)
}

// RestoreTarget finds the previous owner by release. A digest recorded before
// the bundle exchange also identifies releases sharing the current executable.
// An empty result means the updater had no recorded owner to put back.
func (a *GenerationAdmission) RestoreTarget(ctx context.Context, current GenerationSelection, release version.BuildIdentity, recorded proto.GenerationID) (proto.GenerationID, error) {
	lock, err := a.lock(ctx, unix.LOCK_SH)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Close() }()
	state, err := a.read()
	if err != nil {
		return "", err
	}
	if state.Current != current {
		return "", ErrGenerationChanged
	}
	if recorded == current.Generation {
		return recorded, nil
	}
	for _, previous := range state.Previous {
		if previous.Release.Equal(release) && (previous.Generation == recorded ||
			(recorded == "" && release != (version.BuildIdentity{}))) {
			return previous.Generation, nil
		}
	}
	if recorded == "" {
		return "", nil
	}
	return "", ErrGenerationChanged
}

// RestoreUnselected withdraws the failed release after the verified bundle
// exchange when the restored bundle had no selected endpoint to confirm.
func (a *GenerationAdmission) RestoreUnselected(ctx context.Context, transaction string, generation proto.GenerationID, expected, restored version.BuildIdentity) error {
	if transaction == "" || generation == "" || expected == (version.BuildIdentity{}) {
		return errors.New("endpoint: incomplete rollback selection")
	}
	lock, err := a.lock(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	state, err := a.read()
	if err != nil {
		return err
	}
	if receipt := state.Rollback; receipt != nil && receipt.Restored == "" &&
		receipt.Transaction == transaction && receipt.Expected == generation &&
		receipt.ExpectedRelease.Equal(expected) && receipt.RestoredRelease.Equal(restored) &&
		(state.Current.Generation == "" || state.Current.Release.Equal(restored)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return a.state.Write(activatedGenerations, state)
	}
	if state.Current.Generation != generation || !state.Current.Release.Equal(expected) {
		return ErrGenerationChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state.Rollback = &GenerationRollback{
		Transaction: transaction, Expected: generation, ExpectedRelease: expected, RestoredRelease: restored,
	}
	state.Previous = append(state.Previous, state.Current)
	state.Current = GenerationSelection{}
	return a.state.Write(activatedGenerations, state)
}

// ConfirmSameOwner covers a rollback whose target is already selected or
// uses the same executable. Check readiness without changing the process.
func (a *GenerationAdmission) ConfirmSameOwner(ctx context.Context, transaction string, generation proto.GenerationID, expected, restored version.BuildIdentity, verifyReady func(context.Context, GenerationSelection) error) error {
	lock, err := a.lock(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	state, err := a.read()
	if err != nil {
		return err
	}
	if state.Current.Generation != generation {
		return ErrGenerationChanged
	}
	if generation == "" {
		return nil
	}
	if !state.Current.Release.Equal(expected) && !state.Current.Release.Equal(restored) {
		return ErrGenerationChanged
	}
	receipt := GenerationRollback{
		Transaction: transaction, Expected: generation, Restored: generation,
		ExpectedRelease: expected, RestoredRelease: restored,
	}
	if !expected.Equal(restored) && state.Current.Release.Equal(restored) {
		prior := state.Rollback
		if prior == nil || prior.Transaction != transaction || prior.Expected != generation || prior.Restored != generation {
			return ErrGenerationChanged
		}
	}
	if err := verifyReady(ctx, state.Current); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !expected.Equal(restored) {
		state.Rollback = &receipt
	}
	state.Current.Release = restored
	return a.state.Write(activatedGenerations, state)
}

func (s generationState) reusablePrevious(generation proto.GenerationID, release version.BuildIdentity) int {
	receipt := s.Rollback
	if s.Current.Generation == "" && receipt != nil && receipt.Restored == "" && receipt.Expected == generation &&
		release != (version.BuildIdentity{}) && receipt.RestoredRelease.Equal(release) {
		return s.previousIndex(generation)
	}
	return -1
}

func (s generationState) canRefresh(release version.BuildIdentity) bool {
	return (s.Rollback == nil || !s.Rollback.ExpectedRelease.Equal(release)) &&
		newerRelease(release, s.Current.Release)
}

func (s generationState) previousIndex(generation proto.GenerationID) int {
	return slices.IndexFunc(s.Previous, func(entry GenerationSelection) bool {
		return entry.Generation == generation
	})
}

func (a *GenerationAdmission) read() (generationState, error) {
	var state generationState
	_, err := a.state.Read(activatedGenerations, &state)
	return state, err
}

func (a *GenerationAdmission) publish(ctx context.Context, state generationState) error {
	err := a.state.Write(activatedGenerations, state)
	if errors.Is(err, storage.ErrPublicationUncertain) {
		// The rename committed the selection. Serve it even when persistence
		// across a machine crash is uncertain.
		log.From(ctx).Warn("helper generation published with uncertain durability", "error", err)
		return nil
	}
	return err
}

// Reserve returns nil without an error when the generation is no longer
// current. A successful caller holds the shared lock until the spawn fails
// or registers its session, so publication cannot overtake that interval.
func (a *GenerationAdmission) Reserve(ctx context.Context, generation proto.GenerationID) (release func(), err error) {
	lock, err := a.lock(ctx, unix.LOCK_SH)
	if err != nil {
		return nil, err
	}
	state, err := a.read()
	if err != nil || state.Current.Generation != generation || generation == "" {
		_ = lock.Close()
		return nil, err
	}
	return func() { _ = lock.Close() }, nil
}

func (a *GenerationAdmission) lock(ctx context.Context, kind int) (*os.File, error) {
	for ctx.Err() == nil {
		lock, err := fsatomic.OpenFlock(a.lockPath, kind|unix.LOCK_NB)
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return lock, err
		}
		// flock does not take a context. Only contend while the request or
		// startup is live, including when an old SSH spawn is still opening.
		select {
		case <-ctx.Done():
		case <-time.After(startRetry):
		}
	}
	return nil, ctx.Err()
}
