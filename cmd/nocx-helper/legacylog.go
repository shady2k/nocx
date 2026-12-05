package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	nocxlog "github.com/shady2k/nocx/internal/log"
	"golang.org/x/sys/unix"
)

const legacyLogName = "helper.legacy.log"

func openBoundedServeLog(path string) (*nocxlog.File, error) {
	lockPath := filepath.Join(filepath.Dir(path), "helper.legacy.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600) // #nosec G304 -- fixed name under the helper directory.
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	fd := int(lock.Fd())
	for {
		lockErr := unix.Flock(fd, unix.LOCK_EX)
		if errors.Is(lockErr, unix.EINTR) {
			continue
		}
		if lockErr != nil {
			return nil, lockErr
		}
		break
	}

	// The lock is also the transition record. Set it only after protecting
	// the old path (or finding a clean install), before OpenFile can replace
	// the inode. A restart can then rotate newer inodes while the original
	// stays linked, including after the operator cleans up the archive.
	var state [1]byte
	n, err := lock.ReadAt(state[:], 0)
	switch {
	case err == nil && state[0] == '1':
		return nocxlog.OpenFile(path)
	case n != 0 || !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("cannot read legacy log transition record: bytes=%d, error=%v", n, err)
	}

	legacyPath := filepath.Join(filepath.Dir(path), legacyLogName)
	if err := preserveLegacyLog(path, legacyPath); err != nil {
		return nil, err
	}
	if _, err := lock.WriteAt([]byte{'1'}, 0); err != nil {
		return nil, err
	}
	if err := lock.Sync(); err != nil {
		return nil, err
	}
	return nocxlog.OpenFile(path)
}

func preserveLegacyLog(path, legacyPath string) error {
	active, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !active.Mode().IsRegular() || active.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("cannot archive %s as a private regular file", path)
	}
	if linkErr := os.Link(path, legacyPath); !errors.Is(linkErr, os.ErrExist) {
		return linkErr
	}

	// An interruption after Link and before recording the transition
	// leaves the two names on one inode. A distinct archive without that
	// record supplies no evidence that the active inode can be replaced.
	archive, err := os.Lstat(legacyPath)
	if err != nil {
		return err
	}
	if !os.SameFile(active, archive) {
		return fmt.Errorf("%s already protects a different inode", legacyPath)
	}
	return nil
}
