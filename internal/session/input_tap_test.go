package session

// The input tap: one answer to "did a byte of the person's input reach this
// shell", asked by the open order before it may replace that shell (design
// §5.2, nocx-oalo1.8.3).

import (
	"sync"
	"testing"
	"time"
)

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
