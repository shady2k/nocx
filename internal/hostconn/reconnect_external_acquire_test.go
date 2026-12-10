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

func TestBackgroundAcquireAfterALiveLinkBreaksBacksOffOnlyAfterADialFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := hostconntest.New()
		carrier := &memoryCarrier{}
		mgr, sup := managerOn(t, carrier, clock)
		first, err := mgr.Acquire(t.Context(), plan())
		if err != nil {
			t.Fatal(err)
		}
		defer first.Release()
		endMemoryLink(first.Link(), errors.New("network dropped"))
		synctest.Wait()
		if state := sup.Current(); state.Kind != hostconn.Reconnecting {
			t.Fatalf("after transport loss: %v, want reconnecting", state)
		}
		offline := errors.New("no route to host")
		carrier.dial = func(sink hostconn.EventSink) (hostconn.Link, error) {
			sink(hostconn.Event{Kind: hostconn.Lost, Cause: hostconn.CauseLostLink})
			return nil, offline
		}
		for range 3 {
			if _, retryErr := mgr.Acquire(t.Context(), plan()); !errors.Is(retryErr, offline) {
				t.Fatalf("acquire after link loss = %v, want the replacement dial's error", retryErr)
			}
		}
		if got := carrier.dialCount(); got != 2 {
			t.Errorf("before backoff elapsed got %d dials, want the original dial and one failed replacement", got)
		}
		clock.Advance(2 * time.Second)
		carrier.dial = nil
		recovered, err := mgr.Acquire(t.Context(), plan())
		if err != nil {
			t.Fatal(err)
		}
		defer recovered.Release()
		if got := carrier.dialCount(); got != 3 || recovered.Link() == first.Link() {
			t.Errorf("after backoff got %d dials, want 3 and a fresh link", got)
		}
	})
}

func TestBackgroundAcquireAfterAuthRejectionRespectsCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := hostconntest.New()
		rejected := errors.New("agent: failed to sign challenge")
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
		for range 10 {
			if _, acquireErr := mgr.Acquire(t.Context(), plan()); !errors.Is(acquireErr, rejected) {
				t.Fatalf("acquire while the agent refuses = %v", acquireErr)
			}
			clock.Advance(400 * time.Millisecond)
		}
		if got := sup.Current(); got.Kind != hostconn.Failed || got.Cause != hostconn.CauseAuthRejected {
			t.Errorf("got %v, want failed(auth-rejected)", got)
		}
		reused, err := mgr.Acquire(t.Context(), other)
		if err != nil {
			t.Fatal(err)
		}
		defer reused.Release()
		if got := carrier.dialCount(); got != 2 || reused.Link() != live.Link() {
			t.Errorf("during cooldown got %d dials, want one per host and the working link reused", got)
		}

		clock.Advance(time.Second)
		synctest.Wait()
		if got := carrier.dialCount(); got != 2 {
			t.Errorf("cooldown expiry started an unattended dial: %d dials, want 2", got)
		}
		carrier.dial = nil
		recovered, err := mgr.Acquire(t.Context(), plan())
		if err != nil {
			t.Fatal(err)
		}
		defer recovered.Release()
		if got := carrier.dialCount(); got != 3 || sup.Current().Kind != hostconn.Connected {
			t.Errorf("after cooldown got %d dials and %v, want 3 and connected", got, sup.Current())
		}
	})
}

func TestNewRetainDoesNotLiftAuthCooldownUntilDial(t *testing.T) {
	clock := hostconntest.New()
	rejected := errors.New("ssh authentication failed")
	carrier := &memoryCarrier{dial: func(sink hostconn.EventSink) (hostconn.Link, error) {
		sink(hostconn.Event{Kind: hostconn.Refused, Cause: hostconn.CauseAuthRejected})
		return nil, rejected
	}}
	mgr, sup := managerOn(t, carrier, clock)
	if _, err := mgr.Acquire(t.Context(), plan()); !errors.Is(err, rejected) {
		t.Fatal(err)
	}
	release := sup.Retain("auto")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := mgr.Acquire(ctx, plan()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled pane acquire = %v, want context.Canceled", err)
	}
	release()
	if _, err := mgr.Acquire(t.Context(), plan()); !errors.Is(err, rejected) {
		t.Fatalf("background acquire = %v, want the outstanding refusal", err)
	}
	if got := carrier.dialCount(); got != 1 {
		t.Errorf("cancelled hold lifted cooldown: %d dials, want 1", got)
	}

	release = sup.Retain("auto")
	defer release()
	carrier.dial = nil
	lease, err := mgr.Acquire(t.Context(), plan())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if got := carrier.dialCount(); got != 2 || sup.Current().Kind != hostconn.Connected {
		t.Errorf("a new pane got %d dials and %v, want 2 and connected", got, sup.Current())
	}
}

func TestCancelledRetainedDialPreservesAuthCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := hostconntest.New()
		rejected := errors.New("ssh authentication failed")
		carrier := &memoryCarrier{dial: func(sink hostconn.EventSink) (hostconn.Link, error) {
			sink(hostconn.Event{Kind: hostconn.Refused, Cause: hostconn.CauseAuthRejected})
			return nil, rejected
		}}
		mgr, sup := managerOn(t, carrier, clock)
		if _, err := mgr.Acquire(t.Context(), plan()); !errors.Is(err, rejected) {
			t.Fatal(err)
		}
		release := sup.Retain("auto")
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		carrier.dial = func(hostconn.EventSink) (hostconn.Link, error) {
			cancel()
			return nil, ctx.Err()
		}
		if _, err := mgr.Acquire(ctx, plan()); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled dial = %v, want context.Canceled", err)
		}
		release()
		if _, err := mgr.Acquire(t.Context(), plan()); !errors.Is(err, rejected) {
			t.Errorf("background acquire = %v, want the outstanding refusal", err)
		}
		if got := carrier.dialCount(); got != 2 {
			t.Errorf("cancelled dial lifted cooldown: %d dials, want 2", got)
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
