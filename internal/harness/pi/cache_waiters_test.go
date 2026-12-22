package pi

import (
	"context"
	"errors"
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
