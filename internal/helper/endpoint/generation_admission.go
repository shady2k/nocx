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
	// ErrGenerationChanged means the rollback no longer names the selected owner.
	ErrGenerationChanged = errors.New("endpoint: selected helper changed before rollback")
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
		return bind()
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
	state.Current = candidate
	state.Rollback = nil
	return a.publish(ctx, state)
}

func (s generationState) accepts(candidate GenerationSelection) error {
	if s.previousIndex(candidate.Generation) >= 0 {
		return ErrSupersededGeneration
	}
	previous := s.Current
	oldTime, oldErr := time.Parse(time.RFC3339, previous.Release.BuiltAt)
	newTime, newErr := time.Parse(time.RFC3339, candidate.Release.BuiltAt)
	if oldErr == nil && newErr == nil && newTime.Before(oldTime) {
		return ErrSupersededGeneration
	}
	sameRelease := oldErr == nil && previous.Release.Commit != "" && previous.Release == candidate.Release
	if sameRelease && (previous.SSH || !candidate.SSH) {
		return ErrPreferredGeneration
	}
	if previous.SSH && !candidate.SSH {
		return ErrSSHGenerationRequired
	}
	return nil
}

// Restore is called by the updater after verifying its bundle exchange. The
// readiness check must verify the restored endpoint and must not call Activate:
// the selection remains exclusively locked until the check and write finish.
func (a *GenerationAdmission) Restore(ctx context.Context, transition GenerationRollback, verifyReady func(context.Context, GenerationSelection) error) error {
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
		// A previous write may have renamed the record but failed to sync
		// the directory. Confirm the same state durably before journal cleanup.
		return a.state.Write(activatedGenerations, state)
	}
	if state.Current.Generation != transition.Expected {
		return ErrGenerationChanged
	}
	index := state.previousIndex(transition.Restored)
	if index < 0 {
		return errors.New("endpoint: restored helper was never selected on this account")
	}
	restored := state.Previous[index]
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
