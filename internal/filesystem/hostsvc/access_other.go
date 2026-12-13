//go:build !unix

package hostsvc

import (
	"os"
	"path/filepath"
)

// writableNow answers from the mode bits where there is no kernel call to ask.
//
// THE DIFFERENCE IS NAMED, NOT HIDDEN. On unix `access_unix.go` asks the kernel,
// because root, POSIX ACLs, a read-only mount and the parent directory's search
// bit all decide a write in ways mode bits do not describe; this platform has
// none of those and no `unix.Access`. The helper ships for unix, so this file
// exists to keep the package buildable rather than to be a second answer for a
// shipped host.
func writableNow(canonical string, isDir bool) (bool, error) {
	mode, err := statMode(canonical)
	if err != nil {
		return false, err
	}
	if mode.Perm()&0o222 == 0 {
		return false, nil
	}
	if isDir {
		return true, nil
	}
	parent, err := statMode(filepath.Dir(canonical))
	if err != nil {
		return false, err
	}
	return parent.Perm()&0o222 != 0, nil
}

func statMode(name string) (os.FileMode, error) {
	info, err := os.Stat(name)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}
