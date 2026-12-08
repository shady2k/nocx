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
	"io"
	"net"
	"os"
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
	mu       sync.Mutex
	argv     [][]string
	envs     [][]string
	lines    []string
	children []*fakeChild
	delay    bool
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
	line := "http://127.0.0.1:45678/boot\n"
	if len(s.lines) > 0 {
		line = s.lines[0]
		s.lines = s.lines[1:]
	}
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte(line))
	}()
	child := &fakeChild{stdout: pr, killed: make(chan struct{}), closeFn: func() { _ = pw.Close() }}
	s.children = append(s.children, child)
	return child, nil
}

type fakeBridge struct {
	mu     sync.Mutex
	argvs  [][]string
	answer serverpanel.BridgeAnswer
	err    error
}

func (b *fakeBridge) Run(_ context.Context, cmd serverpanel.BridgeCommand) (serverpanel.BridgeAnswer, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.argvs = append(b.argvs, cmd.Argv)
	return b.answer, b.err
}

func launcher(t *testing.T, sp *spawner, br serverpanel.Bridge) *serverpanel.Source {
	t.Helper()
	src, err := serverpanel.New(serverpanel.Config{
		Executable: serverpanel.Fixed("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(string) serverpanel.Bridge { return br },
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

func TestTheFramesDirectoryAndSocketArePrivate(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})
	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	var socketPath string
	for _, entry := range sp.envs[0] {
		if strings.HasPrefix(entry, "DAVISH_PANEL_SOCKET=") {
			socketPath = strings.TrimPrefix(entry, "DAVISH_PANEL_SOCKET=")
		}
	}
	if socketPath == "" {
		t.Fatal("the child was given no socket path")
	}
	info, err := os.Stat(socketPath)
	if err != nil {
		t.Fatalf("the socket the child was told about does not exist: %v", err)
	}
	// 0600 before the child starts: a child that could create the socket would
	// own its mode too.
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("the socket's mode is %o, want 600", mode)
	}
	dir, err := os.Stat(strings.TrimSuffix(socketPath, "/bridge.sock"))
	if err != nil {
		t.Fatalf("the frame's directory: %v", err)
	}
	if mode := dir.Mode().Perm(); mode != 0o700 {
		t.Fatalf("the frame directory's mode is %o, want 700", mode)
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
		Executable: serverpanel.Fixed("/usr/bin/davish"), Origin: "wails://localhost",
		BridgeFor: func(string) serverpanel.Bridge { return &fakeBridge{} }, Spawn: sp.spawn,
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

func TestTheBridgeSpeaksHelloThenTheFixedCommand(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	br := &fakeBridge{answer: serverpanel.BridgeAnswer{Exit: 0, Stdout: `[{"unit":"sshd.service"}]`}}
	src := launcher(t, sp, br)
	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	// The child's own side of the contract: connect to the socket the launcher
	// named, say hello with the token it was given, then ask for the listing.
	var socketPath, token string
	for _, entry := range sp.envs[0] {
		if strings.HasPrefix(entry, "DAVISH_PANEL_SOCKET=") {
			socketPath = strings.TrimPrefix(entry, "DAVISH_PANEL_SOCKET=")
		}
		if strings.HasPrefix(entry, "DAVISH_PANEL_TOKEN=") {
			token = strings.TrimPrefix(entry, "DAVISH_PANEL_TOKEN=")
		}
	}
	if len(token) != 64 {
		t.Fatalf("the launch token is %d characters, want 64 hex characters", len(token))
	}

	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		t.Fatalf("dial the bridge: %v", err)
	}
	defer func() { _ = conn.Close() }()
	enc := json.NewEncoder(conn)
	dec := json.NewDecoder(conn)

	if err := enc.Encode(map[string]any{"op": "hello", "version": 2, "token": token}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	var helloReply struct {
		Op      string `json:"op"`
		Version int    `json:"version"`
	}
	if err := dec.Decode(&helloReply); err != nil {
		t.Fatalf("read hello reply: %v", err)
	}
	if helloReply.Op != "hello" || helloReply.Version != 2 {
		t.Fatalf("the bridge answered %+v, want hello v2", helloReply)
	}

	if err := enc.Encode(map[string]any{"op": "services.list", "format": "json"}); err != nil {
		t.Fatalf("send list: %v", err)
	}
	type listWire struct {
		Op     string `json:"op"`
		Status string `json:"status"`
		Exit   int    `json:"exit"`
		Stdout string `json:"stdout"`
	}
	var wire listWire
	if err := dec.Decode(&wire); err != nil {
		t.Fatalf("read list reply: %v", err)
	}
	if wire.Op != "services.list" || wire.Status != "ok" {
		t.Fatalf("the bridge answered %+v", wire)
	}
	reply := serverpanel.BridgeAnswer{Exit: wire.Exit, Stdout: wire.Stdout}
	if reply.Exit != 0 || !strings.Contains(reply.Stdout, "sshd.service") {
		t.Fatalf("the reply lost the command's answer: %v", wire)
	}
	if len(br.argvs) != 1 {
		t.Fatalf("commands run = %d, want 1", len(br.argvs))
	}
	want := []string{"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json"}
	if strings.Join(br.argvs[0], " ") != strings.Join(want, " ") {
		t.Fatalf("the bridge ran %v, want the contract's fixed command %v", br.argvs[0], want)
	}
}

func TestTheBridgeRefusesAWrongToken(t *testing.T) {
	t.Parallel()
	sp := &spawner{}
	src := launcher(t, sp, &fakeBridge{})
	if _, _, err := bootstrap(t, src, "session-1", "services", "conn-1"); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	var socketPath string
	for _, entry := range sp.envs[0] {
		if strings.HasPrefix(entry, "DAVISH_PANEL_SOCKET=") {
			socketPath = strings.TrimPrefix(entry, "DAVISH_PANEL_SOCKET=")
		}
	}
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		t.Fatalf("dial the bridge: %v", err)
	}
	defer func() { _ = conn.Close() }()
	bad := strings.Repeat("0", 64)
	if err := json.NewEncoder(conn).Encode(map[string]any{"op": "hello", "version": 2, "token": bad}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	var reply map[string]any
	if err := json.NewDecoder(conn).Decode(&reply); err == nil {
		t.Fatalf("a wrong token was answered: %v", reply)
	}
}

func TestASilentChildIsNotFramedForever(t *testing.T) {
	t.Parallel()
	sp := &spawner{delay: true}
	src := launcher(t, sp, &fakeBridge{})
	// The watchdog ends the wait; the frame answers the reason instead.
	done := make(chan struct{})
	var url, reason string
	go func() {
		defer close(done)
		url, reason, _ = bootstrap(t, src, "session-1", "services", "conn-1")
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("a child that printed nothing held the frame past its bound")
	}
	if url != "" || reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("answered (%q, %q), want the reasons and no URL", url, reason)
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

var _ = errors.New

// handshakeSpawner is a davish that speaks the REAL order: it connects to the
// socket, sends `hello` v2 with the token it was handed, waits for the answer,
// and only then prints its bootstrap URL.
//
// This is the order `shady2k/davish@feat/extensibility-runner-seam` implements,
// and it is why the launcher may not read stdout first: a child that is waiting
// for a handshake nobody answers never prints anything, so the frame would time
// out and the panel would say `davish not installed` on a machine that has it.
type handshakeSpawner struct {
	mode    string // "" = the real hello; "unknown-member"; "huge-frame"
	printed chan struct{}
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
		hello := `{"op":"hello","version":2,"token":"` + token + `"}` + "\n"
		switch s.mode {
		case "unknown-member":
			hello = `{"op":"hello","version":2,"token":"` + token + `","extra":1}` + "\n"
		case "huge-frame":
			hello = `{"op":"hello","version":2,"token":"` + token + `","pad":"` +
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
		close(s.printed)
		select {}
	}()
	return child, nil
}

func TestTheChildHandshakesBeforeItPrintsItsURL(t *testing.T) {
	t.Parallel()
	sp := &handshakeSpawner{printed: make(chan struct{})}
	src, err := serverpanel.New(serverpanel.Config{
		Executable: serverpanel.Fixed("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(string) serverpanel.Bridge { return &fakeBridge{} },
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

func TestAFrameWithAnUnknownMemberIsRefused(t *testing.T) {
	t.Parallel()
	sp := &handshakeSpawner{mode: "unknown-member", printed: make(chan struct{})}
	src, err := serverpanel.New(serverpanel.Config{
		Executable: serverpanel.Fixed("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(string) serverpanel.Bridge { return &fakeBridge{} },
		Spawn:      sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	url, reason, _ := bootstrap(t, src, "session-1", "services", "conn-1")
	if url != "" || reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("answered (%q, %q): a frame the schema does not describe must not be framed", url, reason)
	}
}

func TestAFrameOverItsBoundIsRefused(t *testing.T) {
	t.Parallel()
	sp := &handshakeSpawner{mode: "huge-frame", printed: make(chan struct{})}
	src, err := serverpanel.New(serverpanel.Config{
		Executable: serverpanel.Fixed("/usr/bin/davish"),
		Origin:     "wails://localhost",
		BridgeFor:  func(string) serverpanel.Bridge { return &fakeBridge{} },
		Spawn:      sp.spawn,
	})
	if err != nil {
		t.Fatalf("launcher: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	url, reason, _ := bootstrap(t, src, "session-1", "services", "conn-1")
	if url != "" || reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("answered (%q, %q): a frame over the bound must not be framed", url, reason)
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
		BridgeFor: func(string) serverpanel.Bridge { return &fakeBridge{} },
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

// The refusal a resolver gives about an installed-but-broken component is what
// the person reads, not "not installed": the answer to the first is a fresh
// download, and to the second an install.
func TestAFrameReportsWhyItsComponentWasRefused(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New(serverpanel.Config{
		Executable: func() (string, string) { return "", serverpanel.ReasonComponentRefused },
		Origin:     "wails://localhost",
		BridgeFor:  func(string) serverpanel.Bridge { return &fakeBridge{} },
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
