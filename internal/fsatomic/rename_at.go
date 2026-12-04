//go:build linux || darwin

package fsatomic

// RenameNoReplaceAt installs oldName (inside oldDirfd) at newName (inside
// newDirfd) only while that name is free, and never leaves a second link
// behind. Both names are resolved relative to the open directories, so the
// install follows the DIRECTORY the caller opened rather than the path it was
// opened from: a directory renamed or replaced at that path in between cannot
// redirect the install into another one.
//
// A name collision answers fs.ErrExist, including a collision with a symlink —
// the link itself is the entry that is taken, so nothing is written at its
// target either.
func RenameNoReplaceAt(oldDirfd int, oldName string, newDirfd int, newName string) error {
	return install(renameExclusiveAt(oldDirfd, oldName, newDirfd, newName), func() error {
		return linkAt(oldDirfd, oldName, newDirfd, newName)
	})
}
