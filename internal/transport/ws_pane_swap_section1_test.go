package transport

// SECTION 1's wire-level acceptance (ALX-2174; design §5.2, nocx-oalo1.8.8).
//
// The open order keeps its first winner hidden until the transport accepts the
// answer; a refused open ends ITS order and nothing else; a pane whose shell
// died before a channel was granted answers failed(no-channel) on the real
// binding and accepts the pane's own reopen.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/waittest"
)

func assertNoRPCError(t *testing.T, raw []byte) {
	t.Helper()
	var envelope struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode answer: %v\nraw: %s", err, raw)
	}
	if envelope.Error != nil {
		t.Fatalf("the call was refused: %+v", envelope.Error)
	}
}

// plainAcceptOpener is the order's first-winner shape: a session adopted while
// hidden, revealed only by AcceptFirst, exactly as hostedSpawn.run plus the
// carrier's acceptance run it.
type plainAcceptOpener struct {
	reg   *session.Reg
	mu    sync.Mutex
	calls int
}

func (o *plainAcceptOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	o.mu.Lock()
	o.calls++
	id := session.ID(fmt.Sprintf("0123456789abcdef0123456789ab%04d", o.calls))
	o.mu.Unlock()
	cfg.Hidden = true
	sess, err := o.reg.Adopt(ctx, cfg, id, &helperOpenTestChannel{done: make(chan struct{})})
	if err != nil {
		return HostedSessionOpen{}, true, err
	}
	return HostedSessionOpen{
		Session:    sess,
		Generation: "gen-plain",
		AcceptFirst: func() error {
			return o.reg.Publish(id)
		},
	}, true, nil
}

// TestPlainWinnerSurvivesWebSocketReattach is the first SID's acceptance: the
// plain winner is published only once the open answer is committed, and losing
// the socket afterwards takes neither the session nor its visibility — a new
// socket attaches to the same id.
func TestPlainWinnerSurvivesWebSocketReattach(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	opener := &plainAcceptOpener{reg: reg}
	ws := newSSHTestServer(logger, reg,
		WithHelperSessionOpener(opener),
		WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
			return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
		}}))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })

	conn := connectWS(t, ws)
	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": helperOpenPane,
	})
	var opened struct {
		SessionID string `json:"sessionId"`
	}
	decodeJSONRPCResult(t, resp, &opened)
	sid := session.ID(opened.SessionID)
	awaitSubscriber(t, ws, sid)

	sess, err := reg.Get(sid)
	if err != nil {
		t.Fatalf("the accepted shell is not in the registry: %v", err)
	}
	// PUBLICATION IS THE OPEN'S LAST ASYNCHRONOUS STEP (ALX-2176): the
	// handler publishes after committing the answer, so the fact is waited
	// for, never read once at whatever instant the test happens to run.
	if pub, ok := sess.(interface{ Published() bool }); ok {
		waittest.WaitFor(t, "the accepted shell to be published", func() bool {
			return pub.Published()
		})
	}

	// THE SOCKET GOES. The answer is already in its queue, so the session is
	// the server's (AD-9) and so is its visibility.
	_ = conn.Close()
	waittest.WaitFor(t, "the server to observe the disconnect", func() bool {
		ws.connsMu.Lock()
		defer ws.connsMu.Unlock()
		return len(ws.conns) == 0
	})
	if _, err := reg.Get(sid); err != nil {
		t.Fatalf("the answered plain shell did not survive its socket: %v", err)
	}
	if pub, ok := sess.(interface{ Published() bool }); ok && !pub.Published() {
		t.Fatal("the accepted shell was hidden again by its socket going")
	}

	// AND ATTACH TAKES THE SAME SESSION. A candidate is never attachable; the
	// winner is, and one id serves both the open and every later attach.
	conn2 := connectWS(t, ws)
	defer func() { _ = conn2.Close() }()
	assertNoRPCError(t, jsonrpcCallWithID(t, conn2, "attach", map[string]any{
		"sessionId": string(sid), "offset": 0,
	}, 2))
}

const noChannelReopenedSession = session.ID("0123456789abcdef0123456789abc003")

// noChannelBindingOpener binds a real driver connection on every attempt.
// The host refuses the first two opens and grants a shell on the third.
type noChannelBindingOpener struct {
	driver *panedriver.Driver
	reg    *session.Reg
	mu     sync.Mutex
	calls  int
}

func (o *noChannelBindingOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	o.mu.Lock()
	o.calls++
	calls := o.calls
	o.mu.Unlock()

	generation := o.driver.Bind(cfg.PaneID, "conn-a")
	BindPaneConnection(ctx, generation)
	if calls <= 2 {
		return HostedSessionOpen{}, false, &panedriver.NoChannelError{
			Refusal: errors.New("open failed: administratively prohibited"),
		}
	}

	sess, err := o.reg.Adopt(ctx, cfg, noChannelReopenedSession, &helperOpenTestChannel{done: make(chan struct{})})
	if err != nil {
		return HostedSessionOpen{}, true, err
	}
	o.driver.AdoptSession(cfg.PaneID, "conn-a", string(sess.ID()), "instance-1", generation)
	return HostedSessionOpen{Session: sess, Host: cfg.Host, Account: "alice", Generation: "gen-reopen"}, true, nil
}

func TestRealBindingNoChannelReopensOverTheWire(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := session.New(logger, nil)
	driver := panedriver.New("instance-1", logger)
	policy := struct {
		openingOwner
		paneShellPolicy
	}{openingOwner{driver: driver}, driver}
	ws := newSSHTestServer(logger, reg,
		WithHelperSessionOpener(&noChannelBindingOpener{driver: driver, reg: reg}),
		WithPaneConnectionPolicy(policy),
		WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
			return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
		}}))
	driver.SetAction(ws.ReconnectPane)
	driver.SetPublisher(func(s panedriver.Snapshot) {
		p := PaneConnection{
			PaneID: s.PaneID, Generation: s.Generation, ConnectionID: s.ConnectionID,
			ConnectionEpoch: s.ConnectionEpoch, InstanceID: s.InstanceID, SessionID: s.SessionID,
			Helper:     PaneConnectionHelper{State: string(s.Helper.State), Reason: s.Helper.Reason, Action: s.Helper.Action},
			Transport:  PaneConnectionTransport{State: s.Transport.State, Stage: s.Transport.Stage, Cause: s.Transport.Cause},
			Attempt:    PaneConnectionAttempt{Shown: s.Attempt.Shown, Candidate: s.Attempt.Candidate},
			ObservedAt: s.ObservedAt.Format(time.RFC3339Nano),
		}
		if s.Reconnect != nil {
			p.Reconnect = &PaneConnectionReconnect{EndsShells: s.Reconnect.EndsShells, ReopensPane: s.Reconnect.Reopens}
		}
		ws.PublishPaneConnection(p)
	})
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()
	params := openParams{PaneID: helperOpenPane, Kind: "ssh", ProfileID: "saved", Cols: 80, Rows: 24}
	var reply struct {
		Error *struct {
			Code int
			Data struct{ Reason string }
		}
	}
	if err := json.Unmarshal(jsonrpcCallWithID(t, conn, "open", params, 1), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Error == nil || reply.Error.Code != -32603 || reply.Error.Data.Reason != panedriver.CauseNoChannel {
		t.Fatalf("first open answered %+v, want error -32603 with reason %s", reply.Error, panedriver.CauseNoChannel)
	}

	readRefusal := func(after uint64) PaneConnection {
		t.Helper()
		var failed PaneConnection
		_, err := awaitFrame(conn, time.Now().Add(wantWithin), func(raw []byte) bool {
			frame, ok := decodeFrame(raw)
			if !ok || frame.ID != nil || frame.Method != "pane.connection" {
				return false
			}
			var p PaneConnection
			if json.Unmarshal(frame.Params, &p) != nil || p.PaneID != helperOpenPane ||
				p.Generation <= after || p.Transport.State != proto.ConnectionFailed {
				return false
			}
			failed = p
			return true
		})
		if err != nil {
			t.Fatalf("waiting for a pane failure after generation %d: %v", after, err)
		}
		if failed.Transport.Cause != panedriver.CauseNoChannel || failed.Reconnect == nil || failed.SessionID != "" {
			t.Fatalf("generation %d did not offer Reconnect after channel refusal: %+v", failed.Generation, failed)
		}
		return failed
	}

	reconnect := func(failed PaneConnection, id int) {
		t.Helper()
		resp := jsonrpcCallWithID(t, conn, "pane.reconnect", paneReconnectParams{
			PaneID: helperOpenPane, ConnectionEpoch: failed.ConnectionEpoch,
		}, id)
		assertNoRPCError(t, resp)
		var result paneReconnectResult
		decodeJSONRPCResult(t, resp, &result)
		if result.PaneID != helperOpenPane || !result.Registered {
			t.Fatalf("reconnect after generation %d did not register: %+v", failed.Generation, result)
		}
	}

	first := readRefusal(0)
	reconnect(first, 2)
	second := readRefusal(first.Generation)
	reconnect(second, 3)

	var opened paneOpened
	if err := json.Unmarshal(readNotification(t, conn, "pane.opened", wantWithin), &opened); err != nil {
		t.Fatalf("decode pane.opened: %v", err)
	}
	if opened.PaneID != helperOpenPane || opened.Generation <= second.Generation ||
		opened.Open.SessionID != string(noChannelReopenedSession) {
		t.Fatalf("second reconnect did not open a new shell on the same pane: %+v", opened)
	}
	awaitSubscriber(t, ws, noChannelReopenedSession)
}

// TestQuietSwapWaitsForCommittedIntentReply is the order's own critical section
// over the transport's admission (ALX-2174; nocx-oalo1.8.8): the swap reads
// Typed only while it holds the gate the writer holds, so a byte whose reply is
// still in flight cannot be read as "nothing typed" and the shell it went to
// cannot be closed.
func TestQuietSwapWaitsForCommittedIntentReply(t *testing.T) {
	source := &fakePaneIntentSource{result: proto.IntentResult{State: "executed", BytesWritten: 2, FenceAfter: 5}}
	ws, _, _ := newPanesWS(t, WithPaneIntentSource(source))
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()
	sid := openSessionOnConn(t, ws, conn, 1)
	sess, err := ws.registry.Get(session.ID(sid))
	if err != nil {
		t.Fatalf("the connection's own session: %v", err)
	}
	gate := &notifiedGate{arrived: make(chan struct{}, 4)}
	gated, ok := sess.(interface{ SetInputGate(sync.Locker) })
	if !ok {
		t.Fatal("a real session does not answer SetInputGate")
	}
	gated.SetInputGate(gate)
	defer gated.SetInputGate(nil)
	var (
		mu      sync.Mutex
		written int
	)
	tapper, ok := sess.(interface{ SetInputTap(func(int)) })
	if !ok {
		t.Fatal("a real session does not answer SetInputTap")
	}
	tapper.SetInputTap(func(n int) {
		mu.Lock()
		written += n
		mu.Unlock()
	})

	// The writer's interval: the gate is held from before the byte until the
	// tap has recorded it.
	gate.mu.Lock()
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		jsonrpcCallWithID(t, conn, "session.intent", map[string]any{
			"sessionId": sid, "accessEpoch": 1, "kind": "key", "payload": []byte("ab"),
		}, 2)
	}()
	select {
	case <-gate.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the intent never reached the session's input gate")
	}

	// THE ORDER'S DECISION, exactly as watch makes it: hold the gate, then read
	// Typed. It must not finish while the writer holds the gate.
	decided := make(chan struct{}, 1)
	go func() {
		gate.Lock()
		//nolint:staticcheck // an empty critical section: the wait for the writer's gate IS the point
		gate.Unlock()
		decided <- struct{}{}
	}()
	// The order's goroutine has now reached the gate too, so it is blocked
	// there rather than merely unscheduled: a decision at this instant would
	// be one made without the byte.
	select {
	case <-gate.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the swap never reached the input gate")
	}
	select {
	case <-decided:
		t.Fatal("the swap decided while an intent's reply was in flight")
	default:
	}
	gate.Unlock()
	select {
	case <-replied:
	case <-time.After(5 * time.Second):
		t.Fatal("the held intent never completed")
	}
	// THE BYTE IS THE OBSERVABLE, AND IT IS WAITED FOR (ALX-2176). The reply
	// enqueue and the tap that records the byte are two ends of one handler;
	// a read taken once between them is the flake this replaces. The decision
	// is the same one watch makes, and the assertion is the same: after the
	// commit it must see the person's input.
	waittest.WaitFor(t, "the committed intent's bytes to be visible to the swap", func() bool {
		gate.Lock()
		defer gate.Unlock()
		mu.Lock()
		defer mu.Unlock()
		return written > 0
	})
}

// notifiedGate reports every goroutine that waits on it, so a test can hold a
// gate and know the decision reached it without sleeping.
type notifiedGate struct {
	mu      sync.Mutex
	arrived chan struct{}
}

func (g *notifiedGate) Lock() {
	select {
	case g.arrived <- struct{}{}:
	default:
	}
	g.mu.Lock()
}

func (g *notifiedGate) Unlock() { g.mu.Unlock() }
