package transport

// SECTION 1's wire-level acceptance (ALX-2174; design §5.2, nocx-oalo1.8.8).
//
// The open order keeps its first winner hidden until the transport accepts the
// answer; a refused open ends ITS order and nothing else; a pane whose shell
// died before a channel was granted answers failed(no-channel) on the real
// binding and accepts the pane's own reopen; and "Switch to blocks" opens a new
// shell without claiming the running one back.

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
	ws := NewWSServer(logger, reg,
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

// noChannelBindingOpener is the host that BINDS the real connection and then
// refuses every session channel: design §5.2's failed(no-channel) arriving
// after a real bind, on the second attempt as well.
type noChannelBindingOpener struct {
	driver *panedriver.Driver
	mu     sync.Mutex
	calls  int
}

func (o *noChannelBindingOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	o.mu.Lock()
	o.calls++
	o.mu.Unlock()
	// A REAL BIND, exactly as the ssh opener makes before the spawn: the
	// driver's generation is the one the refusal belongs to.
	generation := o.driver.Bind(cfg.PaneID, "conn-a")
	BindPaneConnection(ctx, generation)
	return HostedSessionOpen{}, false, &panedriver.NoChannelError{
		Refusal: errors.New("open failed: administratively prohibited"),
	}
}

// TestRealBindingNoChannelReopensOverTheWire is review item 6 with the retry:
// the first attempt binds the real connection and is refused both channels, so
// the verdict must be settled for THAT generation; the pane's own reopen then
// gets the same typed verdict, not a generic shell failure.
func TestRealBindingNoChannelReopensOverTheWire(t *testing.T) {
	ctx, logger := logtest.New(t)
	driver := panedriver.New("instance-1", logger)
	sink := &snapshotSink{}
	driver.SetPublisher(sink.add)
	opener := &noChannelBindingOpener{driver: driver}
	ws := NewWSServer(logger, session.New(logger, nil),
		WithHelperSessionOpener(opener),
		WithPaneConnectionPolicy(openingOwner{driver: driver}),
		WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
			return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
		}}))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })

	h := openHandlers{opener: ws.opener, sess: ws, log: logger}
	params := openParams{PaneID: helperOpenPane, Kind: "ssh", ProfileID: "saved", Cols: 80, Rows: 24}
	if _, err := h.openInto(ctx, &wsConn{}, newConnState(), params, func(openResult) error { return nil }); err == nil {
		t.Fatal("the open was not refused")
	}
	last := sink.all()[len(sink.all())-1]
	if last.Transport.State != "failed" || last.Transport.Cause != panedriver.CauseNoChannel {
		t.Fatalf("settled as %+v, want failed/%s", last.Transport, panedriver.CauseNoChannel)
	}
	if last.Reconnect == nil || !last.Reconnect.Reopens {
		t.Fatalf("failed(no-channel) offered %+v, want the pane's own open again", last.Reconnect)
	}

	// THE PANE'S OWN REOPEN. It asks the same host again, and the host answers
	// the same thing; the verdict must be the same one, for THIS attempt.
	if err := ws.ReconnectPane(ctx, helperOpenPane, last.Generation); err == nil {
		t.Fatal("a refused reopen reported success")
	}
	opener.mu.Lock()
	calls := opener.calls
	opener.mu.Unlock()
	if calls != 2 {
		t.Fatalf("the reopen asked the host %d times, want the second attempt", calls)
	}
}

// freshShellOpener adopts a NEW shell for the pane and never asks the running
// one back.
type freshShellOpener struct {
	reg    *session.Reg
	driver *panedriver.Driver
	mu     sync.Mutex
}

func (o *freshShellOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	generation := o.driver.Bind(cfg.PaneID, "conn-a")
	BindPaneConnection(ctx, generation)
	o.mu.Lock()
	defer o.mu.Unlock()
	sess, err := o.reg.Adopt(ctx, cfg, "fedcba9876543210fedcba9876543299", &helperOpenTestChannel{done: make(chan struct{})})
	if err != nil {
		return HostedSessionOpen{}, true, err
	}
	return HostedSessionOpen{Session: sess, Generation: "gen-fresh"}, true, nil
}

// countingReattacher fails the test if a fresh shell asks for the running one.
type countingReattacher struct {
	mu    sync.Mutex
	calls int
}

func (r *countingReattacher) ReattachPaneShell(context.Context, OpenSpec, session.Config) (PaneShellReattach, bool, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	return PaneShellReattach{}, false, nil
}

// TestSwitchToBlocksSpawnsAndClosesOnlyTheOldPlainSID is ADR-bdq2sbjy's action:
// the shell on screen is alive, so the press must NOT claim it back — it opens
// a new shell and ends only the old plain one once the replacement is accepted.
func TestSwitchToBlocksSpawnsAndClosesOnlyTheOldPlainSID(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	driver := panedriver.New("instance-1", logger)
	opener := &freshShellOpener{reg: reg, driver: driver}
	ws := NewWSServer(logger, reg,
		WithHelperSessionOpener(opener),
		WithPaneConnectionPolicy(openingOwner{driver: driver}),
		WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
			return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
		}}))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	reattacher := &countingReattacher{}
	ws.SetPaneShellReattacher(reattacher)

	// THE SHELL ON SCREEN: adopted for this pane, recorded by the pane record.
	oldID := session.ID("0123456789abcdef0123456789abcd01")
	old, err := reg.Adopt(ctx, session.Config{Kind: session.KindLocal, PaneID: helperOpenPane, Cols: 80, Rows: 24}, oldID, &helperOpenTestChannel{done: make(chan struct{})})
	if err != nil {
		t.Fatalf("adopt the shell on screen: %v", err)
	}
	const generation = uint64(7)
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()
	wconn := soleWSConn(t, ws)
	ws.paneMu.Lock()
	if ws.paneRecords == nil {
		ws.paneRecords = make(map[string]*paneRecord)
	}
	ws.paneRecords[helperOpenPane] = &paneRecord{
		wconn: wconn, state: newConnState(), params: openParams{PaneID: helperOpenPane, Kind: "ssh", ProfileID: "saved", Cols: 80, Rows: 24},
		ctx: context.Background(), connectionID: "conn-1", bindingGeneration: generation,
	}
	ws.paneMu.Unlock()

	if openErr := ws.OpenNewShellPane(ctx, helperOpenPane, generation); openErr != nil {
		t.Fatalf("Switch to blocks: %v", openErr)
	}
	// THE OLD PLAIN SHELL IS THE ONLY ONE ENDED.
	if _, getErr := reg.Get(old.ID()); getErr == nil {
		t.Fatal("the shell on screen survived the switch: the press opened a second shell beside it")
	}
	newSess, err := reg.Get("fedcba9876543210fedcba9876543299")
	if err != nil {
		t.Fatalf("the new shell is not in the registry: %v", err)
	}
	if pub, ok := newSess.(interface{ Published() bool }); ok && !pub.Published() {
		t.Fatal("the new shell is hidden")
	}
	// AND THE RUNNING SHELL WAS NEVER CLAIMED BACK.
	reattacher.mu.Lock()
	calls := reattacher.calls
	reattacher.mu.Unlock()
	if calls != 0 {
		t.Fatalf("Switch to blocks asked the helper to take the running shell back %d times", calls)
	}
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
