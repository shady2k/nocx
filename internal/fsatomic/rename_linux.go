//go:build linux

package fsatomic

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// renameExclusivePaths is RENAME_NOREPLACE: the check and the install are one
// system call, which is what makes "this name was free" a condition rather
// than a hope.
func renameExclusivePaths(oldpath, newpath string) error {
	return unix.Renameat2(unix.AT_FDCWD, oldpath, unix.AT_FDCWD, newpath, unix.RENAME_NOREPLACE)
}

// renameExclusiveAt is the same call between two open directories.
func renameExclusiveAt(oldDirfd int, oldName string, newDirfd int, newName string) error {
	return unix.Renameat2(oldDirfd, oldName, newDirfd, newName, unix.RENAME_NOREPLACE)
}

// portsFallback says whether the kernel or the filesystem answered "I have no
// such flag" rather than "that name is taken". Only those three answers send
// the caller to the portable pair.
func portsFallback(err error) bool {
	return errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP)
}

// linkPaths is the portable pair: a hard link refuses an existing name, and
// removing the temporary afterwards leaves the target with one link.
func linkPaths(oldpath, newpath string) error {
	if err := os.Link(oldpath, newpath); err != nil {
		return err
	}
	// The data is installed; a temporary this process could not remove is a
	// leftover for the caller's sweep, not a reason to report a failed write.
	_ = os.Remove(oldpath)
	return nil
}

// linkAt is linkPaths between two open directories. Same meaning, same
// leftover rule.
func linkAt(oldDirfd int, oldName string, newDirfd int, newName string) error {
	if err := unix.Linkat(oldDirfd, oldName, newDirfd, newName, 0); err != nil {
		return err
	}
	_ = unix.Unlinkat(oldDirfd, oldName, 0)
	return nil
}
