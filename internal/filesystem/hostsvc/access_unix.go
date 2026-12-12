//go:build unix

package hostsvc

import (
	"errors"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// writableNow asks the kernel whether this process may read and write the
// object, and — for anything but a directory — create the temporary file its
// replacement is renamed over.
//
// THE KERNEL ANSWERS, NOT A COPY OF ITS RULES. Comparing euid/egid/groups with
// the object's owner and reading the matching mode bits is right for the
// ordinary case and wrong for the ones a person meets on a real host: root
// reads and writes what no bit grants, a POSIX ACL grants what the mode bits do
// not, a read-only mount refuses a write the bits allow, and an immutable file
// refuses it too. `internal/filesystem/hostsvc/write.go` replaces a file by
// writing `.nocx-write-<id>` in its parent and renaming, so the parent's write
// and search bits decide the write as well — a 0644 file in a 0555 directory is
// readable and not replaceable.
//
// The helper is not setuid, so real and effective ids agree and unix.Access
// asks about the same identity that will perform the write.
func writableNow(canonical string, isDir bool) (bool, error) {
	perm := unix.R_OK | unix.W_OK
	if isDir {
		// Creating an entry in a directory needs search permission on it, so a
		// write-only directory is not writable in the sense asked here.
		perm |= unix.X_OK
	}
	ok, err := accessAllows(canonical, perm)
	if err != nil || !ok {
		return false, err
	}
	if isDir {
		return true, nil
	}
	return accessAllows(filepath.Dir(canonical), unix.W_OK|unix.X_OK)
}

// accessAllows answers the question Access asked. A refusal — no permission,
// read-only filesystem, no search permission on a parent — is the answer
// "false"; a vanished path or an I/O error is a fact this stat cannot report
// correctly and is returned to the caller.
func accessAllows(path string, mode int) (bool, error) {
	err := unix.Access(path, uint32(mode)) //nolint:gosec // the access mode is a small fixed set of R_OK/W_OK/X_OK bits

	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EROFS) {
		return false, nil
	}
	return false, err
}
