// Package fsatomic installs a file under a name that is still free, without
// ever replacing a directory entry that already exists (nocx-9le.8.4,
// `expect.absent`): the install and the "is it free" question are one system
// call, so a name that appears while the bytes are being written is the
// answer's reason rather than a race the caller has to re-check.
//
// TWO ENTRY POINTS, one behaviour. `RenameNoReplace` takes paths, which is the
// shape the helper's write service already holds. `RenameNoReplaceAt` takes
// open directory descriptors, which is what the desktop window must use: a
// path is resolved again at install time, and the directory a person chose in
// the save dialog can be replaced by another one under that name in between —
// an fd cannot.
package fsatomic

import (
	"errors"
	"io/fs"
)

// RenameNoReplace installs oldpath at newpath only while newpath is free,
// including when the existing entry is a dangling symlink (the link is not
// followed, so it is not replaced either). A name collision answers
// fs.ErrExist; anything else is the platform's own refusal.
func RenameNoReplace(oldpath, newpath string) error {
	return install(renameExclusivePaths(oldpath, newpath), func() error {
		return linkPaths(oldpath, newpath)
	})
}

// install runs the exclusive rename, and falls back to the portable
// hard-link pair only where the platform or filesystem does not carry an
// exclusive rename at all. Every other error is the answer: EEXIST above all,
// because that is the collision the caller asked about.
func install(err error, fallback func() error) error {
	if portsFallback(err) {
		err = fallback()
	}
	if errors.Is(err, fs.ErrExist) {
		return fs.ErrExist
	}
	return err
}
