package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestProbeCancelledLastWaiterCannotOverwriteReplacement(t *testing.T) {
	c := newTestConnector(t, t.TempDir(), nil)
	var slot harness.ProbeSlot[int]
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, _, err := readProbe(ctx, c, &slot, nil, func(ctx context.Context) (int, error) {
			close(entered)
			<-ctx.Done()
			close(cancelled)
			<-release
			return 1, nil
		})
		result <- err
	}()
	<-entered
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	waittest.WaitFor(t, "last waiter cancels probe", func() bool {
		select {
		case <-cancelled:
			return true
		default:
			return false
		}
	})
	v, _, err := readProbe(context.Background(), c, &slot, nil, func(context.Context) (int, error) { return 2, nil })
	if err != nil || v != 2 {
		t.Fatalf("replacement: %d %v", v, err)
	}
	finish()
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if slot.Cached() == nil || *slot.Cached() != 2 {
		t.Fatal("old probe overwrote replacement")
	}
}

func TestProbeOneOfTwoWaitersCancels(t *testing.T) {
	c := newTestConnector(t, t.TempDir(), nil)
	var slot harness.ProbeSlot[int]
	entered := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	load := func(ctx context.Context) (int, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-release:
			return 7, nil
		}
	}
	go func() { _, _, err := readProbe(ctx, c, &slot, nil, load); first <- err }()
	<-entered
	second := make(chan int, 1)
	go func() { v, _, _ := readProbe(context.Background(), c, &slot, nil, load); second <- v }()
	// Observe registration under the same mutex that protects the flight.
	waittest.WaitFor(t, "both waiters join the probe", func() bool {
		c.probes.Lock()
		defer c.probes.Unlock()
		return slot.Waiters() == 2
	})
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	finish()
	if v := <-second; v != 7 {
		t.Fatalf("remaining waiter: %d", v)
	}
}

func TestInvalidateModelAuthDuringCatalogueProbeDoesNotPublishStaleResult(t *testing.T) {
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	script := `#!/bin/sh
if [ ! -f "$RELEASE" ]; then
 : > "$STARTED"
 while [ ! -f "$RELEASE" ]; do sleep 0.01; done
 id=one
else
 id=two
fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"%s"}]}}\n' "$id" ;;
 *get_state*) printf '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"%s"}}}\n' "$id" ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // fixture executable
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "STARTED=" + started, "RELEASE=" + release})
	first := make(chan error, 1)
	go func() {
		models, err := c.Models(context.Background())
		if err == nil && (len(models) != 1 || models[0].ID != "fixture/one") {
			err = errors.New("first probe did not return fixture/one")
		}
		first <- err
	}()
	waittest.WaitFor(t, "first catalogue probe reaches fixture", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	// Saving a model retires the cached catalogue while this probe is mid-run.
	c.InvalidateModelAuth("fixture/one")
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	gen := c.currentGeneration()
	c.probes.Lock()
	cached := gen.catalogue.Cached()
	c.probes.Unlock()
	if cached != nil {
		t.Fatalf("retired probe published a cached catalogue: %+v", cached.models)
	}
	models, err := c.Models(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "fixture/two" {
		t.Fatalf("catalogue after saving a model = %+v, %v; want fresh fixture/two", models, err)
	}
}
