package main

import (
	"os"
	"testing"

	"github.com/shady2k/nocx/internal/settings"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/storage/storagetest"
)

func TestLinuxGPUStartup(t *testing.T) {
	storagetest.Isolate(t)
	paths, err := storage.NewAppPaths()
	if err != nil {
		t.Fatal(err)
	}
	reg := settings.New(storage.NewDocumentStore(paths.ConfigDir()), nil)
	const key = "experimental.linuxGPU"
	var toggle *settings.Bool
	for _, d := range reg.Descriptors() {
		if d.Key() == key {
			toggle, _ = d.(*settings.Bool)
		}
	}
	if toggle == nil || reg.SectionGroups()[toggle.Section()] != "application" {
		t.Fatal("missing GPU toggle under Application")
	}
	const env = "WEBKIT_DISABLE_DMABUF_RENDERER"
	t.Setenv("NOCX_DISABLE_DMABUF", "")
	start := func(initial, want string) {
		t.Helper()
		t.Setenv(env, initial)
		if err := configureLinuxGPU(); err != nil {
			t.Fatal(err)
		}
		if got := os.Getenv(env); got != want {
			t.Fatalf("starting with %q: got %q, want %q", initial, got, want)
		}
	}
	start("1", "1")
	start("", "")
	if err := reg.SetBool(toggle, true); err != nil {
		t.Fatal(err)
	}
	start("1", "0")
	t.Setenv("NOCX_DISABLE_DMABUF", "1")
	start("1", "1")
	t.Setenv("NOCX_DISABLE_DMABUF", "")
	start("1", "0")
	if err := reg.Reset(toggle); err != nil {
		t.Fatal(err)
	}
	start("0", "")
}

func TestRelaunchWaiterDropsWindowGPUPolicy(t *testing.T) {
	t.Setenv("NOCX_DISABLE_DMABUF", "1")
	t.Setenv("WEBKIT_DISABLE_DMABUF_RENDERER", "0")
	t.Setenv("NOCX_GPU_TEST_KEEP", "yes")
	cmd := relaunchWaiterCommand("/app/nocx", "/app/nocx", 123)
	if cmd.Env == nil {
		t.Fatal("waiter inherits the window environment")
	}
	kept := false
	for _, entry := range cmd.Env {
		if entry == "NOCX_DISABLE_DMABUF=1" || entry == "WEBKIT_DISABLE_DMABUF_RENDERER=0" {
			t.Errorf("window GPU policy leaked to waiter: %s", entry)
		}
		if entry == "NOCX_GPU_TEST_KEEP=yes" {
			kept = true
		}
	}
	if !kept {
		t.Fatal("unrelated environment was lost")
	}
}
