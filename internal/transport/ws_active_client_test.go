package transport

// The client that attached last becomes active, and the channel resizes to it
// (nocx-eidfb.2).
//
// nocx-eidfb.1 moved the size DECISION to the backend: the client measures,
// the backend decides, and a session starts at the default when it has no opening measurement.
// What it left undecided is whose measurement the shared channel takes when
// more than one client has held the session. This file is that answer, at the
// seam a person reaches: two windows, one pane, and the terminal ending up the
// size of the window someone is actually looking at.
//
// The reference is herdr's, not tmux's: the shared pane runtime is derived
// from the FOREGROUND client — the newcomer becomes foreground on connect and
// the runtime resizes to it (src/server/headless.rs) — while rendering stays
// each client's own. tmux would fit the shared runtime to the smallest
// attached client instead, which punishes the big window for the small one's
// existence. nocx's layout half is free, because each window is a DOM that
// lays itself out.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/waittest"
)

// activePTY is a PTY that records the size it was created at and every resize
// it is asked for. Both halves are needed: "the channel resizes to the new
// client" is a claim about a resize happening, and AD-1's "created at its
// final size, never spawned-then-resized" is a claim about one NOT happening,
// and only something counting both can report either.
type activePTY struct {
	created session.Size

	pr   *io.PipeReader
	pw   *io.PipeWriter
	done chan struct{}
	once sync.Once

	mu sync.Mutex
	// closed is set by Close, so a resize after the channel is gone fails the
	// way a real ioctl on a dead descriptor does.
	closed bool
	// resizeErr, when set, is what Resize answers: the failure of the one
	// external call the attach-time resize makes.
	resizeErr error
	resizes   []session.Size
}

func newActivePTY(cfg pty.Config, resizeErr error) *activePTY {
	pr, pw := io.Pipe()
	return &activePTY{
		created:   session.Size{Cols: cfg.Cols, Rows: cfg.Rows, XPixel: cfg.XPixel, YPixel: cfg.YPixel},
		pr:        pr,
		pw:        pw,
		done:      make(chan struct{}),
		resizeErr: resizeErr,
	}
}

func (p *activePTY) Read(b []byte) (int, error)  { return p.pr.Read(b) }
func (p *activePTY) Write(b []byte) (int, error) { return len(b), nil }
func (p *activePTY) Done() <-chan struct{}       { return p.done }

func (p *activePTY) Close() error {
	p.once.Do(func() {
		_ = p.pw.CloseWithError(io.EOF)
		close(p.done)
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
	})
	return nil
}

func (p *activePTY) Resize(_ context.Context, cols, rows, xpixel, ypixel uint16) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A CLOSED CHANNEL REFUSES, because a real one does: the ioctl goes to a
	// file descriptor that is gone. A fake that quietly accepted it would make
	// "nothing asked a dead session to resize" unfalsifiable — the ask would
	// succeed and report nothing either way.
	if p.closed {
		return errors.New("resize on a closed pty")
	}
	if p.resizeErr != nil {
		return p.resizeErr
	}
	p.resizes = append(p.resizes, session.Size{Cols: cols, Rows: rows, XPixel: xpixel, YPixel: ypixel})
	return nil
}

func (p *activePTY) resizeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.resizes)
}

// appliedResizes is every geometry the channel actually took, in order. The
// count alone cannot answer "was it ever put back to the default", because a
// spurious resize followed by a correct one leaves both the count and the
// final size looking right.
func (p *activePTY) appliedResizes() []session.Size {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]session.Size(nil), p.resizes...)
}

type activeFactory struct {
	resizeErr error

	mu   sync.Mutex
	last *activePTY
}

func (f *activeFactory) NewPTY(_ context.Context, cfg pty.Config) (pty.Pty, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last = newActivePTY(cfg, f.resizeErr)
	return f.last, nil
}

func (f *activeFactory) pty() *activePTY {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

// newActiveWS builds a server over a resize-recording PTY.
func newActiveWS(t *testing.T, resizeErr error) (*WSServer, *activeFactory) {
	t.Helper()
	logger := log.NewSlogAdapter(nil)
	f := &activeFactory{resizeErr: resizeErr}
	ws := NewWSServer(logger, session.New(logger, f))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		_ = ws.Stop(ctx)
		if p := f.pty(); p != nil {
			_ = p.Close()
		}
	})
	return ws, f
}

// openAtSize opens a session over a tapped connection at an explicit geometry
// and hands back the whole identity the ack carried, which is what a later
// claim has to name.
func openAtSize(t *testing.T, ws *WSServer, conn *websocket.Conn, tap *socketTap, id int, size session.Size) openResult {
	t.Helper()
	raw := tapCall(t, conn, tap, id, "open", map[string]any{
		"cols": size.Cols, "rows": size.Rows, "paneId": reclaimPane,
	})
	var env struct {
		Result openResult       `json:"result"`
		Error  *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("open: %v\nraw: %s", err, raw)
	}
	if env.Error != nil {
		t.Fatalf("open: %+v", env.Error)
	}
	awaitSubscriber(t, ws, session.ID(env.Result.SessionID))
	return env.Result
}

// effectiveSizeOf is the backend's own conclusion about a session, read off
// the registry — never off a field the transport kept, and never off what a
// client asked for. It is set only after the channel accepted the size, so
// reading it is reading what the terminal is actually running at.
func effectiveSizeOf(t *testing.T, ws *WSServer, sid string) session.Size {
	t.Helper()
	sess, err := ws.registry.Get(session.ID(sid))
	if err != nil {
		t.Fatalf("registry.Get(%s): %v", sid, err)
	}
	return sess.EffectiveSize()
}

// awaitEffectiveSize waits for an observable state — the size the session
// reports — never for a duration. The resize is applied on the session's own
// lane, off the read loop, so the attach response can and does precede it.
func awaitEffectiveSize(t *testing.T, ws *WSServer, sid string, want session.Size) {
	t.Helper()
	waittest.WaitForTimeoutDetail(t, "the session to run at the foreground client's size", wantWithin,
		func() string { return fmt.Sprintf("the session is running at %+v", effectiveSizeOf(t, ws, sid)) },
		func() bool { return effectiveSizeOf(t, ws, sid) == want })
}

// attachAt claims a session, reporting the claiming client's own geometry.
func attachAt(t *testing.T, conn *websocket.Conn, tap *socketTap, id int, opened openResult, offset int, size session.Size) attachResult {
	t.Helper()
	params := map[string]any{
		"sessionId":    opened.SessionID,
		"instanceId":   opened.InstanceID,
		"sessionEpoch": opened.SessionEpoch,
		"offset":       offset,
	}
	if size.Valid() {
		params["cols"] = size.Cols
		params["rows"] = size.Rows
		params["xpixel"] = size.XPixel
		params["ypixel"] = size.YPixel
	}
	raw, rpcErr := attachCall(t, conn, tap, id, params)
	if rpcErr != nil {
		t.Fatalf("the claim was refused: %+v", rpcErr)
	}
	var got attachResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("attach result: %v\nraw: %s", err, raw)
	}
	return got
}

// ── acceptance 1: the client that attached last becomes active ─────────────

// THE WHOLE FEATURE. A second window takes a live pane and the shared channel
// resizes to THAT window's geometry — not to the departing window's, and not
// to the smaller of the two. Read off the session, which records a size only
// after the channel accepted it, so this is the terminal's real grid rather
// than a number the transport kept.
func TestActiveClient_TheClientThatAttachedLastOwnsTheChannelSize(t *testing.T) {
	ws, _ := newActiveWS(t, nil)

	connA := connectWS(t, ws)
	tapA := newSocketTap(connA)
	first := session.Size{Cols: 100, Rows: 30}
	opened := openAtSize(t, ws, connA, tapA, 1, first)

	if got := effectiveSizeOf(t, ws, opened.SessionID); got != first {
		t.Fatalf("EffectiveSize = %+v before the second client, want the opening client's %+v", got, first)
	}

	connB := connectWS(t, ws)
	tapB := newSocketTap(connB)
	second := session.Size{Cols: 132, Rows: 43, XPixel: 1320, YPixel: 860}
	attachAt(t, connB, tapB, 2, opened, 0, second)

	awaitEffectiveSize(t, ws, opened.SessionID, second)
}

// ── acceptance 2: the loser is still told ──────────────────────────────────

// The displacement notification must keep working on THIS path — an attach
// that carries a geometry — and not merely on the one the previous task
// tested. Asserted here rather than assumed, because the take and the resize
// now happen in the same handler and an ordering mistake between them would
// be invisible to a test that only watches the size.
func TestActiveClient_TheDisplacedClientIsStillToldItLostTheSession(t *testing.T) {
	ws, _ := newActiveWS(t, nil)

	connA := connectWS(t, ws)
	tapA := newSocketTap(connA)
	opened := openAtSize(t, ws, connA, tapA, 1, session.Size{Cols: 100, Rows: 30})

	connB := connectWS(t, ws)
	tapB := newSocketTap(connB)
	second := session.Size{Cols: 132, Rows: 43}
	attachAt(t, connB, tapB, 2, opened, 0, second)

	params := tapNotify(t, tapA, "session.displaced", wantWithin)
	var told sessionDisplacedParams
	if err := json.Unmarshal(params, &told); err != nil {
		t.Fatalf("session.displaced params: %v", err)
	}
	if told.SessionID != opened.SessionID || told.InstanceID != opened.InstanceID ||
		told.SessionEpoch != opened.SessionEpoch {
		t.Errorf("session.displaced = %+v, want the identity of the session that was taken (%s, %s, %d)",
			told, opened.SessionID, opened.InstanceID, opened.SessionEpoch)
	}

	// And the take is real in both halves: the loser lost it, and the winner's
	// geometry is what the channel runs at.
	awaitEffectiveSize(t, ws, opened.SessionID, second)
}

// ── acceptance 3: the interval, both ends named ────────────────────────────

// A running session keeps its last committed geometry across the window's
// departure and an unmeasured reclaim. A subsequent measurement can resize it.
func TestActiveClient_TheSizeHoldsUntilTheNextClientMeasurement(t *testing.T) {
	ws, f, seen, _ := newTeardownWS(t)

	conn := connectWS(t, ws)
	wide := session.Size{Cols: 184, Rows: 43}
	opened := openAtSize(t, ws, conn, newSocketTap(conn), 1, wide)
	sid := session.ID(opened.SessionID)
	awaitSubscriber(t, ws, sid)
	awaitClients(t, seen, 1)

	_ = conn.Close()
	awaitClients(t, seen, 0)

	// Opening at a measured size does not enqueue a resize. A reset on
	// disconnect would allocate the session's lane, which outlives the socket
	// and remains observable even if its worker has already applied the reset.
	ws.lanesMu.Lock()
	_, admitted := ws.lanes[sid]
	ws.lanesMu.Unlock()
	if admitted {
		t.Fatal("disconnect admitted a resize for the detached session")
	}
	if got := effectiveSizeOf(t, ws, opened.SessionID); got != wide {
		t.Fatalf("EffectiveSize = %+v after disconnect, want %+v", got, wide)
	}

	reopened := connectWS(t, ws)
	tap := newSocketTap(reopened)
	attachAt(t, reopened, tap, 2, opened, 0, session.Size{})
	measured := session.Size{Cols: 155, Rows: 45}
	resizeThroughTheLane(t, reopened, tap, 3, opened.SessionID, measured)
	if got := effectiveSizeOf(t, ws, opened.SessionID); got != measured {
		t.Fatalf("EffectiveSize = %+v after a new measurement, want %+v", got, measured)
	}
	if got := f.pty().appliedResizes(); len(got) != 1 || got[0] != measured {
		t.Fatalf("resizes = %+v, want only the returning window's %+v", got, measured)
	}
}

// An unmeasured attach can be a fresh window reclaiming a pane it has never
// rendered. The session keeps its geometry until the window reports a size.
func TestActiveClient_AnAttachThatMeasuredNothingLeavesTheSizeAlone(t *testing.T) {
	ws, _ := newActiveWS(t, nil)

	connA := connectWS(t, ws)
	tapA := newSocketTap(connA)
	first := session.Size{Cols: 100, Rows: 30}
	opened := openAtSize(t, ws, connA, tapA, 1, first)

	connB := connectWS(t, ws)
	tapB := newSocketTap(connB)
	attachAt(t, connB, tapB, 2, opened, 0, session.Size{})

	// The take happened — the loser is told — and the size did not move.
	tapNotify(t, tapA, "session.displaced", wantWithin)
	if got := effectiveSizeOf(t, ws, opened.SessionID); got != first {
		t.Fatalf("EffectiveSize = %+v after an attach that reported nothing, want the unchanged %+v", got, first)
	}
}

// ── AD-1: created at its final size, never spawned-then-resized ────────────

// The claim this task must not break, asserted at the transport seam rather
// than assumed from the session package's own test: an open produces NO
// resize on the channel, whatever the client reported. The attach-time resize
// added here happens to a session that already exists; it can never become
// the second half of a spawn-then-resize.
func TestActiveClient_OpenStillCreatesTheChannelAtItsFinalSize(t *testing.T) {
	ws, f := newActiveWS(t, nil)

	conn := connectWS(t, ws)
	tap := newSocketTap(conn)
	reported := session.Size{Cols: 100, Rows: 30}
	openAtSize(t, ws, conn, tap, 1, reported)

	p := f.pty()
	if p == nil {
		t.Fatal("no PTY was created")
	}
	if p.created != reported {
		t.Errorf("channel created at %+v, want the reported %+v", p.created, reported)
	}
	if n := p.resizeCount(); n != 0 {
		t.Errorf("the channel was resized %d times during open; AD-1 says it is created at its final size", n)
	}
}

// ── the failure path of the attach-time resize ─────────────────────────────

// The one external call the take makes is the channel resize, and it can
// fail — a dead SSH channel answers every window-change with an error. The
// claim must still succeed: the newcomer holds the session either way, and a
// terminal that could not be resized is a terminal at the wrong size, not a
// session somebody else still owns. The session goes on reporting the size it
// is actually running at.
//
// The success half of this pair is
// TestActiveClient_TheClientThatAttachedLastOwnsTheChannelSize, which is the
// same call on a channel that accepts it.
func TestActiveClient_TheChannelRefusesTheResize_TheClaimStillSucceeds(t *testing.T) {
	ws, _ := newActiveWS(t, errors.New("resize unsupported"))

	connA := connectWS(t, ws)
	tapA := newSocketTap(connA)
	first := session.Size{Cols: 100, Rows: 30}
	opened := openAtSize(t, ws, connA, tapA, 1, first)

	connB := connectWS(t, ws)
	tapB := newSocketTap(connB)
	claim := attachAt(t, connB, tapB, 2, opened, 0, session.Size{Cols: 132, Rows: 43})
	if !claim.Resumed {
		t.Fatalf("attach = %+v, want a resume", claim)
	}

	// The take is real: the loser is told, and the new client holds it.
	tapNotify(t, tapA, "session.displaced", wantWithin)

	// And the session reports the grid the channel is still running at, never
	// the one it refused.
	if got := effectiveSizeOf(t, ws, opened.SessionID); got != first {
		t.Fatalf("EffectiveSize = %+v after a refused resize, want the unchanged %+v", got, first)
	}
}
