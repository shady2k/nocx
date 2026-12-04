package fsatomic_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/shady2k/nocx/internal/fsatomic"
)

// seed makes the collision this package exists to answer: a name that is
// already taken, and a dangling symlink, which is taken too — the link is the
// entry, so the byte goes nowhere instead of into a target nobody named.
func seed(t *testing.T, dir string) (target string) {
	t.Helper()
	target = filepath.Join(dir, "file")
	if err := os.Symlink("missing", target); err != nil {
		t.Fatal(err)
	}
	return target
}

func TestRenameNoReplaceRefusesASymlinkAtTheName(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	tmp := filepath.Join(src, "temporary")
	if err := os.WriteFile(tmp, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := seed(t, dst)

	if err := fsatomic.RenameNoReplace(tmp, target); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("collision: %v", err)
	}
	if link, err := os.Readlink(target); err != nil || link != "missing" {
		t.Fatalf("link replaced: %q, %v", link, err)
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Fatalf("the temporary was consumed by a refused install: %v", err)
	}

	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := fsatomic.RenameNoReplace(tmp, target); err != nil {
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

// The sorted order of two installs onto one free name is the promise: exactly
// one lands, and the loser changes nothing.
func TestRenameNoReplaceOneOfTwoInstallsWins(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "report.txt")
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	for path, body := range map[string]string{first: "first", second: "second"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := fsatomic.RenameNoReplace(first, target); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if err := fsatomic.RenameNoReplace(second, target); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second install: %v, want fs.ErrExist", err)
	}
	got, err := os.ReadFile(target) //nolint:gosec // fixture under t.TempDir
	if err != nil || string(got) != "first" {
		t.Fatalf("winner: %q, %v", got, err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("the refused install consumed its own temporary: %v", err)
	}
}
