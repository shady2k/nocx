package transport

// The run lease over a REAL session (ADR-0020 decision 2): a command that
// never finishes is terminalized by its deadline — wall-clock or inactivity,
// and the LEDGER says which — cancellation escalates INT → TERM → KILL
// against the execution's process group so it reaches a child, the output
// budget bounds what one execution produces and the block names the bound,
// and an ordinary short command runs to completion untouched. And the
// awaiting-takeover transition (decision 3): a lane that took the alternate
// screen refuses new runs while reads keep working.
//
// These tests stand in for the renderer exactly as the run wire tests do —
// receive agent.runRequest, SUBMIT the command into the real session (the
// data plane, the same path a person's Enter takes), and resolve only when
// the block would freeze — except here the command is a real process the
// lease can actually kill. A test that never submits would only prove the
// broker timeout, which is the gap this bead closes.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	agentharness "github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/harness/fakeagent/protocol"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/waittest"
)

// ── socket tap: ONE reader for the whole test ──────────────────────────────

// socketTap drains the connection once and classifies every message:
// binary frames into data, text messages into msgs. A test that needs both
// the data plane (the command's output) and the control plane (the run
// notifications) cannot use readNotification/jsonrpcCall — gorilla allows
// exactly one concurrent reader — so the tap owns the socket and the test
// consumes the two channels.
type socketTap struct {
	data chan Frame
	msgs chan json.RawMessage
	// out is every data payload this socket has carried, per session, and off
	// is where the next tapDataFor search starts, as a RAW byte offset into
	// out[sid]. One frame can carry two things a test asks for one at a time —
	// the echo of a submitted command and that command's output arrive
	// together whenever the shell answers before the test reads — so a wait
	// that consumed the frame it matched threw the second one away
	// (nocx-06ddg). The payloads live on the tap rather than in a local buffer
	// for exactly that reason.
	out map[string][]byte
	off map[string]int
	// notices counts the session.signalUndelivered notifications the socket
	// has carried. A test that asserts NONE arrived cannot wait for a message
	// that is not coming, so the tap counts what it forwards (nocx-zas0d).
	noticesMu sync.Mutex
	notices   int
}

// noticeCount is how many undelivered-Stop notices this socket has seen.
func (t *socketTap) noticeCount() int {
	t.noticesMu.Lock()
	defer t.noticesMu.Unlock()
	return t.notices
}

func newSocketTap(conn *websocket.Conn) *socketTap {
	t := &socketTap{
		data: make(chan Frame, 8192),
		msgs: make(chan json.RawMessage, 4096),
		out:  make(map[string][]byte),
		off:  make(map[string]int),
	}
	go func() {
		defer close(t.data)
		defer close(t.msgs)
		for {
			mt, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.BinaryMessage {
				if f, derr := DecodeFrame(payload); derr == nil {
					t.data <- f
				}
				continue
			}
			if bytes.Contains(payload, []byte(`"session.signalUndelivered"`)) {
				t.noticesMu.Lock()
				t.notices++
				t.noticesMu.Unlock()
			}
			t.msgs <- payload
		}
	}()
	return t
}

// socketClosedWhy is appended to every "socket closed" failure in this file,
// because that sentence names the messenger and never the cause. The server
// releases a client that sends nothing for heartbeatReadWindow (ws.go:2620,
// DefaultHeartbeatReadWindow = 30s), and the window is refreshed only by frames
// the CLIENT sends — a tap only reads, so any wait longer than the window kills
// the socket before the wait can reach its own deadline and print its own error.
// Four CI failures and three rounds of investigation were spent on the corpse
// before the deadline was found (nocx-a96sf).
const socketClosedWhy = " — the server closes a client that has sent nothing for " +
	"30s (heartbeatReadWindow); a wait longer than that is the first thing to check"

// tapCall sends one JSON-RPC request over the tap and waits for the
// response carrying the same id (notifications pass through untouched).
func tapCall(t *testing.T, conn *websocket.Conn, tap *socketTap, id int, method string, params any) json.RawMessage {
	t.Helper()
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatalf("marshal %s: %v", method, err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, req); err != nil {
		t.Fatalf("write %s: %v", method, err)
	}
	want := strconv.Itoa(id)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case msg, ok := <-tap.msgs:
			if !ok {
				t.Fatalf("socket closed before %s answered%s", method, socketClosedWhy)
			}
			var env struct {
				ID *json.RawMessage `json:"id"`
			}
			if json.Unmarshal(msg, &env) != nil || env.ID == nil || string(*env.ID) != want {
				continue // a notification, or another call's response
			}
			return msg
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatalf("%s never answered", method)
	return nil
}

// tapNotify waits for the next notification with the method and returns its
// params. Earlier notifications of other methods are skipped.
func tapNotify(t *testing.T, tap *socketTap, method string, timeout time.Duration) json.RawMessage {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case msg, ok := <-tap.msgs:
			if !ok {
				t.Fatalf("socket closed before %s arrived%s", method, socketClosedWhy)
			}
			var n struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(msg, &n) != nil || n.Method != method {
				continue
			}
			return n.Params
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatalf("no %s notification within %v", method, timeout)
	return nil
}

// unwrap undoes the SOFT LINE WRAP a terminal writes when an echoed line
// reaches the right margin, so a literal can be looked for in what the shell
// echoed rather than in how the terminal drew it.
//
// The margin is not a property of what is being tested. These sessions open at
// 80 columns (openLocalSession) and the commands here embed t.TempDir(), into
// which Go interpolates the TEST NAME — so a command runs to about 115
// characters and the prompt in front of it adds another twenty-odd. The echo
// wraps, and at the wrap the terminal emits the last byte, a CR, and that same
// byte again: `...TerminalizesAnd...` reaches the socket as
// `...TerminalizesAn\rnd...`. The literal is then not in the stream at all.
//
// Which is why this decided the outcome by geometry. Where the wrap falls
// depends on the prompt width (the hostname is in it) and on the TMPDIR path
// length (the test name and a random number are in it), so the same code passed
// on a developer host, failed five of these tests in the CI container, and on
// the GitHub runner got past the echo and failed a later wait instead —
// imitating nocx-2h08, the CLOSED starvation bug whose signature is a 30s
// timeout under a different test name every run, and costing an investigation
// before the bytes were read (nocx-3n0f3).
//
// The rule is exactly one shape, and every observed failure matched it: the
// byte before the CR is the byte after it. Anything else — a real CRLF, a
// program's own carriage return — is left alone.
func unwrap(s string) string {
	text, _ := unwrapFrom([]byte(s), 0)
	return text
}

// unwrapFrom emits text from the unconsumed part of raw. The byte before from
// can identify a wrap that repeats the last consumed byte. rawEnd[p] is the raw
// offset after the first p bytes of text, including their wrap repeats. If the
// tail starts with a repeat, rawEnd[0] advances past it.
func unwrapFrom(raw []byte, from int) (string, []int) {
	var b strings.Builder
	b.Grow(len(raw) - from)
	rawEnd := make([]int, 1, len(raw)-from+1)
	rawEnd[0] = from
	for i := from; i < len(raw); i++ {
		if raw[i] == '\r' && i > 0 && i+1 < len(raw) && raw[i-1] == raw[i+1] {
			rawEnd[len(rawEnd)-1] = i + 2
			i++ // drop the CR and the byte it repeated
			continue
		}
		b.WriteByte(raw[i])
		rawEnd = append(rawEnd, i+1)
	}
	return b.String(), rawEnd
}

// The wrap rule, stated as the cases that produced it. Every line here is a
// byte sequence taken off a real socket during the run that found this
// (nocx-3n0f3), plus the two shapes that must survive untouched.
func TestUnwrapUndoesTheMarginAndLeavesEverythingElseAlone(t *testing.T) {
	for _, c := range []struct {
		name string
		raw  string
		want string
	}{
		{"wrap inside a word", "TerminalizesAn\rnd", "TerminalizesAnd"},
		{"wrap at a capital", "InactivityTerminalizesA\rAndTheLedger", "InactivityTerminalizesAndTheLedger"},
		{"wrap inside a path", "2>/dev/nul\rll", "2>/dev/null"},
		{"wrap inside a number", "sleep 10\r00", "sleep 100"},
		{"several wraps in one line", "Fo\ror an In\rnt", "For an Int"},
		// A carriage return whose neighbours differ is the terminal saying
		// something else, and it is none of this helper's business.
		{"a real CRLF is not a wrap", "done\r\nnext", "done\r\nnext"},
		{"a bare CR is not a wrap", "progress\rdone", "progress\rdone"},
		{"nothing to do", "plain output", "plain output"},
		{"empty", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := unwrap(c.raw); got != c.want {
				t.Fatalf("unwrap(%q) = %q, want %q", c.raw, got, c.want)
			}
		})
	}
}

// tapDataFor waits until the session's data plane has carried needle and
// returns everything collected for the session so far.
//
// The needle is looked for in the UNWRAPPED view and the RAW buffer is what is
// returned: the wait is about what the shell echoed, and a caller that wants to
// read the stream wants the bytes that actually arrived.
//
// What is buffered is searched before the budget is consulted, on every pass: a
// frame that arrived just before the deadline is already appended, and a
// goroutine descheduled between the append and the next search must find it
// rather than report a timeout over bytes the buffer holds (nocx-06ddg).
func tapDataFor(t *testing.T, tap *socketTap, sid, needle string, timeout time.Duration) string {
	t.Helper()
	return tapDataForClock(t, tap, sid, needle, timeout, time.Now, func() <-chan time.Time {
		return time.After(100 * time.Millisecond)
	})
}

func tapDataForClock(
	t *testing.T, tap *socketTap, sid, needle string, timeout time.Duration,
	now func() time.Time, tick func() <-chan time.Time,
) string {
	t.Helper()
	deadline := now().Add(timeout)
	for {
		if tap.matchData(sid, needle) {
			return string(tap.out[sid])
		}
		if !now().Before(deadline) {
			break
		}
		var wait <-chan time.Time
		if tick != nil {
			wait = tick()
		}
		select {
		case f, ok := <-tap.data:
			if !ok {
				t.Fatalf("socket closed before the output contained %q%s", needle, socketClosedWhy)
			}
			if string(session.IDFromBytes(f.SessionID)) != sid {
				continue
			}
			tap.out[sid] = append(tap.out[sid], f.Payload...)
		case <-wait:
		}
	}
	t.Fatalf("the session's output never contained %q; got %q (unwrapped: %q)",
		needle, string(tap.out[sid]), unwrap(string(tap.out[sid])))
	return ""
}

// matchData reports whether the session's output carries needle after the point
// the previous match left off, and moves the cursor past this one. The cursor
// is a RAW offset into the payload: a frame boundary changes how unwrap reads
// the bytes on either side of it — a CR at the end of the stream is literal,
// and becomes a wrap once a matching byte follows it in the next frame — so a
// cursor into the unwrapped text re-reads consumed bytes under a new neighbour
// and steps over output it never saw (nocx-06ddg). Unwrapping only the tail
// keeps every passed byte passed. Starting after the previous match is what
// keeps a later wait honest: output an earlier wait already accounted for never
// satisfies it.
func (t *socketTap) matchData(sid, needle string) bool {
	raw := t.out[sid]
	text, rawEnd := unwrapFrom(raw, t.off[sid])
	i := strings.Index(text, needle)
	if i < 0 {
		return false
	}
	t.off[sid] = rawEnd[i+len(needle)]
	return true
}

// One frame can answer two waits. Under load the shell echoes a submitted
// command and runs it before the test reads, so the echo and the command's own
// output arrive together; a wait that consumed the whole frame it matched threw
// the output away, and the next wait timed out on bytes that had already
// arrived (nocx-06ddg). This pins the tap's contract directly: the second wait
// is satisfied by the frame the first one matched, with nothing left to read.
func TestTapDataForKeepsTheTailOfAFrameItMatched(t *testing.T) {
	sid := string(session.NewID())
	sidBytes, err := session.IDToBytes(session.ID(sid))
	if err != nil {
		t.Fatalf("id to bytes: %v", err)
	}
	tap := &socketTap{
		data: make(chan Frame, 1),
		out:  make(map[string][]byte),
		off:  make(map[string]int),
	}
	const command = "sh -c 'echo done'"
	tap.data <- Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte(command + "\r\n" + "done\r\n")}

	tapDataFor(t, tap, sid, command, time.Second)
	tapDataFor(t, tap, sid, "done", time.Second)
}

// The budget can be spent by the time the frame is drained, and a buffered
// tail is still an answer: the wait searches what it holds before it consults
// the deadline, so bytes that already arrived cannot be reported as "never
// contained" because a goroutine was descheduled after the append (nocx-06ddg).
// The negative budget makes the ordering deterministic: nothing is read from
// the socket, so the search running first is the only way this can pass.
func TestTapDataForReadsWhatItHoldsBeforeTheDeadline(t *testing.T) {
	sid := string(session.NewID())
	tap := &socketTap{
		data: make(chan Frame, 1),
		out:  make(map[string][]byte),
		off:  make(map[string]int),
	}
	tap.out[sid] = []byte("ready\r\n")
	if got := tapDataFor(t, tap, sid, "ready", -time.Second); got != "ready\r\n" {
		t.Fatalf("tapDataFor returned %q, want %q", got, "ready\r\n")
	}
}

func TestTapDataForChecksFrameBeforeExpiredDeadline(t *testing.T) {
	sid := string(session.NewID())
	sidBytes, err := session.IDToBytes(session.ID(sid))
	if err != nil {
		t.Fatalf("id to bytes: %v", err)
	}
	tap := &socketTap{data: make(chan Frame, 1), out: make(map[string][]byte), off: make(map[string]int)}
	tap.data <- Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("ready\r\n")}
	start := time.Unix(0, 0)
	calls := 0
	now := func() time.Time {
		calls++
		if calls <= 2 {
			return start
		}
		return start.Add(2 * time.Second)
	}
	if got := tapDataForClock(t, tap, sid, "ready", time.Second, now, nil); got != "ready\r\n" {
		t.Fatalf("tapDataForClock returned %q, want %q", got, "ready\r\n")
	}
}

func TestUnwrapMatchConsumesRepeatedRawBytes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first string
		next  string
	}{
		{name: "one wrap in one frame", first: "a\raX"},
		{name: "two wraps in one frame", first: "a\ra\raX"},
		{name: "one wrap across frames", first: "a", next: "\raX"},
		{name: "two wraps across frames", first: "a", next: "\ra\raX"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sid = "session"
			tap := &socketTap{out: map[string][]byte{sid: []byte(tc.first)}, off: make(map[string]int)}
			if !tap.matchData(sid, "a") {
				t.Fatal("first match missed a")
			}
			tap.out[sid] = append(tap.out[sid], tc.next...)
			if tap.matchData(sid, "aX") {
				t.Fatal("matched a previously consumed byte")
			}
			if !tap.matchData(sid, "X") {
				t.Fatal("tail X was not preserved")
			}
		})
	}
}

// A CR at the end of the stream is literal; let one more frame follow and the
// same CR turns into a wrap over its neighbour. The cursor must stay on raw
// bytes across that boundary, or the next search starts from an offset in the
// unwrapped text that no longer names a byte in the buffer and skips the answer
// (nocx-06ddg).
func TestTapDataForKeepsTheCursorInRawBytesAtAFrameBoundary(t *testing.T) {
	sid := string(session.NewID())
	sidBytes, err := session.IDToBytes(session.ID(sid))
	if err != nil {
		t.Fatalf("id to bytes: %v", err)
	}
	tap := &socketTap{
		data: make(chan Frame, 2),
		out:  make(map[string][]byte),
		off:  make(map[string]int),
	}
	tap.data <- Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("a\r")}
	if got := tapDataFor(t, tap, sid, "a\r", time.Second); got != "a\r" {
		t.Fatalf("first wait returned %q, want %q", got, "a\r")
	}
	tap.data <- Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte("aX")}
	if got := tapDataFor(t, tap, sid, "X", time.Second); got != "a\raX" {
		t.Fatalf("second wait returned %q, want %q", got, "a\raX")
	}
}

// submitLeaseCommand follows the renderer's assistant path: lifecycle.submitAttempt
// completes before the command bytes enter the data plane. A blank requestID
// is the ordinary human-command path and deliberately skips the assistant
// lifecycle RPC.
func (h *runLeaseHarness) submitLeaseCommand(t *testing.T, tap *socketTap, sid, command, requestID string) string {
	t.Helper()
	attemptID := ""
	if requestID != "" {
		resp := tapCall(t, h.conn, tap, 41, "lifecycle.submitAttempt", map[string]string{
			"domain":    string(h.domain.Domain),
			"requestId": requestID,
			"command":   command,
			"cwd":       "/repo",
			"host":      "",
			"source":    "assistant",
		})
		var envelope struct {
			Error  *jsonrpcErrorObj `json:"error"`
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		if err := json.Unmarshal(resp, &envelope); err != nil {
			t.Fatalf("lifecycle.submitAttempt: unmarshal: %v\nraw: %s", err, resp)
		}
		if envelope.Error != nil {
			t.Fatalf("lifecycle.submitAttempt: %+v", envelope.Error)
		}
		if envelope.Result.ID == "" {
			t.Fatal("lifecycle.submitAttempt returned no attempt id")
		}
		attemptID = envelope.Result.ID
	}
	sidBytes, err := session.IDToBytes(session.ID(sid))
	if err != nil {
		t.Fatalf("id to bytes: %v", err)
	}
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte(command + "\r")}
	if err := h.conn.WriteMessage(websocket.BinaryMessage, f.Encode()); err != nil {
		t.Fatalf("write command: %v", err)
	}
	if attemptID == "" {
		return attemptID
	}

	// OSC 133 C is represented by the authenticated lifecycle fact. It is
	// emitted after the shell echoes the submitted command, so the bind RPC
	// opens accounting after the echo and before command output.
	tapDataFor(t, tap, sid, command, 10*time.Second)
	attempt := lifecycle.AttemptID(attemptID)
	mustLifecycleIngest(t, h.pub, "T", lifecycleEnv("lane-run-lease", h.domain, 2, lifecycleStartEvt(&attempt, command)))
	resp := tapCall(t, h.conn, tap, 42, "ledger.bind", map[string]any{
		"envelope": map[string]any{
			"id":          attemptID,
			"sessionId":   sid,
			"cwd":         "/repo",
			"kind":        "shell",
			"intent":      command,
			"sensitivity": "normal",
			"clientSeq":   0,
			"attemptId":   attemptID,
		},
		"facts": map[string]any{},
	})
	var bind struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(resp, &bind); err != nil {
		t.Fatalf("ledger.bind: unmarshal: %v\nraw: %s", err, resp)
	}
	if bind.Error != nil {
		t.Fatalf("ledger.bind: %+v", bind.Error)
	}
	return attemptID
}

// submitCommand writes a human command into the session over the data plane.
func submitCommand(t *testing.T, conn *websocket.Conn, sid, command string) {
	t.Helper()
	sidBytes, err := session.IDToBytes(session.ID(sid))
	if err != nil {
		t.Fatalf("id to bytes: %v", err)
	}
	f := Frame{Version: FrameVersion, MsgType: MsgTypeData, SessionID: sidBytes, Payload: []byte(command + "\r")}
	if err := conn.WriteMessage(websocket.BinaryMessage, f.Encode()); err != nil {
		t.Fatalf("write command: %v", err)
	}
}

// ── harness: the ask flow over REAL sessions with a named lease ───────────

// runLeaseHarness is the ask harness (ws_agent_ask_test.go) with two
// deliberate differences: the session registry spawns REAL local shells (a
// stub pty has no process for the lease to kill), and the server runs under
// the named lease config. The content store is real — the ledger assertion
// (which bound ended the run) is read back from it. Like the ask harness it
// keeps NO vault: none of these tests holds or seals a secret, and the
// production KDF is the price of standing one up (nocx-oalo1.11.3).
type runLeaseHarness struct {
	t      *testing.T
	ws     *WSServer
	conn   *websocket.Conn
	db     content.ContentDB
	pub    *lifecyclepub.Publisher
	domain lifecycle.DomainHandle
	// fake is the run-tool provider: first request streams the run tool
	// call, later requests stream the answer.
	agent           *scriptedAgentFixture
	quietDecision   string
	quietQuestion   string
	failOnToolError bool
	router          *runLeaseActor
}

type runLeaseActor struct{ agentharness.Harness }

func newRunLeaseHarness(t *testing.T, leaseCfg RunLeaseConfig, extra ...WSServerOption) *runLeaseHarness {
	t.Helper()

	router := &runLeaseActor{}
	client, _, err := assistant.NewClientAndRegistry(nil, content.Floor{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ps := profile.NewJSONStore(filepath.Join(dir, "p.json"))
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	db, err := content.Open(t.Context(), content.Config{
		Path:   filepath.Join(dir, "content.db"),
		Key:    key,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(nil),
	})
	if err != nil {
		t.Fatalf("content.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	askPaneIn(t, db)

	kernel := lifecycle.New(lifecycle.Options{})
	pub := lifecyclepub.New(kernel)
	_, transportLogger := logtest.New(t)
	ws := NewWSServer(transportLogger, newRegWithReal(log.NewSlogAdapter(nil)),
		WithProfileRepository(ps), WithGroupRepository(ps),
		WithCredentialStore(newTestStore()), WithAgentKnownMaterial(noKnownMaterial{}),
		WithContentDB(db),
		WithAssistantClient(client),
		withSingleAgentHarness("scripted", router),
		WithAgentPolicy(autonomousPolicyStore(t)),
		WithLifecyclePublisher(pub),
		WithRunLease(leaseCfg),
	)
	for _, opt := range extra {
		opt(ws)
	}
	pub.SetEmitter(ws)
	if err := ws.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(t.Context()) })
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	return &runLeaseHarness{t: t, ws: ws, conn: conn, db: db, pub: pub, router: router}
}

func (h *runLeaseHarness) openSession(t *testing.T) string {
	t.Helper()
	sid := openLocalSession(t, h.conn)
	h.ws.RegisterIntegration(session.ID(sid), "/bin/bash", IntegrationStarting, ssh.ReasonNone, "")
	const lane = lifecycle.LaneID("lane-run-lease")
	h.ws.RegisterLifecycleLane(lane, session.ID(sid))
	if err := h.pub.BindTransport("T", noopPort{}); err != nil {
		t.Fatalf("BindTransport: %v", err)
	}
	domain, err := h.pub.RequestDomain(lane, nil, "T")
	if err != nil {
		t.Fatalf("RequestDomain: %v", err)
	}
	mustLifecycleIngest(t, h.pub, "T", lifecycleEnv(lane, domain, 1, lifecycleHelloEvt()))
	ackEstablishmentFrom(t, h.pub, lane, domain, h.conn)
	h.domain = domain
	return sid
}

// askRunsTool drives one ask whose first model response calls the run tool
// with the given session and command, and returns the ask result. It is for a
// command the policy permits outright; askRunsToolWithApproval is the same
// exchange for one the classifier must be answered about.
func (h *runLeaseHarness) askRunsTool(sid, command string) askWireResult {
	h.t.Helper()
	return h.askRunsToolAfterPolicy(sid, command, false)
}

// askRunsToolWithApproval is askRunsTool for a command line the shared
// classifier answers EVERY time — a compound shell line, a redirection, `rm`,
// `sudo` (AskEveryTime, the owner's rule 3 in nocx-e6kmg.36). The autonomous
// store is all `permit`, and the classifier still asks: the permit is lowered
// to ask rather than overridden, which is the behaviour those rules bought.
//
// These tests are about what happens to the RUNNING command (Stop, Cancel, a
// lease bound), never about the policy, so the question is answered here once,
// over the wire, exactly as a person answers it, and the run request follows.
// Answering weakens nothing: ONE ANSWER SETTLES ONE CALL, and that is part of
// the assertion rather than an obstacle to it — an answer that did not settle
// the call would suspend it a second time, and the `agent.runRequest` every
// caller waits for next would never arrive.
func (h *runLeaseHarness) askRunsToolWithApproval(sid, command string) askWireResult {
	h.t.Helper()
	return h.askRunsToolAfterPolicy(sid, command, true)
}

func (h *runLeaseHarness) askRunsToolAfterPolicy(sid, command string, asks bool) askWireResult {
	h.t.Helper()
	steps := []protocol.Step{{Kind: protocol.StepTool, Name: "session.run", Arguments: map[string]any{"command": command}, ResultFile: h.quietQuestion, FailOnError: h.failOnToolError}}
	if h.quietDecision != "" {
		steps = append(steps, protocol.Step{Kind: protocol.StepWaitRun, Decision: h.quietDecision})
	}
	steps = append(steps, protocol.Step{Kind: protocol.StepAnswer, Text: "ok"}, protocol.Step{Kind: protocol.StepEnd})
	h.agent = newScriptedAgent(h.t, protocol.Script{Steps: steps})

	h.router.Harness = h.agent.harness
	h.ws.agentHarnessID = "scripted"
	res, errObj := askOverWire(h.t, h.conn, map[string]any{
		"askId":     "ask-lease-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		"sessionId": sid,
		"question":  "run it",
		"cwd":       "/repo",
	}, 7)
	if errObj != nil {
		h.t.Fatalf("ask: %+v", errObj)
	}
	if res.State != "prepared" {
		h.t.Fatalf("ask state = %q, want prepared", res.State)
	}
	if asks {
		h.answerTheQuestion(res.RunID)
	}
	return res
}

// answerTheQuestion answers the ONE policy question this run's `session.run`
// call raises, once, for this call only (the renderer's `Allow once`). The id
// is 5 because 1 is `open`'s and 7 is the ask's: a response is matched by id
// among the frames the connection retains, so a reused one can be answered
// with somebody else's reply.
func (h *runLeaseHarness) answerTheQuestion(runID int64) {
	h.t.Helper()
	raw := readNotification(h.t, h.conn, "agent.approvalRequested", 10*time.Second)
	var asked agentApprovalRequested
	if err := json.Unmarshal(raw, &asked); err != nil {
		h.t.Fatalf("decode agent.approvalRequested: %v\nraw: %s", err, raw)
	}
	if asked.RunID != strconv.FormatInt(runID, 10) || asked.Tool != "session.run" {
		h.t.Fatalf("approvalRequested = runId %q tool %q, want run %d's session.run", asked.RunID, asked.Tool, runID)
	}
	reply := jsonrpcCallWithID(h.t, h.conn, "agent.approve", map[string]any{
		"runId": asked.RunID, "attempt": asked.Attempt, "tool": asked.Tool,
		"callId": asked.CallID, "argHash": asked.ArgHash, "approved": true, "scope": "once",
	}, 5)
	var env struct {
		Result approvalWireResult `json:"result"`
		Error  *jsonrpcErrorObj   `json:"error"`
	}
	if err := json.Unmarshal(reply, &env); err != nil {
		h.t.Fatalf("decode agent.approve: %v\nraw: %s", err, reply)
	}
	if env.Error != nil {
		h.t.Fatalf("agent.approve: %+v", env.Error)
	}
}

// runToolActionEntry finds the run tool's action entry (the audit row the
// middleware opens for the tool call) and returns it — the row whose
// execution's TerminationReason says which lease bound ended the run.
func runToolActionEntry(t *testing.T, led content.LedgerRepository) *content.LedgerEntry {
	t.Helper()
	summaries, err := led.ListEntries(context.Background(), 100)
	if err != nil {
		t.Fatalf("ListEntries: %v", err)
	}
	for _, s := range summaries {
		if s.Kind == content.EntryAction && s.Intent == "session.run" {
			e, err := led.Entry(context.Background(), s.ID)
			if err != nil {
				t.Fatalf("Entry(%s): %v", s.ID, err)
			}
			return e
		}
	}
	t.Fatalf("no run tool action entry in the ledger (summaries=%d)", len(summaries))
	return nil
}

// terminationReasonOfRun reads the ledger row for the run tool's action
// entry and returns the reason the execution that RAN was ended.
//
// The row carries TWO executions when a person was asked first: attempt 1 is
// the escalation, ended `interrupted` the moment the question was put, and
// attempt 2 is the authorised call — which is the one a lease bound can end
// (ws_run_thread_test.go proves the same two rows from the person's side).
// A lease bound is about the COMMAND, so the answer is the greatest attempt:
// with no question there is one execution and it is the call itself.
func terminationReasonOfRun(t *testing.T, h *runLeaseHarness) *content.TerminationReason {
	t.Helper()
	e := runToolActionEntry(t, h.db.Ledger())
	if len(e.Executions) == 0 || len(e.Executions) > 2 {
		t.Fatalf("run action executions = %d, want one, or two when the policy asked first", len(e.Executions))
	}
	ran := e.Executions[0]
	for _, execution := range e.Executions[1:] {
		if execution.Attempt > ran.Attempt {
			ran = execution
		}
	}
	if ran.TerminationReason == nil {
		t.Fatalf("execution attempt %d was never terminalized — no bound ended the call that ran", ran.Attempt)
	}
	return ran.TerminationReason
}

// waitChildDead observes execution exit, not parent reaping. On Linux an
// exited zombie still answers kill(pid, 0), so inspect its process state.
func waitChildDead(t *testing.T, pid int) {
	t.Helper()
	waittest.WaitForTimeoutDetail(t, fmt.Sprintf("child %d to exit", pid), 10*time.Second, func() string {
		return processExitDetail(pid)
	}, func() bool {
		return processExited(pid)
	})
}

// waitChildAlive asserts the child is STILL running — the negative half of
// "untouched": the execution exists before the lease is expected to act,
// and a completing run's process must not have been signaled.
func waitChildAlive(t *testing.T, pid int) {
	t.Helper()
	if err := unix.Kill(pid, 0); err != nil {
		t.Fatalf("child %d is not running: %v", pid, err)
	}
}

// readPidFile waits for the command to publish a non-empty PID record.
// Shell redirection creates the file before echo writes it, so existence alone
// cannot establish that the execution has published its process identity.
func readPidFile(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waittest.WaitForTimeout(t, "the command to write its pid file", 10*time.Second, func() bool {
		b, err := os.ReadFile(path) //nolint:gosec // the pid file is the test's own temp file, written by the command under test
		if err != nil {
			return false
		}
		if len(b) == 0 {
			return false
		}
		parsed, perr := strconv.Atoi(strings.TrimSpace(string(b)))
		if perr != nil || parsed <= 0 {
			t.Fatalf("pid file holds %q", strings.TrimSpace(string(b)))
		}
		pid = parsed
		return true
	})
	return pid
}

func TestReadPidFileWaitsForThePIDWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child.pid")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		result := make(chan int, 1)
		go func() {
			defer close(result)
			result <- readPidFile(t, path)
		}()
		synctest.Wait()
		select {
		case pid := <-result:
			t.Fatalf("accepted an empty PID record as %d", pid)
		default:
		}
		if err := os.WriteFile(path, []byte("123"), 0o600); err != nil {
			t.Fatal(err)
		}
		if pid := <-result; pid != 123 {
			t.Fatalf("complete PID = %d, want 123", pid)
		}
	})
}

// waitForRunState scans the tap until the run terminalizes with the wanted
// state and returns the run id and the failure sentence.
func waitForRunState(t *testing.T, tap *socketTap, wantState string) (runID int64, errSentence string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		raw := tapNotify(t, tap, "agent.runState", 30*time.Second)
		var st struct {
			RunID int64  `json:"runId"`
			State string `json:"state"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("runState unmarshal: %v\nraw: %s", err, raw)
		}
		if st.State == wantState {
			return st.RunID, st.Error
		}
	}
	t.Fatalf("the run never reached %s", wantState)
	return 0, ""
}

func waitForRunStateDetails(t *testing.T, tap *socketTap, wantState string) (int64, string, []string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		raw := tapNotify(t, tap, "agent.runState", 30*time.Second)
		var st struct {
			RunID         int64    `json:"runId"`
			State         string   `json:"state"`
			Error         string   `json:"error"`
			UnarmedBounds []string `json:"unarmedBounds"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("runState unmarshal: %v\nraw: %s", err, raw)
		}
		if st.State == wantState {
			return st.RunID, st.Error, st.UnarmedBounds
		}
	}
	t.Fatalf("the run never reached %s", wantState)
	return 0, "", nil
}

// runRequestParams decodes the agent.runRequest notification.
func decodeRunRequest(t *testing.T, raw json.RawMessage) (rid, sid, command string) {
	t.Helper()
	var req struct {
		RequestID string `json:"requestId"`
		SessionID string `json:"sessionId"`
		Command   string `json:"command"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("runRequest unmarshal: %v\nraw: %s", err, raw)
	}
	if req.RequestID == "" || req.SessionID == "" {
		t.Fatalf("runRequest missing identity: %s", raw)
	}
	return req.RequestID, req.SessionID, req.Command
}

// A lease can fire while the broker is still delivering the request. When
// delivery fails, no renderer could submit a command: runState must carry the
// submission-expired sentence and must not claim terminalization.
func TestRunLease_BoundBeforeBrokerDeliveryNamesExpiredSubmissionInRunState(t *testing.T) {
	h := newRunLeaseHarness(t, RunLeaseConfig{
		WallClock:   time.Minute,
		SignalGrace: 20 * time.Millisecond,
	})
	sid := h.openSession(t)

	deliverStarted := make(chan struct{})
	releaseDeliver := make(chan struct{})
	var deliverOnce sync.Once
	broker := NewBroker(
		func() []Conn { return []Conn{&harnessConn{}} },
		func(Conn, string, json.RawMessage) error {
			deliverOnce.Do(func() { close(deliverStarted) })
			<-releaseDeliver
			return errors.New("delivery held open for pre-delivery expiry")
		},
	)
	h.ws.broker = broker

	h.failOnToolError = true
	res := h.askRunsTool(sid, "echo never submitted")
	<-deliverStarted

	broker.mu.Lock()
	var lease *runLease
	for _, candidate := range broker.runLeases {
		lease = candidate
		break
	}
	broker.mu.Unlock()
	if lease == nil {
		t.Fatal("broker did not register the run lease before delivery")
	}
	lease.fire(content.TermTimeout)
	close(releaseDeliver)

	tap := newSocketTap(h.conn)
	raw := tapNotify(t, tap, "agent.runState", 10*time.Second)
	var state struct {
		RunID int64  `json:"runId"`
		State string `json:"state"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("runState unmarshal: %v\nraw: %s", err, raw)
	}
	if state.RunID != res.RunID || state.State != "failed" {
		t.Fatalf("runState = %+v, want run %d failed", state, res.RunID)
	}
	if !strings.Contains(state.Error, "run submission expired before execution started") {
		t.Fatalf("runState error = %q, want the submission-expired sentence", state.Error)
	}
	if strings.Contains(state.Error, "terminalized") {
		t.Fatalf("runState error = %q, must not claim terminalization", state.Error)
	}
}

// The wall-clock bound ends the tool call and the command remains live.
func TestRunLease_WallClockReportsUnconfirmedStopAndTheLedgerNamesTheBound(t *testing.T) {
	h := newRunLeaseHarness(t, RunLeaseConfig{
		WallClock:   1500 * time.Millisecond,
		Inactivity:  30 * time.Second, // cannot explain the outcome
		SignalGrace: 200 * time.Millisecond,
	})
	sid := h.openSession(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	res := h.askRunsToolWithApproval(sid, "sh -c 'echo $$ > "+pidFile+"; exec sleep 100'")
	tap := newSocketTap(h.conn)

	// The renderer half: the run request arrives, the command is submitted
	// into the real session, and never resolves — the block never freezes.
	raw := tapNotify(t, tap, "agent.runRequest", 10*time.Second)
	requestID, wantSid, _ := decodeRunRequest(t, raw)
	if wantSid != sid {
		t.Fatalf("runRequest session = %q, want %q", wantSid, sid)
	}
	h.submitLeaseCommand(t, tap, sid, "sh -c 'echo $$ > "+pidFile+"; exec sleep 100'", requestID)
	pid := readPidFile(t, pidFile)
	waitChildAlive(t, pid) // the child exists and runs: there is something to cancel

	// The lease returns the Stop verdict as a product-authored tool result.
	runID, sentence := waitForRunState(t, tap, "completed")
	if runID != res.RunID {
		t.Fatalf("runState runId = %d, want %d", runID, res.RunID)
	}
	if sentence != "" {
		t.Fatalf("completed runState carries an error: %q", sentence)
	}
	if !strings.Contains(h.agent.toolResult(), "NOT STOPPED:") || !strings.Contains(h.agent.toolResult(), "wall-clock deadline") {
		t.Fatalf("model request after lease = %v, want the wall-clock tool result", h.agent.toolResult())
	}

	waitChildAlive(t, pid)

	reason := terminationReasonOfRun(t, h)
	if reason == nil || *reason != content.TermTimeout {
		t.Fatalf("ledger termination = %v, want timeout — the ledger must say which deadline ended the run", reason)
	}
}

// A dropped renderer connection leaves the terminal command and records the
// reason the tool call ended.
func TestRunLease_ConnectionLossLeavesCommandAndRecordsTransportGone(t *testing.T) {
	h := newRunLeaseHarness(t, RunLeaseConfig{
		WallClock:   30 * time.Second,
		Inactivity:  30 * time.Second,
		SignalGrace: 50 * time.Millisecond,
	})
	sid := openLocalSession(t, h.conn)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	cmd := "sh -c 'echo $$ > " + pidFile + "; trap \"\" INT TERM; sleep 100 & wait'"
	res := h.askRunsToolWithApproval(sid, cmd)
	tap := newSocketTap(h.conn)

	raw := tapNotify(t, tap, "agent.runRequest", 10*time.Second)
	_, wantSid, wantCommand := decodeRunRequest(t, raw)
	if wantSid != sid || wantCommand != cmd {
		t.Fatalf("runRequest = (%q, %q), want (%q, %q)", wantSid, wantCommand, sid, cmd)
	}
	submitCommand(t, h.conn, sid, cmd)
	pid := readPidFile(t, pidFile)
	waitChildAlive(t, pid)

	// The renderer disappears while this request owns the live command.
	_ = h.conn.Close()

	var entry *content.LedgerEntry
	var entryErr error
	waittest.WaitForTimeoutDetail(t, "the disconnected run to terminalize", 10*time.Second,
		func() string {
			return fmt.Sprintf("entry=%v err=%v", entry, entryErr)
		},
		func() bool {
			entry, entryErr = h.db.Ledger().Entry(context.Background(), res.EntryID)
			if entryErr != nil || entry == nil || len(entry.Executions) != 1 {
				return false
			}
			state := entry.Executions[0].State
			return state != nil && *state != content.RunPrepared && *state != content.RunStreaming
		})
	if entryErr != nil {
		t.Fatalf("question entry: %v", entryErr)
	}
	if entry.Executions[0].TerminationReason == nil ||
		*entry.Executions[0].TerminationReason != content.TermTransportGone {
		t.Fatalf("question termination = %v, want transport-gone", entry.Executions[0].TerminationReason)
	}
	if !strings.Contains(entry.Executions[0].Payload, "connection was lost") {
		t.Fatalf("question payload = %q, want the transport-loss sentence", entry.Executions[0].Payload)
	}
	waitChildAlive(t, pid)
}

// ── criterion 1 (inactivity) ───────────────────────────────────────────────

// A silent command — no output for the inactivity bound — is terminalized
// for INACTIVITY, and the ledger says so. The wall-clock is far longer, so
// only the silence can explain the outcome.
// THE DEFECT THIS TEST USED TO GUARANTEE (nocx-6dzxq). It asserted that a
// command silent past the inactivity bound was terminalized and that the
// ledger said "inactivity" — which is precisely what killed the owner's
// healthy `df` after two minutes of normal silence. Silence is now a
// QUESTION put to the model, so the assertions are inverted: the command is
// still alive, no inactivity reason was ever written, and the model was
// asked.
//
// It keeps the shape it had — a real child, a real pty — and adds the case
// nothing else covers: the model is asked and simply does not answer. The
// run stays parked, and the command STAYS ALIVE rather than being killed for
// being quiet. Its ceiling is what will eventually end it; that is proven
// deterministically in run_lease_park_test.go.
func TestRunLease_AQuietCommandIsNotKilledAndTheModelIsAsked(t *testing.T) {
	h := newRunLeaseHarness(t, RunLeaseConfig{
		WallClock:   60 * time.Second, // far away: it cannot explain anything here
		Inactivity:  700 * time.Millisecond,
		SignalGrace: 200 * time.Millisecond,
	})
	sid := h.openSession(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	cmd := "sh -c 'echo $$ > " + pidFile + "; exec sleep 100'"
	h.quietQuestion = filepath.Join(t.TempDir(), "quiet-question")
	res := h.askRunsToolWithApproval(sid, cmd)
	tap := newSocketTap(h.conn)

	raw := tapNotify(t, tap, "agent.runRequest", 10*time.Second)
	requestID, wantSid, _ := decodeRunRequest(t, raw)
	if wantSid != sid {
		t.Fatalf("runRequest session = %q, want %q", wantSid, sid)
	}
	h.submitLeaseCommand(t, tap, sid, cmd, requestID)
	pid := readPidFile(t, pidFile)
	waitChildAlive(t, pid)

	// The echo above broke the silence once; then nothing for the bound.
	// The default fake model does not answer the question — it just writes
	// its answer — so the run is left parked.
	runID, sentence := waitForRunState(t, tap, "completed")
	if runID != res.RunID {
		t.Fatalf("runState runId = %d, want %d", runID, res.RunID)
	}
	if sentence != "" {
		t.Fatalf("completed runState carries an error: %q", sentence)
	}
	question, err := os.ReadFile(h.quietQuestion)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(question), "STILL RUNNING") {
		t.Fatalf("model request after the quiet bound = %s, want the still-running question", question)
	}
	// THE ASSERTION THAT IS THE WHOLE BEAD: the command is still running.
	waitChildAlive(t, pid)

	reason := terminationReasonOfRun(t, h)
	if reason != nil && *reason == content.TermInactivity {
		t.Fatal("the ledger recorded an inactivity termination: silence must no longer end a command")
	}
}

func TestRunLease_ShortCommandRunsUntouched(t *testing.T) {
	h := newRunLeaseHarness(t, RunLeaseConfig{
		WallClock:    30 * time.Second,
		Inactivity:   30 * time.Second,
		OutputBudget: 1 << 20,
		SignalGrace:  200 * time.Millisecond,
	})
	sid := h.openSession(t)
	// An ordinary command that COMPLETES on its own — every lease bound is
	// far beyond it, so none can explain anything that happens to it.
	cmd := "sh -c 'echo done'"
	res := h.askRunsTool(sid, cmd)
	tap := newSocketTap(h.conn)

	raw := tapNotify(t, tap, "agent.runRequest", 10*time.Second)
	rid, _, _ := decodeRunRequest(t, raw)
	h.submitLeaseCommand(t, tap, sid, cmd, rid)

	// The renderer's observable: the command's own output appeared. The
	// block froze; the renderer resolves with the completed run body.
	tapDataFor(t, tap, sid, "done", 15*time.Second)
	reply := tapCall(t, h.conn, tap, 41, "agent.runResolved", runResolvedWire(rid, "entry-lease-ok", 0, "success", 1, 0, 1, "done"))
	var rerr struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(reply, &rerr); err != nil {
		t.Fatalf("resolution response unmarshal: %v", err)
	}
	if rerr.Error != nil {
		t.Fatalf("runResolved refused: %+v", rerr.Error)
	}

	// The run completes — no deadline fired, nothing was bounded — and the
	// ledger agrees: the execution's reason is a plain completed.
	runID, sentence, unarmed := waitForRunStateDetails(t, tap, "completed")
	if runID != res.RunID {
		t.Fatalf("runState runId = %d, want %d", runID, res.RunID)
	}
	if sentence != "" {
		t.Fatalf("completed runState carries an error: %q", sentence)
	}
	if len(unarmed) != 0 {
		t.Fatalf("integrated runState unarmedBounds = %v, want absent", unarmed)
	}
	reason := terminationReasonOfRun(t, h)
	if reason == nil || *reason != content.TermCompleted {
		t.Fatalf("ledger termination = %v, want completed — nothing about this run was bounded", reason)
	}

	// The session is untouched: the shell still answers a second command —
	// a lease that had signaled anything would have disturbed it.
	submitCommand(t, h.conn, sid, "echo still-alive")
	tapDataFor(t, tap, sid, "still-alive", 15*time.Second)
}

// ── criterion 4: the output budget ─────────────────────────────────────────

// The output limit ends the tool call and names its unconfirmed Stop.
func TestRunLease_OutputBudgetReportsUnconfirmedStopAndTheLedgerNamesTheBound(t *testing.T) {
	h := newRunLeaseHarness(t, RunLeaseConfig{
		WallClock:    60 * time.Second, // cannot explain the outcome
		OutputBudget: 512,
		SignalGrace:  200 * time.Millisecond,
	})
	sid := h.openSession(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// Output that KEEPS COMING until something stops it, rather than one
	// burst followed by a wait.
	//
	// The burst raced the accounting it was meant to exceed. Budget
	// accounting opens at ledger.bind, which submitLeaseCommand sends after
	// the shell echoes the command; a fixed 2 KiB written before that RPC
	// lands is not counted, and `sleep 100` then produces nothing, so the
	// budget never fires and the WALL CLOCK ends the run 60 seconds later.
	// Whether that happened was decided by how fast the machine was, and on
	// the GitHub runner it happened every time (nocx-3n0f3.1).
	//
	// A stream cannot lose that race: whenever accounting opens, 512 bytes
	// arrive within the next fifth of a second. 512 bytes per 100ms is also
	// slow enough that a run which somehow is NOT bounded floods nothing.
	cmd := "sh -c 'echo $$ > " + pidFile + "; while :; do dd if=/dev/zero bs=256 count=2 2>/dev/null; sleep 0.1; done'"
	res := h.askRunsToolWithApproval(sid, cmd)
	tap := newSocketTap(h.conn)

	raw := tapNotify(t, tap, "agent.runRequest", 10*time.Second)
	requestID, wantSid, _ := decodeRunRequest(t, raw)
	if wantSid != sid {
		t.Fatalf("runRequest session = %q, want %q", wantSid, sid)
	}
	h.submitLeaseCommand(t, tap, sid, cmd, requestID)
	pid := readPidFile(t, pidFile)

	runID, sentence := waitForRunState(t, tap, "completed")
	if runID != res.RunID {
		t.Fatalf("runState runId = %d, want %d", runID, res.RunID)
	}
	if sentence != "" {
		t.Fatalf("completed runState carries an error: %q", sentence)
	}
	if !strings.Contains(h.agent.toolResult(), "NOT STOPPED:") || !strings.Contains(h.agent.toolResult(), "output exceeded the budget") {
		t.Fatalf("model request after lease = %v, want the output-budget tool result", h.agent.toolResult())
	}
	waitChildAlive(t, pid)

	reason := terminationReasonOfRun(t, h)
	if reason == nil || *reason != content.TermOutputBudget {
		t.Fatalf("ledger termination = %v, want output-budget", reason)
	}
}

// A session without a lifecycle lane still runs the command, but the
// output and inactivity bounds are explicitly named as unavailable. The
// wall-clock bound remains active and is the only bound advertised.
func TestRunLease_NoShellIntegrationMakesUnavailableBoundsVisible(t *testing.T) {
	h := newRunLeaseHarness(t, RunLeaseConfig{
		WallClock:    time.Minute,
		Inactivity:   time.Minute,
		OutputBudget: 512,
		SignalGrace:  200 * time.Millisecond,
	})
	sid := openLocalSession(t, h.conn)
	// The session's axis explicitly reports a conventional terminal: shell
	// integration was attempted but no authenticated lifecycle lane exists.
	h.ws.RegisterIntegration(session.ID(sid), "/bin/bash", IntegrationConventional, ssh.ReasonUnsupportedShell, "")
	cmd := "printf degraded-runs"
	res := h.askRunsTool(sid, cmd)
	tap := newSocketTap(h.conn)

	raw := tapNotify(t, tap, "agent.runRequest", 10*time.Second)
	requestID, wantSid, wantCommand := decodeRunRequest(t, raw)
	if wantSid != sid || wantCommand != cmd {
		t.Fatalf("runRequest = (%q, %q), want (%q, %q)", wantSid, wantCommand, sid, cmd)
	}
	h.submitLeaseCommand(t, tap, sid, cmd, "")
	tapDataFor(t, tap, sid, "degraded-runs", 15*time.Second)
	reply := tapCall(t, h.conn, tap, 42, "agent.runResolved",
		runResolvedWire(requestID, "entry-degraded", 0, "success", 1, 0, 1, "degraded-runs"))
	var rerr struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(reply, &rerr); err != nil {
		t.Fatalf("runResolved unmarshal: %v", err)
	}
	if rerr.Error != nil {
		t.Fatalf("runResolved refused: %+v", rerr.Error)
	}

	raw = tapNotify(t, tap, "agent.runState", 15*time.Second)
	var state struct {
		RunID         int64    `json:"runId"`
		State         string   `json:"state"`
		UnarmedBounds []string `json:"unarmedBounds"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("runState unmarshal: %v\nraw: %s", err, raw)
	}
	if state.RunID != res.RunID || state.State != "completed" {
		t.Fatalf("runState = %+v, want run %d completed", state, res.RunID)
	}
	wantBounds := []string{
		"the inactivity bound is not active because shell integration is unavailable",
		"the output bound is not active because shell integration is unavailable",
	}
	if !reflect.DeepEqual(state.UnarmedBounds, wantBounds) {
		t.Fatalf("unarmedBounds = %v, want %v", state.UnarmedBounds, wantBounds)
	}
	if reason := terminationReasonOfRun(t, h); reason == nil || *reason != content.TermCompleted {
		t.Fatalf("ledger termination = %v, want completed for the command that ran", reason)
	}
}
