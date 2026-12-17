package transport

// The session-plane control handlers as constructed types (migration map,
// "Session plane"): each handler holds its capability operation and the
// narrow transport seams it needs — never the *WSServer, so a handler cannot
// reach a store it was not constructed with.
//
// open, resize, close and attach run on the ordinary lane under their
// SessionOperation/OpenOperation gates; ack is ingress-critical ring trimming
// and runs inline via the ImmediateSubmission (registration.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/operation/catalog"

	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport/control"
	"github.com/shady2k/nocx/internal/vault"
)

// sessionMachine is the transport-owned session lifecycle surface the
// session-plane handlers need: rings, resize lanes, teardown and the
// files.changed flush. WSServer implements it; a handler is constructed with
// the interface, so it can reach exactly these operations and nothing else on
// the server. This is transport lifecycle, not a store — no capability gates
// it (migration map, close finding).
type sessionMachine interface {
	getRx(sid session.ID) *sessionRx
	claimClose(sess session.Session) bool
	releaseClose(id session.ID)
	laneFor(sid session.ID, sess session.Session) *sessionLane
	// takeSize hands a session the geometry of the client that now owns it
	// (nocx-eidfb.2). One narrow method rather than the lane itself: the
	// handler may report the take it just performed, and the failure and the
	// tombstone are answered in one place for both callers.
	takeSize(rx *sessionRx, sess session.Session, reported session.Size)
	closeLane(sid session.ID)
	closeSession(sid session.ID, sess session.Session)
	// detachSession drops only this connection's subscriber. It never closes
	// the helper-owned session or its ring, and it must preserve a newer
	// subscriber that displaced this connection.
	detachSession(sid session.ID, wconn *wsConn, state *connState)
	// markCloseRequested records that this session's end was asked for, so
	// the exit it produces is not filed as news the user has to read.
	markCloseRequested(sid session.ID)
	ringToConn(ctx context.Context, wconn *wsConn, sidBytes [16]byte, rx *sessionRx, startOffset uint64)
	flushFilesChanged(sid session.ID, wconn Responder)
	// flushUploadDone re-emits the upload outcomes that settled while
	// nothing was attached (upload design §5.3). Separate from the
	// files flush because it is a terminal fact rather than an invalidation:
	// a missed files.changed costs a stale listing the next poll corrects,
	// and a missed uploadDone leaves the UI saying "uploading" forever.
	flushUploadDone(sid session.ID, wconn Responder)
	notifyInputStalled(sid session.ID)
	// announceDisplacement tells the client that has just lost a session
	// that it lost it, and takes the session out of its connection state (D8).
	announceDisplacement(sid session.ID, ident session.Identity, prev *wsConn, prevState *connState)
	// replayLifecycleFacts re-emits the current lifecycle projection of the
	// session's lanes on reattach (ADR-0024 decision 8 / AD-9). One narrow
	// method rather than the publisher itself: the handler may resynchronise
	// a session it already owns, and nothing more.
	replayLifecycleFacts(sid session.ID)
	// replayIntegration re-sends the session's integration status on reattach
	// (nocx-dvql). Separate from the lifecycle replay because it is a state
	// rather than a transition: a frontend that reconnects after the
	// handshake expired must learn it is in a conventional terminal, and no
	// further transition is ever coming to tell it.
	replayIntegration(sid session.ID)
	// sessionAwaitsIntegration answers whether sid's axis currently reads
	// `starting` (nocx-ty0hc, the attach half of nocx-ui8q6.6): read by
	// handleAttach before its ack is built, exactly as handleOpen already
	// reads the same method before ITS ack. One method, both callers — never
	// a second derivation of the same axis (AD-8).
	sessionAwaitsIntegration(sid session.ID) bool
	// replayToolSurface re-sends the retained tool-surface launch result on
	// reattach, alongside the other session-scoped state projections.
	replayToolSurface(sid session.ID)
	// replayPublishFailure re-sends the retained "the integration bundle did
	// not reach this host" fact on reattach (nocx-1kejz.4). A state and not a
	// transition, like the two above it: the copy failed once, before this
	// subscriber existed, and no later event will ever mention it again.
	replayPublishFailure(sid session.ID)
	// replayPaneObservation re-sends an enrolled pane's current
	// classification on reattach (nocx-szb40.3). Beside replayIntegration
	// and for the identical reason: only changes are pushed, so a renderer
	// that reconnects to a settled agent would otherwise never be told what
	// the pane is.
	replayPaneObservation(sid session.ID)
	// resendScreen asks for the screen the subscriber just installed is owed
	// (nocx-zg3k3.2.15, screen.go): frames published while nobody was
	// attached were dropped, and a pane at rest publishes no next one.
	resendScreen(ctx context.Context, sid session.ID)
}

// openMachine is the transport-owned machinery handleOpen needs after the
// dial: rings, the output pump, the exit monitor, stored-forward replay and
// the discovery hooks. Same narrow-surface rule as sessionMachine.
type openMachine interface {
	closeSession(sid session.ID, sess session.Session)
	getRx(sid session.ID) *sessionRx
	getOrCreateRx(sess session.Session) *sessionRx
	pumpToRing(ctx context.Context, sess session.Session, ring *outputRing)
	monitorExit(rx *sessionRx, sess session.Session)
	ringToConn(ctx context.Context, wconn *wsConn, sidBytes [16]byte, rx *sessionRx, startOffset uint64)
	replayStoredForwards(profileID, host string, cfg *ssh.ConnectConfig)
	discoveryUpLocal()
	// Replays any lifecycle fact that arrived while open was still dialing.
	// Called only after the result has published the authoritative session id.
	replayLifecycleFacts(sid session.ID)
	// The session integration axis (nocx-dvql): the remote registration
	// from the connect path's own decision, and the first emission — which
	// must happen AFTER the open ack (AD-7). registerOpenedIntegration itself
	// carries no such constraint — it only writes the map, it does not
	// notify — so handleOpen calls it before the ack is built and reads
	// sessionAwaitsIntegration to state, IN the ack, whether this session
	// has just entered the axis `starting` (nocx-ui8q6.6).
	registerOpenedIntegration(sess session.Session, cfg session.Config, hosted *HostedSessionOpen)
	sessionAwaitsIntegration(sid session.ID) bool
	emitIntegration(sid session.ID)
	replayToolSurface(sid session.ID)
	// recordPublishFailure retains and emits the open's own publish outcome
	// (nocx-1kejz.4). Beside emitIntegration because it is the other fact this
	// open settles: the axis says what the session is, this says what nocx
	// could not deliver to it.
	recordPublishFailure(sid session.ID, reason shellintegration.PublishFailureReason)
	// resendScreen is sessionMachine's, for the same install on this path.
	resendScreen(ctx context.Context, sid session.ID)
	// unregisterLifecycleLanes drops the lane the opener binds at Open. An
	// open refused before its ring exists never reaches closeSession, and the
	// lane it already bound would outlive the session it names.
	unregisterLifecycleLanes(sid session.ID)
	// bindPane points a pane's connection notifications at the renderer that
	// opened it (ws_pane_connection.go). Called BEFORE the open's own work:
	// the first observation can arrive while the dial is still opening, and a
	// binding installed after the ack would miss the stage the pane exists
	// for.
	bindPane(paneID string, wconn *wsConn, state *connState, params openParams)
	trackUnanswered(sess session.Session, takenBack bool)
	// rollBackAdoption is the one undo an unaccepted open owns, and its verb
	// follows where the shell came from: a spawned shell is ended, a shell
	// this open TOOK BACK is detached and left running (design §5.4, C16).
	rollBackAdoption(sess session.Session, takenBack bool)
	enqueueOpenAnswer(sess session.Session, enqueue func() error) error
	claimClose(sess session.Session) bool
	releaseClose(id session.ID)
	// discardLateOpenRegistrations removes what an unconfirmed open registered
	// after a closer had already taken the session's end apart. The closer tore
	// down what existed when it looked; a lane, an integration entry or a
	// discovery target added after that look has no other owner left.
	discardLateOpenRegistrations(sid session.ID, sess session.Session)
}

// openHandlers answers "open". It holds the two-phase OpenOperation — the
// resolve under the [config, session] gates, the dial under neither — and
// the seams the dial needs.
// It needs the connection as identity, not just as a writer: it registers
// the connection as the session's subscriber, so the handler receives the
// *wsConn per call.
type openHandlers struct {
	// opener is the half that makes a SESSION, and it is shared with the
	// backend's own callers rather than owned here (nocx-dkawo.6).
	opener *sessionOpener
	sess   openMachine
	log    log.Logger
	// intents is the pane's intent route, read here only for the access epoch
	// the ack carries (nocx-zg3k3.3.1). Nil on a server built without
	// WithPaneIntentSource, which then names no epoch at all.
	intents paneIntentSource
}

// accessEpochOf answers the epoch a controller must present with a pane's
// intents, or 0 when nothing can say. It is one function for both acks that
// carry the field (open and attach) because it is one question with one
// meaning for its absence, and a second copy is where the two would drift.
//
// ZERO IS THE HONEST ANSWER AND NOT A DEFAULT. The epoch belongs to the helper
// that holds the pane; a coordinator that could not read it has nothing to
// state, and the alternative — naming a number this process believes — is a
// second opinion about a fact it cannot see. A renderer handed no epoch
// presents none, is refused with the epoch in force and writes nothing
// (contracts/session.intent.params.schema.json), so the absence costs one
// round trip rather than a wrong write.
func accessEpochOf(ctx context.Context, source paneIntentSource, sid session.ID) uint64 {
	if source == nil {
		return 0
	}
	epoch, err := source.AccessEpoch(ctx, string(sid))
	if err != nil {
		return 0
	}
	return epoch
}

// paneWorkspaces answers "which workspace is this pane in" — the one
// derivation §4.5 leaves in the backend, satisfied by
// content.LayoutRepository. Declared here as the narrow seam this handler
// needs rather than taken as the whole repository: an open may resolve a
// workspace and may not write a layout row.
type paneWorkspaces interface {
	WorkspaceForPane(ctx context.Context, paneID string) (string, error)
}

// openResult is the open ack payload, declared once (contracts/open.schema
// .json) and pinned by the DTO contract test. The session identity
// (nocx-3oupk) rides it because this is where the renderer first learns
// the session: instanceId + sessionEpoch are minted by the backend
// (AD-7), never here or on the renderer, and every later observation of
// this session is compared against the pair this ack carried.
type openResult struct {
	SessionID    string `json:"sessionId"`
	InstanceID   string `json:"instanceId"`
	SessionEpoch uint64 `json:"sessionEpoch"`
	// WorkspaceID is never empty and has no omitempty: a tab is always
	// in a workspace and there is no null (design §4.2). The renderer
	// reads it from here rather than assuming a default, because the
	// default never renders and so the renderer has no name for it.
	WorkspaceID string `json:"workspaceId"`
	Cwd         string `json:"cwd"`
	// IntegrationMode is the method the HOST keeps for this session's
	// destination (ADR-727g63tr decision 1), stamped by the open path from the
	// record. auto is "not yet answered" (ADR-0033) and is also every local
	// session's answer.
	IntegrationMode string `json:"integrationMode"`
	// EffectiveSize is the geometry the BACKEND decided this session runs
	// at (nocx-eidfb.1). The open params carry what the client measured;
	// this carries what was done with it, so a renderer learns the answer
	// rather than assuming its own report was adopted. It is never absent
	// and never zero: a session with no client attached holds the named
	// default, which is the state this field exists to make expressible.
	EffectiveSize sizeResult `json:"effectiveSize"`
	// Parent is the edge the backend RECORDED, echoed back so the renderer
	// stores what was admitted rather than what it asked for (nocx-9hu9d).
	// Null for a root session — and null rather than absent, because the
	// schema requires the key: an omitempty here would drop it for every root
	// session and leave "no parent" indistinguishable from "an old backend".
	Parent *openParentResult `json:"parent"`
	// AwaitsIntegration is true when this open has just entered the session
	// into the integration axis in the `starting` state, which guarantees a
	// session.integrationChanged notification follows this ack (nocx-ui8q6.6).
	// It is NOT the answer nocx-dvql removed from this ack: it never says
	// integrated, conventional or why — only whether a fact is coming at
	// all — and it cannot go stale the way a reason could, because whether a
	// session entered the axis at `starting` is decided once, synchronously,
	// before this ack is built, and never revised afterward (a later
	// transition is what the notification is for). False covers both a
	// session that never asked for integration (nothing is ever coming) and
	// one already resolved to conventional at open (a fact is coming, but
	// isAwaitingIntegration on the renderer only ever gates `starting`, so
	// there is nothing for either to wait on). This is what lets the
	// renderer distinguish "no fact yet" from "no fact ever" at the one
	// moment — before the first fact — that the two used to be one value
	// (null).
	AwaitsIntegration bool `json:"awaitsIntegration"`
	// NewShell is true when this answer REPLACED a shell rather than taking
	// the pane's running one back (design §5.4, C16). It is deliberately not
	// on the open ack: a person's own open always makes a shell, and this is
	// the replacement path's fact. pane.opened carries the wire spelling.
	NewShell bool `json:"-"`
	// ReplayFrom is where this answer's output stream begins (AD-9): zero for
	// a shell that was just made, and the re-attachment's own resume point for
	// a shell taken back. The renderer adopts it as its cursor, so the two
	// sides count from the same byte; omitting it would leave the pane
	// acknowledging bytes the backend is not sending.
	ReplayFrom uint64 `json:"-"`
	// AccessEpoch is the epoch this pane's controller presents with its
	// intents (nocx-zg3k3.3.1), read from the helper that holds the pane
	// before this ack is built. A renderer cannot type without it — the
	// session refuses an intent presented under any other epoch, and refuses
	// one presented under none — so it travels in the ack that creates the
	// session rather than in a notification that would arrive after the
	// person's first key.
	//
	// Absent (0) only when nothing could answer: the pane has no helper, or
	// none that reports an epoch. That is a state the wire admits rather than
	// a number to invent — the renderer then presents none, is refused with
	// the epoch in force and writes nothing, and the refusal names what to
	// present next.
	AccessEpoch uint64 `json:"accessEpoch,omitempty"`
}

// sizeResult is a session's geometry on the wire, in the same four words
// AD-1's open and resize params use — one shape for one concept, so the
// answer cannot be spelled differently from the question.
type sizeResult struct {
	Cols   uint16 `json:"cols"`
	Rows   uint16 `json:"rows"`
	XPixel uint16 `json:"xpixel"`
	YPixel uint16 `json:"ypixel"`
}

// sizeResultOf renders a session's effective size onto the wire. One place
// converts, for the reason parentResultFor is one place (AD-8).
func sizeResultOf(s session.Size) sizeResult {
	return sizeResult{Cols: s.Cols, Rows: s.Rows, XPixel: s.XPixel, YPixel: s.YPixel}
}

// openParentResult is the recorded parent edge on the wire: the full identity
// of the session that opened this one, in the same three words the open params
// and every later observation use.
type openParentResult struct {
	SessionID    string `json:"sessionId"`
	InstanceID   string `json:"instanceId"`
	SessionEpoch uint64 `json:"sessionEpoch"`
}

// parentResultFor renders a session's recorded parent edge onto the wire, or
// nil for a root session. One place converts the record into the wire shape,
// so a later reader of this edge cannot spell it differently (AD-8).
func parentResultFor(sess session.Session) *openParentResult {
	edge, has := sess.Parent()
	if !has {
		return nil
	}
	return &openParentResult{
		SessionID:    string(edge.ID),
		InstanceID:   string(edge.Identity.InstanceID),
		SessionEpoch: edge.Identity.Epoch,
	}
}

// isLineageRefusal reports whether err is the session registry refusing a
// parent claim. It decides one thing: whether the renderer sent something that
// can never work (-32602, the caller's fault) or the open failed for a reason
// retrying might survive (-32603). Every lineage sentinel is named here rather
// than matched on a message, so adding one without deciding its wire answer is
// a compile-visible omission rather than a silent -32603.
func isLineageRefusal(err error) bool {
	return errors.Is(err, session.ErrParentUnknown) ||
		errors.Is(err, session.ErrParentForeignInstance) ||
		errors.Is(err, session.ErrParentSelf) ||
		errors.Is(err, session.ErrParentCycle) ||
		errors.Is(err, session.ErrTooDeep)
}

// answerOpenFailure maps a failed phase of an open onto the wire. Both
// phases end here — the resolve's sealed vault and the dial's ssh taxonomy
// are the same answer to the caller, which asked for a terminal and did not
// get one — so the mapping lives in one place rather than being written
// twice and drifting once.
// errOpenShuttingDown is the open path's own refusal when the server began
// stopping between the dial and the ring: the session exists and cannot be
// given to a subscriber, so it is closed and named.
var errOpenShuttingDown = errors.New("server shutting down")

const typedSSHPlainCode = -32015

type typedSSHPlainData struct {
	Reason string `json:"reason"`
}

func typedSSHPlain(reason string) error {
	return &openRefusal{
		code: typedSSHPlainCode, message: "The local shell should run this SSH command",
		data: typedSSHPlainData{Reason: reason},
	}
}

func (h openHandlers) answerOpenFailure(ctx context.Context, r Responder, req jsonrpcRequest, err error) {
	if errors.Is(err, errOpenShuttingDown) {
		_ = respond(r, newJSONRPCError(req.ID, -32603, "Internal error: server shutting down"))
		return
	}
	// A refusal the open path produced itself carries the sentence a person
	// reads, and it is answered FIRST so nothing below can flatten it. The
	// ssh taxonomy two paragraphs down would turn "SSH sessions not
	// available (no profile resolver wired)" into "Internal error", which is
	// a sentence nobody can act on.
	var refusal *openRefusal
	if errors.As(err, &refusal) {
		if refusal.cause != nil {
			// The sealed vault, and anything else whose wire DATA is what
			// the renderer acts on: rpcErrorFor carries the reason the
			// unlock prompt is raised from, so flattening it to a message
			// would replace a dialog with an error.
			_ = r.TryError(req.ID, rpcErrorFor(refusal.code, "", refusal))
			return
		}
		// The sentence a person reads, and — when the refusal has one — the
		// machine-readable half beside it: what failed and what to do, for a
		// surface that keys on values rather than on prose.
		resp := newJSONRPCError(req.ID, refusal.code, refusal.Error())
		if refusal.data != nil {
			resp.Error.Data = refusal.data
		}
		_ = respond(r, resp)
		return
	}
	// The connect-time helper ask (ADR-0068): the open path itself, one
	// layer below in internal/app, decided that a person must answer for
	// this destination's helper before the connect may proceed. Answered
	// here rather than folded into the openRefusal branch above because it
	// is built from an exported type app can construct across the package
	// boundary (session_open_helper_consent.go) — openRefusal's carrier is
	// unexported on purpose (session_open.go).
	if answerHelperConsentNeeded(r, req, err) {
		return
	}
	// A gate refusal: another operation holds the config or session
	// domain — the request is refused, never queued.
	if capability.IsRefused(err) {
		// Both sides of the merge: the answer names the operation that did
		// not start (nocx-rq9p), and this handler's writes go through the
		// Responder rather than the raw connection, so the sealed normalizer
		// sees them (nocx-k41yv).
		answerOperationRefusal(r, req, err)
		return
	}
	// A refused parent edge is a bad claim in the params, not a server
	// fault: nothing the renderer can retry will make it true, and
	// answering -32603 would invite exactly that retry (nocx-9hu9d).
	if isLineageRefusal(err) {
		h.log.Warn("open refused: parent edge", "error", err)
		_ = respond(r, newJSONRPCError(req.ID, -32602, "Invalid params: "+err.Error()))
		return
	}
	// A PERSON'S WITHDRAWAL IS NOT AN UNREACHABLE HOST. When the open is
	// cancelled by rpc.cancel the work stops with context.Canceled, and the
	// ssh taxonomy below has no class for it: it answered -32603
	// "unreachable: deploy: write helper: context canceled", a sentence that
	// sends the person to check a machine that was never the problem — and
	// logged it at ERROR, as a failure. Withdrawing a call is an ordinary
	// ending, so it is answered as one, with the JSON-RPC cancellation code
	// the renderer already knows how to ignore when the caller is gone.
	if errors.Is(err, context.Canceled) {
		log.From(ctx).Debug("open withdrawn before it finished", "error", err)
		_ = respond(r, newJSONRPCError(req.ID, -32800, "Request cancelled: it was withdrawn before the session opened"))
		return
	}
	// THE REQUEST AND THE TRACE RIDE IT (nocx-3an1s.1.8). This line used the
	// server's logger, so the one line saying an open FAILED carried no
	// request_id — and a person grepping their log by the id the other lines
	// share could not find it. log.From(ctx) is the same logger the rest of
	// the open's lines took.
	log.From(ctx).Error("failed to open session", "error", err)
	// A sealed vault surfaces here for EVERY connection that needs it —
	// this is still a vault access, and the renderer must get the reason
	// so the vault-owned unlock prompt appears instead of an error
	// (the dispatcher intercepts reason="vault-sealed" on any RPC).
	if errors.Is(err, vault.ErrVaultSealed) || errors.Is(err, vault.ErrVaultUninitialized) {
		_ = r.TryError(req.ID, rpcErrorFor(-32603, "", err))
		return
	}
	// Classify the SSH error through the same taxonomy the probe uses
	// so the user sees what actually failed, not "Internal error".
	pr := classifyProbeError(err)
	var msg string
	if pr.err == nil {
		msg = string(pr.outcome) + ": " + pr.detail
	} else {
		msg = err.Error() // unclassifiable — use the raw wrapped error
	}
	resp := newJSONRPCError(req.ID, -32603, openFailureMessage(msg))
	// The response queue can overtake pane.connection. Carry the order's
	// typed refusal so the renderer can mount for Reconnect in either order.
	var noChannel *panedriver.NoChannelError
	if errors.As(err, &noChannel) {
		resp.Error.Data = map[string]string{"reason": panedriver.CauseNoChannel}
	} else if hk := hostKeyInfoFromError(err); hk != nil {
		// The renderer uses this evidence to offer accept-on-first-use.
		resp.Error.Data = hk
	}
	_ = respond(r, resp)
}

// handleOpen creates a new session and output ring.
//
// Per AD-7: the server assigns the authoritative session-id. The JSON-RPC
// request id serves as the correlation-id — we do NOT add a second
// correlationId field, because two correlation identifiers for one exchange
// is redundant state with two owners.
// handleOpen answers the `open` method: parse, run the one open path, and answer
// with its result or its refusal.
func (h openHandlers) handleOpen(ctx context.Context, wconn *wsConn, r Responder, state *connState, req jsonrpcRequest) {
	var params openParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.Cols == 0 || params.Rows == 0 {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: cols and rows required")
		_ = respond(r, resp)
		return
	}

	// THE REQUEST IS ANSWERED ONCE (nocx-oalo1.6.16). Once the result is in
	// the outbound queue the client has it, and an open that loses its pane
	// afterwards ends the session without a second response for the same id:
	// the failure answer belongs to the attempt that never reached the wire.
	answered := false
	_, err := h.openInto(ctx, wconn, state, params, func(result openResult) error {
		resultJSON, _ := json.Marshal(result)
		if respondErr := respond(r, newJSONRPCResult(req.ID, resultJSON)); respondErr != nil {
			return respondErr
		}
		answered = true
		return nil
	})
	// A WITHDRAWN REQUEST GETS NO FAILURE ANSWER EITHER: the caller stopped
	// waiting for one, and the open has already left nothing behind
	// (nocx-oalo1.6.16).
	if err != nil && !answered && !errors.Is(err, errRequestWithdrawn) {
		h.answerOpenFailure(ctx, r, req, err)
	}
}

// commitAnswer holds paneMu from binding validation through enqueue so the
// pane cannot retire between them. As in PublishPaneConnection, the lock
// spans only a bounded, non-blocking enqueue: TryResult's critical send and
// TryNotify's queue send both select with a default, not socket I/O.
// Lock order: paneMu -> requestCancel.mu -> ringsMu.
func (h openHandlers) commitAnswer(ctx context.Context, paneRecord *paneRecord, paneID string, generation uint64, sess session.Session, enqueue func() error) error {
	machine, _ := h.sess.(*WSServer)
	if machine != nil && paneRecord != nil {
		machine.paneMu.Lock()
		defer machine.paneMu.Unlock()
		if soft, ok := ctx.Value(softReconnectKey{}).(softReconnect); ok && paneRecord.softRecovery != soft.recovery {
			return context.Canceled
		}
		if lost, socketGone := machine.paneBindingLostLocked(paneID, paneRecord, generation); lost || socketGone {
			return context.Canceled
		}
	}
	var writeErr error
	ran := settleRequest(ctx, func() {
		writeErr = h.sess.enqueueOpenAnswer(sess, enqueue)
	})
	if !ran {
		return errRequestWithdrawn
	}
	return writeErr
}

// openInto is THE ONE OPEN PATH: a session is created for a pane and every fact
// that hangs off it is wired, with the acknowledgement at the point the wire
// requires it (AD-7: before any session-scoped notification). `open` answers
// its ack through ack; `pane.reconnect` does the same work for a pane whose
// shell died, which is why this is one function and not a second beside it.
//
// ack reports the outbound queue's answer — nil when the answer was accepted —
// because THE COMMIT POINT is that acceptance (nocx-oalo1.6.16). Until it the
// open is the only owner of what it made and tears all of it down; after it the
// session is the server's (AD-9) and a lost request or socket may take only
// this connection's part.
//
// The supervisor has already restored the connection when a return callback opens a new shell.
func (h openHandlers) openInto(ctx context.Context, wconn *wsConn, state *connState, params openParams, ack func(openResult) error) (openResult, error) {
	// step is the test's hold on this open (ws.go's openStep): nil in
	// production, so it is a nil check wherever it is called. "done" fires on
	// every path — after the deferred cleanup — and is the test's only way to
	// know the open finished, since the handler runs off the read loop.
	step := func(name string) {
		if machine, ok := h.sess.(*WSServer); ok && machine.openStep != nil {
			machine.openStep(name)
		}
	}
	defer func() { step("done") }()
	spec := OpenSpec{
		PaneID: params.PaneID,
		Kind:   params.Kind,
		Cols:   params.Cols,
		Rows:   params.Rows,
		XPixel: params.XPixel,
		YPixel: params.YPixel,

		ProfileID:    params.ProfileID,
		Restore:      params.Restore,
		Host:         params.Host,
		User:         params.User,
		Port:         portOrZero(params.Port),
		Shell:        params.Shell,
		Cwd:          params.Cwd,
		TypedOptions: params.TypedOptions,
		interactive:  true,
	}
	if plain, ok := ctx.Value(panePlainOpenKey{}).(plainOpen); ok {
		spec.OpenPlain = true
		spec.FailedCause = plain.cause
		spec.PreviousTarget = plain.target
	}
	if params.Parent != nil {
		spec.Parent = &session.Ref{
			ID: session.ID(params.Parent.SessionID),
			Identity: session.Identity{
				InstanceID: session.InstanceID(params.Parent.InstanceID),
				Epoch:      params.Parent.SessionEpoch,
			},
		}
	}
	// A RECONNECT ASKS FOR ITS SHELL BACK BEFORE IT SPWNS ONE (design §5.4,
	// C16). The shell is named by the pane record — the only thing that still
	// knows which far session this pane had, because a transport loss takes
	// the session with it — and a pane that never adopted a helper-held shell
	// asks for nothing, which is the ordinary local or plain replacement.
	reconnectingPane, _ := ctx.Value(paneReconnectOpenKey{}).(*paneRecord)
	if rec := reconnectingPane; rec != nil && !spec.OpenPlain {
		if machine, ok := h.sess.(*WSServer); ok {
			machine.paneMu.Lock()
			spec.Reattach = rec.reconnectShell()
			spec.PreviousTarget = rec.sshTarget
			machine.paneMu.Unlock()
		} else {
			spec.Reattach = rec.reconnectShell()
		}
	}
	soft, softReconnectRequested := ctx.Value(softReconnectKey{}).(softReconnect)
	if softReconnectRequested {
		spec.Reattach = soft.recovery.shell
		spec.RequireReattach = true
		spec.ResetRemoteBridge = soft.reset
	}

	// THE PANE'S ROUTE IS BOUND BEFORE ANYTHING DIALS (design §5.5, §5.6).
	// The connection's first observation is opening, and it is the pane's
	// first news; binding after the open returned would deliver it to nobody.
	// A pane with no id has no renderer to address and is not bound.
	if err := ctx.Err(); err != nil {
		return openResult{}, err
	}
	var paneRecord *paneRecord
	var parking *parkingOpen
	var parked bool
	var openingGeneration uint64
	var bindingGeneration uint64
	if params.Park != nil {
		machine, ok := h.sess.(*WSServer)
		if !ok || wconn == nil {
			return openResult{}, &openRefusal{code: -32602, message: "Parking requires an attached pane"}
		}
		var err error
		parking, err = machine.prepareParking(params.PaneID, wconn, state, params.Park.ref())
		if err != nil {
			return openResult{}, err
		}
		paneRecord = parking.record
		bindingGeneration = parking.generation
		defer func() { machine.finishParkingOpen(parking, parked) }()
		if params.TypedOptions != nil && !machine.sessionHasIntegration(parking.local.ID()) {
			return openResult{}, typedSSHPlain("local-integration-required")
		}
	} else if machine, ok := h.sess.(*WSServer); ok && params.PaneID != "" && wconn != nil {
		var bindErr error
		paneRecord, bindErr = machine.bindPaneForOpen(ctx, params.PaneID, wconn, state, params)
		if bindErr != nil {
			return openResult{}, bindErr
		}
	} else {
		h.sess.bindPane(params.PaneID, wconn, state, params)
	}

	if machine, ok := h.sess.(*WSServer); ok && paneRecord != nil {
		// FIRST FRAME BEFORE THE OPENER IS ASKED ANYTHING (Q1). The owner's
		// opening notice is the pane's own attempt at `resolve`; the real
		// bind replaces it, with the helper's connection id, before a dial.
		// A local pane has no connection to be opening.
		if params.Kind == "ssh" && ctx.Value(paneReconnectOpenKey{}) == nil {
			openingGeneration = machine.notePaneOpening(params.PaneID)
		}
		bindCtx := ctx
		bindingObserver, _ := ctx.Value(paneBindingKey{}).(func(uint64))
		ctx = context.WithValue(ctx, paneBindingKey{}, func(generation uint64) {
			bindingGeneration = generation
			if bindingObserver != nil {
				bindingObserver(generation)
			}
			machine.paneMu.Lock()
			defer machine.paneMu.Unlock()
			if machine.paneRecords[params.PaneID] == paneRecord && bindCtx.Err() == nil {
				paneRecord.bindingGeneration = generation
			}
		})
		if openingGeneration != 0 {
			BindPaneConnection(ctx, openingGeneration)
			ctx = context.WithValue(ctx, paneOpeningGenerationKey{}, openingGeneration)
		}
		ctx = context.WithValue(ctx, paneTargetKey{}, func(target ssh.DialTarget) {
			machine.paneMu.Lock()
			defer machine.paneMu.Unlock()
			if machine.paneRecords[params.PaneID] == paneRecord && bindCtx.Err() == nil {
				paneRecord.sshTarget = &target
			}
		})

		// A pane can disappear while the opener is waiting for a credential.
		// End that work with the pane. Binding callbacks still use the RPC
		// context and record identity, even after the opener returns.
		openCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(paneRecord.ctx, cancel)
		defer func() { stop(); cancel() }()
		ctx = openCtx
	}
	// takenBack records what the opener's dial answered for the rollback
	// below: only a shell this open MADE is its to end.
	takenBack := false
	endUnanswered := func(sess session.Session) {
		// THE OPEN NOBODY ACCEPTED ENDS THE ORDER IT STARTED. The order
		// outlives a successful open (a quiet swap may still arrive) and
		// never outlives a refused one: its hidden candidate must not adopt a
		// shell onto a pane the person was told a sentence about instead.
		h.opener.endOpenOrder(params.PaneID, bindingGeneration)
		if !h.sess.claimClose(sess) {
			h.sess.discardLateOpenRegistrations(sess.ID(), sess)
			return
		}
		defer h.sess.releaseClose(sess.ID())
		h.sess.unregisterLifecycleLanes(sess.ID())
		// THE SHELL'S HISTORY DECIDES THE VERB (design §5.4, C16). A shell
		// this open took back ran before it and must survive the rollback:
		// the next reconnect asks the helper for it again. A shell this open
		// spawned has no other owner once the answer is refused.
		h.sess.rollBackAdoption(sess, takenBack)
		h.sess.closeSession(sess.ID(), sess)
	}
	opened, err := h.opener.Open(ctx, spec, func(sess session.Session, wasTakenBack bool) {
		takenBack = wasTakenBack
		h.sess.trackUnanswered(sess, wasTakenBack)
	}, endUnanswered)
	if err != nil {
		// THE PROVISIONAL OPENING IS SETTLED BY WHOEVER PUBLISHED IT. A real
		// bind replaces it before the spawn; every failure before that leaves
		// only this one, so the pane must be told the attempt ended instead of
		// counting "Connecting" beside a startup error.
		if machine, ok := h.sess.(*WSServer); ok && params.Kind == "ssh" &&
			ctx.Value(paneReconnectOpenKey{}) == nil {
			// A REFUSAL THAT ARRIVED AFTER THE REAL BIND IS ABOUT THAT
			// BINDING (PR #900, review item 6). The provisional opening was
			// already replaced, so settling it would leave the real one
			// counting "Connecting" with no button; the generation the
			// opener actually bound is the one the verdict belongs to.
			generation := openingGeneration
			if bindingGeneration != 0 {
				generation = bindingGeneration
			}
			machine.settlePaneOpening(params.PaneID, generation, err)
		}
		return openResult{}, err
	}
	sess, cfg, hosted, workspaceID := opened.Session, opened.Config, opened.Hosted, opened.WorkspaceID

	// EVERY FAILURE FROM HERE ON OWNS THE SAME TEARDOWN. It is installed
	// before the first check because the opener has already bound what it
	// made — the registry entry, the lifecycle lane, the armed lifecycle
	// delivery — and an open refused before its ring exists has none of the
	// later owners a ring would bring.
	monitored := false
	var rx *sessionRx
	defer func() {
		if monitored {
			return
		}
		step("teardown")
		if hosted != nil && hosted.AbortLifecycle != nil {
			hosted.AbortLifecycle()
		}
		state.remove(sess.ID())
		// ONE OWNER OF THIS SESSION'S END (nocx-oalo1.6.16). A closer that has
		// claimed it — a pane that left, a reconnect replacing its shell, the
		// shutdown — ends the registry entry and tears the transport state
		// down; what this open registered after that closer looked is this
		// open's to take back, and nothing else here is.
		//
		// The claim is taken before the end, not inferred from the receiver
		// afterwards: a closer standing inside EndSession has not removed the
		// receiver yet, and one that finished has removed rather more than a
		// registration of ours.
		endUnanswered(sess)
	}()

	if err := ctx.Err(); err != nil {
		return openResult{}, err
	}
	if softReconnectRequested {
		select {
		case <-sess.Done():
			return openResult{}, remoteBridgeLostBeforeAnswer()
		default:
		}
	}

	if parking != nil && (hosted == nil || cfg.Kind != session.KindRemote) {
		return openResult{}, &openRefusal{code: -32602, message: "Parking requires a hosted SSH session"}
	}

	if machine, ok := h.sess.(*WSServer); ok && paneRecord != nil {
		machine.paneMu.Lock()
		if machine.paneRecords[params.PaneID] != paneRecord || paneRecord.bindingGeneration != bindingGeneration ||
			ctx.Err() != nil || (softReconnectRequested && paneRecord.softRecovery != soft.recovery) {
			machine.paneMu.Unlock()
			return openResult{}, context.Canceled
		}
		// THE PANE REMEMBERS WHICH SHELL IT HAS. A helper-held shell is the
		// only thing a later reconnect may ask about; everything else — a local
		// PTY, a plain shell — replaces what it had, and nil says so.
		if parking == nil {
			paneRecord.hostedShell = hostedShellOf(sess.ID(), hosted)
			if !soft.awaitingAttach {
				state.add(sess)
			}
		}
		machine.paneMu.Unlock()
	} else {
		state.add(sess)
	}
	step("before-receiver")
	rx = h.sess.getOrCreateRx(sess)
	if rx == nil {
		if softReconnectRequested {
			return openResult{}, remoteBridgeLostBeforeAnswer()
		}
		return openResult{}, errOpenShuttingDown
	}
	// WHERE THIS PUSHED STREAM BEGINS (nocx-oalo1.7.2, AD-9). A fresh session
	// starts at 0 and so does its ring. A RE-ATTACHED one does not: the ring
	// was rebuilt at the offset this machine's recording ends at, and a
	// delivery from 0 against a nonzero base needs a reset the ring cannot
	// give — so the pump would stop before the first byte and the pane would
	// look alive with a dead stream. The resume point is the ring's own base,
	// and it is handed to the renderer with the answer, so its cursor and the
	// backend's are the same number.
	deliveryStart := uint64(0)
	if opened.Reattached {
		deliveryStart = rx.ring.oldestLocked()
	}
	step("before-register")

	if hosted != nil && hosted.LifecycleLane != "" {
		if registrar, ok := h.sess.(interface {
			RegisterLifecycleLane(lifecycle.LaneID, session.ID)
		}); ok {
			registrar.RegisterLifecycleLane(hosted.LifecycleLane, sess.ID())
		}
	}

	// Port discovery (nocx-wzc4.2): only now, once the session's ring
	// exists, is the target "up" — a session that failed its ring setup
	// must not leave a discovery target behind with nobody to tear it down.
	// The subscriber is NOT attached yet; it lands after the open result
	// below, because a session-scoped notification may not precede the id
	// that addresses it (AD-7). This call only schedules — whatever the
	// scheduler later publishes does its own subscriber lookup — so the
	// ring alone is the condition the target's liveness waits on.
	if cfg.Kind == session.KindLocal {
		// A local tab is a target too: the machine listens like any host,
		// and the native provider reads it (nocx-wzc4.8). Keyed by the
		// reserved LocalTargetID, torn down when the last local tab closes.
		h.sess.discoveryUpLocal()
	}

	// cwd rides the open result so the tab has a name before any program sets
	// a title (nocx-9vr). It is the starting directory only — following `cd`
	// needs OSC 7 (nocx-5mn.2).
	// shellIntegrationReason no longer rides it (nocx-dvql). It could only
	// answer once, at open, and the two failures that matter most arrive
	// later: a handshake that expires ten seconds in, and a channel lost
	// mid-session. session.integrationChanged answers the same question as
	// a state that keeps being revised, and two places answering it would
	// be the defect AD-8 names — so the field is removed, not kept beside
	// the notification.
	// integrationMode rides it and carries the mode the HOST keeps
	// (ADR-727g63tr decision 1) — the value the tab's capability control starts
	// from, resolved by the open path from the record. It is the mode, never
	// proof that integration succeeded.
	// parent rides the ack as the edge the REGISTRY recorded, read back off
	// the session rather than echoed from the params: the two agree only
	// because the claim was admitted, and reading the record is what makes the
	// ack an answer instead of a repetition (nocx-9hu9d).
	//
	// awaitsIntegration rides it too, and this is where it is decided
	// (nocx-ui8q6.6): registerOpenedIntegration is called HERE, before the ack
	// is built, rather than after it as it used to be. That move is safe
	// because registering is not notifying — it only writes s.integrations,
	// under its own lock, and emits nothing — so nothing about AD-7 changes:
	// the actual notification is still emitIntegration below, still after the
	// ack. What moves earlier is only the READ of the decision this call
	// already makes synchronously, so the ack can state it. A remote
	// session's launch-time refusal is registered here rather than at the
	// dial because ShellIntegrationReason is the ssh channel's own answer and
	// this is where the session first exists as a session. A HOSTED session
	// brings its own answer instead, because the opener is the only thing
	// that saw which binary the daemon started; registering it twice is what
	// AD-8 forbids, so one function decides between the two.
	h.sess.registerOpenedIntegration(sess, cfg, hosted)
	awaitsIntegration := h.sess.sessionAwaitsIntegration(sess.ID())
	ident := sess.Identity()
	result := openResult{
		SessionID:       string(sess.ID()),
		InstanceID:      string(ident.InstanceID),
		SessionEpoch:    ident.Epoch,
		WorkspaceID:     workspaceID,
		Cwd:             sess.Cwd(),
		IntegrationMode: integrationModeForAck(cfg.Remote),
		// Read off the SESSION, never echoed from the params: the two agree
		// only when the report was adopted, and reading the record is what
		// makes the ack an answer instead of a repetition.
		EffectiveSize:     sizeResultOf(sess.EffectiveSize()),
		Parent:            parentResultFor(sess),
		AwaitsIntegration: awaitsIntegration,
		AccessEpoch:       accessEpochOf(ctx, h.intents, sess.ID()),
		// THE DIVIDER'S OWN FACT (design §5.4): a reattached shell is the one
		// that never ended, so nothing is drawn above it. And where its stream
		// continues (AD-9).
		NewShell:   !opened.Reattached,
		ReplayFrom: deliveryStart,
	}
	// THE COMMIT POINT IS THE ANSWER IN THE OUTBOUND QUEUE (nocx-oalo1.6.16).
	// The ack reports that acceptance. Before it, and when the call below
	// refuses the answer, the deferred cleanup above tears the open down
	// entire.
	enqueue := func() error { return ack(result) }
	var parkingMachine *WSServer
	if parking != nil {
		var ok bool
		parkingMachine, ok = h.sess.(*WSServer)
		if !ok {
			return openResult{}, &openRefusal{code: -32602, message: "Parking requires an attached pane"}
		}
		enqueue = func() error {
			err := parkingMachine.commitParking(parking, rx, sess, hosted, params, func() error { return ack(result) })
			parked = err == nil
			return err
		}
		parking.rx.activityMu.Lock()
	} else if reconnectingPane != nil {
		if machine, ok := h.sess.(*WSServer); ok {
			enqueue = func() error {
				return machine.commitParkingReplacement(params.PaneID, rx, sess, func() error { return ack(result) })
			}
		}
	}
	ackErr := h.commitAnswer(ctx, paneRecord, params.PaneID, bindingGeneration, sess, enqueue)
	if parking != nil {
		parking.rx.activityMu.Unlock()
		if parked {
			parkingMachine.resetScreenVisibility(ctx, parking.local.ID())
		}
	}
	if ackErr != nil {
		return openResult{}, ackErr
	}
	step("committed")

	// WHAT REMAINS AFTER THE ANSWER IS THIS CONNECTION'S PART. A socket that
	// went while the answer was being enqueued has no client behind it:
	// nothing is installed on it, its replays and screen resend go nowhere,
	// and its measurement stops governing the session (nocx-eidfb.2). What it
	// does NOT take is the session — the pump, the ring and the exit monitor
	// below are still installed, so the output produced meanwhile is there for
	// the next attach and the shell's exit is still observed (AD-9).
	step("before-socket-check")
	lost, socketGone := false, ctx.Err() != nil
	if machine, ok := h.sess.(*WSServer); ok && paneRecord != nil {
		lost, socketGone = machine.paneBindingLost(params.PaneID, paneRecord, bindingGeneration)
		socketGone = socketGone || ctx.Err() != nil
	}
	if lost {
		// Not a lost socket: the pane left or a newer open took its binding,
		// and that ends the session as it always did.
		return openResult{}, context.Canceled
	}
	// Every session-scoped notification must follow the open result (AD-7).
	// Install the subscriber only now: lifecycle can authenticate during the
	// dial above, and publishing it to this shared WebSocket before the
	// renderer knows sessionId lets an existing tab claim the fact. The
	// current projection is replayed immediately after installation, so a
	// fact dropped during the pre-result window is not lost.
	// Nothing can have been attached to a session that did not exist a moment
	// ago, so the displaced pair is discarded here rather than announced: the
	// slot is empty by construction on this path, and a displacement that
	// cannot happen must not be dressed up as one that did.
	installed := false
	var pumpCtx context.Context
	if wconn != nil && !socketGone && !soft.awaitingAttach {
		step("before-subscribe")
		// Lock order: paneMu -> requestCancel.mu -> connState.mu. Socket
		// teardown drops the state lock before withdrawing requests or
		// unbinding panes; agent conversation teardown holds only state.mu.
		install := func() {
			settleRequest(ctx, func() {
				installed = state.installSubscriber(rx, wconn)
				if installed {
					pumpCtx = rx.subscriberContext(wconn)
				}
			})
		}
		if machine, ok := h.sess.(*WSServer); ok && paneRecord != nil {
			machine.paneMu.Lock()
			paneLost, _ := machine.paneBindingLostLocked(params.PaneID, paneRecord, bindingGeneration)
			if !paneLost {
				install()
			}
			machine.paneMu.Unlock()
			if paneLost {
				return openResult{}, context.Canceled
			}
		} else {
			install()
		}
		// The answer already belongs to the wire. Withdrawal or teardown
		// wins only the subscriber slot, not the session (AD-9).
		socketGone = !installed
	}
	if installed {
		h.sess.replayLifecycleFacts(sess.ID())
		// The axis was already entered above, before the ack — only the
		// NOTIFICATION waits for AD-7. This is the first fact this session's
		// subscriber can hear, so it runs once the subscriber above is
		// attached.
		h.sess.emitIntegration(sess.ID())
		// The retained tool-surface state is replayed here too (nocx-2v80t.3.45),
		// for the reason the lifecycle replay above is: a fact published after
		// the session existed and before this subscriber was installed found
		// nobody to tell and was only retained, and the attach path's replay
		// never runs for the connection that opened the session. Measured: a
		// broadcast right after the open result was lost 4 runs in 300 under
		// -race.
		h.sess.replayToolSurface(sess.ID())
	}
	if hosted != nil && hosted.StartLifecycle != nil {
		hosted.StartLifecycle()
	}
	// The publish's own outcome, from the opener that attempted it
	// (nocx-1kejz.4). After the ack and after the subscriber above, like every
	// other session-scoped fact (AD-7); retained, so a renderer that attaches
	// later is told too.
	if hosted != nil {
		h.sess.recordPublishFailure(sess.ID(), hosted.PublishFailure)
	}

	// Stored forwards (nocx-wzc4.5): replay the profile's configured
	// forwards onto the connection. Deliberately ASYNC and only after the
	// ack — a slow connector acquire must never delay the open result.
	// The rows are connection-owned, not tab-owned (spec §7.3): closing
	// this tab leaves them running.
	if cfg.ProfileID != "" {
		go h.sess.replayStoredForwards(cfg.ProfileID, cfg.Host, cfg.Remote)
	}

	// The helper's holes reach the ring from here, BEFORE the pump starts:
	// the observer fires on the pump's own goroutine as it reads, so it
	// cannot fire before there is a pump, and registering it after one would
	// be a window in which a hole is dropped instead of recorded.
	if hosted != nil && hosted.ObserveOutputHoles != nil {
		hosted.ObserveOutputHoles(func(lost uint64, reason string) {
			rx.recordOutputHole(lost, sessionOutputHoleReason(reason))
		})
	}

	// Start the PTY → ring output pump only after the ack is sent.
	// AD-7: the ack must precede the session's own traffic in both
	// directions, otherwise the first prompt races the open result and
	// the client drops it (its sessionId is still null).
	//
	// A RE-ATTACHED SESSION ALREADY HAS ITS PUMP (nocx-oalo1.7.2). The
	// re-attachment installed the ring, the recorder and the read pump before
	// it handed the session back (ReadoptHostedSession), and this call also
	// starts a SECOND recorder — two writers of one recording, and a second
	// StartOutput refused by the session whose admission the first one holds.
	//
	// Background is deliberate — server/session-owned, the canonical member
	// of that class. Owner: the session and its replay ring, which outlive
	// every WebSocket (AD-9); the pump must survive a disconnect so the
	// session's output keeps flowing into the ring for the next reattach.
	// Closing event: session teardown — closeSession's registry.Close, which
	// ends the read pump StartOutput started. This call itself returns
	// immediately: a pump on its own goroutine, never a blocking call.
	if !opened.Reattached {
		h.sess.pumpToRing(context.Background(), sess, rx.ring)
	}

	// Start exactly one monitorExit goroutine per session (DEFECT 2).
	if !opened.Reattached {
		rx.monitorOnce.Do(func() {
			go h.sess.monitorExit(rx, sess)
		})
	} else {
		// The re-attachment's own monitor is already running, and IT is the
		// one that watches this incarnation: a second one would be a second
		// teardown owner for one session.
		rx.monitorOnce.Do(func() {})
	}
	monitored = true

	// THE FIRST SHOWN SHELL BECOMES A SESSION NOW (nocx-oalo1.8.8). The
	// answer is committed, the receiver exists, the pump is reading and the
	// exit is watched — which is the interval the order's publication must
	// follow. The act publishes the winner and opens the first-bind barrier a
	// late proof waits on; it happens before the subscriber's replay so a
	// renderer that was told the session id finds the same session here.
	if hosted != nil && hosted.AcceptFirst != nil {
		if err := hosted.AcceptFirst(); err != nil {
			log.From(ctx).Warn("the first shown shell could not be published",
				"pane", params.PaneID, "session", string(sess.ID()), "error", err)
		}
	}

	if pumpCtx != nil {
		sidBytes, _ := session.IDToBytes(sess.ID())
		go h.sess.ringToConn(pumpCtx, wconn, sidBytes, rx, deliveryStart)
	}

	// The screen, for the window the lifecycle replay above covers
	// (nocx-zg3k3.2.15): whatever the shell drew between the spawn and the
	// subscriber install was published to nobody and dropped, and a shell
	// that has finished drawing its prompt publishes nothing more until
	// somebody types. Screen frames have no retained projection here to
	// replay — the runtime holds the latest one — so the frame this
	// subscriber is owed is asked for. Last, so its round trip delays no
	// PTY byte.
	if wconn != nil && !socketGone {
		h.sess.resendScreen(ctx, sess.ID())
	}
	return result, nil
}

// sessionOpsHandlers answers resize, close and attach: the per-session
// operations (SessionOperation via ForSession) plus the transport lanes. It
// needs the connection's connState (session ownership checks) per call.
type sessionOpsHandlers struct {
	ops  *capability.SessionOperations // nil → session store not wired
	live capability.SessionOperation
	r    Responder
	// instance is THIS backend's identity, read from the registry at
	// construction and held as a value: a claim is judged against it, and the
	// judgement must be possible when the registry holds nothing. A value
	// rather than the registry itself, because a handler that could reach the
	// registry could do more than judge (migration map: handlers hold seams,
	// never stores).
	instance session.InstanceID
	conn     *wsConn
	machine  sessionMachine
	// intents is the pane's intent route, read on attach only for the access
	// epoch the ack carries (nocx-zg3k3.3.1). A reclaim is a renderer taking
	// a session it did not open — a reconnect, or a pane adopted after a
	// backend restart — and it must be able to type for exactly the same
	// reason an opener must. Nil on a server built without
	// WithPaneIntentSource, which then names no epoch.
	intents paneIntentSource
}

// handleResize enqueues a resize into the session's operation lane.
func (h sessionOpsHandlers) handleResize(ctx context.Context, state *connState, req jsonrpcRequest) {
	var params resizeParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.SessionID == "" || params.Cols == 0 || params.Rows == 0 {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: sessionId, cols, and rows required")
		_ = respond(h.r, resp)
		return
	}

	sid := session.ID(params.SessionID)
	rx := h.machine.getRx(sid)
	owned, generation, ok := state.activeAt(sid, rx)
	if !ok {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId")
		_ = respond(h.r, resp)
		return
	}

	op, err := h.ops.ForSession(sid)
	if err != nil {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId")
		_ = respond(h.r, resp)
		return
	}
	err = op.Run(ctx, func(ctx context.Context, svc capability.SessionService) error {
		sess, gerr := svc.Get(sid)
		if gerr != nil || sess != owned {
			resp := newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId")
			_ = respond(h.r, resp)
			return nil
		}

		// The resize is handed to the session's lane, which applies it off the
		// read loop with a per-session cancellable context: a window-change
		// blocked on a dead transport must not freeze this connection, and the
		// session's close (which cancels the lane) must not queue behind it.
		// A success acknowledges application, not admission. Superseded and
		// cancelled operations answer an error so a renderer holding input
		// behind this resize does not release it on an unapplied size.
		rop := &resizeOp{
			rx: rx, generation: generation, owner: state,
			reported: session.Size{
				Cols:   params.Cols,
				Rows:   params.Rows,
				XPixel: params.XPixel,
				YPixel: params.YPixel,
			},
			done: func(err error) {
				if msg, notApplied := resizeNotAppliedMessage(err); notApplied {
					resp := newJSONRPCError(req.ID, resizeNotAppliedCode, msg)
					_ = respond(h.r, resp)
					return
				}
				if err != nil {
					resp := newJSONRPCError(req.ID, -32603, "Internal error")
					_ = respond(h.r, resp)
					return
				}
				result, _ := json.Marshal(map[string]any{})
				resp := newJSONRPCResult(req.ID, result)
				_ = respond(h.r, resp)
			},
		}
		if !h.machine.laneFor(sid, sess).enqueue(rop) {
			// The session's close was already admitted (a second connection may
			// have closed it between the checks above and the enqueue): the
			// resize cannot reach it. It is cancelled, just like an entry
			// already pending when close was admitted.
			rop.done(errResizeCancelled)
		}
		return nil
	})
	if err != nil {
		answerOperationRefusal(h.r, req, err)
	}
}

type closeResult struct{}

// handleClose retires the registry identity, cancels the resize lane and marks
// the expected exit, then completes process and transport teardown. The session
// gate covers retirement only; slow helper I/O retains the execution lane, never
// whole-domain exclusion. The git/files binding teardown also runs on AD-9
// disconnect via monitorExit; those registries own their exclusion.
func (h sessionOpsHandlers) handleClose(ctx context.Context, state *connState, req jsonrpcRequest) {
	var params closeParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.SessionID == "" {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: sessionId required")
		_ = respond(h.r, resp)
		return
	}

	sid := session.ID(params.SessionID)
	if params.RestoreLocal {
		machine, _ := h.machine.(*WSServer)
		if machine != nil {
			if closed, err := machine.cancelParkedOpen(ctx, state, sid); closed {
				if err != nil {
					_ = h.r.TryError(req.ID, RPCError{Code: -32603, Message: "Session termination failed"})
				} else {
					_ = h.r.TryResult(req.ID, mustMarshal(closeResult{}))
				}
				return
			}
		}
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params: no active parked open to cancel"})
		return
	}
	owned, ok := state.get(sid)
	var claimed bool
	if machine, isServer := h.machine.(*WSServer); isServer {
		// The ordinary close and parking commit share the pane fence.
		// Once close claims the local identity, that open must roll back.
		machine.paneMu.Lock()
		claimed = ok && machine.findParkingForOwner(state, sid) == "" && h.machine.claimClose(owned)
		machine.paneMu.Unlock()
		if !claimed {
			if closed, err := machine.closeParkedPane("", state, sid); closed {
				if err != nil {
					_ = respond(h.r, newJSONRPCError(req.ID, -32603, "Session termination failed"))
				} else {
					_ = h.r.TryResult(req.ID, mustMarshal(closeResult{}))
				}
				return
			}
		}
	} else {
		claimed = ok && h.machine.claimClose(owned)
	}
	if !claimed {
		// Keep parked-pane teardown ahead of the exit receipt: a local
		// shell restored beneath the ended remote can still need closing.
		if state.recentlyExitedSession(sid) {
			_ = h.r.TryResult(req.ID, mustMarshal(closeResult{}))
		} else {
			_ = respond(h.r, newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId"))
		}
		return
	}
	defer h.machine.releaseClose(sid)

	op, err := h.ops.ForSessionEnd(sid)
	if err != nil {
		_ = respond(h.r, newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId"))
		return
	}
	sess, err := op.Run(ctx, func(session.Session) {
		// The ID is already retired, so another attach cannot claim it.
		// Cancel resizes and mark the expected exit before process teardown
		// wakes monitorExit. Neither step waits for a resize worker.
		h.machine.closeLane(sid)
		h.machine.markCloseRequested(sid)
	})
	if capability.IsRefused(err) {
		answerOperationRefusal(h.r, req, err)
		return
	}
	if sess == nil {
		// Another terminal path removed the session after ForSessionEnd.
		// Transport teardown still completes idempotently, as before.
		h.machine.closeLane(sid)
	} else if err != nil {
		log.From(ctx).Warn("session teardown failed after retirement", "session_id", sid, "err", err)
	}
	h.machine.closeSession(sid, sess)
	state.remove(sid)
	if err != nil {
		_ = respond(h.r, newJSONRPCError(req.ID, -32603, "Session termination failed"))
		return
	}

	_ = h.r.TryResult(req.ID, mustMarshal(closeResult{}))
}

// handleDetach drops this connection's attachment without ending the
// helper-owned session. The session remains in the registry and can be
// claimed by a later attach.
func (h sessionOpsHandlers) handleDetach(ctx context.Context, state *connState, req jsonrpcRequest) {
	var params closeParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.SessionID == "" {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: sessionId required")
		_ = respond(h.r, resp)
		return
	}

	sid := session.ID(params.SessionID)
	if !state.has(sid) {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId")
		_ = respond(h.r, resp)
		return
	}

	op, err := h.ops.ForSession(sid)
	if err != nil {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId")
		_ = respond(h.r, resp)
		return
	}
	err = op.Run(ctx, func(ctx context.Context, svc capability.SessionService) error {
		_, gerr := svc.Get(sid)
		if gerr != nil {
			resp := newJSONRPCError(req.ID, -32602, "Invalid params: unknown sessionId")
			_ = respond(h.r, resp)
			return nil
		}
		h.machine.detachSession(sid, h.conn, state)
		result, _ := json.Marshal(map[string]any{})
		resp := newJSONRPCResult(req.ID, result)
		_ = respond(h.r, resp)
		return nil
	})
	if err != nil {
		answerOperationRefusal(h.r, req, err)
	}
}

// handleAttach gives a connection a session's output stream from a byte
// offset: the AD-9 reconnect, and the CLAIM by which a fresh client takes back
// a pane it has never seen (nocx-oevq4, the nocx-server design D5).
//
// ONE METHOD FOR BOTH, deliberately. The fresh client differs from the
// reconnecting one in exactly one thing — where it learned the session and the
// offset — and that difference is answered by sessions.live, not by a second
// reattach. The ring, the offsets, the reset and the replays are already this
// handler's, and a second path to them would be the concept implemented twice.
//
//	--> {"jsonrpc":"2.0","id":N,"method":"attach","params":{"sessionId":"...","instanceId":"...","sessionEpoch":1,"offset":1234}}
//
// Result when offset is still in the ring:
//
//	<-- {"jsonrpc":"2.0","id":N,"result":{"resumed":true,"reset":false,"from":1234}}
//
// Result when offset is too old (ring has advanced past it):
//
//	<-- {"jsonrpc":"2.0","id":N,"result":{"resumed":false,"reset":true,"from":5678}}
//
// A refused claim → -32602 carrying data.reason, one of foreign-instance,
// foreign-incarnation or unknown-session (judgeClaim owns which).
// Offset ahead of written → JSON-RPC error (DEFECT 4).
// Duplicate attach on the same connection → JSON-RPC error (DEFECT 3).
//
// A successful attach TAKES the session (D8): whoever held it is told and
// stops holding it, before this connection is given a byte.
func (h sessionOpsHandlers) handleAttach(ctx context.Context, wconn *wsConn, r Responder, state *connState, req jsonrpcRequest) {
	var params attachParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.SessionID == "" {
		resp := newJSONRPCError(req.ID, -32602, "Invalid params: sessionId and offset required")
		_ = respond(r, resp)
		return
	}

	sid := session.ID(params.SessionID)
	machine, _ := h.machine.(*WSServer)

	// A foreign claim first asks the authoritative inventory whether its
	// shell survived. A live shell needs re-adoption; only confirmed absence
	// means the old session ended when the backend restarted.
	if foreignInstance(h.instance, params.InstanceID) {
		// Inventory is read under the same gate as sessions.live. A stale
		// identity alone says nothing about whether its helper shell survived.
		err := h.live.Run(ctx, func(_ context.Context, svc capability.SessionService) error {
			if machine != nil {
				machine.paneMu.Lock()
				defer machine.paneMu.Unlock()
				if _, recovery := machine.findBridgeRecoveryLocked(sid); recovery != nil {
					_ = r.TryError(req.ID, foreignInstanceRefusal())
					return nil
				}
			}
			for _, sess := range svc.List() {
				if sess.ID() == sid && sessionPublished(sess) {
					_ = r.TryError(req.ID, foreignInstanceRefusal())
					return nil
				}
			}
			_ = r.TryError(req.ID, refuseClaim(reasonSessionEndedAfterRestart, "The backend restarted and no longer holds this session"))
			return nil
		})
		if err != nil {
			answerOperationRefusal(r, req, err)
		}
		return
	}

	if machine != nil {
		if refusal := machine.recoverSoftAttach(ctx, wconn, state, params); refusal != nil {
			_ = r.TryError(req.ID, *refusal)
			return
		}
	}
	bridgePending := RPCError{Code: -32000, Message: "The remote session bridge is still being restored"}
	unknown := func() {
		refusal := refuseClaim(reasonUnknownSession, "Invalid params: unknown sessionId")
		if machine != nil && machine.bridgeRecoveryPending(sid) {
			refusal = bridgePending
		}
		_ = r.TryError(req.ID, refusal)
	}
	op, err := h.ops.ForSession(sid)
	if err != nil {
		unknown()
		return
	}
	attached := false
	err = op.Run(ctx, func(ctx context.Context, svc capability.SessionService) error {
		sess, gerr := svc.Get(sid)
		if gerr != nil {
			sess = nil
		}
		if sess != nil && !sessionPublished(sess) {
			// A SESSION NOBODY MAY SEE YET IS NOT ADDRESSABLE, and it is
			// answered as unknown rather than as a new refusal: the caller has
			// no id it is entitled to use, and the open order has not chosen
			// this shell. Handing it over here would let a client race the
			// order and attach to a candidate that is about to lose.
			sess = nil
		}
		if sess == nil {
			unknown()
			return nil
		}

		if refusal := judgeClaim(h.instance, params.InstanceID, params.claimedEpoch(), sess); refusal != nil {
			_ = r.TryError(req.ID, *refusal)
			return nil
		}

		// Reject duplicate attach on the same connection (DEFECT 3).
		// Without this guard, handleOpen already started a ringToConn for the
		// open connection; a second attach on the same session would start
		// another ringToConn, doubling every output byte for that subscriber.
		if state.has(sid) {
			resp := newJSONRPCError(req.ID, -32602, "Invalid params: already attached to this session")
			_ = respond(r, resp)
			return nil
		}

		rx := h.machine.getRx(sid)
		if rx == nil {
			// The registry still holds this session. An unavailable stream
			// is not proof that its helper-owned shell ended.
			_ = r.TryError(req.ID, RPCError{
				Code:    -32000,
				Message: "Session output is not available for attachment; the session has not been declared ended",
			})
			return nil
		}
		generation := rx.parkingGeneration.Load()
		if !rx.lockActive(generation) {
			_ = r.TryError(req.ID, refuseClaim(reasonUnknownSession, "The session is parked beneath an active shell"))
			return nil
		}
		defer rx.activityMu.RUnlock()

		// Serialize the overflow check and ring snapshot against helper-hole
		// recording. A hole after this snapshot is live work for ringToConn;
		// a hole already past the retention bound must refuse the attach before
		// the cursor can jump over its unretained history.
		rx.deliveryMu.Lock()
		if rx.outputGapHistoryOverflow {
			rx.deliveryMu.Unlock()
			_ = r.TryError(req.ID, RPCError{
				Code:    -32000,
				Message: fmt.Sprintf("session output gap history exceeded %d ranges; cannot safely attach", maxSessionOutputGapRecords),
			})
			return nil
		}

		// Reject offsets that run ahead of what the ring has produced (DEFECT 4).
		// ring.ack already validates this; attach must be equally distrustful.
		// An offset > written means the client claims to have received bytes
		// that were never produced — a silent data skip waiting to happen.
		w := rx.ring.writtenLocked()
		if params.Offset > w {
			rx.deliveryMu.Unlock()
			resp := newJSONRPCError(req.ID, -32602, fmt.Sprintf("Invalid params: offset %d exceeds written %d", params.Offset, w))
			_ = respond(r, resp)
			return nil
		}

		// Preserve a hole at the requested cursor. The attach result still
		// names `from`, the first available byte after it, but that offset
		// alone would make the new ringToConn start past the hole. The live
		// notification below is the renderer-facing half; the recording has
		// its own durable recovery metadata.
		_, from, needsReset, hole := rx.ring.snapshot(params.Offset)
		rx.deliveryMu.Unlock()
		if msg := unsafeSessionOffset("attach.from", from); msg != "" {
			_ = r.TryError(req.ID, RPCError{Code: -32603, Message: msg})
			return nil
		}

		var prev *wsConn
		var prevState *connState
		var historyAvailable bool
		if machine != nil {
			var active bool
			prev, prevState, historyAvailable, active = machine.attachPaneSession(rx, sess, wconn, state)
			if !active {
				refusal := refuseClaim(reasonUnknownSession, "The pane's active session changed")
				if rx.bridgeReset.Load() {
					refusal = bridgePending
				}
				_ = r.TryError(req.ID, refusal)
				return nil
			}
		} else {
			prev, prevState, historyAvailable = rx.setSubscriberIfGapHistoryAvailable(wconn, state)
			if historyAvailable {
				state.add(sess)
			}
		}
		if !historyAvailable {
			_ = r.TryError(req.ID, RPCError{
				Code:    -32000,
				Message: fmt.Sprintf("session output gap history exceeded %d ranges; cannot safely attach", maxSessionOutputGapRecords),
			})
			return nil
		}
		if prev != nil && prev != wconn {
			// The take, before this connection is answered: the loser is told,
			// loses the session from its own state, and its pump is woken so
			// it observes that it is no longer the subscriber and stops. The
			// wake is needed because a pump parked in waitForData would
			// otherwise go on holding the session until its next byte.
			h.machine.announceDisplacement(sid, sess.Identity(), prev, prevState)
			rx.ring.wake()
		}

		// The last client to attach owns the next resize (nocx-eidfb.2).
		// If its pane has yet to be measured, the session can continue at
		// its committed size until that window supplies a measurement.
		if reported := params.reportedSize(); reported.Valid() {
			h.machine.takeSize(rx, sess, reported)
		}

		// Read before the ack is built, exactly as handleOpen reads it before
		// ITS ack (nocx-ui8q6.6): registering, when this session ever
		// registered at all, already happened at open — attach only reads the
		// one axis map the transport keeps, under its own lock, and this read
		// changes nothing about it. Nothing about AD-7 moves either: the
		// notification a caller cares about is still replayIntegration below,
		// unchanged in position.
		result := mustMarshal(attachResult{
			Resumed:           !needsReset,
			Reset:             needsReset,
			From:              from,
			AwaitsIntegration: h.machine.sessionAwaitsIntegration(sid),
			AccessEpoch:       accessEpochOf(ctx, h.intents, sid),
		})
		if machine != nil && sess.Kind() == session.KindRemote {
			machine.answerRemoteAttach(rx, sess, wconn, state, r, req.ID, result)
		} else {
			_ = r.TryResult(req.ID, result)
		}

		// The response is queued first, then retained gap facts in the same
		// ordered outbound path. Queue admission is not a delivery receipt:
		// keep the records so a reconnect can replay a gap whose frame a closed
		// outbound pump discarded. The client deduplicates repeated ranges.
		gapQueued := true
		coveredByRetainedGap := false
		gapCursor := params.Offset
		if needsReset {
			gapCursor = from
		}
		rx.deliveryMu.Lock()
		for _, gap := range rx.outputGaps {
			start, end := gap.start, gap.end
			informational := end <= gapCursor
			if informational {
				log.From(ctx).Warn("session output gap notification replayed informationally during attach",
					"session_id", string(sid), "start", start, "end", end, "reason", gap.reason)
			} else if start <= gapCursor {
				// The cursor is still in this lost range. Resume with the part
				// that remains missing at the current cursor, not the old prefix.
				start = gapCursor
				from = end
				coveredByRetainedGap = true
			}
			if end <= gapCursor || start == gapCursor {
				if !enqueueSessionOutputGap(ctx, wconn, sid, start, end, gap.reason) {
					gapQueued = false
					break
				}
				if !informational {
					log.From(ctx).Warn("session output gap notification delivered during attach",
						"session_id", string(sid), "start", start, "end", end, "reason", gap.reason)
				}
			}
		}
		if gapQueued && hole != nil && !coveredByRetainedGap {
			gapQueued = enqueueSessionOutputGap(ctx, wconn, sid, gapCursor, from, hole.reason)
			if gapQueued {
				log.From(ctx).Warn("session output gap notification delivered during attach",
					"session_id", string(sid), "start", gapCursor, "end", from, "reason", hole.reason)
			}
		}
		rx.deliveryMu.Unlock()

		// Files (fm-w8): deliver the dirty paths the session's bindings
		// accumulated while no connection was attached. Runs after the attach
		// response — and after setSubscriber above, so the notifications
		// resolve to THIS connection (spec §5.2: the destination is resolved
		// at emit time, and a reconnect is exactly when the accumulation was
		// made).
		h.machine.flushFilesChanged(sid, wconn)

		// Uploads (upload design §5.3): the same reasoning one step
		// further. A transfer is bounded by its SESSION, so it runs on
		// through a WebSocket drop and can settle with nothing attached;
		// the outcome was retained then, and this is the attach it was
		// retained for.
		h.machine.flushUploadDone(sid, wconn)

		// Lifecycle (ADR-0024 decision 8): a reattached frontend must resume
		// the existing domain, so its current projection is re-emitted to
		// THIS connection — after the attach response and after
		// setSubscriber, like the files flush above. The publisher's
		// ReplayLane bypasses the change-dedupe on purpose: the renderer
		// needs the current state even when no transition happened since it
		// last saw this session.
		h.machine.replayLifecycleFacts(sid)
		h.machine.replayIntegration(sid)
		h.machine.replayToolSurface(sid)
		h.machine.replayPublishFailure(sid)
		h.machine.replayPaneObservation(sid)
		sidBytes, _ := session.IDToBytes(sid)
		if pumpCtx := rx.subscriberContext(wconn); gapQueued && pumpCtx != nil {
			go h.machine.ringToConn(pumpCtx, wconn, sidBytes, rx, from)
		}
		attached = true
		return nil
	})
	if err != nil {
		answerOperationRefusal(wconn, req, err)
		return
	}
	// The screen (nocx-zg3k3.2.15): the frames published while nobody was
	// attached were dropped, and an idle pane publishes no next one, so the
	// attacher asks for the frame the runtime holds. Not left to takeSize
	// above: its repaint is the resize's side effect, and an attach that
	// reports no size has none. Asked AFTER the operation has released the
	// session gate and its lane, so a slow helper's round trip holds up no
	// other session's resize, close or attach; and after the byte replay has
	// started, so it delays no PTY byte.
	if attached {
		h.machine.resendScreen(ctx, sid)
	}
}

// ackHandler answers "ack": ingress-critical ring trimming. It holds no
// capability — the ring is transport-owned state (migration map) — and runs
// inline on the read loop via the ImmediateSubmission.
//
// It is CONNECTION-SCOPED, and that is the whole of nocx-7ih2d: the ack
// cursor is what trim frees bytes against, so the answer to "may this ack
// move it" is "does this connection hold the session", which only the
// subscriber slot knows. The handler set is materialised per connection
// anyway (registration.go), so the connection is simply kept rather than
// looked up.
type ackHandler struct {
	machine sessionMachine
	conn    *wsConn
	log     log.Logger
}

// handleAck processes an ack notification (AD-9 trimming).
//
//	<-- {"jsonrpc":"2.0","method":"ack","params":{"sessionId":"...","offset":1234}}
//
// Offsets that run ahead of what was produced or go backwards are rejected
// with a warn — the server never trusts the client blindly.
func (h ackHandler) handleAck(req jsonrpcRequest) {
	var params ackParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.SessionID == "" {
		h.log.Warn("ack invalid params")
		return
	}

	sid := session.ID(params.SessionID)

	rx := h.machine.getRx(sid)
	if rx == nil {
		h.log.Warn("ack for unknown session", "session_id", string(sid))
		return
	}

	// Only the connection that HOLDS the session may free its bytes
	// (nocx-7ih2d). A displacement takes the claim and leaves the socket up,
	// so the loser goes on being read; an ack it had already queued would
	// otherwise trim the ring past the position the new subscriber's pump is
	// streaming from, and the ring cannot then serve that pump at all. The
	// subscriber slot is the existing owner of "whose session is this" and
	// the same comparison ringToConn makes on every pass; nothing new decides
	// it here.
	if sub, _ := rx.getSubscriber(); sub != h.conn {
		h.log.Warn("ack from a connection that does not hold the session",
			"session_id", string(sid), "conn", h.conn.id)
		return
	}

	if err := rx.ring.ack(params.Offset); err != nil {
		h.log.Warn("ack rejected", "session_id", string(sid), "error", err)
	}
}

// answerOperationRefusal answers a *capability.RefusedError — an admission
// that did not grant the invocation its resource (ADR-8eej3e66 stage 8: a
// wait that ran out, a cancellation, a quarantine). Any other error is
// unexpected and answered as an internal error. A nil error is a no-op.
func answerOperationRefusal(r Responder, req jsonrpcRequest, err error) {
	var rej *capability.RefusedError
	if errors.As(err, &rej) {
		answerOperationRejection(r, req, &rej.Rejection)
		return
	}
	_ = r.TryError(req.ID, RPCError{Code: -32603, Message: err.Error()})
}

// keyedBySession binds one session's resource key to a method whose params
// carry the protocol's authoritative sessionId, never a tab/window/connection
// identity or a caller-selected queue name. connMethods validates before
// admission so malformed requests cannot allocate key state.
//
// Ownership is still checked when the queued handler runs: a preceding detach
// or a concurrent ownership transfer may have changed it since admission.
func keyedBySession(spec methodSpec) methodSpec {
	spec.key = func(raw json.RawMessage) []string {
		var target struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(raw, &target) // already validated by connMethods
		return []string{sessionKey(target.SessionID)}
	}
	return spec
}

// sessionSpecs declares the session-plane control methods. open and attach
// need the connection as identity (subscriber registration); resize and close
// need connState (session ownership); ack is ingress-critical and never
// queues. The OpenOperation and the per-session factory are built here from
// the wired stores (composition root for this domain); both acquire the
// conflict gates (waiting) before the execution lane inside Run, so they
// register on per-operation queue submissions rather than the lane
// submission.
func (s *WSServer) sessionSpecs(sessionGate, configGate control.Admission) []methodSpec {
	openOp := capability.NewOpenOperation(configGate, sessionGate, s.resolver, s.registry)
	var sessionLedger content.LedgerRepository
	if s.contentDB != nil {
		sessionLedger = s.contentDB.Ledger()
	}
	// The lane registrar is taken by assertion because not every machine
	// handed to these handlers has one — the test doubles do not — and a
	// helper-hosted open is the only path that produces a lane at all.
	laneRegistrar, _ := any(s).(lifecycleLaneRegistrar)
	// One opener per server, not one per request: it holds no per-connection
	// state, and the backend's own callers reach the same instance
	// (nocx-dkawo.6).
	s.opener = &sessionOpener{
		op:       openOp,
		launcher: s.remoteLauncher, installer: s.remoteInstaller,
		lifecycle: s.remoteLifecycle, panes: s.layoutReader(),
		ledger: sessionLedger, helper: s.helperSessionOpener,
		settings:      s.settings,
		reattacher:    s.paneShellReattacher,
		laneRegistrar: laneRegistrar,
		paneOpened:    s.paneOpenedNote,
		// The server IS the wire ask (RequestConnectionPassword), the same
		// value the composition root hands the vault and the connection
		// resolver — one asker, three consumers (nocx-1ebrs.44 stamps it on
		// the direct-host config; the resolver wraps it with the remember;
		// the vault's unlock ask is its sibling).
		passwordAsk: s,
	}
	sessionOps := capability.NewSessionOperations(sessionGate, s.registry, s.profileUsage)
	// The whole-domain operation sessions.live reads the registry under, beside
	// the per-session factory the other methods use: the list is about every
	// session and no one of them.
	liveOp := capability.NewSessionOperation(sessionGate, s.registry, s.profileUsage)
	immediate := control.ImmediateSubmission{}
	// AN OPEN IS SHUTDOWN WORK (nocx-oalo1.6.16). It can run for as long as a
	// dial takes, and Stop must not close the session an in-flight open is
	// about to answer for: registering it here makes Stop cancel it and wait
	// for it before the sessions are torn down, so the answer either precedes
	// the shutdown or is never written.
	openSub := &inflightSubmission{inflight: &s.inflight, inner: s.work}
	sessionSub := s.work
	// Completion ordering belongs to a session, not the whole server. All
	// sockets share this scheduler: a blocked intent holds only its own
	// session's FIFO. The slots count running AND queued work, bounding
	// active key workers as well as pending work. Inflight tracking makes
	// Stop cancel and drain admitted tasks before session teardown.
	//
	// THE CAPACITY IS THE RESOURCE ORDER'S, not the old namespace's. It used
	// to be 32, which was a bound on a whole-domain namespace: one tab with
	// 32 queued resizes refused the 33rd request of every other session on
	// the server. Below this submission each key has its own queue and the
	// resource FIFO is what orders one session against itself, so the only
	// thing left for this number to bound is the goroutines: one worker per
	// active key, which the FIFO's own admission limit already caps.
	ordered := &inflightSubmission{
		inflight: &s.inflight,
		inner:    control.NewKeyedOrderedSubmission("session-ops"),
	}
	// The instance identity is read ONCE, here, where the registry is: a
	// handler judging a claim needs the value, never the registry.
	instance := s.instanceIdentity()
	return []methodSpec{
		reg(openSub, catalog.OpOpen, params(validateOpenRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := openHandlers{opener: s.opener, sess: s, log: s.log, intents: s.paneIntentSource}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleOpen(ctx, w, r, state, req) }
		}),
		// THE ONE ACTION A PERSON TAKES ON A CONNECTION (design §5.3, §5.6;
		// nocx-oalo1.5.4). It runs on the same submission as `open`, because it
		// IS an open: the one open path, with the old connection closed first.
		reg(openSub, catalog.OpPaneReconnect, params(validatePaneReconnectRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := paneReconnectHandlers{machine: s, r: r, w: w}
			return func(ctx context.Context, req jsonrpcRequest) { h.handle(ctx, req) }
		}),
		// THE OTHER ACTION ON A CONNECTION'S AXIS: redial a far helper that
		// was serving and is gone (ADR-727g63tr decision 2). It rides the same
		// work submission as the reconnect whose axis it belongs to, wakes a
		// background decision and answers at once, and it never installs.
		reg(openSub, catalog.OpConnectionHelperRefresh, params(validateConnectionHelperRefreshRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := connectionHelperRefreshHandlers{machine: s, r: r, w: w}
			return func(ctx context.Context, req jsonrpcRequest) { h.handle(ctx, req) }
		}),
		keyedBySession(reg(ordered, catalog.OpDetach, params(validateDetachRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := sessionOpsHandlers{ops: sessionOps, r: r, instance: instance, conn: w, machine: s}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleDetach(ctx, state, req) }
		})),
		keyedBySession(reg(ordered, catalog.OpSessionVisibility, params(validateVisibilityRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			return func(ctx context.Context, req jsonrpcRequest) {
				var p visibilityParams
				_ = json.Unmarshal(req.Params, &p)
				_ = r.TryResult(req.ID, mustMarshal(visibilityResult{Applied: s.reportVisibility(ctx, w, p)}))
			}
		})),
		keyedBySession(reg(ordered, catalog.OpSessionIntent, params(validateSessionIntentRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := sessionIntentHandler{source: s.paneIntentSource, r: r, state: state, server: s}
			return func(ctx context.Context, req jsonrpcRequest) { h.handle(ctx, req) }
		})),
		keyedBySession(reg(ordered, catalog.OpResize, params(validateResizeRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := sessionOpsHandlers{ops: sessionOps, r: r, instance: instance, machine: s}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleResize(ctx, state, req) }
		})),
		keyedBySession(reg(ordered, catalog.OpClose, params(validateCloseRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := sessionOpsHandlers{ops: sessionOps, r: r, instance: instance, machine: s}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleClose(ctx, state, req) }
		})),
		keyedBySession(reg(sessionSub, catalog.OpAttach, params(validateAttachRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := sessionOpsHandlers{ops: sessionOps, live: liveOp, r: r, instance: instance, machine: s, intents: s.paneIntentSource}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleAttach(ctx, w, r, state, req) }
		})),
		// Recovery metadata shares the session operation queue with attach and
		// the live-session list; it is read as part of reclaiming one claim.
		whenAvailable(keyedBySession(regResponder(sessionSub, catalog.OpSessionRecoveryStatus, params(validateSessionRecoveryStatusRaw), func(r Responder) handlerFunc {
			h := sessionRecoveryStatusHandlers{ops: sessionOps, store: s.sessionRecorder, instance: instance, r: r}
			return h.handle
		})), func() bool { return s.sessionRecorder != nil }, "session recovery status is unavailable"),
		// sessions.live is the session plane's read, and it rides the same
		// per-operation queue as attach: the two are one act for a fresh
		// client — ask what is alive, take one — and a list answered under a
		// different admission than the claim it feeds would be a list that can
		// be admitted while every claim it names is refused.
		regResponder(sessionSub, catalog.OpSessionsLive, params(validateSessionsLiveRaw), func(r Responder) handlerFunc {
			h := sessionsLiveHandlers{
				op: liveOp, rings: s, panes: &s.paneMu, r: r, log: s.log,
				helperUpdateRecovery: s.getHelperUpdateRecovery, recoveringBindings: s.recoveringSessionBindingsLocked,
			}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleSessionsLive(ctx, req) }
		}),

		reg(immediate, catalog.OpAck, params(validateAckRaw), func(w *wsConn, state *connState, r Responder) handlerFunc {
			h := ackHandler{machine: s, conn: w, log: s.log}
			return func(ctx context.Context, req jsonrpcRequest) { h.handleAck(req) }
		}),
	}
}

// ── session-plane ingress bounds ───────────────────────────────────────────
//
// open, resize, close, attach and ack take session ids — server-minted, so
// the 32-hex shape is the honest check (an id that is not one can never
// resolve, and the shape's owner is session.IDToBytes) — terminal sizes
// (uint16 by wire type, nonzero where a size of zero is meaningless) and
// byte offsets (uint64 by wire type). A rejected request is answered
// -32602 before the handler runs, so a bad session id never crosses into
// the capability or the ring.

// maxShellPinRunes bounds the open's shell pin. The product pins are
// bash|zsh|unknown|auto — 7 characters at most — and anything else is
// deliberately ignored with a warn (detection is the safe degrade, and the
// launcher refuses unmapped kinds if one slips past), so the validator
// bounds and does not refuse: refusing would turn the documented degrade
// into a failed open.
const maxShellPinRunes = 32

// validateOpenRaw is the registered validator for "open": cols and rows are
// required and nonzero (a zero-size terminal is meaningless), kind is the
// two-value enum the handler actually branches on, and the ssh branch needs
// a target. profileId and host are optional (a local open carries neither);
// when present they are held to the same bounds the seam methods apply, and
// host/user reach the ssh subprocess, so control characters are refused.
// validatePaneReconnectRaw is `pane.reconnect`'s shape: the pane and the epoch
// the offer carried, and nothing else. Both are required — a press with no
// epoch is a press about a state nobody named — and neither may be null.
func validatePaneReconnectRaw(raw json.RawMessage) string {
	return validateReconnectPressRaw(raw, true)
}

func validateReconnectPressRaw(raw json.RawMessage, allowsAction bool) string {
	var p paneReconnectParams
	if msg := decodeObject(raw, &p, "paneId", "connectionEpoch", "action"); msg != "" {
		return msg
	}
	if msg := requireFields(raw, "paneId", "connectionEpoch"); msg != "" {
		return msg
	}
	if p.PaneID == "" {
		return "paneId is required"
	}
	if msg := validateStringBound("paneId", p.PaneID, maxIDRunes); msg != "" {
		return msg
	}
	if p.ConnectionEpoch < 1 {
		return "connectionEpoch must be at least 1"
	}
	if p.Action != nil && !allowsAction {
		return "action is not accepted"
	}
	if p.Action != nil && *p.Action != "open-plain" && *p.Action != "soft" {
		return "action must be open-plain or soft"
	}
	return ""
}

func validateOpenRaw(raw json.RawMessage) string {
	var p openParams
	if msg := decodeObject(raw, &p, "cols", "rows", "port", "restore", "park", "typedOptions"); msg != "" {
		return msg
	}
	if p.Cols == 0 {
		return "cols is required"
	}
	if p.Rows == 0 {
		return "rows is required"
	}
	// kind is a closed set: absent or "local" opens a local PTY, "ssh" opens
	// an SSH channel. The handler only branches on "ssh", so an unrecognised
	// kind would silently open a local session — the wrong kind of session
	// for a caller that believes it is connecting to a host. Refuse it
	// rather than let a typo'd kind open the wrong one.
	//
	// "local" is in the set because callers SEND it: the closed set was
	// first written as ssh-or-absent, which the container gate refused at
	// session open for every local session in the product. A closed set has
	// to be read off what the product sends, never off what the handler
	// happens to branch on.
	if p.Kind != "" && p.Kind != "ssh" && p.Kind != "local" {
		return `kind must be "ssh", "local", or absent`
	}
	if p.Restore && p.PaneID == "" {
		return "restore requires a pane"
	}
	if p.Kind == "ssh" && p.ProfileID == "" && p.Host == "" {
		return "profileId or host is required for an ssh session"
	}
	if p.ProfileID != "" {
		if msg := validateStringBound("profileId", p.ProfileID, maxIDRunes); msg != "" {
			return msg
		}
	}
	// The option-like check applies to the branch the handler actually dials
	// a typed host on. With a profileId present the handler resolves the
	// stored profile and never reads p.Host at all, and the resolver applies
	// the same refusal to the STORED host; with kind "local" there is no ssh
	// to hand a dash to. Refusing a dash on those branches would reject a
	// request over a field nothing reads.
	if p.Kind == "ssh" && p.ProfileID == "" {
		if msg := validateSSHHost("host", p.Host); msg != "" {
			return msg
		}
	} else if msg := validateStringBound("host", p.Host, maxHostRunes); msg != "" {
		return msg
	}
	if msg := validateStringBound("user", p.User, maxUserRunes); msg != "" {
		return msg
	}
	// port is the destination's own fact, and only a direct-host ssh open can
	// carry one: a saved profile's port belongs to the connection, and a local
	// session has no destination at all. Out of range is refused rather than
	// clamped — a clamped 0 would silently mean "the default", which is the
	// loss this field exists to end (nocx-u0yy1).
	//
	// THE CONTRACT AND THIS VALIDATOR ANSWER THE SAME MATRIX, including the
	// raw KEY: a profileId is refused even when it is empty, because the
	// branch a caller picked is what the field names, not whether that branch
	// happens to have a value. The number is checked as a mathematical
	// integer — the contract's `type: integer` — before it narrows to the
	// opener's int, so `22.0` and `2.2e1` are 22 on both sides.
	if p.Port != nil {
		if *p.Port != math.Trunc(*p.Port) || *p.Port < 1 || *p.Port > 65535 || math.IsInf(*p.Port, 0) || math.IsNaN(*p.Port) {
			return "port must be an integer between 1 and 65535"
		}
		if p.Kind != "ssh" {
			return "port is only meaningful for a direct-host ssh open"
		}
		if p.Host == "" {
			return "host is required when a port is named"
		}
		if requireFields(raw, "profileId") == "" {
			return "port is only meaningful for a direct-host ssh open"
		}
	}
	if utf8.RuneCountInString(p.Shell) > maxShellPinRunes {
		return fmt.Sprintf("shell exceeds %d characters", maxShellPinRunes)
	}
	// The parent edge (nocx-9hu9d) is optional — a root session carries none —
	// but a present one must be COMPLETE and well-shaped. Half an identity is
	// the bare parentId the full identity exists to replace, and it is refused
	// here rather than left for the registry, because a shape that cannot name
	// a session should never reach it. Both ids are server-minted 32-hex
	// (session.IDToBytes owns that shape for both), and the epoch is minted
	// from 1, so zero names no incarnation.
	// The pane is frontend-minted and UNTRUSTED (design §7), so its SHAPE is
	// checked here and its EXISTENCE by the chain walk in the handler. Both,
	// because they are different answers: before this, a malformed id went
	// straight to WorkspaceForPane, which can only report "no such pane", so
	// "you sent nonsense" and "that pane is gone" came back as one fact.
	// Absent is legitimate — a session attached to no recorded pane.
	if p.PaneID != "" {
		if msg := layoutID("paneId", p.PaneID); msg != "" {
			return msg
		}
	}
	// The starting directory is a LOCAL open's fact (nocx-ouru5.1.4): a far
	// login shell starts where that host says, so an ssh open carrying one
	// would be carrying a value nothing acts on. Refused here rather than one
	// hop later, because the helper's own refusal is about its wire and says
	// nothing to a renderer that sent the field.
	if p.Cwd != "" {
		if p.Kind == "ssh" {
			return "cwd cannot be named for an ssh session"
		}
		if msg := boundedRunes("cwd", p.Cwd, maxCwdRunes); msg != "" {
			return msg
		}
	}
	if p.Park != nil {
		if p.Kind != "ssh" || p.PaneID == "" {
			return "park requires an ssh open in an existing pane"
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		var target sessionWireRef
		if msg := decodeObject(fields["park"], &target, "sessionId", "instanceId", "sessionEpoch"); msg != "" {
			return "park: " + msg
		}
		if validateSessionIDShape(target.SessionID) != "" || validateSessionIDShape(target.InstanceID) != "" || target.SessionEpoch == 0 {
			return "park must name a complete session incarnation"
		}
	}

	if p.TypedOptions != nil {
		if p.Park == nil || p.Host == "" || requireFields(raw, "profileId") == "" {
			return "typedOptions requires a host and a parked local session"
		}
		// The open frame's existing transport budget bounds the complete
		// option list. The resolver returns a plain verdict for unsupported
		// argv instead of rejecting the person's original command here.
		for _, option := range p.TypedOptions {
			if option == "" {
				return "typedOptions must contain nonempty option words"
			}
		}
	}

	if p.Parent != nil {
		if msg := validateSessionIDShape(p.Parent.SessionID); msg != "" {
			return "parent.sessionId " + msg
		}
		if msg := validateSessionIDShape(p.Parent.InstanceID); msg != "" {
			return "parent.instanceId " + msg
		}
		if p.Parent.SessionEpoch == 0 {
			return "parent.sessionEpoch is required and starts at 1"
		}
	}
	return ""
}

// portOrZero is the wire's optional port as the opener's plain one: absent
// and zero are one fact at this layer ("the caller chose no port"), and the
// wire refuses a present zero before this runs — see validateOpenRaw.
func portOrZero(port *float64) int {
	if port == nil {
		return 0
	}
	return int(*port)
}

// validateResizeRaw is the registered validator for "resize": the sessionId
// must be a real server-minted id, and cols/rows nonzero.
func validateResizeRaw(raw json.RawMessage) string {
	var p resizeParams
	if msg := decodeObject(raw, &p, "sessionId", "cols", "rows"); msg != "" {
		return msg
	}
	if p.SessionID == "" {
		return "sessionId is required"
	}
	if msg := validateSessionIDShape(p.SessionID); msg != "" {
		return "sessionId " + msg
	}
	if p.Cols == 0 {
		return "cols is required"
	}
	if p.Rows == 0 {
		return "rows is required"
	}
	return ""
}

func validateDetachRaw(raw json.RawMessage) string {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	if msg := decodeObject(raw, &p, "sessionId"); msg != "" {
		return msg
	}
	if p.SessionID == "" {
		return "sessionId is required"
	}
	if msg := validateSessionIDShape(p.SessionID); msg != "" {
		return "sessionId " + msg
	}
	return ""
}

// validateCloseRaw is the registered validator for "close": the sessionId
// must be a real server-minted id.
func validateCloseRaw(raw json.RawMessage) string {
	var p closeParams
	if msg := decodeObject(raw, &p, "sessionId", "restoreLocal"); msg != "" {
		return msg
	}
	if p.SessionID == "" {
		return "sessionId is required"
	}
	if msg := validateSessionIDShape(p.SessionID); msg != "" {
		return "sessionId " + msg
	}
	return ""
}

// validateAttachRaw is the registered validator for "attach": the sessionId
// must be a real server-minted id. offset is uint64 by wire type and 0 (from
// the start of the ring) is ordinary — the handler checks the offset against
// what the ring actually wrote.
//
// The claimed identity is OPTIONAL and, when present, must be WELL SHAPED
// (nocx-oevq4). Both halves matter and they are different answers: "you sent
// nonsense" is refused here by shape, and "that identity names another
// backend" is a fact about a claim, decided by the handler and told apart by
// data.reason. Before the open params drew that line, a malformed pane id went
// straight to the store, which could only report "no such pane".
func validateAttachRaw(raw json.RawMessage) string {
	var p attachParams
	if msg := decodeObject(raw, &p, "sessionId"); msg != "" {
		return msg
	}
	if p.SessionID == "" {
		return "sessionId is required"
	}
	if msg := validateSessionIDShape(p.SessionID); msg != "" {
		return "sessionId " + msg
	}
	if p.InstanceID != "" {
		if msg := validateSessionIDShape(p.InstanceID); msg != "" {
			return "instanceId " + msg
		}
	}
	if p.SessionEpoch != nil && *p.SessionEpoch == 0 {
		return "sessionEpoch starts at 1"
	}
	if msg := unsafeSessionOffset("offset", p.Offset); msg != "" {
		return msg
	}
	return ""
}

// validateAckRaw is the registered validator for the "ack" notification:
// the sessionId must be a real server-minted id. ack is ingress-critical
// (registration.go), so this runs inline on the read loop and is deliberately
// trivial: decode and two string checks, no allocation beyond the struct.
func validateAckRaw(raw json.RawMessage) string {
	var p ackParams
	if msg := decodeObject(raw, &p, "sessionId"); msg != "" {
		return msg
	}
	if p.SessionID == "" {
		return "sessionId is required"
	}
	if msg := validateSessionIDShape(p.SessionID); msg != "" {
		return "sessionId " + msg
	}
	if msg := unsafeSessionOffset("offset", p.Offset); msg != "" {
		return msg
	}
	return ""
}
