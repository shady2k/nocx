package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The component cache: every verified copy of the panel's fork, one directory
// per version, and the rules that decide which of them may run.
//
// # The four states a cache directory can be in
//
//   - `staging-<random>/` — a download being written. Never launched, never
//     read by anybody but the installer that made it, and removed if the
//     install does not reach the rename. It is the only mutable thing here.
//   - `<version>/` — an activated copy: manifest, signature and binary, all
//     three verified before the directory was renamed into place.
//   - `rejected-<unixnano>/` — a copy that was activated once and failed the
//     check on a later launch (tampered bytes, a manifest that no longer
//     verifies, a symlink where the binary was). Kept for the log and swept
//     after a day; never launched again.
//   - the cache root's lock file, which makes "activate" and "resolve" of one
//     version a single decision between processes, not only within one.
//
// # Why activation is a rename
//
// The verified copy must appear whole or not at all: a reader that lists the
// cache mid-download must not find a version directory that is missing its
// manifest. os.Rename of a directory within one filesystem is atomic, so the
// invariant is not "the manifest is written before the rename" (a moment) but
// "no version directory is visible before it has been verified, and none is
// visible after it has been renamed except a whole one" (a span).
type ComponentCache struct {
	// Dir is the cache root, owned by the application's data directory.
	Dir string
	// Keys is the pinned keyring a component manifest must verify against.
	Keys []ManifestKey
	// Protocol is the bridge identity this build serves.
	Protocol string
	// Artifact names the platform and format this build can run.
	Artifact ArtifactID
	// Now is the clock the sweep reads. Nil means time.Now.
	Now func() time.Time
}

const (
	stagingPrefix = "staging-"
	// currentName is the marker naming the version a launch should use. It is
	// a file, not a directory, so Versions() never mistakes it for one.
	currentName    = "current"
	rejectedPrefix = "rejected-"
	// rejectedRetention is how long a refused copy is kept. Long enough for a
	// person to ask why the panel stopped working and for a log to name it;
	// short enough that a broken disk does not grow a pile of 20 MB copies.
	rejectedRetention = 24 * time.Hour
)

// componentVersion is what a directory name may be. It is the manifest's
// version, and it is validated because it becomes a path: a version of ".." or
// "1/2" is a directory traversal wearing a version's clothes.
var componentVersion = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]*$`)

// Stage creates the private directory a download is written into. The caller
// fills it and then calls Activate; a caller that fails deletes it with
// DiscardStage.
func (c ComponentCache) Stage() (string, error) {
	if err := c.ready(); err != nil {
		return "", err
	}
	return os.MkdirTemp(c.Dir, stagingPrefix)
}

// DiscardStage removes a staging directory. A staging directory is never
// launched, so removing it can cost only the bytes the download already had.
func (c ComponentCache) DiscardStage(dir string) error {
	if err := c.inRoot(dir, stagingPrefix); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Activate verifies a staging directory and renames it into place as version.
//
// Nothing is verified twice: the same checks a launch performs (signature,
// compatibility, hash) run here on the staged bytes, so an activated directory
// is one that would have been launched a second ago.
func (c ComponentCache) Activate(staging, version string) error {
	return c.activate(staging, version, nil)
}

// activate refuses an installation whose starting marker changed during download.
func (c ComponentCache) activate(staging, version string, expected *string) error {
	if err := c.ready(); err != nil {
		return err
	}
	if !componentVersion.MatchString(version) {
		return fmt.Errorf("component version %q is not a directory name", version)
	}
	if err := c.inRoot(staging, stagingPrefix); err != nil {
		return err
	}
	staged, _, err := c.verifyDir(staging)
	if err != nil {
		return err
	}
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	current, err := c.markerSnapshot()
	if err != nil {
		return fmt.Errorf("read current component version: %w", err)
	}
	if expected != nil && current != *expected {
		return errors.New("component activation superseded by another installation")
	}
	current = strings.TrimSpace(current)
	target := filepath.Join(c.Dir, version)
	if _, statErr := os.Lstat(target); statErr == nil {
		if current == version {
			return fmt.Errorf("component version %s is already installed", version)
		}
		// A crash can leave the verified version in place before current was
		// updated. Reuse it only if its signed manifest is exactly the one just
		// downloaded and its own signature and binary still verify.
		existing, _, verifyErr := c.verifyDir(target)
		if verifyErr != nil {
			return fmt.Errorf("existing component version %s failed verification: %w", version, verifyErr)
		}
		if !bytes.Equal(existing, staged) {
			return fmt.Errorf("%w: component version %s", ErrCacheConflict, version)
		}
		if err := c.DiscardStage(staging); err != nil {
			return fmt.Errorf("discard duplicate component staging: %w", err)
		}
		return c.writeCurrent(version)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if err := os.Rename(staging, target); err != nil {
		return err
	}
	// The marker is written AFTER the rename, atomically, so a launch that
	// reads it either sees the previous version or the new one — never a
	// version directory half of which is visible.
	return c.writeCurrent(version)
}

// Current names the version a launch should use, or "" when nothing is
// installed. It is the one answer to "which copy is the installed one", so a
// caller never has to guess from a directory listing.
func (c ComponentCache) markerSnapshot() (string, error) {
	raw, err := os.ReadFile(filepath.Join(c.Dir, currentName)) //nolint:gosec // a marker inside the cache root
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(raw), err
}

// Current names the version the installed marker points at, or "" when the
// cache holds nothing. It is the observation an installer test reads; it is
// NOT the launcher's question, because a copy's version asked through a second
// read can belong to a copy other than the one that will run. The launcher asks
// ResolveCurrent, which answers both from one resolution (nocx-e6kmg.44).
func (c ComponentCache) Current() (string, error) {
	raw, err := c.markerSnapshot()
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(raw)
	if version == "" {
		return "", nil
	}
	if !componentVersion.MatchString(version) {
		return "", fmt.Errorf("component cache names %q as the current version, and that is not a version", version)
	}
	return version, nil
}

// ErrNoComponent is the refusal of a cache that holds nothing to launch. It is
// a named error so the panel can tell "this machine has no component" (offer
// the download) from "the component failed its checks" (offer a retry).
var ErrNoComponent = errors.New("no component installed")

// ResolveCurrent verifies and answers the installed copy: the executable to
// launch AND the version of that same copy, or ErrNoComponent when nothing is
// installed.
//
// THE VERSION IS THE ONE THE SIGNED MANIFEST CARRIES (nocx-e6kmg.44). It is not
// the marker's text and not the directory's name: those are the cache saying
// which copy it MEANT, while the manifest is the publisher proving which copy
// this is. The launcher compares this version with the build's floor and then
// starts the binary, so the identity the floor is checked against has to be the
// identity of the bytes that run.
//
// ONE RESOLUTION, NOT TWO QUESTIONS (nocx-e6kmg.44). A version taken by a second
// call can belong to a copy other than the one that runs: while an install
// switches `current`, the floor would be checked against the bytes that will NOT
// be launched — and the window is exactly the update path the floor exists for.
// Marker read, verified directory and manifest version are therefore one answer,
// held under the cache lock so an activation cannot move between them.
//
// AN EMPTY VERSION IS AN ANSWER, NOT A REFUSAL (ADR-st1sy0yd). A copy whose
// signed manifest names no version passed every check the cache makes; it simply
// cannot answer the build's floor, and the floor answers it: outdated, which
// offers the download that replaces it. Refusing it here would report a broken
// copy and send the person to install again the copy they already have.
func (c ComponentCache) ResolveCurrent() (string, string, error) {
	if err := c.ready(); err != nil {
		return "", "", err
	}
	unlock, err := c.lock()
	if err != nil {
		return "", "", err
	}
	defer unlock()
	installed, err := c.Current()
	if err != nil {
		return "", "", err
	}
	if installed == "" {
		return "", "", ErrNoComponent
	}
	return c.resolve(installed)
}

func (c ComponentCache) writeCurrent(version string) error {
	tmp := filepath.Join(c.Dir, currentName+".tmp")
	if err := os.WriteFile(tmp, []byte(version+"\n"), 0o600); err != nil {
		return fmt.Errorf("%w: %w", ErrMarkerWrite, err)
	}
	if err := os.Rename(tmp, filepath.Join(c.Dir, currentName)); err != nil {
		return fmt.Errorf("%w: %w", ErrMarkerWrite, err)
	}
	return nil
}

// Resolve answers the path of a version's binary, verifying it first.
//
// EVERY LAUNCH, NOT ONCE. The copy on disk is data, and data can change between
// two starts — the manifest, the binary, or the directory's kind. A failed
// verification quarantines the copy (so nothing retries it in a loop) and
// returns the reason, which the panel shows instead of a process that would
// have run somebody else's bytes.
func (c ComponentCache) Resolve(version string) (string, error) {
	if err := c.ready(); err != nil {
		return "", err
	}
	unlock, err := c.lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	path, _, err := c.resolve(version)
	return path, err
}

// resolve verifies one version directory and answers its binary together with
// the version its signed manifest carries. The caller holds the cache lock: the
// directory this verified is the directory whose path it answers, and a
// concurrent activation must not move either.
//
// The manifest version comes from the SAME verification that accepted the
// copy — the bytes verifyDir checked, decoded once — never from a second read
// of the file and never from the marker: the answer a launch rests on is the
// one the signature covered (nocx-e6kmg.44).
//
// The version may be EMPTY, and that is not a refusal (ADR-st1sy0yd). A copy
// whose publisher named no version still passed its signature, its protocol and
// its hash; what it cannot do is answer the build's floor. That question is the
// floor's, answered by the launcher: no version against a floor is outdated,
// which offers the signed download that replaces the copy, while a build with no
// floor refuses nothing. A cache that refused here instead would turn "replace
// this copy" into "this copy is broken — install again".
func (c ComponentCache) resolve(version string) (string, string, error) {
	if !componentVersion.MatchString(version) {
		return "", "", fmt.Errorf("component version %q is not a directory name", version)
	}
	dir := filepath.Join(c.Dir, version)
	_, manifestVersion, err := c.verifyDir(dir)
	if err != nil {
		if _, statErr := os.Lstat(dir); statErr != nil {
			return "", "", err
		}
		if _, qErr := c.quarantine(dir); qErr != nil {
			return "", "", fmt.Errorf("%w (quarantine failed: %v)", err, qErr)
		}
		return "", "", err
	}
	return filepath.Join(dir, ComponentBinary), manifestVersion, nil
}

// Sweep removes what a killed process and a refused copy left behind. It runs
// when the cache is opened, not on a timer: the debris it removes is the debris
// of a previous run, and a timer would remove a staging directory an install in
// progress is still filling.
func (c ComponentCache) Sweep() error {
	entries, err := os.ReadDir(c.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	var firstErr error
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(c.Dir, name)
		switch {
		case strings.HasPrefix(name, stagingPrefix):
			// A staging directory only exists while an install holds it. One
			// found at open time belongs to a process that is gone.
			if rmErr := os.RemoveAll(path); rmErr != nil && firstErr == nil {
				firstErr = rmErr
			}
		case strings.HasPrefix(name, rejectedPrefix):
			fi, statErr := os.Lstat(path)
			if statErr != nil {
				continue
			}
			if now.Sub(fi.ModTime()) < rejectedRetention {
				continue
			}
			if rmErr := os.RemoveAll(path); rmErr != nil && firstErr == nil {
				firstErr = rmErr
			}
		}
	}
	return firstErr
}

// ready makes the cache root exist and checks the configuration that would
// otherwise produce a component verified against nothing.
func (c ComponentCache) ready() error {
	if c.Dir == "" {
		return errors.New("component cache has no directory")
	}
	if len(c.Keys) == 0 {
		return errors.New("component cache has no pinned key: nothing could be verified")
	}
	if c.Protocol == "" {
		return errors.New("component cache declares no protocol: nothing could be compatible")
	}
	return os.MkdirAll(c.Dir, 0o700)
}

// inRoot refuses a path that is not a direct child of the cache root carrying
// the required prefix. Both halves matter: the prefix says what the directory
// is, and the parent says it is not somewhere else on the disk.
func (c ComponentCache) inRoot(path, prefix string) error {
	root, err := filepath.Abs(c.Dir)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if filepath.Dir(abs) != root {
		return fmt.Errorf("%s is not directly inside the component cache", path)
	}
	if !strings.HasPrefix(filepath.Base(abs), prefix) {
		return fmt.Errorf("%s is not a %s directory", path, prefix)
	}
	return nil
}

// verifyDir runs the launch-time checks over one version directory. The
// directory itself must be a directory and not a symlink: a link here would let
// the verified path resolve anywhere.
// verifyDir checks one version directory and answers the manifest bytes the
// signature covered together with the version that manifest names. The two
// answers come from ONE verification: VerifyComponent hands back the manifest it
// proved, so nothing here decodes the bytes a second time (nocx-e6kmg.44).
//
// The version is whatever the publisher signed, empty included. Naming no
// version is not a broken copy — it is a copy that cannot answer the build's
// floor, and the floor is what decides that (ADR-st1sy0yd).
func (c ComponentCache) verifyDir(dir string) ([]byte, string, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, "", componentFailure("read", fmt.Errorf("%s is not a directory", dir))
	}
	body, err := readRegularFile(filepath.Join(dir, ComponentManifest))
	if err != nil {
		return nil, "", componentFailure("read", err)
	}
	sig, err := readRegularFile(filepath.Join(dir, ComponentSignature))
	if err != nil {
		return nil, "", componentFailure("read", err)
	}
	binary := filepath.Join(dir, ComponentBinary)
	manifest, verifyErr := VerifyComponent(body, string(sig), c.Keys, c.Protocol, c.Artifact, binary)
	if verifyErr != nil {
		return nil, "", verifyErr
	}
	fi, err = os.Lstat(binary)
	if err != nil {
		return nil, "", componentFailure("read", err)
	}
	if fi.Mode().Perm()&0o100 == 0 {
		return nil, "", componentFailure("read", errors.New("component is not executable by its owner"))
	}
	return body, manifest.Version, nil
}

// quarantine moves a refused copy out of the way. It returns the new path so a
// caller can name it in the log; the copy is kept for rejectedRetention.
func (c ComponentCache) quarantine(dir string) (string, error) {
	target := filepath.Join(c.Dir, fmt.Sprintf("%s%d", rejectedPrefix, time.Now().UnixNano()))
	if err := os.Rename(dir, target); err != nil {
		return "", err
	}
	return target, nil
}

// lock serialises activate and resolve across processes with the same advisory
// flock the updater already takes (lock.go), on a lock file beside the cache.
// The alternative — trusting that one nocx is running — is wrong on the machine
// where two windows of the app are two processes. The wait is bounded: a window
// that cannot take the lock says so rather than hanging behind another one.
func (c ComponentCache) lock() (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l, err := acquireLock(ctx, c.Dir+".lock")
	if err != nil {
		return nil, err
	}
	return func() { _ = l.release() }, nil
}

// readRegularFile reads a small file that must not be a symlink.
func readRegularFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symlink", path)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.ReadFile(path) //nolint:gosec // a verified cache entry
}
