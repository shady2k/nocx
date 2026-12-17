package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/helper/deploy"
)

var errGenerationHeld = deploy.ErrGenerationLockHeld

func holdServingGeneration(runDir, executable string) (*os.File, error) {
	dir := filepath.Dir(executable)
	if deploy.IsRetiredGenerationDir(dir) {
		return nil, errors.New("cannot serve a retired helper generation")
	}
	if !deploy.IsGenerationDir(dir) || executable != deploy.InstalledBinary(dir) {
		// Tests and in-place developer builds can serve outside the managed tree.
		return nil, nil
	}
	lock, err := deploy.LockGeneration(runDir, dir, unix.LOCK_SH)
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
	lock, err := deploy.LockGeneration(runDir, dir, unix.LOCK_EX)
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
