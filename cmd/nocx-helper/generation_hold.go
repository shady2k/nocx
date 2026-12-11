package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/contentkey"
	"github.com/shady2k/nocx/internal/helper/deploy"
)

var errGenerationHeld = errors.New("helper generation is held")

// holdMachineIdentity answers which machine this hold is scoped to. It is a
// variable for one reason: the fallback it reaches into is chosen by the HOST
// (a container reports no identity and gets a minted one), so a test that must
// be that machine instead of the one CI happens to run on can say so
// (nocx-8y0f5 review). Production code never assigns it.
var holdMachineIdentity = contentkey.MachineIDOrMinted

// generationHold keeps a machine's lock outside the install directory. The
// pathname and inode survive retirement, so a daemon racing the rename
// cannot acquire a new lock just because the old directory has moved.
func generationHold(directory, generationDir string, kind int) (*os.File, error) {
	// THE NAME MAY BE MINTED, and on a container it always is. What this
	// directory is scoped to is "one machine as this home sees it", and the
	// host's own identifier is only one way to answer that: a container
	// reports none at all (the AppImage gate's Arch image has no
	// /etc/machine-id), and a helper that refused to serve there took every
	// nightly candidate down with it (nocx-8y0f5). Asking for the host's id
	// directly was the whole defect — the same refusal the content key had
	// already been taught to answer by minting one, so that answer is reused
	// rather than made a second time.
	machine, err := holdMachineIdentity(directory)
	if err != nil {
		return nil, err
	}
	lockDir := filepath.Join(directory, fmt.Sprintf("hold-%x", sha256.Sum256([]byte(machine))))
	if mkdirErr := os.MkdirAll(lockDir, 0o700); mkdirErr != nil {
		return nil, mkdirErr
	}
	lockPath := filepath.Join(lockDir, filepath.Base(generationDir)+".lock")
	fd, err := unix.Open(lockPath, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	if err := unix.Flock(fd, kind|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errGenerationHeld
		}
		return nil, err
	}
	return lock, nil
}

func holdServingGeneration(runDir, executable string) (*os.File, error) {
	dir := filepath.Dir(executable)
	if deploy.IsRetiredGenerationDir(dir) {
		return nil, errors.New("cannot serve a retired helper generation")
	}
	if !deploy.IsGenerationDir(dir) || executable != deploy.InstalledBinary(dir) {
		// Tests and in-place developer builds can serve outside the managed tree.
		return nil, nil
	}
	lock, err := generationHold(runDir, dir, unix.LOCK_SH)
	if err != nil {
		return nil, err
	}
	// A start dispatched before the rename may reach the lock afterwards.
	// Refuse to serve unless its canonical install still exists under the hold.
	info, err := os.Lstat(executable)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = lock.Close()
		return nil, errors.New("managed helper is not a regular file")
	}
	return lock, nil
}

func retireGeneration(runDir, executable, dir, tombstone string) error {
	if !deploy.ValidRetirement(dir, tombstone) {
		return errors.New("invalid helper retirement paths")
	}
	lock, err := generationHold(runDir, dir, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	candidate, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	running, err := os.Stat(filepath.Dir(executable))
	if err != nil {
		return err
	}
	if !candidate.IsDir() || !os.SameFile(candidate, running) {
		return errors.New("retirement must run from the canonical generation")
	}
	if _, err := os.Lstat(tombstone); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("retirement target is not absent: %s", tombstone)
	}
	// The lock and rename live in the same process. An SSH disconnect cannot
	// release the hold before an already dispatched rename runs.
	return os.Rename(dir, tombstone)
}
