//go:build linux || darwin

package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type inertRunner struct{}

func (inertRunner) Run(context.Context, string, string, ...string) error { return nil }

func TestSuccessfulExitWithoutShellEvidenceFails(t *testing.T) {
	if err := probeHost(t.Context(), inertRunner{}, "127.0.0.1"); err == nil {
		t.Fatal("accepted an empty successful launch")
	}
}

func TestAliasedWritableFixtureRefused(t *testing.T) {
	root, err := fixture()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	work := filepath.Join(root, "work")
	if err = os.Rename(work, work+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(root, "input"), work); err != nil {
		t.Fatal(err)
	}
	if err = (native{launcher: "/usr/bin/true"}).Run(t.Context(), root, "true"); err == nil {
		t.Fatal("read-only input accepted as writable work directory")
	}
}

func TestMissingLauncherNeverRunsShell(t *testing.T) {
	root, setupErr := fixture()
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	defer func() { _ = os.RemoveAll(root) }()
	marker := filepath.Join(root, "started")
	err := (native{launcher: filepath.Join(root, "absent")}).Run(t.Context(), root, `touch "$1"`, marker)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected launcher failure, got %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("shell ran after setup failure")
	}
}

func TestNativeOffline(t *testing.T) {
	if os.Getenv("NOCX_NATIVE_PROBE") != "1" {
		t.Skip("requires native host; run with NOCX_NATIVE_PROBE=1")
	}
	t.Setenv("NOCX_HOST_SECRET", "forbidden")
	if err := Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
}
