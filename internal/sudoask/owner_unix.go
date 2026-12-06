//go:build linux || darwin

package sudoask

import (
	"os"
	"syscall"
)

// ownerUID is the uid owning path, without following a final symlink — the
// same stance as coordinator.SystemPathOwner: a symlink an attacker owns that
// points at a directory the user owns would otherwise pass.
func ownerUID(path string) (uint32, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, os.ErrInvalid
	}
	return st.Uid, nil
}
