package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/tunnel"
	"github.com/shady2k/nocx/internal/waittest"
)

type stubPTYFactory struct{ stub *pty.Stub }

func (f *stubPTYFactory) NewPTY(_ context.Context, _ pty.Config) (pty.Pty, error) {
	return f.stub, nil
}

func newRegWithStub(logger log.Logger) *session.Reg {
	return session.New(logger, &stubPTYFactory{stub: pty.NewStub(logger)})
}

type realPTYFactory struct{ log log.Logger }

func (f *realPTYFactory) NewPTY(_ context.Context, cfg pty.Config) (pty.Pty, error) {
	// These transport stands submit POSIX shell commands and measure their
	// effects, not account-shell discovery or the developer's startup files.
	// Preserve explicit launch configurations used by integration tests.
	if cfg.Command == "" {
		cfg.Command = "/bin/bash"
		cfg.Args = []string{"--noprofile", "--norc", "-i"}
	}
	return pty.NewLocal(f.log, cfg)
}

func newRegWithReal(logger log.Logger) *session.Reg {
	return session.New(logger, &realPTYFactory{log: logger})
}

func wsURL(ws *WSServer) string {
	return "ws://" + ws.listener.Addr().String() + "/session"
}

// connectWS dials the server and does not return until the server has
// REGISTERED the connection.
//
// THE SECOND HALF IS NOT OPTIONAL (nocx-luqz9.3, measured). The upgrade is
// completed by the server's own handler, and registerConn runs on that
// handler's goroutine AFTER it — while the client's Dial returns the moment it
// has the upgrade response. So a test that dialled and then asked the server to
// broadcast was racing the accept: the broadcast walks the registered set, and
// a connection still in flight is not in it, so the frame was never sent and
// the test waited out its whole window for it. Measured under -race on the
// unmodified tree at 24445ea1: 10 runs of TestWorkerTab under stress timed out
// on the read, and the same test passed alone, which is the signature of a
// readiness race rather than of a broken broadcast.
//
// IT WAITS ON A SEQUENCE AND NOT ON A COUNT, which is the correction the first
// version of this needed. A test that closes one connection and dials another
// leaves the LIVE count where it was — one out, one in — so "more than before"
// times out on a server that did everything right, and it did: eight tests in
// this package failed that way before this was a sequence.
//
// Nothing here waits on a duration: a wait that slept would be asserting that
// this machine is fast enough, which is the shape of test this package refuses.
func connectWS(t *testing.T, ws *WSServer) *websocket.Conn {
	t.Helper()
	u, err := url.Parse(wsURL(ws))
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	before := ws.registrations()
	// Present the per-launch token so the auth gate passes.
	d := websocket.Dialer{Subprotocols: []string{tokenProtocol(ws.Token())}}
	conn, _, err := d.Dial(u.String(), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// The inbox is keyed by the connection and outlives no test that dialled
	// one (ws_inbox_test.go).
	t.Cleanup(func() { forgetInbox(conn) })
	waittest.WaitFor(t, "the server to register the connection it just accepted", func() bool {
		return ws.registrations() > before
	})
	return conn
}

// registrations is how many connections this server has registered in its
// lifetime. It is the state connectWS waits on, and it is read through the lock
// registerConn writes under, so the wait and the registration cannot be looking
// at different facts.
func (s *WSServer) registrations() uint64 {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return s.connsRegistered
}

// openSessionOnConn opens a local session over a connection and returns its
// server-authoritative sessionId. It is the package's one opener: the files,
// git and lifecycle envs all reach it, because the wait below belongs to
// every one of them.
//
// The wait is what makes the open OVER: handleOpen answers the request and
// only THEN installs the connection as the session's subscriber — deliberately,
// because a session-scoped notification may not reach a renderer that does not
// yet know the sessionId (AD-7), and the production window is closed by the
// replay that follows the install. A test that acts on the open result is not
// covered by that replay: it drives the publisher directly, and its env often
// wires no publisher into the server at all, so a fact published in the window
// is dropped by the emit-time subscriber lookup and never replayed. The
// visible cost was a lost lifecycle.changed the test then waited out, and a
// files.changed delivered to a subscriber the test had just cleared.
//
// It cost this package a 30-second timeout reported under a different test
// name on every run (nocx-2h08): whoever was holding the package when the
// machine happened to be slow. The bound is an observable state — the
// session's subscriber slot is filled — never a duration; a slower machine
// takes longer to reach it and the test simply waits.
func openSessionOnConn(t *testing.T, ws *WSServer, conn *websocket.Conn, id int) string {
	t.Helper()
	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{"cols": 80, "rows": 24}, id)
	var envelope struct {
		Result json.RawMessage  `json:"result"`
		Error  *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(resp, &envelope); err != nil {
		t.Fatalf("open: unmarshal: %v\nraw: %s", err, resp)
	}
	if envelope.Error != nil {
		t.Fatalf("open: %+v", envelope.Error)
	}
	var got struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(envelope.Result, &got); err != nil {
		t.Fatalf("open: decode result: %v", err)
	}
	if got.SessionID == "" {
		t.Fatal("open returned an empty sessionId")
	}
	awaitSubscriber(t, ws, session.ID(got.SessionID))
	return got.SessionID
}

// awaitSubscriber blocks until the session's subscriber slot is filled — the
// last step of handleOpen's tail, and the one every notification's emit-time
// lookup reads. See openSessionOnConn for why the tail outlives the response.
func awaitSubscriber(t *testing.T, ws *WSServer, sid session.ID) {
	t.Helper()
	waittest.WaitForTimeout(t, "the open's subscriber install", wantWithin, func() bool {
		rx := ws.getRx(sid)
		if rx == nil {
			return false
		}
		wconn, _ := rx.getSubscriber()
		return wconn != nil
	})
}

func jsonrpcCall(t *testing.T, conn *websocket.Conn, method string, params any) json.RawMessage {
	t.Helper()
	return jsonrpcCallWithID(t, conn, method, params, 1)
}

func jsonrpcCallWithID(t *testing.T, conn *websocket.Conn, method string, params any, id int) json.RawMessage {
	t.Helper()
	return jsonrpcCallWithIDWithin(t, conn, method, params, id, wantWithin)
}

// jsonrpcCallWithIDWithin is the same call with an explicit read bound: the
// one caller whose answer is a declared turn longer than wantWithin — a
// person's call on a saturated failure domain waits its thirty seconds
// (catalogue personTurnMillis) before the domain answers "did not start".
func jsonrpcCallWithIDWithin(t *testing.T, conn *websocket.Conn, method string, params any, id int, within time.Duration) json.RawMessage {
	t.Helper()
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	werr := conn.WriteMessage(websocket.TextMessage, req)
	if werr != nil {
		t.Fatalf("write request: %v", werr)
	}
	// Through the inbox, which is what makes this safe to call before a
	// wait for a notification. This loop used to `continue` past every
	// frame that was not its response — the exit notification a close
	// causes, the files.uploadDone a transfer causes, the git.changed a
	// teardown causes — and drop it. The frame is now RETAINED for
	// whoever wants it (ws_inbox_test.go).
	//
	// AND THE SOCKET IS KEPT ALIVE WHILE IT WAITS. The server closes a
	// connection that has sent it nothing for its inbound idle window, which
	// is thirty seconds; a person's call may legitimately wait its declared
	// turn that long before a saturated domain answers. The renderer pings in
	// the same window, so this does too — a test client that went silent for
	// its turn was measuring the idle window, not the turn.
	// The ping runs beside the read, not between reads: gorilla makes one
	// read error permanent, so a wait that times out and pings again has no
	// socket left to ping.
	stop := keepAlive(conn)
	defer stop()
	resp, err := awaitFrame(conn, time.Now().Add(within), isResponseTo(id))
	if err != nil {
		t.Fatalf("read response to %s (id %d): %v", method, id, err)
	}
	return resp
}

// keepAlive sends a transport.ping every ten seconds until the returned stop
// runs. The server closes a connection that has sent it nothing for its
// inbound idle window, and a person's call may legitimately wait its declared
// turn — thirty seconds — before a saturated failure domain answers it. The
// renderer pings in the same window; a test client that went silent for its
// turn would be measuring the idle window rather than the turn.
func keepAlive(conn *websocket.Conn) func() {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		id := -1
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				id--
				ping := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"transport.ping","params":{}}`, id)
				if err := conn.WriteMessage(websocket.TextMessage, []byte(ping)); err != nil {
					return
				}
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// TestOpenParamsIgnoresEnhanced pins the removal (nocx-tr2n, superseding
// nocx-4ff.10): integration is requested by the backend for every session,
// so a renderer that still sends `enhanced` — an old build, a script — is
// neither obeyed nor rejected. The field simply no longer exists, and the
// open still succeeds. What the backend does instead is asserted in
// ws_open_enhanced_test.go, at the layer the flag actually reaches.
func TestOpenParamsIgnoresEnhanced(t *testing.T) {
	var p openParams
	if err := json.Unmarshal([]byte(`{"cols":80,"rows":24,"enhanced":false}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.Cols != 80 || p.Rows != 24 {
		t.Fatalf("openParams = %+v, want cols/rows preserved alongside the ignored field", p)
	}
}

func TestWSServer_StartStop(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)
	ctx := context.Background()

	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if ws.Port() == 0 {
		t.Fatal("Port() == 0")
	}
	if err := ws.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestWSServer_OpensSession(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]uint16{
		"cols":   80,
		"rows":   24,
		"xpixel": 0,
		"ypixel": 0,
	})

	var r struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if r.Result.SessionID == "" {
		t.Fatal("expected non-empty sessionId")
	}
	if len(r.Result.SessionID) != 32 {
		t.Fatalf("expected 32 hex chars, got %d: %q", len(r.Result.SessionID), r.Result.SessionID)
	}
}

func TestWSServer_TwoOpenCalls_DifferentIDs(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp1 := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	resp2 := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 2)

	var r1, r2 struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp1, &r1)
	_ = json.Unmarshal(resp2, &r2)

	if r1.Result.SessionID == r2.Result.SessionID {
		t.Fatal("two open calls returned same sessionId")
	}
}

func TestWSServer_SizeContract_OpenAtSize(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 132, "rows": 43, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	sidBytes, err := session.IDToBytes(session.ID(sid))
	if err != nil {
		t.Fatalf("IDToBytes: %v", err)
	}
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("stty size\n")}
	_ = conn.WriteMessage(websocket.BinaryMessage, f.Encode())

	// Use a background reader to avoid gorilla's permanent error store
	// (see wsReader doc). 30 s is a generous failsafe; the test succeeds
	// as soon as the condition is met, not when the clock runs out.
	reader := newWSReader(conn)
	deadline := time.After(30 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for stty size output")
		case frame, ok := <-reader.frames:
			if !ok {
				t.Fatal("connection closed before stty output arrived")
			}
			if string(session.IDFromBytes(frame.SessionID)) != sid {
				continue
			}
			output := string(frame.Payload)
			if strings.Contains(output, "43 132") || strings.Contains(output, "43\t132") {
				return
			}
		}
	}
}

func TestWSServer_Resize(t *testing.T) {
	const prompt = "nocx-resize-ready> "
	t.Setenv("PS1", prompt)
	t.Setenv("PROMPT_COMMAND", "")

	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	sid := openSessionOnConn(t, ws, conn, 1)
	sidBytes, err := session.IDToBytes(session.ID(sid))
	if err != nil {
		t.Fatal(err)
	}

	// Readline reads and writes back the PTY geometry while preparing its
	// first prompt. A resize between those ioctls succeeds, then Bash writes
	// back the opening size. Wait for the prompt before measuring the resize
	// of a ready shell (nocx-m75b7).
	var startup strings.Builder
	if _, promptErr := awaitFrame(conn, time.Now().Add(wantWithin), func(data []byte) bool {
		frame, decodeErr := DecodeFrame(data)
		if decodeErr != nil || frame.MsgType != MsgTypeData || frame.SessionID != sidBytes {
			return false
		}
		startup.Write(frame.Payload)
		return strings.Contains(startup.String(), prompt)
	}); promptErr != nil {
		t.Fatalf("waiting for Bash's first prompt: %v, output %q", promptErr, clipPayload([]byte(startup.String())))
	}

	resizeResponse := jsonrpcCallWithID(t, conn, "resize", map[string]any{
		"sessionId": sid,
		"cols":      100,
		"rows":      30,
		"xpixel":    0,
		"ypixel":    0,
	}, 2)
	var resizeAnswer struct {
		Result json.RawMessage  `json:"result"`
		Error  *jsonrpcErrorObj `json:"error"`
	}
	if decodeErr := json.Unmarshal(resizeResponse, &resizeAnswer); decodeErr != nil || resizeAnswer.Error != nil || string(resizeAnswer.Result) != "{}" {
		t.Fatalf("expected a successful resize reply, got %s (decode: %v)", resizeResponse, decodeErr)
	}
	activeSession, err := sess.Get(session.ID(sid))
	if err != nil {
		t.Fatal(err)
	}
	wantSize := session.Size{Cols: 100, Rows: 30}
	if size := activeSession.EffectiveSize(); size != wantSize {
		t.Fatalf("effective size after resize reply %s: got %+v, want %+v", resizeResponse, size, wantSize)
	}

	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("stty size\n")}
	if err := conn.WriteMessage(websocket.BinaryMessage, f.Encode()); err != nil {
		t.Fatalf("send stty size: %v", err)
	}

	reader := newWSReader(conn)
	// WHAT THIS SESSION ACTUALLY SENT, for the failure below (nocx-atpw5.1.37).
	// The two outcomes this loop can end on are different findings — the
	// shell never answered, or the answer was not the size the resize asked
	// for — and neither was visible: the test said "nothing arrived" whether
	// the pty was still 80x24 or the write never reached it.
	var seen int
	var said []byte
	deadline := time.After(30 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for stty size output after resize reply %s with effective size %+v: %d data frame(s) said %q", resizeResponse, activeSession.EffectiveSize(), seen, clipPayload(said))
		case frame, ok := <-reader.frames:
			if !ok {
				t.Fatalf("connection closed before stty output arrived: %d data frame(s) for this session said %q", seen, clipPayload(said))
			}
			if frame.MsgType != MsgTypeData || frame.SessionID != sidBytes {
				continue
			}
			seen++
			if len(said) < 512 {
				said = append(said, frame.Payload...)
			}
			output := string(said)
			if strings.Contains(output, "30 100") || strings.Contains(output, "30\t100") {
				return
			}
		}
	}
}

// clipPayload bounds what a failure quotes of a session's own output (its
// command echo and its replies), so a report stays a line.
func clipPayload(p []byte) string {
	const max = 80
	if len(p) > max {
		return string(p[:max]) + "…"
	}
	return string(p)
}

func TestWSServer_CloseSession(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	resp = jsonrpcCallWithID(t, conn, "close", map[string]string{
		"sessionId": sid,
	}, 2)

	var cr struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(resp, &cr)
	if cr.Error != nil {
		t.Fatalf("close returned error: %v", cr.Error)
	}

	sidBytes, _ := session.IDToBytes(session.ID(sid))
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("echo test\n")}
	if err := conn.WriteMessage(websocket.BinaryMessage, f.Encode()); err != nil {
		t.Fatalf("write after close: %v", err)
	}
}

func TestWSServer_DetachSessionLeavesInventoryAndProcessAlive(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()
	sid := openSessionOnConn(t, ws, conn, 1)
	awaitSubscriber(t, ws, session.ID(sid))
	resize := jsonrpcCallWithID(t, conn, "resize", map[string]any{
		"sessionId": sid, "cols": 132, "rows": 43,
	}, 2)
	var resizeEnvelope struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(resize, &resizeEnvelope); err != nil {
		t.Fatalf("decode resize response: %v", err)
	}
	if resizeEnvelope.Error != nil {
		t.Fatalf("resize returned error: %+v", resizeEnvelope.Error)
	}
	awaitEffectiveSize(t, ws, sid, session.Size{Cols: 132, Rows: 43})
	resized, getErr := reg.Get(session.ID(sid))
	if getErr != nil {
		t.Fatalf("resized session is not in the registry: %v", getErr)
	}
	if got, want := resized.EffectiveSize(), (session.Size{Cols: 132, Rows: 43}); got != want {
		t.Fatalf("resize did not update effective size: got %+v, want %+v", got, want)
	}

	resp := jsonrpcCallWithID(t, conn, "detach", map[string]string{"sessionId": sid}, 3)
	var envelope struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(resp, &envelope); err != nil {
		t.Fatalf("decode detach response: %v", err)
	}
	if envelope.Error != nil {
		t.Fatalf("detach returned error: code %d, message %q", envelope.Error.Code, envelope.Error.Message)
	}

	live, liveErr := reg.Get(session.ID(sid))
	if liveErr != nil {
		t.Fatalf("detached session is not in the registry: %v", liveErr)
	}
	rx := ws.getRx(session.ID(sid))
	if rx == nil {
		t.Fatal("detach removed the session receiver")
	}
	if got, _ := rx.getSubscriber(); got != nil {
		t.Fatal("detach left the connection subscribed")
	}
	if got, want := live.EffectiveSize(), (session.Size{Cols: 132, Rows: 43}); got != want {
		t.Fatalf("detach left effective size %+v, want the last measured size %+v", got, want)
	}
	select {
	case <-live.Done():
		t.Fatal("detach ended the helper-hosted session")
	default:
	}
	attach := jsonrpcCallWithID(t, conn, "attach", map[string]any{
		"sessionId": sid,
	}, 4)
	var attachEnvelope struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(attach, &attachEnvelope); err != nil {
		t.Fatalf("decode reattach response: %v", err)
	}
	if attachEnvelope.Error != nil {
		t.Fatalf("reattach after detach returned error: code %d, message %q", attachEnvelope.Error.Code, attachEnvelope.Error.Message)
	}
	if got, _ := ws.getRx(session.ID(sid)).getSubscriber(); got == nil {
		t.Fatal("reattach did not restore the subscriber")
	}
}

func TestWSServer_DataFrameWithUnknownSessionID_Dropped(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	_ = jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var bogusID [16]byte
	bogusID[0] = 0xFF
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: bogusID, Payload: []byte("echo hack\n")}
	_ = conn.WriteMessage(websocket.BinaryMessage, f.Encode())

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 2)
	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	if r.Result.SessionID == "" {
		t.Fatal("connection not usable after unknown session-id frame")
	}
}

func TestWSServer_ShortFrame_Dropped(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	_ = conn.WriteMessage(websocket.BinaryMessage, []byte("short"))

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)
	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	if r.Result.SessionID == "" {
		t.Fatal("connection not usable after short frame")
	}
}

func TestWSServer_BadVersion_Dropped(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	buf := make([]byte, FrameHeaderSize)
	buf[0] = 0x99
	_ = conn.WriteMessage(websocket.BinaryMessage, buf)

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)
	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	if r.Result.SessionID == "" {
		t.Fatal("connection not usable after bad version frame")
	}
}

func TestWSServer_MetadataFrame_Dropped(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	buf := make([]byte, FrameHeaderSize)
	buf[0] = FrameVersion
	buf[1] = MsgTypeMetadata
	_ = conn.WriteMessage(websocket.BinaryMessage, buf)

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)
	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	if r.Result.SessionID == "" {
		t.Fatal("connection not usable after metadata frame")
	}
}

func TestWSServer_JSONRPC_MalformedJSON(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	_ = conn.WriteMessage(websocket.TextMessage, []byte("{bad json"))

	_, resp, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	var r struct {
		JSONRPC string `json:"jsonrpc"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if r.Error.Code != -32700 {
		t.Fatalf("expected parse error -32700, got %d", r.Error.Code)
	}
}

func TestWSServer_JSONRPC_MethodNotFound(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "nonexistent", map[string]any{})

	var r struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(resp, &r)
	if r.Error.Code != -32601 {
		t.Fatalf("expected method not found -32601, got %d", r.Error.Code)
	}
}

func TestWSServer_JSONRPC_InvalidParams(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"wrong": "params",
	})

	var r struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(resp, &r)
	if r.Error.Code != -32602 {
		t.Fatalf("expected invalid params -32602, got %d", r.Error.Code)
	}
}

func TestWSServer_JSONRPC_InvalidRequest(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	_ = conn.WriteMessage(websocket.TextMessage, []byte("[1,2,3]"))

	_, resp, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	var r struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(resp, &r)
	if r.Error.Code != -32600 {
		t.Fatalf("expected invalid request -32600, got %d", r.Error.Code)
	}
}

// TestWSServer_OpenAckBeforeData ensures the open result arrives before any
// data-bearing frame for that session (DEFECT 2 fix — AD-7 ordering invariant).
// We exploit the fact that writes to a single wsConn are serialized: if the
// output pump were started before the ack, the first ReadMessage after 'open'
// could return a binary frame instead of the text ack.
func TestWSServer_OpenAckBeforeData(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	// Verify the response is a text message (JSON-RPC result), not binary.
	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		t.Fatalf("open response was not valid JSON: %v", err)
	}
	if r.Result.SessionID == "" {
		t.Fatal("expected sessionId in open response")
	}

	// Now the next message could be binary (PTY output) or text (exit, etc).
	// The important thing is the first message from open was the ack.
	// Also ensure a data frame sent after open actually reaches the PTY.
	sidBytes, _ := session.IDToBytes(session.ID(r.Result.SessionID))
	f := Frame{
		Version:   FrameVersion,
		MsgType:   MsgTypeData,
		SessionID: sidBytes,
		Payload:   []byte("echo ack-test\n"),
	}
	_ = conn.WriteMessage(websocket.BinaryMessage, f.Encode())

	reader := newWSReader(conn)
	deadline := time.After(30 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for echo output")
		case frame, ok := <-reader.frames:
			if !ok {
				t.Fatal("connection closed before echo output arrived")
			}
			if strings.Contains(string(frame.Payload), "ack-test") {
				return
			}
		}
	}
}

// TestWSServer_ExitClearsRegistry verifies that when the shell exits the
// session is removed from the registry (DEFECT 3 fix).
func TestWSServer_ExitClearsRegistry(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	})

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	sidBytes, _ := session.IDToBytes(session.ID(sid))
	f := Frame{
		Version:   FrameVersion,
		MsgType:   MsgTypeData,
		SessionID: sidBytes,
		Payload:   []byte("exit\n"),
	}
	_ = conn.WriteMessage(websocket.BinaryMessage, f.Encode())

	// Wait for the session to exit. 30 s is a generous failsafe; the test
	// succeeds as soon as the registry is empty, not when the clock runs out.
	waittest.WaitForTimeoutDetail(t, "session exit to clear the registry", 30*time.Second,
		func() string { return fmt.Sprintf("%d session(s) still in the registry", len(sess.List())) },
		func() bool { return len(sess.List()) == 0 })
}

// TestWSServer_CrossConnectionIsolation proves connection A cannot touch
// connection B's session (DEFECT 5 fix).
func TestWSServer_CrossConnectionIsolation(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	connA := connectWS(t, ws)
	defer func() { _ = connA.Close() }()
	connB := connectWS(t, ws)
	defer func() { _ = connB.Close() }()

	// Connection A opens a session.
	respA := jsonrpcCallWithID(t, connA, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)
	var ra struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respA, &ra)
	sidA := ra.Result.SessionID
	if sidA == "" {
		t.Fatal("expected sessionId from connA")
	}

	// Connection B tries to resize A's session — must fail with -32602.
	resp := jsonrpcCallWithID(t, connB, "resize", map[string]any{
		"sessionId": sidA,
		"cols":      100,
		"rows":      30,
		"xpixel":    0,
		"ypixel":    0,
	}, 2)
	var re struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(resp, &re)
	if re.Error.Code != -32602 {
		t.Fatalf("expected -32602 for cross-connection resize, got %d", re.Error.Code)
	}

	// Connection B tries to close A's session — must fail.
	respC := jsonrpcCallWithID(t, connB, "close", map[string]string{
		"sessionId": sidA,
	}, 3)
	_ = json.Unmarshal(respC, &re)
	if re.Error.Code != -32602 {
		t.Fatalf("expected -32602 for cross-connection close, got %d", re.Error.Code)
	}

	// Connection B sends a data frame for A's session — must be dropped
	// (no response, connection must remain usable).
	sidBytes, _ := session.IDToBytes(session.ID(sidA))
	f := Frame{
		Version:   FrameVersion,
		MsgType:   MsgTypeData,
		SessionID: sidBytes,
		Payload:   []byte("echo cross-connection\n"),
	}
	_ = connB.WriteMessage(websocket.BinaryMessage, f.Encode())

	// Connection B must still be able to open its own session.
	respB := jsonrpcCallWithID(t, connB, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 4)
	var rb struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respB, &rb)
	if rb.Result.SessionID == "" {
		t.Fatal("connB cannot open its own session after cross-connection attempt")
	}
}

// TestWSServer_TwoSessionsOneConnection_Isolation proves two concurrent
// sessions on ONE WebSocket are isolated: input written to session A echoes
// only in frames addressed to A, and closing A leaves B alive.
func TestWSServer_TwoSessionsOneConnection_Isolation(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	respA := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)
	var ra struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respA, &ra)
	sidA := ra.Result.SessionID
	if sidA == "" {
		t.Fatal("expected sessionId A")
	}

	respB := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 2)
	var rb struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respB, &rb)
	sidB := rb.Result.SessionID
	if sidB == "" {
		t.Fatal("expected sessionId B")
	}
	if sidA == sidB {
		t.Fatal("two opens on same connection must return distinct sessionIds")
	}

	sidABytes, _ := session.IDToBytes(session.ID(sidA))
	sidBBytes, _ := session.IDToBytes(session.ID(sidB))

	fA := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidABytes, Payload: []byte("echo session-A\n")}
	_ = conn.WriteMessage(websocket.BinaryMessage, fA.Encode())

	// Per-iteration SetReadDeadline avoids gorilla's permanent error store
	// (see wsReader doc) without a background goroutine that would race with
	// jsonrpcCallWithID on the same connection. 30 s is a generous failsafe.
	for {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		frame, derr := DecodeFrame(data)
		if derr != nil {
			continue
		}
		sid := string(session.IDFromBytes(frame.SessionID))
		output := string(frame.Payload)
		if strings.Contains(output, "session-A") {
			if sid != sidA {
				t.Fatalf("session-A echo arrived on wrong sid: got %s, want %s", sid, sidA)
			}
			break
		}
	}

	fB := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBBytes, Payload: []byte("echo session-B\n")}
	_ = conn.WriteMessage(websocket.BinaryMessage, fB.Encode())

	for {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		frame, derr := DecodeFrame(data)
		if derr != nil {
			continue
		}
		sid := string(session.IDFromBytes(frame.SessionID))
		output := string(frame.Payload)
		if strings.Contains(output, "session-B") {
			if sid != sidB {
				t.Fatalf("session-B echo arrived on wrong sid: got %s, want %s", sid, sidB)
			}
			break
		}
	}

	respClose := jsonrpcCallWithID(t, conn, "close", map[string]string{"sessionId": sidA}, 3)
	var cr struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respClose, &cr)
	if cr.Error != nil {
		t.Fatalf("close A returned error: %v", cr.Error)
	}

	fB2 := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBBytes, Payload: []byte("echo still-alive\n")}
	_ = conn.WriteMessage(websocket.BinaryMessage, fB2.Encode())

	for {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read after close: %v", err)
		}
		frame, derr := DecodeFrame(data)
		if derr != nil {
			continue
		}
		sid := string(session.IDFromBytes(frame.SessionID))
		output := string(frame.Payload)
		if strings.Contains(output, "still-alive") {
			if sid != sidB {
				t.Fatalf("session-B data on wrong sid after A closed: got %s, want %s", sid, sidB)
			}
			return
		}
	}
}

func TestWSServer_DisconnectSurvivesSession(t *testing.T) {
	sess := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID
	if sid == "" {
		t.Fatal("expected sessionId")
	}

	_ = conn.Close()
	waittest.WaitForTimeout(t, "server to observe the disconnect", wantWithin, func() bool {
		ws.connsMu.Lock()
		defer ws.connsMu.Unlock()
		return len(ws.conns) == 0
	})

	if len(sess.List()) != 1 {
		t.Fatalf("expected 1 session after disconnect (survives per AD-9), got %d", len(sess.List()))
	}
}

// --- AD-9 reconnect / ring tests -------------------------------------------

// TestWSServer_ReattachReplaysUnreadBytes verifies that a new connection
// receiving the same bytes that were buffered while detached, in order,
// with no duplicates and no gaps.
func TestWSServer_ReattachReplaysUnreadBytes(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	connA := connectWS(t, ws)

	resp := jsonrpcCallWithID(t, connA, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	sidBytes, _ := session.IDToBytes(session.ID(sid))

	// Send a command so there's output to buffer.
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("echo reattach-test\n")}
	_ = connA.WriteMessage(websocket.BinaryMessage, f.Encode())

	// Read some output to advance our offset, then disconnect.
	var offset uint64
	readerA := newWSReader(connA)
	deadlineA := time.After(30 * time.Second)
loopA:
	for {
		select {
		case <-deadlineA:
			t.Fatal("timed out waiting for reattach-test output")
		case frame, ok := <-readerA.frames:
			if !ok {
				t.Fatal("connection closed before output arrived")
			}
			offset += uint64(len(frame.Payload))
			if strings.Contains(string(frame.Payload), "reattach-test") {
				break loopA
			}
		}
	}

	// Disconnect connA — session survives; wait for its socket teardown before
	// writing detached output so the old pump cannot consume the replay bytes.
	_ = connA.Close()
	waittest.WaitForTimeout(t, "server to observe connA's disconnect", wantWithin, func() bool {
		ws.connsMu.Lock()
		defer ws.connsMu.Unlock()
		return len(ws.conns) == 0
	})

	// Send more output while detached (connA is gone, output still buffered).
	connMid := connectWS(t, ws)
	// Send data from connMid — but connMid doesn't have the session in its state.
	// We need another mechanism to produce output while detached.
	// Write directly to the session through the registry.
	sessObj, err := sess.Get(session.ID(sid))
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	_, _ = sessObj.Write([]byte("echo detached\n"))
	_ = connMid.Close()
	waittest.WaitForTimeout(t, "server to observe connMid's disconnect", wantWithin, func() bool {
		ws.connsMu.Lock()
		defer ws.connsMu.Unlock()
		return len(ws.conns) == 0
	})

	// Reattach on connB at the offset we recorded.
	connB := connectWS(t, ws)

	respB := jsonrpcCallWithID(t, connB, "attach", map[string]any{
		"sessionId": sid,
		"offset":    offset,
	}, 2)

	var at struct {
		Result struct {
			Resumed bool   `json:"resumed"`
			Reset   bool   `json:"reset"`
			From    uint64 `json:"from"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respB, &at)
	if at.Result.Reset || !at.Result.Resumed {
		t.Fatalf("expected resumed, got reset=%v resumed=%v", at.Result.Reset, at.Result.Resumed)
	}

	// Read replayed bytes — must contain "detached" without duplicating earlier output.
	readerB := newWSReader(connB)
	deadlineB := time.After(30 * time.Second)
	for {
		select {
		case <-deadlineB:
			t.Fatal("timed out waiting for detached output")
		case frame, ok := <-readerB.frames:
			if !ok {
				t.Fatal("connection closed before detached output arrived")
			}
			if strings.Contains(string(frame.Payload), "detached") {
				return
			}
		}
	}
}

func TestWSServer_AttachWithStaleOffsetReturnsReset(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	sidBytes, _ := session.IDToBytes(session.ID(sid))

	// Produce enough output to push the ring past offset 0, then ack it all.
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("echo fill\n")}
	_ = conn.WriteMessage(websocket.BinaryMessage, f.Encode())

	var total uint64
	for {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		frame, derr := DecodeFrame(data)
		if derr != nil {
			continue
		}
		total += uint64(len(frame.Payload))
		if strings.Contains(string(frame.Payload), "fill") {
			break
		}
	}

	// Ack everything.
	ackReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "ack",
		"params":  map[string]any{"sessionId": sid, "offset": total},
	})
	_ = conn.WriteMessage(websocket.TextMessage, ackReq)

	// WAIT FOR THE ACK TO HAVE BEEN PROCESSED, and wait on the protocol rather
	// than on a duration (nocx-e33yc): the ack is a notification, so nothing
	// answers it, and closing the socket straight after it raced the read loop
	// — under load the connection went away with the trim unapplied, offset 0
	// was not stale after all, and the reattach below answered no reset. The
	// handler runs INLINE on that read loop (ackHandler's own doc), so a
	// request sent after it and answered before the close proves the ack was
	// seen: the loop cannot have reached this one without finishing that one.
	_ = jsonrpcCallWithID(t, conn, "resize", map[string]any{
		"sessionId": sid, "cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 3)

	_ = conn.Close()

	// Reattach requesting offset 0, which is now behind the ring's trimmed base.
	connB := connectWS(t, ws)

	respB := jsonrpcCallWithID(t, connB, "attach", map[string]any{
		"sessionId": sid,
		"offset":    0,
	}, 2)

	var at struct {
		Result struct {
			Resumed bool   `json:"resumed"`
			Reset   bool   `json:"reset"`
			From    uint64 `json:"from"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respB, &at)
	if !at.Result.Reset {
		t.Fatal("expected reset for stale offset")
	}
	if at.Result.From < total {
		t.Fatalf("expected from >= total, got from=%d total=%d", at.Result.From, total)
	}
}

func TestWSServer_AckTrimsRing(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	// Ack a valid offset — must not error.
	ackReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "ack",
		"params":  map[string]any{"sessionId": sid, "offset": 0},
	})
	if err := conn.WriteMessage(websocket.TextMessage, ackReq); err != nil {
		t.Fatalf("write ack: %v", err)
	}

	// Bogus ack ahead of written — must be rejected (warn).
	ackAhead, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "ack",
		"params":  map[string]any{"sessionId": sid, "offset": uint64(999999)},
	})
	if err := conn.WriteMessage(websocket.TextMessage, ackAhead); err != nil {
		t.Fatalf("write ahead ack: %v", err)
	}
	// The next request on this socket is ordered after the bogus ack, so no
	// duration is needed to prove the connection remains usable.

	// Connection must still be usable.
	resp2 := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 3)
	var r2 struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp2, &r2)
	if r2.Result.SessionID == "" {
		t.Fatal("connection not usable after bogus ack")
	}
}

func TestWSServer_TwoSessionsIndependentRings(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)

	respA := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)
	var ra struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respA, &ra)

	respB := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 2)
	var rb struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(respB, &rb)

	// Ack session A at offset 0 — must succeed independently of B.
	ackA, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "ack",
		"params":  map[string]any{"sessionId": ra.Result.SessionID, "offset": 0},
	})
	if err := conn.WriteMessage(websocket.TextMessage, ackA); err != nil {
		t.Fatalf("write ack A: %v", err)
	}

	// Bogus ack for B must not affect A.
	ackBogus, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "ack",
		"params":  map[string]any{"sessionId": rb.Result.SessionID, "offset": uint64(999999)},
	})
	_ = conn.WriteMessage(websocket.TextMessage, ackBogus)

	// Both connections still usable.
	resp3 := jsonrpcCallWithID(t, conn, "close", map[string]string{
		"sessionId": ra.Result.SessionID,
	}, 3)
	var cr struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(resp3, &cr)
	if cr.Error != nil {
		t.Fatalf("close A returned error: %v", cr.Error)
	}
}

func TestWSServer_AttachUnknownSessionReturnsError(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)

	resp := jsonrpcCallWithID(t, conn, "attach", map[string]any{
		"sessionId": "0000000000000000000000000000000x",
		"offset":    0,
	}, 1)

	var cr struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(resp, &cr)
	if cr.Error == nil || cr.Error.Code != -32602 {
		t.Fatal("expected -32602 for unknown sessionId")
	}
}

func TestWSServer_CloseSessionTearsDownRing(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	// Close the session — ring must be gone, reattach must fail.
	_ = jsonrpcCallWithID(t, conn, "close", map[string]string{
		"sessionId": sid,
	}, 2)

	respAttach := jsonrpcCallWithID(t, conn, "attach", map[string]any{
		"sessionId": sid,
		"offset":    0,
	}, 3)

	var cr struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respAttach, &cr)
	if cr.Error == nil || cr.Error.Code != -32602 {
		t.Fatal("expected -32602 for attach after close")
	}
}

// TestWSServer_OpenSSHError_ClassifiedError verifies that when the SSH
// factory returns a typed SSH error, handleOpen classifies it through the
// same taxonomy the probe uses instead of returning "Internal error".
func TestWSServer_OpenSSHError_ClassifiedError(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	reg := newRegWithStub(logger)
	opener := stubHelper(reg)
	opener.open = func(_ context.Context, _ session.Config) (HostedSessionOpen, bool, error) {
		return HostedSessionOpen{}, true, &ssh.ErrAuthFailed{User: "test", Host: "host.example.com", Err: errors.New("bad password")}
	}

	ws := newSSHTestServer(
		logger, reg,
		// The ssh pane this test opens is this machine's helper's
		// (nocx-50w7p.5), and the HELPER's error must be the subject: a
		// refused credential reaches the wire as the same typed error the
		// coordinator's own dial used to raise, and the taxonomy must not
		// have changed with the route.
		WithHelperSessionOpener(opener),
		WithProfileResolver(&fakeResolver{
			resolveFn: func(profileID string) (string, *ssh.ConnectConfig, error) {
				return "host.example.com", &ssh.ConnectConfig{User: "test", Port: 22}, nil
			},
		}),
	)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })

	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"cols":      80,
		"rows":      24,
		"xpixel":    0,
		"ypixel":    0,
		"kind":      "ssh",
		"profileId": "ssh:test:1",
	})

	var r struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if r.Error == nil {
		t.Fatal("expected error, got success")
	}
	if !strings.HasPrefix(r.Error.Message, "rejected: ") {
		t.Errorf("expected message starting with 'rejected: ', got %q", r.Error.Message)
	}
}

// TestWSServer_OpenEmptyHost_NoDialAttempt verifies that a profile with an
// empty host never reaches the SSH dial — the resolver rejects it before any
// connection attempt is made.
func TestWSServer_OpenEmptyHost_NoDialAttempt(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	reg := newRegWithStub(logger)

	ws := newSSHTestServer(
		logger, reg,
		WithProfileResolver(&fakeResolver{
			resolveFn: func(profileID string) (string, *ssh.ConnectConfig, error) {
				// Simulate what the real resolver does for an empty/whitespace host.
				return "", nil, errors.New("profile host is required and cannot be inherited")
			},
		}),
	)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })

	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"cols":      80,
		"rows":      24,
		"xpixel":    0,
		"ypixel":    0,
		"kind":      "ssh",
		"profileId": "ssh:empty:1",
	})

	var r struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if r.Error == nil {
		t.Fatal("expected error, got success")
	}
	if !strings.Contains(r.Error.Message, "host is required") {
		t.Errorf("expected message mentioning host required, got %q", r.Error.Message)
	}
}

func TestWSServer_StopDoesNotNotifyInterruptedExit(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	conn := connectWS(t, ws)
	openSessionOnConn(t, ws, conn, 71)
	if err := ws.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// Nothing is coming: a short, bounded wait finding no notification is
	// the honest way to check an absence over a socket that could otherwise
	// wait forever for a frame nobody is going to send (ws_contract_test.go
	// makes the same judgement for the same reason).
	if msg, err := awaitFrame(conn, time.Now().Add(200*time.Millisecond), isNotification("exit")); err == nil {
		t.Fatalf("Stop sent a terminal exit notification for a session it only detached: %s", msg)
	}
}

func TestWSServer_LiveSessionLossStillNotifiesInterruptedExit(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	sid := openSessionOnConn(t, ws, conn, 72)
	if err := ws.registry.Close(session.ID(sid)); err != nil {
		t.Fatalf("close session to simulate live-server loss: %v", err)
	}
	if _, err := awaitFrame(conn, time.Now().Add(wantWithin), func(data []byte) bool {
		var got struct {
			Method string `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Cause     string `json:"cause"`
			} `json:"params"`
		}
		return json.Unmarshal(data, &got) == nil && got.Method == "exit" &&
			got.Params.SessionID == sid && got.Params.Cause == "interrupted"
	}); err != nil {
		t.Fatalf("a live loss must still reach the renderer as an interrupted exit: %v", err)
	}
}

// --- DEFECT regression tests -----------------------------------------------

// TestWSServer_OpenAfterStopOnHijackedConn proves DEFECT 1 is fixed:
// http.Server.Shutdown does NOT close hijacked WebSocket connections
// (gorilla Upgrade hijacks), so a handleSession goroutine can still be
// alive after Shutdown returns. If Stop() nil'd the ring map, a subsequent
// open or attach on that still-live hijacked connection would assign into
// a nil map and panic. With the fix, getOrCreateRx checks a stopped flag
// and returns nil; handleOpen returns a JSON-RPC error instead of crashing.
func TestWSServer_OpenAfterStopOnHijackedConn(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Establish a WebSocket connection and open one session so a handler
	// goroutine is running on this hijacked connection.
	conn := connectWS(t, ws)
	_ = jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	// Call Stop. Shutdown() will close the TCP listener but the hijacked
	// WebSocket connection stays alive — the handler goroutine for `conn`
	// keeps running. The stopped flag must prevent a panic inside
	// getOrCreateRx if the handler tries to create a new ring.
	if err := ws.Stop(ctx); err != nil {
		t.Logf("Stop error (expected if shutdown context exceeded): %v", err)
	}

	// Now send an open request on the STILL-LIVE hijacked connection.
	// Without the DEFECT 1 fix, getOrCreateRx would assign to a nil map
	// and the test would crash (panic). With the fix, we get a clean
	// JSON-RPC error.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	err := conn.WriteMessage(websocket.TextMessage, []byte(
		`{"jsonrpc":"2.0","id":42,"method":"open","params":{"cols":80,"rows":24,"xpixel":0,"ypixel":0}}`,
	))
	if err != nil {
		t.Fatalf("write on hijacked conn after Stop: %v", err)
	}

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read response on hijacked conn after Stop: %v", err)
		}
		var resp struct {
			ID    int `json:"id"`
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &resp) != nil {
			continue
		}
		if resp.ID != 42 {
			continue
		}
		if resp.Error == nil {
			t.Fatal("expected JSON-RPC error after Stop, got success")
		}
		if resp.Error.Code != -32603 {
			t.Fatalf("expected -32603 (internal error), got %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return
	}
}

// TestWSServer_AttachDuplicateOnSameConnectionReturnsError verifies that
// attaching to a session already opened on the same connection returns a
// JSON-RPC error (DEFECT 3 fix). Without this guard, a second attach
// would start another ringToConn goroutine, doubling every output byte.
func TestWSServer_AttachDuplicateOnSameConnectionReturnsError(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	// Second attach on the same connection — must fail.
	respAttach := jsonrpcCallWithID(t, conn, "attach", map[string]any{
		"sessionId": sid,
		"offset":    0,
	}, 2)

	var cr struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respAttach, &cr)
	if cr.Error == nil {
		t.Fatal("expected error for duplicate attach on same connection")
	}
	if cr.Error.Code != -32602 {
		t.Fatalf("expected -32602, got %d", cr.Error.Code)
	}
}

// TestWSServer_AttachWithOffsetAheadOfWrittenReturnsError verifies that
// an attach with an offset exceeding what the ring has produced returns a
// JSON-RPC error (DEFECT 4 fix). Without this guard, the server answers
// resumed:true with offset unchanged and silently skips bytes.
func TestWSServer_AttachWithOffsetAheadOfWrittenReturnsError(t *testing.T) {
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	// Attach with an offset far ahead of anything produced (stub PTY
	// produces nothing). Use a separate connection because this conn
	// already has the session (from open), and the duplicate-attach guard
	// would reject it.
	connB := connectWS(t, ws)
	defer func() { _ = connB.Close() }()

	respAttach := jsonrpcCallWithID(t, connB, "attach", map[string]any{
		"sessionId": sid,
		"offset":    999999,
	}, 2)

	var cr struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respAttach, &cr)
	if cr.Error == nil {
		t.Fatal("expected error for ahead-of-written offset")
	}
	if cr.Error.Code != -32602 {
		t.Fatalf("expected -32602, got %d", cr.Error.Code)
	}

	// Attach with exactly-written offset — must succeed since 0 does
	// not EXCEED written=0. Use connC to avoid the duplicate guard.
	connC := connectWS(t, ws)
	defer func() { _ = connC.Close() }()

	respOk := jsonrpcCallWithID(t, connC, "attach", map[string]any{
		"sessionId": sid,
		"offset":    0,
	}, 3)

	var ok struct {
		Result struct {
			Resumed bool   `json:"resumed"`
			From    uint64 `json:"from"`
		} `json:"result"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respOk, &ok)
	if ok.Error != nil {
		t.Fatalf("expected success for offset==written, got error %v", ok.Error)
	}
	if !ok.Result.Resumed {
		t.Fatal("expected resumed for offset==written")
	}
}

// TestWSServer_RingToConnExitsOnDisconnect verifies that when a connection
// drops, the ringToConn goroutine for an idle session exits rather than
// parking indefinitely in waitForData (DEFECT 5 fix). We test this by
// disconnecting, waiting, then reattaching — if the old goroutine hadn't
// exited, the new ringToConn would race with it. The functional guarantee
// is that reattach replays only correct data (no duplication).
func TestWSServer_RingToConnExitsOnDisconnect(t *testing.T) {
	reg := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), reg)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	connA := connectWS(t, ws)

	resp := jsonrpcCallWithID(t, connA, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID

	// Disconnect connA. The old ringToConn goroutine must exit, not stay
	// parked in waitForData. Wait for the server's teardown observable before
	// writing to the session directly via the registry.
	_ = connA.Close()
	waittest.WaitForTimeout(t, "server to observe connA's disconnect", wantWithin, func() bool {
		ws.connsMu.Lock()
		defer ws.connsMu.Unlock()
		return len(ws.conns) == 0
	})

	sess, err := reg.Get(session.ID(sid))
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	_, _ = sess.Write([]byte("echo after-disconnect\n"))

	// Reattach and read output. If the old ringToConn was still running
	// and consuming ring data, we'd miss bytes here.
	connB := connectWS(t, ws)

	respB := jsonrpcCallWithID(t, connB, "attach", map[string]any{
		"sessionId": sid,
		"offset":    0,
	}, 2)

	var at struct {
		Result struct {
			Resumed bool   `json:"resumed"`
			From    uint64 `json:"from"`
		} `json:"result"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respB, &at)
	if at.Error != nil {
		t.Fatalf("attach returned error: %v", at.Error)
	}

	// Must receive "after-disconnect" in the replayed output.
	for {
		_ = connB.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, data, err := connB.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		frame, derr := DecodeFrame(data)
		if derr != nil {
			continue
		}
		if strings.Contains(string(frame.Payload), "after-disconnect") {
			return
		}
	}
}

// --- AD-10 credit / backpressure tests ------------------------------------

// wsReader drains a connection in the background so a test can collect
// output in batches.
//
// Do NOT collect by reading with a deadline and letting it expire:
// gorilla/websocket stores the first read error — a timeout included — in
// c.readErr and returns it from every subsequent read (see NextReader's
// `for c.readErr == nil`). A helper that reads until timeout therefore
// poisons its own connection: the first batch arrives, and every batch
// after it is empty no matter what the server does. That failure looks
// exactly like a broken feature, which is why this is a background reader
// with no deadlines and a quiescence-based collector instead.
type wsReader struct {
	frames chan Frame
}

func newWSReader(conn *websocket.Conn) *wsReader {
	r := &wsReader{frames: make(chan Frame, 8192)}
	go func() {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				close(r.frames)
				return
			}
			if mt != websocket.BinaryMessage {
				continue
			}
			if f, derr := DecodeFrame(data); derr == nil {
				r.frames <- f
			}
		}
	}()
	return r
}

// collect gathers payload bytes for sid until no frame for it has arrived
// for `quiet`, or until `budget` elapses overall. Returns the concatenated
// payload and its byte count.
func (r *wsReader) collect(sid string, quiet, budget time.Duration) (string, uint64) {
	var buf strings.Builder
	var total uint64

	overall := time.NewTimer(budget)
	defer overall.Stop()
	idle := time.NewTimer(quiet)
	defer idle.Stop()

	for {
		select {
		case f, ok := <-r.frames:
			if !ok {
				return buf.String(), total
			}
			if string(session.IDFromBytes(f.SessionID)) != sid {
				continue
			}
			buf.Write(f.Payload)
			total += uint64(len(f.Payload))
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(quiet)
		case <-idle.C:
			return buf.String(), total
		case <-overall.C:
			return buf.String(), total
		}
	}
}

// sendAck writes an ack notification for sid at offset.
func sendAck(t *testing.T, conn *websocket.Conn, sid string, offset uint64) {
	t.Helper()
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "ack",
		"params":  map[string]any{"sessionId": sid, "offset": offset},
	})
	if err != nil {
		t.Fatalf("marshal ack: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, req); err != nil {
		t.Fatalf("write ack: %v", err)
	}
}

// drainWithAcks reads the rest of a session's output, acking as it goes so
// the credit window keeps reopening. Without this a reader gets exactly one
// window per ack and the stream appears to stop early — which is correct
// AD-10 behaviour, not a bug.
func drainWithAcks(t *testing.T, conn *websocket.Conn, reader *wsReader, sid string, offset uint64) string {
	t.Helper()
	var out strings.Builder
	for {
		sendAck(t, conn, sid, offset)
		chunk, n := reader.collect(sid, 2*time.Second, 30*time.Second)
		if n == 0 {
			return out.String()
		}
		out.WriteString(chunk)
		offset += n
	}
}

// assertSeq checks that content carries a contiguous run of numbers ending
// at upTo, with none missing, reordered or repeated. Counting bytes cannot
// catch a duplicated or reordered chunk; this can.
//
// The run is anchored on the first parsable number rather than assumed to
// start at 1: the shell prints its prompt before the command's output, so
// the very first line is typically "<prompt>1" and is not parsable on its
// own. The anchor must still be near the start, or we silently lost a chunk.
func assertSeq(t *testing.T, content string, upTo int) {
	t.Helper()

	lines := strings.Split(content, "\n")
	if !strings.HasSuffix(content, "\n") && len(lines) > 0 {
		// The stream can end mid-number when a credit window closes; that
		// fragment is not a sequence entry.
		lines = lines[:len(lines)-1]
	}

	const maxAnchor = 10
	want := 0
	for _, line := range lines {
		n, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			continue // shell noise (prompt, stty, echoed command)
		}
		if want == 0 {
			if n > maxAnchor {
				t.Fatalf("sequence starts at %d: the first %d numbers were lost", n, n-1)
			}
			want = n
		}
		if n != want {
			t.Fatalf("sequence broken: got %d, want %d (gap, reorder or duplicate)", n, want)
		}
		want++
	}

	if want == 0 {
		t.Fatal("no sequence numbers in the received stream")
	}
	if want-1 != upTo {
		t.Fatalf("sequence truncated: reached %d, want %d", want-1, upTo)
	}
}

// TestWSServer_CreditStopsSendingAtBoundary verifies AD-10 credit control:
// the subscriber stops sending when unacked bytes reach CreditLimit,
// resumes after ack, and bytes are lossless, ordered, not duplicated.
// Uses numbered output so the sequence can be verified exactly.
func TestWSServer_CreditStopsSendingAtBoundary(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID
	sidBytes, _ := session.IDToBytes(session.ID(sid))

	reader := newWSReader(conn)

	// A numbered sequence, so the received stream can be checked for gaps,
	// reordering and duplication — byte counts alone cannot see those.
	// seq 1..25000 is ~138 KB, comfortably past CreditLimit so the window
	// must bind; if it did not, this test would prove nothing.
	const seqTo = 25000
	cmd := "stty -echo; seq 1 25000\n"
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte(cmd)}
	if err := conn.WriteMessage(websocket.BinaryMessage, f.Encode()); err != nil {
		t.Fatalf("write cmd: %v", err)
	}

	// Without any ack, the subscriber must stall at the credit window.
	// The upper bound is the assertion that matters: a subscriber ignoring
	// credit entirely would stream the whole sequence and fail here.
	content1, batch1 := reader.collect(sid, 1500*time.Millisecond, 15*time.Second)
	if batch1 < CreditLimit/2 {
		t.Fatalf("too few bytes before the stall: %d", batch1)
	}
	if batch1 > CreditLimit+FairChunk {
		t.Fatalf("credit did not bind: %d bytes arrived unacked, limit is %d (+ one %d chunk)",
			batch1, CreditLimit, FairChunk)
	}

	// Still nothing acked, so nothing further may arrive.
	_, pause := reader.collect(sid, 500*time.Millisecond, 2*time.Second)
	if pause != 0 {
		t.Fatalf("subscriber kept sending while the credit window was full: %d extra bytes", pause)
	}

	// Ack what was received; the window must reopen. The client can never
	// ack more than it got — which is what made an earlier implementation,
	// one that waited for *everything* to be acked, stall forever.
	content2 := drainWithAcks(t, conn, reader, sid, batch1)
	if content2 == "" {
		t.Fatal("credit did not reopen after ack: no bytes resumed")
	}

	// Lossless, ordered, no duplicates — across several credit stalls.
	assertSeq(t, content1+content2, seqTo)
}

// TestWSServer_CreditCloseUnblocksWriter verifies that closing a session
// whose subscriber is parked on the credit window unblocks cleanly.
func TestWSServer_CreditCloseUnblocksWriter(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID
	sidBytes, _ := session.IDToBytes(session.ID(sid))

	// Flood so credit fills.
	cmd := "dd if=/dev/zero bs=1024 count=128 2>/dev/null\n"
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte(cmd)}
	_ = conn.WriteMessage(websocket.BinaryMessage, f.Encode())

	// Read enough to fill credit partially. A FIXED number of frames, not
	// whatever turns up in a second: reads do not ack, so the writer parks
	// on the credit window either way, and the count is what this loop is
	// actually for.
	//
	// The second was worse than a duration in a test — it was a duration
	// this connection could not survive. 128 KiB in frames of at most
	// FairChunk (8 KiB) is at least sixteen frames, of which the 64 KiB
	// credit window guarantees eight arrive unacked, so four are there to
	// be read on any machine. On a slow one the old bound expired instead,
	// and gorilla stores the first read error in c.readErr and returns it
	// from every later read: the close below then failed on a socket that
	// was never broken, at 1.01s, under this test's name (nocx-2h08).
	// SetReadDeadline(time.Time{}) cannot undo that.
	deadline := time.Now().Add(wantWithin)
	for i := 0; i < 4; i++ {
		_ = conn.SetReadDeadline(deadline)
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Fatalf("reading flood frame %d of 4: %v", i+1, err)
		}
	}
	_ = conn.SetReadDeadline(time.Time{})

	// Close must succeed — ring.close() signals waitForCredit.
	closeResp := jsonrpcCallWithID(t, conn, "close", map[string]string{
		"sessionId": sid,
	}, 2)
	var cr struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(closeResp, &cr)
	if cr.Error != nil {
		t.Fatalf("close returned error: %v", cr.Error)
	}
}

// TestWSServer_FairnessTwoFloodingOneQuiet verifies AD-10 cross-session
// fairness: a session flooding the shared WebSocket must not block another
// session's output behind it.
//
// The assertion is deliberately not "the quiet echo eventually arrives" —
// that is true even under total head-of-line blocking, as long as the flood
// finishes within the deadline. What is asserted instead is that the quiet
// session's output arrives *while the flood is still streaming*: flood
// frames keep coming after it. If the writer were monopolised, the echo
// could only appear once the flood had drained. The second assertion covers
// the mechanism itself — no single frame exceeds FairChunk, so the shared
// write mutex is released between chunks.
func TestWSServer_FairnessTwoFloodingOneQuiet(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	openSess := func(id int) (string, [16]byte) {
		resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
			"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
		}, id)
		var r struct {
			Result struct {
				SessionID string `json:"sessionId"`
			} `json:"result"`
		}
		if err := json.Unmarshal(resp, &r); err != nil {
			t.Fatalf("open %d: %v", id, err)
		}
		b, err := session.IDToBytes(session.ID(r.Result.SessionID))
		if err != nil {
			t.Fatalf("session id: %v", err)
		}
		return r.Result.SessionID, b
	}

	sidFlood, floodBytes := openSess(1)
	sidQuiet, quietBytes := openSess(2)

	reader := newWSReader(conn)

	// Far more output than the flood can finish while the echo round-trips,
	// so "flood still streaming afterwards" is a meaningful check.
	writeCmd := func(sb [16]byte, cmd string) {
		f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sb, Payload: []byte(cmd)}
		if err := conn.WriteMessage(websocket.BinaryMessage, f.Encode()); err != nil {
			t.Fatalf("write cmd: %v", err)
		}
	}
	writeCmd(floodBytes, "stty -echo; seq 1 400000\n")

	var floodSeen uint64
	var floodAfterEcho int
	echoSent := false
	echoAt := time.Time{}
	deadline := time.After(60 * time.Second)

	for {
		select {
		case <-deadline:
			t.Fatalf("timed out: echoSent=%v floodSeen=%d floodAfterEcho=%d",
				echoSent, floodSeen, floodAfterEcho)
		case f, ok := <-reader.frames:
			if !ok {
				t.Fatal("connection closed before the echo arrived")
			}
			sid := string(session.IDFromBytes(f.SessionID))

			// The FairChunk cap is what releases the shared write mutex
			// between chunks; a frame larger than it means no yield point.
			if len(f.Payload) > FairChunk {
				t.Fatalf("frame of %d bytes exceeds FairChunk %d — no yield point for other sessions",
					len(f.Payload), FairChunk)
			}

			switch sid {
			case sidFlood:
				floodSeen += uint64(len(f.Payload))
				// Keep the flood's credit window open, otherwise it stalls
				// on its own and the test would prove nothing about fairness.
				sendAck(t, conn, sidFlood, floodSeen)
				if !echoSent {
					// Wait for real flood data, not the shell's own startup
					// noise: several full chunks prove seq is mid-stream.
					// This is an observed condition, not a sleep.
					if floodSeen < 4*FairChunk {
						continue
					}
					writeCmd(quietBytes, "echo FAIRNESS-OK\n")
					echoSent = true
					echoAt = time.Now()
				} else {
					floodAfterEcho++
				}
			case sidQuiet:
				if !strings.Contains(string(f.Payload), "FAIRNESS-OK") {
					continue
				}
				// Deliberately NOT failing when floodAfterEcho == 0.
				//
				// It asked for at least one flood frame to be read between the
				// echo request and its reply, as evidence the flood was still
				// live. But the loop reads frames one at a time, and nothing
				// orders them: the reply can simply be the very next frame. That
				// is the BEST case for the property under test — the quiet
				// session answering immediately — so failing on it penalises
				// exactly the behaviour this test exists to demonstrate. It fired
				// on macos-latest in CI run 30218205528 while the transport was
				// working correctly.
				//
				// The sound evidence is below: if flood frames keep arriving
				// AFTER the reply, the flood plainly had not drained, whether or
				// not one happened to land inside that narrow window. The counter
				// stays as diagnostics.
				//
				// Confirm the flood had not finished: more must follow.
				// 5 s quiet window is generous enough to survive scheduling
				// hiccups under load; a streaming flood produces frames
				// continuously so the window never expires on a live stream.
				more, n := reader.collect(sidFlood, 5*time.Second, 15*time.Second)
				if n == 0 {
					t.Fatalf("the echo only arrived after the flood drained (%d bytes) — head-of-line blocking", floodSeen)
				}
				_ = more
				t.Logf("echo interleaved after %d flood bytes in %s (%d flood frames inside the window); flood still streaming",
					floodSeen, time.Since(echoAt), floodAfterEcho)
				return
			}
		}
	}
}

// TestWSServer_CreditDropAndReattachKeepsSequence verifies that after
// a disconnect mid-flood, reattach replays the exact continuation of the
// numbered output with no gap and no duplication.
func TestWSServer_CreditDropAndReattachKeepsSequence(t *testing.T) {
	sess := newRegWithReal(log.NewSlogAdapter(nil))
	ws := NewWSServer(log.NewSlogAdapter(nil), sess)

	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	conn := connectWS(t, ws)

	resp := jsonrpcCallWithID(t, conn, "open", map[string]uint16{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)

	var r struct {
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resp, &r)
	sid := r.Result.SessionID
	sidBytes, _ := session.IDToBytes(session.ID(sid))

	// Produce numbered output, suppressing command echo.
	cmd := "stty -echo; seq 1 25000\n"
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte(cmd)}
	_ = conn.WriteMessage(websocket.BinaryMessage, f.Encode())

	// Take a first slice of the stream, then drop the connection while the
	// command is still producing. The ring must keep the rest.
	readerA := newWSReader(conn)
	beforeStr, offset := readerA.collect(sid, 1500*time.Millisecond, 15*time.Second)
	if offset == 0 {
		t.Fatal("no output before the disconnect")
	}

	// Disconnect — seq continues and the ring accumulates what we missed.
	_ = conn.Close()

	// Reattach at the recorded offset.
	connB := connectWS(t, ws)
	defer func() { _ = connB.Close() }()

	respB := jsonrpcCallWithID(t, connB, "attach", map[string]any{
		"sessionId": sid,
		"offset":    offset,
	}, 2)

	var at struct {
		Result struct {
			Resumed bool `json:"resumed"`
		} `json:"result"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(respB, &at)
	if at.Error != nil {
		t.Fatalf("attach failed: %v", at.Error)
	}

	// Drain the rest, acking as it arrives so the window keeps reopening.
	readerB := newWSReader(connB)
	afterStr := drainWithAcks(t, connB, readerB, sid, offset)
	if afterStr == "" {
		t.Fatal("zero bytes received after reattach")
	}
	afterBytes := uint64(len(afterStr))

	// Clean up: strip shell prompt echo and trailing \r from the
	// combined stream. jsonrpcCallWithID consumed early prompt output
	// during open, so the first few sequence numbers may be missing.
	// Validate the CONTIGUOUS segment we do have.
	clean := func(s string) []string {
		lines := strings.Split(s, "\n")
		var out []string
		for _, l := range lines {
			l = strings.TrimRight(l, "\r")
			if _, err := strconv.Atoi(l); err != nil || l == "" {
				continue
			}
			out = append(out, l)
		}
		return out
	}
	lines := clean(beforeStr + afterStr)
	if len(lines) < 10 {
		t.Fatalf("too few numeric lines: %d", len(lines))
	}
	first, err := strconv.Atoi(lines[0])
	if err != nil {
		t.Fatalf("first line not numeric: %q", lines[0])
	}
	for i, line := range lines {
		expected := strconv.Itoa(first + i)
		if line != expected {
			t.Fatalf("sequence corrupt after drop/reattach at idx %d (first=%d): got %q expected %q",
				i, first, line, expected)
		}
	}
	// Must have recovered a significant portion of the sequence.
	if first > 100 || len(lines) < 10000 {
		t.Fatalf("too few lines recovered: first=%d count=%d", first, len(lines))
	}
	t.Logf("drop/reattach: offset=%d afterBytes=%d lines=[%d..%d]",
		offset, afterBytes, first, first+len(lines)-1)
}

// TestWSServer_CreditCloseUnblocksWriter verifies that closing a session
// whose subscriber is parked on credit unblocks cleanly (duplicate name —
// see above for the actual test).
// TestWSServer_FairnessTwoFloodingOneQuiet is above.
// TestWSServer_CreditDropAndReattachKeepsSequence is above.

// ---------------------------------------------------------------------------
// Stored-forward replay (nocx-wzc4.5) and shell pin (nocx-pu4.1)
// ---------------------------------------------------------------------------
//
// These drive the open RPC through the real socket and assert on what the
// app does afterwards — forwards establishing, per-row failure isolation,
// the pin riding the options the registry handed the SSH factory. Calling
// connectfwd.Replay or ssh.WithShell directly would prove the function
// works, not that connecting does it (AGENTS.md rule 2).

// replayHarness wires a WSServer whose open path can succeed against the
// in-process SSH server: a stub SSH factory for the session channel, the
// real RealClient connector for tunnel leases, and a profile store carrying
// the given stored forwards under a fixed profile id.
type replayHarness struct {
	ws   *WSServer
	conn *websocket.Conn
	ps   *profile.JSONStore
}

func newReplayHarness(t *testing.T, forwards []profile.ForwardSpec) *replayHarness {
	t.Helper()
	return newReplayHarnessNaming(t, forwards)
}

// newReplayHarnessNaming is the same stand, with the connector reporting the
// connection ids it is given, in acquisition order. It is the one hook a test
// needs to model two LIVE connections whose forwards must not be confused: the
// connection identity a forward carries is its lease's, so a stand that hands
// out two ids is what tells them apart (ALX-3042).
func newReplayHarnessNaming(t *testing.T, forwards []profile.ForwardSpec, ids ...string) *replayHarness {
	t.Helper()
	srv := startTunnelTestSSHServer(t)
	reg := newRegWithStub(log.NewSlogAdapter(nil))

	ps := profile.NewJSONStore(filepath.Join(t.TempDir(), "p.json"))
	fwds := forwards
	if err := ps.CreateProfile(profile.SSHProfile{
		Base:    profile.Base{ID: "ssh:replay:1", Type: "ssh", Name: "replay"},
		Options: profile.StoredSSHProfileOptions{Forwards: &fwds},
	}); err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}

	var connector tunnel.Connector = tunnelTestConnector(t, srv)
	if len(ids) > 0 {
		connector = tunnelTestConnectorNaming(t, srv, ids...)
	}
	ws := newSSHTestServer(
		log.NewSlogAdapter(nil), reg,
		// The ssh pane this harness opens is this machine's helper's
		// (nocx-50w7p.5). The three replay cases measure what a stored-forward
		// REPLAY does, which is downstream of the pane existing.
		sshHelperOpt(reg),
		WithTunnelConnector(connector),
		WithProfileResolver(&fixedProfileResolver{host: srv.addr, cfg: tunnelResolveConfig(srv)}),
		WithProfileRepository(ps),
	)
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	return &replayHarness{ws: ws, conn: conn, ps: ps}
}

// setStoredForwards replaces the harness profile's stored forwards — the
// profile's address being edited between two tabs is modelled by opening the
// same profile twice, with the forwards it holds at each open.
func (h *replayHarness) setStoredForwards(t *testing.T, forwards []profile.ForwardSpec) {
	t.Helper()
	profs, err := h.ps.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	for i := range profs {
		if profs[i].ID != "ssh:replay:1" {
			continue
		}
		fwds := forwards
		profs[i].Options.Forwards = &fwds
		if err := h.ps.UpdateProfile(profs[i]); err != nil {
			t.Fatalf("UpdateProfile: %v", err)
		}
		return
	}
	t.Fatal("harness profile ssh:replay:1 not found")
}

// openProfile opens the harness profile over the wire and fails the test on
// an RPC error — the session itself must come up in every scenario here.
func (h *replayHarness) openProfile(t *testing.T, extra map[string]any) {
	t.Helper()
	h.openProfileID(t, "ssh:replay:1", extra)
}

// openProfileID opens ONE stored connection over the wire — the second tab of
// a test that models two — and fails on an RPC error.
func (h *replayHarness) openProfileID(t *testing.T, profileID string, extra map[string]any) {
	t.Helper()
	params := map[string]any{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
		"kind": "ssh", "profileId": profileID,
	}
	for k, v := range extra {
		params[k] = v
	}
	resp := jsonrpcCall(t, h.conn, "open", params)
	var envelope struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(resp, &envelope); err != nil {
		t.Fatalf("unmarshal open response: %v", err)
	}
	if envelope.Error != nil {
		t.Fatalf("open: %+v", envelope.Error)
	}
}

// waitForTunnels polls the ledger until it holds exactly n rows. The replay
// runs on its own goroutine after the ack, so every assertion waits for its
// effect rather than assuming it.
func (h *replayHarness) waitForTunnels(t *testing.T, n int) []*tunnel.Tunnel {
	t.Helper()
	var rows []*tunnel.Tunnel
	waittest.WaitForTimeoutDetail(t, fmt.Sprintf("ledger to hold %d forward(s)", n), 10*time.Second,
		// rows is the last snapshot the condition took, on this goroutine and
		// under the ledger's mutex; reading its length here takes no lock.
		func() string { return fmt.Sprintf("ledger holds %d forward(s), want %d", len(rows), n) },
		func() bool {
			h.ws.tunnelMu.Lock()
			defer h.ws.tunnelMu.Unlock()
			rows = make([]*tunnel.Tunnel, 0, len(h.ws.tunnels))
			for _, tt := range h.ws.tunnels {
				rows = append(rows, tt)
			}
			return len(rows) == n
		})
	return rows
}

func bindAddr(b tunnel.Bind) string {
	return net.JoinHostPort(b.Host, strconv.Itoa(b.Port))
}

// TestOpen_ReplaysTwoStoredForwards is the happy path of spec §8 D5: a
// profile with two stored forwards connects and both are simply there —
// each established on its own leased connection, both carrying bytes.
func TestOpen_ReplaysTwoStoredForwards(t *testing.T) {
	h := newReplayHarness(t, []profile.ForwardSpec{
		{Direction: "local", BindPort: 0, Destination: startEchoTarget(t)},
		{Direction: "local", BindPort: 0, Destination: startEchoTarget(t)},
	})
	h.openProfile(t, nil)

	rows := h.waitForTunnels(t, 2)
	for _, r := range rows {
		if r.State() != tunnel.StateRunning {
			t.Errorf("stored forward %s state = %s, want running", r.ID, r.State())
		}
		roundTrip(t, bindAddr(r.Actual()))
	}
}

// TestOpen_ReplayBusyPort_ReportsOwnRowAndLeavesSessionUsable: one stored
// forward whose local port is taken must report that against its OWN row
// (stopped with the bind error) while the session stays usable and the
// other forward keeps forwarding — the failure never degrades anything
// else. Both rows stay in the ledger, which is what tunnel.list reads.
func TestOpen_ReplayBusyPort_ReportsOwnRowAndLeavesSessionUsable(t *testing.T) {
	h := newReplayHarness(t, []profile.ForwardSpec{
		{Direction: "local", BindPort: busyPort(t), Destination: startEchoTarget(t)},
		{Direction: "local", BindPort: 0, Destination: startEchoTarget(t)},
	})
	h.openProfile(t, nil) // the session itself is usable

	rows := h.waitForTunnels(t, 2)
	live := 0
	for _, r := range rows {
		if r.Err() != nil {
			if r.State() != tunnel.StateStopped {
				t.Errorf("failed forward %s state = %s, want stopped", r.ID, r.State())
			}
			continue
		}
		live++
		if r.State() != tunnel.StateRunning {
			t.Errorf("live forward %s state = %s, want running", r.ID, r.State())
		}
		roundTrip(t, bindAddr(r.Actual()))
	}
	if live != 1 {
		t.Errorf("live forwards = %d, want exactly 1", live)
	}
}

// TestOpen_ReplayOneRowFailure_StopsNoOther: the failing row comes FIRST
// and is rejected before it can become a tunnel at all; the row after it
// must still establish. One row's failure never stops another's (spec
// §10.11).
func TestOpen_ReplayOneRowFailure_StopsNoOther(t *testing.T) {
	h := newReplayHarness(t, []profile.ForwardSpec{
		// A dynamic row must carry no destination; tunnel.New rejects this
		// spec outright, so row 0 never becomes a tunnel.
		{Direction: "dynamic", BindPort: 0, Destination: "db.internal:5432"},
		{Direction: "local", BindPort: 0, Destination: startEchoTarget(t)},
	})
	h.openProfile(t, nil)

	rows := h.waitForTunnels(t, 1)
	if rows[0].State() != tunnel.StateRunning {
		t.Errorf("surviving forward %s state = %s, want running", rows[0].ID, rows[0].State())
	}
	roundTrip(t, bindAddr(rows[0].Actual()))
}

// shellCaptureHarness wires a WSServer whose helper records the resolved
// destination it was handed — the seam where a shell pin either rides or dies
// before the far side builds its command.
func shellCaptureHarness(t *testing.T) (*websocket.Conn, func() *ssh.ConnectConfig) {
	t.Helper()
	reg := newRegWithStub(log.NewSlogAdapter(nil))
	var mu sync.Mutex
	var captured ssh.ConnectConfig
	opener := stubHelper(reg)
	opener.onOpen = func(cfg session.Config) {
		mu.Lock()
		defer mu.Unlock()
		if cfg.Remote != nil {
			captured = *cfg.Remote
		}
	}
	ws := newSSHTestServer(
		log.NewSlogAdapter(nil), reg,
		// The ssh pane this harness opens is this machine's helper's
		// (nocx-50w7p.5). Its subject is the resolved destination the helper is
		// handed, where a shell pin either rides or does not — which is
		// downstream of the pane existing.
		WithHelperSessionOpener(opener),
		WithProfileResolver(&fakeResolver{
			resolveFn: func(profileID string) (string, *ssh.ConnectConfig, error) {
				return "host.example.com", &ssh.ConnectConfig{User: "test"}, nil
			},
		}),
	)
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	return conn, func() *ssh.ConnectConfig {
		mu.Lock()
		defer mu.Unlock()
		got := captured
		return &got
	}
}

func openSSHWithShell(t *testing.T, conn *websocket.Conn, shell string) {
	t.Helper()
	params := map[string]any{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
		"kind": "ssh", "profileId": "ssh:test:1",
	}
	if shell != "" {
		params["shell"] = shell
	}
	resp := jsonrpcCall(t, conn, "open", params)
	var envelope struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(resp, &envelope); err != nil {
		t.Fatalf("unmarshal open response: %v", err)
	}
	if envelope.Error != nil {
		t.Fatalf("open: %+v", envelope.Error)
	}
}

// TestOpen_ShellPin_ReachesConnectOptions is the pin's through-the-app
// proof: the open RPC's shell field must land in the ConnectConfig the
// registry turned into ConnectOptions — the exact seam that used to drop it
// (sshOptionsFromConfig). The ssh package's own test proves the launcher
// then receives a non-empty Shell (TestConnect_ProfileShellPin_BeatsDetection);
// here the pin must simply arrive.
func TestOpen_ShellPin_ReachesConnectOptions(t *testing.T) {
	conn, captured := shellCaptureHarness(t)
	openSSHWithShell(t, conn, string(ssh.ShellZsh))

	cfg := captured()
	if cfg.Shell != ssh.ShellZsh {
		t.Errorf("ConnectConfig.Shell = %q, want the pinned %q", cfg.Shell, ssh.ShellZsh)
	}
}

// TestOpen_NoShellPin_LeavesDetectDefault: unpinned, the options must not
// invent a shell — empty is the detect default the launcher maps to
// ShellAuto at the far end (nocx-6rj0).
func TestOpen_NoShellPin_LeavesDetectDefault(t *testing.T) {
	conn, captured := shellCaptureHarness(t)
	openSSHWithShell(t, conn, "")

	cfg := captured()
	if cfg.Shell != "" {
		t.Errorf("ConnectConfig.Shell = %q, want empty (launcher maps it to ShellAuto)", cfg.Shell)
	}
}

// TestOpen_UnknownShellPin_IgnoredWithWarn: a pin that names no known shell
// is dropped, never honoured — detection is the safe degrade for a
// meaningless pin, and the session still opens.
func TestOpen_UnknownShellPin_IgnoredWithWarn(t *testing.T) {
	conn, captured := shellCaptureHarness(t)
	openSSHWithShell(t, conn, "fish")

	cfg := captured()
	if cfg.Shell != "" {
		t.Errorf("ConnectConfig.Shell = %q, want empty for an unknown pin", cfg.Shell)
	}
}
