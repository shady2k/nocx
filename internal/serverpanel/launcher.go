package serverpanel

// The launcher: one davish child per frame, and the bridge on the socket it
// listens on.
//
// THE DOCUMENT IN THE FRAME BELONGS TO DAVISH (ADR-5pfm5ste). nocx starts the
// child, keeps its stdout private, and answers the ONE question the child asks
// over its Unix socket. Everything the panel draws after that — parsing,
// filtering, sorting, the document itself — is davish's, and a second applet of
// ours beside it would be two surfaces owning one input.
//
// # The contract this file implements, and where it comes from
//
// `shady2k/davish@feat/extensibility-runner-seam`, docs/panel.md and
// docs/panel-bridge.schema.json: a directory at mode 0700, a socket at mode
// 0600 before the child starts, `DAVISH_PANEL_SOCKET` and `DAVISH_PANEL_TOKEN`
// in the child's environment, one line of bootstrap URL on the child's private
// stdout, then `hello` version 2 with the token — which this side CONSUMES,
// once — followed by `services.list` with `format: json|plain`.
//
// # Why the bridge runs two fixed commands and nothing else
//
// The two commands are the whole vocabulary: `systemctl list-units` for JSON and
// for plain text, both with their arguments written here. No command line, no
// credential, no host selector and no elevation request crosses the socket, so
// a compromised or confused child cannot ask this process to run anything it
// did not already decide to run (ADR-727g63tr, D3).

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/log"
)

const (
	// sandbox is what the renderer must put on the frame element. davish's
	// page.md names the same two tokens; `allow-forms` is the measurement's
	// third and stays, because a frame without a sandbox at all is the shape
	// the spike found framebustable.
	sandboxAttr = "allow-scripts allow-same-origin allow-forms"

	// frameStartTimeout bounds the wait for the child's one line. A child that
	// neither prints nor exits is a hung child, and a panel that waits for it
	// forever is a tab that never loads.
	frameStartTimeout = 15 * time.Second

	// frameLineCap bounds the bootstrap line. A URL is a few hundred bytes; a
	// child that writes more is not answering this launcher.
	frameLineCap = 8 << 10

	// bridgeFrameCap bounds one socket frame, per the child's own schema.
	bridgeFrameCap = 2 << 20

	// bridgeOpTimeout bounds one command through the host connection.
	bridgeOpTimeout = 30 * time.Second
)

// ListFormat is the spelling the child asks with.
type ListFormat string

const (
	// FormatJSON asks for systemd's JSON listing.
	FormatJSON ListFormat = "json"
	// FormatPlain asks for the plain listing, which the child requests when a
	// successful JSON command did not return JSON.
	FormatPlain ListFormat = "plain"
)

// BridgeCommand is one fixed command this side is willing to run. It is a value
// of the closed set below and never a string from the socket.
type BridgeCommand struct {
	Argv []string
}

// The two commands of the contract. Their arguments are written here and
// nowhere else: the socket names a format, not a command.
var (
	commandJSON = BridgeCommand{Argv: []string{
		"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json",
	}}
	commandPlain = BridgeCommand{Argv: []string{
		"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend",
	}}
)

// Format names which of the two fixed listings this command is. The command set
// is this package's, so the mapping lives here rather than in a caller that
// would have to recognise an argument.
func (c BridgeCommand) Format() (ListFormat, bool) {
	for _, arg := range c.Argv {
		if arg == "--plain" {
			return FormatPlain, true
		}
		if arg == "--output=json" {
			return FormatJSON, true
		}
	}
	return "", false
}

// BridgeAnswer is what this side answers for a listing: the command's exit
// status and its unparsed text, or `unavailable` when this connection cannot run
// it at all.
type BridgeAnswer struct {
	// Unavailable reports that the host connection could not run the command.
	Unavailable bool
	// Exit is the command's exit status, 0 when Unavailable.
	Exit int
	// Stdout is the unparsed output, empty when Unavailable.
	Stdout string
}

// Bridge runs one of the two fixed commands on the session's own host
// connection. It is the seam the composition root wires: the launcher decides
// WHICH command, the bridge decides nothing.
type Bridge interface {
	Run(ctx context.Context, cmd BridgeCommand) (BridgeAnswer, error)
}

// Process is the child this package started. The seam exists so the launcher's
// own rules — one line of stdout, the socket's mode, an exited child's cleanup —
// can be asserted without a real davish on the machine.
type Process interface {
	// Stdout is the child's private output. The launcher reads one line from it
	// and nothing else.
	Stdout() io.ReadCloser
	// Kill ends the child. A child that has already exited is not an error.
	Kill() error
	// Wait blocks until the child is gone.
	Wait() error
}

// Spawner starts a child. It is `exec.CommandContext` in the product and a
// scripted stand in the tests.
type Spawner func(ctx context.Context, argv []string, env []string) (Process, error)

// Config is what a launcher needs to start one frame.
type Config struct {
	// Binary is the resolved path of the davish executable, or empty when this
	// machine has none — in which case Bootstrap answers the reason.
	Binary string
	// Host is the display label the child puts in its chrome.
	Host string
	// Module is the panel module; this product only launches `services`.
	Module string
	// Origin is the parent page's serialized origin, passed through so the
	// child's CSP names the real parent.
	Origin string
	// BridgeFor returns the bridge for ONE session's helper connection. It is a
	// factory rather than a value because the connection is decided at bootstrap
	// time by the window that asked: the launcher is shared, the connections are
	// per session.
	BridgeFor func(connectionID string) Bridge
	// Spawn starts the child. Nil means exec.
	Spawn Spawner
}

// Launcher owns the children it started, their sockets and their directories.
type Launcher struct {
	cfg   Config
	spawn Spawner

	mu     sync.Mutex
	live   map[string]*frame
	now    func() time.Time
	closed bool
}

// frame is one panel: a child, its socket and the connection the child made.
type frame struct {
	dir    string
	socket net.Listener
	token  string
	proc   Process
	cancel context.CancelFunc
	bridge Bridge
}

// NewLauncher builds the launcher. It starts nothing: a frame is started by
// Bootstrap, one per request.
func NewLauncher(cfg Config) (*Launcher, error) {
	// No configuration is a valid configuration: a machine with no davish and a
	// build with no bridge both answer `davish not installed`, which is the
	// reason a person can act on. What must not happen is a child started with
	// no bridge behind it — Bootstrap refuses that case below.
	if cfg.Binary != "" && cfg.BridgeFor == nil {
		return nil, errors.New("serverpanel: a launcher started a child with no bridge behind it")
	}
	if cfg.Module == "" {
		cfg.Module = "services"
	}
	spawn := cfg.Spawn
	if spawn == nil {
		spawn = execSpawner
	}
	return &Launcher{cfg: cfg, spawn: spawn, live: make(map[string]*frame), now: time.Now}, nil
}

// Bootstrap starts one child for one pane and answers the URL to frame.
//
// ONE CHILD PER FRAME, because the child's URL is good for one page load: a
// reload asks this method again, and a launcher that reused the previous child
// would hand out a URL the child has already spent.
func (l *Launcher) Bootstrap(ctx context.Context, sessionID, module, connectionID string) (string, string, error) {
	if sessionID == "" {
		return "", ReasonHelperRequired, nil
	}
	// One launcher per (session, module): a reload asks again and gets a new
	// child, because the previous URL is spent, and two sessions on one host are
	// two frames with two children.
	paneID := sessionID + "\x00" + module
	if l.cfg.Binary == "" {
		return "", ReasonDavishNotInstalled, nil
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return "", ReasonDavishNotInstalled, nil
	}
	l.mu.Unlock()

	if connectionID == "" {
		// No helper connection behind this session: a child would start and ask a
		// bridge that has nothing to ask, so the panel says which thing is
		// missing instead.
		return "", ReasonHelperRequired, nil
	}
	f, url, err := l.start(ctx, paneID, connectionID)
	if err != nil {
		log.From(ctx).Warn("server panel: the frame did not start", "error", err.Error())
		return "", ReasonDavishNotInstalled, nil
	}
	l.mu.Lock()
	if prev := l.live[paneID]; prev != nil {
		l.retireLocked(prev)
	}
	l.live[paneID] = f
	l.mu.Unlock()
	return url, "", nil
}

// start is the whole measured sequence: directory, socket, token, child, one
// line of stdout.
func (l *Launcher) start(ctx context.Context, paneID, connectionID string) (*frame, string, error) {
	dir, err := os.MkdirTemp("", "nocx-panel-")
	if err != nil {
		return nil, "", errors.New("serverpanel: the frame's directory was not created")
	}
	// The directory is 0700 and the socket is 0600 BEFORE the child exists: a
	// child that could create the socket would own its mode too.
	//nolint:gosec // G302: a directory carrying the socket must be traversable by its owner; 0700 is davish's documented mode.
	if chmodErr := os.Chmod(dir, 0o700); chmodErr != nil {
		_ = os.RemoveAll(dir)
		return nil, "", errors.New("serverpanel: the frame's directory is not private")
	}
	socketPath := filepath.Join(dir, "bridge.sock")
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", errors.New("serverpanel: the bridge socket did not open")
	}
	if chmodErr := os.Chmod(socketPath, 0o600); chmodErr != nil {
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		return nil, "", errors.New("serverpanel: the bridge socket is not private")
	}

	raw := make([]byte, 32)
	if _, readErr := rand.Read(raw); readErr != nil {
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		return nil, "", errors.New("serverpanel: the launch token could not be drawn")
	}
	token := hex.EncodeToString(raw)

	frameCtx, cancel := context.WithCancel(ctx)
	// The bridge is bound to the connection THIS bootstrap resolved: one child,
	// one session, one host connection.
	f := &frame{dir: dir, socket: ln, token: token, cancel: cancel, bridge: l.cfg.BridgeFor(connectionID)}

	argv := []string{l.cfg.Binary, "panel", "--host", l.cfg.Host, "--module", l.cfg.Module, "--origin", l.cfg.Origin}
	env := append(os.Environ(),
		"DAVISH_PANEL_SOCKET="+socketPath,
		"DAVISH_PANEL_TOKEN="+token,
	)
	proc, err := l.spawn(frameCtx, argv, env)
	if err != nil {
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		cancel()
		return nil, "", errors.New("serverpanel: davish did not start")
	}
	f.proc = proc

	// A child that neither prints nor exits must not hold the frame forever.
	watchdog := time.AfterFunc(frameStartTimeout, func() { _ = proc.Kill() })
	line, err := readBootstrapLine(proc.Stdout())
	watchdog.Stop()
	if err != nil {
		_ = proc.Kill()
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		cancel()
		return nil, "", err
	}
	if err := validateBootstrapURL(line); err != nil {
		_ = proc.Kill()
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		cancel()
		return nil, "", err
	}

	go l.serveBridge(frameCtx, f)
	go func() {
		_ = proc.Wait()
		// A child that exits takes its socket with it: the panel's frame is
		// gone and the next Bootstrap starts a new one.
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.live[paneID] == f {
			delete(l.live, paneID)
		}
		l.retireLocked(f)
	}()

	return f, line, nil
}

// readBootstrapLine reads EXACTLY one line, then stops. A child that writes a
// second line is not speaking this contract, and its extra output is not
// something a launcher should forward.
func readBootstrapLine(stdout io.ReadCloser) (string, error) {
	if stdout == nil {
		return "", errors.New("serverpanel: the child has no private stdout")
	}
	reader := bufio.NewReaderSize(io.LimitReader(stdout, frameLineCap), 4096)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("serverpanel: the child printed no bootstrap URL")
	}
	line = trimLine(line)
	if line == "" {
		return "", errors.New("serverpanel: the child printed an empty bootstrap URL")
	}
	// NOTHING IS READ PAST THIS LINE. A live child keeps running after printing
	// its URL, so there is no EOF to wait for: the launcher reads exactly one
	// line and never forwards the rest of a child's output.
	return line, nil
}

func trimLine(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

// validateBootstrapURL holds the child to the shape the frame needs: an http
// URL on IPv4 loopback with a path the launcher can hand to an iframe.
func validateBootstrapURL(raw string) error {
	if len(raw) > frameLineCap {
		return errors.New("serverpanel: the bootstrap URL is longer than a URL")
	}
	if !isLoopbackHTTP(raw) {
		return errors.New("serverpanel: the bootstrap URL is not the child's loopback origin")
	}
	return nil
}

// Close ends every child and removes every directory it made.
func (l *Launcher) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for _, f := range l.live {
		l.retireLocked(f)
	}
	l.live = map[string]*frame{}
	return nil
}
