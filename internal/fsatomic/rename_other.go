//go:build !linux && !darwin

package fsatomic

import (
	"errors"
	"os"
)

// errNoExclusiveRename is this platform's own answer that it has no exclusive
// rename at all. It lives with the only platform that reads it: the fd entry
// point is unix-only, because it exists only where a real exclusive rename does.
var errNoExclusiveRename = errors.New("fsatomic: no exclusive rename on this platform")

// renameExclusivePaths: this platform has no exclusive rename, so the
// portable pair below is the whole answer. Making that explicit here rather
// than in the caller keeps the decision with the platform that lacks it.
func renameExclusivePaths(_, _ string) error { return errNoExclusiveRename }

func portsFallback(err error) bool { return err == errNoExclusiveRename }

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
