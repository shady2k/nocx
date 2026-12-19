package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
)

type failingEndChannel struct{ *exitEndableChannel }

func (c *failingEndChannel) EndSession(context.Context) error {
	return errors.New("helper termination refused")
}

type gatedNaturalEndChannel struct {
	*exitEndableChannel
	started chan struct{}
	release chan struct{}
}

func (c *gatedNaturalEndChannel) EndSession(ctx context.Context) error {
	close(c.started)
	<-c.release
	return c.exitEndableChannel.EndSession(ctx)
}

type hostedCloseOpener struct {
	reg *session.Reg
	ch  session.Channel
}

func (o hostedCloseOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	sess, err := o.reg.Adopt(ctx, cfg, session.ID("0123456789abcdef0123456789abcdef"), o.ch)
	return HostedSessionOpen{Session: sess}, true, err
}

func TestCloseReportsHelperTerminationFailureAfterCleanup(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	ws := NewWSServer(logger, reg, WithHelperSessionOpener(hostedCloseOpener{reg, &failingEndChannel{newExitEndableChannel()}}))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	opened := jsonrpcCall(t, conn, "open", map[string]any{"cols": 80, "rows": 24, "paneId": helperOpenPane})
	var result struct {
		SessionID string `json:"sessionId"`
	}
	decodeJSONRPCResult(t, opened, &result)
	awaitSubscriber(t, ws, session.ID(result.SessionID))
	response := jsonrpcCall(t, conn, "close", map[string]any{"sessionId": result.SessionID})
	var answer struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(response, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Error == nil || answer.Error.Code != -32603 {
		t.Fatalf("termination failure must be reported, got %s", response)
	}
	if _, err := reg.Get(session.ID(result.SessionID)); err == nil {
		t.Fatal("failed termination left coordinator registry claim alive")
	}
}

func TestCloseAfterNaturalExitOverTheWire(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	ch := &gatedNaturalEndChannel{newExitEndableChannel(), make(chan struct{}), make(chan struct{})}
	ws := NewWSServer(logger, reg, WithHelperSessionOpener(hostedCloseOpener{reg: reg, ch: ch}))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	owner := connectWS(t, ws)
	t.Cleanup(func() { _ = owner.Close() })
	other := connectWS(t, ws)
	t.Cleanup(func() { _ = other.Close() })
	release := sync.OnceFunc(func() { close(ch.release) })
	t.Cleanup(release)

	opened := jsonrpcCall(t, owner, "open", map[string]any{"cols": 80, "rows": 24, "paneId": helperOpenPane})
	var result struct {
		SessionID string `json:"sessionId"`
	}
	decodeJSONRPCResult(t, opened, &result)
	awaitSubscriber(t, ws, session.ID(result.SessionID))
	ch.exitAt(&fakeHelperExitStatus{code: 7})
	select {
	case <-ch.started:
	case <-t.Context().Done():
		t.Fatal("test cancelled before the helper received EndSession")
	case <-time.After(wantWithin):
		t.Fatal("the helper did not receive EndSession")
	}
	params := map[string]any{"sessionId": result.SessionID}
	schema := loadSchema(t, "close.schema.json")
	assertClosed := func(id int) {
		t.Helper()
		response := jsonrpcCallWithID(t, owner, "close", params, id)
		var answer jsonrpcResponse
		if err := json.Unmarshal(response, &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Error != nil {
			t.Fatalf("the owner could not close its exited session: %+v", answer.Error)
		}
		validateJSON(t, schema, answer.Result, "close after natural exit")
	}
	// The registry has retired the session and the helper still holds
	// teardown, so the renderer has yet to receive the exit notification.
	assertClosed(2)
	release()
	var notice exitNotificationParams
	if err := json.Unmarshal(readNotification(t, owner, "exit", wantWithin), &notice); err != nil {
		t.Fatal(err)
	}
	if notice.SessionID != result.SessionID || notice.Cause != "exited" {
		t.Fatalf("exit = %+v, want natural exit of %s", notice, result.SessionID)
	}
	assertInvalidParams := func(response []byte) {
		t.Helper()
		var answer jsonrpcResponse
		if err := json.Unmarshal(response, &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Error == nil || answer.Error.Code != -32602 {
			t.Fatalf("close must reject this ID or operation, got %s", response)
		}
	}
	assertInvalidParams(jsonrpcCall(t, other, "close", params))
	assertInvalidParams(jsonrpcCall(t, owner, "close", map[string]any{"sessionId": "ffffffffffffffffffffffffffffffff"}))
	assertInvalidParams(jsonrpcCall(t, owner, "close", map[string]any{"sessionId": result.SessionID, "restoreLocal": true}))
	assertClosed(3)
}

func TestCloseResultDTOConformsToContract(t *testing.T) {
	validateJSON(t, loadSchema(t, "close.schema.json"), mustMarshal(closeResult{}), "close result")
}

func TestCloseJoinsOrdinarySessionLayoutClose(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	ch := &gatedNaturalEndChannel{newExitEndableChannel(), make(chan struct{}), make(chan struct{})}
	ws := NewWSServer(logger, reg, WithHelperSessionOpener(hostedCloseOpener{reg: reg, ch: ch}))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	owner := connectWS(t, ws)
	t.Cleanup(func() { _ = owner.Close() })
	other := connectWS(t, ws)
	t.Cleanup(func() { _ = other.Close() })

	opened := jsonrpcCall(t, owner, "open", map[string]any{"cols": 80, "rows": 24, "paneId": helperOpenPane})
	var result struct {
		SessionID session.ID `json:"sessionId"`
	}
	decodeJSONRPCResult(t, opened, &result)
	awaitSubscriber(t, ws, result.SessionID)
	layoutDone := make(chan error, 1)
	go func() { layoutDone <- ws.closeLayoutPane(helperOpenPane) }()
	release := sync.OnceFunc(func() { close(ch.release) })
	t.Cleanup(release)
	select {
	case <-ch.started:
	case <-time.After(wantWithin):
		t.Fatal("layout close did not enter session teardown")
	}

	ws.ringsMu.Lock()
	pending := ws.closing[result.SessionID]
	ws.ringsMu.Unlock()
	if pending == nil || pending.hosted {
		t.Fatal("expected an ordinary session with a pending layout close")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if found, err := ws.closeOwnedSession(cancelled, pending.owner, result.SessionID, nil); !found || !errors.Is(err, context.Canceled) {
		t.Errorf("owner close during teardown = (%v, %v), want a cancellable wait", found, err)
	}

	release()
	select {
	case err := <-layoutDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(wantWithin):
		t.Fatal("layout close did not finish")
	}
	params := map[string]any{"sessionId": result.SessionID}
	response := jsonrpcCall(t, owner, "close", params)
	var answer jsonrpcResponse
	if err := json.Unmarshal(response, &answer); err != nil || answer.Error != nil {
		t.Fatalf("owner close after layout retirement: %s (%v)", response, err)
	}
	response = jsonrpcCall(t, other, "close", params)
	answer = jsonrpcResponse{}
	if err := json.Unmarshal(response, &answer); err != nil || answer.Error == nil || answer.Error.Code != -32602 {
		t.Fatalf("other connection must be refused: %s (%v)", response, err)
	}
}

type closeReceiptSession struct {
	session.Session
	id session.ID
}

func (s *closeReceiptSession) ID() session.ID { return s.id }

func TestRecentNaturalExitsAreBoundedAndForgetReadoptedIDs(t *testing.T) {
	state := newConnState()
	for i := range maxRecentlyExitedSessions + 1 {
		sess := &closeReceiptSession{id: session.ID(fmt.Sprintf("%032x", i))}
		state.add(sess)
		state.retireIfSame(sess, true)
	}
	for i := range maxRecentlyExitedSessions + 1 {
		id := session.ID(fmt.Sprintf("%032x", i))
		if found, err := state.closeReceipt(id); found != (i != 0) || err != nil {
			t.Errorf("close receipt for session %d: found=%v, err=%v, want found=%v and no error", i, found, err, i != 0)
		}
	}

	reused := &closeReceiptSession{id: "00000000000000000000000000000001"}
	state.add(reused)
	if found, _ := state.closeReceipt(reused.ID()); found {
		t.Fatal("exit receipt still present after the ID was registered again")
	}
	state.retireIfSame(reused, false)
	if found, _ := state.closeReceipt(reused.ID()); found {
		t.Fatal("explicit teardown created a natural exit receipt")
	}

	state.add(reused)
	state.retireIfSame(reused, true)
	state.mu.Lock()
	state.addLocked(reused) // Parking registers the remote with this lock held.
	state.mu.Unlock()
	if found, _ := state.closeReceipt(reused.ID()); found {
		t.Fatal("parking a new incarnation left an old exit receipt")
	}
}
