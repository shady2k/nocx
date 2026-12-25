package transport

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/apicoll"
	"github.com/shady2k/nocx/internal/apifetch"
	"github.com/shady2k/nocx/internal/apisend"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/backup"
	agentharness "github.com/shady2k/nocx/internal/harness"

	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/commandnames"
	"github.com/shady2k/nocx/internal/completion"
	"github.com/shady2k/nocx/internal/connectfwd"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/diagnostics"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/git"
	"github.com/shady2k/nocx/internal/git/registry"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/importer"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/note"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/operation/domains"
	"github.com/shady2k/nocx/internal/operation/schedule"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/settings"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/snippet"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/sudoask"
	"github.com/shady2k/nocx/internal/transport/control"
	"github.com/shady2k/nocx/internal/transport/outbound"
	"github.com/shady2k/nocx/internal/tunnel"
	"github.com/shady2k/nocx/internal/uistate"
	"github.com/shady2k/nocx/internal/vault"
	"github.com/shady2k/nocx/internal/version"
	gossh "golang.org/x/crypto/ssh"
)

// sessionRx wraps a session's output ring together with the current attached
// subscriber. It lives connection-independently so the ring survives a
// disconnect and a reattached connection becomes the new subscriber. Exactly
// one monitorExit goroutine is started per session (via monitorOnce).
type sessionRx struct {
	// The parking transition waits for admitted effects to finish before
	// changing binding. The generation also fences queued effects on restore.
	activityMu           sync.RWMutex
	parkingGeneration    atomic.Uint64
	parking              atomic.Pointer[parkedPane]
	ring                 *outputRing
	mu                   sync.Mutex // protects subscriber, subState
	subscriber           *wsConn    // current attached connection (nil if none)
	subState             *connState // subscriber's connection-scoped state
	subscriberGeneration uint64     // each attachment has a distinct input binding
	screenResetRevision  uint64     // visibility fence allocated with the current subscriber slot
	monitorOnce          sync.Once
	bridgeReset          atomic.Bool // intentional detach of a remote bridge
	softReadoptPending   atomic.Bool // replacement bridge awaits the reconnect answer
	closeCompleted       atomic.Bool // explicit closer owns pane admissions
	closeRequested       atomic.Bool // expected exit intent, retained even after rx removal
	// deliveryMu linearizes binary PTY frames and effects before they enter
	// the shared outbound queue. Effects wait in this bounded list until the
	// per-pump cursor reaches their exact stream offset.
	deliveryMu               sync.Mutex
	deliveryConn             *wsConn
	deliveryOffset           uint64
	pendingEffects           []pendingSessionEffect
	outputGaps               []sessionOutputGapRecord
	outputGapHistoryOverflow bool
	// effectWake is a broadcast generation. Closing it wakes every parked pump
	// when an effect arrives; the next loop snapshots the replacement channel.
	effectWake chan struct{}
	// screen offer state is per attached subscriber and coalesces to the
	// newest required full-frame revision. A prompt effect cannot pass the
	// outbound queue until that lower bound is offered first.
	screenMu              sync.Mutex
	screenOfferConn       *wsConn
	screenOfferCtx        context.Context
	screenOfferCancel     context.CancelFunc
	screenOfferWake       chan struct{}
	screenOfferedRevision uint64
	screenOfferTarget     uint64
	screenOfferFailure    uint64
	screenOfferFrameBytes int
	screenOfferRunning    bool
	// recoveryMu guards the recording's newest unsettled answer to
	// "what does this session's output no longer hold" (nocx-zg3k3.14.24).
	// The RECORDER publishes it; the session's output pump delivers it. The
	// slot holds one revision because only the newest is true, and the pump
	// is the party that may wait for a client's socket.
	recoveryMu      sync.Mutex
	recoveryConn    *wsConn
	recoveryPending json.RawMessage
	// inputStalled is true from the moment this session's write queue
	// refuses a frame until it accepts one again. It exists to make the
	// notification fire once per stall rather than once per keystroke:
	// a person holding a key against a stuck channel would otherwise
	// raise a hundred of them.
	inputStalled atomic.Bool
	// incarnation names the SESSION this receiver belongs to, and it is the
	// fence teardown turns on (nocx-oalo1.7.2, AD-9): a re-attachment adopts
	// the same session id under a new epoch, so an old incarnation's
	// monitorExit that arrives late must not take the NEW receiver — or
	// anything else keyed by that id — down with it. Guarded by ringsMu, like
	// the map this rx lives in.
	incarnation    session.Identity
	hasIncarnation bool
	exitCleaned    chan struct{} // closed after this receiver's ID-keyed teardown
	afterExit      func()        // carrier release handed back after a close deadline, under ringsMu
}

type sessionRecorderDrain struct {
	active int
	done   chan struct{}
}

const maxPendingSessionEffects = 64

type pendingSessionEffect struct {
	conn           *wsConn
	offset         uint64
	waitForBytes   bool
	screenRevision uint64
	method         string
	params         json.RawMessage
}

const maxSessionOutputGapRecords = 128

type sessionOutputGapRecord struct {
	start  uint64
	end    uint64
	reason string
}

// setSubscriber installs wconn as the session's one subscriber and RETURNS
// WHOEVER IT REPLACED, which is the whole of D8 at this seam: one client owns
// a session, and the displacement is a fact the caller has to act on rather
// than something that quietly happened.
//
// The slot was always single — it replaced its occupant silently, so the
// displaced client went on rendering a stream it no longer owned and offering
// a keyboard whose bytes the backend would refuse. Returning the previous pair
// is what lets the caller tell it (session.displaced), drop the session from
// its connection state and stop its pump. A nil first return means the slot
// was empty; the same connection re-installing itself returns itself, and the
// caller compares before announcing anything.
func (rx *sessionRx) setSubscriber(wconn *wsConn, state *connState) (*wsConn, *connState) {
	rx.mu.Lock()
	prevConn, prevState := rx.subscriber, rx.subState
	rx.subscriber = wconn
	rx.subState = state
	rx.subscriberGeneration++
	rx.screenResetRevision = nextScreenVisibilityRevision.Add(1)
	rx.deliveryMu.Lock()
	rx.deliveryConn = wconn
	rx.deliveryOffset = 0
	rx.pendingEffects = nil
	rx.deliveryMu.Unlock()
	rx.resetScreenOffer(wconn)
	rx.mu.Unlock()
	// The ring is told, because it has two consumers now and only one of
	// them is allowed to free it on nobody's behalf (nocx-22k1c.1). This
	// mutator and clearSubscriber are the flag's only writers, which is what
	// keeps it a mirror of the slot rather than a second answer to "is
	// anybody attached".
	rx.ring.setAttached(true)
	return prevConn, prevState
}

// setSubscriberIfGapHistoryAvailable installs the claimant only while the
// replay archive is complete. The overflow check, subscriber mirror, and ring
// attachment bit share the delivery lock with recordOutputHole, so a reset
// after this point is live work for ringToConn rather than a lost old range.
func (rx *sessionRx) setSubscriberIfGapHistoryAvailable(wconn *wsConn, state *connState) (*wsConn, *connState, bool) {
	rx.mu.Lock()
	rx.deliveryMu.Lock()
	if rx.outputGapHistoryOverflow {
		rx.deliveryMu.Unlock()
		rx.mu.Unlock()
		return nil, nil, false
	}
	prevConn, prevState := rx.subscriber, rx.subState
	rx.subscriber = wconn
	rx.subState = state
	rx.subscriberGeneration++
	rx.screenResetRevision = nextScreenVisibilityRevision.Add(1)
	rx.deliveryConn = wconn
	rx.deliveryOffset = 0
	rx.pendingEffects = nil
	rx.ring.setAttached(true)
	rx.deliveryMu.Unlock()
	rx.resetScreenOffer(wconn)
	rx.mu.Unlock()
	return prevConn, prevState, true
}

func (rx *sessionRx) getSubscriber() (*wsConn, *connState) {
	rx.mu.Lock()
	defer rx.mu.Unlock()
	return rx.subscriber, rx.subState
}

// clearSubscriber drops the subscriber slot iff it still holds wconn —
// connection teardown. A newer subscriber (a reattach that replaced this
// connection) is preserved. The slot is what the lifecycle establishment
// acknowledgement validates against (decision 9): a detached connection's
// late ack must never release an accept, and with the slot cleared on
// teardown it cannot.
//
// It RETURNS WHETHER THE SLOT EMPTIED, which is the closing event of the
// foreground interval (nocx-eidfb.2): the session's size belongs to the
// client that attached last, from the moment its report reaches the channel
// until another client replaces it or this returns true. Reported rather
// than inferred, because "this connection went away" and "nobody is holding
// the session any more" are different facts — a displaced connection's
// teardown is the first without being the second — and only the slot can
// tell them apart.
func (rx *sessionRx) clearSubscriber(wconn *wsConn) bool {
	rx.mu.Lock()
	if rx.subscriber == wconn {
		rx.subscriber = nil
		rx.subState = nil
		rx.screenResetRevision = nextScreenVisibilityRevision.Add(1)
		rx.resetScreenOffer(nil)
		rx.deliveryMu.Lock()
		rx.deliveryConn = nil
		rx.deliveryOffset = 0
		rx.pendingEffects = nil
		rx.deliveryMu.Unlock()
		rx.mu.Unlock()
		// THE MOMENT THE INTERVAL OPENS. From here until a subscriber is
		// installed again, the ring's consumer is the recorder, and a writer
		// already parked against a client that will never ack is released by
		// the signal this sends.
		rx.ring.setAttached(false)
		return true
	}
	rx.mu.Unlock()
	return false
}

func (rx *sessionRx) beginDelivery(ctx context.Context, wconn *wsConn, offset uint64) {
	rx.deliveryMu.Lock()
	if ctx.Err() == nil && rx.deliveryConn == wconn {
		rx.deliveryOffset = offset
	}
	rx.deliveryMu.Unlock()
}

// recordOutputHole places the ring hole and its notification record in one
// transport-owned interval. The ring may advance past the hole after the
// recorder consumes it, so the notification cannot be derived from the
// retained replay window later. Retain a bounded archive for the session
// lifetime: outbound queue admission is not proof the peer received it, and
// this wire has no acknowledgement for an informational gap. Once the bound
// is reached, later attaches fail visibly rather than resume without history.
func (rx *sessionRx) recordOutputHole(lost uint64, reason string) {
	if lost == 0 {
		return
	}
	rx.deliveryMu.Lock()
	defer rx.deliveryMu.Unlock()
	start := rx.ring.writtenLocked()
	rx.ring.hole(lost, reason)
	if len(rx.outputGaps) >= maxSessionOutputGapRecords {
		rx.outputGapHistoryOverflow = true
		return
	}
	rx.outputGaps = append(rx.outputGaps, sessionOutputGapRecord{
		start: start, end: start + lost, reason: reason,
	})
}

func (rx *sessionRx) effectWakeSnapshot() <-chan struct{} {
	rx.deliveryMu.Lock()
	defer rx.deliveryMu.Unlock()
	return rx.effectWake
}

func (rx *sessionRx) signalEffectWake() {
	rx.deliveryMu.Lock()
	close(rx.effectWake)
	rx.effectWake = make(chan struct{})
	rx.deliveryMu.Unlock()
}

// publishRecovery records the recording's newest answer for wconn, replacing
// any revision not yet delivered, and wakes the session's output pump.
//
// REPLACED, NOT QUEUED: every reader wants the newest answer, and a backlog of
// superseded ones would both make a person watch the number walk through its
// own history and let the notification become the reason the client is behind.
func (rx *sessionRx) publishRecovery(wconn *wsConn, params json.RawMessage) {
	rx.recoveryMu.Lock()
	rx.recoveryConn = wconn
	rx.recoveryPending = params
	rx.recoveryMu.Unlock()
	rx.signalEffectWake()
}

// takeRecovery returns the revision waiting for wconn, or nil, and clears the
// slot: a revision published for a connection that is no longer the
// subscriber is not this pump's to deliver.
func (rx *sessionRx) takeRecovery(wconn *wsConn) json.RawMessage {
	rx.recoveryMu.Lock()
	defer rx.recoveryMu.Unlock()
	if rx.recoveryConn != wconn || len(rx.recoveryPending) == 0 {
		return nil
	}
	params := rx.recoveryPending
	rx.recoveryPending = nil
	rx.recoveryConn = nil
	return params
}

func (rx *sessionRx) deliveryCursor(wconn *wsConn) (uint64, bool) {
	rx.deliveryMu.Lock()
	defer rx.deliveryMu.Unlock()
	return rx.deliveryOffset, rx.deliveryConn == wconn
}

func (rx *sessionRx) deliveryLimitLocked(wconn *wsConn, offset uint64, max int) int {
	for _, effect := range rx.pendingEffects {
		if effect.conn == wconn && effect.waitForBytes && effect.offset > offset {
			distance := effect.offset - offset
			// max is a positive byte-slice length; only narrow after proving
			// the stream distance is smaller than that platform-sized value.
			if distance < uint64(max) { //nolint:gosec
				return int(distance) //nolint:gosec
			}
		}
	}
	return max
}

func (rx *sessionRx) enqueueDueEffectsLocked(wconn *wsConn, offset uint64) bool {
	if rx.deliveryConn != wconn {
		return true
	}
	for len(rx.pendingEffects) > 0 {
		effect := rx.pendingEffects[0]
		if effect.conn != wconn {
			rx.pendingEffects = rx.pendingEffects[1:]
			continue
		}
		if effect.waitForBytes && effect.offset > offset {
			return true
		}
		if effect.screenRevision > 0 {
			_, _, offered, failed, _, _, ok := rx.screenOfferSnapshot(wconn)
			if !ok || failed >= effect.screenRevision {
				// A disconnected/replaced subscriber or an unofferable frame
				// cancels the dependent observation. Never deliver it against
				// an older accepted screen.
				rx.pendingEffects = rx.pendingEffects[1:]
				continue
			}
			if offered < effect.screenRevision {
				return false
			}
		}
		if err := wconn.TryNotify(effect.method, effect.params); err != nil {
			return false
		}
		rx.pendingEffects = rx.pendingEffects[1:]
	}
	return true
}

func (rx *sessionRx) enqueueDueEffects(wconn *wsConn, offset uint64) bool {
	rx.deliveryMu.Lock()
	defer rx.deliveryMu.Unlock()
	return rx.enqueueDueEffectsLocked(wconn, offset)
}

func (rx *sessionRx) queueEffect(wconn *wsConn, offset uint64, waitForBytes bool, screenRevision uint64, method string, params json.RawMessage) (accepted, coalesced bool) {
	rx.deliveryMu.Lock()
	if rx.deliveryConn != wconn {
		rx.deliveryMu.Unlock()
		return false, false
	}
	if waitForBytes && len(rx.pendingEffects) >= maxPendingSessionEffects {
		// A newer prompt boundary supersedes an older boundary that has not
		// reached the client yet. Remove the oldest one, but keep intervening
		// effects in their original order and reserve the slot for this latest
		// boundary. This keeps the current B fence bounded and deliverable under
		// backpressure instead of letting its suffix escape without a fence.
		for i := range rx.pendingEffects {
			if rx.pendingEffects[i].conn == wconn && rx.pendingEffects[i].waitForBytes {
				copy(rx.pendingEffects[i:], rx.pendingEffects[i+1:])
				rx.pendingEffects = rx.pendingEffects[:len(rx.pendingEffects)-1]
				coalesced = true
				break
			}
		}
	}
	if len(rx.pendingEffects) >= maxPendingSessionEffects {
		rx.deliveryMu.Unlock()
		return false, coalesced
	}
	if !waitForBytes && len(rx.pendingEffects) >= maxPendingSessionEffects-1 {
		hasBoundary := false
		for _, pending := range rx.pendingEffects {
			if pending.conn == wconn && pending.waitForBytes {
				hasBoundary = true
				break
			}
		}
		if !hasBoundary {
			rx.deliveryMu.Unlock()
			return false, coalesced
		}
	}
	rx.pendingEffects = append(rx.pendingEffects, pendingSessionEffect{
		conn: wconn, offset: offset, waitForBytes: waitForBytes, screenRevision: screenRevision, method: method, params: params,
	})
	rx.deliveryMu.Unlock()
	// Wake a ring pump parked on an empty stream so it can flush an effect
	// whose marker bytes were already queued before this event arrived.
	rx.signalEffectWake()
	rx.ring.wake()
	return true, coalesced
}

type WSServer struct {
	boundEffectWaits     sync.Map
	panelPolicy          assistant.GlobalPolicy
	helperUpdateRecovery atomic.Pointer[helperUpdateRecoveryFunc]
	lifetimeCtx          context.Context
	log                  log.Logger
	registry             session.Registry
	server               *http.Server
	port                 int
	// heartbeatReadWindow bounds how long a half-open connection may hold its
	// session before an inbound frame proves the peer is still present.
	heartbeatReadWindow time.Duration
	// openStep is the test's hold on one open, at a named step. It exists
	// because the intervals this package has to keep ordered — the answer's
	// acceptance against a withdrawal, the subscriber install against a
	// socket's teardown, the open's cleanup against a closer's — are between
	// two goroutines of the real server, and a fake can widen none of them:
	// a barrier can only stop the open where it already is. Production never
	// sets it (only a _test.go file assigns it), so every call below is a nil
	// check. See ws_open_commit_point_test.go.
	openStep func(step string)

	// Per-launch capability token (bead nocx-hl3).
	token       string
	tokenSource io.Reader // entropy source; crypto/rand default
	origins     OriginPolicy

	// listenAddress is the address the listener actually bound, resolved
	// once in Start. Port alone cannot answer "where is the WS server",
	// because the host half is a configuration choice — see Addr.
	listenAddress string
	listener      net.Listener
	upgrader      websocket.Upgrader
	// Optional profile/group stores for the connection-manager control
	// plane (profiles.*, groups.*). When nil, those methods return a
	// JSON-RPC error.
	profiles profile.ProfileRepository
	groups   profile.GroupRepository
	// credentials is the consumer store: mutations and existence. It
	// cannot return material — that is what SecretStore dropping Get is
	// for — so a handler holding it cannot read a secret without a stance.
	credentials credential.SecretStore
	// material is the composition-only backend the Resolver is built from,
	// and credentialResolver is the only thing in this package that may
	// touch it: its Get takes no stance (nocx-k41yv).
	material credential.MaterialStore
	// unsealer raises the vault's own unlock for an operation read. Wired
	// at the composition root, nil in a harness with no prompt carrier —
	// never discovered from the store by a type assertion, which is how a
	// wiring slip would have become "the unlock silently never appears".
	unsealer credential.Unsealer
	// Vault lifecycle for vault.* RPC methods. When nil, those methods return a
	// JSON-RPC error.
	vaultLifecycle VaultLifecycle
	vaultReset     VaultResetService
	// Native dialog capability (dialog.* RPCs). When nil, those methods
	// return -32601: the dev-web harness has no Wails runtime to open a
	// dialog with. Set post-construction from main.go's WailsApp.startup,
	// which is the only place the Wails context exists; guarded because the
	// handler may read it while startup assigns it.
	dialogMu      sync.RWMutex
	dialogService DialogService
	// Native URL-open capability (shell.openUrl). When nil, the method
	// returns -32601: the dev-web harness has no Wails runtime to open a
	// browser with. Set post-construction from main.go's WailsApp.startup,
	// guarded like the dialog service.
	urlMu     sync.RWMutex
	urlOpener UrlOpener

	// The client-host activation seam (nocx-uo1k6, design D3): what happens
	// when a person clicks a desktop banner an attached client presented for
	// this coordinator. Bound post-construction at the composition root,
	// guarded like the two seams above because a click can arrive while the
	// root is still wiring. When nil the click is logged and dropped — the
	// honest degrade for a host with no notification surface.
	attentionActivationMu sync.RWMutex
	attentionActivation   AttentionActivation

	// Profile resolver maps profile IDs to SSH connect configs. The holder
	// is set post-construction (SetProfileResolver): the resolver depends on
	// the transport, so the operations and handlers built at construction
	// hold the holder and read the current value per call.
	resolver *resolverHolder

	// notifyRaiser raises program-sourced notifications through the notify
	// pipeline (ADR-0029). Wired through WithNotifyRaiser; when nil,
	// notify.raise answers -32601.
	notifyRaiser NotifyRaiser

	// notifyFeed is the notification centre's bounded in-memory record,
	// read by notify.feed.read and marked by notify.feed.markRead. Wired
	// through WithNotifyFeed; when nil, both methods answer -32601.
	notifyFeed NotifyFeed

	// Profile service provides a single validated write path for profiles
	// and groups through the domain layer.
	profileSvc *profile.ProfileService

	// broker is the server→client request broker (nocx-e2j1z): command runs
	// and host requests ask the renderer through it. Constructed in
	// buildControlPlane with the server's own connection set and
	// per-connection enqueue as its delivery seams; its resolution RPCs
	// register on the read-loop ingress and ConnectionLost fires in
	// unregisterConn.
	broker             *Broker
	sudoPasswordBroker *sudoask.Broker
	remoteSudoHost     RemoteSudoHost
	remoteSudo         remoteSudoGrants
	// sudoPasswords is the Vault seam a remote sudo card offers a stored
	// password through. Nil asks for manual input only — a harness without a
	// Vault, and the honest answer for a coordinator that cannot read one.
	sudoPasswords SudoPasswordStore
	// runLeaseCfg bounds one run execution (ADR-0020 decision 2 — the
	// wall-clock deadline, the inactivity deadline, the output budget and
	// the escalation grace RequestRun supervises every run under). Zero
	// means the package default (defaultRunLease); every bound zero
	// disables the lease and restores the pre-lease broker timeout.
	runLeaseCfg RunLeaseConfig
	// parkedRuns holds the runs whose quiet bound asked the model and whose
	// answer has not come back yet (run_park.go). A parked run is still
	// executing and still under its lease's wall clock; this registry is
	// only the handle session.wait resumes or stops it through.
	parkedRuns parkedRunRegistry
	// operationRows is the last state of every live background operation row
	// and the sockets they are published to (ws_operation_rows.go). The
	// composition root may pass the same table in with WithOperationRows, so
	// the party that publishes rows and the party that reconciles a new
	// socket share one answer.
	operationRows *OperationRows
	// lanes is the per-session lane interactivity state (ADR-0020 decision
	// 3): the awaiting-takeover transition decided in Go from the
	// renderer's agent.laneInteractivity reports. RequestRun refuses a
	// lane awaiting takeover (the agent lost write authority); the run
	// lease suspends its enforcement while a TUI owns the lane.
	laneInteractivity *laneState
	// agentPolicy is the ONE global agent policy the ask run grants are
	// minted from (ADR-0020 §7 as amended 2026-08-16, accepted): the global
	// default of content.ResolvePolicy, overridden by the workspace grant
	// source (nocx-mp2vd) when that lands.
	// Named by the composition root. Unset, ask runs carry no grant and the
	// model is offered no tools — the state before assistant tools (see
	// runGrantFor).
	agentPolicy assistant.GlobalPolicy
	// agentAccess is the durable record of which AGENT PROGRAMS a person has
	// admitted to the tool endpoint — a different question from agentPolicy,
	// which governs what nocx's own assistant may do. Named by the
	// composition root; unset, the two agentAccess methods answer "not
	// available" rather than an empty list, because "nothing is remembered"
	// and "this window cannot see what is remembered" are different facts.
	agentAccess AgentAccessStore
	// agentRecords is the existing per-agent launch record store, surfaced to
	// Settings so edits change the same source the wrappers and spawner read.
	agentRecords AgentRecordsStore
	// agentDetection answers which of the agents the assistant can run are on
	// this computer (nocx-a62cl.12.1). Named by the composition root; unset,
	// agentRecords.detect answers "not available" rather than an empty list.
	agentDetection AgentDetector
	agentCatalogue AgentCatalogue
	// liveEffects is which of that policy's seven rows govern anything at
	// all: the effect classes at least one DECLARED tool carries. It is
	// static, derived at build time from the tool declaration table, and it
	// arrives from the composition root for the same reason every other
	// module does (AGENTS.md: interface-first + DI, wired at ONE root) —
	// reaching into the tool registry from a handler would make this the
	// single place the transport knows a concrete tools package. Unset, the
	// settings surface is told no row is live, which is a visible degrade
	// rather than a silent claim that all seven govern something.
	liveEffects []content.Effect
	// sessionPolicy holds each session's "allow in this session" answers —
	// the overlay content.ResolvePolicy applies on top of the global policy
	// for a run in that session. Dropped at every session teardown; the
	// store and the drops are ws_sessionpolicy.go's subject.
	sessionPolicy *sessionPolicyStore

	// settings registry backs the settings.* JSON-RPC methods.
	settings *settings.Registry
	// snippets is the snippet library service backing the snippets.* JSON-RPC
	// methods. When nil, those methods return -32601.
	snippets *snippet.Service
	// notes is the notes library service backing the notes.* JSON-RPC
	// methods. When nil, those methods return -32601.
	notes *note.Service
	// The API-testing surface (design §6, §7). The collection service and
	// sender are independently optional; secret references are resolved by
	// the capability-owned seam when one is wired.
	apiCollections apicoll.Collections
	apiSender      apisend.Sender
	apiSecretRefs  capability.SecretRefs
	apiFetch       apifetch.Fetcher
	// uiState owns what the app remembers without being asked (ADR-0033);
	// it backs the uistate.* JSON-RPC methods. When nil, those return
	// -32601 and the shell falls back to its declared defaults.
	uiState *uistate.Store
	// diagnostics is the bounded in-memory record app.diagnostics answers from
	// (nocx-3an1s.1.8). Nil is a server built without it: the method answers
	// "record unavailable" rather than disappearing.
	diagnostics *diagnostics.Recorder
	// diagnosticsProvider supplies the two facts only the composition root
	// knows: the helper's connection state and the log file's size.
	diagnosticsProvider DiagnosticsProvider
	// diagStarted is the server's own start, for the uptime line.
	diagStarted time.Time
	// diagAdmits is every admission leaf this server built, so the
	// diagnostics method can name what holds each scope at the moment it is
	// asked.
	diagAdmits []control.Admission
	// build is what app.about answers with: what this binary is. Zero-valued
	// unless the composition root passes one, and the zero value is honest —
	// every field then reads "unknown" rather than claiming a version this
	// build does not have (see WithBuildInfo).
	build version.BuildInfo
	// Structured backup capability and native file saver. The operation is
	// constructed after all options so it shares the current config gate.
	backupService *backup.Service
	// storeGuard owns the store-set barrier, the per-store keys and the
	// quarantine (ADR-8eej3e66 §5, stage 7). It is built once, unless the
	// composition root supplies one, so the config, vault and content
	// admissions every operation already takes are projections of one plan.
	storeGuard *capability.StoreGuard
	// paneScreens is the store a watched pane's frame is read from
	// (ADR-0066): the coordinator holds no emulator, so this is a question
	// asked of the helper that owns the pane. Nil is the normal state: a
	// session nobody watches runs exactly as it did before, and the byte path
	// never depends on it.
	paneScreens paneScreens
	// paneIntentSource routes structured renderer input to the helper that
	// owns the session's emulator. Nil leaves session.intent unwired.
	paneIntentSource paneIntentSource
	// screenResender asks for the frame a subscriber is owed the moment it is
	// installed (screen.go). Nil sends nothing until the next revision.
	screenResender ScreenResender
	// serverPanelSource mints the URL the server panel is framed from. Nil in
	// a composition root that serves no panel: the method then answers a
	// wiring error rather than an empty page.
	serverPanelSource ServerPanelSource
	// serverPanelInstaller installs the panel's component when this machine has
	// nothing to launch. Nil is a build with no delivery channel, and the
	// method answers that rather than starting a download that cannot work.
	serverPanelInstaller ServerPanelInstaller

	// screenCaptureSource reads assistant screens from the owning helper's
	// runtime, independently of any attached renderer.
	screenCaptureSource ScreenCaptureSource
	// historyPager answers session.historyPage from the helper that holds a
	// session's terminal (history_page.go). Nil leaves the method
	// unregistered, exactly as an unwired store leaves session.output.
	historyPager HistoryPager
	// paneObserver classifies an enrolled pane's grid and reports the
	// changes (nocx-szb40.3). Nil when unwired, like paneGrid above.
	paneObserver paneObserver
	// paneObserverSweep is how often the watcher above is swept. It is a field
	// rather than a constant so the composition root can state it (the setting
	// nocx-luqz9.2 makes it is where the number will be edited) and a harness can
	// honestly exercise the loop: nothing else in this package reads it — a test
	// drives Sweep directly — so the default is what production gets.
	paneObserverSweep time.Duration
	// paneAdmissions is the end of the ADMISSION INTERVAL a session's
	// enrolment opened (ADR-0058, nocx-9mn6z). Nil when unwired: a session's
	// end then closes the watch and the frame and leaves any admitted tool
	// connection alone, which is what this server did before the seam existed.
	paneAdmissions paneAdmissions
	// agentRules is what a pane's rule READS on its frame, for the emitting
	// view (nocx-02uci). Nil when unwired, and agent.emitting then answers
	// that it is not available rather than a screen with no reading beside
	// it — the half of that view the design says may not be missing.
	agentRules agentRules
	// agentRuleStore is where a person's OWN rule for an agent lives
	// (nocx-y6w66). Nil when unwired, and the four agent.rules* methods then
	// answer "not found" rather than a list of agents nobody can edit.
	agentRuleStore agentRuleStore
	// agentCalibration runs the guided calibration walk (nocx-etejh). Nil
	// when unwired, and both agent.calibration methods then answer "not
	// found" rather than a step list nobody can answer.
	agentCalibration agentCalibrator
	// agentTypist is the one thing in nocx that writes into an agent's pane
	// (nocx-dkawo.1). Nil when unwired, and agent.type then answers "not
	// found" — a surface must be able to tell "nocx cannot type here" from
	// "the rule refused", because only one of those is repairable by
	// calibrating.
	agentTypist agentTypist
	// sweepDone closes at Stop and is the coalescer's second end;
	// sweepExited closes when the coalescer has actually returned, so Stop
	// can be sure nothing is still sweeping. Same shape as the watcher's own
	// drain handshake: asking a goroutine to stop is not the same as it
	// having stopped, and an interval whose close nobody waits for is an
	// interval with one end.
	sweepDone   chan struct{}
	sweepExited chan struct{}

	backupFileSaver func(string, string) (*backup.SaveResult, error)

	// SSH config resolver and config path for the ssh.listAliases RPC.
	// When nil, the handler returns a JSON-RPC error. The resolver
	// answers values via ssh -G; enumeration reads Host patterns from
	// the config file directly (see internal/ssh/aliases.go for the
	// mechanics).
	sshConfigResolver ssh.ConfigResolver
	sshConfigPath     string

	// remoteLauncher builds the start command for integrated remote shells
	// (nocx-xs1d), adapted from shellintegration at the composition root.
	// Wired through WithRemoteLauncher; when nil, remote sessions open a
	// plain shell and report reason none.
	remoteLauncher ssh.RemoteLauncher

	// remoteInstaller publishes the integration bundle over SFTP. It is
	// stamped on the DIRECT-HOST ConnectConfig only: a saved profile gets
	// its own from the connection resolver, which is where a profile's
	// every other seam comes from too.
	//
	// It became load-bearing with the carrier (design §4.1). Before it, the
	// remote command was the self-installing launcher and carried a publish
	// prelude, so a direct-host session installed the bundle from inside the
	// command it ran; the carrier carries no payload, so the SFTP publish is
	// now the ONLY thing that installs it. Without this line a direct-host
	// session finds no launch carrier on the far host, names
	// generation-unavailable and stays conventional forever — a regression
	// with no diagnosis, since every part of it works.
	remoteInstaller ssh.RemoteInstaller

	// remoteLifecycle establishes the authenticated lifecycle channel for
	// remote sessions (ADR-0024 decision 2 "Over SSH"), stamped onto every
	// ConnectConfig alongside the launcher. Wired through
	// WithRemoteLifecycle; when nil, remote sessions open without a
	// channel and stay conventional.
	remoteLifecycle ssh.RemoteLifecycle
	// installedFacts is the backend-owned, persisted memory of which
	// resolved destinations carry a committed, protocol-compatible
	// integration (§5.4). Wired through WithInstalledFactStore; when nil,
	// the footprint surface answers an empty list (the P7 observation RPC
	// that used to write it was severed — ADR-0024 §1).
	installedFacts *ssh.InstalledFactStore
	// helperInstalls is the observed helper footprint (remote-helper
	// design D8): the persisted memory of which machines carry an
	// installed helper, recorded when the install completed. Wired through
	// WithHelperInstallStore; when nil, the footprint surface answers an
	// empty helpers list — nothing is claimed installed that cannot be
	// shown.
	helperInstalls *consent.InstallStore
	// helperConsent is the per-machine helper-tier answer store (ADR-0034,
	// ADR-0068). Wired through WithHelperConsentStore; when nil,
	// shell.footprint.helperUninstall skips revocation rather than
	// claiming it.
	helperConsent *consent.Store
	// installedFactSeen bounds the write to once per domain: a lane
	// publishes a fact at every prompt, and the installation it reports does
	// not change while the shell that reported it is alive.
	installedFactMu   sync.Mutex
	installedFactSeen map[string]struct{}

	// remoteUninstaller removes the integration bundle on a remote host. It no
	// longer owns a dial of its own (nocx-50w7p.5): the carrier rides THIS
	// MACHINE'S HELPER's probe lease and sftp channel, so what the transport
	// holds is a capability whose transport is the helper's and whose only
	// client is that lease. Wired through WithRemoteUninstaller; when nil,
	// shell.footprint.uninstall answers an error and removes nothing — the
	// status surface never offers the button without it.
	remoteUninstaller RemoteUninstaller

	// helperUninstaller removes a helper install tree on a remote host,
	// owning the dial-and-call (remote-helper design D25). Wired through
	// WithRemoteHelperUninstaller; when nil, shell.footprint.helperUninstall
	// answers an error and removes nothing — the status surface never
	// offers the button without it.
	helperUninstaller RemoteHelperUninstaller
	helperPruner      RemoteHelperPruner
	// helperCloser closes every live helper channel on a machine before
	// its install directory is removed — the D25 order (remote-helper
	// design D25). Wired through WithHelperChannelCloser; when nil,
	// shell.footprint.helperUninstall refuses: without a closer the
	// handler cannot prove the close-before-remove invariant that is the
	// whole point of the rule.
	helperCloser HelperChannelCloser

	// localCompleter answers shell.complete for KindLocal sessions.
	// When nil, the method returns a JSON-RPC error for local sessions.
	localCompleter completion.Completer
	// sshCompleter answers shell.complete for KindRemote sessions with the
	// exact SSH options captured from the live terminal session. When nil,
	// the method returns a stated empty reason for SSH sessions.
	sshCompleter RemoteCompleter
	// commandNames answers shell.commandNames — the shared PATH name set,
	// cached per target by the backend (carrier design §8).
	commandNames CommandNamesResolver

	// Pending-capture registry: the backend-side holder of submitted
	// credentials awaiting a save decision (internal/credential). Created
	// at construction; nil only when its fingerprint key could not be
	// minted, in which case no offers are made and saves are refused.
	captures *credential.CaptureRegistry
	// nextConnID assigns the per-connection (per-tab) identity captures
	// are scoped to.
	nextConnID atomic.Uint64
	// prober validates credentials without opening a session (connections.test).
	// When nil, the handler returns a JSON-RPC error.
	prober Prober
	// hostKeyTruster appends offered host keys to known_hosts
	// (connections.trustHostKey — accept-on-first-use). When nil, the
	// handler returns a JSON-RPC error.
	hostKeyTruster HostKeyTruster
	// hostModes is the HOST record: the integration method each machine keeps,
	// by host-key fingerprint (ADR-727g63tr decision 1). The connect-time ask
	// writes it (ws_integration_method.go) and the open path reads it, which is
	// what makes the mode the host's rather than a saved connection's.
	hostModes *hostmode.Store
	// hostKeyIndex answers which host-key fingerprints known_hosts holds for a
	// saved connection's destination, which is what lets the editor read and
	// write the host record a person names by profile (ws_host_mode.go). When
	// nil, both methods refuse by name.
	hostKeyIndex HostKeyIndex
	// helperConsentWriter grants the machine's helper consent when the
	// connect-time ask is answered "helper" (connections.setIntegrationMethod
	// — ADR-0069). When nil, choosing helper fails; choosing raw or script
	// needs no granter at all.
	helperConsentWriter HelperConsentGranter
	// probeResultStore records probe outcomes as operational evidence.
	// When nil, probe results are not stored (the probe still runs and
	// returns its outcome to the caller).
	probeResultStore *ProbeResultStore
	// assistantClient holds tool-call authority for harness turns.
	assistantClient assistant.Client
	// agentTools is the registry used to decide which declarations this run
	// may be offered. It is the same assembled table used by the assistant.
	agentTools     agenttools.Registry
	agentHarness   agentharness.Harness
	agentHarnessID string
	agentHarnesses map[string]agentharness.Harness
	// agentFetcher is the guarded direct-network capability for fetch.url.
	// It is kept separate from the model client because the tool must use the
	// same apifetch route/policy owner without exposing a remote pane route.
	agentFetcher apifetch.TextFetcher
	// agentKnownMaterial is the egress gate's vault comparison
	// (assistant.KnownMaterial, design §7.1): the seam that answers "does
	// this tool result contain a value the vault holds" — in the backend,
	// nothing leaving (ADR-0011 §2). When nil, a grant-carrying ask that
	// may execute tools fails at the middleware's construction, closed:
	// the gate must see short vault values or a result would leave
	// unscreened (assistant.newPolicyMiddleware).
	agentKnownMaterial assistant.KnownMaterial
	// agentApprovals is the process-lifetime approval store (design §7.2,
	// nocx-z9hj4): the transport owns ONE per server and passes it on
	// every Ask, so the run that escalated and the run that resumes consult
	// the SAME decisions. Process-lifetime like the checkpoint: it does
	// not survive a restart, which is what the recovery rule says.
	agentApprovals *assistant.ApprovalStore
	// pendingRuns owns live turn state until terminalization or disconnect.
	pendingRuns   map[int64]askRunContext
	pendingRunsMu sync.Mutex
	// agentTerminalizer builds the agent handler a NON-agent caller needs in
	// order to end a run through the one terminalization path (nocx-r4fh8:
	// the settings page's "also stop the runs using it"). It is set by
	// agentSpecs, which is where those dependencies are assembled, and it is
	// nil until then — a server registered without the agent methods has no
	// runs to stop and answers so rather than pretending it stopped none.
	agentTerminalizer func(Responder) agentHandlers
	// askSub admits and runs the ask STREAM tasks (nocx-x8s2.2) off the
	// read loop: a model stream can take minutes, so it must not freeze
	// the socket. Bounded at askStreamCapacity — several asks overlap (the
	// acceptance criterion drives two at once) but a runaway renderer
	// cannot spawn unbounded model calls. The task context derives from
	// the connection, so a disconnect cancels the stream and the run
	// terminalizes.
	askSub control.Submission
	// work is where ordinary control work is handed over: every task on its
	// own goroutine, never refused (ADR-8eej3e66 §7). What bounds accepted
	// work is the per-connection credit window (credit.go) and each call's
	// declared turn and max. The ordinary execution lane and the per-operation
	// queues that refused at submit time are gone with the capacity answer.
	work control.Submission
	// domainWaitTimeout is the wait bound a call inherits when its context
	// carries no declared turn — an internal call or a test. A renderer's
	// call waits the turn its catalogue entry declares (ADR-8eej3e66 §3).
	domainWaitTimeout time.Duration
	// probeSub runs connections.test probes off the read loop: a 30-second
	// SSH probe must never freeze the socket that feeds every other tab. It
	// never refuses — two probes are two goroutines (ADR-8eej3e66 §7).
	probeSub control.Submission
	// screenOfferSub owns retries for prompt-boundary frames. Its tasks are
	// registered with inflight so server shutdown cancels and joins them.
	screenOfferSub control.Submission
	// lifecycleSub orders durable lifecycle work before it can reach SQLite.
	lifecycleSub control.Submission
	// dialogSub runs the dialog methods off the read loop. It does NOT carry
	// the native-picker capability: that is dialogAdmit, acquired on the task
	// goroutine.
	dialogSub control.Submission
	// dialogAdmit is the native picker itself — a capacity-one WAITING gate
	// composed with the lane, acquired inside the task (dialogHandlers), not
	// at submit time. It is a serialisation point, not an execution bound:
	// one picker at a time, and a request that arrives while the capability
	// is held waits for it. Only exhausting a bound refuses, which is what
	// still stops a second picker stacking over one a human left open.
	dialogAdmit control.Admission
	// inflight tracks admitted off-loop tasks so Stop cancels them and
	// waits, bounded, for them to drain (see Stop's documented maximum).
	inflight inflight
	// controlDrainTimeout is how long Stop waits for in-flight off-loop
	// control work to finish after cancelling it. Work that ignores
	// cancellation is abandoned at this bound.
	controlDrainTimeout time.Duration
	// recorderDrainTimeout is how long Stop waits for session output
	// recorders to append their buffered tail. It is the same documented
	// maximum as the control drain, for the same reason: a store that has
	// stopped answering must not hold shutdown open for ever.
	recorderDrainTimeout time.Duration
	// methods is the validated control-method registration set: method →
	// submission + per-connection handler builder. Built once at
	// construction (registration.go); the per-connection materialisation
	// happens in handleSession.
	methods map[string]methodSpec
	// credit is the per-connection flow-control declaration every connection
	// is told by transport.credit (credit.go): the ordinary window, the
	// rescue methods that take no credit, and the reserved methods with one
	// credit outside the window. Built with the control plane, after every
	// option has been applied.
	credit creditConfig
	// creditWindow overrides the ordinary window; zero derives it from the
	// lane with DefaultCreditWindow. Tests name it to fill a window with a
	// known number of calls; production leaves it zero.
	creditWindow int

	// mutations retains what became of each mutation identity for a bounded
	// time, in memory (ADR-8eej3e66 §4). Server-wide on purpose: a renderer
	// that lost its socket must still get its answer on the next one.
	mutations *catalog.MutationStore

	// profileUsage tracks last-used timestamps for the sessions.status RPC.
	// When nil, the handler reports live-state from the registry but
	// last-used timestamps are unavailable (nocx-uxs5.4).
	profileUsage session.ProfileUsageTracker

	// sessionRecorder is the durable sink for what a session printed
	// (ws_session_record.go). Nil means nothing records, the ring is freed
	// by client acks alone, and a detached session throttles once the ring
	// fills — which the History settings section states rather than only a
	// log line.
	sessionRecorder SessionOutputRecorder
	// contentDB is the durable content store backing history.query. When
	// nil, the method answers source=unavailable — the overlay then says
	// durable history is not running instead of presenting the in-memory
	// ledger as all history (contracts/history.query.schema.json).
	contentDB content.ContentDB
	// blockRowsStore is the narrow rows-store seam. Production normally derives
	// it from contentDB; tests can inject failure behavior without replacing
	// the rest of ContentDB.
	blockRowsStore blockOutputStore
	// hostSessionInventory answers what active helper generations hold. It is
	// nil when the helper plane is not wired, which is a visible unavailable
	// method rather than a fabricated empty answer.
	hostSessionInventory HostSessionInventory

	// historyStatus is the raise/clear state of durable command history:
	// whether it is running and, when it is not, why. It answers
	// history.status and pushes history.statusChanged. When nil the server
	// makes no claim and reports history as running — the composition root
	// is what says otherwise (ws_history_status.go).
	historyStatus *HistoryStatus
	// checkoutSweepStatus is the sweep's own answer about whether it can
	// run (nocx-xn63t.1.6), beside the history status for the same reason
	// that one is a field: the composition root raises before Start, the
	// transport answers for it after.
	checkoutSweepStatus *CheckoutSweepStatus

	// filesys is the binding registry backing the files.* control plane
	// (fm-w8). When nil, those methods return -32601. The provider
	// factories and the revealer ride separate options; the transport
	// never constructs a provider itself (AD-8).
	filesys *filesystem.Registry
	// filesDomains bounds filesystem work per failure domain (ADR-8eej3e66
	// §6): one mount or one resolved host, so a hung disk holds its own
	// permits and every other disk's listings go on.
	filesDomains     *domains.Registry
	filesProviderFor FilesystemProviderFactory
	// fsCompleteReadDir is the directory read fs.complete performs. It is a
	// field rather than a direct os.ReadDir so a test can hold one open, the
	// way the filesystem tests hold a provider's listing open; nil is
	// os.ReadDir. The read runs under filesDomains (nocx-3an1s.2.17).
	fsCompleteReadDir func(string) ([]os.DirEntry, error)
	// fsCompleteDomainNamer names the failure domain a completed path draws
	// on. fs.complete has no binding, so it cannot get this from a
	// filesystem.Handle; the composition root supplies the local provider's
	// mount-table answer (filesystem.DomainNamer). Nil shares one
	// conservative domain, which is still bounded.
	fsCompleteDomainNamer      filesystem.DomainNamer
	revealer                   FilesRevealer
	filesPollInterval          time.Duration // transport-side digest-poll cadence (files.watch)
	filesRefreshStateThreshold time.Duration // visible no-observation threshold

	// filesMu guards filesBindings and filesBySession: the transport's own
	// bookkeeping for bindings it issued (filesystem exposes neither a
	// binding's session nor its endpoint attestation, and the notification
	// addressing and files.reveal's local-only guard both need them).
	filesMu        sync.Mutex
	filesBindings  map[string]*filesBinding           // bindingID → bookkeeping
	filesBySession map[session.ID]map[string]struct{} // sessionID → bindingIDs

	// git is the binding registry backing the git.* control plane (spec
	// §5.1). When nil, those methods return -32601. The repo factory rides
	// a separate option; the transport never constructs a repository
	// itself (AD-8).
	git        *registry.Registry
	gitFactory git.RepoFactory
	// gitHelperFor resolves the helper-backed repo factory selection
	// git.open uses for an SSH session (ADR-0068). When nil, or when the
	// selection answers neither Factory nor Refusal, git.open answers the
	// not-available error for that session.
	gitHelperFor GitFactoryFor
	// helperSessionOpener selects the execution-host-owned PTY for remote
	// opens when the existing helper resolver permits it.
	helperSessionOpener HelperSessionOpener
	// paneShellReattacher takes a pane's far-helper shell back after a
	// transport loss (design §5.4, C16). Bound late by the composition root —
	// SetPaneShellReattacher — because it adopts through this server.
	paneShellReattacher PaneShellReattacher
	// opener is the one path a session comes into existence by, shared
	// between the `open` handler and the backend's own callers
	// (nocx-dkawo.6). It is built where the method set is assembled, because
	// that is where the admission gates it runs under exist — which is
	// NewWSServer, so it is ready before the server serves anything.
	opener *sessionOpener
	// workerStore is the worker record a coordinator run reaches through its tools
	// (nocx-dkawo.8). Wired by the composition root; nil leaves the two worker
	// tools refusing with a sentence rather than starting a worker into
	// nothing.
	workerStore assistant.WorkerRecord
	// paneOpenedNote is told about every pane any open path successfully
	// opened (nocx-xn63t.1.4) — the composition root's one hook for "nocx
	// opened a pane standing HERE". Wired by WithPaneOpenedNote; nil is the
	// ordinary shape for a server nobody wired one into, and the open path
	// neither fails nor slows for its absence.
	paneOpenedNote paneOpenedNote
	// paneAccessBinder mints a run's DescendantPaneAccess/SessionReads
	// (design §7.1, §7.3, Task 8) — the kernel's side of the binding
	// worker_auth.go's Admit does for the tool endpoint. Wired by the
	// composition root; nil leaves every sessionId naming a descendant
	// refused, which is the honest answer for a build with no hub wired
	// yet.
	paneAccessBinder assistant.PaneAccessBinder

	// gitMu guards gitBindings and gitBySession: the transport's own
	// bookkeeping for bindings it issued (internal/git exposes neither a
	// binding's session nor anything else the notification addressing
	// needs).
	gitMu        sync.Mutex
	gitBindings  map[string]*gitBinding             // bindingID → bookkeeping
	gitBySession map[session.ID]map[string]struct{} // sessionID → bindingIDs

	// ringsMu protects receiver and session-end admission. One sessionRx per session;
	// keyed by session.ID. When stopped is true, getOrCreateRx returns nil
	// so no new rings are created after the server begins shutting down.
	ringsMu sync.Mutex
	rx      map[session.ID]*sessionRx
	stopped bool
	// unanswered tracks sessions returned by the dial of a renderer open,
	// through answer acceptance or removal by that open's end owner. Each
	// record says whether the open MADE the shell or TOOK IT BACK: only a
	// shell this open made is an unaccepted open's to end (design §5.4, C16).
	unanswered map[session.ID]openAdoption
	// sessionRecorders.Add shares the stopped fence under ringsMu; the group
	// outlives rx removal so Stop drains recorders for ended sessions too.
	sessionRecorders sync.WaitGroup
	recorderDrains   map[session.ID]*sessionRecorderDrain
	// closing reserves the registry end while a transport closer is working.
	// Once it returns, the registry (not a tombstone) rejects a late open.
	// Guarded by ringsMu with receiver admission.
	closing map[session.ID]*sessionClose
	// A monitor that already took its receiver still owns the ID-keyed
	// bindings until it finishes tearing them down. Guarded by ringsMu.
	exitCleanup map[session.ID]chan struct{}
	// A readoption waiting for its predecessor holds admission without
	// displacing the receiver that owns teardown.
	readopting map[session.ID]struct{}
	// lanesMu guards lanes: the per-session resize lanes (ws_session_ops.go).
	// One lane per session that has been resized or closed; entries are
	// never deleted (a closed lane is the tombstone that refuses every
	// later resize from any connection).
	lanesMu sync.Mutex
	lanes   map[session.ID]*sessionLane

	// tunnelConnector acquires an owned pooled-connection lease for a
	// forward (spec §7.3). *ssh.RealClient satisfies tunnel.Connector
	// without an adapter. When nil, the tunnel.* methods return a JSON-RPC
	// error; the transport never constructs an SSH client itself.
	tunnelConnector tunnel.Connector

	// discoverySched owns the port-discovery cadence (spec §4, nocx-wzc4.2):
	// settle sample, hidden-tab pause, one-in-flight. When
	// nil, the ports.* methods return a JSON-RPC error and the cadence hooks
	// are no-ops.
	discoverySched *discovery.Scheduler
	// inBand builds the in-band bootstrap plan for shell.integrate
	// (nocx-ynsx). When nil, the method returns a JSON-RPC error; the
	// transport never constructs the capability itself.
	inBand InBandBootstrapper

	// tunnelMu guards tunnels and ownerTunnels. tunnels is the backend
	// id → tunnel map backing tunnel.stop; ownerTunnels scopes teardown to
	// the tab that opened each forward (spec §7.3) — closing one tab never
	// stops another tab's forward.
	tunnelMu     sync.Mutex
	tunnels      map[string]*tunnel.Tunnel
	ownerTunnels map[*wsConn]map[string]struct{}
	// paneMu guards the pane half of the connection map: which renderer a
	// pane's notifications go to, and the newest epoch sent for it
	// (ws_pane_connection.go). It is separate from connsMu because a
	// notification is written per observation, while connsMu is taken at
	// accept and teardown.
	paneMu          sync.Mutex
	paneRecords     map[string]*paneRecord
	paneEpochs      map[string]uint64
	paneConnections map[string]PaneConnection
	detachedPanes   map[string]*detachedPaneRecord
	parkedPanes     map[string]*parkedPane
	// paneConnectionPolicy is the connection policy's notice that a reconnect
	// is being carried out and that a pane is gone (ws_pane_reconnect.go). Nil
	// is a server with no connection policy wired; no offer exists then.
	paneConnectionPolicy PaneConnectionPolicy

	// connsMu protects conns and connsRegistered. One entry per active
	// WebSocket connection.
	connsMu sync.Mutex
	conns   map[*wsConn]struct{}
	// connsRegistered counts connections this server has EVER registered, and
	// it exists for the tests that must wait for one (nocx-luqz9.3). A COUNT
	// of live connections cannot be that wait: a test that closes one
	// connection and dials another sees the same number before and after, so a
	// wait on "more than before" would time out on a server that behaved
	// perfectly — measured, and the reason this is a sequence rather than a
	// length. Nothing in the product reads it; it exists so a test can state
	// "the server has accepted and registered my connection" as an observable
	// rather than by sleeping.
	connsRegistered uint64

	// presence is told how many clients are attached whenever that changes
	// (client_presence.go). nil when nobody asked; the vault is what asks,
	// because the count is what D9's seal-on-last-detach rule reads.
	presence ClientPresence
	// presenceNotify serializes those deliveries so the observer's last
	// value is the truth and not whichever goroutine happened to win.
	presenceNotify presenceNotifier

	// outboundBudget is the process-wide cap on queued outbound bytes,
	// shared by every connection's outbound queue (the per-connection
	// queue depth is the primary bound; this is the additional one).
	outboundBudget *outbound.Budget

	// asks is the shared backend→renderer ask machinery (unlock requests,
	// connection-password prompts): a pending registry keyed by
	// server-assigned opaque request id, one correlation mechanism for
	// every ask (unlock_requester.go, password_requester.go).
	asks askBroker

	// planMu guards planStore. Plans are decrypted import plans keyed by
	// opaque token, stored server-side so secrets never reach the renderer.
	planMu    sync.Mutex
	planStore map[string]*planEntry

	// lifecyclePub is the lifecycle publication boundary (ADR-0024 decision
	// 7, bead nocx-u7uh.5). When nil, no lifecycle adapters can be created
	// and no lifecycle.changed facts are routed — sessions stay
	// conventional. Wired by WithLifecyclePublisher at the composition
	// root; the shell-spawn path reads it to create adapters, and this
	// server is bound as the publisher's emitter after construction.
	lifecyclePub   *lifecyclepub.Publisher
	lifecycleMu    sync.Mutex
	lifecycleLanes map[lifecycle.LaneID]session.ID
	inputLanes     map[session.ID]map[lifecycle.LaneID]struct{}
	// pendingLifecycleLanes reserve lanes whose helper spawn has not yet
	// returned a session id. A hello timeout can arrive during that interval.
	pendingLifecycleLanes map[lifecycle.LaneID]struct{}
	pendingLifecycleLoss  map[lifecycle.LaneID]string
	pendingSessionLoss    map[session.ID]string
	// The per-session end hold (ws_end_hold.go): the replay window a
	// re-adopted session owes before its shell's exit may tear the lane
	// down. endHoldMu guards endHolds; nothing else takes it, and it takes
	// nothing else.
	endHoldMu          sync.Mutex
	endHolds           map[session.ID]*sessionEndHold
	attemptProjections map[string]*attemptProjection // protected by lifecycleMu
	// historySources preserves the submitting target and capture scope for an
	// app attempt when history policy suppresses its row before completion.
	historySources map[string]historyAttemptScope
	// pendingHistoryReceipts stashes a completed attempt's history.recorded
	// data computed by publishClosedAttemptHistory (the transition report
	// path, which runs BEFORE the lane's own completing fact — see
	// lifecyclepub.Publisher.Ingest) until PublishLifecycle sends that fact
	// and flushes it right after — never before (nocx-2v80t.3.22). Keyed by
	// attempt id, which is never reused.
	pendingHistoryReceipts map[lifecycle.AttemptID]historyRecordedData
	// nextHistoryGeneration supplies a non-zero scope generation for commands
	// whose lifecycle started from the native shell rather than a renderer
	// submit.
	nextHistoryGeneration atomic.Uint64
	// (nocx-2v80t.3.7, ws_block_rows.go). Constructed always; inert until a
	// rows source is attached.
	blockStream *blockStream
	// blockRowsBufferBytes is the coordinator's row buffer for sessions
	// attached from now on (SetBlockRowsBufferBytes, nocx-2v80t.3.36).
	blockRowsBufferBytes atomic.Int64
	// heldMu guards heldStops, and the lock ORDER is heldMu → lifecycleMu →
	// the kernel's own lock, because the one read that both arms a hold and
	// answers what it is for (sessionProtectedForeground.StopTarget) runs
	// inside heldMu. Nothing takes those two in the other order, and no
	// helper below calls an emitter, a session or the wire while either is
	// held.
	heldMu sync.Mutex
	// heldStops is one accepted Stop per attempt, waiting for that attempt's
	// authenticated start (nocx-zas0d, ws_signal.go). Keyed by attempt
	// because the obligation is about one execution: the same Stop arriving
	// twice is one obligation, and an attempt that never starts takes its
	// hold with it when the publisher reports it closed.
	heldStops map[lifecycle.AttemptID]heldStop
	// stopStateMu guards stopStates, the transport's record of what each
	// accepted Stop came to (nocx-zas0d, review of 6830b43d, major 2). It is
	// separate from heldMu because the two answer different questions — one is
	// "who is going to write this", the other "what happened" — and because the
	// fact path reads this one while holding neither.
	stopStateMu sync.Mutex
	// stopStates is each stopped attempt's delivery record: what the Stops a
	// person made for it came to (ws_signal.go's stopState). It is what makes
	// the outcome STATE rather than an event: the lifecycle fact carries it,
	// so a dropped frame cannot leave a block claiming a stop that never
	// happened. One record per attempt a person pressed Stop on, dropped with
	// the session however it ends (closeSession and monitorExit).
	stopStates map[lifecycle.AttemptID]*stopState
	// signalSub and signalOps are the submission and the order session.signal runs on
	// (buildControlPlane), shared with the one other thing that is a signal:
	// a held Stop being delivered when its attempt starts. One lane, so the
	// bound that keeps a person's Stop off the socket read loop also bounds
	// the delivery, and neither may wait on the other's permit while holding
	// the shell channel's reader.
	signalSub control.Submission
	signalOps *capability.SessionOperations
	// orders are the per-resource FIFOs that replaced the session, content
	// and API domain gates (buildControlPlane). Kept on the server so a test
	// drives the same queues a request does, and so app.diagnostics names the
	// leaves it lists.
	orders resourceOrders
	// integrations is the per-session integration axis published as
	// session.integrationChanged (nocx-dvql, ws_integration.go). Separate
	// from lifecycleLanes because it answers a different question: that map
	// says which session a DOMAIN belongs to, this one says what the
	// SESSION's launch started and how far it got.
	integrationMu sync.Mutex
	integrations  map[session.ID]*integrationStatus
	// sessionShells records the shell a session was actually launched with,
	// for callers outside the integration axis (shell.complete needs it even
	// for a session with no integration status). Guarded by integrationMu.
	sessionShells map[session.ID]string
	// integrationWaiters holds, per session, the callers blocked in
	// AwaitIntegration until that session's axis leaves `starting`
	// (nocx-ui8q6.4, ws_integration.go). Guarded by integrationMu, the same
	// lock as integrations: the two describe one fact — the axis is the
	// stored answer and this is who is holding for the next revision of it —
	// and a second lock would let a waiter miss a mutation that raced it.
	integrationWaiters map[session.ID][]chan struct{}
	// integrationEmitMu makes emitIntegration's read of the axis and its
	// write to the subscriber one step (nocx-6h5au). Two emits for one session
	// race at every open — the handler's re-send after the ack and the
	// lifecycle goroutine concluding the axis — and with the read and the
	// write apart, a re-send could read `starting`, lose the CPU, and write it
	// after `integrated`: the renderer's last word was stale and no later one
	// was coming. Held across TryNotify, which never blocks. A separate lock
	// from integrationMu so the axis's mutations and AwaitIntegration's
	// waiters never wait on a socket enqueue.
	integrationEmitMu sync.Mutex
	// integrationStartupBounds holds, per session, the timer that ends the
	// honest `starting` interval if nothing else does (ws_integration.go's
	// integrationStartupBound). Guarded by integrationMu, the same lock as
	// the axis it bounds: the timer is armed by the registration that puts a
	// session on the axis and stopped by the emit that takes it off, and both
	// of those already hold that lock.
	integrationStartupBounds map[session.ID]*time.Timer
	// integrationStartupBound is how long a session may sit at `starting`
	// before the product answers for it. It is a field rather than the
	// constant alone so a test can watch the bound fire without waiting out
	// the real one; production leaves it zero and the constant applies
	// (bound() below), the same shape internal/lifecyclechannel's
	// WithHelloTimeout has for the adapter's own handshake timer.
	integrationStartupBound time.Duration
	// toolSurfaces is the retained launch result for the worker tool path.
	// It is separate from integration because it answers a different question:
	// whether the external coordinator can actually reach its tools.
	toolSurfaceMu sync.Mutex
	toolSurfaces  map[session.ID]toolSurfaceStatus
	// publishFailures is the retained "the bundle did not land" fact, one
	// reason per session (nocx-1kejz.4). Retained for the same reason the tool
	// surface above is: the open settles before any pane may exist on the
	// other side of the socket, and a person who reloads the window attaches
	// to a session whose copy already failed.
	publishMu       sync.Mutex
	publishFailures map[session.ID]shellintegration.PublishFailureReason
	// recoveryMu guards recoveries: the per-session restoration episodes
	// (ADR-0024 decision 8). The episode opens when a lost fact with a
	// recovery fence routes to a live session, and is cancelled when the
	// session closes — a late ack is rejected (session death wins).
	recoveryMu sync.Mutex
	recoveries map[session.ID]*recoveryState
	// transfers is the running-transfer registry and the one-shot tickets
	// that name their bodies (ws_upload.go), in BOTH directions: an upload
	// waiting for a body and a download waiting for a reader are the same
	// record with the same lifetime, so they share one map, one TTL, one
	// bound and — the part that matters — one cancellation fan-out.
	// Registering downloads in a second registry would be a second place
	// for files.close and session teardown to remember to look.
	//
	// Its zero value is usable, so it is a value rather than a pointer and
	// needs no line in the constructor. A transfer is registered per
	// SESSION (design D8): closing the binding, closing the session or
	// stopping the server cancels the set and waits for it to unwind,
	// bounded — never for the transfer.
	transfers transferRegistry

	// sources is the SOURCE-ticket mint (ws_upload_source.go) — the other
	// half of R2. The server owns it rather than being handed one, because
	// it is both ends of the same mechanism: the two mint sites reach it
	// through this server (the picker seam and the window drop), and
	// files.upload redeems from it. Two stores would be a ticket minted in
	// one and unclaimable in the other, which is the defect this field
	// exists to make unspellable.
	sources *SourceTicketStore
}

// ── Tabby import plan store (server-side, never reaches renderer) ─────────

// planEntry holds a decrypted import plan for one-time execution.
// inProgress prevents concurrent execute calls for the same token.
type planEntry struct {
	plan       *importPlan
	createdAt  time.Time
	inProgress bool
}

// importPlan is the complete decrypted plan for a Tabby import.
// Stored server-side by opaque token; secrets never leave the backend.
type importPlan struct {
	profiles   []profile.SSHProfile
	groups     []profile.ProfileGroup
	creds      []credentialPlan
	collisions profile.ImportCollisions
	provider   vault.ProviderID
}

// credentialPlan pairs a decrypted tabby secret with the connection target it
// was keyed to. For a password, target* records the connection the tabby vault
// keyed the secret to — the profile whose options match carries the binding
// (ADR-0017). Passphrases have no target: a passphrase belongs to a private
// key, not to a connection, and stays an unbound vault row the editor can
// bind.
type credentialPlan struct {
	name         string
	secret       string
	isPassphrase bool
	targetUser   string
	targetHost   string
	targetPort   int
	profileID    string // inline source password, bound only to this profile
}

// planTTL is how long a plan remains valid after creation.
const planTTL = 10 * time.Minute

// maxPlans bounds the in-memory plan map to prevent unbounded accumulation.
const maxPlans = 100

// storePlan stores a plan and returns an opaque token.
func (s *WSServer) storePlan(plan *importPlan) (string, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()

	// Lazy init.
	if s.planStore == nil {
		s.planStore = make(map[string]*planEntry)
	}

	now := time.Now()
	for k, e := range s.planStore {
		if !e.inProgress && now.Sub(e.createdAt) > planTTL {
			delete(s.planStore, k)
		}
	}

	if len(s.planStore) >= maxPlans {
		return "", errors.New("plan store full")
	}

	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf[:])
	s.planStore[token] = &planEntry{plan: plan, createdAt: now}
	return token, nil
}

// claimPlan marks a plan as in-progress and returns it. Returns nil if not
// found, expired, or already claimed by a concurrent caller.
func (s *WSServer) claimPlan(token string) *importPlan {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	e, ok := s.planStore[token]
	if !ok || e.inProgress {
		return nil
	}
	if time.Since(e.createdAt) > planTTL {
		delete(s.planStore, token)
		return nil
	}
	e.inProgress = true
	return e.plan
}

// releasePlan clears the in-progress flag so the plan can be retried (e.g.
// after vault setup/unlock). No-op if the token does not exist.
func (s *WSServer) releasePlan(token string) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	if e, ok := s.planStore[token]; ok {
		e.inProgress = false
	}
}

// finishPlan removes a completed plan from the store. No-op if not found.
func (s *WSServer) finishPlan(token string) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	delete(s.planStore, token)
}

// ProfileResolver maps a profile ID to an SSH host and connect config.
// Passwords are never carried in the returned config — they are late-bound
// via the credential store wired into ConnectConfig.
type ProfileResolver interface {
	Resolve(profileID string) (host string, cfg *ssh.ConnectConfig, err error)
}

// resolverHolder is the mutable profile-resolver seam. The resolver is set
// post-construction (SetProfileResolver) because it depends on the transport
// (the connection-password ask) and must be created after the transport
// exists. The operations and seam handlers that use it therefore hold the
// holder and read the current value per call, never a captured nil. It
// satisfies both transport.ProfileResolver and capability.ProfileResolver
// (identical signatures), so it can be handed to an OpenOperation at
// construction and still observe a later SetProfileResolver.
type resolverHolder struct {
	mu sync.RWMutex
	r  ProfileResolver
}

func (h *resolverHolder) set(r ProfileResolver) {
	h.mu.Lock()
	h.r = r
	h.mu.Unlock()
}

// get returns the current resolver and whether one is wired.
func (h *resolverHolder) get() (ProfileResolver, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.r, h.r != nil
}

// Resolve implements ProfileResolver (and capability.ProfileResolver),
// forwarding to the current value. An unwired holder answers an error, which
// the callers surface as their not-available refusal.
func (h *resolverHolder) Resolve(profileID string) (string, *ssh.ConnectConfig, error) {
	r, ok := h.get()
	if !ok {
		return "", nil, errors.New("no profile resolver wired")
	}
	return r.Resolve(profileID)
}

// WithProfileResolver attaches a profile resolver for SSH connection setup.
func WithProfileResolver(r ProfileResolver) WSServerOption {
	return func(s *WSServer) { s.resolver.set(r) }
}

// SetProfileResolver sets the profile resolver post-construction. Used when
// the resolver depends on the transport (the connection-password ask) and
// must be created after the transport exists.
func (s *WSServer) SetProfileResolver(r ProfileResolver) {
	s.resolver.set(r)
}

// WithSSHConfigResolver attaches the SSH config resolver and config path
// for the ssh.listAliases RPC. The resolver answers values via ssh -G;
// the config path is used to enumerate Host patterns (see aliases.go for
// the split rationale). When not wired, ssh.listAliases returns a JSON-RPC
// error.
func WithSSHConfigResolver(resolver ssh.ConfigResolver, configPath string) WSServerOption {
	return func(s *WSServer) { s.sshConfigResolver = resolver; s.sshConfigPath = configPath }
}

// WithRemoteLauncher attaches the remote shell launcher that builds the start
// command for integrated remote shells (nocx-xs1d). The composition root
// adapts shellintegration.NewRemoteLauncher through its own ssh.RemoteLauncher
// adapter; this option is how the transport passes it into every ConnectConfig
// it builds. When not wired, remote sessions fall back to a plain shell and
// report reason none — the launcher is an opt-in per connection, never a
// transport default.
func WithRemoteLauncher(l ssh.RemoteLauncher) WSServerOption {
	return func(s *WSServer) { s.remoteLauncher = l }
}

// WithRemoteInstaller attaches the SFTP publisher stamped onto direct-host
// ConnectConfigs. See remoteInstaller for why the carrier made it the only
// thing that installs the bundle on that path.
func WithRemoteInstaller(i ssh.RemoteInstaller) WSServerOption {
	return func(s *WSServer) { s.remoteInstaller = i }
}

// WithRemoteLifecycle attaches the lifecycle-channel establisher that
// remote sessions consult (ADR-0024 decision 2 "Over SSH"), stamped onto
// every ConnectConfig alongside the launcher. The composition root
// implements it with the lifecycle kernel and the ssh client. When not
// wired, remote sessions open without a channel and stay conventional —
// the same opt-in-per-connection shape as the launcher.
func WithRemoteLifecycle(l ssh.RemoteLifecycle) WSServerOption {
	return func(s *WSServer) { s.remoteLifecycle = l }
}

// RemoteCompleter runs one completion against the immutable SSH route copied
// from the live session. The options are part of the contract: omitting them
// silently replaces a jump-routed pooled connection with a direct dial.
type RemoteCompleter interface {
	Complete(context.Context, completion.Request, ...ssh.ConnectOption) (*completion.Response, error)
}

// WithCompleters attaches the completion sources for shell.complete
// (nocx-w7h.15). local answers KindLocal sessions; remote answers
// KindRemote sessions through a probe lease acquired with this machine's
// helper under that session's exact SSH options. Either may be nil — the handler then returns a stated
// empty reason for that session kind rather than a JSON-RPC error.
func WithCompleters(local completion.Completer, remote RemoteCompleter) WSServerOption {
	return func(s *WSServer) {
		s.localCompleter = local
		s.sshCompleter = remote
	}
}

// WithProbeResultStore attaches a probe result store for recording outcomes
// of connections.test probes. When nil, probe outcomes are still returned to
// the caller but not persisted in memory.
func WithProbeResultStore(s *ProbeResultStore) WSServerOption {
	return func(ws *WSServer) { ws.probeResultStore = s }
}

// WithAssistantClient attaches the tool-call state owner used by harness turns.
func WithAssistantClient(ac assistant.Client) WSServerOption {
	return func(ws *WSServer) { ws.assistantClient = ac }
}

// WithAgentHarnesses registers multiple answering connectors keyed by ID and
// names defaultID as the fallback when no answering agent has been selected yet.
func WithAgentHarnesses(defaultID string, harnesses map[string]agentharness.Harness) WSServerOption {
	return func(ws *WSServer) {
		ws.agentHarnessID = defaultID
		ws.agentHarnesses = maps.Clone(harnesses)
		ws.agentHarness = ws.agentHarnesses[defaultID]
	}
}

func (s *WSServer) harnessByID(id string) agentharness.Harness {
	if h, ok := s.agentHarnesses[id]; ok {
		return h
	}
	if id == s.agentHarnessID {
		return s.agentHarness
	}
	return nil
}

// WithAgentToolRegistry attaches the registry used by the assistant engine:
// the one declaration table that decides which tools a run may be offered.
func WithAgentToolRegistry(reg agenttools.Registry) WSServerOption {
	return func(ws *WSServer) { ws.agentTools = reg }
}

// WithAgentFetcher attaches the guarded direct-network seam used by fetch.url.
// Without it the declaration remains policy-visible but execution refuses
// honestly as unavailable; production wires the same route table as imports.
func WithAgentFetcher(f apifetch.TextFetcher) WSServerOption {
	return func(ws *WSServer) { ws.agentFetcher = f }
}

// WithRunLease names the lease bounds every run execution is supervised
// under (ADR-0020 decision 2): the wall-clock deadline, the inactivity
// deadline, the output budget and the escalation grace. Zero fields mean
// the corresponding default (defaultRunLease); a config with every bound
// zero disables the lease and restores the pre-lease broker timeout.
func WithRunLease(cfg RunLeaseConfig) WSServerOption {
	return func(s *WSServer) { s.runLeaseCfg = cfg }
}

// WithAgentKnownMaterial attaches the egress gate's vault comparison — the
// composition root wires the vault adapter here (NewVaultKnownMaterial).
// When nil, a run that may execute tools fails closed at the middleware's
// construction; the rule is not weakened by leaving it unwired.
func WithAgentKnownMaterial(km assistant.KnownMaterial) WSServerOption {
	return func(ws *WSServer) { ws.agentKnownMaterial = km }
}

// WithServerPanelPolicy gives panel approvals the same store the panel uses
// for decisions, scoped to the server-panel principal.
func WithServerPanelPolicy(p assistant.GlobalPolicy) WSServerOption {
	return func(ws *WSServer) { ws.panelPolicy = p }
}

// WithAgentPolicy attaches the ONE global agent policy the ask run grants
// are minted from (ADR-0020 §7 as amended — amendment proposed, awaiting
// owner approval). The run mint resolves it through content.ResolvePolicy —
// the one place the global-default/workspace-override order is stated. When
// nil/unset, ask runs carry no grant and the model is offered no tools.
func WithAgentPolicy(p assistant.GlobalPolicy) WSServerOption {
	return func(ws *WSServer) { ws.agentPolicy = p }
}

// WithAgentAccess attaches the record of which agent programs a person has
// admitted to the tool endpoint, so the answers can be read back and unmade
// (nocx-6jbad). Unset, agentAccess.list and agentAccess.forget answer "not
// available": a window that cannot see the document must not draw an empty
// list, which reads as "you have decided nothing".
func WithAgentAccess(store AgentAccessStore) WSServerOption {
	return func(ws *WSServer) { ws.agentAccess = store }
}

// WithAgentRecords connects Settings to the same store the launcher reads.
func WithAgentRecords(store AgentRecordsStore) WSServerOption {
	return func(ws *WSServer) { ws.agentRecords = store }
}

// WithAgentDetection connects Settings to the detection of which agents are on
// this machine. Unset, agentRecords.detect is not available.
func WithAgentDetection(detector AgentDetector) WSServerOption {
	return func(ws *WSServer) { ws.agentDetection = detector }
}

// WithLiveEffects names which effect classes a declared tool actually
// carries — policy.get's "live". The value is agenttools.LiveEffects(), read
// at the composition root beside WithAgentPolicy: the policy says what a run
// MAY do, this says which of those rows anything can do at all, and the
// settings surface needs both to avoid drawing five controls that govern
// nothing as equals to the two that do.
//
// Passed in rather than reached for. It is static data off a compile-time
// table, so the root is where it becomes a dependency — the same reason
// WithBuildInfo reads internal/version there instead of in a handler.
func WithLiveEffects(live []content.Effect) WSServerOption {
	return func(ws *WSServer) { ws.liveEffects = live }
}

// WSServerOption configures a WSServer.
type WSServerOption func(*WSServer)

// WithProfileRepository attaches a profile repository to the server, enabling
// the profiles.* JSON-RPC methods.
func WithProfileRepository(pr profile.ProfileRepository) WSServerOption {
	return func(s *WSServer) { s.profiles = pr }
}

// WithGroupRepository attaches a group repository to the server, enabling the
// groups.* JSON-RPC methods.
func WithGroupRepository(gr profile.GroupRepository) WSServerOption {
	return func(s *WSServer) { s.groups = gr }
}

// WithCredentialStore attaches a credential store, enabling the
// secrets.* and vault.* secret operations. The backend is taken as a
// MaterialStore because the resolver is built from it here; handlers are
// handed the store's stanceless-read-free half instead.
func WithCredentialStore(cs credential.MaterialStore) WSServerOption {
	return func(s *WSServer) {
		s.material = cs
		s.credentials = cs
	}
}

// WithVaultUnsealer attaches the seam that raises the vault's own unlock and
// waits for it, so an operation read can continue rather than fail. Wired at
// the composition root with the vault itself; a server built without one
// answers a sealed vault with the sealed error, which the renderer's replay
// seam turns into the same dialog (ADR-0032).
func WithVaultUnsealer(u credential.Unsealer) WSServerOption {
	return func(s *WSServer) { s.unsealer = u }
}

// credentialResolver is the stanced read seam over the credential store.
//
// AN OPERATION READ FROM IT BLOCKS on a person answering the dialog, so no
// caller may hold a capability admission across one: vault.unseal runs under
// the vault gate, and an operation waiting inside that gate is a prompt whose
// answer is refused "Control plane busy" (nocx-o3606). Handlers resolve
// material before or after their operation, never inside it.
func (s *WSServer) credentialResolver() credential.Resolver {
	if s.material == nil {
		return nil
	}
	return credential.NewResolver(s.material, s.unsealer)
}

// WithCredentialStore attaches a credential store, enabling the

// WithSettingsRegistry attaches a settings registry to the server, enabling
// the settings.* JSON-RPC methods. Also wires the registry's change notifier
// so every connected client receives settings.changed broadcasts.
func WithSettingsRegistry(r *settings.Registry) WSServerOption {
	return func(s *WSServer) {
		s.settings = r

		r.SetNotifier(func(revision int, keys []string) {
			s.broadcastSettingsChanged(revision, keys)
		})
	}
}

// WithBackupService attaches the structured Backup & Restore service.
func WithBackupService(svc *backup.Service) WSServerOption {
	return func(s *WSServer) { s.backupService = svc }
}

// WithBackupFileSaver injects the native save-file capability. Tests can
// provide a deterministic writer; production passes backup.SaveToFile.
func WithBackupFileSaver(saver func(string, string) (*backup.SaveResult, error)) WSServerOption {
	return func(s *WSServer) { s.backupFileSaver = saver }
}

// WithContentDB attaches the durable content store backing history.query.
// When absent, the method answers source=session so the overlay labels what
// it shows "this session only" instead of presenting the in-memory ledger as
// all history (contracts/history.query.schema.json).
func WithContentDB(db content.ContentDB) WSServerOption {
	return func(s *WSServer) { s.contentDB = db }
}

// WithProfileService attaches a profile domain service for import
// operations, providing a single validated write path and atomic imports.
func WithProfileService(svc *profile.ProfileService) WSServerOption {
	return func(s *WSServer) { s.profileSvc = svc }
}

// WithSnippets attaches the snippet library service to the server, enabling
// the snippets.* JSON-RPC methods. When nil, those methods return -32601.
func WithSnippets(svc *snippet.Service) WSServerOption {
	return func(s *WSServer) { s.snippets = svc }
}

// WithNotes attaches the notes library service, enabling the notes.*
// JSON-RPC methods. When nil, those methods return -32601 and the panel
// says the library is unavailable — never an empty list.
func WithNotes(svc *note.Service) WSServerOption {
	return func(s *WSServer) { s.notes = svc }
}

// WithUIState attaches the UI-state store, enabling the uistate.* JSON-RPC
// methods. When nil, those methods return -32601 and the shell falls back to
// its declared defaults — a sidebar at 240px that does not survive a restart,
// which is what the product looked like before ADR-0033.
func WithUIState(store *uistate.Store) WSServerOption {
	return func(s *WSServer) { s.uiState = store }
}

// WithAPI attaches the API-testing collection service and the sender,
// enabling api.collections.*, api.request.read/write and api.request.send.
//
// The whole folder surface, not the reading half: api.collections.create
// mints a folder and api.request.send resolves the environment it is sent
// under, so both the creator and the environment reader are reached from
// this one domain — through one handle table and one root re-validation.
// With no collection service those methods return -32601; with a collection
// service but no sender, everything but api.request.send answers — a
// collection you can read and edit but not fire, which is an honest half of
// the feature rather than a send that quietly does nothing.
func WithAPI(collections apicoll.Collections, sender apisend.Sender, refs capability.SecretRefs) WSServerOption {
	return func(s *WSServer) {
		s.apiCollections = collections
		s.apiSender = sender
		s.apiSecretRefs = refs
	}
}

// WithAPIImportFetcher attaches the seam that acquires an import document by
// URL (internal/apifetch), enabling one source of api.import.postman.
//
// It is a separate option rather than a parameter of WithAPI because it wires
// a capability that may be absent. Without it, `url` is refused by name
// (ErrImportURLUnavailable), while `path`, `document`, and `archiveBytes` go
// on working — absence is the capability, and the renderer draws the entrance
// from what the backend answers.
func WithAPIImportFetcher(f apifetch.Fetcher) WSServerOption {
	return func(s *WSServer) { s.apiFetch = f }
}

// WithBuildInfo attaches the running binary's description, which is what
// app.about answers with. The transport is told rather than reading
// internal/version itself: that package's vars are link-time state, and a
// second reader of them inside the transport would be a second place the
// answer lives — and would leave no way for a test to assert what this method
// sends for a build nobody can produce on demand.
//
// Not attaching it is not a failure mode with a hole in it: the descriptor's
// fields are then the zero value, and the DTO says "unknown" in each, which is
// what the About page is built to render.
func WithBuildInfo(b version.BuildInfo) WSServerOption {
	return func(s *WSServer) { s.build = b }
}

// WithCaptureRegistry injects the pending-capture registry. Test seam:
// production constructs its own. The injected registry must not be shared
// across servers.
func WithCaptureRegistry(r *credential.CaptureRegistry) WSServerOption {
	return func(s *WSServer) {
		s.captures = r
	}
}

// WithVaultLifecycle attaches the vault seal-lifecycle surface, enabling the
// vault.* JSON-RPC methods.
func WithVaultLifecycle(vl VaultLifecycle) WSServerOption {
	return func(s *WSServer) { s.vaultLifecycle = vl }
}

// WithFilesystemRegistry attaches the binding registry backing the files.*
// control plane (fm-w8). When absent, those methods return -32601. The
// composition root constructs the registry (internal/app/app.go); without
// this line the whole filesystem package is reachable from its own tests
// and nowhere else (AGENTS.md check 5).
func WithFilesystemRegistry(r *filesystem.Registry) WSServerOption {
	return func(s *WSServer) { s.filesys = r }
}

// WithFilesystemProviderFactory attaches the provider builder files.open
// uses. The composition root supplies the local or far-helper provider
// for the session (AD-8). When the factory is absent, files.open returns
// an error.
func WithFilesystemProviderFactory(f FilesystemProviderFactory) WSServerOption {
	return func(s *WSServer) { s.filesProviderFor = f }
}

// WithLocalFilesystemDomainNamer attaches the seam that names the failure
// domain of a path fs.complete reads. That method completes against the
// backend's own filesystem and has no binding to ask, so the composition
// root supplies the local provider's mount-table answer (filesystem.
// DomainNamer) — the same answer a local binding's handle gives, from the
// same owner. Without it, every completion shares one conservative domain,
// which is bounded but cannot keep a hung mount away from a healthy one.
func WithLocalFilesystemDomainNamer(n filesystem.DomainNamer) WSServerOption {
	return func(s *WSServer) { s.fsCompleteDomainNamer = n }
}

// WithGitRegistry attaches the binding registry backing the git.* control
// plane (spec §5.1). When absent, those methods return -32601. The
// composition root constructs the registry (internal/app/app.go); without
// this line the whole git package is reachable from its own tests and
// nowhere else (AGENTS.md check 5).
func WithGitRegistry(r *registry.Registry) WSServerOption {
	return func(s *WSServer) { s.git = r }
}

// WithGitRepoFactory attaches the repo factory git.open invokes. The
// composition root wires the local factory (internal/git/local) for local
// sessions; the transport never constructs one itself (AD-8, D16 — the
// factory IS the local/remote seam). When absent, git.open answers an
// error.
// WithPaneOpenedNote wires a note about every pane nocx opens — either
// caller, renderer or backend, through the one open path (nocx-xn63t.1.4).
// The note receives what was asked for and the session that resulted; it is
// a note and not a callback, so nothing on the open path waits on it or
// fails because of it, and the receiver owns whatever the fact is worth.
// Passing nil is the same as not wiring one.
func WithPaneOpenedNote(note func(spec OpenSpec, sid session.ID)) WSServerOption {
	return func(s *WSServer) { s.paneOpenedNote = note }
}

func WithGitRepoFactory(f git.RepoFactory) WSServerOption {
	return func(s *WSServer) { s.gitFactory = f }
}

// GitOpenRefusal carries a helper selection refusal. The far-helper axis
// supplies Message and leaves State empty, so git.open returns an RPC error.
// State retains the legacy result-state contract until the renderer migration
// in nocx-oalo1.6.3 removes it together with its transport branch.
type GitOpenRefusal struct {
	State   git.OpenState
	Message string
}

// GitOpenSelection is the composition root's current answer for an SSH pane:
// either a helper-backed factory or a refusal. Selection never starts an
// install or asks for consent (ADR-0068, ADR-727g63tr).
// Refusal and Factory are mutually exclusive.
type GitOpenSelection struct {
	Factory git.RepoFactory
	Refusal *GitOpenRefusal
}

// HostedSessionOpen is the synchronous result of selecting a helper-owned
// session. Host, Account and Generation are facts used by later projections;
// Session carries the helper-minted authoritative id.
type HostedSessionOpen struct {
	Session    session.Session
	Host       string
	Account    string
	Generation string
	// HelperCommand is the path of the helper binary on the execution host
	// that the bridge execs. It rides here because it is learned by the
	// install, at open, and it is the one part of the route back that no
	// later reader can re-derive without writing to the host again
	// (nocx-k6p18.30): re-deriving it means an install pass at startup, and
	// a startup pass that writes to somebody's machine to answer a question
	// about a session it may not even still have is the wrong trade.
	HelperCommand string
	// Fingerprint is the execution machine's host public-key fingerprint —
	// the consent key the helper selection already decided on (D8). It rides
	// here so the durable binding can record which machine's consent this
	// session stands on, and so a later re-adoption re-asks that decision
	// instead of assuming it.
	Fingerprint    string
	LifecycleLane  lifecycle.LaneID
	StartLifecycle func()
	AbortLifecycle func()
	// LifecycleResumeIntact means the helper resumed at the coordinator's
	// durable lifecycle cursor, with no missing frames before the replay.
	LifecycleResumeIntact bool
	// DetachLifecycle ends the pane's lifecycle leg as an ORDERLY HANDOVER —
	// the coordinator giving the session back to its helper (process
	// shutdown, a re-adopt that lost the write-lease) — with no loss anywhere
	// (ADR-0076). AbortLifecycle is the failure rollback; this is the
	// departure.
	DetachLifecycle func()
	// IntegrationShell, IntegrationStatus and IntegrationReason are what the
	// opener already knows about this session's shell integration, for the
	// axis session.integrationChanged renders (nocx-k6p18.31).
	//
	// They are carried only by an opener that has no other way to say it. The
	// ORDINARY open does not fill them in and must not: a remote session's
	// launch-time refusal is the ssh channel's own answer and
	// registerRemoteIntegration reads it there, which is the one owner of
	// that question. A RE-ADOPTION has no ssh channel and no launch — it
	// attached to a shell that was started by a process that no longer
	// exists — so the only thing that knows whether its lifecycle channel
	// came back is the pass that tried to bring it back.
	//
	// An empty status is not "unknown", it is "do not register": absence on
	// this axis is how "conventional by design" is expressed, and a session
	// with nothing to say must go on saying nothing.
	IntegrationShell        string
	IntegrationShellVersion string
	IntegrationStatus       string
	IntegrationReason       ssh.RefusalReason
	// ConventionalInput reports that the opener or helper inventory knows
	// this shell was started without a lifecycle channel by design.
	ConventionalInput bool
	// PublishFailure is why this session's integration bundle did not reach
	// the host, when the opener attempted the copy and it did not land
	// (nocx-1kejz.4). Empty for a route that publishes nothing and for one
	// whose copy succeeded.
	//
	// IT IS DELIBERATELY NOT IntegrationReason. That field is a fact about the
	// session — did the shell integrate — and a failed copy settles nothing:
	// the far side may hold a generation from an earlier publish and integrate
	// from it perfectly. Carrying it on the axis would answer a question the
	// axis has not been asked, which is the defect nocx-dvql removed from the
	// open ack; carried beside it, it stays one fact with one owner.
	PublishFailure shellintegration.PublishFailureReason
	// ObserveOutputHoles installs the coordinator's handler for stretches of
	// this session's output that never crossed the wire — the execution
	// host's bounded window reclaimed them before this machine could receive
	// them (AD-9 on the helper's side, nocx-k6p18.25). Nil for an opener
	// with nothing to report.
	//
	// It is a REGISTRATION and not a value because the hole has a position
	// and the position is only known later, in stream order: the handler is
	// called from the goroutine that reads the session, between the last
	// byte before the hole and the first byte after it, which is what lets
	// the ring place it at an offset that is actually the hole's.
	ObserveOutputHoles func(func(lost uint64, reason string))
	// AcceptFirst is the open order's acceptance of the first shown shell
	// (nocx-oalo1.8.8). The order keeps that shell hidden until the open that
	// raced for it is accepted; the transport calls this after committing the
	// answer and installing the shell's receiver, pump and exit monitor, and
	// the act publishes the winner and opens the order's first-bind barrier.
	// Nil is an opener with no order racing.
	AcceptFirst func() error
	// AbortCarrier ends the carrier a CANDIDATE used when its open lost and
	// the shell is closed. A served far helper's lane, client and tools belong
	// to the candidate, and the serving lease other panes share is not touched.
	// Nil for the ordinary path, whose carrier the transport's teardown owns.
	AbortCarrier func()
	// Claim is the idempotency key THIS shell's spawn carried, when the opener
	// knows it (ALX-2174). An open that raced two carriers has two keys, and
	// the binding must complete the winner's row — deleting the sibling's key
	// would settle a request another helper is still running.
	Claim string
	// BindingGeneration is the driver binding this open was made under, when
	// one exists. Zero is an open no driver bound. It rides here so a refused
	// open can end THIS order and not a newer one for the same pane
	// (nocx-oalo1.8.8).
	BindingGeneration uint64
}

// HelperSessionOpener is "this destination's helper opens the session".
//
// IT IS ASKED FOR EVERY DESTINATION, and that is the whole of what makes this
// machine an entry in the inventory rather than a mode (L1 of the local-helper
// design, D11 of level 1). Before nocx-ie23r.3 the call was made only on the
// remote branch, so a local pane could not reach a helper even when one was
// serving on its own socket; the opener answers "not mine" for what it does
// not own, which is the same sentence it has always answered, now asked one
// question more.
//
// claim is the idempotency key the coordinator wrote a durable claim under
// BEFORE this call (L7), and the spawn carries it so a repeat answers with
// the session the first one made rather than forking a second shell. Empty
// means no claim was written and the caller is owed no promise — every remote
// open today, whose spawn/binding interval is the same hole and is not this
// bead's to close.
type HelperSessionOpener interface {
	OpenHosted(ctx context.Context, cfg session.Config, claim string) (HostedSessionOpen, bool, error)
}

func WithHelperSessionOpener(opener HelperSessionOpener) WSServerOption {
	return func(s *WSServer) { s.helperSessionOpener = opener }
}

// GitFactoryFor reads the live helper selection for an SSH pane without side
// effects. The handler and the open currently consult it separately, so a
// connection-axis change can invalidate the earlier selection. The factory
// must revalidate availability when opening; a selection is not a lease.
type GitFactoryFor func(sess session.Session) GitOpenSelection

// WithGitHelperFactory attaches the helper-backed factory selection for SSH
// sessions (the remote-helper design). The composition root wires it from
// the pane's connection binding and the far-helper registry; when absent,
// git.open answers the not-available error for SSH sessions.
func WithGitHelperFactory(f GitFactoryFor) WSServerOption {
	return func(s *WSServer) { s.gitHelperFor = f }
}

// WithFilesRevealer attaches the OS file-manager reveal capability
// (files.reveal). When absent, files.reveal returns -32601: the dev-web
// harness has no Wails runtime, and a reveal that did nothing would be a
// silent lie (design §5.2).
func WithFilesRevealer(r FilesRevealer) WSServerOption {
	return func(s *WSServer) { s.revealer = r }
}

// DefaultDomainConflictWaitTimeout is how long a conflicting control request
// waits on its domain gate before being refused. The window it exists to
// bridge is the task tail: a handler enqueues its response and the permit is
// released a moment later, so a sequential client's next request can arrive
// while the gate is still held. That window is microseconds; a second is
// generous headroom for a genuinely queued request (the brief's "queue of
// length two") while keeping the wait perceptually short when the gate is
// held by a long operation.
const DefaultDomainConflictWaitTimeout = time.Second

// WithDomainConflictWaitTimeout sets how long a request waits on a domain
// conflict gate before the wait is refused. Tests use a short value to
// exhaust the bound deterministically and a long one to hold a conflict
// open; the composition root names the production value explicitly, the
// same way it names the lane capacity.
func WithDomainConflictWaitTimeout(d time.Duration) WSServerOption {
	return func(s *WSServer) { s.domainWaitTimeout = d }
}

// THERE IS NO LANE OPTION ANY MORE (ADR-8eej3e66 §7, stage 8), and the
// credit window's option is not here either: it is test-only, so it lives in
// credit_window_option_test.go where the dead-code ratchet can see it is
// reached by tests and by nothing a build ships.

func NewWSServer(logger log.Logger, reg session.Registry, opts ...WSServerOption) *WSServer {
	s := &WSServer{
		log:         logger,
		registry:    reg,
		diagStarted: time.Now(),
		upgrader: websocket.Upgrader{
			// CheckOrigin is always permissive; our own authorize
			// call handles origin/host policy before the upgrade.
			CheckOrigin: func(r *http.Request) bool { return true },
		},
		rx:                         make(map[session.ID]*sessionRx),
		closing:                    make(map[session.ID]*sessionClose),
		exitCleanup:                make(map[session.ID]chan struct{}),
		readopting:                 make(map[session.ID]struct{}),
		recorderDrains:             make(map[session.ID]*sessionRecorderDrain),
		unanswered:                 make(map[session.ID]openAdoption),
		conns:                      make(map[*wsConn]struct{}),
		outboundBudget:             outbound.NewBudget(outboundBudgetBytes),
		tunnels:                    make(map[string]*tunnel.Tunnel),
		resolver:                   &resolverHolder{},
		ownerTunnels:               make(map[*wsConn]map[string]struct{}),
		origins:                    LoopbackOriginPolicy{},
		agentApprovals:             assistant.NewApprovalStore(),
		sessionPolicy:              newSessionPolicyStore(),
		laneInteractivity:          newLaneState(),
		mutations:                  catalog.NewMutationStore(),
		pendingRuns:                make(map[int64]askRunContext),
		filesBindings:              make(map[string]*filesBinding),
		filesBySession:             make(map[session.ID]map[string]struct{}),
		lanes:                      make(map[session.ID]*sessionLane),
		attemptProjections:         make(map[string]*attemptProjection),
		historySources:             make(map[string]historyAttemptScope),
		filesPollInterval:          defaultFilesPollInterval,
		filesRefreshStateThreshold: defaultFilesRefreshStateThreshold,
		heartbeatReadWindow:        DefaultHeartbeatReadWindow,
		domainWaitTimeout:          DefaultDomainConflictWaitTimeout,
		toolSurfaces:               make(map[session.ID]toolSurfaceStatus),
		publishFailures:            make(map[session.ID]shellintegration.PublishFailureReason),
		controlDrainTimeout:        defaultControlDrainTimeout,
		recorderDrainTimeout:       defaultControlDrainTimeout,
		fsCompleteReadDir:          os.ReadDir,
		gitBindings:                make(map[string]*gitBinding),
		gitBySession:               make(map[session.ID]map[string]struct{}),
		paneObserverSweep:          DefaultPaneObserverSweep,
		blockStream:                &blockStream{},
		operationRows:              NewOperationRows(),
	}
	// The mint's emitter is this server: a drop is told to the renderer
	// over this socket. Constructed here so there is exactly one store per
	// server and no window in which a mint site could reach a different one.
	s.sources = NewSourceTicketStore(s)
	if caps, err := credential.NewCaptureRegistry(); err != nil {
		// No entropy for the fingerprint key: no offers are made and
		// capture saves are refused. A predictable fingerprint key would be
		// worse than none — the equality facts would be forgeable.
		logger.Error("capture registry unavailable; no offers will be made", "error", err)
	} else {
		s.captures = caps
	}
	for _, o := range opts {
		o(s)
	}
	s.buildControlPlane()
	return s
}

// buildControlPlane wires the scheduling contract after every option has
// been applied: the lane, the capacity-one resource admissions (probe,
// agent probe, dialog), the domain gates and the validated registration
// set. A registration that cannot be validated fails the server build
// rather than freezing a socket at runtime.
func (s *WSServer) buildControlPlane() {
	// NOTHING REFUSES ADMISSION (ADR-8eej3e66 §7, stage 8). Ordinary work is
	// handed over and runs on its own goroutine; the credit window bounds what
	// a client may have outstanding, and each call's declared turn and max
	// bound the call. The ordinary execution lane, the per-operation queues
	// and the probe/ask capacity semaphores are gone with the capacity answer.
	work := control.AsyncSubmission{}
	s.work = work
	// THE CREDIT DECLARATION (credit.go). The exempt set is the transport's
	// existing ingress-critical set, not a second list: both ask the same
	// question — "must this method never wait behind the work it rescues?" —
	// and one owner for that answer is what keeps the wire and the read loop
	// from drifting apart.
	window := s.creditWindow
	if window == 0 {
		window = DefaultCreditWindow
	}
	s.credit = newCreditConfig(window, ingressCriticalMethods, reservedCreditMethods)
	// Connection probes, the ask stream, the picker and screen offers
	// are handed over like everything else. Their tasks are registered with
	// the inflight set, so Stop cancels and joins them; none of them refuses.
	s.probeSub = &inflightSubmission{inflight: &s.inflight, inner: work}
	s.screenOfferSub = &inflightSubmission{inflight: &s.inflight, inner: work}
	s.askSub = &inflightSubmission{inflight: &s.inflight, inner: work}
	s.lifecycleSub = &inflightSubmission{inflight: &s.inflight, inner: control.NewKeyedOrderedSubmission("lifecycle")}
	if s.lifecyclePub != nil {
		s.lifecyclePub.SetLaneSubmission(s.submitLifecycleWork)
	}
	// The native picker is the same shape: one at a time, the second waits for
	// the first to close (ADR-8eej3e66 §5). It is acquired on the task
	// goroutine by the handler.
	s.dialogSub = &inflightSubmission{inflight: &s.inflight, inner: work}
	s.dialogAdmit = control.NewWaitingSemaphore("dialog", 1, s.domainWaitTimeout)
	if s.storeGuard == nil {
		s.storeGuard = capability.NewStoreGuard(catalog.Declarations(), s.domainWaitTimeout)
	}
	gates := s.domainGates()
	// The git domain's stage-5 scheduler: one order gate for every checkout
	// and one bulkhead for every mount, shared by all git.* methods.
	gitOrder := schedule.NewKeyed("git-checkout")
	gitBulkhead := schedule.NewBulkhead("git", schedule.Limits{
		Capacity:           gitBulkheadCapacity,
		PersonReserved:     gitPersonReserved,
		AbandonedPerDomain: gitAbandonedPerDomain,
		AbandonedGlobal:    gitAbandonedGlobal,
	})
	// The per-resource FIFOs stage 6 put where the session, content and API
	// domain gates were (ADR-8eej3e66 section 5).
	orders := s.resourceOrders()
	s.orders = orders
	// CONTENT'S ORDER AND ITS EXCLUSION HAVE TWO OWNERS, and each keeps the
	// one it owns. Migration stage 6 gave content per-resource order (the
	// FIFO); stage 7 gave every writer and coherent reader of the store set
	// the shared barrier that backup.restore excludes them with. Taking the
	// guard's whole shared plan for content would put every content write
	// back behind one capacity-one store key — the domain grain stage 6
	// removed — and taking the FIFO alone would let a restore rewrite the
	// content store while a collection write was running. So: barrier first,
	// then the FIFO, acquired as one composite.
	contentOrder := control.NewComposite(
		s.storeGuard.SharedBarrier(capability.StoreContent), orders.content,
	)
	// THE FILESYSTEM'S FAILURE DOMAINS (stage 4): one bulkhead per mount or
	// attested host, with part of each reserved for a person and a breaker
	// for a domain that keeps abandoning workers. The whole-domain gate it
	// replaces is gone, so filesystem is not in domainGates any more.
	//
	// A COMPOSITION MAY SUPPLY ITS OWN (WithFilesDomains, a test seam): the
	// registry is wiring, not runtime state, and the server hands it to the
	// files handlers and to the agent's file tools alike, so every reader of
	// this field reads the same value for the life of the server.
	if s.filesDomains == nil {
		s.filesDomains = domains.New(domains.FilesystemDefaults())
	}
	// Every admission leaf this server built, for app.diagnostics. There is no
	// lane: the leaves are the stores and per-resource orders, the two
	// serialisation points, and the session gate.
	s.diagAdmits = []control.Admission{
		gates.config, gates.vault, gates.session,
		orders.session, orders.content, orders.api,
		s.dialogAdmit,
	}
	immediate := control.ImmediateSubmission{}
	// The signal lane, built here rather than inside signalSpecs because it
	// has TWO users and must be one lane: the method a person's Stop calls,
	// and the delivery of a Stop that was held for an attempt's start
	// (nocx-zas0d, ws_signal.go). Both are the same act on the same session,
	// so they share the bound and the serialisation.
	s.signalOps = capability.NewSessionOperations(orders.session, s.registry, s.profileUsage)
	s.signalSub = work
	// The request broker is constructed here, once the server's connection
	// set exists: its delivery seams are this server's own snapshot and
	// per-connection enqueue, and its resolution methods register on the
	// ingress-critical set below (the resolution must never wait behind
	// request work — a pending requestor blocks on it).
	s.broker = NewBroker(s.rendererConns, s.rendererDeliver)
	configOp, rolesWired := s.buildConfigOp(gates.configVault)
	noteOp := capability.NewNoteOperation(gates.config, s.notes)
	snippetOp := capability.NewSnippetOperation(gates.config, s.snippets)
	specs := make([]methodSpec, 0, 96)
	specs = append(specs, rpcCancelSpec(immediate))
	specs = append(specs, s.operationOutcomeSpec(s.work))
	specs = append(specs, s.creditSpec())
	specs = append(specs, s.heartbeatSpecs(immediate)...)
	specs = append(specs, s.sessionSpecs(orders.session, gates.config)...)
	specs = append(specs, whenAvailable(
		s.hostSessionInventorySpecs(work)[0],
		func() bool { return s.hostSessionInventory != nil },
		"method not found: helper session inventory not wired",
	))
	specs = append(specs, s.signalSpecs()...)
	specs = append(specs, s.askResolverSpecs(immediate)...)
	specs = append(specs, s.laneInteractivitySpec(immediate))
	specs = append(specs, s.runResolutionSpec(immediate), s.sudoPasswordAnswerSpec(immediate))
	specs = append(specs, s.clientHostSpecs(immediate, s.work)...)
	specs = append(specs, s.configSpecs(gates.config, gates.configVault, configOp, rolesWired, noteOp, snippetOp)...)
	specs = append(specs, s.backupSpecs(gates.config, s.storeGuard)...)
	specs = append(specs, s.vaultSpecs(gates.configVault, gates.vault, s.storeGuard)...)
	specs = append(specs, s.notifySpecs()...)
	specs = append(specs, s.notifyFeedSpecs()...)
	specs = append(specs, s.secretSpecs(gates.configVault, gates.vault, contentOrder)...)
	specs = append(specs, s.gitSpecs(gates.session, gitOrder, gitBulkhead)...)
	// One files route for the panel and the assistant: the same two operations,
	// so the assistant's per-call binding is registered and closed inside the
	// same scopes a files.* request uses.
	files := s.filesOperations(gates.session)
	specs = append(specs, s.filesSpecs(files)...)
	specs = append(specs, s.apiSpecs(orders.api, gates.vault)...)
	specs = append(specs, s.contentSpecs(contentOrder, work)...)
	// history.status rides the plain submission, not the content order: it is
	// a mutex read of in-memory state and must stay answerable while the
	// content domain is exactly what is broken.
	specs = append(specs, s.historyStatusSpecs(work)...)
	specs = append(specs, s.checkoutsStatusSpecs(work)...)
	specs = append(specs, s.agentSpecs(work, contentOrder, configOp, noteOp, snippetOp, s.agentTools, s.assistantClient, s.askSub, files)...)
	specs = append(specs, s.ledgerSpecs(work, contentOrder)...)
	specs = append(specs, s.layoutSpecs(work, contentOrder)...)
	specs = append(specs, s.shellSpecs(gates.session)...)
	specs = append(specs, s.aboutSpecs()...)
	// The panel's bootstrap rides the plain submission for the same reason
	// app.about does: drawing a nonce touches no store and no host, and the
	// moment a person needs the panel is the moment something else may be
	// broken.
	specs = append(specs, s.serverPanelSpecs()...)
	specs = append(specs, s.diagnosticsSpec())
	specs = append(specs, s.lifecycleSpecs()...)
	specs = append(specs, s.policySpecs()...)
	specs = append(specs, s.agentAccessSpecs()...)
	specs = append(specs, s.agentRecordsSpecs()...)
	specs = append(specs, s.agentDetectionSpecs()...)
	specs = append(specs, s.agentCatalogueSpecs()...)
	specs = append(specs, s.agentEmittingSpecs()...)
	specs = append(specs, s.agentRuleStoreSpecs()...)
	specs = append(specs, s.agentCalibrationSpecs()...)
	specs = append(specs, s.agentTypeSpecs()...)
	specs = append(specs, s.seamSpecs(orders.session)...)
	specs = append(specs, s.historyPageSpecs(orders.session)...)
	methods, err := buildMethodSpecs(specs)
	if err != nil {
		panic("nocx: control-plane registration: " + err.Error())
	}
	s.methods = methods
}

// domainGates builds one gate per domain, capacity 1 — the conservative
// whole-domain exclusion (capability package doc). The gates WAIT (bounded)
// for capacity: a conflicting operation queues rather than being refused,
// so a sequential client's back-to-back requests are never told the control
// plane is busy. The composition root (this function) is the only place a
// gate is constructed; operations take them as separate parameters and
// compose in the canonical order.
type domainGates struct {
	config, vault, session control.Admission
	// configVault is the plan for ONE operation that writes both stores —
	// the config document and the vault row references into it. It is asked
	// for once, because the two per-store plans share the vault-reset
	// barrier and composing them takes it twice: a reset queued between the
	// two acquisitions blocks the second by writer preference while it waits
	// for the first (ADR-8eej3e66 §5; stores.go tells the whole story).
	configVault control.Admission
}

// resourceOrders builds the per-resource FIFOs that replace the session,
// content and API domain gates (ADR-8eej3e66 section 5, migration stage 6).
// Each names the canonical keys its domain owns: the session-plane methods
// order on one session, the content-store methods on the store and on the
// layout collection, and the api.* methods on one open collection. A key
// belonging to another domain is never taken by a FIFO that does not own it;
// the one textual overlap — the api prefix also matches the layout
// collection's name — is unreachable, because an api key is a 32-hex handle
// or an absolute folder path and never that name.
//
// The session gate is NOT replaced here for shell, git and filesystem: those
// stage a read of one session under it and are the stages that migrate them.
// Session's own methods stop taking it, because what it ordered — "a close
// must not interleave an open of the same id" — is one registry lookup, which
// is atomic on its own, and what needs order is two mutations of one session,
// which the per-session FIFO orders.
type resourceOrders struct {
	session, content, api *control.ResourceOrder
}

func (s *WSServer) resourceOrders() resourceOrders {
	return resourceOrders{
		session: control.NewResourceOrder("session-order", "session:"),
		content: control.NewResourceOrder("content-order",
			"store:content", "collection:workspace-layout"),
		api: control.NewResourceOrder("api-order", "collection:"),
	}
}

func (s *WSServer) domainGates() domainGates {
	// ONE statement of which admission the answer to a vault unlock needs: a
	// plan that includes the vault's store. Every consumer of the vault's
	// plan is marked here rather than marking each one, because the mark is a
	// property of what the plan holds, not of who holds it.
	answering := func(stores ...string) control.Admission {
		return capability.UnlockAnswering(s.storeGuard.Shared(stores...))
	}
	return domainGates{
		// Config and vault are the store set of ADR-8eej3e66 §5: their
		// domain admission is now the store guard's shared plan — every
		// barrier that protects the store, then the store's own key. The
		// canonical acquisition order is unchanged (config, vault, then the
		// rest), and the guard keeps barriers ahead of keys. Content's
		// admission is not built here: stage 6 ordered it per resource, and
		// contentOrder composes that order with this plan's shared barrier.
		config: s.storeGuard.Shared(capability.StoreConfig),
		// The vault admission is DECLARED as the one vault.unseal itself
		// acquires (vaultSpecs builds VaultOperation from it). Every operation
		// that composes this gate therefore fences the operation-stance
		// credential reads inside its callback, because such a read waits for a
		// person to answer an unlock whose answer needs this gate back — twice
		// now a handler has shown somebody that dialog and refused their
		// Unlock with "Control plane busy" (nocx-o3606, nocx-9fzkk). The
		// marker travels on the store guard's plan unchanged.
		vault:       answering(capability.StoreVault),
		configVault: answering(capability.StoreConfig, capability.StoreVault),
		session:     capability.Gate(capability.GateSession, 1, s.domainWaitTimeout),
	}
}

func (s *WSServer) Start(ctx context.Context) error {
	s.lifetimeCtx = ctx
	// Fail closed: no entropy → no token → no connections.
	if err := s.mintToken(); err != nil {
		return err
	}

	// The pane-observation coalescer, for the life of the server (see
	// ws_paneobserve.go). It runs whether or not anything is enrolled: a
	// sweep with no watched pane touches one lock and returns.
	//
	// Its interval has BOTH ends, and the second one is Stop rather than the
	// caller's context. A ticker whose only end is the context passed to
	// Start outlives the server whenever that context does — which in this
	// package's own tests is the background one, so three of them went on
	// firing on every tick for the rest of the run. In a package whose 30s
	// timeouts already move between test names under constrained scheduling
	// (nocx-2h08), a leaked periodic goroutine is not a tidiness question.
	if s.paneObserver != nil {
		s.sweepDone = make(chan struct{})
		s.sweepExited = make(chan struct{})
		go s.runPaneObserverSweeps(ctx, s.sweepDone, s.sweepExited)
	}

	// Configure the upgrader to accept only our token as the subprotocol,
	// so it echoes the selected protocol on upgrade (RFC 6455).
	s.upgrader.Subprotocols = []string{tokenProtocol(s.token)}

	mux := http.NewServeMux()
	mux.HandleFunc("/session", s.handleSession)
	// The upload route (ADR: an HTTP upload beside the WebSocket, upload
	// design D3). Bytes travel as a streamed POST rather than as a new
	// binary msg-type because the data plane carries PTY I/O: a
	// multi-gigabyte upload multiplexed onto it would compete with terminal
	// responsiveness and would need application-level credit and reconnect
	// semantics invented for the purpose, where an HTTP request is an
	// independently flow-controlled byte stream on its own connection.
	//
	// The method is in each pattern, so anything but POST and OPTIONS is
	// still answered 405 by the mux itself. OPTIONS is a route of its own
	// rather than a branch inside handleUpload because the two share
	// nothing past the origin check: the preflight never reads the ticket
	// (ws_upload.go, the CORS block), and a branch is how it would one day
	// come to.
	mux.HandleFunc("POST "+uploadRoutePrefix+"{ticket}", s.handleUpload)
	mux.HandleFunc("OPTIONS "+uploadRoutePrefix+"{ticket}", s.handleUploadPreflight)
	// The download route, and the argument for it being HTTP is the
	// upload's argument with every term stronger (ws_download.go): the
	// bytes travel the SAME direction as bulk PTY output, the outbound
	// queue is deliberately lossy and a file's bytes may not be dropped,
	// and a browser can stream a response to disk where a page holding
	// WebSocket messages would have to buffer the whole file in the
	// renderer's heap first.
	//
	// GET only, and no OPTIONS beside it: a GET with no request header
	// outside the CORS safelist is a simple request, so a browser never
	// preflights it, and a route answering a request nobody makes is a
	// route nobody exercises. The origin headers still go on the reply,
	// because a page reading this with fetch needs them.
	mux.HandleFunc("GET "+downloadRoutePrefix+"{ticket}", s.handleDownloadFetch)

	// LOOPBACK, ALWAYS, AND A PORT THE OS PICKS IN EVERY SHIPPED BUILD.
	//
	// The host is a literal and is not a parameter of anything, which is the
	// half of §6 that carries the weight: loopback keeps the PTY off the
	// network entirely, and a coordinator that lives for days and could be
	// told where to bind is a coordinator that can be told to bind off
	// loopback. The option that used to take a whole ADDRESS went with
	// cmd/devharness and is not coming back.
	//
	// [devBindPort] is a NUMBER and only in a `-tags nocx_dev_bind` build,
	// where it answers zero — the OS picks — in every other, and zero there
	// too unless something asked. It exists because `make dev-web` prints an
	// `ssh -L` line that an OS-chosen port invalidates on every restart
	// (dev_bind_dev.go). It cannot move this listener off 127.0.0.1, and
	// TestDevBindNeverLeavesLoopback is the assertion that says so under both
	// builds.
	//
	// Where it actually landed is Addr's to answer, and the discovery socket
	// is how a client learns it.
	bindPort, err := devBindPort()
	if err != nil {
		return fmt.Errorf("ws listen: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(bindPort))
	if err != nil {
		return fmt.Errorf("ws listen: %w", err)
	}
	s.listener = listener
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return fmt.Errorf("ws listen: not a TCP address")
	}
	s.port = tcpAddr.Port
	s.listenAddress = listener.Addr().String()

	s.server = &http.Server{
		Handler: mux,
		// Deliberately zero: /session is a long-lived upgrade, and this
		// setting would bound its header block along with everything
		// else's. The upload route's own header deadline is applied one
		// layer down, by uploadGuardConn, which can tell the two routes
		// apart before the parse finishes because it reads the request
		// line itself (ws_upload.go, §5.4).
		ReadHeaderTimeout: 0,
		// The guard is the net.Conn the listener returned, so this is
		// where a handler gets hold of the one watching its own request —
		// which is how the upload route sees a body that overran its own
		// Content-Length (§5.4), something net/http hides by design.
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if g, ok := c.(*uploadGuardConn); ok {
				return context.WithValue(ctx, uploadGuardKey{}, g)
			}
			return ctx
		},
		// StateIdle is the only moment net/http says "that request is
		// over and the next has not started", which is exactly the
		// interval the guard needs to re-open on a reused connection.
		ConnState: func(c net.Conn, state http.ConnState) {
			if g, ok := c.(*uploadGuardConn); ok && state == http.StateIdle {
				g.restart()
			}
		},
	}
	guarded := uploadGuardListener{Listener: listener, timeout: s.transfers.headerDeadline}
	go func() {
		if err := s.server.Serve(guarded); err != nil && err != http.ErrServerClosed {
			s.log.Error("ws server error", "error", err)
		}
	}()

	s.log.Info("ws server started", "port", s.port)
	// The first presence report, and the one that makes every later one
	// mean something: the server is listening and nobody is attached. A
	// vault that has never been told anything cannot tell "nobody is here"
	// from "nobody has said", so it does not suspend — which would leave a
	// coordinator that restored sessions before the first window opened
	// answering "no client connected" instead of waiting for one (D9).
	s.notePresence()
	return nil
}

func (s *WSServer) Stop(ctx context.Context) error {
	// Mark stopped first so getOrCreateRx refuses new rings while
	// hijacked WebSocket handlers are still running. Do NOT nil s.rx —
	// the map stays usable for lookups until the final goroutine exits.
	s.ringsMu.Lock()
	s.stopped = true
	s.ringsMu.Unlock()
	// Stop ordered submissions before tearing down server-owned resources.
	// Existing tasks can finish, but no new task is admitted during shutdown.
	for _, spec := range s.methods {
		if stopper, ok := spec.submission.(control.Shutdownable); ok {
			stopper.Shutdown()
		}
	}
	// Cancel every running upload first. A transfer holds (over SFTP) a
	// pooled connection reference for its lifetime and nothing else in this
	// teardown would release it, and the POST that carries its body waits
	// on the transfer — so an uncancelled one would also hold Shutdown open
	// below. The wait inside is bounded and never waits for the upload.
	s.cancelAllTransfers()
	// And let go of every unredeemed source ticket. Each holds an open
	// descriptor on a file a person chose (ws_upload_source.go), and a
	// stopped server is the last of the three events that end that
	// interval — the other two being the claim and the TTL.
	s.sources.Close()
	if s.sudoPasswordBroker != nil {
		s.sudoPasswordBroker.Close()
	}
	s.remoteSudo.shutdown()

	// Cancel and drain in-flight off-loop control work (probes, dialogs).
	// Cancellation makes cooperative tasks return promptly; waitDrained
	// bounds the wait at controlDrainTimeout (the documented maximum, see
	// ws_control.go) and ABANDONS whatever ignores cancellation — the
	// forced-abandonment policy for work outside a commit interval. Session
	// output recorders are commit intervals: Stop joins them below without
	// this timeout so accepted final output is durable before return.
	// End the pane-observation coalescer with the server, not with whatever
	// context happened to start it — and WAIT for it, so a returned Stop
	// means no sweep is still running.
	if s.sweepDone != nil {
		select {
		case <-s.sweepDone:
		default:
			close(s.sweepDone)
		}
		<-s.sweepExited
	}
	if stopper, ok := s.lifecycleSub.(control.Shutdownable); ok {
		stopper.Shutdown()
	}
	s.inflight.stop()
	s.dropAttemptProjections("")
	if !s.inflight.waitDrained(s.controlDrainTimeout) {
		s.log.Warn("abandoning in-flight control work at shutdown", "maxWait", s.controlDrainTimeout)
	}

	// Shutdown stops accepting new connections but hijacked WebSocket
	// handlers can still run after it returns. That is why the stopped
	// flag, not map-nilling, is the safety mechanism.
	var shutdownErr error
	if s.server != nil {
		shutdownErr = s.server.Shutdown(ctx)
	}

	// Close all rings so blocked writers and waiters unblock.
	s.ringsMu.Lock()
	for _, rx := range s.rx {
		rx.ring.close()
	}
	s.ringsMu.Unlock()

	// Files bindings are torn down CONCURRENTLY, after the sessions they
	// belong to are gone. Each binding waits at most closeDrainTimeout for an
	// in-flight call (filesystem.Binding.close), so doing them one after
	// another would multiply that bound by the number of tabs — and a hung
	// mount hangs every local binding at once, which is exactly the shutdown
	// this bound exists for (ADR-8eej3e66 §15). Nothing in this phase reads
	// the session object: it takes the id, the transport's bookkeeping, the
	// transfer ledger and the filesystem registry.
	var filesCleanup sync.WaitGroup
	for _, sess := range s.registry.List() {
		s.stopSession(sess)
		// Files (fm-w8): Stop closes every session, which closes its
		// bindings (spec §5.1); the watcher goroutines stop with them.
		filesCleanup.Add(1)
		go func(sid session.ID) {
			defer filesCleanup.Done()
			s.filesSessionClosed(sid)
		}(sess.ID())
		// Git (spec §5.5): Stop closes every session, which closes its git
		// bindings too. No subscriber is attached at shutdown — nobody to
		// notify, and gitSessionClosed's nil capture is exactly that case.
		s.gitSessionClosed(sess.ID(), nil)
		// The session's "allow in this session" answers die with it, on
		// every path that ends one (ws_sessionpolicy.go). Nothing persists
		// them, so shutdown is the last of the three.
		s.sessionPolicy.Drop(sess.ID())
	}

	// Application shutdown destroys every pending capture (the contract's
	// list names it).
	if s.captures != nil {
		s.captures.DestroyAll()
	}
	filesCleanup.Wait()

	// Recorder admission was fenced by stopped under ringsMu. Closed rings
	// leave their buffered tail available, which each admitted recorder
	// appends before it exits; this group includes recorders whose rx was
	// removed before shutdown. The join is BOUNDED: a recorder is a commit
	// interval, so Stop waits for it, but a store that stopped answering must
	// not hold shutdown for ever (ADR-8eej3e66 §15).
	if !waitGroupWithin(&s.sessionRecorders, s.recorderDrainTimeout) {
		s.log.Warn("abandoning session recorders at shutdown", "maxWait", s.recorderDrainTimeout)
	}

	s.paneMu.Lock()
	s.parkedPanes = nil
	s.paneMu.Unlock()

	return shutdownErr
}

// waitGroupWithin waits for wg up to the bound and reports whether it
// finished. A sync.WaitGroup has no timed wait, so the join runs on its own
// goroutine; that goroutine ends when the wait does, so a timeout leaves one
// goroutine behind, which is the abandonment the caller has already recorded.
func waitGroupWithin(wg *sync.WaitGroup, bound time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// stopping reports whether Stop has begun tearing this server down.
//
// The flag is the fence getOrCreateRx and recorder admission already read
// under ringsMu; this is the read for a caller that has no other reason to
// hold that lock — monitorExit, deciding whether the end it is witnessing is
// a loss or the coordinator's own shutdown (nocx-xn63t.6.33).
func (s *WSServer) stopping() bool {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	return s.stopped
}

func (s *WSServer) Port() int {
	return s.port
}

// Addr returns the address the WS server actually bound, host and port, or
// "" before Start. There is no option to bind anywhere else: the address is
// always loopback with an OS-chosen port, so the port alone is not the
// answer to "where is it" —
// and a discovery handshake that told a client a port and let it guess the
// host would be guessing on the client's behalf.
func (s *WSServer) Addr() string {
	return s.listenAddress
}

// --- ring helpers (connection-independent, keyed by session.ID) ----------

func (s *WSServer) getRx(id session.ID) *sessionRx {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	return s.rx[id]
}

func (s *WSServer) getOrCreateRx(sess session.Session) *sessionRx {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	if s.stopped || !s.canClaimCloseLocked(sess) {
		return nil
	}
	id := sess.ID()
	identity := sess.Identity()
	if current := s.rx[id]; current != nil {
		if !current.hasIncarnation {
			return nil
		}
		if current.sameIncarnation(identity) {
			return current
		}
	}
	if _, pending := s.readopting[id]; pending {
		return nil
	}
	rx := s.installRxLocked(id, 0)
	rx.bindIncarnation(identity)
	return rx
}

// bindIncarnation assigns the receiver to the session the registry admitted.
// The caller holds ringsMu.
func (rx *sessionRx) bindIncarnation(identity session.Identity) {
	rx.incarnation = identity
	rx.hasIncarnation = true
}

func (rx *sessionRx) sameIncarnation(identity session.Identity) bool {
	return rx.hasIncarnation && rx.incarnation == identity
}

// installRxLocked replaces the current receiver and closes its ring. The old
// monitor still holds its own receiver and can close that ring again safely.
func (s *WSServer) installRxLocked(id session.ID, base uint64) *sessionRx {
	if old := s.rx[id]; old != nil {
		old.ring.close()
	}
	rx := &sessionRx{
		ring: newOutputRingAt(base), effectWake: make(chan struct{}), exitCleaned: make(chan struct{}),
	}
	s.rx[id] = rx
	return rx
}

// WatchSessionOutput drains a session's replay ring into fn, from the ring's
// oldest retained byte, until the ring closes or ctx is done.
//
// It exists so a caller that needs to SEE what a session produced never
// has to become a second StartOutput admission. A session's PTY output is a
// single-consumer stream — session.Session.StartOutput installs the one
// handler that reads it, and OpenSession already starts that handler itself
// (pumpToRing, in session_open.go) for every session it opens. A second
// caller racing pumpToRing for that same admission is refused by
// realSession.StartOutput on whichever goroutine loses, which is exactly
// the bug this method exists to make impossible to write again
// (nocx-7vx5t): the ring pumpToRing already fills is the one place
// everybody downstream of it reads from, the way ringToConn reads it for a
// renderer and recordSessionOutput reads it for the store.
//
// Used today by internal/app's local-pane tests, which open a pane through
// the shipped Transport.OpenSession and need to read back what the shell
// said without contending with the product's own pump for the session.
//
// Unlike ringToConn this applies no AD-10 credit flow control and takes no
// subscriber slot — there is nothing here to protect a socket from, and
// nothing here ever acks, so the ring is freed by the recorder or by a
// real subscriber's acks alone, same as if this reader did not exist. A
// hole or a reset in the ring — the execution-host cases ringToConn and
// recordSessionOutput both handle — is reported as an error rather than
// replayed, because neither can happen on a session this method's own
// caller opened moments ago.
func (s *WSServer) WatchSessionOutput(ctx context.Context, id session.ID, fn func(data []byte)) error {
	rx := s.getRx(id)
	if rx == nil {
		return fmt.Errorf("transport: no output ring for session %s", id)
	}
	ring := rx.ring
	pos := ring.oldestLocked()
	for {
		data, from, needsReset, hole := ring.snapshot(pos)
		if hole != nil || needsReset {
			return fmt.Errorf("transport: session %s output lost its place in the ring", id)
		}
		if len(data) == 0 {
			if ring.waitForData(ctx, pos) {
				return nil // ring closed
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			continue
		}
		fn(data)
		pos = from + uint64(len(data))
	}
}

// removeRx drops a session's receiver and returns it, or nil when another
// goroutine removed it first.
//
// The return value is a CLAIM, not a convenience. A session has two teardown
// owners — monitorExit, when the shell exits or the channel drops, and
// closeSession, when the user closes the tab — and on an explicit close BOTH
// run, because closing the session through the registry is what wakes the
// monitor. Deleting a session's files/git bindings is also the only chance to
// ANNOUNCE them: the destination is resolved at emit time from the receiver
// being removed here, so an owner captures the subscriber and then deletes.
// Two owners doing that is one of them deleting the bindings the other was
// about to announce, and the terminal notification is lost with no trace
// (nocx-2h08: git.changed(reason=sessionClosed) never arrived, and whichever
// test was waiting for a notification reported the package's 30-second bound).
//
// So the receiver is the token. Whoever removes it captured the subscriber
// from it and owns the binding teardown; the other leaves the bindings alone.
// The interval, both ends named: the session is claimed from the moment this
// returns non-nil until that owner's gitSessionClosed has enqueued the last
// terminal notification.
func (s *WSServer) removeRx(id session.ID) *sessionRx {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	rx, ok := s.rx[id]
	if !ok {
		return nil
	}
	delete(s.rx, id)
	return rx
}

// removeRxFor is removeRx for a TEARDOWN OWNER that must not touch an id a
// newer incarnation has taken (nocx-oalo1.7.2, AD-9).
//
// The three answers are different facts and the caller acts differently on
// each:
//
//	(rx, true)   ours: the receiver was this incarnation's and is removed
//	(nil, false) the id holds no receiver — another closer removed it
//	(nil, true)  a NEWER incarnation's receiver holds the id: leave it alone
func (s *WSServer) removeRxFor(id session.ID, identity session.Identity) (*sessionRx, bool) {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	return s.removeRxForLocked(id, identity)
}

func (s *WSServer) removeRxForLocked(id session.ID, identity session.Identity) (*sessionRx, bool) {
	rx, ok := s.rx[id]
	if !ok {
		return nil, false
	}
	if !rx.sameIncarnation(identity) {
		return nil, true
	}
	delete(s.rx, id)
	return rx, true
}

// claimExitRx takes the binding teardown along with the receiver. A readopt
// that arrives after this claim waits for the ID-keyed cleanup to finish.
func (s *WSServer) claimExitRx(sess session.Session) (*sessionRx, bool) {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	id := sess.ID()
	if s.exitCleanup[id] != nil {
		return nil, true
	}
	rx, present := s.removeRxForLocked(id, sess.Identity())
	if rx != nil {
		s.exitCleanup[id] = rx.exitCleaned
	}
	return rx, present
}

func (s *WSServer) releaseExitRx(id session.ID, rx *sessionRx) {
	s.ringsMu.Lock()
	close(s.exitCleanup[id])
	delete(s.exitCleanup, id)
	release := rx.afterExit
	rx.afterExit = nil
	s.ringsMu.Unlock()
	if release != nil {
		release()
	}
}

// NoteCloseRequested records that the end of this session was ASKED for by
// something that is not this server's own close handler: the composition
// root's worker closer, which ends a participant by ending its session on the
// registry directly (nocx-xn63t.6.38).
//
// IT IS THE SAME MARKER the "close" handler and closeSessionsForPanes write,
// and it has to be written BEFORE whatever ends the session: the registry
// close is what wakes monitorExit, which reads and clears the marker to
// decide whether this end is news. Without it a close the coordinator
// performed files a warning over the most ordinary thing a coordinator does
// — "Local session was interrupted", or the "exit status -1" a killed
// process reports, which is not a status a person can read.
func (s *WSServer) NoteCloseRequested(id session.ID) {
	s.markCloseRequested(id)
}

// Expected-exit intent needs no per-ID tombstone. It goes on the receiver
// when close is requested and is consumed by the monitor, which holds the
// receiver even after removal. Without a monitor it dies with the receiver.
func (s *WSServer) markCloseRequested(id session.ID) {
	if rx := s.getRx(id); rx != nil {
		rx.closeRequested.Store(true)
	}
}

func (s *WSServer) canClaimCloseLocked(sess session.Session) bool {
	id := sess.ID()
	if _, closing := s.closing[id]; closing {
		return false
	}
	current, err := s.registry.Get(id)
	return err == nil && sess.Identity().SameIncarnation(id, current)
}

// claimClose reserves the end from admission until the closer returns. The
// caller must release it even if retirement is refused and the session lives.
func (s *WSServer) claimClose(sess session.Session) bool {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	return s.claimCloseLocked(sess)
}

func (s *WSServer) claimCloseLocked(sess session.Session) bool {
	if !s.canClaimCloseLocked(sess) {
		return false
	}
	s.closing[sess.ID()] = nil
	return true
}

func (s *WSServer) releaseClose(id session.ID) {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	delete(s.closing, id)
	if pending, ok := s.unanswered[id]; ok {
		current, err := s.registry.Get(id)
		if err != nil || !pending.identity.SameIncarnation(id, current) {
			delete(s.unanswered, id)
		}
	}
}

// openAdoption is what one open's dial answered, as the rollback needs it: the
// incarnation that was adopted, and whether the shell existed BEFORE this open.
//
// THE TWO ROLLBACKS ARE DIFFERENT ACTS (design §5.4, C16). A shell this open
// spawned is ended when nobody accepts the open — no registry entry and no
// pane can name it, so nothing else ever will. A shell this open TOOK BACK ran
// Since before the open began, the helper holds it, and ending it here would
// kill a process the reconnect exists to preserve: the rollback detaches the
// temporary attachment and leaves the shell where a later reconnect can find
// it again.
type openAdoption struct {
	identity  session.Identity
	takenBack bool
}

// trackUnanswered starts when the dial returns an adopted session, before
// the binding write or any renderer setup can hold up the open. takenBack is
// the opener's own answer: the session was re-attached, not spawned.
func (s *WSServer) trackUnanswered(sess session.Session, takenBack bool) {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	id := sess.ID()
	current, err := s.registry.Get(id)
	if err == nil && sess.Identity().SameIncarnation(id, current) {
		s.unanswered[id] = openAdoption{identity: sess.Identity(), takenBack: takenBack}
	}
}

// rollBackAdoption is the one undo an unaccepted open owns, and which verb it
// is depends on where the shell came from (see openAdoption).
func (s *WSServer) rollBackAdoption(sess session.Session, takenBack bool) {
	if sess == nil {
		return
	}
	if takenBack {
		// DETACH, NOT END: the shell was running before this open and stays
		// running for the next attempt. Reg.Close is the detach verb
		// (nocx-isjh4) and a helper-hosted channel answers it by letting go of
		// the subscriber, never by asking the helper to end the process.
		if err := s.registry.Close(sess.ID()); err != nil {
			s.log.Warn("detaching the shell a refused reconnect took back", "session_id", string(sess.ID()), "error", err)
		}
		return
	}
	if err := s.registry.EndSession(sess.ID()); err != nil {
		s.log.Warn("ending the session an unaccepted open made", "session_id", string(sess.ID()), "error", err)
	}
}

// enqueueOpenAnswer shares the admission fence with Stop. A successful
// enqueue and release of the open's ownership are one step, for both replies.
func (s *WSServer) enqueueOpenAnswer(sess session.Session, enqueue func() error) error {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	if s.stopped {
		return errOpenShuttingDown
	}
	if !s.canClaimCloseLocked(sess) {
		return context.Canceled
	}
	rx := s.rx[sess.ID()]
	softPending := rx != nil && rx.softReadoptPending.Load()
	if softPending {
		select {
		case <-sess.Done():
			return remoteBridgeLostBeforeAnswer()
		default:
		}
	}
	if s.openStep != nil {
		s.openStep("before-answer-enqueue")
	}
	if err := enqueue(); err != nil {
		return err
	}
	if softPending {
		rx.softReadoptPending.Store(false)
	}
	delete(s.unanswered, sess.ID())
	return nil
}

func (s *WSServer) stopSession(sess session.Session) {
	id := sess.ID()
	s.ringsMu.Lock()
	claimed := s.claimCloseLocked(sess)
	adoption, pending := s.unanswered[id]
	s.ringsMu.Unlock()
	if !claimed {
		return
	}
	defer s.releaseClose(id)
	s.closeLane(id)
	if pending && adoption.identity.SameIncarnation(id, sess) {
		// THE SHELL'S OWN HISTORY DECIDES THE VERB (design §5.4, C16): an
		// unaccepted shell this open spawned is ended, an unaccepted
		// RE-ATTACHMENT is only let go, because the process predates the open
		// and a later coordinator can still take it back.
		s.rollBackAdoption(sess, adoption.takenBack)
		// Stop already closes rings and releases files and git below. No
		// monitor was started for an unanswered open.
		s.removeRx(id)
		s.discardLateOpenRegistrations(id, sess)
		s.unwatchPane(id)
		return
	}
	_ = s.registry.Close(id)
}

// retireExitedSession takes the natural end only if neither another closer
// nor shutdown has claimed it. Retire under the fence, but finish outside it.
func (s *WSServer) retireExitedSession(rx *sessionRx, sess session.Session, detach bool) func() error {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	if s.stopped || rx.closeRequested.Load() || !s.canClaimCloseLocked(sess) {
		return nil
	}
	if detach {
		_, finish, _ := s.registry.PrepareDetachSession(sess.ID())
		return finish
	}
	_, finish, _ := s.registry.PrepareEndSession(sess.ID(), sess.Identity())
	return finish
}

// Responder is the outbound capability handed to control-plane handlers:
// every response is a non-blocking enqueue into the connection's outbound
// side. None of these methods may block — a handler that can block on the
// socket is the defect this whole package boundary exists to remove
// (nocx-o2le): the read loop must never wait behind a renderer.
//
// Critical control frames and refreshable notifications are different classes.
// TryResult and TryError (the other half of a promise) use reserved critical
// capacity the refreshable data plane cannot consume; critical overflow closes
// the connection rather than dropping a response. TryNotify is refreshable
// state: on a full queue it is dropped and the stall policy applies
// (mark stalled, reserve one
// control-overload notice, close as a last resort), which is safe because
// the renderer re-syncs from the next notification.
//
// The exceptions that keep a *wsConn rather than a Responder are exactly
// the ones that need the connection as an identity, not as a writer:
// handleHistoryRecord (capture tab id), handleTunnelOpen (owner-tunnel map
// key), handleOpen/handleAttach/setSubscriber (register the connection as
// the session's subscriber), and the infrastructure (readLoop, the
// handleControlFrame dispatcher, ringToConn, closeSession). None of them
// can write to the socket: Responder methods and rendererDeliver only enqueue
// through outbound.Conn.
type Responder interface {
	TryResult(id json.RawMessage, result json.RawMessage) error
	TryError(id json.RawMessage, rpcErr RPCError) error
	TryNotify(method string, params json.RawMessage) error
}

// RPCError is the payload of a JSON-RPC error response. Data is omitted from
// the wire when nil (parity with jsonrpcErrorObj's omitempty).
type RPCError struct {
	Code    int
	Message string
	Data    any
}

// wsConn wraps a connection's outbound side (outbound.Conn — the socket,
// the queue and the pump) together with the per-connection identity the
// capture registry scopes captures to. It implements Responder; there is no
// other write path. The raw *websocket.Conn lives in package outbound and
// never leaves it, so reaching past the queue is not expressible from this
// package, not merely discouraged.
//
// id is the per-connection (per-tab) identity: backend-assigned, monotonic,
// and never reused.
const maxSafeSessionOffset uint64 = 1<<53 - 1

func unsafeSessionOffset(field string, value uint64) string {
	if value > maxSafeSessionOffset {
		return fmt.Sprintf("%s exceeds the JSON-safe session byte-offset maximum %d", field, maxSafeSessionOffset)
	}
	return ""
}

type sessionOutputGapNotification struct {
	SessionID string `json:"sessionId"`
	Start     uint64 `json:"start"`
	End       uint64 `json:"end"`
	Reason    string `json:"reason"`
}

type wsConn struct {
	out            *outbound.Conn
	log            log.Logger
	id             uint64
	requestCancels *requestCancels
	// mutations maps a request id to the mutation record its one response
	// answers (ws_operation_outcome.go). The record itself lives on the
	// server; this is only the connection's half of "which response is this".
	mutations inFlightMutations
	// credit holds this connection's flow-control accounting (credit.go).
	// Nil in a hand-built wsConn that never dispatches; every method is
	// nil-safe.
	credit *creditWindow
	// methods is this connection's materialised control-handler set
	// (registration.go): method → submission + handler closure. The handlers
	// are constructed with THIS connection's Responder, so the set is
	// connection-scoped, built once on first control frame.
	methods map[string]controlMethod
	// rowReads bounds stored-row responses in flight on this connection — see
	// ADR-y45sp41c and row_read_slots.go. A slot is held until the response has
	// left the socket, not until its handler returned.
	rowReads *rowReadFlow
}

func newWSConn(s *WSServer, conn *websocket.Conn, id uint64) *wsConn {
	return &wsConn{
		out: outbound.New(outbound.NewWebSocket(conn, wsReadLimit), outbound.Config{
			Budget: s.outboundBudget,
			OnStall: func(stalled bool) {
				if stalled {
					s.log.Warn("connection outbound stalled", "conn", id)
				} else {
					s.log.Debug("connection outbound recovered", "conn", id)
				}
			},
		}),
		log:            s.log,
		id:             id,
		requestCancels: newRequestCancels(),
		// One accounting per connection: the window is the connection's, and
		// a reconnection is a new peer with a new set of credits.
		credit:   s.credit.forConnection(),
		rowReads: newRowReadFlow(RowReadSlots),
	}
}

// TryResult and TryError are the ONE response seam, so they are also where a
// request's credit ends: the moment the answer is enqueued the client may
// send the call that replaces it. The task goroutine also releases the
// permit when it returns, for a request withdrawn or failed without an
// answer; Release is idempotent, so the two owners cannot free one credit
// twice.
// TryResultSent is TryResult with a witness on the response leaving the
// socket. A stored-row read holds its slot until this witness runs (ADR-y45sp41c):
// enqueueing is not delivery, and the queue depth is exactly what overflowed.
func (w *wsConn) TryResultSent(id json.RawMessage, result json.RawMessage, sent func()) error {
	w.mutations.take(id).Answered(catalog.AnsweredResult)
	w.credit.releaseByID(id)
	return w.out.TryEnqueueResponseFrameSent(outbound.TextMessage, mustMarshal(newJSONRPCResult(id, result)), sent)
}

func (w *wsConn) TryResult(id json.RawMessage, result json.RawMessage) error {
	// THE ONE PLACE A MUTATION'S ANSWER IS LEARNED (ADR-8eej3e66 §4): every
	// handler answers through this Responder, and a result is the record
	// saying the work finished. The write is recorded even when the socket is
	// gone — the person may still ask what happened.
	w.mutations.take(id).Answered(catalog.AnsweredResult)
	// The answer ends this request's credit: the client may send one more.
	w.credit.releaseByID(id)
	return w.out.TryEnqueueResponse(mustMarshal(newJSONRPCResult(id, result)))
}

func (w *wsConn) TryError(id json.RawMessage, rpcErr RPCError) error {
	// A sealed-vault refusal is emitted before the operation touched
	// anything, which is what makes ADR-0032's unlock replay safe; every other
	// error still means the work finished, and nothing may replay it.
	kind := catalog.AnsweredError
	if sealedVaultReason(rpcErr) != "" {
		kind = catalog.AnsweredSealed
	}
	w.mutations.take(id).Answered(kind)
	w.credit.releaseByID(id)
	obj := &jsonrpcErrorObj{Code: rpcErr.Code, Message: rpcErr.Message}
	if rpcErr.Data != nil {
		obj.Data = rpcErr.Data
	}
	return w.out.TryEnqueueResponse(mustMarshal(jsonrpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   obj,
	}))
}

func notificationPayload(method string, params json.RawMessage) []byte {
	return mustMarshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (w *wsConn) TryNotify(method string, params json.RawMessage) error {
	return w.out.TryEnqueue(websocket.TextMessage, notificationPayload(method, params))
}

// EnqueueOrderedNotify puts a non-droppable control notification in the same
// FIFO as session data. The ring pump uses it at a stream discontinuity: a
// critical-priority frame could overtake earlier binary output, while a
// refreshable notification could be dropped and followed by later bytes.
func (w *wsConn) EnqueueOrderedNotify(ctx context.Context, method string, params json.RawMessage) error {
	return w.out.EnqueueOrdered(ctx, websocket.TextMessage, mustMarshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}))
}

// TryCriticalNotify delivers a non-refreshable broker request on reserved
// control capacity. If admission fails, the caller observes the real error.
func (w *wsConn) TryCriticalNotify(method string, params json.RawMessage) error {
	return w.out.TryEnqueueCriticalFrame(websocket.TextMessage, mustMarshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}))
}

// TryNotifySent is TryCriticalNotify with a witness on the frame leaving the
// queue. The background-row reconciliation uses it to send a snapshot one row
// at a time: the next frame is enqueued only when the previous one has been
// written, or dropped by a close, so a large snapshot cannot fill the reserved
// queue or overtake its own order.
func (w *wsConn) TryNotifySent(method string, params json.RawMessage, sent func()) error {
	return w.out.TryEnqueueResponseFrameSent(websocket.TextMessage,
		mustMarshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params}), sent)
}

// respond delivers a pre-built jsonrpcResponse through the Responder
// capability. It is the migration seam for handlers that build a response
// in a local variable before replying; the enqueue is non-blocking either
// way, and the wire shape is byte-identical to the old direct write.
func respond(r Responder, resp jsonrpcResponse) error {
	if resp.Error != nil {
		return r.TryError(resp.ID, RPCError{
			Code:    resp.Error.Code,
			Message: resp.Error.Message,
			Data:    resp.Error.Data,
		})
	}
	return r.TryResult(resp.ID, resp.Result)
}

const maxRecentlyExitedSessions = 256

// connState tracks sessions this connection is attached to (opened or
// reattached). On disconnect the entries are discarded — sessions and their
// rings survive (AD-9). It still gates data-frame/resize/close so a
// connection cannot touch a session it has not opened or reattached to.
// generation is the tab's command-submission counter: it is what makes
// "a superseding submission from that tab" a backend fact — the capture
// scope rides on it (the renderer's session-local command ids never cross
// the wire).
type connState struct {
	agentConversations map[string]map[string]struct{}
	mu                 sync.Mutex
	sessions           map[session.ID]session.Session
	// Oldest first. A natural exit stays here until eviction or this
	// connection registers another incarnation of the same ID.
	recentlyExited []sessionCloseReceipt
	generation     uint64
	// gone is set by this connection's own teardown before it cancels or
	// scans anything. From that moment no open may install it as a
	// subscriber: the scan that empties the slots and the install that fills
	// one take THIS lock, so a socket that went can never be left holding a
	// session it opened (nocx-oalo1.6.16).
	gone bool
}

// markGone records that this connection's teardown has begun. Read-and-held:
// nothing ever clears it, because a connection is one incarnation.
func (c *connState) markGone() {
	c.mu.Lock()
	c.gone = true
	c.mu.Unlock()
}

// installSubscriber installs wconn as rx's one subscriber unless this
// connection can no longer carry it, and reports whether it did.
//
// THE CHECK AND THE INSTALL ARE ONE STEP, and the step is the connection's own
// lock — the same one its teardown holds while it empties every slot this
// socket still held. Either the install happens first (and that scan then
// clears it, reporting the foreground interval's close), or the teardown
// happened first and this refuses. A check before the lock would leave the
// window the review of cruelty measured: the teardown walks the sessions,
// finds the slot empty, and the dead socket fills it afterwards.
func (c *connState) installSubscriber(rx *sessionRx, wconn *wsConn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gone {
		return false
	}
	rx.setSubscriber(wconn, c)
	return true
}

func newConnState() *connState {
	return &connState{sessions: make(map[session.ID]session.Session)}
}

// nextGeneration advances and returns the tab's submission counter.
func (c *connState) nextGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	return c.generation
}

func (c *connState) add(sess session.Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.addLocked(sess)
}

func (c *connState) addLocked(sess session.Session) {
	id := sess.ID()
	if index := slices.IndexFunc(c.recentlyExited, func(receipt sessionCloseReceipt) bool { return receipt.id == id }); index >= 0 {
		c.recentlyExited = slices.Delete(c.recentlyExited, index, index+1)
	}
	c.sessions[id] = sess
}

func (c *connState) remove(id session.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.sessions, id)
}

// retireIfSame removes sess from c only if c still holds that exact session
// incarnation. A helper re-adoption shares session.ID across incarnations, so
// a retiring predecessor's teardown must not evict its re-adopted successor.
// A natural exit records a close receipt in the same critical section.
func (c *connState) retireIfSame(sess session.Session, naturalExit bool) {
	if sess == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	id := sess.ID()
	if c.sessions[id] != sess {
		return
	}
	delete(c.sessions, id)
	if naturalExit {
		c.rememberCloseLocked(id, nil)
	}
}

// supersededByNewerIncarnation reports whether a different incarnation of
// sess.ID() has already been admitted into s.registry. Because openInto
// registers lifecycle lanes, integration status, connection membership and
// pane admissions only after opener.Open admits the newer incarnation into
// s.registry, checking this under the relevant map lock prevents a retiring
// predecessor's monitorExit from wiping state belonging to its re-adopted
// successor (nocx-oalo1.7.4).
func (s *WSServer) supersededByNewerIncarnation(sess session.Session) bool {
	if sess == nil || s.registry == nil {
		return false
	}
	current, err := s.registry.Get(sess.ID())
	return err == nil && !sess.Identity().SameIncarnation(sess.ID(), current)
}

func (c *connState) has(id session.ID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.sessions[id]
	return ok
}

// get returns the connection's session object for id, if the connection
// owns it — what a handler needs to derive backend-authoritative facts
// (the ledger environment) from the session.
func (c *connState) get(id session.ID) (session.Session, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.sessions[id]
	return s, ok
}

// Owns reports whether this connection has opened or reattached to the
// session — the exported form of has, added so connState satisfies
// filesystem.Caller and Registry.Acquire re-checks ownership on every
// files.* call (D15). One line of forwarding; the authorisation answer
// still comes from the one place that already owns it.
func (c *connState) Owns(id session.ID) bool { return c.has(id) }

// --- JSON-RPC types -------------------------------------------------------

// jsonrpcRequest is a JSON-RPC 2.0 request.
type jsonrpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	// Origin is who asked (ADR-8eej3e66 §2): one read method serves a
	// person's refresh and a background poll, so it travels with the call.
	// Absent, the backend treats it as person — the side on which an error
	// cannot silence somebody.
	Origin catalog.Origin `json:"origin,omitempty"`
	// Mutation is the identity a mutating call carries so its outcome can be
	// asked for after the caller stopped waiting (ADR-8eej3e66 §4). It is
	// envelope metadata, beside the id and the method: a fact about the
	// invocation, never a param, and no handler ever receives it.
	Mutation string `json:"mutation,omitempty"`
}

type jsonrpcResponse struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      json.RawMessage  `json:"id,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *jsonrpcErrorObj `json:"error,omitempty"`
}

type jsonrpcErrorObj struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func newJSONRPCError(id json.RawMessage, code int, msg string) jsonrpcResponse {
	return jsonrpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &jsonrpcErrorObj{Code: code, Message: msg},
	}
}

func newJSONRPCResult(id json.RawMessage, result json.RawMessage) jsonrpcResponse {
	return jsonrpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
}

// isJSONObject returns true if data, ignoring leading whitespace, starts with
// an opening brace ('{').
func isJSONObject(data []byte) bool {
	for _, b := range data {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '{':
			return true
		default:
			return false
		}
	}
	return false
}

// openParams is the payload of the "open" RPC method.
//
// There is deliberately no `enhanced` field (nocx-tr2n): whether a session
// tries to become integrated is the backend's decision, not the renderer's.
// See handleOpen.
type openParams struct {
	Cols   uint16 `json:"cols"`
	Rows   uint16 `json:"rows"`
	XPixel uint16 `json:"xpixel"`
	YPixel uint16 `json:"ypixel"`

	// SSH fields — when Kind="ssh", the session opens an SSH channel.
	// ProfileID identifies the SSH profile to connect to; the backend
	// resolves host, credentials and jump host from the profile store.
	// Passwords are never carried in the open params — they are late-bound
	// inside the SSH auth chain from the credential store.
	Kind      string `json:"kind,omitempty"`
	ProfileID string `json:"profileId,omitempty"`
	Restore   bool   `json:"restore,omitempty"`
	// Host opens a direct SSH connection without a saved profile, and is the
	// name the person CHOSE — a host name, an IP, or an ~/.ssh/config alias.
	// The one resolution of what that name means (its HostName, Port,
	// IdentityFile, IdentitiesOnly, RemoteCommand…) happens where the dial
	// target is built, so an alias must arrive as an alias and never as the
	// address an earlier question resolved it to (nocx-u0yy1). User
	// optionally overrides the resolved user.
	Host string `json:"host,omitempty"`
	User string `json:"user,omitempty"`
	// Port is the port the person chose for this destination — what Quick
	// Connect's `host:port` means. Absent leaves the port entirely to the
	// destination's own configuration (an alias's Port directive, or ssh's
	// 22), which is why it is a POINTER: "no port was named" and "port 0"
	// are different claims and only the first is legitimate (nocx-u0yy1).
	//
	// It is a float64 ON THE WIRE and not an int, because the contract's
	// `type: integer` names the mathematical value: `22.0` and `2.2e1` are
	// the port 22, exactly as the JSON Schema validator reads them. Decoding
	// into an int would refuse a payload the contract accepts, and the two
	// answers must agree. validateOpenRaw refuses a fraction before
	// portOrZero narrows the accepted value to the opener's own int.
	Port *float64 `json:"port,omitempty"`
	// Shell pins the far shell the launcher must target (nocx-pu4.1): a
	// user who knows their host runs zsh can say so, and where detection
	// is wrong they have an override. Empty means detect — the launcher
	// receives ShellAuto and the far login shell decides (nocx-6rj0).
	// Values: bash | zsh | unknown | auto; anything else is ignored with
	// a warn, never honoured (detection is the safe degrade for a
	// meaningless pin, and the launcher refuses unmapped kinds rather
	// than guessing if one slips past).
	Shell string `json:"shell,omitempty"`
	// Parent names the session this one is being opened FROM (nocx-9hu9d):
	// the tab the user was in when they asked for another one. Absent for a
	// root session, which is every session the product opens today.
	//
	// It is a CLAIM, not a fact: the renderer says where the open came from,
	// and the session registry decides whether that could be true (a live
	// session of this backend instance, at that epoch, whose own ancestry
	// does not reach the new session). A refused claim opens nothing.
	//
	// It carries provenance only. Nothing about this session's capabilities,
	// gates or lanes reads it — the parent gains no right over the child by
	// being named here (ADR-0020 §5).
	Parent *sessionWireRef `json:"parent,omitempty"`
	// Park names the local incarnation a hosted open is to cover in this pane.
	Park *sessionWireRef `json:"park,omitempty"`
	// TypedOptions is present (even when empty) for an interactive command
	// from the local composer, and absent for ordinary SSH opens.
	TypedOptions []string `json:"typedOptions,omitempty"`
	// PaneID names the PANE this session is the pipe of (nocx-isoph.2). It
	// is the durable identity — client-minted, UUIDv7, and UNTRUSTED like
	// every other id in the layout chain (design §7) — and it is what the
	// backend walks pane → tab → workspace to answer the ack's workspaceId
	// with. A pane and its session are two objects because D5 says so: the
	// process dies with the backend and the pane does not, so the session id
	// is minted here (AD-7) and the pane id can only come from the renderer.
	//
	// Absent means "this session is not attached to a recorded pane", which
	// is every open until the renderer starts minting them (nocx-isoph.4),
	// and the workspace is then the default. Present but naming no pane is
	// refused: the two are different facts.
	PaneID string `json:"paneId,omitempty"`
	// Cwd is the directory a LOCAL pane's program starts in (nocx-ouru5.1.4).
	// Empty is the ordinary case and means the registry's own fallback; the
	// one caller that sends it is the tab menu's Duplicate, copying the
	// directory the source pane's own verified report named.
	//
	// It is refused on an ssh open by the validator: a far login shell starts
	// where that host says, so accepting one here would be accepting a value
	// nothing acts on — and the helpers' spawn-ssh refuses it too, one hop
	// later and with a diagnostic nobody asked for.
	Cwd string `json:"cwd,omitempty"`
}

// sessionWireRef identifies one incarnation across open, attach and exit.
type sessionWireRef struct {
	SessionID    string `json:"sessionId"`
	InstanceID   string `json:"instanceId"`
	SessionEpoch uint64 `json:"sessionEpoch"`
}

// resizeParams is the payload of the "resize" RPC method.
type resizeParams struct {
	SessionID string `json:"sessionId"`
	Cols      uint16 `json:"cols"`
	Rows      uint16 `json:"rows"`
	XPixel    uint16 `json:"xpixel"`
	YPixel    uint16 `json:"ypixel"`
}

// closeParams is the payload of the "close" RPC method.
type closeParams struct {
	SessionID    string `json:"sessionId"`
	RestoreLocal bool   `json:"restoreLocal,omitempty"`
}

// attachParams is the payload of the "attach" RPC method: the AD-9 reconnect
// and the CLAIM of a session by a client that never opened it (nocx-oevq4,
// the nocx-server design D5).
//
// InstanceID and SessionEpoch are the identity the claim is written against,
// as sessions.live handed it over — the same three words the open ack and the
// parent edge use, because a session is named completely by (instance,
// sessionId, epoch) and nothing here mints a fourth way to say it.
//
// They are OPTIONAL, and that is a decision rather than a leniency. A session
// id is 128 random bits minted by this backend, so the only way an attach can
// name a live session at all is that this backend told the caller the id — in
// the open ack or in sessions.live — and both carry the identity beside it.
// Requiring it would therefore refuse nothing that could otherwise succeed;
// it would only turn a caller that named less than it had into a failure.
// What the check DOES buy is the refusal: a claim carrying an identity is
// judged against it, so a binding remembered across a coordinator restart is
// answered "that is a different backend" instead of "no such session", which
// is the distinction D5 exists for.
type attachParams struct {
	SessionID  string `json:"sessionId"`
	InstanceID string `json:"instanceId,omitempty"`
	// A POINTER, so "absent" and "zero" stay different facts. The epoch is
	// minted from 1, so an explicit 0 names no incarnation and is refused as
	// the nonsense it is — the same rule the open params apply to a claimed
	// parent edge. A plain uint64 would silently read that nonsense as "the
	// caller did not claim an incarnation".
	SessionEpoch *uint64 `json:"sessionEpoch,omitempty"`
	Offset       uint64  `json:"offset"`
	// Cols/Rows/XPixel/YPixel are the geometry the CLAIMING client measured,
	// in the same four words open and resize use — one shape for one concept
	// (AD-1). They ride the claim because the claim is the only moment a
	// client that has never held this session can report anything about it:
	// resize is refused until the session is in the connection's own state,
	// so there is no earlier seam to report at.
	//
	// A measurement, never an instruction. The backend decides what the
	// session runs at (nocx-eidfb.1) and what it decided is read off the
	// session; what this task adds is WHOSE measurement is taken — the
	// client that attached last, which is the one the shared channel follows
	// (nocx-eidfb.2).
	//
	// A client that has yet to lay out its pane can attach without a
	// measurement. The session then keeps its committed size.
	Cols   uint16 `json:"cols"`
	Rows   uint16 `json:"rows"`
	XPixel uint16 `json:"xpixel"`
	YPixel uint16 `json:"ypixel"`
}

// reportedSize is the claiming client's measurement as one value. One reader
// of the four loose fields, so nowhere else has to know they are four — the
// rule session.Config.clientSize already applies on the open side. Valid is
// false when the client reported nothing.
func (p attachParams) reportedSize() session.Size {
	return session.Size{Cols: p.Cols, Rows: p.Rows, XPixel: p.XPixel, YPixel: p.YPixel}
}

// claimedEpoch is the epoch the caller claimed, or 0 for "claimed none" — the
// form judgeClaim takes. One reader of the pointer, so nowhere else has to
// know it is one.
func (p attachParams) claimedEpoch() uint64 {
	if p.SessionEpoch == nil {
		return 0
	}
	return *p.SessionEpoch
}

// ackParams is the payload of the "ack" notification (AD-9 trimming).
type ackParams struct {
	SessionID string `json:"sessionId"`
	Offset    uint64 `json:"offset"`
}

// ── ingress limits ─────────────────────────────────────────────────────────

// wsReadLimit is the hard ceiling on a single WebSocket frame, set on the
// connection in handleSession. A frame above it is refused by the protocol
// layer before the read loop ever sees it: gorilla closes the connection
// with close code 1009 (message too big) and ReadMessage returns an error.
// That is the chosen failure mode — clean and per-connection; other
// connections and their sessions are untouched (AD-9). It is the
// last-resort bound behind the per-method params budget: 32 MiB exceeds the
// largest declared budget (24 MiB for encoded Postman archives) plus
// envelope overhead, so no legitimate frame can trip it.
const wsReadLimit = 32 << 20 // 32 MiB

// outboundBudgetBytes caps queued outbound bytes across all connections of
// one server. The per-connection queue (outbound.DefaultQueueDepth frames,
// up to ~2 MiB at the largest data frame) is the primary bound; this is the
// process-wide additional bound the design calls for. 32 MiB tolerates
// roughly a dozen busy connections before the shared budget itself
// trips the stall policy.
const outboundBudgetBytes = 32 << 20 // 32 MiB

// envelopeScanCap bounds how many bytes of a control frame the read loop
// scans looking for the JSON-RPC envelope. The envelope of a legitimate
// request is a few hundred bytes — the renderer serializes method before
// params (frontend/src/ipc/dispatcher.ts emits {jsonrpc, id, method,
// params}) — so a frame whose method does not appear within the cap is
// refused without ever scanning the rest of it.
const envelopeScanCap = 4 << 10 // 4 KiB

// Params budgets cap the TOTAL control frame — envelope plus params plus
// JSON overhead. The envelope is ~200 bytes, so the params allowance is
// effectively the budget. Sized against measured real payloads: a portable
// backup of 25 profiles plus settings plus 300 command-history rows travels
// as a 123 KB frame; a 20-host Tabby config as a 2.7 KB frame; a pasted
// private key as ~0.6 KB.
const (
	// budgetTiny covers vault.unlockResolved and connections.passwordResolved,
	// the only methods that run on the read loop itself: their frames must be
	// small so the loop can never be made to spend real work on them.
	budgetTiny = 1 << 10 // 1 KiB
	// budgetDefault covers every ordinary method. 64 KiB is ~100x the largest
	// ordinary frame measured (a pasted key).
	budgetDefault = 64 << 10 // 64 KiB
	// budgetDocument covers methods that legitimately carry a whole document:
	// an exported backup or a Tabby config. 8 MiB is ~68x the measured
	// realistic backup, comfortably absorbing a year of command history.
	budgetDocument = 8 << 20 // 8 MiB
	// budgetArchive covers base64-encoded Postman ZIPs, whose decoded bytes
	// are capped separately by apiimport.MaxDocumentBytes.
	budgetArchive = 24 << 20 // 24 MiB
)

// paramsBudgetForMethod returns the frame budget for a control-plane method.
// A frame above its method's budget is refused by handleControlFrame before
// any params decoding, so the read loop never touches the payload of an
// oversized frame.
func paramsBudgetForMethod(method string) int {
	switch method {
	case "vault.unlockResolved", "connections.passwordResolved":
		return budgetTiny
	case "session.sudoPasswordResolved":
		// Escaped JSON can take six bytes per password byte.
		return 2 * budgetTiny
	case "agent.runResolved":
		// A run resolution carries a command's output window — text
		// bounded by the renderer's maxRunOutputWindowChars clamp and this
		// wire budget, the document tier. The broker's own per-kind bound
		// matches.
		return budgetDocument
	case "backup.create", "backup.preview", "backup.restore", "backup.saveToFile",
		"profiles.tabbyPreview":
		return budgetDocument
	case "api.import.postman":
		// The archive route carries base64 ZIP bytes, so its encoded frame
		// needs more room than the decoded apiimport limit.
		return budgetArchive
	default:
		return budgetDefault
	}
}

// errEnvelopeNotObject reports a control frame whose first JSON token is
// not an object.
var errEnvelopeNotObject = errors.New("not a JSON object")

// errEnvelopeTooLarge reports a control frame whose envelope could not be
// decoded within the scan cap: the method did not appear in time, which is
// how a huge params value is refused without ever being materialised.
var errEnvelopeTooLarge = errors.New("envelope exceeds the scan cap")

var errEnvelopeDuplicateMember = errors.New("duplicate envelope member")

// decodeEnvelope extracts the JSON-RPC envelope — jsonrpc, id, method —
// from a control frame WITHOUT decoding the rest of it, using a stdlib
// json.Decoder capped at envelopeScanCap bytes (io.LimitReader). It walks
// the top-level members with Token(), decodes keys and values with standard
// JSON semantics (escapes, Unicode, control characters and literals all
// follow encoding/json), and stops the moment method is decoded: params and
// anything after it are never tokenized, which is what keeps a huge frame
// cheap for the read loop.
//
// The cap is load-bearing: Token() materialises each token it returns, but
// it can only read — and therefore allocate — as much input as the limited
// reader provides. A frame whose method does not appear within the cap
// exhausts the reader and is refused here, without ever materialising the
// value that follows (a 16 MiB params string before method costs a few KiB).
//
// Error contract, mirroring the old whole-frame json.Unmarshal:
//   - errEnvelopeNotObject (no JSON object) → -32600 Invalid Request
//   - errEnvelopeTooLarge (method not found within the cap) → -32600
//   - errEnvelopeDuplicateMember (an envelope member repeats) → -32600
//   - a cleanly-formed object with no method returns (req, nil) with an
//     empty Method, which the caller answers with -32600 — same as before
//   - any other failure (invalid escape, control character, mismatched
//     container, invalid literal, truncated frame) → -32700 Parse error
func decodeEnvelope(data []byte) (jsonrpcRequest, error) {
	var req jsonrpcRequest
	er := &envelopeReader{r: bytes.NewReader(data), cap: envelopeScanCap}
	dec := json.NewDecoder(er)

	tok, err := dec.Token()
	if err != nil {
		if !startsWithObject(data) {
			// No JSON object — parity with the old first-byte check.
			return req, errEnvelopeNotObject
		}
		return req, envelopeError(er, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return req, errEnvelopeNotObject
	}

	// Duplicate envelope members are refused so the budget gate and the
	// full decode cannot read the same frame differently.
	seen := make(map[string]bool, 4)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return req, envelopeError(er, err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return req, errors.New("non-string member name")
		}
		switch key {
		case "jsonrpc", "id", "method", "params":
			if seen[key] {
				return req, errEnvelopeDuplicateMember
			}
			seen[key] = true
		}

		switch key {
		case "method":
			var m string
			if err := dec.Decode(&m); err != nil {
				return req, envelopeError(er, err)
			}
			req.Method = m
			return req, nil // envelope complete — params is never tokenized
		case "jsonrpc":
			var v string
			if err := dec.Decode(&v); err != nil {
				return req, envelopeError(er, err)
			}
			req.JSONRPC = v
		case "id":
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return req, envelopeError(er, err)
			}
			// An explicit null id behaves exactly like an absent one (as
			// with the old whole-frame unmarshal): the response carries no
			// id field at all.
			if string(v) != "null" {
				req.ID = v
			}
		default:
			// Skip the value, decoding into a throwaway RawMessage. Bounded
			// by the cap: the decoder cannot read more than the limited
			// reader provides, so a huge value is never materialised.
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return req, envelopeError(er, err)
			}
		}
	}
	return req, nil
}

// envelopeReader serves at most cap bytes of a control frame to the
// json.Decoder, recording whether the cap was consumed. encoding/json's
// InputOffset does not reliably reflect a read truncated by a limit, so
// this wrapper is how decodeEnvelope distinguishes "method never appeared
// within the cap" (errEnvelopeTooLarge) from a syntax error inside it.
type envelopeReader struct {
	r   *bytes.Reader
	n   int
	cap int
	hit bool // the cap was consumed
}

func (er *envelopeReader) Read(p []byte) (int, error) {
	remaining := er.cap - er.n
	if remaining <= 0 {
		er.hit = true
		return 0, io.EOF
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	n, err := er.r.Read(p)
	er.n += n
	if n == remaining {
		// The whole budget went into one read: any later failure is cap
		// exhaustion, not a syntax error.
		er.hit = true
	}
	return n, err
}

// startsWithObject reports whether data's first non-whitespace byte within
// envelopeScanCap bytes is '{'. Parity with the old scanner's first-byte
// check: a frame that does not begin with an object is an invalid request,
// not a parse error. It never scans more than the cap, so a hostile
// whitespace frame cannot make the error path O(frame).
func startsWithObject(data []byte) bool {
	if len(data) > envelopeScanCap {
		data = data[:envelopeScanCap]
	}
	for _, b := range data {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return b == '{'
		}
	}
	return false
}

// envelopeError maps a tokenizer failure to the envelope error contract: a
// failure after the capped reader was exhausted means the method did not
// appear within envelopeScanCap bytes (-32600); anything else is a syntax
// error (-32700).
func envelopeError(er *envelopeReader, err error) error {
	if er.hit {
		return errEnvelopeTooLarge
	}
	return err
}

// --- HTTP handler ---------------------------------------------------------

func (s *WSServer) handleSession(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.log.Error("ws upgrade", "error", err)
		return
	}
	// The outbound constructor applies the ingress read limit and takes
	// ownership of the socket: from here the pump is the only writer and
	// out.Close() (below) is the only teardown. No other reference to the
	// raw *websocket.Conn outlives this function.
	// Derive a cancel context so that when handleSession returns,
	// ringToConn goroutines blocked in waitForData receive ctx.Done()
	// and exit. r.Context() is NOT reliably cancelled for hijacked
	// WebSocket connections.
	//
	// A caller that already has a trace for this exchange says so in the
	// query string (nocx-n14oo.11): the desktop app never sends one, but the
	// e2e harness mints one per Playwright test and passes it here as the
	// same W3C header the wire already understands elsewhere, so every
	// control frame this connection sends opens a child span of it — a
	// failing test can then grep the backend's own log for its own trace_id
	// instead of a backend log some other test happened to leave behind.
	// An absent or malformed value leaves ContinueTrace a no-op: every
	// request still opens its own trace, exactly as before this existed.
	ctx := log.ContinueTrace(r.Context(), r.URL.Query().Get("traceparent"))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	wconn := newWSConn(s, conn, s.nextConnID.Add(1))

	s.registerConn(wconn)
	defer s.unregisterConn(wconn)
	// The window's panels die with the window: a frame it asked for is a child
	// process, and a closed tab that leaves one running is a leak the user never
	// asked for (the panel is drawn in THIS window).
	defer s.closeServerPanelFrames(wconn.id, "")
	// Closing the outbound side closes the socket and stops the pump. It
	// also unblocks a pump write in flight, so teardown never waits on a
	// stuck renderer.
	defer wconn.out.Close()
	state := newConnState()
	defer s.closeAgentConversations(ctx, state)
	// Materialise the connection's control-handler set once, here, where the
	// connState exists: the handlers' build closures capture it (and the
	// connection's Responder), so every dispatch after this has its state.
	wconn.methods = connMethods(s.methods, wconn, state)
	readErr := make(chan error, 1)
	go s.readLoop(ctx, wconn, state, readErr)

	<-readErr //nolint:errcheck // the receive is the event; the channel's error is not this line's to inspect
	// THE TEARDOWN IS DECLARED BEFORE IT ACTS (nocx-oalo1.6.16): an open that
	// is still running may not install this socket as its session's subscriber
	// once its teardown has begun, and this flag under the state lock is what
	// the install reads. Set first, so the scan below and any install cannot
	// disagree about which came first.
	state.markGone()
	// A disconnected renderer cannot cancel through the socket, so wake every
	// cancellable read before the connection's handler state is discarded.
	wconn.requestCancels.cancelAll()

	// Clear this connection's subscriptions, preserving newer subscribers.
	// The running session keeps its last committed geometry so output produced
	// with no window attached wraps at the same width (nocx-9a1l5).
	state.mu.Lock()
	var detached []session.ID
	for sid := range state.sessions {
		if rx := s.getRx(sid); rx != nil {
			if rx.clearSubscriber(wconn) {
				detached = append(detached, sid)
			}
			rx.ring.wake()
		}
	}
	state.mu.Unlock()
	for _, sid := range detached {
		s.resetScreenVisibility(s.lifetimeCtx, sid)
	}
	// A pane's state notification has no reader once its window is gone.
	s.unbindPanesFor(wconn)
}

func (s *WSServer) closeAgentConversations(parent context.Context, state *connState) {
	ctx := context.WithoutCancel(parent)
	type closingTarget struct {
		closer interface {
			CloseConversation(context.Context, string) error
		}
		id string
	}
	state.mu.Lock()
	var targets []closingTarget
	for harnessID, conversations := range state.agentConversations {
		closer, ok := s.harnessByID(harnessID).(interface {
			CloseConversation(context.Context, string) error
		})
		if !ok {
			continue
		}
		for id := range conversations {
			targets = append(targets, closingTarget{closer: closer, id: id})
		}
	}
	state.mu.Unlock()
	for _, target := range targets {
		s.closeAgentConversation(ctx, target.closer, target.id)
	}
}

func (s *WSServer) closeAgentConversation(ctx context.Context, closer interface {
	CloseConversation(context.Context, string) error
}, id string,
) {
	opScope := catalog.BeginInternal(ctx, catalog.OpInternalAgentRun)
	defer opScope.Complete()
	ctx = catalog.WithScope(ctx, opScope)
	if err := closer.CloseConversation(ctx, id); err != nil {
		log.From(log.WithLogger(ctx, s.log)).Warn("closing the assistant conversation failed", "conversation", id, "error", err)
	}
}

// detachSession drops only the named connection's attachment. It does not
// close the registry session, ring, resize lane, or durable bindings.
func (s *WSServer) detachSession(sid session.ID, wconn *wsConn, state *connState) {
	rx := s.getRx(sid)
	if rx == nil {
		state.remove(sid)
		return
	}
	if rx.clearSubscriber(wconn) {
		s.revokeSudoAttachment(sid, wconn)
		s.resetScreenVisibility(s.lifetimeCtx, sid)
	}
	rx.ring.wake()
	state.remove(sid)
}

func (s *WSServer) readLoop(ctx context.Context, wconn *wsConn, state *connState, readErr chan<- error) {
	defer func() { readErr <- nil }()

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		if err := wconn.out.SetReadDeadline(time.Now().Add(s.heartbeatReadWindow)); err != nil {
			return
		}
		msgType, data, err := wconn.out.ReadMessage()
		if err != nil {
			return
		}

		if err := wconn.out.SetReadDeadline(time.Now().Add(s.heartbeatReadWindow)); err != nil {
			return
		}
		switch msgType {
		case websocket.TextMessage:
			if !s.handleControlFrame(ctx, wconn, state, data) {
				// A protocol violation: the peer has been told (the log and
				// the record) and the connection ends here. The deferred
				// out.Close in handleSession closes the socket.
				return
			}
		case websocket.BinaryMessage:
			s.handleDataFrame(ctx, state, data)
		}
	}
}

// handleControlFrame dispatches one control frame. It returns false when the
// connection must end: the one case is a peer sending an ordinary request
// beyond the credit window it was advertised (ADR-8eej3e66 §7).
func (s *WSServer) handleControlFrame(ctx context.Context, wconn *wsConn, state *connState, data []byte) bool {
	// Envelope-only decode through a capped stdlib tokenizer: the read loop
	// learns jsonrpc, id and method and stops there. The tokenizer reads at
	// most envelopeScanCap bytes (io.LimitReader), so a frame's size cannot
	// make this step expensive — a huge params value before method is never
	// materialised, it just exhausts the cap and is refused.
	req, err := decodeEnvelope(data)
	if err != nil {
		// Transport-wide rule: any control frame may carry a secret, so
		// none are logged verbatim. Log size and category only.
		switch {
		case errors.Is(err, errEnvelopeNotObject),
			errors.Is(err, errEnvelopeTooLarge),
			errors.Is(err, errEnvelopeDuplicateMember):
			s.log.Warn("jsonrpc invalid request", "len", len(data), "category", err.Error())
			resp := newJSONRPCError(json.RawMessage("null"), -32600, "Invalid Request")
			_ = respond(wconn, resp)
		default:
			s.log.Warn("jsonrpc parse error", "len", len(data), "category", "syntax_error")
			resp := newJSONRPCError(json.RawMessage("null"), -32700, "Parse error")
			_ = respond(wconn, resp)
		}
		return true
	}

	if req.JSONRPC != "2.0" || req.Method == "" {
		resp := newJSONRPCError(req.ID, -32600, "Invalid Request")
		_ = respond(wconn, resp)
		return true
	}

	// Per-method params budget: an oversized frame is refused by length
	// BEFORE any full decode, so the read loop never spends time on it —
	// the connection survives and reads the next frame immediately.
	budgetedMethod := req.Method
	if budgetedMethod == "session.sudoPasswordResolved" {
		defer func() {
			clear(data)
			clear(req.Params)
		}()
	}
	if budget := paramsBudgetForMethod(budgetedMethod); len(data) > budget {
		s.log.Warn("jsonrpc params over budget", "method", req.Method, "len", len(data))
		resp := newJSONRPCError(req.ID, -32602, fmt.Sprintf(
			"params exceed the size budget for method %s (%d bytes)", req.Method, budget,
		))
		_ = respond(wconn, resp)
		return true
	}

	// The frame is within budget: decode it fully. This validates
	// everything the envelope pass deliberately skipped — escapes, control
	// characters, container matching, literals, and any bytes after params.
	if err := json.Unmarshal(data, &req); err != nil {
		s.log.Warn("jsonrpc parse error", "len", len(data), "category", "syntax_error")
		resp := newJSONRPCError(json.RawMessage("null"), -32700, "Parse error")
		_ = respond(wconn, resp)
		return true
	}
	// An explicit null id behaves exactly like an absent one: the response
	// carries no id field (parity with the envelope pass and the old
	// whole-frame unmarshal).
	if string(req.ID) == "null" {
		req.ID = nil
	}

	// The envelope pass and the full decode must agree on the method.
	// encoding/json resolves a repeated top-level member to its LAST
	// occurrence, so without this check a frame could take one method's
	// budget (say the 8 MiB document tier of backup.preview) and dispatch as
	// another (say the 1 KiB resolver tier of vault.unlockResolved).
	if req.Method != budgetedMethod {
		s.log.Warn("jsonrpc invalid request", "len", len(data), "category", "method_mismatch")
		resp := newJSONRPCError(req.ID, -32600, "Invalid Request")
		_ = respond(wconn, resp)
		return true
	}

	// Dispatch through the registration set: the method's submission decides
	// how the work runs (immediate on the read loop, on a worker under the
	// lane, or refused) — there is no branch on method names here, and no
	// switch. The per-connection handler set is materialised once per
	// connection in handleSession.
	m, ok := s.connMethodsFor(wconn)[req.Method]
	if !ok {
		resp := newJSONRPCError(req.ID, -32601, "Method not found")
		_ = respond(wconn, resp)
		return true
	}
	runtimeKeys := []string(nil)
	if m.key != nil {
		var refusal *RPCError
		runtimeKeys, refusal = m.key(req.Params)
		if refusal != nil {
			_ = wconn.TryError(req.ID, *refusal)
			return true
		}
	}
	// THE CHAIN STARTS HERE (nocx-d6gn4.8.1): the frame names itself in the
	// context, so every log line the handler and everything it calls
	// produces says which request it came from — without a single one of
	// them being passed the method or the id. A handler that goes on to
	// drive an EXCHANGE (an agent run) adds the trace beside it.
	tag := requestTag(wconn, req)
	// THE SERVER'S SINK, on every frame (nocx-3an1s.1.8). log.From(ctx) used to
	// fall back to the process root; binding this server's logger here means a
	// stage or pending line written by anything below a request lands in the
	// log of the server that owns the request — including an embedded server
	// in a test, which otherwise writes to a sink its test cannot read.
	ctx = log.WithLogger(ctx, s.log)
	ctx = log.WithRequestID(ctx, tag)
	// AND THE FRAME IS A SPAN (nocx-4l2a5.3). The request id above is the
	// transport's own token and joins nothing outside this process; the span
	// is the W3C identity, so a frame that goes on to reach the tool endpoint,
	// a helper or a session carries one exchange all the way down. A handler
	// that drives a RUN opens its own trace over this, because a run outlives
	// the frame that started it.
	ctx, _ = log.StartSpan(ctx)
	// THE RECORD AND THE HOLDER (nocx-3an1s.1.8). One binding per frame, at
	// the one point every frame passes: the record app.diagnostics reads, the
	// wire tag a holder is named by, and the sink an in-handler refusal is
	// reported to. No layer below is handed any of the three.
	ctx = diagnostics.WithRequestTag(ctx, tag)
	ctx = diagnostics.WithRecorder(ctx, s.diagnostics)
	ctx = control.WithHolder(ctx, control.Holder{
		Method: req.Method, Request: tag, Trace: log.SpanFrom(ctx).TraceID,
	})
	disposition := "request"
	if req.ID == nil {
		disposition = "notification"
	}
	ctx = control.WithRefusalReporter(ctx, func(rctx context.Context, rej control.Rejection) {
		s.noteRefusal(rctx, tag, req.Method, disposition, rej)
	})
	// One line every dispatched frame produces (nocx-n14oo.11): most control
	// handlers never log at all when they succeed, so without this a
	// connection's trace could go unrepresented in the backend log entirely
	// even though every frame on it opened a span. This is what a failing
	// e2e test's printed block actually finds by trace_id.
	log.From(ctx).Debug("jsonrpc dispatch", "method", req.Method)
	// THE CREDIT WINDOW (ADR-8eej3e66 §7). A request beyond what the
	// connection was advertised is a protocol violation, not a capacity
	// answer: the client was TOLD what it may have outstanding, so a peer
	// that sends more is logged, recorded and disconnected. Notifications
	// have no answer and therefore take no credit; rescue methods and the
	// reserved unlock never count against the window (credit.go).
	var credit *creditPermit
	if req.ID != nil {
		var over *creditOverrun
		credit, over = wconn.credit.admit(req.Method, req.ID)
		if over != nil {
			s.noteCreditOverrun(ctx, wconn, req.Method, over)
			return false
		}
	}
	ctx = withConnectionContext(ctx, ctx)
	requestCtx := ctx
	cancelRequest := func() {}
	var cancelEntry *requestCancel
	if req.ID != nil && requestMethodCancellable(req.Method) {
		requestCtx, cancelRequest = context.WithCancel(ctx)
		var err error
		cancelEntry, err = wconn.requestCancels.register(req.ID, cancelRequest)
		if err != nil {
			// A duplicate id cannot be tracked twice. The request still runs
			// (ids are the renderer's to keep unique; refusing here would
			// change what a client that reuses one can do), but this
			// invocation is not the one a withdrawal for that id names.
			cancelEntry = nil
		}
	}
	// THE INVOCATION GETS A SCOPE (ADR-8eej3e66 §4). It carries the
	// declaration's deadlines and the request's cancellation, and it owns the
	// one settlement record. Stage 2 recorded and logged it; here the
	// settlement also decides the retained answer for a mutation, which is
	// what a caller can ask for after it stopped waiting.
	//
	// A MUTATION'S IDENTITY IS REGISTERED BEFORE IT CAN RUN (ADR-8eej3e66
	// §4). A second invocation of an identity whose work already ran — or is
	// still running — is refused here, before admission, so no replay can
	// reach a handler however the renderer behaves.
	mutation, mutationRefusal := s.beginMutation(req, m.op)
	if mutationRefusal != nil {
		// This invocation ends before a task exists, so nothing else will
		// drop the cancellation registration made above. The replay refusal
		// used to leave it in the connection's map for the connection's life
		// (nocx-3an1s.2.17, the same early end as a skipped queued task).
		if cancelEntry != nil {
			wconn.requestCancels.drop(req.ID, cancelEntry)
		}
		cancelRequest()
		_ = wconn.TryError(req.ID, *mutationRefusal)
		return true
	}
	scope := catalog.Begin(requestCtx, m.op, catalog.Invocation{Origin: invocationOrigin(req)})
	requestCtx = catalog.WithScope(requestCtx, scope)
	if mutation != nil {
		wconn.mutations.add(req.ID, mutation)
	}
	// THE RESOURCES THIS INVOCATION ORDERS ON (ADR-8eej3e66 section 5).
	// The declaration names the keys it can — store:content, a named
	// collection — and the validator above named the ones only the params
	// know: which session, which collection. An operation's own admission
	// takes the keys belonging to its domain and waits for them under the
	// declared turn; a method whose keys belong to no migrated domain is
	// unaffected, because no admission there reads them.
	orderKeys := orderKeysFor(scope.Declaration(), runtimeKeys)
	requestCtx = control.WithOrder(requestCtx, control.OrderRequest{
		Keys: orderKeys,
		Turn: scope.Declaration().Turn.Duration(),
	})
	// The per-key FIFO receives the first runtime key when the method carries
	// one (session-ops, files-binding-ops), and otherwise the first static
	// declaration key (such as collection:workspace-layout for layout-ops).
	key := ""
	if len(runtimeKeys) > 0 {
		key = runtimeKeys[0]
	} else if len(orderKeys) > 0 {
		key = orderKeys[0]
	}
	// ONE FINISHER FOR BOTH ENDS OF A TASK (nocx-3an1s.2.17). A task that
	// ran calls it from Run's defer; a task the start gate refused calls it
	// itself, because Run never runs and everything Run's defers would have
	// released — the request's cancellation entry, its credit, its mutation
	// mapping, its inflight registration (that one lives in the submission
	// wrapper) — would otherwise stay behind. A withdrawn queued call used to
	// leave its entry in requestCancels for the life of the connection.
	var finishOnce sync.Once
	finishInvocation := func() {
		finishOnce.Do(func() {
			if cancelEntry != nil {
				wconn.requestCancels.drop(req.ID, cancelEntry)
			}
			// The task is the second owner of this credit: a request withdrawn
			// or failed without an answer would otherwise hold its window slot
			// until the connection ended. Release is idempotent, so the
			// response path may already have freed it.
			credit.Release()
			// THE INVOCATION'S OWN END, and what it means for the mutation
			// record. The chosen outcome is the CAUSE, not whichever settle
			// won the race: a withdrawn request records "cancelled" even when
			// the handler happened to return first.
			outcome := catalog.OutcomeCompleted
			if requestCtx.Err() != nil {
				outcome = catalog.OutcomeCancelled
			}
			scope.Settle(outcome)
			settled, _ := scope.Outcome()
			// A handler that returned without answering leaves the record to
			// be settled here, and its request entry must not outlive it.
			wconn.mutations.take(req.ID)
			mutation.Settled(settled)
			cancelRequest()
		})
	}
	task := control.Task{Key: key, Run: func(pctx context.Context) {
		defer finishInvocation()
		m.handle(pctx, req)
	}}
	// A QUEUED TASK THAT NEVER STARTS ANSWERS "DID NOT START" — and it is
	// answered AT ITS TURN, not when the queue gets round to it.
	//
	// The record's turn is "a finite deadline on waiting for resources and
	// capacity" (ADR-8eej3e66 §3). Two of the waits are time-bounded by the
	// admission itself (a waiting semaphore, a resource FIFO). A submission
	// that ORDERS work — the lifecycle FIFO, one session's operations, one
	// binding's — has no deadline of its own: it holds a task behind its
	// predecessor, and a predecessor that never returns would hold it for
	// ever. The memory is bounded by what a producer sends; the WAIT was not
	// bounded by anything, and the caller was never answered.
	//
	// So the turn is armed here, once, and settled by whichever of the two
	// arrives first: the task starting, or the turn running out. Running and
	// answering are mutually exclusive (one mutex), so a task that starts in
	// the turn's own instant is a completion and never a second answer.
	//
	// NOT FOR THE INGRESS-CRITICAL SET. Those methods are answered inline on
	// the read loop: they never queue, so their one-millisecond turns are a
	// formality, and expiring them here under load would refuse an unlock
	// resolution for arithmetic. The check exists to end a QUEUE wait, and
	// only work that queues has one.
	var turn struct {
		mu       sync.Mutex
		running  bool
		answered bool
	}
	claimRun := func() bool {
		turn.mu.Lock()
		defer turn.mu.Unlock()
		if turn.answered {
			return false
		}
		turn.running = true
		return true
	}
	claimExpiry := func() bool {
		turn.mu.Lock()
		defer turn.mu.Unlock()
		if turn.running || turn.answered {
			return false
		}
		turn.answered = true
		return true
	}
	expireTurn := func() {
		if !claimExpiry() {
			return
		}
		mutation.NotStarted()
		scope.Settle(catalog.OutcomeNotStarted)
		if req.ID != nil {
			answerOperationExpiry(wconn, req, catalog.ExpiredNotStarted, "")
		}
	}
	var turnTimer *time.Timer
	if !ingressCritical(req.Method) {
		if wait := time.Until(scope.TurnDeadline()); wait > 0 {
			turnTimer = time.AfterFunc(wait, expireTurn)
		} else {
			// The turn was already spent before the frame was even
			// dispatched: nothing may start.
			expireTurn()
		}
	}
	start := func() bool {
		if cancelEntry != nil && !cancelEntry.begin() {
			mutation.NotStarted()
			scope.Settle(catalog.OutcomeNotStarted)
			finishInvocation()
			return false
		}
		if turnTimer != nil {
			turnTimer.Stop()
		}
		if !claimRun() {
			// The turn answered first: this task must not run.
			finishInvocation()
			return false
		}
		if !ingressCritical(req.Method) && !time.Now().Before(scope.TurnDeadline()) {
			mutation.NotStarted()
			scope.Settle(catalog.OutcomeNotStarted)
			if req.ID != nil {
				answerOperationExpiry(wconn, req, catalog.ExpiredNotStarted, "")
			}
			finishInvocation()
			return false
		}
		return true
	}
	task.Start = start
	if cancelEntry != nil {
		requestCtx = withRequestCancel(requestCtx, cancelEntry)
	}
	rej := m.submission.TrySubmit(requestCtx, task)
	if rej == nil {
		return true
	}
	if turnTimer != nil {
		turnTimer.Stop()
		turn.mu.Lock()
		turn.answered = true // the refusal below is the answer; nothing may add one
		turn.mu.Unlock()
	}
	if rej.Kind == control.RejectionWaitExceeded {
		scope.Settle(catalog.OutcomeNotStarted)
		mutation.Settled(catalog.OutcomeNotStarted)
	} else {
		scope.Refuse()
		mutation.Settled(catalog.OutcomeRefused)
	}
	wconn.mutations.take(req.ID)
	cancelRequest()
	if cancelEntry != nil {
		wconn.requestCancels.drop(req.ID, cancelEntry)
	}
	// NOT ADMITTED. A submission refuses only for a reason that is not
	// capacity: it is shutting down (ADR-8eej3e66 §7 removed the rest). A
	// request is answered with the declaration's own answer; a notification
	// has no response to carry it, so the server records it and moves on —
	// the same line and record either way, which is what closes "a refusal
	// the owner saw on screen and could not find in 300 MB of log".
	if req.ID != nil {
		answerSubmissionRejection(requestCtx, wconn, req, rej)
		return true
	}
	control.ReportRefusal(requestCtx, *rej)
	return true
}

// invocationOrigin reads the caller's declared origin. Only the catalogue's
// three values are accepted; anything else — including a missing field — is
// person, because the wrong answer for a background poll is a quieter one
// and the wrong answer for a person is an error nobody sees.
func invocationOrigin(req jsonrpcRequest) catalog.Origin {
	switch req.Origin {
	case catalog.OriginBackground, catalog.OriginSystem:
		return req.Origin
	default:
		return catalog.OriginPerson
	}
}

// beginInternal starts an internal operation's scope. It is the one place a
// backend-initiated operation takes the catalogue's handle, so the declaration
// is live and the expiry log names the operation. Stage 2 records; it does not
// cancel the work.
func (s *WSServer) beginInternal(ctx context.Context, op catalog.Method) *catalog.Scope {
	return catalog.BeginInternal(log.WithLogger(ctx, s.log), op)
}

// connMethodsFor returns the connection's materialised handler set. It is
// built once in handleSession, where the connState exists (the handlers'
// build closures capture it), so a real connection always has its set before
// its read loop starts. Hand-build wsConns in tests that never dispatch have
// a nil map; dispatch on one is a test bug, not a supported path.
func (s *WSServer) connMethodsFor(wconn *wsConn) map[string]controlMethod {
	if wconn.methods == nil {
		wconn.methods = connMethods(s.methods, wconn, nil)
	}
	return wconn.methods
}

// --- control-plane handlers -----------------------------------------------

// integrationModeForAck reports the mode the session opened with, for the
// open ack (ADR-727g63tr decision 1). The open path stamps the HOST's recorded
// mode on the ConnectConfig by the fingerprint its dial observed, so this reads
// that one value; a local session, and a remote one whose open path never
// reached a dial (a refusal answered before the probe), has none and says auto,
// which is "not yet answered" (ADR-0033).
//
// An unrecognised value also answers auto rather than reaching the wire: the
// open schema's enum is the closed set, and malformed profile data must not be
// able to violate it over the real socket.
func integrationModeForAck(remote *ssh.ConnectConfig) string {
	if remote == nil || remote.IntegrationMode == "" {
		return string(hostmode.Auto)
	}
	if mode, ok := hostmode.Parse(remote.IntegrationMode); ok {
		return string(mode)
	}
	if remote.IntegrationMode == string(hostmode.Auto) {
		return remote.IntegrationMode
	}
	return string(hostmode.Auto)
}

// replayStoredForwards opens the profile's stored forwards at connect time
// (spec §8, D5; nocx-wzc4.5): the ports a user always forwards to a host
// are configured once and are simply there when the connection comes up.
// It runs on its own goroutine after the open ack — never before — so a
// slow connector acquire cannot delay the ack.
//
// Every result with a tunnel record is registered in the transport ledger
// WITHOUT a pane owner (spec §7.3): stored forwards are connection-owned
// and must survive pane close. A row that failed to start is still
// registered so tunnel.list shows it — the panel must not contradict a
// forward the backend knows failed (AGENTS.md: a soft degrade must be
// visible in the product, not only in a log). One row's failure never
// stops another's; that contract lives in connectfwd.Replay, and this
// loop never flattens a row's outcome into a generic failure.
func (s *WSServer) replayStoredForwards(profileID, host string, cfg *ssh.ConnectConfig) {
	if profileID == "" || cfg == nil || s.tunnelConnector == nil || s.profiles == nil {
		return
	}
	profs, err := s.profiles.LoadProfiles()
	if err != nil {
		s.log.Warn("stored forwards not replayed: profile store read failed", "profileId", profileID, "error", err)
		return
	}
	var forwards []profile.ForwardSpec
	for i := range profs {
		if profs[i].ID == profileID && profs[i].Options.Forwards != nil {
			forwards = *profs[i].Options.Forwards
			break
		}
	}
	if len(forwards) == 0 {
		return
	}
	// Background is deliberate — connection-owned rows, not request work:
	// the forwards a user configured on a profile must come up even if this
	// WebSocket dies mid-replay (spec §7.3: closing the tab leaves them
	// running). Owner: the stored-forward rows (connection-owned, tracked in
	// the tunnel ledger). Closing event: connectfwd.Replay returning after
	// every row was started or refused — the tunnels it starts outlive this
	// goroutine and end at server shutdown or their own stop.
	// The forward's connection is the profile's own: the WHOLE resolved
	// config — credentials, jump route, authorized endpoints — rides one
	// option that copies it into the connector's ConnectConfig, so the
	// forward is authorized and pool-keyed exactly like a tab (AD-4).
	opts := []ssh.ConnectOption{func(dst *ssh.ConnectConfig) { *dst = *cfg }}
	replayCtx := context.Background()
	replayScope := s.beginInternal(replayCtx, catalog.OpInternalConnectfwdReplay)
	results := connectfwd.Replay(replayCtx, profileID, forwards, host, s.tunnelConnector, opts)
	replayScope.Complete()
	for _, r := range results {
		if r.Tunnel == nil {
			// tunnel.New rejected the spec — no record exists to register.
			// The row's own failure is logged; there is nothing the panel
			// could show for a row that was never a tunnel.
			if r.Err != nil {
				s.log.Warn("stored forward rejected", "profileId", profileID, "index", r.Index, "error", r.Err)
			}
			continue
		}
		s.trackTunnelConnectionOwned(r.Tunnel)
		if r.Err != nil {
			s.log.Warn("stored forward failed to start", "profileId", profileID, "index", r.Index, "tunnelId", r.Tunnel.ID, "error", r.Err)
		}
	}
}

// trackTunnelConnectionOwned registers a tunnel in the ledger WITHOUT a tab
// owner (spec §7.3): a stored forward is the connection's, not the opening
// tab's, so closing the tab must not stop it. It stays stoppable through
// tunnel.stop and visible in tunnel.list for the life of the connection —
// the ledger is read by the method that writes it, whatever the connection's
// helper axis says (ALX-1852).
func (s *WSServer) trackTunnelConnectionOwned(t *tunnel.Tunnel) {
	s.tunnelMu.Lock()
	s.tunnels[t.ID] = t
	s.tunnelMu.Unlock()
}

// handleDataFrame routes an inbound binary frame to the correct session.
func (s *WSServer) handleDataFrame(ctx context.Context, state *connState, data []byte) {
	frame, err := DecodeFrame(data)
	if err != nil {
		s.log.Warn("bad data frame", "error", err, "len", len(data))
		return
	}

	switch frame.MsgType {
	case MsgTypeData:
		sid := session.IDFromBytes(frame.SessionID)
		if !state.has(sid) {
			s.log.Warn("data frame for unknown session", "session_id", string(sid))
			return
		}
		sess, err := s.registry.Get(sid)
		if err != nil {
			s.log.Warn("data frame for unknown session", "session_id", string(sid))
			return
		}
		// Enqueue the payload without blocking the readLoop. A dead SSH
		// channel (a NAT or firewall dropping silently, no RST) makes
		// ch.Write block forever, and the readLoop is the one goroutine
		// feeding EVERY session on this connection — so one dead tab
		// froze all of them (nocx-o2le). EnqueueWrite puts the frame on
		// a bounded per-session queue and returns immediately; the
		// readLoop is the sole sender OF USER INPUT, which is what keeps
		// the queue in the order the user typed. (session.signal's
		// protected-group mechanism enqueues one byte here too and is
		// deliberately unordered against this — see EnqueueWrite.)
		//
		// A full queue means the channel has stopped accepting bytes.
		// The frame is dropped — and the tab is TOLD, because input
		// that silently disappears is indistinguishable from a terminal
		// that ignores you.
		// The data plane's arrival log. Debug, so it costs nothing until
		// somebody asks — and somebody does: "were the keystrokes sent at
		// all, or did the renderer swallow them?" is the first question of
		// every input-routing defect, and without this it can only be
		// guessed at from the far side of the socket.
		//
		// This is the one plane carrying exactly what the user typed, so it
		// carries their passwords: every password for a host nocx holds no
		// credentials for is typed into a running ssh and arrives here as an
		// ordinary frame. log.Sensitive is what decides whether the bytes
		// reach a file — shown in a development build, redacted to a length
		// in a shipped one — and that decision is the logger's, not this
		// call site's, precisely so no call site can get it wrong.
		s.log.Debug("data frame",
			"session_id", string(sid),
			"bytes", len(frame.Payload),
			"payload", log.Sensitive(frame.Payload))
		if !s.enqueueSessionData(ctx, sess, frame.Payload) {
			s.log.Warn("session write queue full or closed, dropping frame",
				"session_id", string(sid))
			s.notifyInputStalled(sid)
		} else if rx := s.getRx(sid); rx != nil {
			rx.inputStalled.Store(false)
		}
	case MsgTypeMetadata:
		s.log.Info("metadata frame received (reserved for Phase-2 — dropped)")
	default:
		s.log.Warn("unknown msg-type in data frame", "msgType", frame.MsgType)
	}
}

// enqueueSessionData uses the existing writer verdict to keep raw input
// in the prompt fence until the queued write has actually settled.
func (s *WSServer) enqueueSessionData(ctx context.Context, sess session.Session, payload []byte) bool {
	settle := s.beginSessionInput(sess.ID())
	if settle == nil {
		return sess.EnqueueWrite(payload)
	}
	queued := sess.EnqueueInputIf(payload, nil, func(written bool, err error) {
		settle(true) // a short write may have consumed part of this frame
		if err != nil {
			log.From(ctx).Warn("session input write failed; keystrokes did not reach the terminal",
				"error", err, "bytes", len(payload))
		} else if !written {
			log.From(ctx).Debug("session input short write", "bytes", len(payload))
		}
	})
	if !queued {
		settle(false)
	}
	return queued
}

// --- session / ring plumbing ----------------------------------------------

// pumpToRing admits and starts the connection-independent output consumers.
// Admission is synchronous; the recorder and session read pump run independently.
// Background context preserves AD-9, and ring.write retains AD-10 backpressure.
func (s *WSServer) pumpToRing(ctx context.Context, sess session.Session, ring *outputRing) {
	// The recorder is started HERE, beside the read pump and for the same
	// reason: this call is per session and connection-independent, so "the
	// recording does not stop when the window closes" is a property of the
	// placement rather than a promise (nocx-22k1c.1). It is the consumer that
	// keeps ring.write from blocking with nobody attached, so it has to exist
	// before the first byte, not after the first attach. It ends itself when
	// the ring closes, and Stop joins it through sessionRecorders: admission
	// shares the stopped fence under ringsMu, so no recorder starts after Stop
	// has begun waiting.
	s.ringsMu.Lock()
	sid := sess.ID()
	if rx := s.rx[sid]; s.stopped || rx == nil || rx.ring != ring {
		s.ringsMu.Unlock()
		return
	}
	if s.sessionRecorder != nil {
		s.startSessionRecorderLocked(ctx, sid, ring)
	}
	s.ringsMu.Unlock()

	// The bytes go to the recording and to nothing else: a frame is read from
	// the runtime that owns the terminal (ADR-0066), never derived here from a
	// stream whose middle the helper's bounded window may have reclaimed.
	//
	// THE INTERVAL'S SECOND END IS NOT HERE. StartOutput installs the handler
	// and starts the read pump on a goroutine of its own — it does NOT block
	// until the output is over — so nothing may hang off its return as though
	// it meant "the session ended". The close lives in monitorExit, which
	// waits on sess.Done() and is the session's teardown owner, started
	// exactly once per session (nocx-szb40.5).
	if err := sess.StartOutput(ctx, func(data []byte) error {
		return ring.write(data)
	}); err != nil {
		s.log.Debug("session output ended", "session_id", string(sid), "error", err)
	}
}

// enqueueSessionOutputGap places one missing output range in the same ordered
// outbound queue as PTY bytes. False means the gap was unsafe or could not be
// delivered; callers must not send later bytes past an unreported hole.
func enqueueSessionOutputGap(ctx context.Context, wconn *wsConn, sid session.ID, start, end uint64, reason string) bool {
	if start > maxSafeSessionOffset || end > maxSafeSessionOffset || end < start {
		log.From(ctx).Error("session output gap exceeds the JSON-safe byte-offset boundary; stopping stream",
			"session_id", string(sid), "start", start, "end", end)
		return false
	}
	notice, err := json.Marshal(sessionOutputGapNotification{
		SessionID: string(sid), Start: start, End: end, Reason: reason,
	})
	if err != nil {
		log.From(ctx).Error("session output gap could not be marshalled", "session_id", string(sid), "error", err)
		return false
	}
	if err := wconn.EnqueueOrderedNotify(ctx, "session.outputGap", notice); err != nil {
		log.From(ctx).Warn("session output gap could not be delivered; stopping later output",
			"session_id", string(sid), "start", start, "end", end, "error", err)
		return false
	}
	return true
}

// ringToConn streams a session's output ring to a WebSocket connection
// starting at the given byte offset. Exits when the connection drops, when the
// ring closes, or when this connection STOPS BEING the session's subscriber.
//
// That last exit is D8 made real rather than announced (nocx-oevq4). It takes
// the whole rx rather than the bare ring for exactly this: the ring says what
// the session produced, and only the subscriber slot says who it is for. A
// displaced client used to go on receiving the stream — its pump lived until
// its socket died — so "one client owns the session" was true of the slot and
// false of the bytes. The check is on the loop rather than a cancellation
// because the slot is already the single owner of the answer, and a second
// mechanism carrying it (a per-pump context the attach handler would have to
// find and cancel) would be a second owner of one fact.
//
// Enforces AD-10 credit-based flow control: a subscriber stops sending once
// unacked bytes reach CreditLimit and resumes when an ack frees room. Each
// send is capped at FairChunk bytes so a flooding session releases the
// shared wsConn write mutex between chunks, giving other sessions a chance
// to send (cross-tab fairness).
func (s *WSServer) ringToConn(ctx context.Context, wconn *wsConn, sidBytes [16]byte, rx *sessionRx, startOffset uint64) {
	ring := rx.ring
	var pending []byte
	pos := startOffset
	rx.beginDelivery(ctx, wconn, pos)

	for {
		// Snapshot before checking the queue. If an effect is published after
		// this point, the closed generation wakes every overlapping pump; if it
		// was published earlier, the queue check below observes it.
		wake := rx.effectWakeSnapshot()
		// The displacement check comes FIRST, before any wait: a pump that
		// has lost the session must not send the byte it is already holding.
		if cur, _ := rx.getSubscriber(); ctx.Err() != nil || cur != wconn {
			return
		}
		// The recording's own revision of what this session no longer holds,
		// when one is waiting (nocx-zg3k3.14.24). Delivered here rather than
		// from the recorder so a slow client can never stall the recording:
		// this loop is the party that waits for room, exactly as it does for
		// the bytes themselves.
		if params := rx.takeRecovery(wconn); params != nil {
			if err := wconn.EnqueueOrderedNotify(ctx, "session.recoveryChanged", params); err != nil {
				return
			}
		}
		// Control effects are small and share the outbound queue with data.
		// Flush an eligible one before the next byte; if the queue is full,
		// wait cancellably for room rather than letting later PTY bytes pass it.
		if !rx.enqueueDueEffects(wconn, pos) {
			if screenRevision, need := rx.dueEffectWait(wconn, pos); screenRevision > 0 {
				s.ensureScreenOffer(session.IDFromBytes(sidBytes), rx, wconn, screenRevision)
				if err := rx.waitScreenOffer(ctx, wconn, screenRevision, wake); err != nil {
					return
				}
			} else if need > 0 {
				if werr := wconn.out.WaitForRoom(ctx, need); werr != nil {
					return
				}
			}
			continue
		}
		// Wait until the in-flight window has room (AD-10). The ring owns
		// the predicate; acked may legitimately exceed pos after a large
		// ack on reattach, which counts as no bytes unacked.
		if ring.waitForCreditOrWake(ctx, startOffset, pos, CreditLimit, wake) {
			return
		}

		if len(pending) == 0 {
			data, from, needsReset, hole := ring.snapshot(pos)
			if hole != nil {
				end := from
				rx.deliveryMu.Lock()
				if ctx.Err() != nil || rx.deliveryConn != wconn {
					rx.deliveryMu.Unlock()
					return
				}
				if !enqueueSessionOutputGap(ctx, wconn, session.IDFromBytes(sidBytes), pos, end, hole.reason) {
					rx.deliveryMu.Unlock()
					return
				}
				if rx.deliveryConn == wconn {
					rx.deliveryOffset = end
				}
				rx.deliveryMu.Unlock()
				s.log.Warn("session output pump crossed an execution-host output-window gap",
					"session_id", session.IDFromBytes(sidBytes), "start", pos, "end", end, "reason", hole.reason)
				pos = end
				continue
			}
			if needsReset {
				// The ring no longer holds the byte this pump is asking for,
				// so it can never be served and asking again is the one thing
				// that must not happen: `waitForData` returns AT ONCE here —
				// `written` is far ahead of a position that has been freed —
				// so a loop that treated this as "nothing new yet" turned at
				// full speed, queued nothing, and held a core while the
				// subscriber's tab went silent for good (nocx-5v9zf).
				//
				// Unreachable now that only the subscriber's own ack may free
				// bytes (nocx-7ih2d): base ≤ acked ≤ what this connection has
				// received ≤ pos. Checked rather than assumed, in the same
				// words and for the same reason as the recorder's cursor
				// (ws_session_record.go) — the cost of being wrong is a
				// stream that stops without saying so, and a client that is
				// told nothing re-attaches and is answered `reset`, which is
				// AD-9's own answer to a gap. Resyncing here instead would
				// hand it the gap silently.
				s.log.Warn("session output pump lost its place in the ring; this subscriber's stream stops here",
					"session_id", session.IDFromBytes(sidBytes), "at", pos, "ring_from", from)
				return
			}
			if len(data) == 0 {
				select {
				case <-ctx.Done():
					return
				default:
				}
				if ring.waitForDataOrWake(ctx, pos, wake) {
					return
				}
				continue
			}
			pending = data
		}

		// Cap each frame at FairChunk for cross-session fairness (AD-10).
		// A pending promptBoundary also splits the frame at its exact byte
		// offset, so bytes after OSC 133 B cannot overtake the effect.
		chunk := pending
		if len(chunk) > FairChunk {
			chunk = chunk[:FairChunk]
		}

		rx.deliveryMu.Lock()
		if ctx.Err() != nil || rx.deliveryConn != wconn {
			rx.deliveryMu.Unlock()
			return
		}
		if !rx.enqueueDueEffectsLocked(wconn, pos) {
			rx.deliveryMu.Unlock()
			if screenRevision, need := rx.dueEffectWait(wconn, pos); screenRevision > 0 {
				s.ensureScreenOffer(session.IDFromBytes(sidBytes), rx, wconn, screenRevision)
				if err := rx.waitScreenOffer(ctx, wconn, screenRevision, wake); err != nil {
					return
				}
			} else if need > 0 {
				if werr := wconn.out.WaitForRoom(ctx, need); werr != nil {
					return
				}
			}
			continue
		}
		chunk = chunk[:rx.deliveryLimitLocked(wconn, pos, len(chunk))]
		f := Frame{
			Version:   FrameVersion,
			MsgType:   MsgTypeData,
			SessionID: sidBytes,
			Payload:   chunk,
		}
		// The enqueue is non-blocking; a full queue means the renderer is
		// behind (the stall policy has already told it so). Wait for the
		// pump to drain rather than dropping PTY output — the ring is the
		// source of truth and pos advances only once the frame is queued,
		// so a reconnect at the renderer's ack offset replays anything
		// that never made it (AD-9).
		err := wconn.out.TryEnqueue(websocket.BinaryMessage, f.Encode())
		if err == nil {
			pos += uint64(len(chunk))
			pending = pending[len(chunk):]
			rx.deliveryOffset = pos
		}
		dueOK := err == nil && rx.enqueueDueEffectsLocked(wconn, pos)
		rx.deliveryMu.Unlock()
		if err != nil || !dueOK {
			if screenRevision, need := rx.dueEffectWait(wconn, pos); screenRevision > 0 {
				s.ensureScreenOffer(session.IDFromBytes(sidBytes), rx, wconn, screenRevision)
				if waitErr := rx.waitScreenOffer(ctx, wconn, screenRevision, wake); waitErr != nil {
					return
				}
			} else if need > 0 {
				if werr := wconn.out.WaitForRoom(ctx, need); werr != nil {
					return
				}
			} else if err != nil {
				if werr := wconn.out.WaitForRoom(ctx, len(f.Encode())); werr != nil {
					return
				}
			}
			continue
		}

	}
}

// monitorExit waits for the PTY to exit, then cleans up the ring and
// session and notifies the current subscriber. Exactly one instance runs
// per session (enforced by sessionRx.monitorOnce). Uses background context
// so it fires even after the WebSocket connection drops (AD-9).
func (s *WSServer) monitorExit(rx *sessionRx, sess session.Session) {
	<-sess.Done()

	// A readopt can have reserved the ID before this goroutine woke. Read
	// the hold under the same fence so we only await the predecessor's hold.
	s.ringsMu.Lock()
	current := s.rx[sess.ID()]
	if (current != nil && current != rx) || s.exitCleanup[sess.ID()] != nil {
		s.ringsMu.Unlock()
		rx.ring.close()
		return
	}
	hold := s.waitSessionEnd(sess.ID())
	s.ringsMu.Unlock()

	// Delivery can wait for a desktop banner. Queue exit (including the
	// restored local shell) and release both pane locks first. Keep delivery
	// on this monitor even when there is no subscriber left to notify.
	var ended *notify.Event
	// Background, deliberately. Owner: monitorExit, which is this session's
	// own teardown goroutine and runs exactly once per session.
	// Closing event: the return of Admit, which records into the feed and
	// hands the event to the policy synchronously — delivery past the
	// debounce window is the policy's to own, not this call's. Tying it to a
	// connection's context instead would cancel the record of a session that
	// ended precisely because nothing was attached, which is the one case the
	// feed exists for.
	defer func() {
		if ended != nil {
			s.notifyRaiser.Raise(context.Background(), *ended)
		}
	}()

	parking := rx.parking.Load()
	if parking != nil {
		parking.teardown.Lock()
		defer parking.teardown.Unlock()
	}

	// For a natural exit, end rather than detach (nocx-isjh4). The helper
	// round trip must finish before unwatchPane: the admissions owner can
	// close the shared carrier when the last pane stops using it.
	//
	// THE END HOLD (nocx-zg3k3.5.11 Round 4, REVIEW-2's decision): a
	// re-adopted session whose helper retained a lifecycle window replays it
	// through its lane — start, rows, end, domain close — and the exit carry
	// rides the pane's output stream, so Done can fire while the replay is
	// still in flight. The re-adopt armed the hold with the attachment's
	// lifecycle-drain signal; waiting it here is what keeps the teardown
	// below from unregistering the lane before the window's start frame
	// ingests (the Round-2 probe chain: attemptFact dropped with "no lane",
	// the block never opened, the settle sealed nothing). The bounds that
	// keep a dead replay from hanging this goroutine: the drain channel
	// closes when the attachment ends, and NoteIntegrationLoss releases the
	// hold when the lifecycle channel is lost.
	//
	// AFTER the wait, and BEFORE EndSession: the settle from the helper's
	// own record. It is idempotent with the deferred boundary consults, and
	if hold != nil {
		select {
		case <-hold.drained:
		case <-hold.released:
		}
		s.settleAdoptedTerminalDomains(sess.ID())
		s.dropSessionEndHold(sess.ID(), hold)
	}

	var restored *sessionWireRef
	var paneSubscriber *wsConn
	cause, status := sess.ExitOutcome()
	// The close handler takes the same fence before trying to claim the
	// session. Publish the receipt before it can see the retired registry
	// entry, and release the fence before the helper round trip.
	s.paneMu.Lock()
	for close := s.liveClose(sess); close != nil; close = s.liveClose(sess) {
		s.paneMu.Unlock()
		<-close.done
		s.paneMu.Lock()
	}
	bridgeInterrupted := cause == session.ExitInterrupted && (rx.bridgeReset.Load() || rx.softReadoptPending.Load())
	finish := s.retireExitedSession(rx, sess, bridgeInterrupted)
	// The panel of a session that ended has no host left to read: its child is
	// retired here, with the session, rather than at the next bootstrap.
	s.closeServerPanelFrames(0, string(sess.ID()))
	if finish != nil && cause == session.ExitExited {
		if _, state := rx.getSubscriber(); state != nil {
			state.retireIfSame(sess, true)
		}
	}
	if parking != nil {
		cancel := parking.cancelOpen
		cancelled := cancel != nil && cancel.remote == refOf(sess)
		if !s.stopping() {
			clean := cause == session.ExitExited && !rx.closeRequested.Load()
			restored = s.settleParkedExitLocked(parking, sess, clean || cancelled)
			if rec := s.paneRecords[sess.PaneID()]; rec != nil {
				paneSubscriber = rec.wconn
			}
		}
		if cancelled {
			parking.cancelOpen = nil
			close(cancel.done)
		}
	}
	s.paneMu.Unlock()
	if finish != nil {
		_ = finish()
	}

	// THE ID'S OWNER MAY HAVE MOVED ON (nocx-oalo1.7.2, AD-9). A
	// re-attachment adopts the SAME session id under a new epoch, and it can
	// begin in the interval between the registry entry this monitor just
	// retired and the receiver it is about to remove. When that has happened,
	// every fact below keyed by this id — the receiver, the connection state,
	// the lanes, the hold records, the files and git bindings — belongs to the
	// new incarnation, and deleting them here would tear down a live pane from
	// its predecessor's teardown.
	//
	// The claim is the receiver itself, taken under the ring lock that
	// admission also uses, so "is it still mine" and "remove it" are one step.
	claimed, present := s.claimExitRx(sess)
	if present && claimed == nil {
		// A newer incarnation's receiver holds the id. This monitor's own ring
		// is the only thing still its own — the session it was made for is
		// over — so it is closed and nothing else is touched.
		rx.ring.close()
		return
	}

	// Classify the end BEFORE closing pane admissions: a dropped transport
	// (ExitInterrupted, neither user-requested nor coordinator shutdown) ends
	// the local attachment and admissions while keeping a far-helper carrier
	// registered so a reconnect can ask the helper whether the shell survived
	// (design §5.4, C16).
	requested := rx.closeRequested.Swap(false)
	shutdown := s.stopping()
	superseded := s.supersededByNewerIncarnation(sess)
	recovering := cause == session.ExitInterrupted && s.bridgeRecoveryPending(sess.ID())

	wconn, state := rx.getSubscriber()
	if state != nil {
		state.retireIfSame(sess, finish != nil && cause == session.ExitExited && !requested && !shutdown)
	}
	rx.ring.close()
	// The claim on the binding teardown is the receiver removal above. On an
	// explicit close the handler's closeSession is running the same teardown on
	// its own goroutine; exactly one of us may delete the bindings, because
	// deleting them is also the one chance to announce them.
	owns := claimed != nil

	// Tear down per-session.ID transport state BEFORE unwatching pane
	// admissions (which can wake ReconnectPane for a helper re-adoption of the
	// same session.ID), and guard every deletion against a newer incarnation
	// that hostconn may already have admitted concurrently (nocx-oalo1.7.4).
	if !s.supersededByNewerIncarnation(sess) {
		s.closeLane(sess.ID())
		s.cancelRecovery(sess.ID())
		s.dropStopStatesFor(sess.ID())
		s.dropHeldStopsFor(sess.ID())
	}
	s.unregisterLifecycleLanesFor(sess)
	s.unregisterIntegrationFor(sess)

	// The pane's observation closes here, once this incarnation's per-id maps
	// are clean. Skip if a newer incarnation already owns this session.ID.
	if !rx.closeCompleted.Load() && !s.supersededByNewerIncarnation(sess) {
		if cause == session.ExitInterrupted && !requested && !shutdown {
			s.unwatchPaneTransportLost(sess.ID())
		} else {
			s.unwatchPane(sess.ID())
		}
	}

	// Port discovery (nocx-wzc4.2): if this was the last session on its
	// profile, forget the target and release its lease.
	s.discoverySessionClosed(sess)

	// Files (fm-w8) and git (spec §5.5): closing the terminal closes its
	// bindings (spec §5.1), and closing a binding is also the moment it is
	// announced — to the subscriber captured above, because removeRx has
	// already run and an emit-time lookup would find nobody (spec §5.2,
	// nocx-lzfb). Only the claimant does this: the other owner captured the
	// same subscriber and will announce with it, and both running is how the
	// announcement got lost (nocx-2h08).
	if owns && !s.supersededByNewerIncarnation(sess) {
		s.filesSessionClosed(sess.ID())
		s.gitSessionClosed(sess.ID(), wconn)
	}
	// The session's "allow in this session" answers die with it
	// (ws_sessionpolicy.go). Guard against a re-adopted successor sharing the
	// same session.ID.
	if !s.supersededByNewerIncarnation(sess) {
		s.sessionPolicy.Drop(sess.ID())
	}

	// A SHELL THE HELPER SAID HAD ENDED IS NOT ONE A RECONNECT MAY ASK ABOUT
	// (design §5.4, C16). The helper has answered the only question a
	// re-attachment could put to it, so the pane forgets the shell here and
	// the reconnect that follows opens a replacement rather than asking after
	// a process it was told is gone. A LOST carrier says nothing of the kind
	// — that is the case this record exists for — and leaves it standing.
	if cause == session.ExitExited {
		s.forgetHostedShell(sess)
	}
	if owns {
		s.releaseExitRx(sess.ID(), rx)
	}

	// The feed's first attested source (spec §9). This is a registry fact,
	// not a parsed byte: AD-6 is untouched because nothing here reads the
	// stream — the cause comes from the session layer, which is its single
	// owner (nocx-ictcq).
	//
	// A close the user asked for raises NOTHING. This is source
	// correctness, not filtering: every event that is raised is a member of
	// the feed and policy decides only its channels, so an end nobody needs
	// to be told about must not become an event in the first place.
	// Otherwise the centre's first source opened with a warning — "Session
	// on <host> was interrupted" — on the most ordinary action there is.
	// The exit notification below is unaffected: the renderer still learns
	// the session is gone.
	//
	// AND A SHUTDOWN RAISES NOTHING EITHER (nocx-xn63t.6.33), one step
	// stronger than the close above: here the session has not ended at all.
	// Stop detaches every row with Reg.Close precisely so a later coordinator
	// can re-adopt the session (internal/session/session.go), and the owner's
	// own restart filed BOTH "Local session was interrupted" and "Session on
	// <host> was interrupted" over shells that were still running and were
	// taken back by the replacement. A warning about an end that did not
	// happen is the soft degrade AGENTS.md forbids the product to show — and
	// it is the same verdict the exit notification below reads, from this one
	// read, so the two halves of one end cannot part company.
	if s.notifyRaiser != nil && !requested && !shutdown && !bridgeInterrupted && !superseded && !recovering {
		level := notify.LevelWarning
		body := ""
		if cause == session.ExitExited {
			if status == 0 {
				level = notify.LevelSuccess
			} else {
				body = fmt.Sprintf("exit status %d", status)
			}
		}
		// At is deliberately not stamped: ingress is the first nocx-owned
		// stage and stamps it once (internal/notify/ingress.go).
		ended = &notify.Event{
			SessionID: string(sess.ID()),
			Title:     sessionEndedTitle(sess.Host(), cause),
			Body:      body,
			Kind:      notify.KindSessionEnded,
			Trust:     notify.TrustAttested,
			Level:     level,
			Attribution: notify.Attribution{
				Backend: commandnames.LocalRoute,
				Host:    sess.Host(),
				Session: string(sess.ID()),
			},
		}
	}

	// THE SAME SHUTDOWN VERDICT, on the wire (nocx-xn63t.6.33). The exit
	// notification is the renderer's one signal that a session ENDED, and a
	// pane treats it as terminal: cause "interrupted" sets the pane's lost
	// state for the rest of that tab's life, with the card that offers
	// "Reconnecting opens a NEW shell" over it. On Stop the session has not
	// ended — Stop closes every registry row with Reg.Close, the DETACH verb,
	// chosen precisely so a later coordinator can re-adopt the session
	// (internal/session/session.go, and the helper adoption the owner's own
	// run logged), and the page that reconnects re-claims that same session
	// (frontend/src/ipc.ts).
	//
	// Nothing is silently dropped by staying quiet, and the alternative was
	// tried: the client's reconnect pass attaches every session it still
	// knows, and a session the returning coordinator really does not have
	// is refused there — which delivers the very same cause to the very
	// same callback. So a session that is gone still reads as gone; one that
	// was re-adopted is no longer slandered.
	if shutdown || superseded || recovering || (bridgeInterrupted && !requested) {
		return
	}

	var statusPtr *int
	var plainSSH bool
	if cause == session.ExitExited {
		statusPtr = &status
		if carrier, ok := sess.(interface{ PlainSSH() bool }); ok {
			plainSSH = carrier.PlainSSH()
		}
	}
	if restored != nil {
		// An explicit pane close may have started during helper teardown.
		s.paneMu.Lock()
		defer s.paneMu.Unlock()
		active, _ := parking.stack.Active()
		if s.parkedPanes[sess.PaneID()] != parking || active != restored.ref() {
			restored = nil
		} else if wconn == nil {
			// A cancelled open may not yet have installed its subscriber.
			wconn = paneSubscriber
		}
	}
	if wconn == nil {
		return
	}
	ident := sess.Identity()
	if err := wconn.TryNotify("exit", mustMarshal(exitNotificationParams{
		SessionID:    string(sess.ID()),
		InstanceID:   string(ident.InstanceID),
		SessionEpoch: ident.Epoch,
		Cause:        string(cause),
		Status:       statusPtr,
		PlainSSH:     plainSSH,
		Restored:     restored,
	})); err != nil {
		s.log.Debug("write exit notification", "error", err)
	}
}

// sessionEndedTitle names the end of a session, and is the ONE place that
// wording is decided (nocx-lmmi5). A local session has no host — Config.Host
// is set only on the remote branch (internal/session/session.go) — so the
// hostless format rendered "Session on  ended", a double space in the centre's
// very first source. The renderer must not paper over it either: a second
// place deciding how an end reads is two owners of one sentence, and they
// would part company the first time either changed.
func sessionEndedTitle(host string, cause session.ExitCause) string {
	verb := "was interrupted"
	if cause == session.ExitExited {
		verb = "ended"
	}
	if host == "" {
		return "Local session " + verb
	}
	return "Session on " + host + " " + verb
}

// exitNotificationParams is the exit notification payload, declared once
// (contracts/exit.schema.json) and pinned by the contract tests: a closed-set
// cause discriminating an authoritative shell exit from a loss, with the
// exit status present exactly when the cause is "exited". additionalProperties
// is false on the schema, so a field added here but not declared there fails
// the DTO contract check (AD-8).
type exitNotificationParams struct {
	SessionID    string          `json:"sessionId"`
	InstanceID   string          `json:"instanceId"`
	SessionEpoch uint64          `json:"sessionEpoch"`
	Cause        string          `json:"cause"`
	Status       *int            `json:"status,omitempty"`
	Restored     *sessionWireRef `json:"restored,omitempty"`
	PlainSSH     bool            `json:"plainSSH,omitempty"`
}

// notifyInputStalled tells the tab that its keystrokes are being dropped:
// the session's write queue is full, which means the channel underneath it
// has stopped accepting bytes. It fires once per stall — the flag clears on
// the next frame the queue accepts.
//
// This exists because the alternative is a slog.Warn nobody reads while the
// product goes on presenting a terminal that looks alive and ignores every
// key. A degrade the UI contradicts is how a broken session survives a
// release (nocx-o2le).
func (s *WSServer) notifyInputStalled(sid session.ID) {
	rx := s.getRx(sid)
	if rx == nil || !rx.inputStalled.CompareAndSwap(false, true) {
		return
	}
	wconn, _ := rx.getSubscriber()
	if wconn == nil {
		// Nobody is attached to be told. Drop the latch so the tab that
		// attaches next is told by the next refused frame — a stall that
		// began while the renderer was away is still in force when it
		// returns, and the flag only clears when the queue ACCEPTS a frame,
		// which a stuck channel never does.
		rx.inputStalled.Store(false)
		return
	}
	if err := wconn.TryNotify("inputStalled", mustMarshal(map[string]string{
		"sessionId": string(sid),
	})); err != nil {
		// THE LATCH MUST NOT OUTLIVE A NOTIFICATION THAT WAS NOT SENT.
		// TryNotify is the droppable path, and its own contract says why
		// that is safe: "the frame is dropped, which is safe because a
		// notification is refreshable state the renderer re-syncs from the
		// next one" (outbound.TryEnqueue). This one is not refreshable.
		// It fires once per stall and the flag clears only when the write
		// queue ACCEPTS a frame, which is exactly what a stalled session
		// never does — so a dropped frame here meant the tab was never
		// told, for the whole life of the stall.
		//
		// And the moment it is most likely to be dropped is the moment it
		// matters: the outbound queue is full when the connection is
		// drowning, which is the same trouble that stalls the session.
		//
		// Clearing the latch costs at most a duplicate notification — the
		// renderer already treats this as a state, not an event — and buys
		// the promise the message exists to keep. Without it the warning
		// stays a slog.Warn nobody reads while the product presents a
		// terminal that looks alive and ignores every key (nocx-o2le).
		rx.inputStalled.Store(false)
		s.log.Debug("write inputStalled notification", "error", err)
	}
}

// closeSession tears down a session's transport state after its registry
// entry has been closed: the ring, the files and git bindings, and the
// discovery target. The registry close itself is the caller's — the
// explicit-close handler closes it through the session operation, monitorExit
// and Stop close it directly (AD-9) — because the session gate is a
// capability concern and the teardown is transport lifecycle (migration map,
// close finding). sess is the pre-close registry value, needed by the
// discovery teardown; nil is tolerated (callers without it).
func (s *WSServer) closeSession(sid session.ID, sess session.Session) {
	// Removing the receiver is the claim (removeRx), and the subscriber comes
	// off the receiver this goroutine removed — so the git teardown below
	// always has a destination, which an emit-time lookup no longer would.
	// A nil claim means monitorExit got there first: an explicit close wakes
	// it through the registry close, so both owners run on every hand-closed
	// tab. It captured the same subscriber and will announce with it; running
	// the teardown here as well would delete the bindings it is about to
	// announce and lose the notification (spec §5.2, nocx-lzfb, nocx-2h08).
	var rx *sessionRx
	if sess == nil {
		rx = s.removeRx(sid)
	} else {
		rx, _ = s.removeRxFor(sid, sess.Identity())
	}
	if rx == nil {
		return
	}
	wconn, _ := rx.getSubscriber()
	rx.ring.close()
	// Session death wins (decision 8): cancel any pending restoration
	// episode as teardown begins, so a late ack is rejected and no
	// recovery is promised over a dead connection. The registry close is
	// the caller's under main's signature (nocx-292k).
	s.cancelRecovery(sid)
	s.filesSessionClosed(sid)
	s.laneInteractivity.remove(sid)
	s.gitSessionClosed(sid, wconn)
	// The session's "allow in this session" answers die with it
	// (ws_sessionpolicy.go).
	s.sessionPolicy.Drop(sid)
	s.unregisterLifecycleLanes(sid)
	// A receipt stashed for one of this session's attempts, waiting on a fact
	// that unregistering the lane above just made undeliverable, goes with it
	// (nocx-2v80t.3.23) — the same rule dropStopStatesFor and dropHeldStopsFor
	// apply below.
	s.dropPendingHistoryReceiptsFor(sid)
	// The Stop records go with the session, like the holds they describe.
	s.dropStopStatesFor(sid)
	// A held Stop belongs to an attempt, and an attempt belongs to a session:
	// when the session ends there is nothing left for the obligation to be
	// about, and it must not outlive the registry entry that named it
	// (nocx-zas0d, ws_signal.go's heldStops).
	s.dropHeldStopsFor(sid)
	s.unregisterIntegration(sid)
	s.discoverySessionClosed(sess)
}

// discardLateOpenRegistrations removes what an unconfirmed open registered
// after a closer had already taken the session's end apart (nocx-oalo1.6.16).
//
// The closer ended the registry entry and tore down what existed when it
// looked. An open still running registers its lane, its discovery target and
// its integration entry after that look, and no later owner ever looks at the
// session again — so these three are the open's own to take back, and taking
// them back twice costs nothing (each is a delete, and the discovery teardown
// re-checks whether the profile still has a live session).
func (s *WSServer) discardLateOpenRegistrations(sid session.ID, sess session.Session) {
	s.unregisterLifecycleLanes(sid)
	s.unregisterIntegration(sid)
	s.discoverySessionClosed(sess)
}

// closeSessionsForPanes ends every session that is the pipe of one of
// paneIDs — the layout domain's half of nocx-isjh4's closer 1. A pane that
// has just left the layout for good can never be attached to again (its row
// survives for entries.pane_id, but no open tab or workspace names it any
// longer), so this is the moment its helper-hosted session, if it still has
// one, must give its window budget back.
//
// It runs the SAME teardown the explicit "close" RPC runs (closeLane,
// markCloseRequested, the registry close, then the transport teardown) so a
// pane closed through the layout chain reads exactly like one closed by
// hand — not a shell that "was interrupted" — and reuses that closer rather
// than adding a second one (AGENTS.md, "look for the existing answer").
//
// A session with no pane (Config.PaneID empty, e.g. one opened for a
// backend-internal purpose) is never matched and never touched.
func (s *WSServer) closeSessionsForPanes(paneIDs map[string]struct{}) error {
	if len(paneIDs) == 0 {
		return nil
	}
	// ONE CLOSER FOR BOTH CALLERS: a pane leaving the layout and a pane being
	// reconnected must tear their session down the same way, or one of them
	// grows a difference nobody meant.
	panes := make(map[string]struct{}, len(paneIDs))
	for pane := range paneIDs {
		panes[pane] = struct{}{}
	}
	var err error
	for pane := range panes {
		err = errors.Join(err, s.closeLayoutPane(pane))
	}
	return err
}

// --- profile/group control-plane handlers -------------------------------
//
// These methods back the connection-manager JSON-RPC calls (AD-1 control
// plane). Each returns a JSON-RPC error (-32601) when the relevant store is
// not wired (WithProfileRepository/WithGroupRepository not called).

// profileMethodErrorCode maps a store error to a JSON-RPC code, same pattern
// as credentialErrorCode.
func profileMethodErrorCode(err error) int {
	switch {
	case errors.Is(err, profile.ErrProfileExists),
		errors.Is(err, profile.ErrProfileNotFound),
		errors.Is(err, profile.ErrProfileIDRequired),
		errors.Is(err, profile.ErrGroupExists),
		errors.Is(err, profile.ErrGroupNotFound),
		errors.Is(err, profile.ErrGroupIDRequired):
		return -32602
	default:
		return -32603
	}
}

// defaultsChanged reports whether two ProfileDefaults blocks differ.
// Both nil and empty defaults are treated as equivalent.
func defaultsChanged(a, b *profile.ProfileDefaults) bool {
	if a == nil && b == nil {
		return false
	}
	if a == nil || b == nil {
		return true
	}
	aJSON, errA := a.MarshalJSON()
	bJSON, errB := b.MarshalJSON()
	if errA != nil || errB != nil {
		return true
	}
	return string(aJSON) != string(bJSON)
}

// errInvalidKeyMaterial is returned when key text does not parse as a private
// key. It maps to error.data.reason: "invalid-key" in the JSON-RPC response.
type errInvalidKeyMaterial struct{ msg string }

// errInvalidKeyPassphrase is returned when a key passphrase cannot be stored:
// it does not open the stored key, or there is no stored key to verify it
// against. Maps to error.data.reason: "invalid-key-passphrase".
type errInvalidKeyPassphrase struct{ msg string }

func (e *errInvalidKeyPassphrase) Error() string { return e.msg }

func (e *errInvalidKeyMaterial) Error() string { return e.msg }

func parsePrivateKeyMaterial(keyText string) (fingerprint string, passphraseWanted bool, err error) {
	keyBytes := []byte(keyText)
	parsed, parseErr := gossh.ParseRawPrivateKey(keyBytes)
	if parseErr == nil {
		// Unencrypted key — wrap as signer and extract fingerprint.
		signer, signerErr := gossh.NewSignerFromKey(parsed)
		if signerErr != nil {
			return "", false, &errInvalidKeyMaterial{msg: fmt.Sprintf("cannot create signer from key: %v", signerErr)}
		}
		return gossh.FingerprintSHA256(signer.PublicKey()), false, nil
	}

	// Encrypted or otherwise unparseable.
	var passErr *gossh.PassphraseMissingError
	if errors.As(parseErr, &passErr) {
		if passErr.PublicKey != nil {
			// OpenSSH format encrypted key — public half is readable.
			return gossh.FingerprintSHA256(passErr.PublicKey), true, nil
		}
		// Traditional PEM-encrypted key: readable, usable, and its public half
		// is behind the passphrase we were not given.
		//
		// This used to be rejected, telling the user to convert the key. That
		// was wrong twice. The key works — ssh_auth.go already opens exactly
		// this shape with ParsePrivateKeyWithPassphrase, and it works in every
		// other client — so refusing it turned "I cannot compute a fingerprint
		// yet" into "your key is invalid". And the remedy quoted was not one:
		// RFC4716 is a PUBLIC key format, so the command would not have
		// converted the private key at all.
		//
		// The fingerprint is left empty, which this function's own contract
		// has always permitted. Empty means unknown-until-unlocked, not
		// absent: nothing downstream may treat it as an identity. The renderer
		// is told it wants a passphrase, so the empty fingerprint is never a
		// silent absence.
		return "", true, nil
	}

	return "", false, &errInvalidKeyMaterial{msg: fmt.Sprintf("not a valid private key: %v", parseErr)}
}

// ── Tabby import preview types ──────────────────────────────────────────

// TabbyPreviewResponse is returned by profiles.tabbyPreview.
type TabbyPreviewResponse struct {
	ProfilesToImport int                      `json:"profilesToImport"`
	GroupsToImport   int                      `json:"groupsToImport"`
	SecretsToImport  int                      `json:"secretsToImport"`
	ProfileEntries   []ProfileEntry           `json:"profileEntries,omitempty"`
	GroupNames       []string                 `json:"groupNames,omitempty"`
	SecretEntries    []SecretEntry            `json:"secretEntries,omitempty"`
	SkippedSecrets   []SkippedInfo            `json:"skippedSecrets,omitempty"`
	Collisions       []CollisionInfo          `json:"collisions,omitempty"`
	Warnings         []importer.ImportWarning `json:"warnings,omitempty"`
	SecretProvider   string                   `json:"secretProvider"`
	PlanToken        string                   `json:"planToken"`
}

// ProfileEntry describes one profile the import would create or modify.
type ProfileEntry struct {
	Name   string `json:"name"`
	Action string `json:"action"` // "new", "overwrite", "needs-review"
}

// SecretEntry describes one secret the import would create.
type SecretEntry struct {
	Name string `json:"name"`
	Type string `json:"type"` // "password" or "passphrase"
}

// SkippedInfo describes one skipped secret and why.
type SkippedInfo struct {
	SecretType string `json:"secretType"`
	Reason     string `json:"reason"`
}

// CollisionInfo describes one collision in an import plan.
type CollisionInfo struct {
	Kind   string `json:"kind"`   // "profile", "group", "credential"
	Name   string `json:"name"`   // the identifier that collides
	Policy string `json:"policy"` // "overwrite", "refuse", "needs-review"
}

// tabbyExecuteParams is the payload for profiles.tabbyExecute.
type tabbyExecuteParams struct {
	PlanToken string `json:"planToken"`
}

func privateKeyLabel(hash string) string {
	short := hash
	if len(short) > 8 {
		short = short[:8]
	}
	return "Tabby key " + short
}

// values we construct ourselves, which are always serializable).
func mustMarshal(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		panic("marshal: " + err.Error())
	}
	return out
}

// --- connection registry ---------------------------------------------------

// registerConn adds a connection to the broadcast set.
func (s *WSServer) registerConn(wc *wsConn) {
	s.connsMu.Lock()
	s.conns[wc] = struct{}{}
	s.connsRegistered++
	s.connsMu.Unlock()
	// The new socket is reconciled against the live background rows once,
	// here and not on a per-tab attach: a row belongs to the backend, so it
	// exists for the connection whatever the window is showing.
	if s.operationRows != nil {
		s.operationRows.subscribe(wc)
	}
	// A client is here again. Whatever is suspended waiting for somebody to
	// show a dialog to can now be shown one (D9).
	s.notePresence()
}

// unregisterConn removes a connection from the broadcast set and destroys
// every pending capture it owns: a transport disconnect is on the capture
// contract's destruction list, and one WebSocket carries every pane in a
// window, so the connection's death takes all of them (DestroyConnection —
// pane closure is a separate, per-pane trigger the renderer fires through
// pane.close). It also stops the tunnels the
// pane opened — pane-scoped teardown (spec §7.3): each forward holds its OWN
// pooled reference, so stopping this pane's forwards never touches another
// pane's on the same shared connection.
func (s *WSServer) unregisterConn(wc *wsConn) {
	if s.operationRows != nil {
		s.operationRows.unsubscribe(wc)
	}
	s.connsMu.Lock()
	delete(s.conns, wc)
	s.connsMu.Unlock()
	if s.sudoPasswordBroker != nil {
		s.sudoPasswordBroker.RevokeResponder(connectionID(wc), sudoask.ReasonDisconnected)
	}
	s.remoteSudo.revoke(sudoask.ReasonDisconnected, func(g *remoteSudoGrant) bool { return g.responder == wc })
	if s.captures != nil {
		s.captures.DestroyConnection(connectionID(wc))
	}
	// The request broker's lifecycle signal (nocx-e2j1z): a pending request
	// this connection could answer loses an answerer, and a request with no
	// surviving recipient terminalizes instead of hanging. Called on EVERY
	// teardown — this function is the single path out of handleSession, so
	// a hijacked or stopped connection reaches it the same way a closed
	// socket does.
	if s.broker != nil {
		s.broker.ConnectionLost(wc)
	}
	s.stopOwnerTunnels(wc)
	// And the presence signal (D9): when this was the last one, the vault
	// seals rather than leaving the root key in a coordinator that outlives
	// every window. Last, so a connection that is still tearing down is
	// already out of the set when the count is read.
	s.notePresence()
}

// broadcastSettingsChanged sends a settings.changed notification to every
// connected client. Best-effort and non-blocking: each notification is one
// enqueue into the connection's outbound queue, so a slow renderer delays
// its own connection only and never this domain callback.
func (s *WSServer) broadcastSettingsChanged(revision int, keys []string) {
	s.connsMu.Lock()
	// Copy under lock so enqueues happen outside the critical section.
	conns := make([]*wsConn, 0, len(s.conns))
	for wc := range s.conns {
		conns = append(conns, wc)
	}
	s.connsMu.Unlock()

	params := map[string]any{
		"revision": revision,
		"keys":     keys,
	}
	for _, wc := range conns {
		_ = wc.TryNotify("settings.changed", mustMarshal(params))
	}
}

// rendererConns is the broker's Conns seam: a snapshot of the renderer
// connections currently attached. The snapshot is taken at Request time and
// is that request's recipient set — the only connections that can resolve
// it.
func (s *WSServer) rendererConns() []Conn {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	out := make([]Conn, 0, len(s.conns))
	for wc := range s.conns {
		out = append(out, wc)
	}
	return out
}

// rendererDeliver is the broker's Deliver seam: one non-refreshable request
// notification to one connection, through reserved outbound capacity — the
// pump is the sole writer, so the broker never writes the socket directly.
// The returned enqueue error lets an undelivered request terminalize instead
// of waiting for a timeout that may not come.
func (s *WSServer) rendererDeliver(conn Conn, method string, params json.RawMessage) error {
	wc, ok := conn.(*wsConn)
	if !ok {
		return fmt.Errorf("renderer deliver: connection %T is not a *wsConn", conn)
	}
	return wc.TryCriticalNotify(method, params)
}

// requestTag names one wire frame: the connection it arrived on, the method
// and the JSON-RPC id — "3/agent.approve#7". A notification has no id and is
// named without one.
func requestTag(wconn *wsConn, req jsonrpcRequest) string {
	tag := strconv.FormatUint(wconn.id, 10) + "/" + req.Method
	if len(req.ID) > 0 {
		tag += "#" + string(req.ID)
	}
	return tag
}

// SetWorkerRecord wires the worker record a coordinator run reaches through
// workers.spawn and workers.holdings. Without it those tools refuse and say why: a
// spawn accepted into a record that does not exist is exactly the unaccounted
// agent the record was built to prevent.
//
// A setter rather than an option, for the reason the emitter is one: the
// record is built from seams this server provides — its own session opener
// among them — so it cannot exist before the server does. The window before
// this line is empty, because no run can have been asked yet.
func (s *WSServer) SetWorkerRecord(w assistant.WorkerRecord) { s.workerStore = w }

// SetPaneAccessBinder wires the kernel's side of descendant-pane authority
// (design §7.1, §7.3, Task 8): a coordinator run's session.read naming a
// worker it spawned reaches PaneAccessBinder for its own runID. A setter
// for the same reason SetWorkerRecord is one — the binder closes over the
// composition root's hub and PaneReader, which do not exist before the
// server does.
func (s *WSServer) SetPaneAccessBinder(b assistant.PaneAccessBinder) { s.paneAccessBinder = b }

// SetHelperUpdateRecovery wires the profile's recovery owner before listen.
func (s *WSServer) SetHelperUpdateRecovery(recovery helperUpdateRecoveryFunc) {
	s.helperUpdateRecovery.Store(&recovery)
}

func (s *WSServer) getHelperUpdateRecovery(ctx context.Context, retry, ack string) map[string]HelperUpdateRecovery {
	if update := s.helperUpdateRecovery.Load(); update != nil {
		return (*update)(ctx, retry, ack)
	}
	return nil
}
