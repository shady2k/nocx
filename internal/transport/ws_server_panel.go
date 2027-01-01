package transport

// serverpanel.bootstrap — the URL the renderer frames the server panel from.
//
// THE TRANSPORT DOES NOT SERVE THE PANEL. The page comes from a loopback
// origin of its own (internal/serverpanel), because the isolation the spike
// measured (nocx-lufwk) comes from the frame being a different origin: the
// panel cannot read this window's document, storage, globals or the Wails
// runtime, and a request it makes anywhere else is refused before it leaves
// the engine. This method hands out the one thing the renderer needs and must
// not invent — a nonce'd URL for a page load — and nothing that could widen
// the frame's reach if the renderer were wrong.
//
// SOURCE INJECTED, NOT BUILT HERE. One owner for the loopback source is the
// composition root, which opens it with the process and closes it with the
// app; a transport that constructed its own would leave a listener behind
// every reconnect.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/update"
)

// ServerPanelSource mints one panel page load. It is the narrow half of
// serverpanel.Source the transport is allowed to see: no origin arithmetic, no
// policy, no request handling.
type ServerPanelSource interface {
	// Bootstrap answers with the URL to frame for one session and module, or
	// with the reason the panel has nothing to show — never both. The request is
	// the frame's whole identity (session, module, the session host's label, the
	// helper connection behind it), all of which this package decides and none
	// of which a renderer may name.
	Bootstrap(ctx context.Context, req serverpanel.Request) (url string, reason string, err error)
}

// ServerPanelInstaller is the install the panel offers when this machine has
// nothing to launch. The whole mechanism lives behind it (signature,
// compatibility, hash, the atomic rename); the transport only decides whose
// request it is and turns its two failures into the contract's own words.
type ServerPanelInstaller interface {
	// Install fetches, verifies and activates the component, answering the
	// version it installed. It is safe to call while another install runs: the
	// answer is the named refusal, never a second download.
	//
	// The progress callback is this request's; `serverpanel.installProgress`
	// carries what it reports to the socket that asked and to no other.
	Install(ctx context.Context, progress func(serverpanel.InstallProgress)) (version string, err error)
}

// ServerPanelCloser ends frames the transport knows the end of: a window that
// went away, a session that ended. A launcher cannot see either fact, and a
// frame nobody ends is a child process for the life of the process.
type ServerPanelCloser interface {
	CloseOwner(owner uint64)
	CloseSession(sessionID string)
}

// closeServerPanelFrames runs one of the two endings when the source can take
// it. Silence is right when it cannot: a harness source is a stand.
func (s *WSServer) closeServerPanelFrames(owner uint64, sessionID string) {
	closer, ok := s.serverPanelSource.(ServerPanelCloser)
	if !ok {
		return
	}
	if sessionID != "" {
		closer.CloseSession(sessionID)
		return
	}
	closer.CloseOwner(owner)
}

// WithServerPanelInstall wires the component install the panel offers when it
// has nothing to launch. Unwired is a build with no delivery channel, and the
// method says so.
func WithServerPanelInstall(installer ServerPanelInstaller) WSServerOption {
	return func(ws *WSServer) { ws.serverPanelInstaller = installer }
}

// WithServerPanelSource wires the loopback origin the panel is framed from.
func WithServerPanelSource(source ServerPanelSource) WSServerOption {
	return func(ws *WSServer) { ws.serverPanelSource = source }
}

// serverPanelInfo is the wire DTO, written beside its schema.
//
// `sandbox` is sent WITH the URL and is not the renderer's to choose: the token
// list is what the spike measured as the difference between a frame that can
// use its own storage and script and one that cannot, and a renderer that
// spelled it by hand would be a second owner of a measured decision.
//
// `reason` is present only when the panel cannot show anything, and then the
// URL is absent — a frame that opens on a page which cannot answer is an empty
// panel that reads as "there are no services", which is a different and wrong
// answer (AGENTS.md: a soft degrade must be visible in the product).
type serverPanelInfo struct {
	URL     string `json:"url,omitempty"`
	Sandbox string `json:"sandbox"`
	Reason  string `json:"reason,omitempty"`
}

// serverPanelBootstrapParams is the wire's request. The pane id is bounded
// like every other renderer-supplied id in this package: it is not a command,
// not a path and not a size, and a bound here is what keeps it from becoming
// one.
// serverPanelBootstrapParams is the wire's request. It names the SESSION and
// the MODULE, not a pane: the panel is bound to an SSH session (its own, even
// when a second session talks to the same host) and to one module of that
// session's host. A pane is a renderer-side handle; a session is what the
// helper connection behind it belongs to, and the launcher needs the latter to
// start the child on the right host.
type serverPanelBootstrapParams struct {
	SessionID string `json:"sessionId"`
	Module    string `json:"module"`
	// Theme is the colour scheme the window has applied, so the frame's
	// document starts in nocx's own scheme instead of its default one. It is
	// the SCHEME and not a theme id: the renderer's catalogue is its own, and
	// the two schemes are the panel's whole vocabulary.
	//
	// RAW, so "absent" and "present but not a scheme" stay different answers: a
	// pointer would have read `null` as absent and let a shape the schema
	// refuses through, and an older window's omission is the only absence meant
	// here.
	Theme json.RawMessage `json:"theme"`
}

// theme is the scheme this request names, or "" when it names none. It is the
// ONE reader of the field, so the refusal and the launch cannot disagree about
// what a request said.
func (p serverPanelBootstrapParams) theme() serverpanel.Theme {
	if len(p.Theme) == 0 {
		return ""
	}
	var scheme string
	if err := json.Unmarshal(p.Theme, &scheme); err != nil {
		return ""
	}
	parsed, ok := serverpanel.ParseTheme(scheme)
	if !ok {
		return ""
	}
	return parsed
}

const (
	serverPanelSessionIDMaxLen = 128
	serverPanelModuleMaxLen    = 64
)

// validate says WHY a request is refused, in the words the transport already
// uses for a bad param, and the empty string is the accept.
func validateServerPanelBootstrapParams(raw json.RawMessage) string {
	var p serverPanelBootstrapParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return "invalid params: not an object with a paneId"
	}
	if p.SessionID == "" {
		return "invalid params: sessionId is required"
	}
	if len(p.SessionID) > serverPanelSessionIDMaxLen {
		return "invalid params: sessionId is longer than the bound"
	}
	if p.Module == "" {
		return "invalid params: module is required"
	}
	if len(p.Module) > serverPanelModuleMaxLen {
		return "invalid params: module is longer than the bound"
	}
	if len(p.Theme) != 0 && p.theme() == "" {
		// The scheme is a closed set of two: a third value — a theme id, an
		// empty string, a number, null — is not a vocabulary the frame has a
		// colour to paint in.
		return "invalid params: theme is neither dark nor light"
	}
	return ""
}

// serverPanelInstallInfo is the wire DTO of one install, written beside its
// schema.
//
// `status` is the closed pair "installed" and "refused", and `reason` is
// present exactly when it is "refused". A version is sent with "installed"
// because the panel names what it is about to open.
type serverPanelInstallInfo struct {
	Status  string `json:"status"`
	Version string `json:"version,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// The install's refusals, in the words the contract's enum carries. Each names
// a different next step for the person reading the panel: wait, try again, or
// nothing can be done in this build.
const (
	// serverPanelInstallNoChannel is a build compiled without a delivery
	// channel or without a component keyring (ALX-3202).
	serverPanelInstallNoChannel = "no delivery channel"
	// serverPanelInstallRunning is the idempotent answer to a second request
	// while one install is in flight.
	serverPanelInstallRunning = "install already running"
	// serverPanelInstallUnavailable is a channel that could not be reached or
	// did not serve what the manifest described.
	serverPanelInstallUnavailable = "download unavailable"
	// serverPanelInstallRefused is bytes that arrived and failed their signature
	// or SHA-256 check. The answer is a fresh download, not a retry of the same
	// one.
	serverPanelInstallRefused = "component refused"
	// serverPanelInstallIncompatible is a signed component whose declared
	// protocol or version is incompatible with this build of nocx.
	serverPanelInstallIncompatible = "component incompatible"
)

// serverPanelInstallParams is the request's whole payload: the caller's own
// token for this attempt.
//
// A SOCKET IS NOT AN IDENTITY. Two tabs of one window share this connection, so
// addressing progress at the socket is not enough — tab B would draw tab A's
// download, and, after a cancel and an immediate retry, a frame left from the
// cancelled attempt would repaint the one that replaced it. The renderer mints
// the id, because only it knows which attempt is its own.
type serverPanelInstallParams struct {
	InstallID string `json:"installId"`
}

// validateServerPanelInstallParams says WHY a request is refused, in the words
// the transport already uses for a bad param, and the empty string is the
// accept. The id shape is the one every renderer-minted id has, checked by the
// same function the layout methods use: one answer to "may a renderer have
// minted this?", never a second pattern that can drift from it.
func validateServerPanelInstallParams(raw json.RawMessage) string {
	var p serverPanelInstallParams
	if why := decodeParamsStrict(raw, &p); why != "" {
		return why
	}
	if !validLayoutID(p.InstallID) {
		return "invalid params: installId must be a UUIDv7"
	}
	return ""
}

// serverPanelInstallProgress is the wire DTO of one progress frame, written
// beside its schema. `installId` is the request that asked, echoed on every
// frame: the install's own numbers belong to one attempt on one tab.
type serverPanelInstallProgress struct {
	InstallID string `json:"installId"`
	Phase     string `json:"phase"`
	Done      int64  `json:"done"`
	Total     int64  `json:"total"`
}

// serverPanelProgressEmitter turns one install's reports into notification
// frames, and DROPS most of them on purpose.
//
// DownloadFile reports once per read, which over a 20 MB artifact is thousands
// of frames the control plane would carry to update a bar a person reads as a
// fraction. The bar moves in percent, so this emits when the phase changes, at
// each one-percent boundary, and on the last byte of a phase — value-driven
// rather than timed, so a fast link and a slow one produce the same handful of
// frames and no test has to wait for a clock.
func serverPanelProgressEmitter(installID string, notify func(json.RawMessage)) func(serverpanel.InstallProgress) {
	var lastPhase string
	var lastDone int64 = -1
	return func(p serverpanel.InstallProgress) {
		phase, ok := serverPanelProgressPhase(p.Phase)
		if !ok || notify == nil {
			return
		}
		step := p.Total / 100
		if step < 1 {
			step = 1
		}
		if phase == lastPhase && p.Done != p.Total && p.Done-lastDone < step {
			return
		}
		lastPhase, lastDone = phase, p.Done
		notify(mustMarshal(serverPanelInstallProgress{
			InstallID: installID,
			Phase:     phase,
			Done:      p.Done,
			Total:     p.Total,
		}))
	}
}

// serverPanelSocketNotifier addresses the emitter's frames at one socket, and
// nowhere when the caller has none (a handler test with no connection).
func serverPanelSocketNotifier(w *wsConn) func(json.RawMessage) {
	if w == nil {
		return nil
	}
	return func(params json.RawMessage) {
		_ = w.TryNotify("serverpanel.installProgress", params)
	}
}

// serverPanelProgressPhase maps internal/update's phase onto the contract's
// closed enum, and refuses a phase the enum does not carry rather than sending
// a token no renderer has words for.
func serverPanelProgressPhase(phase serverpanel.InstallProgressPhase) (string, bool) {
	switch phase {
	case serverpanel.ProgressPhaseDownloading:
		return "downloading", true
	case serverpanel.ProgressPhaseVerifying:
		return "verifying", true
	}
	return "", false
}

func (h serverPanelHandlers) handleInstall(ctx context.Context, w *wsConn, req jsonrpcRequest) {
	// WHICH ANSWER COMES FIRST IS THE PERSON'S. A build with no channel answers
	// that fact even to a request whose params are wrong: "there is nowhere to
	// download from" is what they can act on, and a validation complaint about
	// a field would send them looking for a defect in their own call.
	if h.installer == nil {
		// No channel in this build is not a wiring defect: it is the state the
		// owner's decision (ALX-3202) leaves the product in, and the panel says
		// so rather than offering a download that cannot work.
		_ = h.r.TryResult(req.ID, mustMarshal(serverPanelInstallInfo{Status: "refused", Reason: serverPanelInstallNoChannel}))
		return
	}
	if refuse := validateServerPanelInstallParams(req.Params); refuse != "" {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: refuse})
		return
	}
	var params serverPanelInstallParams
	_ = json.Unmarshal(req.Params, &params)
	version, err := h.installer.Install(ctx, serverPanelProgressEmitter(params.InstallID, serverPanelSocketNotifier(w)))
	if err != nil {
		reason := serverPanelInstallReason(err)
		// Download errors may contain credential-bearing URLs; never log the raw error.
		var componentErr *update.ComponentError
		if errors.As(err, &componentErr) && safeComponentCheck(componentErr.Check) {
			log.From(ctx).Warn("server panel component install refused", "reason", reason, "check", componentErr.Check)
		} else {
			log.From(ctx).Warn("server panel component install refused", "reason", reason)
		}
		_ = h.r.TryResult(req.ID, mustMarshal(serverPanelInstallInfo{Status: "refused", Reason: reason}))
		return
	}
	_ = h.r.TryResult(req.ID, mustMarshal(serverPanelInstallInfo{Status: "installed", Version: version}))
}

// Only known categories may reach logs: ComponentError is also an interface
// boundary, so its check string is not necessarily trusted.
func safeComponentCheck(check string) bool {
	switch check {
	case "read", "compatibility", "sha256", "signature":
		return true
	default:
		return false
	}
}

// serverPanelInstallReason maps the install's errors ONTO the contract's closed
// enum. The distinctions are the ones a person acts on: nothing to download
// from, wait, the network, or these bytes are not the ones that were signed.
func serverPanelInstallReason(err error) string {
	switch {
	case errors.Is(err, serverpanel.ErrNoInstaller):
		return serverPanelInstallNoChannel
	case errors.Is(err, update.ErrInstallInProgress):
		return serverPanelInstallRunning
	case errors.Is(err, update.ErrCacheConflict):
		return "cached component conflict"
	case errors.Is(err, update.ErrMarkerWrite):
		return "component marker write failed"
	case errors.As(err, new(*update.ComponentError)):
		var componentErr *update.ComponentError
		if errors.As(err, &componentErr) {
			switch componentErr.Check {
			case "read":
				return "local installation failed"
			case "compatibility":
				return serverPanelInstallIncompatible
			}
		}
		return serverPanelInstallRefused
	case errors.Is(err, update.ErrLocalInstall):
		return "local installation failed"
	default:
		return serverPanelInstallUnavailable
	}
}

type serverPanelHandlers struct {
	source    ServerPanelSource
	installer ServerPanelInstaller
	machine   *WSServer
	r         Responder
}

func (h serverPanelHandlers) handleBootstrap(ctx context.Context, w *wsConn, req jsonrpcRequest) {
	var params serverPanelBootstrapParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params"})
		return
	}
	if h.source == nil {
		// No source is a wiring defect, not a fact about the host: the window
		// asked for a panel and this build has nowhere to serve it from.
		_ = h.r.TryError(req.ID, RPCError{
			Code:    -32603,
			Message: "the server panel source is not wired",
		})
		return
	}
	// WHICH CONNECTION is decided here, by the window that asked: the panel's
	// listing must run on the session's own helper connection, and the same pane
	// records `ports.*` reads are the one owner of that fact.
	if !serverpanel.SupportedModule(params.Module) {
		// A module is a name from the protocol's closed set, not a renderer's
		// string: `--module` is built from it, and a name the launcher does not
		// have is a request it cannot answer, not an empty panel.
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params: unknown module"})
		return
	}
	target, refuse := h.machine.panelTargetFor(w, params.SessionID)
	if refuse != "" {
		// The refusal is one of the reasons the contract's enum already carries.
		// A machine with no davish at all answers THAT first: it is the fact a
		// person can act on, and the session's own state is not the reason there
		// is no panel.
		if reasoner, ok := h.source.(interface{ UnavailableReason() string }); ok {
			if reason := reasoner.UnavailableReason(); reason != "" {
				refuse = reason
			}
		}
		_ = h.r.TryResult(req.ID, mustMarshal(serverPanelInfo{Sandbox: serverpanel.Sandbox, Reason: refuse}))
		notePanelAnswer(ctx, params, target.Host, "", refuse)
		return
	}
	// The frame continues after this RPC has answered and ends when its
	// owning window disconnects.
	frameCtx, ok := connectionContext(ctx)
	if !ok {
		frameCtx = ctx
	}
	target.Module = params.Module
	target.Theme = params.theme()
	url, reason, err := h.source.Bootstrap(frameCtx, target)
	if err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32603, Message: err.Error()})
		return
	}
	_ = h.r.TryResult(req.ID, mustMarshal(serverPanelInfo{URL: url, Sandbox: serverpanel.Sandbox, Reason: reason}))
	notePanelAnswer(ctx, params, target.Host, url, reason)
}

// notePanelAnswer is the line an open Services tab leaves in nocx.log.
//
// IT DID NOT EXIST, and that is what a live report cost (ALX-3419): the owner
// opened two panel tabs on a Mac, the frame drew nothing, and `grep panel
// nocx.log` found NO records at all — because a successful bootstrap logged
// nothing here, the only method-naming line in this package is the `jsonrpc
// dispatch` record at DEBUG (`internal/transport/ws.go`), and the shipped build
// logs at info. The failure itself is inside a cross-origin frame this process
// can never read, so this record is the only account nocx can give: which host
// and module a tab was opened for, and, when nothing was framed, the reason.
//
// THE URL IS NEVER LOGGED. It carries the one-use token that authorises the
// frame, and a log is copied into issues and artifacts.
func notePanelAnswer(ctx context.Context, params serverPanelBootstrapParams, host, url, reason string) {
	switch {
	case reason != "":
		log.From(ctx).Info("server panel: nothing to frame",
			"session_id", params.SessionID, "module", params.Module, "host", host, "reason", reason)
	case url != "":
		log.From(ctx).Info("server panel: frame handed out",
			"session_id", params.SessionID, "module", params.Module, "host", host)
	}
}

type serverPanelCloseParams struct {
	URL string `json:"url"`
}

func validateServerPanelCloseParams(raw json.RawMessage) string {
	var p serverPanelCloseParams
	if why := decodeParamsStrict(raw, &p); why != "" {
		return why
	}
	if p.URL == "" || utf8.RuneCountInString(p.URL) > 128 {
		return "invalid params: expected the bootstrap URL"
	}
	return ""
}

// serverPanelSpecs declares the two ends of a window's frame lifetime.
func (s *WSServer) serverPanelSpecs() []methodSpec {
	return []methodSpec{
		reg(s.work, catalog.OpServerpanelDownload, params(validatePanelDownloadParams), func(w *wsConn, _ *connState, r Responder) handlerFunc {
			return func(_ context.Context, req jsonrpcRequest) { s.handlePanelDownload(w, r, req) }
		}),
		// The window's connection is part of the request, like `ports.*`: the pane
		// records that name the helper connection belong to the window that
		// observed them.
		reg(s.work, catalog.OpServerpanelBootstrap, params(validateServerPanelBootstrapParams), func(w *wsConn, _ *connState, r Responder) handlerFunc {
			h := serverPanelHandlers{source: s.serverPanelSource, machine: s, r: r}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleBootstrap(ctx, w, req) }
		}),
		reg(s.work, catalog.OpServerpanelClose, params(validateServerPanelCloseParams), func(w *wsConn, _ *connState, r Responder) handlerFunc {
			return func(_ context.Context, req jsonrpcRequest) {
				var p serverPanelCloseParams
				if err := json.Unmarshal(req.Params, &p); err != nil {
					return
				}
				if closer, ok := s.serverPanelSource.(interface{ CloseFrame(uint64, string) }); ok {
					closer.CloseFrame(w.id, p.URL)
				}
				if len(req.ID) > 0 {
					_ = r.TryResult(req.ID, mustMarshal(struct{}{}))
				}
			}
		}),
		// The install takes nothing the method above frames: no session, no
		// host, no helper — it is a request about THIS machine's component. Its
		// one field is the caller's own attempt id, because two tabs of one
		// window share this socket and progress has to be told apart. A field
		// that named a session, a path or a channel is refused rather than
		// ignored.
		reg(s.work, catalog.OpServerpanelInstall, params(validateServerPanelInstallParams), func(w *wsConn, _ *connState, r Responder) handlerFunc {
			h := serverPanelHandlers{installer: s.serverPanelInstaller, r: r}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleInstall(ctx, w, req) }
		}),
	}
}

// paneConnectionFor resolves the helper connection behind one session of THIS
// window.
//
// It shares the ownership rule with portsHandlers.target rather than copying it:
// a pane record belongs to the window that observed it, and a session's newest
// pane is the one that counts. The difference is the question — ports starts
// from a pane id the renderer sent, the panel starts from the session the tab is
// bound to, and the pane is how the session names its connection here.
// panelTargetFor answers the connection AND the host label one session's panel
// needs. The host label is not decoration: davish refuses to start without one,
// and a second session to the same machine is still that machine's name.
func (s *WSServer) panelTargetFor(w *wsConn, sessionID string) (serverpanel.Request, string) {
	var current session.Session
	for _, sess := range s.registry.List() {
		if sess.ID() == session.ID(sessionID) && (current == nil || sess.OpenedAt().After(current.OpenedAt())) {
			current = sess
		}
	}
	if current == nil {
		return serverpanel.Request{}, serverPanelHelperUnavailable
	}
	host := current.Host()
	if current.Kind() == session.KindLocal {
		// A local session's own label, not the profile's: davish draws it in its
		// chrome, and `local` is not a machine anybody recognises.
		if name, err := os.Hostname(); err == nil {
			host = name
		}
	}
	if host == "" {
		// A child started with an empty `--host` exits on its first line; better
		// to say the helper has nothing to read than to start a child that dies.
		return serverpanel.Request{}, serverPanelHelperUnavailable
	}
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	rec := s.paneRecords[current.PaneID()]
	if rec == nil || rec.wconn != w {
		return serverpanel.Request{}, serverPanelHelperUnavailable
	}
	connectionID := rec.connectionID
	if current.Kind() == session.KindLocal {
		// The local pane's listing runs on the local helper, which is reached by
		// the discovery scheduler's own id; the bridge factory handles that id
		// itself rather than handing it to the far-helper registry, which has
		// never heard of it.
		connectionID = discovery.LocalTargetID
	}
	if connectionID == "" {
		return serverpanel.Request{Host: host}, serverPanelHelperUnavailable
	}
	return serverpanel.Request{
		SessionID:    sessionID,
		SessionDone:  current.Done(),
		Host:         host,
		ConnectionID: connectionID,
		Owner:        w.id,
	}, ""
}

const (
	// Both refusals answer with the contract's own reason. The enum is closed and
	// the renderer draws what it knows: "the session exists but has no helper
	// connection this process can reach" and "this window holds no pane for that
	// session" are the same sentence to the person reading the tab — the panel
	// has no host to ask.
	serverPanelUnknownSession    = serverpanel.ReasonHelperRequired
	serverPanelHelperUnavailable = serverpanel.ReasonHelperRequired
)
