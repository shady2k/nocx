package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// THE HOLD'S NAME IS THE MACHINE'S NAME, so two daemons starting at once must
// land on ONE lock: a second name is a second lock, and a retirement holding
// the first would then rename a directory the daemon on the second is
// executing from — the guarantee the hold exists to give (3b251f7de, and the
// first-start race in contentkey under it, nocx-8y0f5 review).
//
// The starters share no state, only the run directory and the id file in it,
// so this is the boundary the finding was about rather than a unit of one
// function: everything below the call is the real lock on the real path.
func TestConcurrentStartsTakeOneGenerationHold(t *testing.T) {
	home := t.TempDir()
	runDir := filepath.Join(home, ".nocx", "run")
	generation := filepath.Join(home, ".nocx", "helper", "51-linux-amd64-"+strings.Repeat("c", 64))
	exe := deploy.InstalledBinary(generation)
	if err := os.MkdirAll(generation, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	const starters = 16
	var (
		holds = make([]*os.File, starters)
		errs  = make([]error, starters)
		wg    sync.WaitGroup
		start = make(chan struct{})
	)
	for i := 0; i < starters; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			holds[i], errs[i] = holdServingGeneration(runDir, exe)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := range holds {
		if errs[i] != nil || holds[i] == nil {
			t.Fatalf("starter %d: hold = %v, err = %v", i, holds[i], errs[i])
		}
		t.Cleanup(func() { _ = holds[i].Close() })
	}
	for i := 1; i < starters; i++ {
		if holds[i].Name() != holds[0].Name() {
			t.Fatalf("two starts took two locks: %q and %q — a retirement under one can rename what the other is executing",
				holds[0].Name(), holds[i].Name())
		}
	}

	entries, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatal(err)
	}
	var namespaces []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "hold-") {
			namespaces = append(namespaces, entry.Name())
		}
	}
	if len(namespaces) != 1 {
		t.Fatalf("concurrent starts named %d hold namespaces (%v), want 1", len(namespaces), namespaces)
	}
	if got := filepath.Join(runDir, namespaces[0]); filepath.Dir(holds[0].Name()) != got {
		t.Fatalf("the hold lives at %q, not in the one namespace %q", holds[0].Name(), got)
	}
}

// A HOST THAT NAMES ITSELF IS NOT EVERY HOST. Which identity the hold uses is
// the machine's answer, so a test on a runner with /etc/machine-id only ever
// exercises the path that never failed; the whole of nocx-8y0f5 is the other
// one. Here the identity is what such a machine mints, and the lock must be
// named from it — one name, derived from the id, not from the host's own.
func TestGenerationHoldTakesTheMintedIdentityOfAHostThatReportsNone(t *testing.T) {
	home := t.TempDir()
	runDir := filepath.Join(home, ".nocx", "run")
	generation := filepath.Join(home, ".nocx", "helper", "51-linux-amd64-"+strings.Repeat("d", 64))
	exe := deploy.InstalledBinary(generation)
	if err := os.MkdirAll(generation, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// The id a container's own .nocx/run/machine.id holds — never the one this
	// host reports.
	const minted = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	restore := holdMachineIdentity
	holdMachineIdentity = func(string) (string, error) { return minted, nil }
	t.Cleanup(func() { holdMachineIdentity = restore })

	hold, err := holdServingGeneration(runDir, exe)
	if err != nil || hold == nil {
		t.Fatalf("hold on a host with no identity of its own = %v, %v", hold, err)
	}
	t.Cleanup(func() { _ = hold.Close() })

	namespace := fmt.Sprintf("hold-%x", sha256.Sum256([]byte(minted)))
	want := filepath.Join(runDir, namespace, filepath.Base(generation)+".lock")
	if hold.Name() != want {
		t.Fatalf("hold lives at %q, want %q — the lock is not named from the minted id", hold.Name(), want)
	}
}
