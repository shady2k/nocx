// Package client_test drives the helper client through a HelperConn fake
// backed by io.Pipe — no SSH anywhere in this file. The handshake matrix
// (design §4, plan Task 6) is the point: every Dial error is a distinct
// sentinel because the product renders them as distinct states (design §6).
// Where the protocol itself is under test, the fake's peer is the REAL
// internal/helper/host, so the client is exercised against the actual
// implementation rather than a reading of it.
package client_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
)

// fakeConn is a HelperConn backed by io.Pipe with a scripted peer. The peer
// function runs the remote side of the wire — it reads what the client
// writes (stdin) and writes what the client reads (stdout) — and its return
// value is the remote process's exit status. The lane has no pty surface at
// all, which is the point: the pty-less contract (D19) is asserted on the
// real lane in internal/ssh, and this fake cannot express a pty request.
type fakeConn struct {
	started  chan string
	startErr error

	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader

	exited   chan struct{}
	exitCode int

	done    chan struct{}
	lostErr error
}

func newFakeConn(peer func(stdin io.Reader, stdout io.Writer) int) *fakeConn {
	toPeerR, toPeerW := io.Pipe()
	fromPeerR, fromPeerW := io.Pipe()
	f := &fakeConn{
		started: make(chan string, 1),
		stdin:   toPeerW,
		stdout:  fromPeerR,
		stderr:  bytes.NewReader(nil),
		exited:  make(chan struct{}),
		done:    make(chan struct{}),
	}
	go func() {
		code := peer(toPeerR, fromPeerW)
		_ = fromPeerW.Close() // EOF: the process ended, so its stdout ends
		f.exitCode = code
		close(f.exited)
	}()
	return f
}

func (f *fakeConn) Stdin() io.WriteCloser { return f.stdin }
func (f *fakeConn) Stdout() io.Reader     { return f.stdout }
func (f *fakeConn) Stderr() io.Reader     { return f.stderr }

func (f *fakeConn) Start(command string) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.started <- command
	return nil
}

func (f *fakeConn) Wait() (int, error) {
	<-f.exited
	return f.exitCode, nil
}

func (f *fakeConn) Done() <-chan struct{} { return f.done }

func (f *fakeConn) LostErr() error {
	select {
	case <-f.done:
		return f.lostErr
	default:
		return nil
	}
}

// lose simulates transport loss: the lane's connection dies under the
// client, closing Done exactly as the real lane's loss watcher does.
func (f *fakeConn) lose(err error) {
	f.lostErr = err
	close(f.done)
}

func (f *fakeConn) Close() error {
	// Closing stdin ends the peer's read; a host-style peer then serves to
	// EOF and exits cleanly.
	return f.stdin.Close()
}

// hostPeer runs the REAL helper host over the fake's pipes. contentHash is
// what the host reports in hello-ok; a nil service is fine for
// handshake-only tests.
func hostPeer(contentHash string, svc host.Service) func(io.Reader, io.Writer) int {
	return func(in io.Reader, out io.Writer) int {
		h := host.New(in, out, contentHash, "instance-1",
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		if svc != nil {
			h.Register(svc)
		}
		if err := h.Serve(context.Background()); err != nil {
			if errors.Is(err, host.ErrVersionMismatch) {
				return host.ExitVersionMismatch
			}
			return 1
		}
		return 0
	}
}

// helloOKPeer answers a hello with the sentinel and a hello-ok, then holds
// the connection open (ignoring everything after the hello) until stdin
// EOF — a faithful peer for every handshake test that does not need a real
// service. It echoes the nonce it received (that is the protocol's claim)
// unless nonceOverride is set, and reports the given content hash.
func helloOKPeer(hash, nonceOverride string) func(io.Reader, io.Writer) int {
	return func(in io.Reader, out io.Writer) int {
		answered := false
		dec := proto.NewDecoder(func(ty proto.FrameType, seq, ack uint32, payload []byte) {
			if answered || ty != proto.TypeHello {
				return
			}
			answered = true
			var h proto.Hello
			_ = json.Unmarshal(payload, &h)
			echo := h.Nonce
			if nonceOverride != "" {
				echo = nonceOverride
			}
			_, _ = fmt.Fprintf(out, "nocx-helper %s ready\n", proto.Version)
			ok := proto.HelloOK{Version: proto.Version, Nonce: echo, ContentHash: hash, InstanceID: "instance-1"}
			raw, _ := json.Marshal(ok)
			_, _ = out.Write(proto.EncodeFrame(proto.TypeHelloOK, 0, 0, raw))
		}, nil)
		buf := make([]byte, 32*1024)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				_ = dec.Feed(buf[:n])
			}
			if err != nil {
				return 0
			}
		}
	}
}

// stubService is a trivial host service for round-trip tests: op "ping"
// echoes its params back as a string, and op "nope" is deliberately absent
// so a Call to it exercises the unknown_op refusal.
type stubService struct{}

func (stubService) Name() string  { return "stub" }
func (stubService) Ops() []string { return []string{"ping"} }
func (stubService) ParamsSchema(op string) *host.Schema {
	if op != "ping" {
		return nil // unknown ops must reach the host's unknown_op refusal
	}
	return host.SchemaFor(pingParams{})
}

func (stubService) Call(_ context.Context, _ string, params json.RawMessage) (any, error) {
	var p pingParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	return p.Msg, nil
}

type pingParams struct {
	Msg string `json:"msg"`
}

func TestDialRefusesAPeerThatIsNotOurHelper(t *testing.T) {
	// A launched helper that is not ours still lets the exec channel buffer
	// our hello; the pipe lane needs the drain to model that.
	conn := newFakeConn(func(in io.Reader, out io.Writer) int {
		go func() { _, _ = io.Copy(io.Discard, in) }()
		_, _ = io.WriteString(out, "bash: nocx-helper: No such file or directory\n")
		return 1
	})
	_, err := client.Dial(context.Background(), client.Config{Exec: conn, SentinelTTL: time.Second})
	if !errors.Is(err, client.ErrNotOurHelper) {
		t.Fatalf("want ErrNotOurHelper, got %v", err)
	}
	if !strings.Contains(err.Error(), "No such file") {
		t.Fatalf("the error must carry what was seen: %v", err)
	}
}

func TestDialSentinelTimeoutWhenThePeerNeverWrites(t *testing.T) {
	conn := newFakeConn(func(in io.Reader, _ io.Writer) int {
		_, _ = io.Copy(io.Discard, in) // accept the hello, never answer
		return 0
	})
	_, err := client.Dial(context.Background(), client.Config{Exec: conn, SentinelTTL: 100 * time.Millisecond})
	if !errors.Is(err, client.ErrSentinelTimeout) {
		t.Fatalf("want ErrSentinelTimeout, got %v", err)
	}
}

func TestDialRejectsAMismatchedNonce(t *testing.T) {
	conn := newFakeConn(helloOKPeer("testhash", "wrong-nonce"))
	_, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if !errors.Is(err, client.ErrNotOurHelper) {
		t.Fatalf("want ErrNotOurHelper, got %v", err)
	}
}

func TestDialRejectsAMismatchedContentHash(t *testing.T) {
	conn := newFakeConn(helloOKPeer("other-hash", ""))
	_, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if !errors.Is(err, client.ErrHashMismatch) {
		t.Fatalf("want ErrHashMismatch, got %v", err)
	}
}

// TestDialRejectsAVersionMismatchExit: the helper's one pre-sentinel exit is
// code 42, written after refusing a wrong protocol version and writing
// nothing else (D5). The client must map it to its own sentinel, not to
// "something else answered".
func TestDialRejectsAVersionMismatchExit(t *testing.T) {
	conn := newFakeConn(func(in io.Reader, _ io.Writer) int {
		go func() { _, _ = io.Copy(io.Discard, in) }()
		return 42
	})
	_, err := client.Dial(context.Background(), client.Config{Exec: conn, SentinelTTL: time.Second})
	if !errors.Is(err, client.ErrVersionMismatch) {
		t.Fatalf("want ErrVersionMismatch, got %v", err)
	}
}

// TestDialExecForbidden: a server that refuses the exec surfaces as the
// execForbidden state, not as a timeout.
func TestDialExecForbidden(t *testing.T) {
	conn := newFakeConn(func(_ io.Reader, _ io.Writer) int { return 1 })
	conn.startErr = errors.New("ssh: rejected: administratively prohibited")
	_, err := client.Dial(context.Background(), client.Config{Exec: conn, SentinelTTL: time.Second})
	if !errors.Is(err, client.ErrExecForbidden) {
		t.Fatalf("want ErrExecForbidden, got %v", err)
	}
}

// TestDialAndCallRoundTrip drives the client against the REAL host over
// io.Pipe: hello, sentinel, hello-ok, then a request/response — the actual
// protocol implementation, both halves.
func TestDialAndCallRoundTrip(t *testing.T) {
	conn := newFakeConn(hostPeer("testhash", stubService{}))
	c, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	if got := c.InstanceID(); got != "instance-1" {
		t.Fatalf("InstanceID = %q, want %q", got, "instance-1")
	}

	var got string
	if err := c.Call(context.Background(), "stub", "ping", pingParams{Msg: "hello helper"}, &got); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if got != "hello helper" {
		t.Fatalf("Call result = %q, want %q", got, "hello helper")
	}
}

// TestEveryCallLogsTheSameCorrOnBothSides is D26 end to end over the real
// host: the backend's log line for one operation and the helper's log line
// for the same operation carry the SAME correlation id — one trace across
// the two hops (nocx-if6: "the moment there are two hops a log line
// without correlation is useless").
func TestEveryCallLogsTheSameCorrOnBothSides(t *testing.T) {
	var hostLog, clientLog bytes.Buffer
	hostLogger := slog.New(slog.NewTextHandler(&hostLog, nil))
	clientLogger := slog.New(slog.NewTextHandler(&clientLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
	conn := newFakeConn(func(in io.Reader, out io.Writer) int {
		h := host.New(in, out, "testhash", "instance-1", hostLogger)
		h.Register(stubService{})
		if err := h.Serve(context.Background()); err != nil {
			return 1
		}
		return 0
	})
	c, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash",
		SentinelTTL: time.Second, Log: clientLogger,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	// Call reads its logger from ctx (log.From, nocx-n14oo.9), not from
	// Config.Log — Config.Log only seeds the client's own background pumps
	// (client.go's own doc). A caller that wants its D26 correlation line on
	// a particular sink carries that logger in the ctx it calls with, the
	// same way a production caller's ctx carries the composition root's.
	ctx := nocxlog.WithLogger(context.Background(), nocxlog.NewSlogAdapter(clientLogger))
	var got string
	if err := c.Call(ctx, "stub", "ping", pingParams{Msg: "hi"}, &got); err != nil {
		t.Fatalf("Call: %v", err)
	}
	clientCorr := logCorr(t, clientLog.String())
	hostCorr := logCorr(t, hostLog.String())
	if clientCorr == "" || hostCorr == "" {
		t.Fatalf("corr missing: backend logged %q, helper logged %q", clientCorr, hostCorr)
	}
	if clientCorr != hostCorr {
		t.Fatalf("corr differs across the hops: backend logged %q, helper logged %q", clientCorr, hostCorr)
	}
}

// logCorr extracts the first corr=<value> from a text-handler log line.
func logCorr(t *testing.T, s string) string {
	t.Helper()
	const key = "corr="
	i := strings.Index(s, key)
	if i < 0 {
		return ""
	}
	rest := s[i+len(key):]
	if end := strings.IndexAny(rest, " \n\t"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// TestCallRefusalSurfacesTheHelpersError: a service refusal is a wire fact
// with a code and a message; the caller must receive both, and must be able
// to tell a refusal from a transport loss.
func TestCallRefusalSurfacesTheHelpersError(t *testing.T) {
	conn := newFakeConn(hostPeer("testhash", stubService{}))
	c, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	var out string
	err = c.Call(context.Background(), "stub", "nope", pingParams{}, &out)
	if err == nil {
		t.Fatal("want a refusal error, got nil")
	}
	var refusal *client.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("want *RefusalError, got %T: %v", err, err)
	}
	if refusal.Code != proto.ErrCodeUnknownOp {
		t.Fatalf("Code = %q, want %q", refusal.Code, proto.ErrCodeUnknownOp)
	}
	if errors.Is(err, client.ErrLost) {
		t.Fatal("a refusal must not read as transport loss")
	}
}

// TestCallFailsOnTransportLoss: a request in flight when the transport dies
// fails with a loss error the caller can distinguish from a refusal, and the
// client's Done closes. The peer answers the hello and then withholds the
// response, so the Call is genuinely waiting when the transport dies under
// it.
func TestCallFailsOnTransportLoss(t *testing.T) {
	conn := newFakeConn(helloOKPeer("testhash", ""))
	c, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	errCh := make(chan error, 1)
	go func() {
		var out string
		errCh <- c.Call(context.Background(), "stub", "ping", pingParams{Msg: "x"}, &out)
	}()

	conn.lose(errors.New("connection reset by peer"))
	select {
	case err := <-errCh:
		if !errors.Is(err, client.ErrLost) {
			t.Fatalf("in-flight Call: want ErrLost, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight Call did not fail on transport loss")
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not close on transport loss")
	}
}

// writeFails is a lane whose frames start failing on demand, so a test can
// make the WRITE the first observer of a dead helper instead of racing the
// read pump for the same event. Everything else is the fake it wraps.
type writeFails struct {
	lane   *fakeConn
	mu     sync.Mutex
	broken bool
}

func (w *writeFails) breakWrites() {
	w.mu.Lock()
	w.broken = true
	w.mu.Unlock()
}

func (w *writeFails) Stdin() io.WriteCloser { return w }
func (w *writeFails) Stdout() io.Reader     { return w.lane.Stdout() }
func (w *writeFails) Stderr() io.Reader     { return w.lane.Stderr() }
func (w *writeFails) Start(command string) error {
	return w.lane.Start(command)
}
func (w *writeFails) Wait() (int, error)    { return w.lane.Wait() }
func (w *writeFails) Done() <-chan struct{} { return w.lane.Done() }
func (w *writeFails) LostErr() error        { return w.lane.LostErr() }
func (w *writeFails) Close() error          { return w.lane.Close() }

func (w *writeFails) Write(p []byte) (int, error) {
	w.mu.Lock()
	broken := w.broken
	w.mu.Unlock()
	if broken {
		return 0, syscall.EPIPE
	}
	return w.lane.stdin.Write(p)
}

// TestCallWhoseFrameCannotBeWrittenIsATransportLoss (nocx-ouru5.1.8): the
// write is the first half of a call, and it can be the thing that discovers a
// dead helper. The peer is gone but the read pump has not necessarily said so
// yet, which is the ordinary way a released daemon is found out: the write
// fails with EPIPE while nothing has reported the loss.
//
// That is a LOST TRANSPORT, not a refused operation. The frame never reached
// the helper, so the caller may ask again — internal/app's local helper opener
// retries exactly ErrLost and gave up instead — and the connection is gone for
// every pane riding it, so it is marked lost here rather than left in place for
// the next caller to trip over. A pane whose shell never started, behind an
// error card, is what that produced: a replacement tab with no composer.
func TestCallWhoseFrameCannotBeWrittenIsATransportLoss(t *testing.T) {
	lane := &writeFails{lane: newFakeConn(helloOKPeer("testhash", ""))}
	c, err := client.Dial(context.Background(), client.Config{
		Exec: lane, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	// From here on the wire takes nothing; the read side stays open, so the
	// write is the first and only observer of this loss.
	lane.breakWrites()

	err = c.Call(context.Background(), "stub", "ping", pingParams{Msg: "x"}, nil)
	if !errors.Is(err, client.ErrLost) {
		t.Fatalf("a frame that could not be written is a lost transport, got %v", err)
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("Done stayed open after a frame could not be written")
	}
	if c.LostErr() == nil {
		t.Fatal("LostErr did not name the write's cause")
	}
}

type cancelWhileEncoding struct{ cancel context.CancelFunc }

func (p cancelWhileEncoding) MarshalJSON() ([]byte, error) {
	p.cancel()
	return []byte("{}"), nil
}

func TestCancelledCallDoesNotWriteARequest(t *testing.T) {
	lane := &writeFails{lane: newFakeConn(helloOKPeer("testhash", ""))}
	c, err := client.Dial(t.Context(), client.Config{
		Exec: lane, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	lane.breakWrites()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = c.CallCancellableRead(ctx, "stub", "ping", cancelWhileEncoding{cancel}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("CallCancellableRead = %v, want cancellation before writing", err)
	}
	select {
	case <-c.Done():
		t.Fatal("the cancelled call attempted to write to the helper")
	default:
	}
}

// TestAClientWhoseTransportIsLostEndsItsLane (nocx-ouru5.1.8): a client whose
// transport is lost has no use for its lane, and until this the lane outlived
// it. Done closing used to mean the CARRIER had already ended, so every caller
// that answered it by forgetting the client forgot a lane that was dead
// anyway; a frame that could not be written broke that, because the write is
// now a loss's observer while the lane's read side is still perfectly alive.
//
// The lane here fails writes on demand and keeps its read side open, so the
// loss has exactly one observer — and the peer at the other end must still be
// ended by the client that dropped the wire, or the process behind a lane
// nobody owns serves a connection nobody will ever ask anything of again.
func TestAClientWhoseTransportIsLostEndsItsLane(t *testing.T) {
	lane := &writeFails{lane: newFakeConn(helloOKPeer("testhash", ""))}
	c, err := client.Dial(context.Background(), client.Config{
		Exec: lane, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	lane.breakWrites()

	if err := c.Call(context.Background(), "stub", "ping", pingParams{Msg: "x"}, nil); !errors.Is(err, client.ErrLost) {
		t.Fatalf("a frame that could not be written is a lost transport, got %v", err)
	}
	// A BOUND ON A HANG, not a duration the assertion depends on: the client
	// closes the lane before Call returns, and the peer's exit is the event
	// this waits for.
	select {
	case <-lane.lane.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the lane a lost client rode never ended: its peer is still serving a connection no caller can reach")
	}
}

// blockUntilCancelledService blocks its one op until the request context is
// cancelled, so a test can observe that a cancel frame reached the host and
// was honoured — the remote half of D10.
type blockUntilCancelledService struct {
	started   chan struct{}
	cancelled chan struct{}
}

func (s *blockUntilCancelledService) Name() string  { return "block" }
func (s *blockUntilCancelledService) Ops() []string { return []string{"wait"} }
func (s *blockUntilCancelledService) ParamsSchema(op string) *host.Schema {
	return host.SchemaFor(struct{}{})
}

func (s *blockUntilCancelledService) Call(ctx context.Context, op string, params json.RawMessage) (any, error) {
	close(s.started)
	<-ctx.Done()
	close(s.cancelled)
	return nil, ctx.Err()
}

// TestCallSendsCancelOnContextCancellation is D10's client half: a caller
// that gives up on a read must tell the helper, or git keeps running on the
// remote host. The wire cancel names the in-flight request; the host
// cancels its request context — observed here through a service that blocks
// until that context dies. Abandoning the wait client-side could never
// promise the remote stop; the cancel frame is the promise.
func TestCallSendsCancelOnContextCancellation(t *testing.T) {
	svc := &blockUntilCancelledService{started: make(chan struct{}), cancelled: make(chan struct{})}
	conn := newFakeConn(hostPeer("testhash", svc))
	c, err := client.Dial(context.Background(), client.Config{
		Exec: conn, Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	callDone := make(chan error, 1)
	go func() { callDone <- c.Call(ctx, "block", "wait", nil, nil) }()

	<-svc.started
	cancel()
	if err := <-callDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Call returned %v, want context.Canceled", err)
	}
	select {
	case <-svc.cancelled:
		// The host cancelled the request context: the cancel frame crossed
		// the wire and named the in-flight request.
	case <-time.After(5 * time.Second):
		t.Fatal("the request context on the host was never cancelled — no cancel frame arrived")
	}
}

// spawnReplyGate holds a response after the host has started writing it.
// Cancellation sent at this point cannot withdraw the host's answer.
type spawnReplyGate struct {
	io.Writer
	writing chan struct{}
	release chan struct{}
}

func (g spawnReplyGate) Write(p []byte) (int, error) {
	if len(p) != 0 && p[0] == byte(proto.TypeResponse) {
		close(g.writing)
		<-g.release
	}
	return g.Writer.Write(p)
}

type spawnReplyService struct{ op string }

func (s spawnReplyService) Name() string  { return proto.ServiceSession }
func (s spawnReplyService) Ops() []string { return []string{s.op} }
func (s spawnReplyService) ParamsSchema(string) *host.Schema {
	if s.op == proto.OpSpawnSSH {
		return host.SchemaFor(proto.SSHSpawnParams{})
	}
	return host.SchemaFor(proto.SpawnParams{})
}

func (s spawnReplyService) Call(context.Context, string, json.RawMessage) (any, error) {
	return proto.SpawnResult{Entry: proto.SessionEntry{
		Session: proto.HostSessionID{Session: "late-shell", Generation: "owner"},
	}}, nil
}

type cancelWatchingWriter struct {
	io.WriteCloser
	cancelled chan struct{}
}

func (w cancelWatchingWriter) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	if len(p) != 0 && p[0] == byte(proto.TypeCancel) {
		close(w.cancelled)
	}
	return n, err
}

func TestSpawnReturnsAnAnswerAlreadyOnItsWayWhenCancelled(t *testing.T) {
	for _, op := range []string{proto.OpSpawn, proto.OpSpawnSSH} {
		t.Run(op, func(t *testing.T) {
			writing, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			releaseReply := func() { unblock.Do(func() { close(release) }) }
			defer releaseReply()
			peer := hostPeer("testhash", spawnReplyService{op: op})
			conn := newFakeConn(func(in io.Reader, out io.Writer) int {
				return peer(in, spawnReplyGate{Writer: out, writing: writing, release: release})
			})
			cancelled := make(chan struct{})
			conn.stdin = cancelWatchingWriter{WriteCloser: conn.stdin, cancelled: cancelled}
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			c, err := client.Dial(ctx, client.Config{Exec: conn, ExpectHash: "testhash", SentinelTTL: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })

			spawnCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			type outcome struct {
				entry client.SessionEntry
				err   error
			}
			answer := make(chan outcome, 1)
			go func() {
				var entry client.SessionEntry
				var err error
				if op == proto.OpSpawnSSH {
					entry, err = c.SpawnSSH(spawnCtx, proto.SSHSpawnParams{})
				} else {
					entry, err = c.Spawn(spawnCtx, proto.SpawnParams{})
				}
				answer <- outcome{entry, err}
			}()
			select {
			case <-writing:
			case <-ctx.Done():
				t.Fatal("helper never started writing the spawn answer")
			}
			cancel()
			select {
			case <-cancelled:
			case <-ctx.Done():
				t.Fatal("client never sent cancellation")
			}
			releaseReply()
			select {
			case got := <-answer:
				if got.err != nil || got.entry.HostSessionID.Session != "late-shell" {
					t.Fatalf("caller lost the session needed for rollback: %+v, %v", got.entry, got.err)
				}
			case <-ctx.Done():
				t.Fatal("spawn did not settle")
			}
		})
	}
}
