//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package fsatomic

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// LockExclusive waits for an exclusive advisory lock. Closing the returned
// file releases the lock. Callers must leave its name in place so waiters
// continue to synchronize on the same inode.
func LockExclusive(path string) (*os.File, error) {
	return OpenFlock(path, unix.LOCK_EX)
}

// OpenFlock opens a persistent lock file and acquires the requested flock.
// A nonblocking request preserves EWOULDBLOCK for the caller.
func OpenFlock(path string, operation int) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	lock := os.NewFile(uintptr(fd), path)
	for {
		err = unix.Flock(fd, operation)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("flock %s: %w", path, err)
	}
	return lock, nil
}
