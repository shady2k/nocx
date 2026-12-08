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
	"os"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/session"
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
	return ""
}

type serverPanelHandlers struct {
	source  ServerPanelSource
	machine *WSServer
	r       Responder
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
	connectionID, host, refuse := h.machine.panelTargetFor(w, params.SessionID)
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
		return
	}
	// The frame continues after this RPC has answered and ends when its
	// owning window disconnects.
	frameCtx, ok := connectionContext(ctx)
	if !ok {
		frameCtx = ctx
	}
	url, reason, err := h.source.Bootstrap(frameCtx, serverpanel.Request{
		SessionID:    params.SessionID,
		Module:       params.Module,
		Host:         host,
		ConnectionID: connectionID,
		Owner:        w.id,
	})
	if err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32603, Message: err.Error()})
		return
	}
	_ = h.r.TryResult(req.ID, mustMarshal(serverPanelInfo{URL: url, Sandbox: serverpanel.Sandbox, Reason: reason}))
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
func (s *WSServer) panelTargetFor(w *wsConn, sessionID string) (connectionID, host, reason string) {
	var current session.Session
	for _, sess := range s.registry.List() {
		if sess.ID() == session.ID(sessionID) && (current == nil || sess.OpenedAt().After(current.OpenedAt())) {
			current = sess
		}
	}
	if current == nil {
		return "", "", serverPanelHelperUnavailable
	}
	host = current.Host()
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
		return "", "", serverPanelHelperUnavailable
	}
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	rec := s.paneRecords[current.PaneID()]
	if rec == nil || rec.wconn != w {
		return "", "", serverPanelHelperUnavailable
	}
	if current.Kind() == session.KindLocal {
		// The local pane's listing runs on the local helper, which is reached by
		// the discovery scheduler's own id; the bridge factory handles that id
		// itself rather than handing it to the far-helper registry, which has
		// never heard of it.
		return discovery.LocalTargetID, host, ""
	}
	if rec.connectionID == "" {
		return "", "", serverPanelHelperUnavailable
	}
	return rec.connectionID, host, ""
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
