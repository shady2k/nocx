package deploy_test

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/helper/deploy"
)

const (
	pruneHome = "/home/u"
	pruneRoot = pruneHome + "/.nocx/helper"
)

func TestExplicitPruneKeepsBothKindsOfHeldGeneration(t *testing.T) {
	files := newFakeFS()
	keep := "51-linux-amd64-" + strings.Repeat("a", 64)
	registered := path.Join(pruneRoot, "48-linux-amd64-"+strings.Repeat("b", 64))
	kernel := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("c", 64))
	legacy := path.Join(pruneRoot, "48-linux-amd64-"+strings.Repeat("d", 64))
	for _, dir := range []string{path.Join(pruneRoot, keep), registered, kernel, legacy} {
		files.mkdirAll(dir)
	}
	var confirmed []string
	mode := &deploy.Retirement{
		Held: func(dir string) bool { return dir == registered },
		RenameHeld: func(_ context.Context, dir, _ string) (bool, error) {
			if dir != kernel {
				t.Errorf("kernel hold checked for %s", dir)
			}
			return false, nil
		},
	}
	result, err := deploy.Prune(t.Context(), files, pruneHome, keep, mode, func(dir string) error {
		confirmed = append(confirmed, dir)
		return nil
	})
	if err != nil || result.Removed != 1 || result.Busy != 2 {
		t.Fatalf("prune = %+v, %v", result, err)
	}
	if len(confirmed) != 1 || confirmed[0] != legacy || !errors.Is(files.exists(legacy), fs.ErrNotExist) {
		t.Fatalf("legacy retirement = %v, legacy path status %v", confirmed, files.exists(legacy))
	}
	for _, dir := range []string{path.Join(pruneRoot, keep), registered, kernel} {
		if err := files.exists(dir); err != nil {
			t.Errorf("prune removed %s: %v", dir, err)
		}
	}
}

func TestPruneRecoversRetirementAfterConfirmationFailure(t *testing.T) {
	files := newFakeFS()
	legacy := path.Join(pruneRoot, "48-linux-amd64-"+strings.Repeat("b", 64))
	files.mkdirAll(legacy)
	mode := &deploy.Retirement{Held: func(string) bool { return false }}
	files.failNext("rename", fs.ErrPermission)
	confirm := func(string) error {
		t.Error("an unsuccessful rename reached the store")
		return nil
	}
	if _, err := deploy.Prune(t.Context(), files, pruneHome, "", mode, confirm); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("rename failure = %v", err)
	}
	if _, err := deploy.Prune(t.Context(), files, pruneHome, "", mode, func(string) error {
		return fs.ErrPermission
	}); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("store failure = %v", err)
	}
	entries, err := files.ReadDir(pruneRoot)
	if err != nil || len(entries) != 1 || !deploy.IsRetiredGenerationDir(path.Join(pruneRoot, entries[0].Name())) {
		t.Fatalf("after store failure, want only one tombstone: %v, %v", entries, err)
	}
	if _, sweepErr := deploy.Prune(t.Context(), files, pruneHome, "", nil, func(dir string) error {
		if dir != legacy {
			t.Errorf("confirmed %q after restart, want %q", dir, legacy)
		}
		return nil
	}); sweepErr != nil {
		t.Fatal(sweepErr)
	}
	entries, err = files.ReadDir(pruneRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("after recovery, want no directory: %v, %v", entries, err)
	}
}

type lostRenameReply struct{ deploy.RemoteFS }

func (f lostRenameReply) Rename(src, dst string) error {
	if err := f.RemoteFS.Rename(src, dst); err != nil {
		return err
	}
	return context.Canceled
}

func TestPruneRecoversAnUnacknowledgedRemoteRename(t *testing.T) {
	files := newFakeFS()
	legacy := path.Join(pruneRoot, "47-linux-amd64-"+strings.Repeat("e", 64))
	files.mkdirAll(legacy)
	mode := &deploy.Retirement{Held: func(string) bool { return false }}
	if _, err := deploy.Prune(t.Context(), lostRenameReply{files}, pruneHome, "", mode, func(string) error {
		t.Error("a lost reply cannot update the store")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("prune after carrier loss: %v", err)
	}
	if err := files.exists(legacy); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("original install still exists after rename: %v", err)
	}
	var confirmed string
	if _, err := deploy.Prune(t.Context(), files, pruneHome, "", nil, func(dir string) error {
		confirmed = dir
		return nil
	}); err != nil || confirmed != legacy {
		t.Fatalf("recover the lost rename: confirmed=%q, err=%v", confirmed, err)
	}
}

// A daemon's kernel hold is what makes an uninstall safe: the generation it
// executes from cannot be deleted, so the whole removal refuses instead. This
// is the case a local session inventory cannot answer — the daemon may belong
// to another coordinator sharing this home (nocx-1lj00).
func TestUninstallRefusesAGenerationADaemonExecutes(t *testing.T) {
	files := newFakeFS()
	held := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("a", 64))
	files.mkdirAll(held)
	files.touch(path.Join(held, ".install-complete"))
	files.touch(path.Join(held, "nocx-helper"))
	calls := 0
	mode := &deploy.Retirement{
		Held: func(string) bool { return false },
		RenameHeld: func(_ context.Context, _, _ string) (bool, error) {
			calls++
			return false, nil
		},
	}
	retired, err := deploy.Uninstall(t.Context(), files, pruneHome, mode)
	if !errors.Is(err, deploy.ErrGenerationHeld) {
		t.Fatalf("uninstall of a held generation = %v, want the held refusal", err)
	}
	if calls != 1 || retired != 0 {
		t.Fatalf("retirements = %d, retired = %d; want one attempt and nothing retired", calls, retired)
	}
	if _, statErr := files.Lstat(pruneRoot); statErr != nil {
		t.Fatalf("a refused uninstall must leave the tree reachable: %v", statErr)
	}
	if err := files.exists(held); err != nil {
		t.Fatalf("a refused uninstall deleted the held generation: %v", err)
	}
}

// A daemon that answers "still has sessions" refuses the removal: ending work
// is the person's decision, and the generation this pass already retired comes
// back so the host is left as it was.
func TestUninstallRefusesWhileADaemonHoldsSessions(t *testing.T) {
	files := newFakeFS()
	free := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("a", 64))
	busy := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("b", 64))
	for _, dir := range []string{free, busy} {
		files.mkdirAll(dir)
		files.touch(path.Join(dir, ".install-complete"))
		files.touch(path.Join(dir, "nocx-helper"))
	}
	mode := &deploy.Retirement{
		Held: func(string) bool { return false },
		Stop: func(_ context.Context, dir string) error {
			if dir == busy {
				return errors.New("still holds sessions")
			}
			return nil
		},
		RenameHeld: func(_ context.Context, dir, tombstone string) (bool, error) {
			return true, files.Rename(dir, tombstone)
		},
	}
	if _, err := deploy.Uninstall(t.Context(), files, pruneHome, mode); !errors.Is(err, deploy.ErrGenerationHeld) {
		t.Fatalf("uninstall with a daemon holding sessions = %v, want the held refusal", err)
	}
	for _, dir := range []string{free, busy} {
		if err := files.exists(dir); err != nil {
			t.Fatalf("refused uninstall left %s retired: %v", dir, err)
		}
	}
}

// An uninstall is all-or-nothing: the generation this pass already retired
// before meeting a held one comes back, so a refusal leaves the host exactly
// as it was — not a tree whose canonical names are gone.
func TestUninstallRestoresWhatItRetiredBeforeARefusal(t *testing.T) {
	files := newFakeFS()
	free := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("a", 64))
	held := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("b", 64))
	for _, dir := range []string{free, held} {
		files.mkdirAll(dir)
		files.touch(path.Join(dir, ".install-complete"))
		files.touch(path.Join(dir, "nocx-helper"))
	}
	mode := &deploy.Retirement{
		Held: func(string) bool { return false },
		Stop: func(_ context.Context, _ string) error { return nil },
		RenameHeld: func(_ context.Context, dir, tombstone string) (bool, error) {
			if dir == held {
				return false, nil
			}
			return true, files.Rename(dir, tombstone)
		},
	}
	if _, err := deploy.Uninstall(t.Context(), files, pruneHome, mode); !errors.Is(err, deploy.ErrGenerationHeld) {
		t.Fatalf("uninstall = %v, want the held refusal", err)
	}
	for _, dir := range []string{free, held} {
		if err := files.exists(dir); err != nil {
			t.Fatalf("refused uninstall left %s retired: %v", dir, err)
		}
	}
	entries, err := files.ReadDir(pruneRoot)
	if err != nil || len(entries) != 2 {
		t.Fatalf("after the refusal the root holds %v, %v; want the two canonical generations", entries, err)
	}
}

// Retiring a generation that takes the hold needs the capability that takes
// it: without one the removal refuses rather than deleting what it cannot
// prove idle.
func TestUninstallWithoutTheHoldCapabilityRefusesACompleteGeneration(t *testing.T) {
	files := newFakeFS()
	held := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("b", 64))
	files.mkdirAll(held)
	files.touch(path.Join(held, ".install-complete"))
	files.touch(path.Join(held, "nocx-helper"))
	if _, err := deploy.Uninstall(t.Context(), files, pruneHome, nil); !errors.Is(err, deploy.ErrGenerationHeld) {
		t.Fatalf("uninstall without a hold = %v, want the held refusal", err)
	}
	if err := files.exists(held); err != nil {
		t.Fatalf("the generation was deleted without its hold: %v", err)
	}
}

// Every generation a daemon can execute is retired under its own hold before
// the tree goes, and a legacy generation — one that predates the hold — is
// renamed instead, because nothing is started from it.
func TestUninstallRetiresEveryHeldGenerationThenRemovesTheTree(t *testing.T) {
	files := newFakeFS()
	current := path.Join(pruneRoot, "51-linux-amd64-"+strings.Repeat("c", 64))
	legacy := path.Join(pruneRoot, "48-linux-amd64-"+strings.Repeat("d", 64))
	for _, dir := range []string{current, legacy} {
		files.mkdirAll(dir)
		files.touch(path.Join(dir, "nocx-helper"))
	}
	files.touch(path.Join(current, ".install-complete"))
	var retired, stopped []string
	mode := &deploy.Retirement{
		Held: func(string) bool { return false },
		Stop: func(_ context.Context, dir string) error {
			stopped = append(stopped, dir)
			return nil
		},
		RenameHeld: func(_ context.Context, dir, tombstone string) (bool, error) {
			if dir != current {
				t.Errorf("hold taken for %s", dir)
			}
			if len(stopped) != 1 || stopped[0] != dir {
				t.Errorf("retired %s before its daemon was asked to stop (stopped %v)", dir, stopped)
			}
			if _, err := files.Lstat(tombstone); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("tombstone %s exists before the rename", tombstone)
			}
			if err := files.Rename(dir, tombstone); err != nil {
				return false, err
			}
			retired = append(retired, dir)
			return true, nil
		},
	}
	count, err := deploy.Uninstall(t.Context(), files, pruneHome, mode)
	if err != nil || count != 2 || len(retired) != 1 || retired[0] != current {
		t.Fatalf("uninstall = %d, %v; retired %v", count, err, retired)
	}
	if len(stopped) != 1 {
		t.Fatalf("daemons asked to stop = %v, want only the generation that takes a hold", stopped)
	}
	if _, statErr := files.Lstat(pruneRoot); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("helper tree survived the uninstall: %v", statErr)
	}
}
