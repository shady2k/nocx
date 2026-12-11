package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/helper/deploy"
)

func TestGenerationHoldProtectsCanonicalPathUntilTheDaemonReleasesIt(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".nocx", "helper")
	name := "51-linux-amd64-" + strings.Repeat("b", 64)
	generation := filepath.Join(root, name)
	tombstone := filepath.Join(root, ".retired-"+name+"-1234567890abcdef")
	exe := deploy.InstalledBinary(generation)
	if err := os.MkdirAll(generation, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	runDir := filepath.Join(home, ".nocx", "run")
	hold, err := holdServingGeneration(runDir, exe)
	if err != nil || hold == nil {
		t.Fatalf("daemon hold = %v, %v", hold, err)
	}
	t.Cleanup(func() { _ = hold.Close() })
	if err := retireGeneration(runDir, exe, generation, tombstone); !errors.Is(err, errGenerationHeld) {
		t.Fatalf("retire a held generation: %v", err)
	}
	if _, err := os.Stat(exe); err != nil {
		t.Fatalf("held executable disappeared: %v", err)
	}
	if err := hold.Close(); err != nil {
		t.Fatal(err)
	}
	if err := retireGeneration(runDir, exe, generation, tombstone); err != nil {
		t.Fatalf("retire an idle generation: %v", err)
	}
	if _, err := os.Stat(exe); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old executable status after retirement: %v", err)
	}
	if _, err := holdServingGeneration(runDir, filepath.Join(tombstone, filepath.Base(exe))); err == nil {
		t.Fatal("a retired generation could start its daemon")
	}
}
