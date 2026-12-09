package toolendpoint

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/coordinator"
)

type testPeers struct {
	uid uint32
	pid int
	err error
}

func (p testPeers) PeerUID(*net.UnixConn) (uint32, error) { return p.uid, p.err }
func (p testPeers) PeerPID(*net.UnixConn) (int, error)    { return p.pid, p.err }

type testOwner struct{ uid uint32 }

func (o testOwner) OwnerUID(string) (uint32, error) { return o.uid, nil }

type testContextKey struct{}

// testAdmissionSession is the session a fake authorizer publishes under when
// the test did not name one. The endpoint grants nothing it cannot attribute to
// an interval — a connection with no session is one no retirement could close —
// so a fake that admitted without naming one would be exercising a connection
// the product refuses.
const testAdmissionSession = "session-test"

// testAdmissionEpoch is the interval a fake publishes under unless the test is
// about a retired one, which it names itself.
const testAdmissionEpoch AdmissionEpoch = 1

type testAuthorizer struct {
	mu        sync.Mutex
	peer      Peer
	calls     int
	inv       assistant.ToolInvocation
	err       error
	release   func()
	invoked   chan struct{}
	sessionID string
	// epoch is the interval this fake publishes under. Zero means the first,
	// which is what every test that is not about a retirement wants.
	epoch AdmissionEpoch
}

func (a *testAuthorizer) SessionForPeer(Peer) (string, bool) {
	return a.sessionID, a.sessionID != ""
}

func (a *testAuthorizer) Admit(peer Peer, publish func(session string, epoch AdmissionEpoch) bool) (assistant.ToolInvocation, func(), error) {
	a.mu.Lock()
	a.peer = peer
	a.calls++
	inv := a.inv
	err := a.err
	release := a.release
	epoch := a.epoch
	a.mu.Unlock()
	if a.invoked != nil {
		select {
		case a.invoked <- struct{}{}:
		default:
		}
	}
	if err == nil && release == nil {
		release = func() {}
	}
	if err != nil {
		return inv, release, err
	}
	// A granted admission is a PUBLISHED one: the endpoint serves nothing it
	// did not record, so a fake that returned here without publishing would be
	// refused rather than admitted.
	if epoch == 0 {
		epoch = testAdmissionEpoch
	}
	if inv.RunContext.Session == "" {
		inv.RunContext.Session = testAdmissionSession
	}
	if !publish(inv.RunContext.Session, epoch) {
		return assistant.ToolInvocation{}, nil, ErrNotEnrolled
	}
	return inv, release, nil
}

func (a *testAuthorizer) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

type testDispatcher struct {
	mu        sync.Mutex
	calls     []assistant.ToolInvocation
	out       string
	err       error
	started   chan struct{}
	cancelled chan struct{}
	release   <-chan struct{}
}

func (d *testDispatcher) Dispatch(inv assistant.ToolInvocation) (string, error) {
	d.mu.Lock()
	d.calls = append(d.calls, inv)
	out, err := d.out, d.err
	d.mu.Unlock()
	if d.started != nil {
		close(d.started)
		select {
		case <-inv.Context.Done():
			close(d.cancelled)
		case <-d.release:
		}
		<-d.release
	}
	return out, err
}

// Catalogue makes the fake carry the capability New now requires. It answers
// the empty catalogue rather than a canned list: the tests around it are about
// dispatch, framing and refusal, and a fake that invented tools would let one
// of them pass on a surface the real dispatcher never offers.
func (d *testDispatcher) Catalogue(content.Grant) []agenttools.Tool { return nil }

// lastInvocation is what the endpoint handed the dispatcher, for the tests
// that assert about the CONTEXT rather than about the answer.
func (d *testDispatcher) lastInvocation() assistant.ToolInvocation {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) == 0 {
		return assistant.ToolInvocation{}
	}
	return d.calls[len(d.calls)-1]
}

func (d *testDispatcher) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

type observationSink struct {
	events chan Observation
}

func (s observationSink) Observe(observation Observation) {
	s.events <- observation
}

func endpointConfig(t *testing.T, auth *testAuthorizer, dispatch *testDispatcher) Config {
	t.Helper()
	return Config{
		Dir:      t.TempDir(),
		Peers:    testPeers{uid: 1000, pid: 1234},
		Owner:    testOwner{uid: 1000},
		SelfUID:  1000,
		Auth:     auth,
		Dispatch: dispatch,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func startEndpoint(t *testing.T, cfg Config) *Endpoint {
	t.Helper()
	ep, err := New(cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := ep.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(func() { _ = ep.Close() })
	return ep
}

func readResponse(t *testing.T, conn net.Conn) rpcResponse {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatalf("SetReadDeadline() error = %v", err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var response rpcResponse
	if err := json.Unmarshal(line, &response); err != nil {
		t.Fatalf("decode response %q: %v", line, err)
	}
	return response
}

func dialEndpoint(t *testing.T, ep *Endpoint) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", ep.SocketPath())
	if err != nil {
		t.Fatalf("dial endpoint: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestNewRejectsMissingAuthorizerOrDispatcher(t *testing.T) {
	dispatch := &testDispatcher{}
	auth := &testAuthorizer{}
	for name, cfg := range map[string]Config{
		"authorizer": endpointConfig(t, nil, dispatch),
		"dispatcher": endpointConfig(t, auth, nil),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New(cfg); err == nil {
				t.Fatal("New() succeeded with a nil required dependency")
			}
		})
	}
}

func TestEndpointDispatchesWithAuthorizerInvocationAndAtomicSocket(t *testing.T) {
	auth := &testAuthorizer{inv: assistant.ToolInvocation{Context: context.WithValue(context.Background(), testContextKey{}, "bound")}}
	dispatch := &testDispatcher{out: `{"held":[]}`}
	ep := startEndpoint(t, endpointConfig(t, auth, dispatch))

	info, err := os.Stat(ep.SocketPath())
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o, want 600", info.Mode().Perm())
	}

	conn := dialEndpoint(t, ep)
	request := `{"jsonrpc":"2.0","id":"request-1","method":"workers.holdings","params":{"sessionId":"some-other-session"}}` + "\n"
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write request: %v", err)
	}
	response := readResponse(t, conn)
	if response.Error != nil {
		t.Fatalf("response error = %+v", response.Error)
	}
	if string(response.ID) != `"request-1"` || string(response.Result) != `{"held":[]}` {
		t.Fatalf("response = %+v, want request id and result", response)
	}
	if dispatch.callCount() != 1 {
		t.Fatalf("dispatch calls = %d, want 1", dispatch.callCount())
	}
	dispatch.mu.Lock()
	inv := dispatch.calls[0]
	dispatch.mu.Unlock()
	if inv.Method != "workers.holdings" || string(inv.RawParams) != `{"sessionId":"some-other-session"}` {
		t.Fatalf("invocation = %+v, want method and untouched params", inv)
	}
	if inv.Context == nil || inv.Context.Value(testContextKey{}) != "bound" {
		t.Fatal("endpoint did not preserve authorizer context")
	}
	auth.mu.Lock()
	gotPeer := auth.peer
	auth.mu.Unlock()
	if gotPeer != (Peer{UID: 1000, PID: 1234}) {
		t.Fatalf("authorizer peer = %+v, want uid and pid", gotPeer)
	}
}

func nextObservation(t *testing.T, sink observationSink) Observation {
	t.Helper()
	select {
	case observation := <-sink.events:
		return observation
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for endpoint observation")
		return Observation{}
	}
}

func TestEndpointObservesAdmissionAndCatalogue(t *testing.T) {
	sink := observationSink{events: make(chan Observation, 2)}
	auth := &testAuthorizer{inv: assistant.ToolInvocation{
		RunContext: agenttools.RunContext{Session: "session-1"},
	}}
	dispatch := &testDispatcher{}
	cfg := endpointConfig(t, auth, dispatch)
	cfg.Observer = sink
	ep := startEndpoint(t, cfg)
	conn := dialEndpoint(t, ep)
	if _, err := io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"tools.catalogue","params":{}}`+"\n"); err != nil {
		t.Fatalf("write catalogue request: %v", err)
	}
	if response := readResponse(t, conn); response.Error != nil {
		t.Fatalf("catalogue response error = %+v", response.Error)
	}
	admitted := nextObservation(t, sink)
	if admitted.Kind != ObservationAdmitted || admitted.SessionID != "session-1" {
		t.Fatalf("admission observation = %+v", admitted)
	}
	catalogue := nextObservation(t, sink)
	if catalogue.Kind != ObservationCatalogue || catalogue.SessionID != "session-1" {
		t.Fatalf("catalogue observation = %+v", catalogue)
	}
	select {
	case extra := <-sink.events:
		t.Fatalf("unexpected extra observation = %+v", extra)
	default:
	}
}

func TestEndpointObservesNamedRefusal(t *testing.T) {
	sink := observationSink{events: make(chan Observation, 1)}
	auth := &testAuthorizer{err: ErrSessionCallerActive, sessionID: "session-1"}
	cfg := endpointConfig(t, auth, &testDispatcher{})
	cfg.Observer = sink
	ep := startEndpoint(t, cfg)
	conn := dialEndpoint(t, ep)
	_ = conn
	observation := nextObservation(t, sink)
	if observation.Kind != ObservationRefusal || observation.SessionID != "session-1" {
		t.Fatalf("refusal observation = %+v", observation)
	}
	// What the refusal is about, not its exact prose: the sentence is written
	// for an agent to act on and may be improved, while the fact it reports
	// must not drift. errors_test.go pins the vocabulary itself.
	if !strings.Contains(observation.Reason, "still running") {
		t.Fatalf("refusal reason = %q, want it to name the call already in flight", observation.Reason)
	}
}

func TestEndpointCloseWaitsForAHandlerAfterReadError(t *testing.T) {
	releaseHandler := make(chan struct{})
	dispatchStarted := make(chan struct{})
	dispatchCanceled := make(chan struct{})
	dispatch := &testDispatcher{
		out:       `{"held":[]}`,
		started:   dispatchStarted,
		cancelled: dispatchCanceled,
		release:   releaseHandler,
	}
	releaseAdmission := make(chan struct{})
	auth := &testAuthorizer{release: func() { close(releaseAdmission) }}
	ep := startEndpoint(t, endpointConfig(t, auth, dispatch))
	conn := dialEndpoint(t, ep)
	if _, err := io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"workers.holdings","params":{}}`+"\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	select {
	case <-dispatchStarted:
	case <-time.After(time.Second):
		t.Fatal("dispatcher did not start")
	}

	_ = conn.Close()
	select {
	case <-dispatchCanceled:
	case <-time.After(time.Second):
		t.Fatal("read error did not cancel the in-flight handler")
	}
	select {
	case <-releaseAdmission:
		t.Fatal("admission released before the in-flight handler settled")
	default:
	}
	ep.mu.Lock()
	tracked := len(ep.conns)
	ep.mu.Unlock()
	if tracked == 0 {
		t.Fatal("endpoint stopped tracking the connection before its handler settled")
	}

	closed := make(chan struct{})
	go func() {
		_ = ep.Close()
		close(closed)
	}()
	close(releaseHandler)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("endpoint Close did not wait for the handler to settle")
	}
	select {
	case <-releaseAdmission:
	case <-time.After(time.Second):
		t.Fatal("admission release did not follow handler settlement")
	}
}

func TestEndpointRefusesMalformedOversizedUnknownAndNotification(t *testing.T) {
	tests := []struct {
		name string
		line string
		code int
	}{
		{name: "malformed", line: `{"jsonrpc":"2.0","id":1,"method":`, code: -32700},
		{name: "oversized", line: `{"jsonrpc":"2.0","id":1,"method":"workers.holdings","params":{"x":"` + strings.Repeat("x", 1<<20) + `"}}"`, code: -32600},
		{name: "unknown method", line: `{"jsonrpc":"2.0","id":1,"method":"workers.nope","params":{}}`, code: -32601},
		{name: "notification", line: `{"jsonrpc":"2.0","method":"workers.holdings","params":{}}`, code: -32600},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			auth := &testAuthorizer{}
			dispatch := &testDispatcher{err: assistant.ErrUnknownMethod}
			ep := startEndpoint(t, endpointConfig(t, auth, dispatch))
			conn := dialEndpoint(t, ep)
			if _, err := io.WriteString(conn, tc.line+"\n"); err != nil && tc.name != "oversized" {
				t.Fatalf("write request: %v", err)
			}
			response := readResponse(t, conn)
			if response.Error == nil || response.Error.Code != tc.code {
				t.Fatalf("response error = %+v, want code %d", response.Error, tc.code)
			}
			if tc.name != "unknown method" && dispatch.callCount() != 0 {
				t.Fatalf("dispatch calls = %d, want 0", dispatch.callCount())
			}
			if tc.name == "unknown method" && dispatch.callCount() != 1 {
				t.Fatalf("dispatch calls = %d, want 1", dispatch.callCount())
			}
		})
	}
}

func TestEndpointReturnsNamedDispatchRefusalInsteadOfInternalError(t *testing.T) {
	const cause = "workers.spawn: the coordinator's pane has no recorded directory, so there is no repository to create a worktree from"
	dispatch := &testDispatcher{err: &assistant.DispatchRefusalError{Method: "workers.spawn", Reason: cause}}
	ep := startEndpoint(t, endpointConfig(t, &testAuthorizer{}, dispatch))
	conn := dialEndpoint(t, ep)
	if _, err := io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"workers.spawn","params":{}}`+"\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	response := readResponse(t, conn)
	if response.Error == nil || response.Error.Code != rpcDomainError || response.Error.Message == "internal error" {
		t.Fatalf("response error = %+v, want classified request refusal", response.Error)
	}
	if !strings.Contains(response.Error.Data.Reason, "no repository") {
		t.Fatalf("response reason = %q, want no repository", response.Error.Data.Reason)
	}
}

func TestEndpointMapsDispatcherRefusalsToJSONRPC(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
	}{
		{name: "invalid params", err: assistant.ErrInvalidParams, code: -32602},
		{name: "unreachable", err: assistant.ErrUnreachableMethod, code: -32000},
		{name: "invalid result", err: assistant.ErrInvalidResult, code: -32000},
		{name: "canceled", err: context.Canceled, code: -32000},
		{name: "deadline exceeded", err: context.DeadlineExceeded, code: -32000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dispatch := &testDispatcher{err: tc.err}
			ep := startEndpoint(t, endpointConfig(t, &testAuthorizer{}, dispatch))
			conn := dialEndpoint(t, ep)
			if _, err := io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"workers.holdings","params":{}}`+"\n"); err != nil {
				t.Fatalf("write request: %v", err)
			}
			response := readResponse(t, conn)
			if response.Error == nil || response.Error.Code != tc.code {
				t.Fatalf("response error = %+v, want code %d", response.Error, tc.code)
			}
		})
	}
}

// A cancelled dispatch is classified, not "unclassified" (nocx-uhii1): that
// log line is reserved for a dispatch failure rpcErrorFor could not name, and
// the endpoint now names this one.
func TestEndpointBusyShellIsClassifiedWithoutUnclassifiedLog(t *testing.T) {
	const cause = "the shell is not at a ready prompt, so the command was not sent — a previous command still owns this session"
	var logs strings.Builder
	cfg := endpointConfig(t, &testAuthorizer{}, &testDispatcher{err: errors.New("run: the renderer could not run the command: run: " + cause)})
	cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	ep := startEndpoint(t, cfg)
	conn := dialEndpoint(t, ep)
	if _, err := io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"session.run","params":{}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	response := readResponse(t, conn)
	if response.Error == nil || response.Error.Code != rpcDomainError || !strings.Contains(response.Error.Data.Reason, cause) {
		t.Fatalf("busy shell response = %+v", response.Error)
	}
	if strings.Contains(logs.String(), "unclassified dispatch failure") {
		t.Fatalf("busy shell logged as unclassified: %s", logs.String())
	}
}

func TestEndpointDoesNotLogACancelledCallAsUnclassified(t *testing.T) {
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(err.Error(), func(t *testing.T) {
			var logs strings.Builder
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			dispatch := &testDispatcher{err: err}
			cfg := endpointConfig(t, &testAuthorizer{}, dispatch)
			cfg.Logger = logger
			ep := startEndpoint(t, cfg)
			conn := dialEndpoint(t, ep)
			if _, writeErr := io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"workers.holdings","params":{}}`+"\n"); writeErr != nil {
				t.Fatalf("write request: %v", writeErr)
			}
			response := readResponse(t, conn)
			if response.Error == nil || response.Error.Code == rpcInternalError {
				t.Fatalf("response error = %+v, want a classified (non-internal) error", response.Error)
			}
			if strings.Contains(logs.String(), "unclassified dispatch failure") {
				t.Fatalf("log still reports this cancellation as unclassified: %q", logs.String())
			}
		})
	}
}

func TestEndpointRefusesPeerBeforeParsing(t *testing.T) {
	cases := []struct {
		name   string
		peer   testPeers
		reason string
	}{
		{name: "credentials unavailable", peer: testPeers{err: errors.New("no credentials")}, reason: "peer credentials unavailable"},
		{name: "foreign uid", peer: testPeers{uid: 2000, pid: 1234}, reason: "peer uid is not permitted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			auth := &testAuthorizer{}
			dispatch := &testDispatcher{}
			cfg := endpointConfig(t, auth, dispatch)
			cfg.Peers = tc.peer
			ep := startEndpoint(t, cfg)
			conn := dialEndpoint(t, ep)
			// The refusal happens on connect, before a byte is read, so the
			// server may already have answered and closed by the time this
			// write reaches it — a broken pipe here is the endpoint behaving
			// correctly, not a failure. The payload is sent only to prove it is
			// never parsed; what is under test is the response below and the
			// untouched auth and dispatch counters, both of which hold whether
			// or not the bytes land.
			_, _ = io.WriteString(conn, `not JSON and contains secret task text`+"\n")
			response := readResponse(t, conn)
			if response.Error == nil || !strings.Contains(response.Error.Message, tc.reason) {
				t.Fatalf("response error = %+v, want %q", response.Error, tc.reason)
			}
			if auth.callCount() != 0 || dispatch.callCount() != 0 {
				t.Fatalf("peer refusal reached auth=%d or dispatch=%d", auth.callCount(), dispatch.callCount())
			}
		})
	}
}

func TestEndpointDoesNotLogRequestPayloads(t *testing.T) {
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	auth := &testAuthorizer{}
	dispatch := &testDispatcher{err: assistant.ErrInvalidParams}
	cfg := endpointConfig(t, auth, dispatch)
	cfg.Logger = logger
	ep := startEndpoint(t, cfg)
	conn := dialEndpoint(t, ep)
	secret := "task secret and message body"
	if _, err := io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"workers.holdings","params":{"message":"`+secret+`"}}`+"\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	_ = readResponse(t, conn)
	if strings.Contains(logs.String(), secret) {
		t.Fatalf("log contains request payload: %q", logs.String())
	}
}

func TestEndpointMapsAuthorizerRefusalWithoutDispatch(t *testing.T) {
	auth := &testAuthorizer{err: ErrNotEnrolled}
	dispatch := &testDispatcher{}
	ep := startEndpoint(t, endpointConfig(t, auth, dispatch))
	conn := dialEndpoint(t, ep)
	_, _ = io.WriteString(conn, `{"jsonrpc":"2.0","id":1,"method":"workers.holdings","params":{}}`+"\n")
	response := readResponse(t, conn)
	if response.Error == nil || response.Error.Code != rpcPeerRefused {
		t.Fatalf("response error = %+v, want peer refusal", response.Error)
	}
	if dispatch.callCount() != 0 {
		t.Fatalf("dispatch calls = %d, want 0", dispatch.callCount())
	}
}

var (
	_ coordinator.PeerCredentials = testPeers{}
	_ coordinator.PeerProcess     = testPeers{}
)

// TestNewRefusesADispatcherThatCannotEnumerateAGrant is the composition-time
// guard for the offer rule. A dispatcher that executes calls it cannot
// enumerate leaves the caller to guess its own eligibility, which is the
// opposite of "an unreachable tool is not offered"; discovering that on the
// first tools.catalogue would be a soft degrade with no product-visible sign.
func TestNewRefusesADispatcherThatCannotEnumerateAGrant(t *testing.T) {
	cfg := endpointConfig(t, &testAuthorizer{}, &testDispatcher{})
	cfg.Dispatch = dispatcherWithoutCatalogue{}
	if _, err := New(cfg); err == nil {
		t.Fatal("New accepted a dispatcher that cannot enumerate a grant")
	} else if !strings.Contains(err.Error(), "enumerate") {
		t.Fatalf("err = %v, want it to name what the dispatcher cannot do", err)
	}
}

// dispatcherWithoutCatalogue is a ToolDispatcher and nothing more: it can
// execute a call and cannot say which calls a grant admits.
type dispatcherWithoutCatalogue struct{}

func (dispatcherWithoutCatalogue) Dispatch(assistant.ToolInvocation) (string, error) {
	return "", nil
}
