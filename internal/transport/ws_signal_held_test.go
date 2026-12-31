package transport

// These tests drive held Stop over the socket and observe its settlement,
// terminal input and lifecycle facts. The recorder also exercises immediate
// manual Stop and Ctrl+C through the real session input path.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/waittest"
)

// heldStopGrace is the cooperative bound the stand gives the ladder. Small on
// purpose: the two exits that wait for a program to cooperate (stop over a
// protected group, and the escalation between rungs) would otherwise put
// seconds of nothing into every case below, and nothing here is about how long
// the bound is.
const heldStopGrace = 100 * time.Millisecond

// ── the recording pty ─────────────────────────────────────────────────────

// ptyWriteRecorder spawns REAL local ptys and records every byte written to
// one. The session's write queue is between the caller and this Write, so what
// it counts is what reached the shell — in order, one job at a time (session's
// writeLoop) — and nothing else in this stand writes 0x03.
type ptyWriteRecorder struct {
	log   log.Logger
	mu    sync.Mutex
	bytes []byte

	fakeForeground    atomic.Bool
	foregroundReads   atomic.Int32
	foregroundSignals atomic.Int32
	// gate parks every pty write until the test releases it, and entered
	// announces each write that has begun. A test that needs a byte to WAIT —
	// in the session's write queue, behind whatever is being written — holds
	// the gate rather than racing for that window.
	gate    chan struct{}
	entered chan struct{}
	// signalGate parks SignalProcessGroup (sig != 0) after the real signal
	// succeeded, so a test can hold the Stop acknowledgement until after the
	// completion verdict is latched and then release it before reattach.
	signalGate    chan struct{}
	signalEntered chan struct{}
}

// holdWrites parks every write from now on, and reports what is already
// written. release lets them through.
func (f *ptyWriteRecorder) holdWrites() {
	f.mu.Lock()
	if f.gate == nil {
		f.gate = make(chan struct{})
	}
	if f.entered == nil {
		f.entered = make(chan struct{}, 256)
	}
	f.mu.Unlock()
}

func (f *ptyWriteRecorder) releaseWrites() {
	f.mu.Lock()
	gate := f.gate
	f.gate = nil
	f.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

func (f *ptyWriteRecorder) writesEntered() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entered
}

func (f *ptyWriteRecorder) gateSnapshot() (chan struct{}, chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gate, f.entered
}

func (f *ptyWriteRecorder) holdSignalAcks() {
	f.mu.Lock()
	if f.signalGate == nil {
		f.signalGate = make(chan struct{})
	}
	if f.signalEntered == nil {
		f.signalEntered = make(chan struct{}, 16)
	}
	f.mu.Unlock()
}

func (f *ptyWriteRecorder) releaseSignalAcks() {
	f.mu.Lock()
	gate := f.signalGate
	f.signalGate = nil
	f.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

func (f *ptyWriteRecorder) signalAcksEntered() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.signalEntered
}

func (f *ptyWriteRecorder) signalGateSnapshot() (chan struct{}, chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.signalGate, f.signalEntered
}

func (f *ptyWriteRecorder) NewPTY(_ context.Context, cfg pty.Config) (pty.Pty, error) {
	// Held-signal scenarios drive POSIX job-control commands, not the
	// account shell's startup configuration.
	if cfg.Command == "" {
		cfg.Command = "/bin/bash"
		cfg.Args = []string{"--noprofile", "--norc", "-i"}
	}
	p, err := pty.NewLocal(f.log, cfg)
	if err != nil {
		return nil, err
	}
	return &recordedPTY{Pty: p, recorder: f}, nil
}

func (f *ptyWriteRecorder) record(p []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bytes = append(f.bytes, p...)
}

// interrupts counts the terminal interrupt bytes written to any pty of this
// stand.
func (f *ptyWriteRecorder) interrupts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.Count(f.bytes, []byte{0x03})
}

type recordedPTY struct {
	pty.Pty
	recorder *ptyWriteRecorder
}

func (p *recordedPTY) Write(b []byte) (int, error) {
	gate, entered := p.recorder.gateSnapshot()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		<-gate
	}
	p.recorder.record(b)
	if p.recorder.fakeForeground.Load() && bytes.Equal(b, []byte{0x03}) {
		return len(b), nil
	}
	return p.Pty.Write(b)
}

// The recorder must not hide the pty's process-group seam: the session reaches
// it by asserting on the channel (session.ForegroundJob), and an embedded
// pty.Pty interface does not carry those methods — so without these every Stop
// on this stand looked like "no foreground group" and could never take the
// ladder.
func (p *recordedPTY) ForegroundJob() (int, error) {
	if p.recorder.fakeForeground.Load() {
		p.recorder.foregroundReads.Add(1)
		return 4242, nil
	}
	fg, ok := p.Pty.(interface{ ForegroundJob() (int, error) })
	if !ok {
		return 0, pty.ErrNoForeground
	}
	return fg.ForegroundJob()
}

func (p *recordedPTY) SignalProcessGroup(pgid int, sig syscall.Signal) error {
	if p.recorder.fakeForeground.Load() {
		if sig == 0 {
			return pty.ErrNoForeground
		}
		p.recorder.foregroundSignals.Add(1)
		return nil
	}
	sg, ok := p.Pty.(interface {
		SignalProcessGroup(pgid int, sig syscall.Signal) error
	})
	if !ok {
		return pty.ErrNoForeground
	}
	err := sg.SignalProcessGroup(pgid, sig)
	if err == nil && sig != 0 {
		gate, entered := p.recorder.signalGateSnapshot()
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		if gate != nil {
			<-gate
		}
	}
	return err
}

func (p *recordedPTY) SignalForeground(sig syscall.Signal) error {
	if p.recorder.fakeForeground.Load() {
		p.recorder.foregroundSignals.Add(1)
		return nil
	}
	sg, ok := p.Pty.(interface {
		SignalForeground(sig syscall.Signal) error
	})
	if !ok {
		return pty.ErrNoForeground
	}
	return sg.SignalForeground(sig)
}

// ── the stand ─────────────────────────────────────────────────────────────

// heldStopStand is the nocx-7l4ex.10 protected-group stand (REAL local shells,
// REAL lifecycle publisher, its facts over the real socket) plus the recorder
// above. Job control is off in establish's own first command, which is what
// puts a running command inside the launcher shell's process group — the
// topology in which the lifecycle projection, and not the kernel's answer
// about the foreground group, is what a Stop has to rest on.
type heldStopStand struct {
	conn     *websocket.Conn
	tap      *socketTap
	ws       *WSServer
	pub      *lifecyclepub.Publisher
	recorder *ptyWriteRecorder
	// db is the content store, when the stand was built with one: what a
	// restore reads a finished block back from (newHeldStopStandWithStore).
	db content.ContentDB

	sid    string
	lane   lifecycle.LaneID
	handle lifecycle.DomainHandle
	seq    uint64
	// appAttemptID is the attempt the last submit opened: the one a Stop in
	// the window is held for, and the one a notice must name.
	appAttemptID string
}

func newHeldStopStand(t *testing.T) *heldStopStand {
	t.Helper()
	return newHeldStopStandWithGrace(t, heldStopGrace)
}

// newHeldStopStandWithGrace is the same stand with the cooperative grace the
// caller asks for — the bounded wait a delivery gives the channel, which one
// case here needs to outlast a held write gate.
func newHeldStopStandWithGrace(t *testing.T, grace time.Duration) *heldStopStand {
	t.Helper()
	return newHeldStopStandWith(t, grace, nil)
}

// heldStopPane is the pane the store-backed stand's session belongs to: the
// ledger's rows are anchored to a pane, and a restore reads them back by it.
const heldStopPane = "01930000-0000-7000-8000-0000000000b1"

// newHeldStopStandWithStore is the stand with a real content store behind it,
// for the cases that ask what the LEDGER says about a stopped command — the
// carrier a restored block is drawn from.
func newHeldStopStandWithStore(t *testing.T) *heldStopStand {
	t.Helper()
	return newHeldStopStandWithStoreAndGrace(t, heldStopGrace)
}

// newHeldStopStandWithStoreAndGrace is the store-backed stand with the
// caller's grace. A case that reports the command's completion AFTER the byte
// was written needs one long enough to hold the confirmation wait open until
// that report arrives — deterministically, with nothing slept for.
func newHeldStopStandWithStoreAndGrace(t *testing.T, grace time.Duration) *heldStopStand {
	t.Helper()
	db := newLedgerStore(t)
	if _, err := db.Layout().CreateWorkspace(context.Background(),
		content.Workspace{ID: "ws-held-stop", Name: "held-stop"},
		content.Tab{ID: "tab-held-stop", WorkspaceID: "ws-held-stop", Position: 0, Layout: content.LayoutRow},
		content.Pane{ID: heldStopPane, TabID: "tab-held-stop", Cwd: "/tmp", Kind: content.PaneLocal, SizeShare: 1}); err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	return newHeldStopStandWith(t, grace, db)
}

func newHeldStopStandWith(t *testing.T, grace time.Duration, db content.ContentDB) *heldStopStand {
	t.Helper()
	logger := log.NewSlogAdapter(nil)
	factory := &ptyWriteRecorder{log: logger}
	pub := lifecyclepub.New(lifecycle.New(lifecycle.Options{}))
	opts := []WSServerOption{WithLifecyclePublisher(pub), WithRunLease(RunLeaseConfig{SignalGrace: grace})}
	if db != nil {
		opts = append(opts, WithContentDB(db))
	}
	ws := NewWSServer(logger, session.New(logger, factory), opts...)
	pub.SetEmitter(ws)
	// Owner: the test process; closing event: the Stop at the end of the test.
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	if err := pub.BindTransport("T", noopPort{}); err != nil {
		t.Fatalf("BindTransport: %v", err)
	}
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	return &heldStopStand{conn: conn, tap: newSocketTap(conn), ws: ws, pub: pub, recorder: factory, db: db}
}

// establish opens a real session, takes job control off and brings a domain
// live on one lane.
func (s *heldStopStand) establish(t *testing.T) {
	t.Helper()
	s.establishWith(t, false)
}

// establishWith is establish, with job control left ON when asked — the
// ordinary interactive topology, where a command gets its own process group
// and a Stop goes down the ladder rather than through the terminal's byte.
func (s *heldStopStand) establishWith(t *testing.T, jobControl bool) {
	t.Helper()
	if s.db != nil {
		s.sid = openSessionTappedInPane(t, s.conn, s.tap, heldStopPane)
	} else {
		s.sid = openSessionTapped(t, s.conn, s.tap)
	}
	// Asked of the product, never slept for: a `set +m` that had not taken
	// effect yet would let the shell give the command its own group, and every
	// case below would silently test the ordinary ladder instead.
	if !jobControl {
		submitCommand(t, s.conn, s.sid, "set +m; printf %s%s JOBCONTROL -OFF")
		tapDataFor(t, s.tap, s.sid, "JOBCONTROL-OFF", 20*time.Second)
	}

	s.lane = lifecycle.LaneID("lane-held-stop")
	s.ws.RegisterLifecycleLane(s.lane, session.ID(s.sid))
	h, err := s.pub.RequestDomain(s.lane, nil, "T")
	if err != nil {
		t.Fatalf("RequestDomain: %v", err)
	}
	s.handle = h
	s.seq = 1
	mustLifecycleIngest(t, s.pub, "T", lifecycleEnv(s.lane, h, s.seq, lifecycleHelloEvt()))
	tapAckEstablishment(t, s.tap, s.pub, s.lane, h)
}

// ingest delivers one authenticated envelope from the shell side, as the
// lifecycle adapter would.
func (s *heldStopStand) ingest(t *testing.T, evt lifecycle.Event) {
	t.Helper()
	s.seq++
	mustLifecycleIngest(t, s.pub, "T", lifecycleEnv(s.lane, s.handle, s.seq, evt))
}

// submit opens the app-owned attempt exactly as the renderer does: the RPC
// lands BEFORE the bytes that could cause the shell's own start (ADR-0024 §5),
// which is the whole reason a Stop can arrive over an attempt nothing has
// started.
func (s *heldStopStand) submit(t *testing.T, id int, command string) lifecycleSubmitAttemptResult {
	t.Helper()
	res := decodeSubmitAttemptResult(t, tapCall(t, s.conn, s.tap, id, "lifecycle.submitAttempt", map[string]string{
		"domain": string(s.handle.Domain), "command": command, "cwd": "/tmp", "host": "", "source": "user",
	}))
	if res.ID == "" {
		t.Fatal("lifecycle.submitAttempt opened no attempt")
	}
	s.appAttemptID = res.ID
	return res
}

// stop drives one Stop through the real socket and returns the outcome the
// renderer would read.
func (s *heldStopStand) stop(t *testing.T, id int) string {
	t.Helper()
	raw := tapCall(t, s.conn, s.tap, id, "session.signal",
		map[string]any{"sessionId": s.sid, "signal": "stop"})
	validateJSON(t, loadSchema(t, "session.signal.schema.json"), resultOf(t, raw), "session.signal, over the wire")
	var env struct {
		Result signalWireResult `json:"result"`
		Error  *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal session.signal: %v\nraw: %s", err, raw)
	}
	if env.Error != nil {
		t.Fatalf("session.signal: %+v", env.Error)
	}
	return env.Result.Outcome
}

// notices counts the undelivered notices this stand has seen, without waiting:
// a test that asserts none arrived needs a count, not a wait.
func (s *heldStopStand) notices() int {
	return s.tap.noticeCount()
}

// awaitUndelivered waits for the session.signalUndelivered notification on the
// socket and returns its params. The notice IS the observation these tests need
// for a refused or discarded byte: it is minted only after the write's own
// answer, so waiting for it proves the byte has been decided on.
func (s *heldStopStand) awaitUndelivered(t *testing.T) signalUndeliveredParams {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg, ok := <-s.tap.msgs:
			if !ok {
				t.Fatalf("socket closed before session.signalUndelivered arrived%s", socketClosedWhy)
			}
			var n struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(msg, &n) != nil || n.Method != "session.signalUndelivered" {
				continue
			}
			// AGENTS.md testing rule 5: the shape is declared in contracts/
			// and validated against the REAL frame off the real socket — a
			// payload this test built itself would only prove the schema is
			// satisfiable.
			validateJSON(t, loadSchema(t, "session.signalUndelivered.schema.json"), n.Params,
				"session.signalUndelivered, over the wire")
			var params signalUndeliveredParams
			if err := json.Unmarshal(n.Params, &params); err != nil {
				t.Fatalf("session.signalUndelivered params: %v", err)
			}
			return params
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("no session.signalUndelivered arrived")
	return signalUndeliveredParams{}
}

// openSessionTappedInPane is openSessionTapped for a session anchored to a pane,
// which is what makes the ledger write its rows for the pane a restore reads.
func openSessionTappedInPane(t *testing.T, conn *websocket.Conn, tap *socketTap, paneID string) string {
	t.Helper()
	raw := tapCall(t, conn, tap, 1, "open", map[string]any{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0, "paneId": paneID,
	})
	var env struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal open: %v", err)
	}
	if env.Error != nil || env.Result.SessionID == "" {
		t.Fatalf("open: %+v (sessionId %q)", env.Error, env.Result.SessionID)
	}
	return env.Result.SessionID
}

// awaitMessages reads the socket until every predicate has matched a message,
// and returns the first match of each, in the predicates' order. It exists
// because the tap has ONE reader: a fact and a response that race each other
// onto the wire cannot be awaited one after the other without the first wait
// discarding the second message.
func (s *heldStopStand) awaitMessages(t *testing.T, what string, preds ...func(json.RawMessage) bool) []json.RawMessage {
	t.Helper()
	got := make([]json.RawMessage, len(preds))
	left := len(preds)
	deadline := time.Now().Add(20 * time.Second)
	for left > 0 && time.Now().Before(deadline) {
		select {
		case msg, ok := <-s.tap.msgs:
			if !ok {
				t.Fatalf("socket closed before %s%s", what, socketClosedWhy)
			}
			for i, pred := range preds {
				if got[i] == nil && pred(msg) {
					got[i] = msg
					left--
					break
				}
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	if left > 0 {
		t.Fatalf("timed out waiting for %s", what)
	}
	return got
}

// factAbout matches a lifecycle.changed notification about attempt in state,
// validated against the contract off the real socket.
func (s *heldStopStand) factAbout(t *testing.T, attempt string, state string) func(json.RawMessage) bool {
	return func(msg json.RawMessage) bool {
		var n struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(msg, &n) != nil || n.Method != "lifecycle.changed" {
			return false
		}
		var params lifecycleChangedParams
		if json.Unmarshal(n.Params, &params) != nil || params.Attempt == nil ||
			params.Attempt.ID != attempt || params.Attempt.State != state {
			return false
		}
		validateJSON(t, loadSchema(t, "lifecycle.changed.schema.json"), n.Params,
			"lifecycle.changed, over the wire")
		return true
	}
}

// responseTo matches the JSON-RPC response carrying id.
func responseTo(id int) func(json.RawMessage) bool {
	want := fmt.Sprintf("%d", id)
	return func(msg json.RawMessage) bool {
		var env struct {
			ID *json.RawMessage `json:"id"`
		}
		return json.Unmarshal(msg, &env) == nil && env.ID != nil && string(*env.ID) == want
	}
}

// factParams decodes a lifecycle.changed notification's params.
func factParams(t *testing.T, msg json.RawMessage) lifecycleChangedParams {
	t.Helper()
	var n struct {
		Params lifecycleChangedParams `json:"params"`
	}
	if err := json.Unmarshal(msg, &n); err != nil {
		t.Fatalf("lifecycle.changed: %v", err)
	}
	return n.Params
}

// stopRecord reads the attempt's delivery record as the fact path does.
func (s *heldStopStand) stopRecord(attempt lifecycle.AttemptID) (delivered, undelivered bool, inflight int) {
	s.ws.stopStateMu.Lock()
	defer s.ws.stopStateMu.Unlock()
	rec, ok := s.ws.stopStates[attempt]
	if !ok {
		return false, false, 0
	}
	return rec.delivered, rec.undelivered, rec.inflight
}

// shellIDFor mints the id the real integration names in its start envelope
// (nocx.bash: `s-<dom>-<n>`). The shell never learns the app-minted id
// (protocol §8), so its own is the only name it can report, and a start that
// names one is what production sends.
func (s *heldStopStand) shellIDFor(n int) lifecycle.AttemptID {
	return lifecycle.AttemptID(fmt.Sprintf("s-%s-%d", s.handle.Domain, n))
}

func (f *ptyWriteRecorder) assertNoStopDelivery(t *testing.T) {
	t.Helper()
	if reads, signals, interrupts := f.foregroundReads.Load(), f.foregroundSignals.Load(), f.interrupts(); reads != 0 || signals != 0 || interrupts != 0 {
		t.Fatalf("Stop touched foreground: reads=%d, signals=%d, interrupts=%d", reads, signals, interrupts)
	}
}

func TestHeldStop_StartedAttemptWithoutBoundTargetIsUndelivered(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	if got := s.stop(t, 6); got != string(foregroundHeld) {
		t.Fatalf("Stop = %q, want held", got)
	}
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	// The disposition settles on the signal lane. An unrelated group is in
	// front, even though the requested attempt has authenticated its start.
	waittest.WaitFor(t, "the claimed hold to settle", func() bool {
		_, _, inflight := s.stopRecord(lifecycle.AttemptID(s.appAttemptID))
		return inflight == 0
	})
	s.recorder.assertNoStopDelivery(t)
	notice := s.awaitUndelivered(t)
	if notice.Attempt != s.appAttemptID || notice.Reason != "target-unavailable" {
		t.Fatalf("held Stop notice = %+v, want an undelivered Stop for %q", notice, s.appAttemptID)
	}
}

// TestSessionSignal_StopInThePrimedIntervalIsHeld is finding 3 of the review
// of 1e899f6a. The first early prompt_ready — PROMPT_COMMAND racing the DEBUG
// trap, the race nocx-xn63t.6.1 measured at 7-10 ms and the e2e's own trace
// shows at 22 — PRIMES the open attempt: the kernel keeps it (its start may
// still arrive) and the lane stops projecting it. A Stop landing in that
// interval must still find the attempt: the projection is not the authority on
// what is open, the domain's open attempts are.
func TestSessionSignal_StopInThePrimedIntervalIsHeld(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.submit(t, 5, "sleep 30")
	submitCommand(t, s.conn, s.sid, "sleep 30")

	// The early prompt_ready, over the open unstarted attempt.
	s.ingest(t, lifecyclePromptEvt())

	got := s.stop(t, 6)
	if got != string(foregroundHeld) {
		t.Fatalf("a Stop in the primed interval answered %q, want %q", got, foregroundHeld)
	}
	if n := s.recorder.interrupts(); n != 0 {
		t.Fatalf("interrupts written before the start = %d, want 0", n)
	}

	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))
	if params := s.awaitUndelivered(t); params.Attempt != s.appAttemptID {
		t.Fatalf("undelivered Stop names %q, want %q", params.Attempt, s.appAttemptID)
	}
	if n := s.recorder.interrupts(); n != 0 {
		t.Fatalf("interrupts written by the held Stop = %d, want 0", n)
	}
}

// TestInterrupt_Window_AQueuedByteIsDiscardedWhenItsAttemptClosesFirst is
// finding 1 of the review of 1e899f6a, driven through the transport's own
// interrupt path: the manual gesture checks the attempt at the write
// (internal/session.EnqueueInputIf), and the pty is what records whether it
// arrived.
//
// The window is BUILT, not raced for. The pty parks its writes, so the queue
// cannot drain; the interrupt is issued while a write is in flight, so the byte
// waits behind it; the attempt closes while it waits; and only then does the
// queue move. Nothing about that ordering is inferred from a sleep.
func TestInterrupt_Window_AQueuedByteIsDiscardedWhenItsAttemptClosesFirst(t *testing.T) {
	stand := newHeldStopStandWithGrace(t, 30*time.Second)
	stand.establish(t)
	stand.submit(t, 5, "sleep 30")
	attempt := lifecycle.AttemptID(stand.appAttemptID)

	// A write already in flight, so the byte below has nowhere to go yet.
	stand.recorder.holdWrites()
	submitCommand(t, stand.conn, stand.sid, "sleep 30")
	select {
	case <-stand.recorder.writesEntered():
	case <-time.After(20 * time.Second):
		t.Fatal("the command's own bytes never reached the write")
	}

	sess, err := stand.ws.registry.Get(session.ID(stand.sid))
	if err != nil {
		t.Fatalf("registry.Get: %v", err)
	}
	// The shell authenticates the start, so the attempt is a legitimate
	// addressee for an interrupt...
	stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), "sleep 30"))
	if !stand.ws.attemptIsOpenAndStarted(attempt) {
		t.Fatal("the condition the interrupt is written under is false at the start of the window")
	}

	// Issue the interrupt through the manual input policy.
	fb := sessionProtectedForeground{
		ctx:  t.Context(),
		s:    stand.ws,
		sid:  session.ID(stand.sid),
		sess: sess,
	}
	got := make(chan interruptResult, 1)
	go func() { got <- fb.Interrupt(attempt) }()

	// The attempt goes while the byte waits in the queue, and then the queue
	// moves.
	stand.ingest(t, lifecycleCompleteEvt(attempt, 130, lifecycleFence(0x0D)))
	if stand.ws.attemptIsOpenAndStarted(attempt) {
		t.Fatal("the completion did not close the attempt")
	}
	stand.recorder.releaseWrites()

	select {
	case result := <-got:
		if result != interruptDiscarded {
			t.Fatalf("interrupt result = %v, want interruptDiscarded", result)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Interrupt never answered")
	}
	if n := stand.recorder.interrupts(); n != 0 {
		t.Fatalf("an interrupt reached a pty after its attempt had gone: %d", n)
	}
	// This call is the WRITE's half, and that is all it is: the notice belongs
	// to a Stop the product ACCEPTED, and this test issues its own interrupt
	// without arming one (the settlement tests cover the rest: a notice is
	// spoken by whoever wins the settlement, and nothing armed one here).
	if n := stand.notices(); n != 0 {
		t.Fatalf("undelivered notices = %d; nothing accepted this Stop", n)
	}
}

func TestSignalUndelivered_DTOConformsToContract(t *testing.T) {
	params := signalUndeliveredParams{
		SessionID: "session", Signal: signalStop, Attempt: "attempt", Reason: undeliveredTargetUnavailable,
	}
	validateJSON(t, loadSchema(t, "session.signalUndelivered.schema.json"), mustMarshal(params),
		"session.signalUndelivered")
}

// TestHeldStop_UndeliveredReasonsAreToldAndRetained is the settlement itself,
// for every reason the renderer can be given: the notice goes out with that
// reason, and the obligation is kept unless its addressee has gone for good.
func TestHeldStop_UndeliveredReasonsAreToldAndRetained(t *testing.T) {
	// NOTHING is retained, on any reason (review major 1): the obligation is
	// settled once and removed. Re-arming is what let a stale hold be claimed
	// by a later attempt's closure and clear a successful retry's mark.
	for _, tc := range []struct {
		reason string
	}{
		{reason: undeliveredAttemptClosed},
		{reason: undeliveredTargetUnavailable},
		{reason: undeliveredUnsupported},
		{reason: undeliveredWriteRefused},
		{reason: undeliveredWriteFailed},
		{reason: undeliveredLaneRefused},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			stand := newHeldStopStand(t)
			stand.establish(t)
			stand.submit(t, 5, "sleep 30")
			attempt := lifecycle.AttemptID(stand.appAttemptID)
			if got := stand.stop(t, 6); got != string(foregroundHeld) {
				t.Fatalf("a Stop before the start answered %q, want %q", got, foregroundHeld)
			}

			stand.ws.discardHeldStop(attempt, tc.reason)

			params := stand.awaitUndelivered(t)
			if params.Reason != tc.reason || params.Attempt != stand.appAttemptID || params.Signal != signalStop {
				t.Fatalf("notice = %+v, want reason=%q attempt=%q signal=%q",
					params, tc.reason, stand.appAttemptID, signalStop)
			}
			if stand.ws.heldStopArmed(attempt) {
				t.Fatalf("the obligation survived reason %q; one hold has one settlement", tc.reason)
			}
		})
	}
}

// TestHeldStop_ARetryThatLandsIsWhatTheAttemptSays is review 3 items 2 and 4,
// run as the sequence the review describes and read where a person and the
// store read it: the lifecycle fact the block freezes from, and the ledger row a
// restore draws.
//
// Held, started, the delivery FAILS (the queue refuses the byte), the person
// presses Stop again, that retry LANDS, the command closes. The attempt's
// outcome is the retry's: a delivered interrupt from any path outranks an
// earlier failure, so the completion fact says delivered and the ledger says
// user-killed. It used to be first-wins, and the failed hold's undelivered
// painted the person's successful Stop as the program's own failure.
//
// And in between, item 4: the failure reaches the still-open block as STATE —
// the lane's fact is re-emitted carrying it — not only as the notice a full
// outbound queue drops. That fact is asserted on its own, without reading the
// notice at all.
func TestHeldStop_ARetryThatLandsIsWhatTheAttemptSays(t *testing.T) {
	stand := newHeldStopStandWithStore(t)
	stand.establish(t)
	stand.submit(t, 5, "sleep 30")
	attempt := lifecycle.AttemptID(stand.appAttemptID)
	if got := stand.stop(t, 6); got != string(foregroundHeld) {
		t.Fatalf("a Stop before the start answered %q, want %q", got, foregroundHeld)
	}

	submitCommand(t, stand.conn, stand.sid, "sleep 30")
	stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), "sleep 30"))

	// Item 4: the open attempt's fact carries the failure.
	open := factParams(t, stand.awaitMessages(t, "the open attempt's fact to carry the failed hold",
		func(msg json.RawMessage) bool {
			if !stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptOpen)(msg) {
				return false
			}
			return factParams(t, msg).SignalDelivery == signalDeliveryUndelivered
		})[0])
	if open.Attempt.State != lifecyclepub.AttemptOpen {
		t.Fatalf("the failure was carried on a %q fact, want the open attempt's", open.Attempt.State)
	}
	if stand.ws.heldStopArmed(attempt) {
		t.Fatal("a failed delivery re-armed its hold; one hold must have one settlement")
	}

	// The person retries Stop after the command authenticated its start.
	sendControl(t, stand.conn, "session.signal", map[string]any{"sessionId": stand.sid, "signal": "stop"}, 7)
	waittest.WaitForDetail(t, "the retry's interrupt to reach the pty",
		func() string { return fmt.Sprintf("interrupts=%d (want 1)", stand.recorder.interrupts()) },
		func() bool { return stand.recorder.interrupts() == 1 })
	stand.ingest(t, lifecycleCompleteEvt(attempt, 130, lifecycleFence(0x0F)))

	msgs := stand.awaitMessages(t, "the completion fact and the retry's answer",
		stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted), responseTo(7))
	if got := factParams(t, msgs[0]).SignalDelivery; got != signalDeliveryDelivered {
		t.Fatalf("the completion fact's signalDelivery = %q, want %q: the retry landed", got, signalDeliveryDelivered)
	}
	var env struct {
		Result signalWireResult `json:"result"`
	}
	if err := json.Unmarshal(msgs[1], &env); err != nil {
		t.Fatalf("unmarshal session.signal: %v", err)
	}
	if env.Result.Outcome != string(foregroundDelivered) {
		t.Fatalf("the retry answered %q, want %q", env.Result.Outcome, foregroundDelivered)
	}

	// The ledger row a restore draws says the person stopped it.
	row := mustEntry(t, stand.db, stand.appAttemptID)
	if row.Phase != content.PhaseClosed || len(row.Executions) == 0 {
		t.Fatalf("ledger row = phase %q with %d executions, want a closed row", row.Phase, len(row.Executions))
	}
	last := row.Executions[len(row.Executions)-1]
	if last.TerminationReason == nil || *last.TerminationReason != content.TermUserKilled {
		t.Fatalf("ledger termination reason = %v, want %q", last.TerminationReason, content.TermUserKilled)
	}
	// One notice: the failed hold's. The retry and the closure say nothing.
	if n := stand.notices(); n != 1 {
		t.Fatalf("undelivered notices = %d, want exactly 1 (the failed delivery)", n)
	}
}

// TestHeldStop_TheCompletionFactCarriesTheSettlement is review major 2: the
// outcome must be STATE the lifecycle fact carries, so a dropped notification
// or a reconnect cannot leave the renderer claiming a stop that never happened.
func TestHeldStop_TheCompletionFactCarriesTheSettlement(t *testing.T) {
	stand := newHeldStopStand(t)
	stand.establish(t)
	stand.submit(t, 5, "sleep 30")
	attempt := lifecycle.AttemptID(stand.appAttemptID)
	if got := stand.stop(t, 6); got != string(foregroundHeld) {
		t.Fatalf("a Stop before the start answered %q, want %q", got, foregroundHeld)
	}

	stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), "sleep 30"))
	stand.ingest(t, lifecycleCompleteEvt(attempt, 0, lifecycleFence(0x10)))

	// The COMPLETION fact is what a renderer settles on — not whichever fact
	// happens to be next on the socket: the start published one of its own,
	// and reading "the next one" read that one whenever it had not been
	// drained yet. It must carry the settlement, validated against the
	// contract off the real socket.
	fact := factParams(t, stand.awaitMessages(t, "the completion fact",
		stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted))[0])
	if fact.SignalDelivery != signalDeliveryUndelivered {
		t.Fatalf("the lifecycle fact's signalDelivery = %q, want %q", fact.SignalDelivery, signalDeliveryUndelivered)
	}
	if delivered, _, _ := stand.stopRecord(attempt); delivered {
		t.Fatal("the held Stop was recorded as delivered")
	}
}

// TestHeldStop_ASessionThatIsGoneSettlesWithoutANotice pins the ONE branch of
// the held delivery that is deliberately silent, because a review of 0d01bfc6
// read it as a missed notice.
//
// It is not missed: capability.SessionOperations.ForSession refuses only when
// the registry has no such session, and notification resolves that session's
// CURRENT subscriber — which a session that is not in the registry does not
// have. A notice here would put nothing on any wire. What the branch must do is
// settle the obligation rather than leave it behind, and that is what this
// asserts, together with the silence that made it look wrong.
func TestHeldStop_ASessionThatIsGoneSettlesWithoutANotice(t *testing.T) {
	stand := newHeldStopStand(t)
	stand.establish(t)
	stand.submit(t, 5, "sleep 30")
	attempt := lifecycle.AttemptID(stand.appAttemptID)
	if got := stand.stop(t, 6); got != string(foregroundHeld) {
		t.Fatalf("a Stop before the start answered %q, want %q", got, foregroundHeld)
	}
	if !stand.ws.heldStopArmed(attempt) {
		t.Fatal("the Stop was not held")
	}

	// The session goes before anything could deliver for it. The registry is
	// the authority ForSession consults, so this is exactly the case.
	//
	// Closing it also starts the session's own teardown on ANOTHER goroutine
	// (monitorExit), which takes the session's Stop records with it
	// (dropStopStatesFor). That teardown is the session's closing event for
	// the record, and this test used to race it: read before the teardown
	// ran, the record said "undelivered"; read after, it was gone and said
	// nothing — 2 runs in 200 under -race (nocx-2v80t.3.43). So the test waits
	// for the teardown itself, on the record's own change signal, which the
	// drop closes — an observable, never a duration — and the delivery then
	// runs against a session whose records are gone, as it does whenever the
	// lane reaches it after the session ended.
	stand.ws.stopStateMu.Lock()
	rec := stand.ws.stopStates[attempt]
	stand.ws.stopStateMu.Unlock()
	if rec == nil {
		t.Fatal("the held Stop has no record")
	}
	// The lane task has claimed the hold — the claim comes first, and the
	// delivery settles what it claimed — and the session goes before it
	// delivers.
	held, ok := stand.ws.claimHeldStop(attempt)
	if !ok || held.sid != session.ID(stand.sid) {
		t.Fatalf("claimHeldStop = (%q, %v), want the stand's session", held.sid, ok)
	}
	stand.ws.stopStateMu.Lock()
	dropped := rec.changed
	stand.ws.stopStateMu.Unlock()
	if err := stand.ws.registry.Close(session.ID(stand.sid)); err != nil {
		t.Fatalf("registry.Close: %v", err)
	}
	<-dropped
	stand.ws.deliverHeldStop(t.Context(), held, attempt)

	// Nothing claims a Stop landed for a session that no longer exists: the
	// record went with its session, and no delivery resurrected it.
	if got := stand.ws.signalDeliveryFor(lifecyclepub.Fact{
		Attempt: &lifecyclepub.Attempt{ID: stand.appAttemptID, State: lifecyclepub.AttemptCompleted},
	}); got != "" {
		t.Fatalf("the record of a gone session says %q, want nothing — it goes with its session", got)
	}
	// And the silence is the correct outcome, not an oversight: there is no
	// subscriber to have been told. It is read straight off the socket with NO
	// window at all, because the settlement on this path is synchronous — the
	// delivery above has already returned, and nothing it could have told
	// anybody is still in flight (AGENTS.md: wait on an observable, never on a
	// duration). What keeps it from being vacuous is the neighbouring case: the
	// same stand, the same notice path, and a refusal that is NOT the session's
	// end does reach the person (TestHeldStop_StartedAttemptWithoutBoundTargetIsUndelivered).
	if n := stand.notices(); n != 0 {
		t.Fatalf("undelivered notices = %d for a session that no longer exists", n)
	}
}

// ── 2. the discard ────────────────────────────────────────────────────────

// TestSessionSignal_AHeldStopIsDiscardedWhenTheAttemptNeverStarts: the line
// was discarded before bash's DEBUG trap ever fired (case 2 of
// nocx-xn63t.6.1, reproduced 40/40), so no start is coming. The held Stop is
// dropped — and, the part a person can be hurt by, it can never reach a LATER
// command.
func TestSessionSignal_AHeldStopIsDiscardedWhenTheAttemptNeverStarts(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.submit(t, 5, "sleep 30")
	if got := s.stop(t, 6); got != string(foregroundHeld) {
		t.Fatalf("a Stop before the start answered %q, want %q", got, foregroundHeld)
	}

	// A prompt_ready arriving over an open, unstarted attempt is the
	// PROMPT_COMMAND/DEBUG race; the SECOND one with no start between them is
	// the shell reporting, twice, that nothing is running.
	s.ingest(t, lifecyclePromptEvt())
	s.ingest(t, lifecyclePromptEvt())

	// A fresh command, and the start the shell really sends for it.
	s.submit(t, 7, "printf %s%s NEXT -OK")
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(2)), "printf NEXT-OK"))

	// The discarded Stop must not have reached it: the byte count would be 1
	// if the hold had survived the closure it belonged to.
	time.Sleep(200 * time.Millisecond)
	if got := s.recorder.interrupts(); got != 0 {
		t.Fatalf("a Stop held for a discarded attempt reached a later command: %d interrupts", got)
	}
}

// TestHeldStop_AnAttemptThatLeavesOpenDropsTheHold is the bookkeeping half of
// the discard, asserted where it lives: the obligation is gone, not merely
// unable to fire. Without it a Stop accepted in the window would sit in the
// transport's registry for the life of the session.
func TestHeldStop_AnAttemptThatLeavesOpenDropsTheHold(t *testing.T) {
	ws := NewWSServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)))
	const attempt = lifecycle.AttemptID("att-closed")
	// Armed through the same locked step StopTarget uses, because that is the
	// only way the obligation is ever recorded: the read that decided it and
	// the record must not be separable.
	ws.heldMu.Lock()
	ws.armHeldStopAndStateLocked(context.Background(), attempt, session.ID("sid-held"))
	ws.heldMu.Unlock()
	if _, ok := ws.claimHeldStop(attempt); !ok {
		t.Fatal("the hold was not recorded")
	}
	ws.heldMu.Lock()
	ws.armHeldStopAndStateLocked(context.Background(), attempt, session.ID("sid-held"))
	ws.heldMu.Unlock()
	ws.PublishAttemptClosed(context.Background(), attempt)
	if _, ok := ws.claimHeldStop(attempt); ok {
		t.Fatal("an attempt that left open left its held Stop behind")
	}
}

// TestHeldStop_ItsLinesCarryTheRequestThatAcceptedIt proves a held Stop's
// lines are written as the request that accepted it, from the arm to the
// settlement — which runs after that request has answered, on a context of its
// own. The per-test failure context of the e2e suite finds a backend line by
// its trace, so a Stop path logging without it was invisible exactly when it
// failed (nocx-zg3k3.14.16, CI run 38474071176).
func TestHeldStop_ItsLinesCarryTheRequestThatAcceptedIt(t *testing.T) {
	ws := NewWSServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)))
	ctx, _ := logtest.New(t)
	reqCtx, cancel := context.WithCancel(ctx)
	const attempt = lifecycle.AttemptID("att-traced")
	ws.heldMu.Lock()
	ws.armHeldStopAndStateLocked(reqCtx, attempt, session.ID("sid-held"))
	ws.heldMu.Unlock()
	// The request answers and its context ends; the hold outlives it.
	cancel()
	ws.PublishAttemptClosed(context.Background(), attempt)
	for _, want := range []string{
		"foreground signal: stop held until the shell starts the command",
		"foreground signal: the held Stop did not reach the command",
	} {
		if !logtest.WaitFor(ctx, time.Second, func(r logtest.Record) bool { return r.Message == want }) {
			t.Fatalf("the held Stop did not log %q as the accepting request", want)
		}
	}
}

// ── the obligation is DROPPED on every terminal path ──────────────────────
//
// The discard is bookkeeping, and bookkeeping is exactly what a byte count
// cannot see: "nothing was written" is true of a hold that was dropped, of one
// that is still waiting, and of one nobody ever armed. So each path that can
// end an attempt without its start asserts the OBLIGATION ITSELF is gone —
// through the same take the delivery uses — and that the path really did close
// the attempt, so the assertion cannot pass on a no-op.
//
// No pty here on purpose: nothing in this group writes a byte, and a stub
// registry keeps the seven paths one screen of code. The byte's own half lives
// in the recording-pty cases above.

// heldArm is one armed obligation plus everything needed to assert about it.
type heldArm struct {
	stand   *armedLoopStand
	attempt lifecycle.AttemptID
}

// armedLoopStand brings up the light stand: a stub registry, the REAL
// publisher, a real connection, and one lane with a live domain and nothing
// running — an app attempt is opened the way the renderer opens one, and the
// hold is armed through the same read the request path uses.
type armedLoopStand struct {
	ws     *WSServer
	pub    *lifecyclepub.Publisher
	conn   *websocket.Conn
	sid    session.ID
	lane   lifecycle.LaneID
	handle lifecycle.DomainHandle
	seq    uint64
	// nextID numbers the JSON-RPC calls this stand makes; the wire ids are the
	// test's to choose and every response is matched by id.
	nextID int
}

func newArmedLoopStand(t *testing.T) *armedLoopStand {
	t.Helper()
	logger := log.NewSlogAdapter(nil)
	pub := lifecyclepub.New(lifecycle.New(lifecycle.Options{}))
	ws := NewWSServer(logger, newRegWithStub(logger), WithLifecyclePublisher(pub))
	pub.SetEmitter(ws)
	// Owner: the test process; closing event: the Stop at the end of the test.
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	if err := pub.BindTransport("T", noopPort{}); err != nil {
		t.Fatalf("BindTransport: %v", err)
	}
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	s := &armedLoopStand{ws: ws, pub: pub, conn: conn, sid: session.ID(openSessionOnConn(t, ws, conn, 1))}
	s.lane = lifecycle.LaneID("lane-armed-loop")
	first := s.openLane(t, s.lane)
	s.handle, s.seq = first.handle, first.seq
	return s
}

func (s *armedLoopStand) ingest(t *testing.T, evt lifecycle.Event) {
	t.Helper()
	s.seq++
	mustLifecycleIngest(t, s.pub, "T", lifecycleEnv(s.lane, s.handle, s.seq, evt))
}

// armedLane is one live lane of the light stand: its domain, and the envelope
// sequence it is at. Tests that need more than one lane on a session keep one
// per lane, because a lane carries its own domain and counter.
type armedLane struct {
	lane   lifecycle.LaneID
	handle lifecycle.DomainHandle
	seq    uint64
}

// openLane brings one more lane live on the same session, with its own domain.
// Two lanes on one session is the ordinary shape these tests work in — the
// resolver has always documented lane→session as many-to-one.
func (s *armedLoopStand) openLane(t *testing.T, lane lifecycle.LaneID) armedLane {
	t.Helper()
	s.ws.RegisterLifecycleLane(lane, s.sid)
	h, err := s.pub.RequestDomain(lane, nil, "T")
	if err != nil {
		t.Fatalf("RequestDomain(%s): %v", lane, err)
	}
	l := armedLane{lane: lane, handle: h, seq: 1}
	mustLifecycleIngest(t, s.pub, "T", lifecycleEnv(lane, h, l.seq, lifecycleHelloEvt()))
	ackEstablishmentFrom(t, s.pub, lane, h, s.conn)
	return l
}

func (s *armedLoopStand) ingestOn(t *testing.T, l armedLane, evt lifecycle.Event) {
	t.Helper()
	l.seq++
	mustLifecycleIngest(t, s.pub, "T", lifecycleEnv(l.lane, l.handle, l.seq, evt))
}

// submitOn opens one app attempt on that lane, as the renderer does.
func (s *armedLoopStand) submitOn(t *testing.T, l armedLane, command string) lifecycle.AttemptID {
	t.Helper()
	s.nextID++
	res := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, s.conn, "lifecycle.submitAttempt", map[string]string{
		"domain": string(l.handle.Domain), "command": command, "cwd": "/tmp", "host": "", "source": "user",
	}, s.nextID))
	if res.ID == "" {
		t.Fatal("lifecycle.submitAttempt opened no attempt")
	}
	return lifecycle.AttemptID(res.ID)
}

func (s *armedLoopStand) openLaneAndSubmit(t *testing.T, lane lifecycle.LaneID) lifecycle.AttemptID {
	t.Helper()
	return s.submitOn(t, s.openLane(t, lane), "sleep 30")
}

// arm opens an app attempt and arms the hold for it through the real read: the
// request path's StopTarget, which is the only thing that ever arms one.
func (s *armedLoopStand) arm(t *testing.T) heldArm {
	t.Helper()
	res := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, s.conn, "lifecycle.submitAttempt", map[string]string{
		"domain": string(s.handle.Domain), "command": "sleep 30", "cwd": "/tmp", "host": "", "source": "user",
	}, 40))
	fb := sessionProtectedForeground{ctx: t.Context(), s: s.ws, sid: s.sid}
	target, ok := fb.StopTarget()
	if !ok || target.Started || string(target.Attempt) != res.ID {
		t.Fatalf("StopTarget = (%q, started=%v, ok=%v), want the open unstarted attempt %q",
			target.Attempt, target.Started, ok, res.ID)
	}
	if !s.ws.heldStopArmed(lifecycle.AttemptID(res.ID)) {
		t.Fatal("the read that answered the Stop did not arm the hold for it")
	}
	return heldArm{stand: s, attempt: lifecycle.AttemptID(res.ID)}
}

// assertDropped is the assertion this whole group exists for, for the paths
// that end the attempt IN THE KERNEL: the attempt really did leave `open` (so
// the case cannot pass vacuously) and the obligation is gone — through the same
// take the delivery itself uses.
func (a heldArm) assertDropped(t *testing.T, path string) {
	t.Helper()
	if current, ok := a.stand.pub.Attempt(a.attempt); ok && current.State == lifecycle.AttemptOpen {
		t.Fatalf("%s did not close the attempt — this case would pass vacuously", path)
	}
	a.assertHoldGone(t, path)
}

// assertHoldGone is the half every path must satisfy. A session ending does not
// reach into the kernel — the transport's teardown is what ends it — so the
// attempt may still read open there while the only thing that could ever
// discharge the obligation has gone.
func (a heldArm) assertHoldGone(t *testing.T, path string) {
	t.Helper()
	if _, ok := a.stand.ws.claimHeldStop(a.attempt); ok {
		t.Fatalf("the held Stop survived %s", path)
	}
}

// TestHeldStop_ARefusedFrameThatRevokesStillDropsTheHold is finding 5 of the
// review of 1e899f6a: a desynchronized domain can expire its scan budget on an
// ingest that is then REFUSED, and the revoke that closed the open attempt
// happens before the refusal. Reporting transitions only on the success path
// left the obligation (and the renderer's mark) behind.
//
// The clock is the test's, so the expiry is exact rather than waited for: the
// episode opens with a small garbage report under every budget, the scan
// window elapses on the fake clock, and the next authenticated frame is the one
// whose budget check revokes the domain.
func TestHeldStop_ARefusedFrameThatRevokesStillDropsTheHold(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	now := time.Unix(1_700_000_000, 0)
	kernel := lifecycle.New(lifecycle.Options{Now: func() time.Time { return now }})
	pub := lifecyclepub.New(kernel)
	ws := NewWSServer(logger, newRegWithStub(logger), WithLifecyclePublisher(pub))
	pub.SetEmitter(ws)
	// Owner: the test process; closing event: the Stop at the end of the test.
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	if err := pub.BindTransport("T", noopPort{}); err != nil {
		t.Fatalf("BindTransport: %v", err)
	}
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	sid := session.ID(openSessionOnConn(t, ws, conn, 1))
	const lane = lifecycle.LaneID("lane-revoked-frame")
	ws.RegisterLifecycleLane(lane, sid)
	h, err := pub.RequestDomain(lane, nil, "T")
	if err != nil {
		t.Fatalf("RequestDomain: %v", err)
	}
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 1, lifecycleHelloEvt()))
	ackEstablishmentFrom(t, pub, lane, h, conn)

	res := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, conn, "lifecycle.submitAttempt", map[string]string{
		"domain": string(h.Domain), "command": "sleep 30", "cwd": "/tmp", "host": "", "source": "user",
	}, 40))
	attempt := lifecycle.AttemptID(res.ID)
	fb := sessionProtectedForeground{ctx: t.Context(), s: ws, sid: sid}
	if _, ok := fb.StopTarget(); !ok {
		t.Fatal("StopTarget did not name the open unstarted attempt")
	}

	// The episode opens, well inside every budget.
	if err := pub.NotifyGap("T", h.Domain, 1, 1); err != nil {
		t.Fatalf("NotifyGap: %v", err)
	}
	// The scan window elapses. The NEXT frame is refused for arriving at a
	// desynchronized domain — and the budget check runs ahead of that refusal.
	now = now.Add(24 * time.Hour)
	if err := pub.Ingest(context.Background(), "T", lifecycleEnv(lane, h, 2, lifecycleStartEvt(nil, "sleep 30"))); err == nil {
		t.Fatal("a frame into a revoked domain must be refused")
	}

	if current, ok := pub.Attempt(attempt); ok && current.State == lifecycle.AttemptOpen {
		t.Fatal("the budget expiry did not close the attempt — this case would pass vacuously")
	}
	if _, ok := ws.claimHeldStop(attempt); ok {
		t.Fatal("the held Stop survived a revocation on a refused frame")
	}
}

func TestHeldStop_EveryTerminalPathWithoutAStartDropsTheHold(t *testing.T) {
	for _, tc := range []struct {
		name string
		// drive runs the one mutation that ends the attempt without a start.
		drive func(t *testing.T, s *armedLoopStand, arm heldArm)
		// holdOnly marks the one path that does not close the attempt in the
		// kernel (see assertHoldGone).
		holdOnly bool
	}{
		{
			// The prompt_ready with no start: the line was discarded before the
			// DEBUG trap fired, and the shell reports its prompt a second time.
			name: "a second prompt_ready with no start between them",
			drive: func(t *testing.T, s *armedLoopStand, arm heldArm) {
				s.ingest(t, lifecyclePromptEvt())
				s.ingest(t, lifecyclePromptEvt())
			},
		},
		{
			name: "the domain closes under the open attempt",
			drive: func(t *testing.T, s *armedLoopStand, arm heldArm) {
				s.ingest(t, lifecycle.Event{Kind: lifecycle.KindDomainClosed, DomainClosed: &lifecycle.DomainClosedEvent{}})
			},
		},
		{
			// Framing corruption past the lane's budgets revokes it, and a
			// revoked domain's open attempts go unknown.
			name: "the lane's desync budget revokes it",
			drive: func(t *testing.T, s *armedLoopStand, arm heldArm) {
				// Two reports: the first opens the desync episode and records
				// the garbage, the second accumulates it and is the one the
				// budget is checked on (kernel.go's notifyGapLocked).
				for i := 0; i < 2; i++ {
					if err := s.pub.NotifyGap("T", s.handle.Domain, 1<<20, 1<<20); err != nil {
						t.Fatalf("NotifyGap #%d: %v", i+1, err)
					}
				}
			},
		},
		{
			// A fresh submit closes a PRIMED attempt (the shell reached a
			// prompt twice with nothing attaching): the publisher's own
			// SubmitAttempt is the second mutation that can do it.
			name: "a fresh submit closes the primed attempt",
			drive: func(t *testing.T, s *armedLoopStand, arm heldArm) {
				s.ingest(t, lifecyclePromptEvt())
				if _, err := s.pub.SubmitAttempt(s.handle.Domain, "echo next", "/tmp", "", ""); err != nil {
					t.Fatalf("SubmitAttempt: %v", err)
				}
			},
		},
		{
			name: "the attempt is explicitly abandoned",
			drive: func(t *testing.T, s *armedLoopStand, arm heldArm) {
				if err := s.pub.AbandonAttempt(arm.attempt); err != nil {
					t.Fatalf("AbandonAttempt: %v", err)
				}
			},
		},
		{
			name: "the transport is lost",
			drive: func(t *testing.T, s *armedLoopStand, arm heldArm) {
				if err := s.pub.TransportLost("T"); err != nil {
					t.Fatalf("TransportLost: %v", err)
				}
			},
		},
		{
			name: "the session ends",
			drive: func(t *testing.T, s *armedLoopStand, arm heldArm) {
				jsonrpcCallWithID(t, s.conn, "close", map[string]string{"sessionId": string(s.sid)}, 41)
			},
			// The kernel is not told: the session's teardown is the transport's
			// own, and the obligation goes with it.
			holdOnly: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stand := newArmedLoopStand(t)
			arm := stand.arm(t)
			tc.drive(t, stand, arm)
			if tc.holdOnly {
				arm.assertHoldGone(t, tc.name)
				return
			}
			arm.assertDropped(t, tc.name)
		})
	}
}

// TestStopTarget_OneStartedAttemptWinsOverAPendingOne is finding 6 of the
// review of 1e899f6a. The documented policy is "a started attempt wins", and
// the first implementation returned on the first second-candidate it met, so
// Go's map order — not the policy — decided whether a running command could be
// addressed at all.
func TestStopTarget_OneStartedAttemptWinsOverAPendingOne(t *testing.T) {
	// TWO attempts on their way and one running: the policy says a started
	// attempt wins, and the first implementation returned on the second
	// candidate it met — so a running command was unaddressable whenever two
	// submits were in flight anywhere in the session, for reasons Go's map
	// order decided. The answer must not depend on that order, so it is asked
	// many times (one ranged order each).
	stand := newArmedLoopStand(t)
	pendingA := stand.openLaneAndSubmit(t, lifecycle.LaneID("lane-pending-a"))
	pendingB := stand.openLaneAndSubmit(t, lifecycle.LaneID("lane-pending-b"))
	startedLane := stand.openLane(t, lifecycle.LaneID("lane-started"))
	started := stand.submitOn(t, startedLane, "sleep 30")
	stand.ingestOn(t, startedLane, lifecycleStartEvt(nil, "sleep 30"))

	// The state the case is ABOUT, asserted rather than assumed: three open
	// attempts, two of them unstarted and one started. A stand that failed to
	// open one of them would make everything below vacuous.
	for _, id := range []lifecycle.AttemptID{pendingA, pendingB} {
		current, ok := stand.pub.Attempt(id)
		if !ok || current.State != lifecycle.AttemptOpen || current.Started {
			t.Fatalf("attempt %q is not an open unstarted attempt: %+v (ok=%v)", id, current, ok)
		}
	}
	if current, ok := stand.pub.Attempt(started); !ok || current.State != lifecycle.AttemptOpen || !current.Started {
		t.Fatalf("attempt %q is not an open started attempt: %+v (ok=%v)", started, current, ok)
	}

	fb := sessionProtectedForeground{ctx: t.Context(), s: stand.ws, sid: stand.sid}
	for i := 0; i < 40; i++ {
		target, ok := fb.StopTarget()
		if !ok {
			t.Fatalf("resolution %d refused with one started and two pending attempts; the started one wins", i)
		}
		if !target.Started || target.Attempt != started {
			t.Fatalf("resolution %d named (%q, started=%v), want the started attempt %q",
				i, target.Attempt, target.Started, started)
		}
	}

	// And the refuse case stays a refusal: two attempts on their way and
	// nothing running, one obligation, no honest way to pick.
	two := newArmedLoopStand(t)
	two.openLaneAndSubmit(t, lifecycle.LaneID("lane-pending-a"))
	two.openLaneAndSubmit(t, lifecycle.LaneID("lane-pending-b"))
	fb2 := sessionProtectedForeground{ctx: t.Context(), s: two.ws, sid: two.sid}
	for i := 0; i < 40; i++ {
		if target, ok := fb2.StopTarget(); ok {
			t.Fatalf("resolution %d of two pending attempts returned %q; want a refusal", i, target.Attempt)
		}
	}
}

// ── 3. two Stops, one interrupt ───────────────────────────────────────────

// TestSessionSignal_ASecondStopBeforeTheStartIsTheSameObligation: pressing
// Stop twice in the window records one waiting obligation.
func TestSessionSignal_ASecondStopBeforeTheStartIsTheSameObligation(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.submit(t, 5, "sleep 30")

	for _, id := range []int{6, 7} {
		if got := s.stop(t, id); got != string(foregroundHeld) {
			t.Fatalf("Stop #%d before the start answered %q, want %q", id-5, got, foregroundHeld)
		}
	}
	if got := s.recorder.interrupts(); got != 0 {
		t.Fatalf("interrupts written before the start = %d, want 0", got)
	}

	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))
	if params := s.awaitUndelivered(t); params.Attempt != s.appAttemptID {
		t.Fatalf("undelivered Stop names %q, want %q", params.Attempt, s.appAttemptID)
	}
	s.recorder.assertNoStopDelivery(t)
	if _, undelivered, inflight := s.stopRecord(lifecycle.AttemptID(s.appAttemptID)); !undelivered || inflight != 0 {
		t.Fatalf("held Stop record has undelivered=%v and inflight=%d, want one settled refusal", undelivered, inflight)
	}
}

// ── 4. after the start, nothing changed ───────────────────────────────────

// TestSessionSignal_StopAfterTheStartIsStillDeliveredImmediately: once the
// shell has authenticated the start, a Stop is the ordinary one — the byte
// goes in on the request's own lane, with no waiting on anything else.
func TestSessionSignal_StopAfterTheStartIsStillDeliveredImmediately(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	attempt := s.submit(t, 5, "sleep 30")
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	// Sent without waiting for its own answer: the byte is written inside the
	// call, and the completion that closes Stop's promise is delivered after.
	sendControl(t, s.conn, "session.signal", map[string]any{"sessionId": s.sid, "signal": "stop"}, 9)
	waittest.WaitFor(t, "the stop's interrupt to reach the pty",
		func() bool { return s.recorder.interrupts() == 1 })
	// The completion names the APP's id, which is the attempt's identity: the
	// shell's own id (named in its start above) is an alias the kernel keeps
	// internally and never resolves a completion by.
	s.ingest(t, lifecycleCompleteEvt(lifecycle.AttemptID(attempt.ID), 130, lifecycleFence(0x0C)))

	raw := tapWaitForID(t, s.tap, 9)
	var env struct {
		Result signalWireResult `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal session.signal: %v\nraw: %s", err, raw)
	}
	if env.Result.Outcome != string(foregroundDelivered) {
		t.Fatalf("a Stop after the start answered %q, want %q", env.Result.Outcome, foregroundDelivered)
	}
	if got := s.recorder.interrupts(); got != 1 {
		t.Fatalf("interrupts for one Stop after the start = %d, want exactly 1", got)
	}
}

// tapWaitForID waits for the response with this JSON-RPC id on the tap. The
// tap owns the reader, so a request whose answer arrives after the test has
// acted cannot go through tapCall.
func tapWaitForID(t *testing.T, tap *socketTap, id int) json.RawMessage {
	t.Helper()
	want := fmt.Sprintf("%d", id)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg, ok := <-tap.msgs:
			if !ok {
				t.Fatalf("socket closed before the response to id %d%s", id, socketClosedWhy)
			}
			var env struct {
				ID *json.RawMessage `json:"id"`
			}
			if json.Unmarshal(msg, &env) != nil || env.ID == nil || string(*env.ID) != want {
				continue
			}
			return msg
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatalf("no response to id %d", id)
	return nil
}

// ── the records end with the session, however it ends (review 3, leak) ─────

// TestHeldStop_AShellThatExitsTakesItsStopRecordsWithIt: a session whose shell
// simply exits is torn down by monitorExit, not by closeSession — and that is
// the ORDINARY way a session ends. The Stop records and the holds are the
// session's, so they must go on that path too, or a long-lived server keeps one
// per stopped command for the life of the process.
func TestHeldStop_AShellThatExitsTakesItsStopRecordsWithIt(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.submit(t, 5, "sleep 30")
	attempt := lifecycle.AttemptID(s.appAttemptID)
	if got := s.stop(t, 6); got != string(foregroundHeld) {
		t.Fatalf("a Stop before the start answered %q, want %q", got, foregroundHeld)
	}
	// The state the case is ABOUT, asserted rather than assumed: a hold and its
	// record exist before the shell goes.
	if !s.ws.heldStopArmed(attempt) || !s.ws.stopStateKnown(attempt) {
		t.Fatal("the held Stop recorded no hold or no record; the case below would be vacuous")
	}

	// The shell exits on its own. Nothing closes the session by hand.
	submitCommand(t, s.conn, s.sid, "exit")
	waittest.WaitForDetail(t, "the exited session's Stop records to be dropped",
		func() string {
			return fmt.Sprintf("held=%v record=%v", s.ws.heldStopArmed(attempt), s.ws.stopStateKnown(attempt))
		},
		func() bool { return !s.ws.heldStopArmed(attempt) && !s.ws.stopStateKnown(attempt) })
}

// TestHeldStop_ALadderStopIsTheAttemptsOutcomeToo: a Stop over a command in its
// OWN process group goes down the ladder, not through the byte — and that is the
// common interactive case. Its delivery is the attempt's record as much as a
// byte's is, or a retry that took the ladder after a held byte failed would be
// outranked by the failure (review 3 item 2), and the completion fact would
// paint the stopped command as the program's own failure.
func TestHeldStop_ALadderStopIsTheAttemptsOutcomeToo(t *testing.T) {
	stand := newHeldStopStand(t)
	stand.establishWith(t, true)
	// tail -f, for the reason TestSessionSignal_InterruptReachesTheRunningCommand
	// gives: its marker cannot reach the data plane before the process the
	// signal is for exists and is the foreground group's only member.
	marker := filepath.Join(t.TempDir(), "ladder-ready")
	if err := os.WriteFile(marker, []byte("LADDER-READY\n"), 0o600); err != nil {
		t.Fatalf("write the readiness marker: %v", err)
	}
	command := "tail -f '" + marker + "'"
	stand.submit(t, 5, command)
	attempt := lifecycle.AttemptID(stand.appAttemptID)
	submitCommand(t, stand.conn, stand.sid, command)
	stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), command))
	tapDataFor(t, stand.tap, stand.sid, "LADDER-READY", 20*time.Second)

	sendControl(t, stand.conn, "session.signal", map[string]any{"sessionId": stand.sid, "signal": "stop"}, 7)
	// The rung is recorded when it is SENT: observed on the record itself,
	// before the shell's completion is reported at all.
	waittest.WaitForDetail(t, "the ladder's first rung to be recorded against the attempt",
		func() string {
			d, u, n := stand.stopRecord(attempt)
			return fmt.Sprintf("delivered=%v undelivered=%v inflight=%d", d, u, n)
		},
		func() bool { delivered, _, _ := stand.stopRecord(attempt); return delivered })
	if n := stand.recorder.interrupts(); n != 0 {
		t.Fatalf("a ladder Stop wrote %d terminal interrupts; the group is signalled directly", n)
	}
	stand.ingest(t, lifecycleCompleteEvt(attempt, 130, lifecycleFence(0x11)))

	msgs := stand.awaitMessages(t, "the completion fact and the Stop's answer",
		stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted), responseTo(7))
	if got := factParams(t, msgs[0]).SignalDelivery; got != signalDeliveryDelivered {
		t.Fatalf("the completion fact's signalDelivery = %q, want %q", got, signalDeliveryDelivered)
	}
	var env struct {
		Result signalWireResult `json:"result"`
	}
	if err := json.Unmarshal(msgs[1], &env); err != nil {
		t.Fatalf("unmarshal session.signal: %v", err)
	}
	if env.Result.Outcome != string(foregroundDelivered) {
		t.Fatalf("the ladder Stop answered %q, want %q", env.Result.Outcome, foregroundDelivered)
	}
}

// A refused held Stop lets restore show the command's own completion.
func TestHeldStop_AReattachedPaneReadsTheCompletionFromTheLedger(t *testing.T) {
	stand := newHeldStopStandWithStore(t)
	stand.establish(t)
	stand.submit(t, 5, "sleep 30")
	attempt := lifecycle.AttemptID(stand.appAttemptID)
	if got := stand.stop(t, 6); got != string(foregroundHeld) {
		t.Fatalf("a Stop before the start answered %q, want %q", got, foregroundHeld)
	}
	stand.ws.getRx(session.ID(stand.sid)).setSubscriber(nil, nil)
	stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), "sleep 30"))
	stand.ingest(t, lifecycleCompleteEvt(attempt, 0, lifecycleFence(0x12)))
	stand.ingest(t, lifecyclePromptEvt())

	waittest.WaitFor(t, "the held Stop to settle without delivery", func() bool {
		delivered, undelivered, inflight := stand.stopRecord(attempt)
		return !delivered && undelivered && inflight == 0
	})

	// A fresh connection reattaches and reads what a restore reads.
	connB := connectWS(t, stand.ws)
	t.Cleanup(func() { _ = connB.Close() })
	tapB := newSocketTap(connB)
	at := tapCall(t, connB, tapB, 2, "attach", map[string]any{"sessionId": stand.sid, "offset": 0})
	var atEnv struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(at, &atEnv); err != nil || atEnv.Error != nil {
		t.Fatalf("attach: %v %+v", err, atEnv.Error)
	}
	raw := tapCall(t, connB, tapB, 3, "ledger.query",
		map[string]any{"scope": "everywhere", "paneId": heldStopPane, "limit": 50})
	result := resultOf(t, raw)
	validateJSON(t, loadSchema(t, "ledger.query.schema.json"), result, "ledger.query, over the wire")
	var page ledgerQueryResponse
	if err := json.Unmarshal(result, &page); err != nil {
		t.Fatalf("ledger.query result: %v", err)
	}
	for _, row := range page.Entries {
		if row.ID != stand.appAttemptID {
			continue
		}
		if row.Status != string(content.EntrySuccess) || row.ExitCode == nil || *row.ExitCode != 0 {
			t.Fatalf("the command's row = status %q exit %v, want success/0", row.Status, row.ExitCode)
		}
		if row.TerminationReason != nil && *row.TerminationReason == string(content.TermUserKilled) {
			t.Fatal("restore reported a user kill for a command that completed on its own")
		}
		return
	}
	t.Fatalf("ledger.query for the pane has no row for the completed attempt %q: %+v", stand.appAttemptID, page.Entries)
}

// TestStopDelivery_LiveReplayAndLedgerAgree proves over the real WebSocket that
// the coordinator's authoritative Stop delivery verdict is identical on the
// live completion lifecycle.changed frame, on attach ReplayLane, and in the
// persisted ledger.query row (nocx-6vgu1).
func TestStopDelivery_LiveReplayAndLedgerAgree(t *testing.T) {
	cases := []struct {
		name       string
		wantSignal string
		wantReason string
	}{
		{name: "delivered-stop", wantSignal: signalDeliveryDelivered, wantReason: string(content.TermUserKilled)},
		{name: "late-ack-after-grace", wantSignal: signalDeliveryUndelivered, wantReason: string(content.TermCompleted)},
		{name: "undelivered-held-stop", wantSignal: signalDeliveryUndelivered, wantReason: string(content.TermCompleted)},
		{name: "no-stop", wantSignal: "", wantReason: string(content.TermCompleted)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stand := newHeldStopStandWithStore(t)
			var attempt lifecycle.AttemptID
			var live lifecycleChangedParams

			switch tc.name {
			case "delivered-stop":
				stand.establishWith(t, true)
				marker := filepath.Join(t.TempDir(), "parity-ready")
				if err := os.WriteFile(marker, []byte("PARITY-READY\n"), 0o600); err != nil {
					t.Fatalf("write readiness marker: %v", err)
				}
				command := "tail -f '" + marker + "'"
				stand.submit(t, 5, command)
				attempt = lifecycle.AttemptID(stand.appAttemptID)
				submitCommand(t, stand.conn, stand.sid, command)
				stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), command))
				tapDataFor(t, stand.tap, stand.sid, "PARITY-READY", 20*time.Second)
				sendControl(t, stand.conn, "session.signal", map[string]any{"sessionId": stand.sid, "signal": "stop"}, 7)
				waittest.WaitForDetail(t, "the Stop rung to be recorded against the attempt",
					func() string {
						d, u, n := stand.stopRecord(attempt)
						return fmt.Sprintf("delivered=%v undelivered=%v inflight=%d", d, u, n)
					},
					func() bool { delivered, _, _ := stand.stopRecord(attempt); return delivered })
				stand.ingest(t, lifecycleCompleteEvt(attempt, 130, lifecycleFence(0x21)))
				msgs := stand.awaitMessages(t, "the completion fact and Stop reply",
					stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted), responseTo(7))
				live = factParams(t, msgs[0])
			case "late-ack-after-grace":
				stand.establishWith(t, true)
				marker := filepath.Join(t.TempDir(), "late-ack-ready")
				if err := os.WriteFile(marker, []byte("LATE-ACK-READY\n"), 0o600); err != nil {
					t.Fatalf("write readiness marker: %v", err)
				}
				command := "tail -f '" + marker + "'"
				stand.submit(t, 5, command)
				attempt = lifecycle.AttemptID(stand.appAttemptID)
				submitCommand(t, stand.conn, stand.sid, command)
				stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), command))
				tapDataFor(t, stand.tap, stand.sid, "LATE-ACK-READY", 20*time.Second)

				// Hold the Stop acknowledgement after the real signal succeeds,
				// so completion latches undelivered at SignalGrace while the
				// ack is still in flight.
				stand.recorder.holdSignalAcks()
				t.Cleanup(stand.recorder.releaseSignalAcks)
				sendControl(t, stand.conn, "session.signal", map[string]any{"sessionId": stand.sid, "signal": "stop"}, 7)
				select {
				case <-stand.recorder.signalAcksEntered():
				case <-time.After(20 * time.Second):
					t.Fatal("timed out waiting for Stop signal syscall to pause before acknowledgement")
				}
				if delivered, _, inflight := stand.stopRecord(attempt); delivered || inflight != 1 {
					t.Fatalf("before completion: delivered=%v inflight=%d, want false/1", delivered, inflight)
				}
				stand.ingest(t, lifecycleCompleteEvt(attempt, 130, lifecycleFence(0x24)))
				live = factParams(t, stand.awaitMessages(t, "the completion fact while ack is held",
					stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted))[0])
				if delivered, _, inflight := stand.stopRecord(attempt); delivered || inflight != 1 {
					t.Fatalf("after completion before release: delivered=%v inflight=%d, want false/1", delivered, inflight)
				}

				// Release the delayed acknowledgement and wait for settleStopDelivery
				// to run before reattaching; it must not flip the locked verdict.
				stand.recorder.releaseSignalAcks()
				stand.awaitMessages(t, "the delayed Stop reply", responseTo(7))
				waittest.WaitForDetail(t, "the delayed Stop acknowledgement to finish settling",
					func() string {
						d, u, n := stand.stopRecord(attempt)
						return fmt.Sprintf("delivered=%v undelivered=%v inflight=%d", d, u, n)
					},
					func() bool { _, _, inflight := stand.stopRecord(attempt); return inflight == 0 })
				if delivered, _, _ := stand.stopRecord(attempt); delivered {
					t.Fatal("late Stop acknowledgement flipped delivered=true after completion verdict locked undelivered")
				}
			case "undelivered-held-stop":
				stand.establish(t)
				stand.submit(t, 5, "sleep 30")
				attempt = lifecycle.AttemptID(stand.appAttemptID)
				if got := stand.stop(t, 6); got != string(foregroundHeld) {
					t.Fatalf("held Stop outcome = %q, want %q", got, foregroundHeld)
				}
				stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), "sleep 30"))
				stand.ingest(t, lifecycleCompleteEvt(attempt, 130, lifecycleFence(0x22)))
				live = factParams(t, stand.awaitMessages(t, "the completion fact",
					stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted))[0])
			case "no-stop":
				stand.establish(t)
				stand.submit(t, 5, "sleep 30")
				attempt = lifecycle.AttemptID(stand.appAttemptID)
				stand.ingest(t, lifecycleStartEvt(new(stand.shellIDFor(1)), "sleep 30"))
				stand.ingest(t, lifecycleCompleteEvt(attempt, 130, lifecycleFence(0x23)))
				live = factParams(t, stand.awaitMessages(t, "the completion fact",
					stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted))[0])
			}

			if live.SignalDelivery != tc.wantSignal {
				t.Fatalf("live signalDelivery = %q, want %q", live.SignalDelivery, tc.wantSignal)
			}
			if live.Attempt == nil || live.Attempt.ExitCode == nil || *live.Attempt.ExitCode != 130 {
				t.Fatalf("live exitCode = %+v, want 130", live.Attempt)
			}

			// Reattach over a fresh WebSocket and confirm ReplayLane emits the exact same verdict.
			stand.ws.getRx(session.ID(stand.sid)).setSubscriber(nil, nil)
			connB := connectWS(t, stand.ws)
			t.Cleanup(func() { _ = connB.Close() })
			tapB := newSocketTap(connB)
			at := tapCall(t, connB, tapB, 2, "attach", map[string]any{"sessionId": stand.sid, "offset": 0})
			var atEnv struct {
				Error *jsonrpcErrorObj `json:"error"`
			}
			if err := json.Unmarshal(at, &atEnv); err != nil || atEnv.Error != nil {
				t.Fatalf("attach: %v %+v", err, atEnv.Error)
			}
			matchCompleted := stand.factAbout(t, stand.appAttemptID, lifecyclepub.AttemptCompleted)
			var replayedMsg json.RawMessage
			deadline := time.Now().Add(wantWithin)
			for replayedMsg == nil && time.Now().Before(deadline) {
				select {
				case msg, ok := <-tapB.msgs:
					if !ok {
						t.Fatal("reattached socket closed before replayed completion lifecycle.changed")
					}
					if matchCompleted(msg) {
						replayedMsg = msg
					}
				case <-time.After(100 * time.Millisecond):
				}
			}
			if replayedMsg == nil {
				t.Fatal("timed out waiting for replayed completion lifecycle.changed")
			}
			replayed := factParams(t, replayedMsg)
			if replayed.SignalDelivery != live.SignalDelivery {
				t.Fatalf("replayed signalDelivery = %q, live = %q", replayed.SignalDelivery, live.SignalDelivery)
			}
			if replayed.Attempt == nil || replayed.Attempt.ExitCode == nil || *replayed.Attempt.ExitCode != 130 {
				t.Fatalf("replayed exitCode = %+v, want 130", replayed.Attempt)
			}

			// Verify ledger.query agrees with both live and replayed facts.
			raw := tapCall(t, connB, tapB, 3, "ledger.query",
				map[string]any{"scope": "everywhere", "paneId": heldStopPane, "limit": 50})
			result := resultOf(t, raw)
			validateJSON(t, loadSchema(t, "ledger.query.schema.json"), result, "ledger.query, over the wire")
			var page ledgerQueryResponse
			if err := json.Unmarshal(result, &page); err != nil {
				t.Fatalf("ledger.query result: %v", err)
			}
			for _, row := range page.Entries {
				if row.ID != stand.appAttemptID {
					continue
				}
				if row.Status != string(content.EntryFailure) || row.ExitCode == nil || *row.ExitCode != 130 {
					t.Fatalf("ledger row = status %q exit %v, want failure/130", row.Status, row.ExitCode)
				}
				if row.TerminationReason == nil || *row.TerminationReason != tc.wantReason {
					t.Fatalf("ledger terminationReason = %v, want %q", row.TerminationReason, tc.wantReason)
				}
				return
			}
			t.Fatalf("ledger.query has no row for %q: %+v", stand.appAttemptID, page.Entries)
		})
	}
}
