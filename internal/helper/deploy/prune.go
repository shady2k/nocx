package deploy

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"path"
	"regexp"
	"strconv"
	"time"
)

// Legacy installations predate the generation hold, which first shipped with
// helper protocol 51. Their versioned directory is the capability boundary:
// an error running a hold-aware binary must never fall back to legacy removal.
const firstHeldVersion = 51

var (
	installDirName = regexp.MustCompile(`^([0-9]+)-[^/-]+-[^/-]+-([0-9a-f]{64})$`)
	retiredDirName = regexp.MustCompile(`^\.retired-([0-9]+-[^/-]+-[^/-]+-[0-9a-f]{64})-[0-9a-f]{16}$`)
)

// GenerationOf answers the generation a canonical install directory holds: the
// content hash its name ends with, which is what a bridge is dialled by. It is
// the ONE derivation of that fact — installDirName is the same expression the
// installer names the directory with — so a caller that needs to reach a
// generation it did not record does not re-parse the layout itself.
func GenerationOf(dir string) (string, error) {
	match := installDirName.FindStringSubmatch(path.Base(dir))
	if match == nil {
		return "", fmt.Errorf("deploy: not a generation directory: %s", dir)
	}
	return match[2], nil
}

// GenerationVersion returns the protocol version encoded in a canonical
// generation directory name. It reuses installDirName via generationVersion so
// callers deciding whether a stored helper generation can speak proto.Version
// do not re-parse the layout themselves (nocx-xzi2t).
func GenerationVersion(dir string) (int, error) {
	return generationVersion(path.Base(dir))
}

func generationVersion(name string) (int, error) {
	match := installDirName.FindStringSubmatch(name)
	if match == nil {
		return 0, fmt.Errorf("deploy: invalid generation name %q", name)
	}
	return strconv.Atoi(match[1])
}

// PruneResult reports canonical directories retired and candidates still held.
type PruneResult struct {
	Removed int
	Busy    int
}

// Retirement enables an explicit cleanup. Held is the coordinator's session
// inventory, protected by its admission barrier. RenameHeld performs the
// atomic rename under the remote generation's exclusive kernel lock and
// returns false when a daemon holds it.
//
// Stop asks the daemon serving a generation to end, and answers an error when it
// still has work. The daemon answers before it releases its lock, so the rename
// that follows waits for the release (renameHeld's settled retry) rather than
// racing it. Stop is nil for a pass that may not end daemons — Prune never does
// — and set only for the removal that deletes the whole tree: a daemon that
// never owned a session lingers for its connected-idle bound while holding the
// lock, so a removal that waits for it waits two minutes, and one that refuses
// calls a healthy host busy.
type Retirement struct {
	Held       func(dir string) bool
	Stop       func(ctx context.Context, dir string) error
	RenameHeld func(ctx context.Context, dir, tombstone string) (bool, error)
}

// Prune sweeps tombstones and, when authorized, retires old canonical
// generations. Confirm records a remote rename (or its recovered tombstone)
// before the tombstone can be swept. A nil retirement is the install path.
func Prune(ctx context.Context, fs RemoteFS, home, keep string, retirement *Retirement, confirm func(string) error) (result PruneResult, err error) {
	root := path.Join(home, ".nocx", HelperRootName)
	stat, err := fs.Lstat(root)
	if errors.Is(err, iofs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if !stat.IsDir() {
		return result, fmt.Errorf("deploy: helper root is not a directory: %s", root)
	}
	entries, err := fs.ReadDir(root)
	if err != nil {
		return result, err
	}

	for _, entry := range entries {
		if cancelErr := ctx.Err(); cancelErr != nil {
			return result, cancelErr
		}
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		dir := path.Join(root, name)
		if retired := retiredDirName.FindStringSubmatch(name); retired != nil {
			if err := sweepRetirement(fs, path.Join(root, retired[1]), dir, confirm); err != nil {
				return result, err
			}
			continue
		}
		// Every canonical directory in the shared layout remains
		// unverifiable for automatic cleanup. A machine-local lock only
		// becomes sufficient with the machine-scoped layout in nocx-1lj00.
		if retirement == nil || name == keep || !installDirName.MatchString(name) {
			continue
		}
		if retirement.Held(dir) {
			result.Busy++
			continue
		}
		tombstone := path.Join(root, ".retired-"+name+"-"+nonce())
		version, err := generationVersion(name)
		if err != nil {
			return result, err
		}
		if version < firstHeldVersion {
			err = fs.Rename(dir, tombstone)
		} else {
			var renamed bool
			renamed, err = retirement.RenameHeld(ctx, dir, tombstone)
			if err == nil && !renamed {
				result.Busy++
				continue
			}
		}
		if err != nil {
			return result, fmt.Errorf("deploy: retire %s: %w", name, err)
		}
		if cancelErr := ctx.Err(); cancelErr != nil {
			return result, cancelErr
		}
		retired, err := fs.Lstat(tombstone)
		if err != nil {
			return result, fmt.Errorf("deploy: confirm retirement of %s: %w", name, err)
		}
		if !retired.IsDir() {
			return result, fmt.Errorf("deploy: retirement of %s did not produce a directory", name)
		}
		result.Removed++
		if err := sweepRetirement(fs, dir, tombstone, confirm); err != nil {
			return result, err
		}
	}
	return result, nil
}

func sweepRetirement(fs RemoteFS, canonical, tombstone string, confirm func(string) error) error {
	// An interrupted cleanup may be followed by a fresh install. Presence of
	// the canonical directory then protects that new observation.
	if _, err := fs.Lstat(canonical); errors.Is(err, iofs.ErrNotExist) {
		if confirm != nil {
			if confirmErr := confirm(canonical); confirmErr != nil {
				return confirmErr
			}
		}
	} else if err != nil {
		return err
	}
	if err := removeTree(fs, tombstone); err != nil && !errors.Is(err, iofs.ErrNotExist) {
		return fmt.Errorf("deploy: sweep %s: %w", tombstone, err)
	}
	return nil
}

// ErrGenerationHeld is the refusal of a removal that would delete a generation
// a live daemon executes from. It is an error and not a count because the
// caller must not go on to delete anything: the tree still holds work.
var ErrGenerationHeld = errors.New("deploy: a live helper generation would be removed")

// heldError names the generation the refusal is about.
type heldError struct{ dir string }

func (e heldError) Error() string { return ErrGenerationHeld.Error() + ": " + e.dir }
func (e heldError) Unwrap() error { return ErrGenerationHeld }

// retiredGeneration is one canonical directory this call has moved aside and
// can move back.
type retiredGeneration struct{ dir, tombstone string }

// Uninstall removes the whole ~/.nocx/helper tree (D25), and it REFUSES rather
// than delete a generation a daemon is executing from.
//
// The caller still closes its own helper channels first (D25), and that is no
// longer the guarantee — it only knows the sessions of THIS coordinator. The
// generation hold is the guarantee: every generation a daemon can execute is
// retired under the exclusive kernel lock its daemon holds, so a daemon this
// coordinator never saw (a second coordinator on the same machine sharing the
// home, nocx-1lj00's hazard) makes the removal refuse instead of deleting the
// directory its sessions need to reconnect.
//
// The order is the same as Prune's and for the same reason: rename into a
// tombstone under the lock, then remove. Nothing is deleted until EVERY
// generation that takes a hold has been retired, and a generation that answers
// "in use" puts back the ones this pass already moved aside — so a refusal
// leaves the host exactly as it was. Legacy generations and markerless trees
// take no hold at all (nothing is started from either, so the rename is already
// the whole proof) and an explicit removal is the only path that retires them,
// exactly as the automatic path's rule states.
func Uninstall(ctx context.Context, fs RemoteFS, home string, retirement *Retirement) (retired int, err error) {
	root := path.Join(home, ".nocx", HelperRootName)
	if cancelErr := ctx.Err(); cancelErr != nil {
		return 0, cancelErr
	}
	stat, err := fs.Lstat(root)
	if errors.Is(err, iofs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !stat.IsDir() {
		return 0, fmt.Errorf("deploy: helper root is not a directory: %s", root)
	}
	entries, err := fs.ReadDir(root)
	if err != nil {
		return 0, err
	}

	// An uninstall is all-or-nothing (D14): a generation that answers "in use"
	// half-way through restores the ones this pass already retired, so a
	// refusal leaves the host exactly as it was rather than a tree whose
	// canonical names are gone. Every entry is attempted — one failed restore
	// must not strand the rest — and the failures are joined, because the
	// caller has to hear about all of them.
	var undo []retiredGeneration
	restore := func() error {
		var errs []error
		for i := len(undo) - 1; i >= 0; i-- {
			if err := fs.Rename(undo[i].tombstone, undo[i].dir); err != nil {
				errs = append(errs, fmt.Errorf("deploy: restore %s: %w", undo[i].dir, err))
			}
		}
		return errors.Join(errs...)
	}
	fail := func(cause error) (int, error) {
		if restoreErr := restore(); restoreErr != nil {
			return 0, fmt.Errorf("%w (and %w)", cause, restoreErr)
		}
		return 0, cause
	}

	for _, entry := range entries {
		if cancelErr := ctx.Err(); cancelErr != nil {
			return fail(cancelErr)
		}
		if !entry.IsDir() || !installDirName.MatchString(entry.Name()) {
			continue
		}
		name := entry.Name()
		dir := path.Join(root, name)
		tombstone := path.Join(root, ".retired-"+name+"-"+nonce())
		held, holdErr := takesHold(fs, name, dir)
		if holdErr != nil {
			return fail(holdErr)
		}
		if held {
			if retirement == nil {
				return fail(heldError{dir: dir})
			}
			if retirement.Held(dir) {
				return fail(heldError{dir: dir})
			}
			// END THE DAEMON FIRST, then take its hold. A daemon that never
			// owned a session holds this generation's lock for its whole
			// connected-idle bound without holding any work; asking it to end
			// is what turns "the hold says busy" into a fact about sessions.
			// A daemon that answers "still has sessions" refuses the removal —
			// ending work is the person's decision (D14), not this pass's.
			askedToStop := retirement.Stop != nil
			if askedToStop {
				if stopErr := retirement.Stop(ctx, dir); stopErr != nil {
					return fail(fmt.Errorf("%w: %w", heldError{dir: dir}, stopErr))
				}
			}
			renamed, renameErr := retirement.renameHeld(ctx, dir, tombstone, askedToStop)
			if renameErr != nil {
				return fail(fmt.Errorf("deploy: retire %s: %w", name, renameErr))
			}
			if !renamed {
				return fail(heldError{dir: dir})
			}
			undo = append(undo, retiredGeneration{dir: dir, tombstone: tombstone})
			retired++
			continue
		}
		if err := fs.Rename(dir, tombstone); err != nil {
			return fail(fmt.Errorf("deploy: retire %s: %w", name, err))
		}
		undo = append(undo, retiredGeneration{dir: dir, tombstone: tombstone})
		retired++
	}

	// Every generation that could be executed from is inert by now, so the
	// tree holds no live daemon and may be removed whole.
	if err := removeTree(fs, root); err != nil {
		return retired, err
	}
	return retired, nil
}

// renameHeld takes the generation's hold and retires it. settled asks for the
// short bounded wait, and only a caller that just ended the daemon does: the
// daemon answers before it releases the hold — the answer has to be on the
// wire before the connection carrying it is closed — so a "busy" answer in that
// window is a daemon leaving, not a generation in use. A generation nobody was
// asked to end is answered once, because waiting on it would only delay the
// refusal the person needs to read.
func (r *Retirement) renameHeld(ctx context.Context, dir, tombstone string, settled bool) (bool, error) {
	const (
		attempts = 20
		step     = 50 * time.Millisecond
	)
	if !settled {
		return r.RenameHeld(ctx, dir, tombstone)
	}
	for attempt := 1; ; attempt++ {
		renamed, err := r.RenameHeld(ctx, dir, tombstone)
		if err != nil || renamed || attempt == attempts {
			return renamed, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(step):
		}
	}
}

// takesHold reports whether a daemon can be executing from this generation,
// which is exactly what binds its removal to the kernel lock: a legacy
// generation predates the hold, and a markerless tree was never complete
// enough to be started (the marker is the completeness boundary).
func takesHold(fs RemoteFS, name, dir string) (bool, error) {
	version, err := generationVersion(name)
	if err != nil {
		return false, err
	}
	if version < firstHeldVersion {
		return false, nil
	}
	complete, err := isComplete(fs, dir)
	if err != nil {
		return false, fmt.Errorf("deploy: check %s: %w", name, err)
	}
	return complete, nil
}

// removeTree removes dir and everything under it without ever following a
// symlink: a symlink entry is removed as the link itself, never traversed.
// Absence is not an error.
func removeTree(fs RemoteFS, dir string) error {
	entries, err := fs.ReadDir(dir)
	if err != nil {
		if errors.Is(err, iofs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		if e.IsDir() {
			// ReadDir reports a symlink as a symlink (lstat semantics), so
			// IsDir is the truth: a directory recurses, a symlink is
			// removed as the link.
			if err := removeTree(fs, p); err != nil {
				return err
			}
			continue
		}
		if err := fs.Remove(p); err != nil && !errors.Is(err, iofs.ErrNotExist) {
			return err
		}
	}
	return fs.Remove(dir)
}

// RetireCommand names the fixed on-host retirement operation.
const RetireCommand = "retire-generation"

// RetireBusy is the remote command's exit status for a held generation.
const RetireBusy = 3

// IsGenerationDir checks the canonical install shape used by the daemon.
func IsGenerationDir(dir string) bool {
	return path.IsAbs(dir) && path.Clean(dir) == dir && installDirName.MatchString(path.Base(dir)) &&
		path.Base(path.Dir(dir)) == HelperRootName && path.Base(path.Dir(path.Dir(dir))) == ".nocx"
}

// ValidRetirement checks the adjacent, nonce-bearing target of a generation.
func ValidRetirement(dir, tombstone string) bool {
	match := retiredDirName.FindStringSubmatch(path.Base(tombstone))
	return IsGenerationDir(dir) && path.Dir(tombstone) == path.Dir(dir) &&
		path.Clean(tombstone) == tombstone && match != nil && match[1] == path.Base(dir)
}

// IsRetiredGenerationDir recognises a managed generation after its rename.
func IsRetiredGenerationDir(dir string) bool {
	match := retiredDirName.FindStringSubmatch(path.Base(dir))
	return match != nil && ValidRetirement(path.Join(path.Dir(dir), match[1]), dir)
}
