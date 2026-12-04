//go:build linux || darwin

package fsatomic_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/fsatomic"
)

// openDir opens a directory the way the download saver does: once, and then
// by descriptor for the rest of the operation.
func openDir(t *testing.T, path string) int {
	t.Helper()
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return fd
}

func TestRenameNoReplaceAtRefusesASymlinkInTheDestinationDirectory(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	srcfd, dstfd := openDir(t, src), openDir(t, dst)
	tmp, target := filepath.Join(src, "temporary"), filepath.Join(dst, "file")
	if err := os.WriteFile(tmp, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", target); err != nil {
		t.Fatal(err)
	}

	if err := fsatomic.RenameNoReplaceAt(srcfd, "temporary", dstfd, "file"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("collision: %v", err)
	}
	if link, err := os.Readlink(target); err != nil || link != "missing" {
		t.Fatalf("link replaced: %q, %v", link, err)
	}

	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := fsatomic.RenameNoReplaceAt(srcfd, "temporary", dstfd, "file"); err != nil {
		t.Fatalf("install on a free name: %v", err)
	}
	got, err := os.ReadFile(target) //nolint:gosec // fixture under t.TempDir
	if err != nil || string(got) != "payload" {
		t.Fatalf("destination: %q, %v", got, err)
	}
	if _, err := os.Stat(tmp); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temporary still present: %v", err)
	}
}

// The fd form follows the DIRECTORY that was opened, not the path it was
// opened from: a caller that renames the chosen directory away and puts
// another one at the same path cannot be redirected into the replacement.
func TestRenameNoReplaceAtFollowsTheOpenDirectory(t *testing.T) {
	root := t.TempDir()
	chosen, replacement := filepath.Join(root, "chosen"), filepath.Join(root, "replacement")
	for _, dir := range []string{chosen, replacement} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tmp := filepath.Join(chosen, "temporary")
	if err := os.WriteFile(tmp, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	chosenFD := openDir(t, chosen)

	if err := os.Rename(chosen, filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, chosen); err != nil {
		t.Fatal(err)
	}

	if err := fsatomic.RenameNoReplaceAt(chosenFD, "temporary", chosenFD, "file"); err != nil {
		t.Fatalf("install: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "moved", "file")) //nolint:gosec // fixture under t.TempDir
	if err != nil || string(got) != "payload" {
		t.Fatalf("the install did not follow the open directory: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(chosen, "file")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the install landed in the replacement directory: %v", err)
	}
}
