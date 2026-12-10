package hostconn_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
)

func TestRepeatedAcquireDoesNotBypassRetainedBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := hostconntest.New()
		offline := errors.New("no route to host")
		carrier := &memoryCarrier{dial: func(sink hostconn.EventSink) (hostconn.Link, error) {
			sink(hostconn.Event{Kind: hostconn.Lost, Cause: hostconn.CauseLostLink})
			return nil, offline
		}}
		mgr, sup := managerOn(t, carrier, clock)
		release := sup.Retain("auto")
		defer release()
		if _, err := mgr.Acquire(t.Context(), plan()); !errors.Is(err, offline) {
			t.Fatalf("first acquire = %v, want the network error", err)
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			lease, err := mgr.Acquire(ctx, plan())
			if err == nil {
				lease.Release()
			}
			done <- err
		}()
		synctest.Wait()
		if got := carrier.dialCount(); got != 1 {
			t.Errorf("second acquire before backoff caused %d dials, want 1", got)
		}
		carrier.mu.Lock()
		carrier.dial = nil
		carrier.mu.Unlock()
		clock.Advance(time.Second)
		synctest.Wait()
		if got := carrier.dialCount(); got != 2 {
			t.Errorf("backoff should allow one retry, got %d dials", got)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("pending acquire did not join the recovered connection: %v", err)
			}
		default:
			t.Error("pending acquire did not finish after recovery")
		}
	})
}

func TestBackgroundAcquireWithoutARetainedPaneRespectsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := hostconntest.New()
		offline := errors.New("no route to host")
		carrier := &memoryCarrier{dial: func(sink hostconn.EventSink) (hostconn.Link, error) {
			sink(hostconn.Event{Kind: hostconn.Lost, Cause: hostconn.CauseLostLink})
			return nil, offline
		}}
		mgr, _ := managerOn(t, carrier, clock)
		for range 3 {
			if _, err := mgr.Acquire(t.Context(), plan()); !errors.Is(err, offline) {
				t.Fatalf("acquire while offline = %v, want the network error", err)
			}
		}
		if got := carrier.dialCount(); got != 1 {
			t.Errorf("before the backoff elapsed got %d dials, want 1", got)
		}
		clock.Advance(time.Second)
		synctest.Wait()
		beforeAcquire := carrier.dialCount()
		carrier.dial = nil
		lease, err := mgr.Acquire(t.Context(), plan())
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		if got := carrier.dialCount(); beforeAcquire != 1 || got != 2 {
			t.Errorf("got %d dials before the fresh acquire and %d after, want 1 then 2", beforeAcquire, got)
		}
	})
}

func TestRepeatedAcquireAfterAuthRejectionWaitsForExplicitReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := hostconntest.New()
		rejected := errors.New("ssh authentication failed")
		carrier := &memoryCarrier{}
		mgr, sup := managerOn(t, carrier, clock)
		other := plan()
		other.Key.Host = "working.example"
		live, err := mgr.Acquire(t.Context(), other)
		if err != nil {
			t.Fatal(err)
		}
		defer live.Release()

		carrier.dial = func(sink hostconn.EventSink) (hostconn.Link, error) {
			sink(hostconn.Event{Kind: hostconn.Refused, Cause: hostconn.CauseAuthRejected})
			return nil, rejected
		}
		release := sup.Retain("auto")
		defer release()
		for range 3 {
			if _, acquireErr := mgr.Acquire(t.Context(), plan()); !errors.Is(acquireErr, rejected) {
				t.Fatalf("acquire after rejection = %v, want the authentication error", acquireErr)
			}
		}
		clock.Advance(time.Second)
		synctest.Wait()
		if _, acquireErr := mgr.Acquire(t.Context(), plan()); !errors.Is(acquireErr, rejected) {
			t.Fatalf("acquire one second after rejection = %v, want the authentication error", acquireErr)
		}
		if got := carrier.dialCount(); got != 2 {
			t.Errorf("got %d dials, want one for each of two hosts", got)
		}
		if got := sup.Current(); got.Kind != hostconn.Failed || got.Cause != hostconn.CauseAuthRejected {
			t.Errorf("got %v, want failed(auth-rejected)", got)
		}
		reused, err := mgr.Acquire(t.Context(), other)
		if err != nil {
			t.Fatal(err)
		}
		defer reused.Release()
		if reused.Link() != live.Link() {
			t.Error("the other host lost its live connection")
		}

		carrier.dial = nil
		beforeReconnect := carrier.dialCount()
		if err := sup.RequestReconnect(sup.Facts().Seq); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := carrier.dialCount(); got != beforeReconnect+1 || sup.Current().Kind != hostconn.Connected {
			t.Errorf("explicit reconnect: %d new dials, state %v", got-beforeReconnect, sup.Current())
		}
	})
}
