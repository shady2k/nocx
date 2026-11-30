package session

// The input tap: one answer to "did a byte of the person's input reach this
// shell", asked by the open order before it may replace that shell (design
// §5.2, nocx-oalo1.8.3).

import (
	"sync"
	"testing"
	"time"
)

type observedGate struct {
	mu      sync.Mutex
	attempt chan struct{}
}

func (g *observedGate) Lock()   { close(g.attempt); g.mu.Lock() }
func (g *observedGate) Unlock() { g.mu.Unlock() }

func TestQueuedInputIsDiscardedAfterSessionEnds(t *testing.T) {
	ch := newRecordingChannel()
	reg, sess := openWith(t, ch)
	gate := &observedGate{attempt: make(chan struct{})}
	setter, ok := sess.(interface{ SetInputGate(sync.Locker) })
	if !ok {
		t.Fatalf("the session does not accept an input gate: %T", sess)
	}
	setter.SetInputGate(gate)
	gate.mu.Lock()
	settled := make(chan bool, 1)
	if !sess.EnqueueInputIf([]byte("x"), func() bool { return true }, func(written bool, _ error) { settled <- written }) {
		t.Fatal("enqueue refused")
	}
	select {
	case <-gate.attempt:
	case <-time.After(5 * time.Second):
		t.Fatal("input did not acquire gate")
	}
	_ = reg.Close(sess.ID())
	gate.mu.Unlock()
	select {
	case written := <-settled:
		if written {
			t.Fatal("input was written after close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("input did not settle")
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if len(ch.got) != 0 {
		t.Fatal("closed session received input")
	}
}

func TestTheInputTapSeesEveryByteTheChannelTook(t *testing.T) {
	ch := newRecordingChannel()
	reg, sess := openWith(t, ch)
	defer func() { _ = reg.Close(sess.ID()) }()

	var mu sync.Mutex
	var bytes int
	tapped := make(chan struct{}, 1)
	tapper, ok := sess.(interface{ SetInputTap(func(int)) })
	if !ok {
		t.Fatal("a real session does not answer SetInputTap")
	}
	tapper.SetInputTap(func(n int) {
		mu.Lock()
		bytes += n
		mu.Unlock()
		select {
		case tapped <- struct{}{}:
		default:
		}
	})

	// The transport's own path (EnqueueWrite) and a caller's blocking Write
	// both reach the channel through the same write loop, so both are seen.
	if !sess.EnqueueWrite([]byte("abc")) {
		t.Fatal("EnqueueWrite refused a queue with room")
	}
	waitForFrames(t, ch, 1)
	if _, err := sess.Write([]byte("de")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	waitForFrames(t, ch, 2)

	deadline := time.After(5 * time.Second)
	want := len("abcde")
	for {
		mu.Lock()
		got := bytes
		mu.Unlock()
		if got == want {
			return
		}
		if got > want {
			t.Fatalf("the tap counted %d bytes, want %d", got, want)
		}
		select {
		case <-tapped:
		case <-deadline:
			t.Fatalf("the tap counted %d bytes, want %d", got, want)
		}
	}
}

func TestTheInputTapCountsNothingWhenTheConditionRefusedTheWrite(t *testing.T) {
	ch := newRecordingChannel()
	reg, sess := openWith(t, ch)
	defer func() { _ = reg.Close(sess.ID()) }()

	var observations int
	tapper, ok := sess.(interface{ SetInputTap(func(int)) })
	if !ok {
		t.Fatalf("the session is %T, which offers no input tap; the order asks its shells whether a byte reached them", sess)
	}
	tapper.SetInputTap(func(int) { observations++ })

	settled := make(chan bool, 1)
	if !sess.EnqueueInputIf([]byte("x"), func() bool { return false }, func(written bool, err error) {
		settled <- written
	}) {
		t.Fatal("EnqueueInputIf refused a queue with room")
	}
	select {
	case written := <-settled:
		if written {
			t.Fatal("the condition was false at the write, so nothing may have been written")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the queued payload was never settled")
	}
	if observations != 0 {
		t.Fatalf("the tap was told about %d writes that the condition discarded", observations)
	}
}
