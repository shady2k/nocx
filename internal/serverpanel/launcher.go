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
// The child authenticates with davish-panel-v8 on a private Unix socket, then
// prints its one-use bootstrap URL. The socket accepts typed operations
// over the captured host binding (ADR-95c7kv0s).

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
	"slices"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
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
	bridgeFrameCap = 4 << 20

	bridgeFileTimeout = 10 * time.Second
)

// ExecRequest carries the exact invocation to authorize on the captured host.
type ExecRequest struct {
	RequestID uint32
	Argv      []string
	Line      string
	Stdin     []byte
	Privilege proto.PanelExecPrivilege
}

// Failure is the closed set of errors the davish bridge understands.
type Failure string

const (
	FailureCancelled Failure = "cancelled"
	// FailureCancellationUnconfirmed is internal and maps to operation_failed.
	FailureCancellationUnconfirmed Failure = "cancel_unconfirmed"
	FailureDisconnected            Failure = "disconnected"
	FailureDenied                  Failure = "policy_denied"
	FailureUnsupported             Failure = "unsupported_operation"
	FailureTruncated               Failure = "output_truncated"
	FailureFailed                  Failure = "operation_failed"
	FailureUtilityUnavailable      Failure = "utility_unavailable"
	FailureHelperUnavailable       Failure = "helper_unavailable"
	FailureVersionConflict         Failure = "version_conflict"
	FailureNotFound                Failure = "not_found"
	FailureLimitExceeded           Failure = "limit_exceeded"
)

func (f Failure) Error() string { return string(f) }

// BridgeAnswer carries unparsed process output or a typed failure.
type BridgeAnswer struct {
	Exit    int
	Stdout  []byte
	Stderr  []byte
	Failure Failure
}

// Bridge serves typed operations through this frame’s captured host connection.
type Bridge interface {
	Exec(ctx context.Context, request ExecRequest) BridgeAnswer
	HostKind() string
	// Done closes when the captured helper connection loses its authority.
	Done() <-chan struct{}
}

// HostTools is a bridge whose host's TOOLING this process can answer for, and
// the local bridge is the only one: the local machine is the machine this
// process runs on, so its PATH is the host's PATH.
//
// A FAR HOST IS DELIBERATELY NOT ONE OF THEM. Nothing in nocx has ever learned
// a remote host's operating system — the connect path does not ask and the
// integration hello does not report it (internal/transport/ws_agent.go says so
// where the assistant prompt needs the fact and must leave it out) — and a
// guess here refuses a module on a host that has the program it needs. A bridge
// that cannot answer does not implement this interface at all, and the applet
// answers for its own host instead.
type HostTools interface {
	// HasTool reports whether the host resolves the named program.
	HasTool(ctx context.Context, name string) bool
}

// moduleTool is the program a module runs on its host, declared BESIDE the
// module's name rather than at the call site: `--module` and "which program"
// are one closed set, so a new module cannot arrive with the two disagreeing.
//
// It is the program and nothing more. Whether a manager RESOLVES and whether it
// is RUNNING are different questions, and the second one is the applet's: it
// reads the command's exit status and says so on its own page.
func moduleTool(module string) string {
	if module == ModuleServices {
		return "systemctl"
	}
	return ""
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

const (
	ModuleServices = "services"
	ModuleFiles    = "files"
)

// SupportedModule admits the host applets in Davish's stock registry.
func SupportedModule(name string) bool {
	return slices.Contains([]string{
		"monitor", ModuleServices, "docker", "logs", "cron", "nginx", "keys",
		"packages", "git", "ports", "disk", "security", "database", "ollama",
		"deploy", "snippets", "widgets", ModuleFiles,
	}, name)
}

// Theme is the colour scheme the frame's document paints in.
//
// IT IS THE SCHEME, NOT A THEME ID. nocx's catalogue is its own — thirteen
// themes, one CSS file each — while the panel's document knows two, because
// davish's tokens.css declares `dark` and `light` and nothing else. Whoever owns
// the catalogue decides which of its entries is which, and this package carries
// the answer rather than a second copy of the catalogue.
type Theme string

const (
	// ThemeDark is the scheme every non-light nocx theme resolves to.
	ThemeDark Theme = "dark"
	// ThemeLight is the scheme the light nocx themes resolve to.
	ThemeLight Theme = "light"
)

// ParseTheme reads the wire's spelling of a scheme. ok is false for anything
// else, the empty string included: "no scheme named" is not a scheme, and a
// caller that meant the default says so with a value rather than with silence.
func ParseTheme(raw string) (Theme, bool) {
	switch Theme(raw) {
	case ThemeDark:
		return ThemeDark, true
	case ThemeLight:
		return ThemeLight, true
	default:
		return "", false
	}
}

// themeEnv carries the scheme to the child.
//
// AN ENVIRONMENT VARIABLE RATHER THAN A FLAG. davish parses `panel`'s flags
// strictly — `flag.Parse` answers an unknown one with an error, the command
// prints its usage and exits — so a fourth argument would be a child that dies
// at startup on every panel built before the theme existed. An environment
// variable such a child never reads is nothing at all, which is exactly the
// behaviour an older component must keep: it paints in its own default scheme
// and everything else works. The variable is spelled here, beside the socket and
// the token, because the child's whole launch input is the launcher's to name.
const themeEnv = "DAVISH_PANEL_THEME"

// Request is one frame's identity. Everything here is decided by the window
// that asked (internal/transport) and nothing is a command: the session and
// module name the frame, the host is the label davish draws, and the connection
// is the session's own helper lane.
type Request struct {
	// SessionID is the server-authoritative session the tab is bound to.
	SessionID string
	// SessionDone closes when that particular session loses its channel.
	SessionDone <-chan struct{}
	// Module is one of the launcher's modules (ModuleServices today).
	Module string
	// Host is the display label of the session's host. davish refuses an empty
	// one (`panel requires a host`), so this is never empty for a launched
	// child: Bootstrap refuses instead of starting a child that would exit.
	Host string
	// ConnectionID is the session's helper connection.
	ConnectionID string
	// Theme is the scheme the window has applied, forwarded to the child as its
	// launch parameter. Empty means the caller named no scheme — an older
	// window, or a renderer that has not bootstrapped a theme yet — and then
	// nothing is put in the child's environment and the panel keeps the
	// document's own default.
	Theme Theme
	// Owner is the window this frame belongs to, so closing that window ends
	// its children rather than leaving them for the life of the process.
	Owner uint64
}

// Config is what a launcher needs to start one frame.
type Config struct {
	// Executable answers which davish to launch, or why there is none, and is
	// asked on EVERY bootstrap: a component can be installed while the window is
	// open, and a path captured at construction would keep saying "not
	// installed" until the next restart. Nil answers "not installed", which is
	// the reason a person can act on.
	Executable Executable
	// Origin is the parent page's serialized origin, passed through so the
	// child's CSP names the real parent.
	Origin string
	// BridgeFor returns the bridge for ONE session's helper connection. It is a
	// factory rather than a value because the connection is decided at bootstrap
	// time by the window that asked: the launcher is shared, the connections are
	// per session.
	BridgeFor func(ctx context.Context, target Request) Bridge
	// Spawn starts the child. Nil means exec.
	Spawn Spawner
	// Install is the component install a panel with nothing to launch may
	// offer. Nil means this build has no delivery channel, and the install
	// method says so instead of starting a download that cannot work.
	Install *ComponentInstall
}

// Launcher owns the children it started, their sockets and their directories.
type Launcher struct {
	cfg   Config
	spawn Spawner

	mu              sync.Mutex
	live            map[string]*frame
	downloadDialogs map[uint64]downloadReservation
	now             func() time.Time
	closed          bool
}

// frame is one panel: a child, its socket and the connection the child made.
type frame struct {
	dir    string
	socket net.Listener
	token  string
	url    string
	proc   Process
	ctx    context.Context
	cancel context.CancelFunc
	bridge Bridge
	// waited is closed when the child has been reaped.
	waited chan struct{}
	// owner is the window that asked for this frame, and session is the session
	// it belongs to: both end it (CloseOwner, CloseSession).
	owner       uint64
	module      string
	uploads     uploads
	download    *preparedDownload
	session     string
	sessionDone <-chan struct{}
}

// NewLauncher builds the launcher. It starts nothing: a frame is started by
// Bootstrap, one per request.
func NewLauncher(cfg Config) (*Launcher, error) {
	// No configuration is a valid configuration: a machine with no davish and a
	// build with no bridge both answer `davish not installed`, which is the
	// reason a person can act on. What must not happen is a child started with
	// no bridge behind it — Bootstrap refuses that case below.
	// A launcher that can produce a path at any later moment must have the
	// bridge that path's child will ask. Checking it here rather than at spawn
	// keeps "no bridge" a wiring defect the composition root sees, not a panel
	// that starts a child and then cannot answer it.
	if cfg.Executable != nil && cfg.BridgeFor == nil {
		return nil, errors.New("serverpanel: a launcher started a child with no bridge behind it")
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
func (l *Launcher) Bootstrap(ctx context.Context, req Request) (string, string, error) {
	if req.SessionID == "" || bindingEnded(req.SessionDone, nil) {
		return "", ReasonHelperRequired, nil
	}
	// One frame per (session, module): a reload asks again and gets a new child,
	// because the previous URL is spent, and two sessions on one host are two
	// frames with two children.
	frameID := req.SessionID + "\x00" + req.Module
	// WHERE THE EXECUTABLE IS, ASKED NOW. A verified copy installed after this
	// window opened must be launchable without a restart, and a copy that was
	// tampered with must be refused now rather than at the next start.
	executable, whyNot := l.executable()
	if executable == "" {
		return "", whyNot, nil
	}
	if !SupportedModule(req.Module) {
		return "", "", errors.New("serverpanel: no such module")
	}
	if req.Host == "" {
		// davish exits on `panel requires a host`, so a child started without one
		// would only ever be a child that died. The caller decides the reason it
		// shows; this refuses to start the child.
		return "", "", errors.New("serverpanel: the frame needs the session's host")
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return "", ReasonDavishNotInstalled, nil
	}
	l.mu.Unlock()

	if req.ConnectionID == "" {
		// No helper connection behind this session: a child would start and ask a
		// bridge that has nothing to ask, so the panel says which thing is
		// missing instead.
		return "", ReasonHelperRequired, nil
	}
	bindCtx, cancelBind := context.WithTimeout(ctx, frameStartTimeout)
	bridge := l.cfg.BridgeFor(bindCtx, req)
	cancelBind()
	if bridge == nil || bindingEnded(req.SessionDone, bridge.Done()) {
		return "", ReasonHelperRequired, nil
	}
	// A MODULE WHOSE PROGRAM THIS HOST DOES NOT HAVE IS ANSWERED, NEVER FRAMED
	// (ALX-3419). The applet's own page is the answer for a host it can reach,
	// and on a local Mac it is not one: the page a person got was a dark frame
	// with one barely readable line where `systemctl` is missing from the
	// machine altogether. This process IS the local host, so the question is
	// answered here, before a child is started that cannot work.
	//
	// The answer is the CONTRACT'S OWN reason: the surface already draws
	// `tool missing` as a card naming the module and the host, so nothing new is
	// invented for it.
	if tools, ok := bridge.(HostTools); ok {
		if tool := moduleTool(req.Module); tool != "" && !tools.HasTool(ctx, tool) {
			return "", ReasonToolMissing, nil
		}
	}
	f, url, err := l.start(ctx, frameID, req, executable, bridge)
	if err != nil {
		if bindingEnded(req.SessionDone, bridge.Done()) {
			return "", ReasonHelperRequired, nil
		}
		log.From(ctx).Warn("server panel: the frame did not start", "error", err.Error())
		if errors.Is(err, errBridgeVersion) {
			return "", ReasonDavishIncompatible, nil
		}
		// INSTALLED AND VERIFIED, AND IT DID NOT START. `executable` answered a
		// path (the resolver refused nothing), so "davish not installed" here is
		// a lie the person pays for: the panel sends them back to the download
		// offer, they download the copy they already have, and the same start
		// fails again — silently, because a reason is not an error and the
		// surface has no card for it (ALX-3371, found live by ALX-3291). The
		// launch failure is the answer, and the surface shows it as "Could not
		// open the panel" with the way out. The reason stays reserved for what
		// it says: no runnable copy on this machine.
		return "", "", err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// Close() may have run while the child was starting: the frame must not
	// outlive the launcher it was born in (the child would be a process nobody
	// owns and a directory nobody removes).
	if l.closed {
		l.retireLocked(f)
		return "", ReasonDavishNotInstalled, nil
	}
	if bindingEnded(req.SessionDone, bridge.Done()) {
		l.retireLocked(f)
		return "", ReasonHelperRequired, nil
	}
	select {
	case <-f.waited:
		l.retireLocked(f)
		return "", "", errors.New("serverpanel: the child exited before the frame opened")
	default:
	}
	if err := f.ctx.Err(); err != nil {
		l.retireLocked(f)
		return "", "", err
	}
	if prev := l.live[frameID]; prev != nil {
		l.retireLocked(prev)
	}
	l.live[frameID] = f
	return url, "", nil
}

func bindingEnded(sessionDone, hostDone <-chan struct{}) bool {
	select {
	case <-sessionDone:
		return true
	case <-hostDone:
		return true
	default:
		return false
	}
}

// executable asks the configured resolver, defaulting to the fixed answer "not
// installed" so a zero Config cannot launch anything by accident.
func (l *Launcher) executable() (string, string) {
	if l.cfg.Executable == nil {
		return "", ReasonDavishNotInstalled
	}
	return l.cfg.Executable()
}

// start is the whole measured sequence: directory, socket, token, bridge, child,
// one line of stdout.
//
// THE BRIDGE IS SERVING BEFORE THE CHILD EXISTS. davish connects to
// DAVISH_PANEL_SOCKET first, sends `hello` with davish-panel-v8 and waits for the answer before it
// prints its URL, so a launcher that read stdout first would hold a child that
// is waiting for a handshake nobody answers — it would time out, exit, and the
// panel would say `davish not installed` on a machine that has it. The listener
// is bound before the child, so accepting before the spawn is exact, not lucky.
func (l *Launcher) start(ctx context.Context, frameID string, req Request, executable string, bridge Bridge) (*frame, string, error) {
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
	go func() {
		select {
		case <-req.SessionDone:
			cancel()
		case <-bridge.Done():
			cancel()
		case <-frameCtx.Done():
		}
	}()
	// The bridge is bound to the connection THIS bootstrap resolved: one child,
	// one session, one host connection.
	f := &frame{
		dir:         dir,
		socket:      ln,
		token:       token,
		ctx:         frameCtx,
		cancel:      cancel,
		waited:      make(chan struct{}),
		bridge:      bridge,
		owner:       req.Owner,
		module:      req.Module,
		session:     req.SessionID,
		sessionDone: req.SessionDone,
	}

	// The bridge accepts the child's one connection, so it runs before the child
	// that connects to it. It ends with the frame (cancel, or the listener
	// closing on retirement).
	ready := make(chan error, 1)
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		l.serveBridge(frameCtx, f, ready)
	}()

	argv := []string{executable, "panel", "--host", req.Host, "--module", req.Module, "--origin", l.cfg.Origin}
	env := []string{
		"DAVISH_PANEL_SOCKET=" + socketPath,
		"DAVISH_PANEL_TOKEN=" + token,
	}
	if req.Theme != "" {
		env = append(env, themeEnv+"="+string(req.Theme))
	}
	proc, err := l.spawn(frameCtx, argv, env)
	if err != nil {
		cancel()
		<-bridgeDone
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		return nil, "", errors.New("serverpanel: davish did not start")
	}
	f.proc = proc
	stopFrameWatchdog := context.AfterFunc(frameCtx, func() { _ = proc.Kill() })

	// A child that neither prints nor exits must not hold the frame forever.
	startCtx, endStart := context.WithTimeout(frameCtx, frameStartTimeout)
	defer endStart()
	stopWatchdog := context.AfterFunc(startCtx, func() { _ = proc.Kill() })
	defer stopWatchdog()
	line, lineErr := readBootstrapLine(proc.Stdout())
	if lineErr != nil {
		// A child that exits on a version mismatch never prints a URL.
		// Authentication sends its result before closing the bridge.
		select {
		case bridgeErr := <-ready:
			if errors.Is(bridgeErr, errBridgeVersion) {
				lineErr = bridgeErr
			}
		default:
		}
		l.abandon(f)
		return nil, "", lineErr
	}

	select {
	case bridgeErr, reported := <-ready:
		if bridgeErr != nil {
			l.abandon(f)
			return nil, "", bridgeErr
		}
		if !reported {
			l.abandon(f)
			return nil, "", errors.New("serverpanel: the child did not authenticate")
		}
	case <-startCtx.Done():
		l.abandon(f)
		return nil, "", startCtx.Err()
	}
	if err := validateBootstrapURL(line); err != nil {
		l.abandon(f)
		return nil, "", err
	}
	if !stopWatchdog() {
		l.abandon(f)
		return nil, "", startCtx.Err()
	}

	f.url = line

	// One owner for the child's death: the exit is reaped here, and this is the
	// only Wait on the success path.
	go func() {
		_ = proc.Wait()
		stopFrameWatchdog()
		close(f.waited)
		// A child that exits takes its socket with it: the panel's frame is
		// gone and the next Bootstrap starts a new one.
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.live[frameID] == f {
			delete(l.live, frameID)
		}
		l.retireLocked(f)
	}()

	return f, line, nil
}

// abandon ends a frame that never reached a caller. The child is killed AND
// reaped: a killed child nobody waits on is a zombie until the process ends, and
// a failing start is exactly when a tab is retried in a loop.
func (l *Launcher) abandon(f *frame) {
	if f == nil {
		return
	}
	if f.cancel != nil {
		f.cancel()
	}
	if f.proc != nil {
		_ = f.proc.Kill()
		_ = f.proc.Wait()
	}
	if f.socket != nil {
		_ = f.socket.Close()
	}
	if f.dir != "" {
		_ = os.RemoveAll(f.dir)
	}
}

// CloseFrame retires the frame returned to this window. The one-use URL
// distinguishes it from a replacement that may already have bootstrapped.
func (l *Launcher) CloseFrame(owner uint64, url string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, f := range l.live {
		if f.owner == owner && f.url == url {
			delete(l.live, id)
			l.retireLocked(f)
			return
		}
	}
}

// CloseSession ends every frame bound to one session: the session is gone, so
// its panel's child has no host left to read.
func (l *Launcher) CloseSession(sessionID string) {
	if sessionID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, f := range l.live {
		if f.session == sessionID {
			delete(l.live, id)
			l.retireLocked(f)
		}
	}
}

// CloseOwner ends every frame one window asked for: the window is gone, and a
// child it started is a process nobody will ever draw.
func (l *Launcher) CloseOwner(owner uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, f := range l.live {
		if f.owner == owner {
			delete(l.live, id)
			l.retireLocked(f)
		}
	}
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
