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

	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/serverpanel"
)

// ServerPanelSource mints one panel page load. It is the narrow half of
// serverpanel.Source the transport is allowed to see: no origin arithmetic, no
// policy, no request handling.
type ServerPanelSource interface {
	// Bootstrap answers with the URL to frame, or with the reason the panel
	// has nothing to show — never both.
	Bootstrap() (url string, reason string, err error)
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

type serverPanelHandlers struct {
	source ServerPanelSource
	r      Responder
}

func (h serverPanelHandlers) handleBootstrap(_ context.Context, req jsonrpcRequest) {
	if h.source == nil {
		// No source is a wiring defect, not a fact about the host: the window
		// asked for a panel and this build has nowhere to serve it from.
		_ = h.r.TryError(req.ID, RPCError{
			Code:    -32603,
			Message: "the server panel source is not wired",
		})
		return
	}
	url, reason, err := h.source.Bootstrap()
	if err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32603, Message: err.Error()})
		return
	}
	_ = h.r.TryResult(req.ID, mustMarshal(serverPanelInfo{URL: url, Sandbox: serverpanel.Sandbox, Reason: reason}))
}

// serverPanelSpecs declares the method. Its own group of one, like app.about:
// no store, no gate, no operation queue — a nonce is drawn in-process and the
// answer is a string.
func (s *WSServer) serverPanelSpecs() []methodSpec {
	return []methodSpec{
		regResponder(s.work, catalog.OpServerpanelBootstrap, noParams(), func(r Responder) handlerFunc {
			h := serverPanelHandlers{source: s.serverPanelSource, r: r}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleBootstrap(ctx, req) }
		}),
	}
}
