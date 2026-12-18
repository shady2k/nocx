package session

import (
	"bytes"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/sessionruntime"
)

func TestReviewCheckedIntentNeedsActualEAGAINBeforeCommit(t *testing.T) {
	proc := newRawReaderFakeProcess()
	defer func() { _ = proc.Close() }()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	proc.produce(bytes.Repeat([]byte("x"), pageSize))
	proc.produce([]byte("\r\nTAIL-AT-BARRIER"))
	checked := 0
	refusal := errors.New("test refuses after observing the true barrier")
	done, err := owner.submit(ownerItem{kind: itemIntent, intent: &pendingIntent{
		Intent: keyIntent(rt, ctrl, "Enter"), Interactive: true,
		Canonical: canonicalIntent{AccessEpoch: owner.currentAccessEpoch()},
		Check: func(s sessionruntime.Snapshot) error {
			checked++
			if !bytes.Contains(s.Screen, []byte("TAIL-AT-BARRIER")) {
				t.Error("conditional check omitted the final readable quantum")
			}
			return refusal
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	owner.dispatchIncoming(<-owner.incoming)
	for turn := 1; turn <= 2; turn++ {
		owner.advance()
		if checked != 0 || len(owner.pending) != 1 {
			t.Fatalf("turn %d committed on data rather than EAGAIN: checks=%d, pending=%d", turn, checked, len(owner.pending))
		}
		select {
		case res := <-done:
			t.Fatalf("turn %d settled before the read barrier: %+v", turn, res)
		default:
		}
	}
	owner.advance()
	if checked != 1 || len(owner.pending) != 0 {
		t.Fatalf("actual EAGAIN did not commit exactly once: checks=%d, pending=%d", checked, len(owner.pending))
	}
	if res := awaitResult(t, done); !errors.Is(res.Err, refusal) || res.BytesWritten != 0 {
		t.Fatalf("barrier-gated intent = %+v", res)
	}
	if got := proc.writtenPayloads(); len(got) != 0 {
		t.Fatalf("refused conditional intent wrote %q", got)
	}
}
