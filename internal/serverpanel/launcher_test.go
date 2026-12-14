package serverpanel_test

// THE LAUNCHER'S RULES, asserted without a davish on the machine (ADR-5pfm5ste).
//
// Every test here is a rule from davish's own docs: the directory is 0700, the
// socket is 0600, the token is 64 hex characters and is CONSUMED by the
// handshake, one child per frame, a second line on stdout is a refusal, and
// closing the frame ends the child rather than leaving it to run for nobody.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/serverpanel"
)

// fakeChild is a scripted davish: it writes one line and blocks until killed.
type fakeChild struct {
	stdout  io.ReadCloser
	killed  chan struct{}
	once    sync.Once
	closeFn func()
}

func (c *fakeChild) Stdout() io.ReadCloser {
	return c.stdout
}

func (c *fakeChild) Kill() error {
	c.once.Do(func() {
		// A killed child's pipe ends, exactly as a real process's stdout would:
		// the launcher's read must see EOF rather than wait for a writer that no
		// longer exists.
		if c.closeFn != nil {
			c.closeFn()
		}
		close(c.killed)
	})
	return nil
}

func (c *fakeChild) Wait() error {
	<-c.killed
	return nil
}

type spawner struct {
	mu         sync.Mutex
	argv       [][]string
	envs       [][]string
	lines      []string
	children   []*fakeChild
	delay      bool
	sockets    []net.Conn
	readers    []*json.Decoder
	socketMode os.FileMode
	dirMode    os.FileMode
}

// lastArgv is the argv of the most recent child, for a test that asks which
// executable a later bootstrap chose.
func (s *spawner) lastArgv() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.argv) == 0 {
		return nil
	}
	return s.argv[len(s.argv)-1]
}

func (s *spawner) spawn(_ context.Context, argv []string, env []string) (serverpanel.Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.argv = append(s.argv, argv)
	s.envs = append(s.envs, env)
	if s.delay {
		// A child that prints nothing and stays: the launcher must not wait for
		// it forever.
		pr, pw := io.Pipe()
		child := &fakeChild{stdout: pr, killed: make(chan struct{}), closeFn: func() { _ = pw.Close() }}
		s.children = append(s.children, child)
		return child, nil
	}
	socket := strings.TrimPrefix(env[0], "DAVISH_PANEL_SOCKET=")
	token := strings.TrimPrefix(env[1], "DAVISH_PANEL_TOKEN=")
	socketInfo, err := os.Stat(socket)
	if err != nil {
		return nil, err
	}
	dirInfo, err := os.Stat(strings.TrimSuffix(socket, "/bridge.sock"))
	if err != nil {
		return nil, err
	}
	s.socketMode, s.dirMode = socketInfo.Mode().Perm(), dirInfo.Mode().Perm()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(conn)
	var reply map[string]any
	err = json.NewEncoder(conn).Encode(map[string]any{"op": "hello", "version": "davish-panel-v8", "token": token})
	if err == nil {
		err = dec.Decode(&reply)
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if reply["op"] != "hello" || reply["version"] != "davish-panel-v8" || reply["hostKind"] != "ssh" || len(reply) != 3 {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected bridge handshake %v", reply)
	}
	s.sockets = append(s.sockets, conn)
	s.readers = append(s.readers, dec)

	line := "http://127.0.0.1:45678/boot\n"
	if len(s.lines) > 0 {
		line = s.lines[0]
		s.lines = s.lines[1:]
	}
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte(line))
	}()
	child := &fakeChild{stdout: pr, killed: make(chan struct{}), closeFn: func() { _ = pw.Close(); _ = conn.Close() }}
	s.children = append(s.children, child)
	return child, nil
}

type fakeBridge struct {
	answer   serverpanel.BridgeAnswer
	requests chan serverpanel.ExecRequest
}

func (*fakeBridge) HostKind() string { return "ssh" }

func (*fakeBridge) Done() <-chan struct{} { return nil }

func (b *fakeBridge) Exec(_ context.Context, req serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	if b.requests != nil {
		b.requests <- req
	}
	return b.answer
}

func launcher(t *testing.T, sp *spawner, br serverpanel.Bridge) *serverpanel.Source {
	t.Helper()
	src, err := serverpanel.New(serverpanel.Config{
		Executable: fixedExecutable("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return br },
		Spawn:      sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	return src
}

// bootstrap asks for one frame the way the transport does: a session, its
// module, the session host's label and the helper connection behind it.
func bootstrap(t *testing.T, src *serverpanel.Source, session, module, connection string) (string, string, error) {
	t.Helper()
	return src.Bootstrap(context.Background(), serverpanel.Request{
		SessionID:    session,
		Module:       module,
		Host:         "prod-eu-1",
		ConnectionID: connection,
		Owner:        7,
	})
}

func TestTheLauncherStartsOneChildPerFrame(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})

	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if reason != "" {
		t.Fatalf("a started frame answered with the reason %q", reason)
	}
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("the frame was handed %q, not the child's loopback URL", url)
	}

	if len(sp.argv) != 1 {
		t.Fatalf("children started = %d, want 1", len(sp.argv))
	}
	argv := sp.argv[0]
	want := []string{"panel", "--host", "prod-eu-1", "--module", "services", "--origin", "wails://localhost"}
	if strings.Join(argv[1:], " ") != strings.Join(want, " ") {
		t.Fatalf("argv = %v, want the contract's own arguments %v", argv, want)
	}

	env := sp.envs[0]
	if len(env) != 2 || !strings.HasPrefix(env[0], "DAVISH_PANEL_SOCKET=") ||
		!strings.HasPrefix(env[1], "DAVISH_PANEL_TOKEN=") {
		t.Fatal("the child must receive only its bridge socket and token")
	}
}

// The scheme is a launch parameter, and the launch input is the environment for
// a measured reason: davish's flag parser refuses a flag it does not know, so a
// child built before the theme existed would print its usage and exit. An
// environment variable it never reads is nothing at all, which is what keeps an
// older component framing exactly as it did before (ALX-3496).
func TestTheAppliedSchemeIsTheChildsLaunchParameter(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})

	_, reason, err := src.Bootstrap(context.Background(), serverpanel.Request{
		SessionID:    "session-1",
		Module:       "services",
		Host:         "prod-eu-1",
		ConnectionID: "conn-1",
		Owner:        7,
		Theme:        serverpanel.ThemeLight,
	})
	if err != nil || reason != "" {
		t.Fatalf("bootstrap answered (%q, %v), want a frame", reason, err)
	}

	var got []string
	for _, e := range sp.envs[0] {
		if strings.HasPrefix(e, "DAVISH_PANEL_THEME=") {
			got = append(got, e)
		}
	}
	if len(got) != 1 || got[0] != "DAVISH_PANEL_THEME=light" {
		t.Fatalf("the child's theme = %v, want exactly DAVISH_PANEL_THEME=light", got)
	}
}

// A window that names no scheme is not a window asking for the default one: the
// variable is absent, so an older renderer's frames behave as they always did.
func TestAFrameWithNoSchemeNamedSendsNoTheme(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})

	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	for _, e := range sp.envs[0] {
		if strings.HasPrefix(e, "DAVISH_PANEL_THEME=") {
			t.Fatalf("a frame that named no scheme was started with %q", e)
		}
	}
}

func TestTheFramesDirectoryAndSocketArePrivate(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})
	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	if sp.socketMode != 0o600 || sp.dirMode != 0o700 {
		t.Fatalf("modes before authentication = %o / %o, want 0600 / 0700", sp.socketMode, sp.dirMode)
	}
}

func TestTheLauncherReadsOnlyTheFirstLine(t *testing.T) {
	t.Parallel()
	// A live child keeps running after its URL, so there is no EOF to wait for:
	// the launcher takes the first line and never forwards the rest.
	sp := &spawner{lines: []string{"http://127.0.0.1:45678/boot\nextra output\n"}}
	src := launcher(t, sp, &fakeBridge{})

	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if reason != "" {
		t.Fatalf("a frame with a URL answered with the reason %q", reason)
	}
	if url != "http://127.0.0.1:45678/boot" {
		t.Fatalf("the launcher framed %q, want the first line only", url)
	}
}

func TestASecondBootstrapStartsASecondChild(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})

	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("first bootstrap: %v", err)
	}
	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	// One URL per page load: a reload asks again and gets a new child, because
	// the previous URL is spent.
	if len(sp.argv) != 2 {
		t.Fatalf("children started = %d, want 2 (one per frame)", len(sp.argv))
	}
}

func TestClosingTheLauncherEndsItsChildren(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src, err := serverpanel.New(serverpanel.Config{
		Executable: fixedExecutable("/usr/bin/davish"), Origin: "wails://localhost",
		BridgeFor: func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} }, Spawn: sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if err := src.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case <-sp.children[0].killed:
	case <-time.After(2 * time.Second):
		t.Fatal("the child outlived the launcher")
	}
}

func TestBridgeOverTheWireConformsToContract(t *testing.T) {
	t.Parallel()
	args := map[string]any{"argv": []string{"printf", "%s", "hello"}, "stdin": "aW5wdXQ="}
	invocation := serverpanel.ExecRequest{RequestID: 1, Argv: []string{"printf", "%s", "hello"}, Stdin: []byte("input")}
	result := serverpanel.BridgeAnswer{Exit: 1, Stdout: []byte("raw output"), Stderr: []byte("raw error")}
	resultFrame := map[string]any{"op": "exec", "id": float64(1), "exit": float64(1), "stdout": "cmF3IG91dHB1dA==", "stderr": "cmF3IGVycm9y"}
	errorFrame := func(reason string) map[string]any {
		return map[string]any{"op": "exec", "id": float64(1), "error": reason}
	}
	for _, tc := range []struct {
		name   string
		answer serverpanel.BridgeAnswer
		want   map[string]any
	}{
		{"result", result, resultFrame},
		{"truncated", serverpanel.BridgeAnswer{Stdout: make([]byte, 4<<20)}, errorFrame("output_truncated")},
		{"disconnected", serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}, errorFrame("disconnected")},
		{"unavailable", serverpanel.BridgeAnswer{Failure: serverpanel.FailureUtilityUnavailable}, errorFrame("utility_unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := &spawner{}
			requests := make(chan serverpanel.ExecRequest, 1)
			src := launcher(t, sp, &fakeBridge{answer: tc.answer, requests: requests})
			url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
			if err != nil || url == "" || reason != "" {
				t.Fatalf("bootstrap = (%q, %q, %v)", url, reason, err)
			}
			frame := map[string]any{"op": "exec", "id": 1, "args": args}
			if err := json.NewEncoder(sp.sockets[0]).Encode(frame); err != nil {
				t.Fatal(err)
			}
			var result map[string]any
			if err := sp.readers[0].Decode(&result); err != nil {
				t.Fatal(err)
			}
			validateBridgeFrame(t, result)
			if !reflect.DeepEqual(result, tc.want) {
				t.Fatalf("got %v, want %v", result, tc.want)
			}
			select {
			case req := <-requests:
				if !reflect.DeepEqual(req, invocation) {
					t.Fatalf("helper request = %+v, want %+v", req, invocation)
				}
			default:
				t.Fatal("the frame never reached the helper bridge")
			}
		})
	}
}

func TestASilentChildIsNotFramedForever(t *testing.T) {
	t.Parallel()
	sp := &spawner{delay: true}
	src := launcher(t, sp, &fakeBridge{})
	// The watchdog ends the wait; the frame answers why it never started.
	done := make(chan struct{})
	var url, reason string
	var answer error
	go func() {
		defer close(done)
		url, reason, answer = bootstrap(t, src, "session-1", "services", "conn-1")
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("a child that printed nothing held the frame past its bound")
	}
	// THE COPY IS INSTALLED (fixedExecutable answered a path), so this is a
	// START failure and must read as one: the reason "davish not installed"
	// would send the person back to the download they already completed.
	if answer == nil || url != "" || reason != "" {
		t.Fatalf("answered (%q, %q, %v), want the start error and no reason", url, reason, answer)
	}
}

// AN INSTALLED COPY THAT DOES NOT START IS A START FAILURE, NOT "NOT INSTALLED"
// (ALX-3371, found live by ALX-3291). The resolver answered a path, so the
// component is on the machine and verified; a reason saying it is not there
// sends the person back to the download offer, which downloads the same bytes
// and fails the same way, with nothing on screen to say what happened. The
// error is what the surface has a state for — "Could not open the panel".
func TestAnInstalledCopyThatDoesNotStartIsNotReportedAsMissing(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New(serverpanel.Config{
		Executable: fixedExecutable("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
		Spawn: func(context.Context, []string, []string) (serverpanel.Process, error) {
			return nil, errors.New("exec: davish is not executable")
		},
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	url, reason, startErr := bootstrap(t, src, "session-1", "services", "conn-1")
	if startErr == nil {
		t.Fatal("a child that did not start answered without an error")
	}
	if url != "" || reason != "" {
		t.Fatalf("answered (%q, %q, %v), want the start error and no reason", url, reason, startErr)
	}
}

func TestABuildWithNoDavishSaysSo(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New(serverpanel.Config{})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if url != "" || reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("answered (%q, %q), want the reason %q", url, reason, serverpanel.ReasonDavishNotInstalled)
	}
}

// handshakeSpawner is a davish that speaks the REAL order: it connects to the
// socket, sends `hello` v3 with the token it was handed, waits for the answer,
// and only then prints its bootstrap URL.
//
// This is the order `shady2k/davish@feat/panel-transport` implements,
// and it is why the launcher may not read stdout first: a child that is waiting
// for a handshake nobody answers never prints anything, so the frame would time
// out and the panel would say `davish not installed` on a machine that has it.
type handshakeSpawner struct {
	mode string // "" = the real hello; "unknown-member"; "huge-frame"
}

func (s *handshakeSpawner) spawn(_ context.Context, _ []string, env []string) (serverpanel.Process, error) {
	socket, token := "", ""
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "DAVISH_PANEL_SOCKET="); ok {
			socket = v
		}
		if v, ok := strings.CutPrefix(e, "DAVISH_PANEL_TOKEN="); ok {
			token = v
		}
	}
	pr, pw := io.Pipe()
	child := &fakeChild{stdout: pr, killed: make(chan struct{}), closeFn: func() { _ = pw.Close() }}
	go func() {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			_ = pw.Close()
			return
		}
		defer func() { _ = conn.Close() }()
		hello := `{"op":"hello","version":"davish-panel-v8","token":"` + token + `"}` + "\n"
		switch s.mode {
		case "v2":
			hello = `{"op":"hello","version":2,"token":"` + token + `"}` + "\n"
		case "early-foreign-url":
			hello = strings.Replace(hello, "davish-panel-v8", "davish-panel-v7", 1)
			_, _ = pw.Write([]byte("http://127.0.0.1:45678/boot\n"))
		case "foreign-version":
			hello = strings.Replace(hello, "davish-panel-v8", "davish-panel-v7", 1)
		case "wrong-token":
			hello = strings.Replace(hello, token, strings.Repeat("0", 64), 1)
		case "unknown-member":
			hello = `{"op":"hello","version":"davish-panel-v8","token":"` + token + `","extra":1}` + "\n"
		case "huge-frame":
			hello = `{"op":"hello","version":"davish-panel-v8","token":"` + token + `","pad":"` +
				strings.Repeat("x", 3<<20) + `"}` + "\n"
		}
		if _, writeErr := conn.Write([]byte(hello)); writeErr != nil {
			_ = pw.Close()
			return
		}
		// The child WAITS for the handshake answer, exactly as davish does.
		answer, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || !strings.Contains(answer, `"hello"`) {
			// No answer: the child gives up without printing its URL, which is
			// what a real davish does when the bridge does not greet it.
			_ = pw.Close()
			return
		}
		_, _ = pw.Write([]byte("http://127.0.0.1:45678/boot\n"))
		<-child.killed
	}()
	return child, nil
}

func TestTheChildHandshakesBeforeItPrintsItsURL(t *testing.T) {
	t.Parallel()
	sp := &handshakeSpawner{}
	src, err := serverpanel.New(serverpanel.Config{
		Executable: fixedExecutable("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
		Spawn:      sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if reason != "" || !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("answered (%q, %q), want the child's URL and no reason", url, reason)
	}
}

func TestTheLauncherRejectsV2BeforeReturningAURL(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"v2", "foreign-version", "wrong-token", "early-foreign-url"} {
		t.Run(mode, func(t *testing.T) {
			sp := &handshakeSpawner{mode: mode}
			src, err := serverpanel.New(serverpanel.Config{
				Executable: fixedExecutable("/usr/bin/davish"),
				Origin:     "wails://localhost",
				BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
				Spawn:      sp.spawn,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = src.Close() })
			url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
			// A NAMED PROTOCOL MISMATCH IS A REASON, EVERYTHING ELSE IS A START
			// FAILURE. "davish incompatible" is a fact about the copy on disk
			// that the surface has a sentence for; a child that authenticated
			// wrong is a launch that failed, and saying "not installed" would
			// offer a download for a component that was already downloaded.
			switch mode {
			case "wrong-token":
				if err == nil || url != "" || reason != "" {
					t.Fatalf("bootstrap = (%q, %q, %v), want the start error", url, reason, err)
				}
			default:
				if err != nil || url != "" || reason != serverpanel.ReasonDavishIncompatible {
					t.Fatalf("bootstrap = (%q, %q, %v), want %q before URL", url, reason, err, serverpanel.ReasonDavishIncompatible)
				}
			}
		})
	}
}

func TestAFrameWithAnUnknownMemberIsRefused(t *testing.T) {
	t.Parallel()
	sp := &handshakeSpawner{mode: "unknown-member"}
	src, err := serverpanel.New(serverpanel.Config{
		Executable: fixedExecutable("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
		Spawn:      sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	url, reason, answer := bootstrap(t, src, "session-1", "services", "conn-1")
	if answer == nil || url != "" || reason != "" {
		t.Fatalf("answered (%q, %q, %v): a frame the schema does not describe must not be framed", url, reason, answer)
	}
}

func TestAFrameOverItsBoundIsRefused(t *testing.T) {
	t.Parallel()
	sp := &handshakeSpawner{mode: "huge-frame"}
	src, err := serverpanel.New(serverpanel.Config{
		Executable: fixedExecutable("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
		Spawn:      sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	url, reason, answer := bootstrap(t, src, "session-1", "services", "conn-1")
	if answer == nil || url != "" || reason != "" {
		t.Fatalf("answered (%q, %q, %v): a frame over the bound must not be framed", url, reason, answer)
	}
}

func TestAFrameWithoutAHostIsNotStarted(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})
	_, _, err := src.Bootstrap(context.Background(), serverpanel.Request{
		SessionID: "session-1", Module: "services", Host: "", ConnectionID: "conn-1",
	})
	if err == nil {
		t.Fatal("a child was started with an empty --host, which davish exits on")
	}
	if len(sp.argv) != 0 {
		t.Fatalf("children started = %d, want none", len(sp.argv))
	}
}

func TestAnUnknownModuleIsRefused(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})
	if _, _, err := bootstrap(t, src, "session-1", "network", "conn-1"); err == nil {
		t.Fatal("an unknown module started a child")
	}
	if len(sp.argv) != 0 {
		t.Fatalf("children started = %d, want none", len(sp.argv))
	}
}

func validateBridgeFrame(t *testing.T, frame map[string]any) {
	t.Helper()
	if err := serverpanel.BridgeSchemaForTest(t).Validate(frame); err != nil {
		t.Fatal(err)
	}
}

type waitingBridge struct {
	started  chan struct{}
	stopped  chan struct{}
	hostDone <-chan struct{}
}

func (waitingBridge) HostKind() string { return "ssh" }

func (b waitingBridge) Done() <-chan struct{} { return b.hostDone }

func (b waitingBridge) Exec(ctx context.Context, _ serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	close(b.started)
	<-ctx.Done()
	close(b.stopped)
	return serverpanel.BridgeAnswer{Failure: serverpanel.FailureCancelled}
}

func TestClosingAFrameCancelsItsListing(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	br := waitingBridge{started: make(chan struct{}), stopped: make(chan struct{})}
	src := launcher(t, sp, br)
	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil || url == "" || reason != "" {
		t.Fatalf("bootstrap = (%q, %q, %v)", url, reason, err)
	}
	if err := json.NewEncoder(sp.sockets[0]).Encode(map[string]any{"op": "exec", "id": 1, "args": map[string]any{"argv": []string{"true"}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-br.started:
	case <-time.After(time.Second):
		t.Fatal("listing did not start")
	}
	src.CloseFrame(8, url)
	select {
	case <-sp.children[0].killed:
		t.Fatal("another window closed the frame")
	default:
	}
	src.CloseFrame(7, url)
	select {
	case <-br.stopped:
	case <-time.After(time.Second):
		t.Fatal("listing outlived its frame")
	}
}

func TestLosingTheBoundHelperRetiresTheFrame(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	hostDone := make(chan struct{})
	br := waitingBridge{started: make(chan struct{}), stopped: make(chan struct{}), hostDone: hostDone}
	src := launcher(t, sp, br)
	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil || url == "" || reason != "" {
		t.Fatalf("bootstrap = (%q, %q, %v)", url, reason, err)
	}
	if encodeErr := json.NewEncoder(sp.sockets[0]).Encode(map[string]any{"op": "exec", "id": 1, "args": map[string]any{"argv": []string{"true"}}}); encodeErr != nil {
		t.Fatal(encodeErr)
	}
	select {
	case <-br.started:
	case <-time.After(time.Second):
		t.Fatal("listing did not start")
	}
	close(hostDone)
	select {
	case <-br.stopped:
	case <-time.After(time.Second):
		t.Fatal("listing outlived its helper")
	}
	select {
	case <-sp.children[0].killed:
	case <-time.After(time.Second):
		t.Fatal("panel child outlived its helper")
	}
	url, reason, err = bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil || url != "" || reason != serverpanel.ReasonHelperRequired || len(sp.children) != 1 {
		t.Fatalf("bootstrap using a retired generation = (%q, %q, %v), children = %d", url, reason, err, len(sp.children))
	}
}

func TestEndingTheBoundSessionRetiresTheFrameWhileItsHelperStillServes(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	sessionDone := make(chan struct{})
	br := waitingBridge{started: make(chan struct{}), stopped: make(chan struct{}), hostDone: make(chan struct{})}
	src := launcher(t, sp, br)
	req := serverpanel.Request{
		SessionID: "session-1", SessionDone: sessionDone, Owner: 7,
		Host: "test-host", Module: "services", ConnectionID: "conn-1",
	}
	url, reason, err := src.Bootstrap(t.Context(), req)
	if err != nil || url == "" || reason != "" {
		t.Fatalf("bootstrap = (%q, %q, %v)", url, reason, err)
	}
	if encodeErr := json.NewEncoder(sp.sockets[0]).Encode(map[string]any{"op": "exec", "id": 1, "args": map[string]any{"argv": []string{"true"}}}); encodeErr != nil {
		t.Fatal(encodeErr)
	}
	select {
	case <-br.started:
	case <-time.After(time.Second):
		t.Fatal("listing did not start")
	}
	close(sessionDone)
	select {
	case <-br.stopped:
	case <-time.After(time.Second):
		t.Fatal("listing outlived its session")
	}
	select {
	case <-sp.children[0].killed:
	case <-time.After(time.Second):
		t.Fatal("panel child outlived its session")
	}
	url, reason, err = src.Bootstrap(t.Context(), req)
	if err != nil || url != "" || reason != serverpanel.ReasonHelperRequired || len(sp.children) != 1 {
		t.Fatalf("bootstrap for an ended session = (%q, %q, %v), children = %d", url, reason, err, len(sp.children))
	}
}

func TestLosingTheBoundHelperDuringBootstrapWithholdsTheURL(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	hostDone := make(chan struct{})
	src, err := serverpanel.New(serverpanel.Config{
		Executable: fixedExecutable("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor: func(context.Context, serverpanel.Request) serverpanel.Bridge {
			return waitingBridge{hostDone: hostDone}
		},
		Spawn: func(ctx context.Context, argv, env []string) (serverpanel.Process, error) {
			child, err := sp.spawn(ctx, argv, env)
			close(hostDone)
			return child, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Close() })
	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil || url != "" || reason != serverpanel.ReasonHelperRequired {
		t.Fatalf("bootstrap after helper loss = (%q, %q, %v)", url, reason, err)
	}
	if len(sp.children) != 1 {
		t.Fatalf("started %d children, want one that reached the handshake", len(sp.children))
	}
	select {
	case <-sp.children[0].killed:
	case <-time.After(time.Second):
		t.Fatal("revoked bootstrap left a child running")
	}
}

// A component installed while the window is open must be launchable without a
// restart: the launcher asks the resolver on every bootstrap, so the next panel
// opens a copy that did not exist when this process started.
func TestAPanelOpensWithAComponentInstalledAfterTheWindowOpened(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	installed := false
	src, err := serverpanel.New(serverpanel.Config{
		Executable: func() (string, string) {
			if !installed {
				return "", serverpanel.ReasonDavishNotInstalled
			}
			return "/cache/1.0.0/davish", ""
		},
		Origin:    "wails://localhost",
		BridgeFor: func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
		Spawn:     sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	if beforeURL, beforeReason, beforeErr := bootstrap(t, src, "session-1", "services", "conn-1"); beforeErr != nil || beforeURL != "" || beforeReason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("before the install answered (%q, %q, %v); want the reason and no child", beforeURL, beforeReason, beforeErr)
	}
	installed = true
	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("after the install: %v", err)
	}
	if reason != "" || url == "" {
		t.Fatalf("after the install answered (%q, %q); want a frame", url, reason)
	}
	if argv := sp.lastArgv(); len(argv) == 0 || argv[0] != "/cache/1.0.0/davish" {
		t.Fatalf("the child was started as %v, not from the verified copy", argv)
	}
}

func TestThePanelReplacesOlderComponentsBeforeLaunching(t *testing.T) {
	t.Parallel()

	for _, version := range []string{"1.16.2-panel.7", "1.16.2-panel.8", "1.16.2-panel.9"} {
		t.Run(version, func(t *testing.T) {
			sp := &spawner{}
			cache := &flipSource{answers: []copyAnswer{
				{path: "/cache/" + version + "/davish", version: version},
			}}
			replacement := "/cache/1.16.2-panel.10/davish"
			src, err := serverpanel.New(serverpanel.Config{
				Executable: (serverpanel.Locator{Cache: cache}).Executable,
				Origin:     "wails://localhost",
				BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
				Spawn:      sp.spawn,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = src.Close() })

			url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
			if err != nil || url != "" || reason != serverpanel.ReasonComponentOutdated {
				t.Fatalf("installed %s answered (%q, %q, %v); want update required", version, url, reason, err)
			}
			if argv := sp.lastArgv(); len(argv) != 0 {
				t.Fatalf("started outdated component: %v", argv)
			}

			cache.answers = append(cache.answers, copyAnswer{path: replacement, version: "1.16.2-panel.10"})
			url, reason, err = bootstrap(t, src, "session-1", "services", "conn-1")
			if err != nil || url == "" || reason != "" {
				t.Fatalf("after replacement answered (%q, %q, %v); want a panel URL", url, reason, err)
			}
			if argv := sp.lastArgv(); len(argv) == 0 || argv[0] != replacement {
				t.Fatalf("started %v, want %q", argv, replacement)
			}
		})
	}
}

// The refusal a resolver gives about an installed-but-broken component is what
// the person reads, not "not installed": the answer to the first is a fresh
// download, and to the second an install.
func TestAFrameReportsWhyItsComponentWasRefused(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New(serverpanel.Config{
		Executable: func() (string, string) { return "", serverpanel.ReasonComponentRefused },
		Origin:     "wails://localhost",
		BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return &fakeBridge{} },
		Spawn:      (&spawner{}).spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	if url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil || url != "" || reason != serverpanel.ReasonComponentRefused {
		t.Fatalf("answered (%q, %q, %v)", url, reason, err)
	}
	if reason := src.UnavailableReason(); reason != serverpanel.ReasonComponentRefused {
		t.Fatalf("UnavailableReason answered %q", reason)
	}
}

// A MODULE WHOSE PROGRAM THE HOST DOES NOT HAVE IS ANSWERED, NOT FRAMED
// (ALX-3419). The local Mac is the machine that bought this: the child started,
// the frame loaded, and the only thing a person got was one barely readable
// line inside davish's own page — because there is no `systemctl` on macOS and
// nobody had asked before starting it.
//
// `hasTool` is the local bridge's half of the same fact: the local machine IS
// this process's machine, so its PATH decides.
type hasToolBridge struct {
	fakeBridge
	present bool
	asked   []string
}

func (b *hasToolBridge) HasTool(_ context.Context, name string) bool {
	b.asked = append(b.asked, name)
	return b.present
}

func TestAModuleTheLocalHostCannotRunIsAnsweredInsteadOfFramed(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	bridge := &hasToolBridge{present: false}
	src := launcher(t, sp, bridge)

	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if url != "" || reason != serverpanel.ReasonToolMissing {
		t.Fatalf("bootstrap answered (%q, %q); want no url and %q", url, reason, serverpanel.ReasonToolMissing)
	}
	// The question is about the module's own program, and the answer is worth
	// nothing if a child was started and framed anyway.
	if len(bridge.asked) != 1 || bridge.asked[0] != "systemctl" {
		t.Fatalf("asked %v; want just the module's own program", bridge.asked)
	}
	if len(sp.argv) != 0 {
		t.Fatalf("children started = %d, want none: the frame cannot work", len(sp.argv))
	}
}

// The paired half, and the one a machine with systemd must keep: the same
// launcher frames the same module when the program IS there. A test that only
// proved the refusal would go on passing if the gate answered `tool missing`
// everywhere — which is every host this product is used on.
func TestAModuleTheLocalHostCanRunIsFramed(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	bridge := &hasToolBridge{present: true}
	src := launcher(t, sp, bridge)

	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if url == "" || reason != "" {
		t.Fatalf("bootstrap answered (%q, %q); want a framed module", url, reason)
	}
	if len(sp.argv) != 1 {
		t.Fatalf("children started = %d, want 1", len(sp.argv))
	}
}

// A bridge that cannot answer for its host is NOT asked, and the lack of an
// answer is never read as absence: a far host's OS is unknown to nocx, and
// refusing a module on a host that has the program would be the gate inventing
// a fact. The applet answers for that host.
func TestABridgeThatCannotAnswerForItsHostNeverRefusesAModule(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})

	if _, reason, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil || reason != "" {
		t.Fatalf("bootstrap = (%q, %v); want a framed module", reason, err)
	}
	if len(sp.argv) != 1 {
		t.Fatalf("children started = %d, want 1", len(sp.argv))
	}
}

func TestLauncherAdmitsAllStockHostApplets(t *testing.T) {
	for _, module := range strings.Fields("monitor services docker logs cron nginx keys packages git ports disk security database ollama deploy snippets widgets files") {
		t.Run(module, func(t *testing.T) {
			sp := &spawner{}
			src := launcher(t, sp, &fakeBridge{})
			url, reason, err := bootstrap(t, src, "session-1", module, "conn-1")
			if url == "" || reason != "" || err != nil {
				t.Fatalf("bootstrap = (%q, %q, %v)", url, reason, err)
			}
		})
	}
}
