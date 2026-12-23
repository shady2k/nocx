package harness

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestResetDuringProbePreventsLatePublication(t *testing.T) {
	r := NewProbeRunner(time.Minute)
	var slot ProbeSlot[int]
	entered := make(chan struct{})
	release := make(chan struct{})
	result := make(chan int, 1)
	go func() {
		value, _, err := ReadProbe(context.Background(), r, &slot, nil, func(context.Context) (int, error) {
			close(entered)
			<-release
			return 1, nil
		})
		if err != nil {
			result <- -1
			return
		}
		result <- value
	}()
	<-entered
	ResetProbe(r, &slot)
	close(release)
	if got := <-result; got != 1 {
		t.Fatalf("in-flight probe = %d, want its own value 1", got)
	}
	r.Lock()
	cached := slot.Cached()
	r.Unlock()
	if cached != nil {
		t.Fatalf("probe published %d into a reset slot", *cached)
	}
	value, _, err := ReadProbe(context.Background(), r, &slot, nil, func(context.Context) (int, error) { return 2, nil })
	if err != nil || value != 2 {
		t.Fatalf("replacement probe = %d, %v; want 2", value, err)
	}
}

func TestCancelRefusesAdmissionAndWaitsForAdmittedProbes(t *testing.T) {
	r := NewProbeRunner(time.Minute)
	r.Cancel()
	var admitted atomic.Int32
	if r.Go(func() { admitted.Add(1) }) {
		t.Fatal("Go admitted a probe after Cancel")
	}
	var slot ProbeSlot[int]
	if _, _, err := ReadProbe(context.Background(), r, &slot, nil, func(context.Context) (int, error) {
		admitted.Add(1)
		return 1, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadProbe after Cancel = %v, want context.Canceled", err)
	}
	r.Wait()
	if admitted.Load() != 0 {
		t.Fatalf("%d probes started after Cancel", admitted.Load())
	}
}

func TestCancelWaitsForProbeAdmittedWhileClosing(t *testing.T) {
	for range 100 {
		r := NewProbeRunner(time.Minute)
		var slot ProbeSlot[int]
		entered := make(chan struct{})
		release := make(chan struct{})
		loadDone := make(chan struct{})
		go func() {
			_, _, _ = ReadProbe(context.Background(), r, &slot, nil, func(context.Context) (int, error) {
				close(entered)
				<-release
				close(loadDone)
				return 1, nil
			})
		}()
		<-entered
		r.Cancel()
		waited := make(chan struct{})
		go func() {
			r.Wait()
			close(waited)
		}()
		select {
		case <-waited:
			t.Fatal("Wait returned while the admitted probe was still running")
		case <-time.After(time.Millisecond):
		}
		close(release)
		<-loadDone
		<-waited
	}
}
