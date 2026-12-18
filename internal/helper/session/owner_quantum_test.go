package session

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/sessionruntime"
)

// continuousRawProcess never reports EAGAIN while open. Every quantum is
// observable, and its bytes pass through the real owner/runtime ingest path.
// Unlike a finite queued script, it cannot accidentally let a drain-to-EAGAIN
// implementation escape when the test happens to stop producing.
type continuousRawProcess struct {
	*rawReaderFakeProcess
	quanta chan struct{}
	onRead func()
}

func newContinuousRawProcess() *continuousRawProcess {
	return &continuousRawProcess{rawReaderFakeProcess: newRawReaderFakeProcess(), quanta: make(chan struct{}, 1)}
}

func (p *continuousRawProcess) RawReadChunk(buf []byte) (int, bool, error) {
	p.mu.Lock()
	ended := p.eofSet
	p.mu.Unlock()
	if ended {
		return 0, false, io.EOF
	}
	if p.onRead != nil {
		p.onRead()
	}
	// Keep the screen workload small; readability, not ingest cost, is the
	// adversarial property. There is always another byte on the next read.
	buf[0] = 'A'
	select {
	case p.quanta <- struct{}{}:
	default:
	}
	return 1, false, nil
}

func (p *continuousRawProcess) awaitQuantum(t *testing.T) {
	t.Helper()
	select {
	case <-p.quanta:
	case <-time.After(hangLimit):
		t.Fatal("the owner never ingested continuous output")
	}
}

func TestContinuousReadableOutputAllowsInteractiveInputAndAccessBump(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	go owner.run()
	t.Cleanup(func() { owner.stop(false, time.Time{}) })
	proc.wake()
	proc.awaitQuantum(t)

	done, err := owner.submit(ownerItem{kind: itemIntent, intent: &pendingIntent{
		Intent: keyIntent(rt, ctrl, "Enter"), Interactive: true,
		Canonical: canonicalIntent{AccessEpoch: owner.currentAccessEpoch()},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res := awaitResult(t, done); res.Err != nil || res.State != sessionruntime.IntentStateExecuted {
		t.Fatalf("interactive input under continuous output = %+v", res)
	}
	bump, err := owner.submit(ownerItem{kind: itemAccessBump, above: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res := awaitResult(t, bump); res.Epoch != 2 {
		t.Fatalf("access bump under continuous output = %+v", res)
	}
}

func TestContinuousReadableOutputRefusesCheckedIntentWithoutCheckingOrWriting(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	defer func() { _ = proc.Close() }()
	checked := false
	done := make(chan ownerResult, 1)
	owner.pending = append(owner.pending, ownerItem{kind: itemIntent, done: done, intent: &pendingIntent{
		Intent: keyIntent(rt, ctrl, "Enter"), Interactive: true,
		Canonical: canonicalIntent{AccessEpoch: owner.currentAccessEpoch()},
		Check:     func(sessionruntime.Snapshot) error { checked = true; return nil },
	}})
	for range 7 {
		owner.advance()
		if checked || len(owner.pending) != 1 || len(done) != 0 {
			t.Fatal("checked intent resolved before the budget was exhausted")
		}
	}
	owner.advance()
	res := <-done
	if !errors.Is(res.Err, sessionruntime.ErrCompletenessUnknown) || res.BytesWritten != 0 || checked {
		t.Fatalf("checked intent = %+v, checked = %v", res, checked)
	}
	if len(proc.writtenPayloads()) != 0 {
		t.Fatal("checked intent wrote bytes")
	}
}

func TestContinuousReadableOutputRefusesPreconditionWithoutWriting(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	defer func() { _ = proc.Close() }()
	intent := keyIntent(rt, ctrl, "Enter")
	intent.Precondition = &sessionruntime.Precondition{}
	done := make(chan ownerResult, 1)
	owner.pending = append(owner.pending, ownerItem{kind: itemIntent, done: done, intent: &pendingIntent{
		Intent: intent, Interactive: true, Canonical: canonicalIntent{AccessEpoch: owner.currentAccessEpoch()},
	}})
	for range 8 {
		owner.advance()
	}
	if res := <-done; !errors.Is(res.Err, sessionruntime.ErrCompletenessUnknown) || res.BytesWritten != 0 {
		t.Fatalf("precondition intent = %+v", res)
	}
}

func TestContinuousReadableOutputRecordsRefusalAndAllowsLaterInput(t *testing.T) {
	proc := newContinuousRawProcess()
	hs, ctrl := newIntentTestSession(t, proc)
	tok := mintRegionToken(t, hs)
	first := awaitResult(t, submitIntent(t, hs, ctrl, tok, "blocked"))
	if !errors.Is(first.Err, sessionruntime.ErrCompletenessUnknown) || first.BytesWritten != 0 {
		t.Fatalf("first attempt = %+v", first)
	}
	retry := awaitResult(t, submitIntent(t, hs, ctrl, tok, "blocked"))
	if !errors.Is(retry.Err, sessionruntime.ErrCompletenessUnknown) || retry.BytesWritten != 0 {
		t.Fatalf("replayed attempt = %+v", retry)
	}
	done, err := hs.owner.submit(ownerItem{kind: itemIntent, intent: &pendingIntent{
		Intent: keyIntent(hs.runtime, ctrl, "q"), Interactive: true,
		Canonical: canonicalIntent{AccessEpoch: hs.owner.currentAccessEpoch()},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res := awaitResult(t, done); res.Err != nil || res.State != sessionruntime.IntentStateExecuted {
		t.Fatalf("later input = %+v", res)
	}
	if got := proc.writtenPayloads(); len(got) != 1 || string(got[0]) != "q" {
		t.Fatalf("writes = %q, want only q", got)
	}
}

func TestCheckedHeadAcceptsBarrierOnLastRead(t *testing.T) {
	proc := newRawReaderFakeProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	defer func() { _ = proc.Close() }()
	for range 7 {
		proc.produce([]byte("x"))
	}
	checked := false
	done := make(chan ownerResult, 1)
	owner.pending = append(owner.pending, ownerItem{kind: itemIntent, done: done, intent: &pendingIntent{
		Intent: keyIntent(rt, ctrl, "Enter"), Interactive: true,
		Canonical: canonicalIntent{AccessEpoch: owner.currentAccessEpoch()},
		Check:     func(sessionruntime.Snapshot) error { checked = true; return errors.New("checked") },
	}})
	for range 7 {
		owner.advance()
	}
	if checked || len(done) != 0 {
		t.Fatal("checked before the last read")
	}
	owner.advance()
	if !checked || (<-done).Err == nil {
		t.Fatal("last read barrier did not run the check")
	}
}

func TestCheckedHeadWaitsForEveryReadableChunkAndEAGAIN(t *testing.T) {
	proc := newRawReaderFakeProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	defer func() { _ = proc.Close() }()
	proc.produce(bytes.Repeat([]byte("x"), pageSize))
	proc.produce([]byte("\r\nLAST-READABLE-CHUNK"))
	checked := false
	done := make(chan ownerResult, 1)
	owner.pending = append(owner.pending, ownerItem{kind: itemIntent, done: done, intent: &pendingIntent{
		Intent: keyIntent(rt, ctrl, "Enter"), Interactive: true,
		Canonical: canonicalIntent{AccessEpoch: owner.currentAccessEpoch()},
		Check: func(s sessionruntime.Snapshot) error {
			checked = true
			if !bytes.Contains(s.Screen, []byte("LAST-READABLE-CHUNK")) {
				t.Error("check did not see the last readable chunk")
			}
			return errors.New("test refuses the write after checking")
		},
	}})
	owner.advance()
	if checked || len(owner.pending) != 1 {
		t.Fatal("checked head did not remain queued after the first quantum")
	}
	owner.advance()
	if checked || len(owner.pending) != 1 {
		t.Fatal("positive data was mistaken for an EAGAIN barrier")
	}
	owner.advance()
	if !checked || len(owner.pending) != 0 {
		t.Fatal("checked head did not resolve after the actual read barrier")
	}
	if res := <-done; res.State != sessionruntime.IntentStateRefused {
		t.Fatalf("checked head = %+v", res)
	}
}

func TestContinuousReadableOutputDoesNotPreventStop(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, _ := newTestOwner(t, proc)
	go owner.run()
	proc.wake()
	proc.awaitQuantum(t)
	stopped := make(chan struct{})
	go func() { owner.stop(false, time.Time{}); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(hangLimit):
		t.Fatal("continuous readability prevented owner stop/detach")
	}
}

func TestContinuousReadableOutputRevokesQueuedCheckedIntent(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	defer func() { _ = proc.Close() }()
	hs := &hostSession{owner: owner, runtime: rt, now: time.Now}
	hs.tokens = newTokenBook(rt.Incarnation(), time.Now)
	owner.SetTokens(hs.tokens)
	tok := mintRegionToken(t, hs)
	done := submitIntent(t, hs, ctrl, tok, "must-not-write")
	owner.dispatchIncoming(<-owner.incoming)
	reads := 0
	var bump <-chan ownerResult
	proc.onRead = func() {
		reads++
		if reads == 8 {
			var err error
			bump, err = owner.submit(ownerItem{kind: itemAccessBump, above: tok.AccessEpoch})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 8 {
		owner.advance()
	}
	if reads != 8 || bump == nil || len(done) != 0 {
		t.Fatalf("last quantum: reads=%d, bump queued=%v, resolved=%v", reads, bump != nil, len(done) != 0)
	}
	owner.dispatchIncoming(<-owner.incoming)
	if res := awaitResult(t, bump); res.Epoch != tok.AccessEpoch+1 {
		t.Fatalf("bump = %+v", res)
	}
	if res := awaitResult(t, done); !errors.Is(res.Err, errAccessRevoked) || res.BytesWritten != 0 {
		t.Fatalf("queued intent = %+v, want access_revoked and zero bytes", res)
	}
	if got := proc.writtenPayloads(); len(got) != 0 {
		t.Fatalf("revoked checked intent wrote %q", got)
	}
	if state, _ := hs.tokens.Status(tok.ID); state != "recorded" {
		t.Fatalf("revoked token state = %q", state)
	}
}

func TestContinuousReadableOutputRefusesTokenOnlyWithoutWriting(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	defer func() { _ = proc.Close() }()
	hs := &hostSession{owner: owner, runtime: rt, now: time.Now}
	hs.tokens = newTokenBook(rt.Incarnation(), time.Now)
	owner.SetTokens(hs.tokens)
	tok := mintRegionToken(t, hs)
	done := make(chan ownerResult, 1)
	owner.pending = append(owner.pending, ownerItem{kind: itemIntent, done: done, intent: &pendingIntent{
		Intent: keyIntent(rt, ctrl, "Enter"), Interactive: true, Token: tok,
		Canonical: canonicalIntent{AccessEpoch: tok.AccessEpoch},
	}})
	for range 8 {
		owner.advance()
	}
	if res := <-done; !errors.Is(res.Err, sessionruntime.ErrCompletenessUnknown) || res.BytesWritten != 0 {
		t.Fatalf("token-only intent = %+v", res)
	}
	if got := proc.writtenPayloads(); len(got) != 0 {
		t.Fatalf("token-only intent wrote %q", got)
	}
	if state, _ := hs.tokens.Status(tok.ID); state != "recorded" {
		t.Fatalf("token state = %q", state)
	}
}

func TestContinuousReadableOutputAllowsWriterDetach(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, _ := newTestOwner(t, proc)
	entered, release := proc.blockNextWrite()
	defer release()
	go owner.run()
	t.Cleanup(func() { owner.stop(false, time.Time{}) })
	proc.wake()
	proc.awaitQuantum(t)
	done, err := owner.submit(ownerItem{kind: itemClientFrame, payload: []byte("held")})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(hangLimit):
		t.Fatal("the writer never entered the held write")
	}
	owner.triggerDetach()
	if res := awaitResult(t, done); !errors.Is(res.Err, errDeliveryUnknown) {
		t.Fatalf("detached write = %+v", res)
	}
	if !owner.writerDetached() {
		t.Fatal("continuous readability prevented writer detach")
	}
}

func TestOwnerAdmissionRemainsBoundedAfterIncomingMovesToPending(t *testing.T) {
	proc := newRawReaderFakeProcess()
	owner, _ := newTestOwner(t, proc)
	defer func() { _ = proc.Close() }()
	var results []<-chan ownerResult
	for i := range intentQueueMax {
		done, err := owner.submit(ownerItem{kind: itemClientFrame, payload: []byte("queued")})
		if err != nil {
			t.Fatalf("submit %d: %v", i, err)
		}
		results = append(results, done)
		owner.dispatchIncoming(<-owner.incoming)
	}
	if _, err := owner.submit(ownerItem{kind: itemClientFrame, payload: []byte("overflow")}); !errors.Is(err, errBusy) {
		t.Fatalf("admission beyond the pending bound = %v, want busy", err)
	}
	owner.beginClosing()
	for _, done := range results {
		if res := <-done; res.State != sessionruntime.IntentStateCancelled {
			t.Fatalf("queued result = %+v", res)
		}
	}
}

func TestSaturatedOwnerStillAdmitsRevocationAndRefusesQueuedTokens(t *testing.T) {
	proc := newRawReaderFakeProcess()
	owner, rt := newTestOwner(t, proc)
	defer func() { _ = proc.Close() }()
	ctrl := grantAgent(t, rt)
	hs := &hostSession{owner: owner, runtime: rt, now: time.Now}
	hs.tokens = newTokenBook(rt.Incarnation(), time.Now)
	owner.SetTokens(hs.tokens)
	var results []<-chan ownerResult
	var tokens []Token
	for range intentQueueMax {
		tok := mintRegionToken(t, hs)
		results = append(results, submitIntent(t, hs, ctrl, tok, "must-not-write"))
		tokens = append(tokens, tok)
		owner.dispatchIncoming(<-owner.incoming)
	}
	bump, err := owner.submit(ownerItem{kind: itemAccessBump, above: 1})
	if err != nil {
		t.Fatalf("revocation rejected behind saturated pending input: %v", err)
	}
	owner.dispatchIncoming(<-owner.incoming)
	if res := awaitResult(t, bump); res.Epoch != 2 {
		t.Fatalf("revocation result = %+v", res)
	}
	for i, done := range results {
		if res := awaitResult(t, done); !errors.Is(res.Err, errAccessRevoked) {
			t.Fatalf("queued intent %d = %+v", i, res)
		}
		if state, _ := hs.tokens.Status(tokens[i].ID); state != "recorded" {
			t.Fatalf("queued token %d state = %q", i, state)
		}
	}
	if got := proc.writtenPayloads(); len(got) != 0 {
		t.Fatalf("revoked queued intents wrote %q", got)
	}
}

func TestRefilledIncomingRevocationPrecedesPendingTokenCommit(t *testing.T) {
	proc := newRawReaderFakeProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	hs := &hostSession{owner: owner, runtime: rt, now: time.Now}
	hs.tokens = newTokenBook(rt.Incarnation(), time.Now)
	owner.SetTokens(hs.tokens)

	deniedTok := mintRegionToken(t, hs)
	denied := ownerItem{kind: itemIntent, intent: &pendingIntent{
		Intent: sessionruntime.Intent{
			At: deniedTok.At, Under: ctrl.Epoch, By: ctrl.Holder,
			Kind: sessionruntime.IntentKindKey, Payload: []byte("Enter"),
		},
		Check:     checkToken(deniedTok),
		Token:     deniedTok,
		Canonical: canonicalIntent{Kind: sessionruntime.IntentKindKey, Payload: []byte("Enter"), AccessEpoch: deniedTok.AccessEpoch},
	}}

	tok := mintRegionToken(t, hs)
	victim := submitIntent(t, hs, ctrl, tok, "must-not-write")
	owner.dispatchIncoming(<-owner.incoming)

	for range intentQueueMax - 1 {
		if _, err := owner.submit(denied); err != nil {
			t.Fatal(err)
		}
	}
	var bump <-chan ownerResult
	receipts := 0
	hs.tokens.now = func() time.Time {
		receipts++
		if receipts == 2 {
			// Receipt one refunded a slot; refill without exceeding the
			// ordinary admission bound or the incoming channel capacity.
			if _, err := owner.submit(denied); err != nil {
				t.Errorf("refilling incoming: %v", err)
			}
		}
		if receipts == intentQueueMax {
			var err error
			bump, err = owner.submit(ownerItem{kind: itemAccessBump, above: 1})
			if err != nil {
				t.Errorf("queueing revocation at the dispatch boundary: %v", err)
			}
		}
		return deniedTok.ExpiresAt.Add(time.Second)
	}
	go owner.run()
	t.Cleanup(func() { owner.stop(false, time.Time{}) })
	if res := awaitResult(t, victim); !errors.Is(res.Err, errAccessRevoked) {
		t.Fatalf("pending token advanced ahead of queued revocation: %+v", res)
	}
	if bump == nil {
		t.Fatal("the receipt-boundary revocation was never queued")
	}
	if res := awaitResult(t, bump); res.Epoch != 2 {
		t.Fatalf("receipt-boundary revocation = %+v", res)
	}
	if got := proc.writtenPayloads(); len(got) != 0 {
		t.Fatalf("pending token wrote before queued revocation: %q", got)
	}
}

func TestRefillingReceiptRefusalsStillIngestsLocalOutput(t *testing.T) {
	proc := newContinuousRawProcess()
	owner, rt := newTestOwner(t, proc)
	ctrl := grantAgent(t, rt)
	hs := &hostSession{owner: owner, runtime: rt, now: time.Now}
	hs.tokens = newTokenBook(rt.Incarnation(), time.Now)
	owner.SetTokens(hs.tokens)

	deniedTok := mintRegionToken(t, hs)
	denied := ownerItem{kind: itemIntent, intent: &pendingIntent{
		Intent: sessionruntime.Intent{
			At: deniedTok.At, Under: ctrl.Epoch, By: ctrl.Holder,
			Kind: sessionruntime.IntentKindKey, Payload: []byte("Enter"),
		},
		Check:     checkToken(deniedTok),
		Token:     deniedTok,
		Canonical: canonicalIntent{Kind: sessionruntime.IntentKindKey, Payload: []byte("Enter"), AccessEpoch: deniedTok.AccessEpoch},
	}}

	for range intentQueueMax {
		if _, err := owner.submit(denied); err != nil {
			t.Fatal(err)
		}
	}
	receipts := 0
	hs.tokens.now = func() time.Time {
		receipts++
		if receipts > 1 {
			// Refill from the previous receipt's refunded slot. Incoming
			// stays nonempty without ever exceeding admission capacity.
			if _, err := owner.submit(denied); err != nil && !errors.Is(err, errOwnerClosing) {
				t.Errorf("refilling denied input: %v", err)
			}
		}
		return deniedTok.ExpiresAt.Add(time.Second)
	}
	changed := owner.win.changed()
	proc.wake()
	go owner.run()
	t.Cleanup(func() { owner.stop(false, time.Time{}) })
	select {
	case <-changed:
	case <-time.After(hangLimit):
		t.Fatal("refilled receipt refusals starved local output ingest")
	}
	if !bytes.Contains(rt.Snapshot().Screen, []byte("A")) {
		t.Fatal("local output was not ingested into the screen")
	}
}
