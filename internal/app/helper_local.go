package app

// This machine as an entry in the helper inventory (L1 of the local-helper
// design, D11 of level 1) — the composition root's open route for it.
//
// A local pane used to be a PTY the BACKEND forked, through internal/app's
// localPTYFactory, so it died with the backend and nothing else could ever
// hold it. It is now a session on this machine's helper generation, reached
// over the endpoint socket, spawned by the daemon and adopted here under the
// id the helper minted — the same three acts a remote pane goes through, over
// the same client, against the same session service (hostedSpawn.run).
//
// # There is no fallback, and that is a decision rather than an omission
//
// ADR-0057: when the local helper cannot be installed, started or reached,
// nocx does not open the pane by another route. So this opener always SELECTS
// a local destination — it never answers "not mine" for one — and a failure
// comes back as an error the person is shown. The alternative, keeping Tier A
// behind the helper, is a path that runs only when the daemon is broken, which
// is never during development and never in CI: the one path nobody exercises,
// diverging silently. The refusal's own vocabulary — a reason and an action
// from closed sets — is nocx-ie23r.4's; what this file owes is that the
// failure arrives AT THE ACT, with the concrete error in it.
//
// # One connection, every pane
//
// The remote route holds one helper process per session (D4, bounded by the
// binding registry) because each is an ssh exec lane to a different principal.
// Locally there is one daemon, one account and one socket, and the protocol
// multiplexes attachments over a connection by construction — so this holds
// ONE client for the generation and every pane rides it. A connection per pane
// would be a second answer to "which daemon serves this machine", and closing
// one because a pane failed would take every other pane's attachment with it.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/diagnostics"
	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclechannel"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/procwatch"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/version"
)

// errNoLocalGeneration is the state a refusal is raised out of: Start has not
// installed this machine's generation, so there is nothing to reach and — per
// ADR-0057 — nothing to fall back to.
var errNoLocalGeneration = errors.New(
	"this machine's nocx helper is not installed, so there is nothing to open the pane on",
)

// errLocalEndpointUnreachable is the state a carried-over LOCAL session is
// judged `unknown` out of: this machine's daemon did not answer the one
// question reconciliation asks it (nocx-ie23r.2).
//
// It is a SENTINEL rather than prose because the cause the renderer picks its
// sentence from is decided in ONE place (causeFor), and that function can only
// tell a local failure from a remote one by what the error carries. Every
// failure of the dial, the handshake and the ask is wrapped in it, because
// locally there is no second thing that could have gone wrong: there is no
// credential to seal, no host key to consent to and no ssh route to resolve,
// so "nobody answered" is the whole of what the ask can fail with.
var errLocalEndpointUnreachable = errors.New(
	"this machine's helper could not be asked",
)

// refuseLocalHelperUnreachable classifies a failure of REACHING this machine's
// helper into the refusal a person is shown (nocx-ie23r.4, design L4).
//
// THE SENTINELS ARE THE CLASSIFICATION, never the message text. Each one is a
// distinct fact the client already decided — a peer that is not our helper, a
// peer that never answered, a version the helper refused — and re-reading them
// out of a string is how two answers to "what went wrong" start disagreeing.
//
// What is left after the handshake's own sentinels is the start boundary: the
// dial found nothing serving and the binary did not come up (or came up and
// ended before it served, or is not executable at all), which is the reason
// helperlocal.Open's own doc calls "an error from the start".
func refuseLocalHelperUnreachable(cause error) error {
	switch {
	case errors.Is(cause, helperclient.ErrHashMismatch),
		errors.Is(cause, helperclient.ErrNotOurHelper):
		// Something answered on this machine's endpoint and it is not the
		// helper this build installed. One helper serves the endpoint, so
		// the thing answering is another copy of nocx — and quitting it is
		// the only remedy a person has that is not a lie.
		return transport.RefuseLocalHelper(transport.HelperRefusal{
			Reason: transport.HelperHandshakeFailed,
			Action: transport.HelperActionQuitOtherNocx,
			Cause:  cause,
		})
	case errors.Is(cause, helperclient.ErrVersionMismatch):
		// The peer refused the protocol version (D5's exit 42), and its own
		// sentinel says what that means: non-retryable until reinstall. The
		// installed helper IS a different build from the one reaching for
		// it, which no amount of quitting and reopening fixes.
		return transport.RefuseLocalHelper(transport.HelperRefusal{
			Reason: transport.HelperHandshakeFailed,
			Action: transport.HelperActionReinstallNocx,
			Cause:  cause,
		})
	case errors.Is(cause, helperclient.ErrSentinelTimeout),
		errors.Is(cause, helperclient.ErrLost),
		errors.Is(cause, syscall.EPIPE):
		// The endpoint accepted and then said nothing, died mid-handshake, or
		// hung up on the hello write. The last two are the SAME event seen by
		// two observers — the carrier answers a peer close as transport loss
		// WITH its reason (client.SocketConn.Wait), and a bare EPIPE from the
		// hello write is that event's writer side — so both are classified
		// here rather than left for a message match (nocx-d2nqo was the
		// ambiguity; the carrier's answer is now one sentence).
		//
		// AN ErrLost REACHING HERE ALREADY COST EVERY ATTEMPT: reaching this
		// machine's helper makes the reach again when the peer went away before
		// it answered (internal/helper/local.Open, nocx-xn63t.6.41), so what
		// arrives is either a start-up race that survived all of them or a
		// probe that may not start one at all. Nothing here entitles us to name
		// it as another build, so the remedy is the mild one — and it is a real
		// one: the socket is being served, so a later attempt is not hopeless.
		return transport.RefuseLocalHelper(transport.HelperRefusal{
			Reason: transport.HelperHandshakeFailed,
			Action: transport.HelperActionRetryOpen,
			Cause:  cause,
		})
	case errors.Is(cause, endpoint.ErrForeignDir):
		// The endpoint directory belongs to another account. That directory is
		// <home>/.nocx/run (endpoint.Dir), NOT the install directory — the
		// install writes <home>/.nocx/helper/<gen>, and this arm is reached
		// only after a SUCCESSFUL install, when the dial then finds a run
		// directory somebody else owns. So the reason is START, not install:
		// the install did succeed and nothing of ours is serving. The cause
		// text names the real problem, and the remedy is the directory the
		// person can actually fix.
		return transport.RefuseLocalHelper(transport.HelperRefusal{
			Reason: transport.HelperStartFailed,
			Action: transport.HelperActionFixPermissions,
			Cause:  cause,
		})
	default:
		// Everything left is the start boundary: the binary did not come up.
		// ctx.Err() lands here because a cancelled start is a fact about
		// shutdown, not about the helper, and ErrPathTooLong because the
		// socket path is derived from the generation rather than chosen by
		// the product.
		return transport.RefuseLocalHelper(transport.HelperRefusal{
			Reason: transport.HelperStartFailed,
			Cause:  cause,
		})
	}
}

// refuseLocalHelperNotInstalled classifies the state an open reaches when
// Start put no generation on disk.
//
// cause is the install's own error when there was one, and errNoLocalGeneration
// when nothing tried to install (a build with no artifact source wired, which
// production cannot reach — helperartifacts.DefaultSource is what the
// composition root passes). The two are different facts with the same
// consequence, and the refusal says which one it has rather than averaging
// them into one sentence about a missing helper.
func refuseLocalHelperNotInstalled(cause error) error {
	action := transport.HelperRefusalAction("")
	switch {
	case errors.Is(cause, syscall.ENOSPC), errors.Is(cause, syscall.EDQUOT):
		// The disk, not the copy: the artifact was there and the bytes would
		// not fit. A quota is the same fact — an allocation limit rather than
		// a missing copy — so it names the same remedy. Repairing the
		// application would not have helped, and telling somebody to reinstall
		// is how a refusal becomes a lie.
		action = transport.HelperActionFreeSpace
	case errors.Is(cause, fs.ErrPermission), errors.Is(cause, syscall.EROFS):
		// The directory, not the copy: nocx could not write where it installs
		// — the directory is not ours to write, or the filesystem is
		// read-only. A reinstall writes the SAME bytes to the SAME place and
		// fails the same way, so it is the wrong remedy; the person has to
		// make the install directory writable first.
		action = transport.HelperActionFixPermissions
	}
	return transport.RefuseLocalHelper(transport.HelperRefusal{
		Reason: transport.HelperInstallFailed,
		Action: action,
		Cause:  cause,
	})
}

// localInventoryRoute asks THIS machine's own daemon what it holds, for one
// generation (nocx-ie23r.2 — L5's missing local inventory).
//
// # What it is for
//
// A local pane used to be a PTY the backend forked, so it died with the
// backend and a carried-over local session was certainly gone. It is a session
// on this machine's daemon now (helper_local.go's header), which means it can
// OUTLIVE the coordinator — and the one thing reconciliation must then do is
// the thing it does for a remote host: ask. Without this, a local session is
// `noInventory` for ever, and the notice a person reads tells them the session
// "may still be running", which for a command that is certainly over is the
// kind of falsehood that makes the whole third state untrustworthy.
//
// # It dials the generation the BINDING names, not the one that is installed
//
// The socket's name carries the generation (endpoint.Path), and the binding
// carries the generation its session was spawned by. Those two are the same
// only while the build has not changed — and the case that matters is exactly
// the one where it has: a person updates nocx, the OLD daemon is still holding
// their shells, and the generation to ask about is the old one. Asking the
// installed generation instead would report every surviving session as
// unreachable the first time somebody updated, which is the same lie this file
// exists to end, told about the other half of the users.
//
// # It never STARTS a daemon, and that is not an optimisation
//
// helperlocal.Open starts the installed binary when nothing is serving — which
// is right for an open, where a pane has been asked for, and wrong here. A
// probe that spawned a helper would turn "was this session still there" into a
// process somebody did not ask for, and would make the answer to the question
// depend on the act of asking it. So the Binary is EMPTY: this caller may not
// start one, which is a state helperlocal.Config names in its own words, and a
// machine with nothing serving answers with endpoint.ErrNoEndpoint instead. A
// failure, and therefore `unknown` — never `absent`, because nothing said the
// session was gone.
//
// # The connection the re-attachment rides is the coordinator's OWN one
//
// A session this machine's daemon still holds is ATTACHED over the same
// connection every other pane and every frame read uses (nocx-ie23r.5) — see
// Attach below. The ask itself is made on a PROBE connection that is
// released the moment the answer is in, and the two are deliberately not the
// same object: a probe may not start a daemon (a question that spawns answers
// itself), while the pane's attachment is an open-shaped act on this machine's
// daemon, which is the connection `connect` owns and `close` ends.
//
// The bead before this one asked over a probe connection and closed it when
// the answer came back, which was right while nothing attached to what it
// found. An attachment lives on the connection it was made over and cannot be
// moved to another, so that release would detach the session it had just
// recovered — silently, because the attach result is a value and the
// connection's end is not.

// localHelperOpener opens a pane on this machine's helper.
// spawnTokens is the bearer each pane this opener spawned was launched with,
// kept until the interval that admits it takes it (nocx-50w7p.16).
//
// It exists because of an ORDER, and the order is the whole reason this type is
// not a field on the session: the launch has to carry a bearer BEFORE the
// coordinator knows which session it is for — the helper mints the session id
// and reports it in the spawn's result — while the interval that gives the
// bearer its meaning is created later still, when the pane's agent enrols and a
// person answers. So the bearer is minted with the launch and BOUND when the
// interval opens, and this is where it waits in between.
//
// An entry lives from the successful spawn until the session ends: a pane that
// is never enrolled keeps one 64-byte string until then, and a pane whose
// session ends drops it with the interval that was holding it — which is why
// SpawnToken peeks rather than consumes (see its comment) and why forget exists
// at all.
type spawnTokens struct {
	mu   sync.Mutex
	byID map[session.ID]string
}

func (b *spawnTokens) record(sid session.ID, token string) {
	if b == nil || sid == "" || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byID == nil {
		b.byID = make(map[session.ID]string)
	}
	b.byID[sid] = token
}

// SpawnToken is the seam the approval service reads: the bearer this opener
// launched the pane with.
//
// IT IS A PEEK AND NOT A TAKE, and re-approval is why. A session can hold two
// intervals with identical approval — withdrawn and enrolled again — and both
// belong to the SAME launch: the far shell staged one bearer and cannot learn a
// second, so an interval that rotated it would refuse the pane's own agent for
// presenting the value that was correct when it was written. What retires a
// bearer is the interval ending (session end, withdrawal), which is where the
// entry is dropped, not the first reader.
func (b *spawnTokens) SpawnToken(sid session.ID) (string, bool) {
	if b == nil || sid == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	token, ok := b.byID[sid]
	return token, ok && token != ""
}

// Forget drops what a launch left, when the session it was for ends. Called by
// the approval service, which is the party that sees that event and is also the
// party that stopped holding the bearer.
func (b *spawnTokens) Forget(sid session.ID) {
	if b == nil || sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.byID, sid)
}

type localHelperOpener struct {
	reconnectPolicy func() string
	log             *slog.Logger
	// attempts records every dial this opener has in flight, so a helper's
	// question can be bound to one of them (ADR-zb1e12cx). Nil is a legitimate
	// wiring for a test double: nothing asks.
	attempts *attemptRegistry
	registry *session.Reg
	// A helper scopes its hold to the pane id. Serialize a recovery's bind and
	// cleanup with the next open or close of that pane.
	paneHoldsMu sync.Mutex
	paneHolds   map[string]*paneHold
	// spawnTokens holds the bearer of each pane this opener launched, until the
	// interval that admits it takes it. Nil is a legitimate wiring for a test
	// that builds an opener without one, and then the approval mints its own.
	spawnTokens *spawnTokens
	// kernel and lifecycleLoss are the authenticated-channel seams, the same
	// two the remote hosted route uses. Nil is a legitimate wiring and makes
	// a conventional session, never a failure.
	kernel               lifecyclechannel.Kernel
	lifecycleLoss        func(lifecycle.LaneID, lifecyclechannel.Loss)
	reserveLifecycleLane func(lifecycle.LaneID)
	abandonLifecycleLane func(lifecycle.LaneID)
	// procs and reportShellReplaced are the shell-replacement observation
	// (nocx-cgzc) at its new address. The observation survived the move
	// because it is made from OUTSIDE the process: the daemon forks the
	// shell, and this coordinator watches the pid the daemon reports on the
	// same machine. What is watched changed owner; who watches did not.
	procs               procwatch.Watcher
	reportShellReplaced func(sid, observed string)
	// publishScreen is the screen plane's transport half, bound late by the
	// composition root once the transport exists (the opener itself is built
	// before it). Nil is a legitimate wiring and registers no observer.
	publishScreen func(sid session.ID, revision uint64, doc []byte) bool
	publishEffect func(sid session.ID, effect proto.EffectFrame) bool
	// blockRows is the streamed block output's transport half, bound late for
	// the same reason publishScreen is (helper_block_rows.go). Nil wires
	// nothing.
	blockRows blockRowsSink
	// adoptSwappedShell is the transport's half of the quiet swap (design §5.2,
	// nocx-oalo1.8.8), bound late for the same reason publishScreen is. The
	// winner was never the answer to an `open`, so nothing in the transport
	// installed it: its receiver, output pump, exit monitor, lifecycle lane and
	// integration axis are this call. Nil is a test opener driving the order
	// directly, and then the swap publishes the store's binding and tells no
	// transport.
	adoptSwappedShell func(transport.PaneShellSwap) error
	// rowBuffers carries the helper's row buffer setting to each spawn
	// (nocx-2v80t.3.36). Nil sends zero, the helper's default.
	rowBuffers *rowBuffers
	lifetime   *sessionLifetimeSetting
	// scrollback is the person's scrollback budget (nocx-zg3k3.10.1): what a
	// pane this opener creates is born with, and what a change fans out to
	// every live session through watchScrollback.
	scrollback *scrollbackSetting
	// environmentEntries is the lane -> downlink registry
	// (environment_entry.go, nocx-2v80t.3.21), bound late for the same
	// reason blockRows is. Nil wires nothing.
	environmentEntries *environmentEntryRegistry
	// lifecycleCursors keeps each pane's lifecycle cursor with its binding
	// (lifecycle_cursor.go, ADR-0077). Nil keeps nothing.
	lifecycleCursors lifecycleCursorStore
	// binder is the store's half of the open order (design §5.2,
	// nocx-oalo1.8.3): the narrow four acts one binding needs — reserve,
	// write, show, clean up — and nothing else. It is deliberately not
	// lifecycleCursors' interface: a cursor is a leg's own business, while a
	// binding is what the order publishes and retires. Nil binds nothing,
	// which is the single-spawn product and every test opener that predates
	// the order.
	binder sessionBinder
	// lifecycleStopping is the coordinator's stopping signal, the same one
	// helperRegistry carries. Nil never stops.
	lifecycleStopping *atomic.Bool
	// noteChildDomainParent records what the composition root needs about the
	// pane it is opened inside: which transport its parent's lifecycle lane
	// rides, WHETHER THAT TRANSPORT IS THIS MACHINE'S, and which session the
	// lane speaks for (nocx-u7uh.11; nocx-8gg8y added the middle fact).
	//
	// THE KIND IS NOT THE SAME FOR BOTH DESTINATIONS THIS OPENER SERVES. A
	// local pane's domains ride the inherited descriptor; a REMOTE one's ride
	// the helper's ssh channel, so no record of this machine's applies to a
	// launch there and the agent launch resolver has to be able to say so.
	// Registering every open as local — which this seam did while it carried no
	// kind — is what made an ssh pane's typed agent answer a local question.
	noteChildDomainParent func(t lifecycle.TransportID, lane lifecycle.LaneID, sid string, local bool)
	// agentNames answers the ENABLED agent set a pane on this machine is born
	// with (nocx-t5e7d): what its shell offers wrappers for. It is a closure
	// rather than a captured list because a record the person edits must reach
	// the NEXT pane, and it is read per spawn for that reason.
	//
	// It travels as a LIST in the spawn request, not as a directory the daemon
	// could read: this machine's helper is built without the release tag, so a
	// profile it resolved itself would be the development one under a release
	// app (proto.SpawnParams.Agents). Nil is a legitimate wiring for a test, and
	// then a pane gets this build's own set.
	agentNames func() []string
	// hostKeys is the coordinator's own record of the fingerprint its
	// verifyHostKey reverse handler judged for a destination, read back
	// after a successful ssh spawn to give the session a fact its wire does
	// not carry (nocx-y6fh7 items 5, 6). Nil is a legitimate wiring for a
	// test that exercises no consumer of HostKeyFingerprint.
	hostKeys *hostKeyObserver
	// modes is the same host record the registry reads, resolved again from
	// the authenticated lease before this opener makes any remote changes.
	modes *hostmode.Store
	// farConnections is the connection source internal/farhelper reads: this
	// opener is where a pane learns its connection id and the resolved
	// destination, and the helper's per-connection events are where the state
	// arrives. Nil is a legitimate wiring for a test and then nothing is fed.
	farConnections *farHelperConnections
	// Each retained client owns a single table subscription. Older daemons
	// need one even when their individual session attachments come and go.
	tableReads                     map[*helperclient.Client]*connectionTableRead
	olderTransport                 map[proto.GenerationID]*helperclient.Client
	lastInstalledTransportInstance string

	mu sync.Mutex
	// installed is what App.Start put on this machine, and dir is the
	// endpoint directory derived from the same home. Both are empty until
	// the install has run; an open before that is the refusal above.
	installed      helperlocal.Installed
	sweptInstalled bool
	dir            string
	// installFailure is WHY Start could not put this machine's generation on
	// disk, when it could not. It is recorded BESIDE the empty install rather
	// than instead of it, and that is the whole of nocx-ie23r.4's install
	// half: the refusal a person meets at the act has to name the concrete
	// error — no space, a directory we may not write, an artifact this build
	// does not carry — and Start is the only place that error exists. A
	// refusal that could only say "not installed" would be naming the
	// category, which the reason field already does.
	installFailure error
	// toolSocketPath is THIS backend's tool endpoint socket, when it is
	// running one — internal/toolendpoint.Endpoint.SocketPath(), handed
	// down by cmd/nocx-server's composition root (nocx-2tesu). Empty is a
	// real, deliberate state (startToolEndpoint answered nil, nil for no
	// authorizer/dispatcher) and not merely "not set yet": a local pane
	// opened while it is empty carries no NOCX_TOOL_SOCKET, which is the
	// soft degrade staying soft — the shell's own refusal text is what a
	// user sees, never a pane pointed at an empty path.
	//
	// It travels on each SPAWN REQUEST and never in the daemon's environment
	// (nocx-50w7p.18). The daemon's endpoint socket is keyed by the
	// generation rather than by a coordinator, so one account's daemon serves
	// several coordinators (D12), and a value handed to it once at its start
	// describes only whichever coordinator started it — a pane opened by
	// another one would reach a backend that never asked for that pane. This
	// process's OWN endpoint is a fact this process knows and the daemon
	// cannot, so it says it per pane.
	toolSocketPath string
	// paneConns maps each pane to the SSH connection it rides, and turns the
	// helper's observations of that connection into what each pane is told
	// (internal/panedriver, design §5.6). It is set at New and never replaced;
	// nil is a wiring for a backend that opens no SSH pane, and then an
	// observation is dropped, which is the truth for a pane nobody can name.
	paneConns *panedriver.Driver
	// orderClock and orderPause are the open order's time and its pause
	// (design §5.2, nocx-oalo1.8.3). They are fields rather than constants for
	// the reason hostconn's clock is injected: a test that must not sleep
	// advances the clock, and "three seconds" is then the test's to decide
	// rather than a timer it races. Nil/zero is the product's own: the process
	// clock and panedriver.DefaultOpenPause.
	orderClock panedriver.Clock
	orderPause time.Duration
	// client is the one connection to the local daemon. Held across panes,
	// dropped when it is lost so the next open redials.
	client *helperclient.Client
	// connectedAt is when the CURRENT client was established, and
	// connectFailure a bounded code for why the last attempt did not. They
	// exist for app.diagnostics (nocx-3an1s.1.8): after the helper is killed
	// the record must say "not connected" and since when, without a path or
	// an error's text.
	connectedAt    time.Time
	connectFailure string
	// reverse is the closed set of ops this coordinator answers when the
	// helper asks it something (helper_reverse.go). It is bound by the
	// composition root once the vault and the ssh client exist, and it is
	// carried into every connection this opener builds — a helper that dials
	// has nobody else to ask.
	reverse *helperclient.ReverseRegistry
	// sshTargets resolves a resolved ssh destination into the value the helper
	// dials (nocx-50w7p.5).
	//
	// IT IS THE COORDINATOR'S HALF AND IT STAYS HERE. Resolution is an alias
	// through ~/.ssh/config, the merging of its defaults, and the credential's
	// own authorization against the endpoint its profile names — and the
	// authorization check in particular belongs to the party that reads the
	// config and holds the binding, which is this process. The helper is handed
	// an address, an account and a REFERENCE to material, and it decides
	// nothing (ssh.WireDestination's own comment).
	//
	// Nil is a legitimate wiring for a server that never opens an ssh pane, and
	// an ssh open on it is a refusal that names this line rather than a dial.
	sshTargets sshTargetResolver

	// reattached is one connection per RE-ATTACHED session (nocx-ie23r.5),
	// keyed by the session it was attached for and carrying the generation its
	// endpoint is named for. It is the local analogue of helperRegistry.hosts:
	// a taken-back session's attachment lives on a connection that cannot be
	// moved, so the pane's screen read has to reach THAT connection — and its
	// daemon, which after an update is not the one this build installed. Held
	// until the coordinator closes (see close), because the connection is what
	// the session's own detach travels over.
	reattached map[session.ID]localSessionConn
	// held is this machine's daemon's own set of sessions — see its doc below
	// for the interval and for why the carrier is not read off the kind.
	held map[session.ID]proto.GenerationID
}

// held is the set of session ids THIS MACHINE'S DAEMON holds — the answer to
// "which helper holds this session" for the one carrier that the remote
// registry cannot answer for (nocx-50w7p.5).
//
// THE INTERVAL, BOTH ENDS NAMED. A session enters when this opener SPAWNS it
// (OpenHosted, for either destination: a remote destination carried by this
// daemon is still this daemon's) or when it RE-ATTACHES it after a restart
// (readoptLocal), and it leaves when the session is RELEASED (Release) — the
// same seam the re-attached connection leaves by, because that is where this
// process stops being the party that holds it.
//
// IT IS DELIBERATELY NOT CLEARED WHEN A CONNECTION DROPS (dropIfLost). A lost
// socket does not end the sessions behind it — the daemon owning them through
// its holder's process is the whole point — so a pane whose coordinator lost
// its socket is still this daemon's, and saying otherwise would turn a session
// that is still running into "no helper holds this".
//
// noteHeld records that this machine's daemon holds a session.
//
// It takes the opener's OWN lock rather than a second one: `held` is the same
// kind of state as `reattached` — which sessions this process has a claim on —
// and two locks over one object is how a deadlock is written.
func (o *localHelperOpener) noteHeld(sid session.ID) {
	o.noteSessionOwner(sid, "")
}

func (o *localHelperOpener) noteSessionOwner(sid session.ID, generation proto.GenerationID) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.held == nil {
		o.held = make(map[session.ID]proto.GenerationID)
	}
	o.held[sid] = generation
}

// forgetHeld drops a session this opener no longer holds, for the one case
// Release cannot cover: the daemon ANSWERED and the session was not in its
// answer, so there is no connection of ours to give up. A stale entry is worse
// than a missing one — the owner would route the pane here for a terminal that
// is gone, and the refusal a person reads would name the wrong helper.
func (o *localHelperOpener) forgetHeld(sid session.ID) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.held, sid)
}

// holds answers whether this machine's daemon holds a session. It is what
// paneScreen.owner asks before it asks the remote registry, and it is the only
// question that routes an ssh pane whose destination is remote.
func (o *localHelperOpener) holds(sid session.ID) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.held[sid]
	return ok
}

// sshTargetResolver turns a host and its connect options into the destination
// this machine's helper dials, or refuses.
//
// It is NARROWER THAN the client that satisfies it, on purpose: the client also
// holds a dialer, and this opener needs the half of it that decides — not the
// half that connects. A seam that named the concrete client would let a later
// edit reach the dialer from here without either side noticing, which is the
// state nocx-50w7p.5 exists to end.
type sshTargetResolver interface {
	ResolveTarget(ctx context.Context, host string, opts ...ssh.ConnectOption) (ssh.DialTarget, error)
}

// setSSHTargets records the destination resolver an ssh open on this machine's
// helper is built from.
//
// It is a SETTER beside installedLocalGeneration for the same reason that one
// is: the composition root wires the opener at New, and the ssh client it
// resolves through is built later in the same function — at a point where the
// vault, the credential resolver and the profile store all exist. A constructor
// argument would force the earlier value to wait on the later one, which is the
// brain method this file keeps trying not to grow.
func (o *localHelperOpener) setSSHTargets(resolver sshTargetResolver) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sshTargets = resolver
}

// paneConnections answers the driver this opener reports connection state
// through, read under the opener's own lock with the rest of its wiring.
func (o *localHelperOpener) paneConnections() *panedriver.Driver {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.paneConns
}

// PaneLifetime is the token of the pane's binding episode as it stands, or zero
// when this pane id has never been bound. A re-adoption captures it BEFORE its
// asynchronous work and every write it makes is fenced against it
// (nocx-btsii) — including a pane that was bound and closed again, which a
// generation-based capture could not tell from one nobody touched.
func (o *localHelperOpener) PaneLifetime(paneID string) uint64 {
	if driver := o.paneConnections(); driver != nil {
		return driver.PaneLifetime(paneID)
	}
	return 0
}

// markTransportUnverified publishes that a re-adopted shell is alive while this
// backend could not confirm what carries it (nocx-btsii). It is the fact that
// takes a spinner away from a shell nobody is dialling; the driver refuses it
// where an authoritative observation of the same session already exists.
func (o *localHelperOpener) markTransportUnverified(paneID string, sess session.Session, captured uint64) bool {
	driver := o.paneConnections()
	if driver == nil || paneID == "" || sess == nil {
		return false
	}
	return driver.MarkTransportUnverified(paneID, string(sess.ID()), string(sess.Identity().InstanceID), captured)
}

// resolveTarget is the read side of the setter above, under the same lock, so a
// caller never holds a nil interface it just checked.
func (o *localHelperOpener) resolveTarget(ctx context.Context, host string, opts ...ssh.ConnectOption) (ssh.DialTarget, error) {
	o.mu.Lock()
	resolver := o.sshTargets
	o.mu.Unlock()
	if resolver == nil {
		return ssh.DialTarget{}, errors.New(
			"open an ssh pane on this machine's helper: no destination resolver is wired",
		)
	}
	return resolver.ResolveTarget(ctx, host, opts...)
}

// resolvePaneTarget consumes the oracle snapshot prepared for this pane open.
func (o *localHelperOpener) resolvePaneTarget(ctx context.Context, cfg session.Config) (ssh.DialTarget, error) {
	if prepared, ok := ctx.Value(openSSHTargetKey{}).(openSSHTarget); ok && prepared.host == cfg.Host {
		return prepared.target, nil
	}
	if snapshot := cfg.Remote.HostConfigSnapshot; snapshot != nil {
		o.mu.Lock()
		resolver, ok := o.sshTargets.(interface {
			ResolveTargetFromConfig(context.Context, string, *ssh.ConnectConfig, *ssh.HostConfig) (ssh.DialTarget, error)
		})
		o.mu.Unlock()
		if !ok {
			return ssh.DialTarget{}, errors.New("this machine's helper has no prepared SSH target resolver")
		}
		return resolver.ResolveTargetFromConfig(ctx, cfg.Host, cfg.Remote, snapshot)
	}
	return o.resolveTarget(ctx, cfg.Host, session.SSHOptionsFromConfig(cfg.Remote)...)
}

type (
	plainSSHBindingKey struct{}
	plainSSHBinding    struct {
		id         string
		generation uint64
	}
)

// readoptFenceKey carries what a re-adoption captured BEFORE it did any work:
// the pane's binding lifetime token, and the session it is taking back
// (nocx-btsii).
//
// IT EXISTS BECAUSE THE BIND IS NOT THE ONLY WRITE. Naming a helper connection
// and binding the pane happen inside one function shared with an ordinary open
// (bindSSHConnection), so the fence has to be a fact about THIS attempt rather
// than a flag on the open — the same shape openSSHTarget and plainSSHBinding
// already have. The driver checks it under its own lock with the write it
// guards, so a new open that took the pane while this attempt was in flight wins
// and the late attempt changes nothing.
type readoptFenceKey struct{}

type readoptFence struct {
	lifetime    uint64
	sessionID   string
	requireFact bool
	done        <-chan struct{}
}

// errPaneMovedOn is the fence's refusal: another open bound this pane while the
// recovery was running, so the shell coming back is not this attempt's to name.
// It is not a failure of the recovery — nothing is left to do and nothing may be
// published — which is why callers do not report it as one.
var errPaneMovedOn = errors.New("the pane was bound to another shell while this recovery ran")

func withReadoptFence(ctx context.Context, fence readoptFence) context.Context {
	return context.WithValue(ctx, readoptFenceKey{}, fence)
}

func (f readoptFence) live(driver *panedriver.Driver, paneID string) bool {
	select {
	case <-f.done:
		return false
	default:
		return driver.PaneLifetime(paneID) == f.lifetime
	}
}

// openSSHTargetKey carries the destination ONE open attempt resolved, so the
// steps of that attempt do not ask ~/.ssh/config the same question again
// (nocx-u0yy1).
//
// The interval is the open itself, both ends in code: it is set by
// hostedOpeners.OpenHosted (or by localHelperOpener.OpenHosted when this
// machine's opener is asked on its own) before anything dials, and it dies with
// the request context when OpenHosted returns. It is never stored on
// ConnectConfig, on a carrier or on the session's own context: a new open is a
// new question, and the configuration may have changed in between.
type openSSHTargetKey struct{}

// openSSHTarget is the snapshot plus the name it was resolved ABOUT. The name
// is the guard: a step that asks about a different host — a jump hop resolved
// by its own name, a pane elsewhere — must not receive this address.
type openSSHTarget struct {
	host   string
	target ssh.DialTarget
}

// withOpenSSHTarget records the destination this open resolved.
func withOpenSSHTarget(ctx context.Context, host string, target ssh.DialTarget) context.Context {
	return context.WithValue(ctx, openSSHTargetKey{}, openSSHTarget{host: host, target: target})
}

// withoutOpenSSHTarget shadows a snapshot for a context that outlives the open
// (the far helper's session context): the value is still present, but of the
// wrong type, so sshTargetFor asks the resolver rather than reusing a
// destination from an attempt that has ended.
func withoutOpenSSHTarget(ctx context.Context) context.Context {
	return context.WithValue(ctx, openSSHTargetKey{}, (*openSSHTarget)(nil))
}

// sshTargetFor answers the destination for host from this open's snapshot,
// when the snapshot was taken about that same host, and otherwise asks the
// resolver the caller would have asked.
//
// It is the ONE lookup every step of one open uses — the pane's spawn, the
// platform probe, the bundle publish, a lane, a proxied channel — because two
// lookups are two answers: the defect this closes is a probe that authenticated
// on the alias's Port and a shell that then dialed 22 (ALX-999/ALX-1005).
func sshTargetFor(
	ctx context.Context,
	resolve func(context.Context, string, ...ssh.ConnectOption) (ssh.DialTarget, error),
	host string,
	opts ...ssh.ConnectOption,
) (ssh.DialTarget, error) {
	if snapshot, ok := ctx.Value(openSSHTargetKey{}).(openSSHTarget); ok && snapshot.host == host {
		return snapshot.target, nil
	}
	return resolve(ctx, host, opts...)
}

// routeDir records the endpoint directory this machine's daemon is reached
// through — endpoint.Dir(home), derived from the same home the rest of the
// composition root uses.
//
// IT IS ITS OWN SETTER, CALLED AT New, and that is a fact about WHEN the two
// halves of the local route become knowable rather than a style choice
// (nocx-ie23r.5). The directory is a fact of the HOME and is known before
// anything is built; the INSTALL is a fact of Start, and the generation it
// produces is what the open route and the pane's own connection need. The ask
// needs only the directory — it dials the generation a binding names, on a
// probe connection that may not start one — and the ask RUNS AT New, where
// reconciliation is. A route whose directory arrived with the install would
// answer `noInventory` for every carried-over local session, which is exactly
// the silence nocx-ie23r.2 exists to end, arriving through the door this bead
// opened.
func (o *localHelperOpener) routeDir(home string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dir = endpoint.Dir(home)
}

// installedLocalGeneration records what Start installed, so the open route can
// reach it. It is a SETTER rather than a constructor argument because the
// install happens at Start and the composition root wires the opener at New:
// the alternative is installing inside New, which is the brain method this
// change is trying not to feed.
func (o *localHelperOpener) installedLocalGeneration(installed helperlocal.Installed) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.installed != installed {
		o.sweptInstalled = false
	}
	o.installed = installed
}

// installFailed records why this machine's generation is NOT on disk, so the
// refusal raised when a person opens a pane can name the concrete error
// instead of only its absence (nocx-ie23r.4). It is called by the same start
// step that calls installedLocalGeneration, and the two are mutually
// exclusive by construction: an install either produced a generation or a
// reason there is none.
func (o *localHelperOpener) installFailed(cause error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.installFailure = cause
}

// setToolSocketPath records this backend's tool endpoint socket, so a pane
// this opener starts can find it (nocx-2tesu). It is a THIRD setter beside
// installedLocalGeneration for the same reason that one is a setter rather
// than a constructor argument, one step further: cmd/nocx-server does not
// know whether it is running a tool endpoint at all until AFTER Start
// returns (starting it needs the app's ToolAuthorizer/ToolDispatcher, which
// Start is what populates), so this fact becomes known later than
// installedLocalGeneration's ever does, and forcing the two through one
// call would make the earlier one wait on the later.
//
// path is empty when this backend is not running an endpoint — see the
// field's own doc for why that is a real state and not "not configured yet".
func (o *localHelperOpener) setToolSocketPath(path string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.toolSocketPath = path
}

// installedHelperBinary answers the executable of the generation Start put on
// THIS machine, or empty when nothing was installed.
//
// It is the second fact a nested child's launch needs, one field beside
// toolEndpoint and for the same reason (nocx-1n56d): a sudo/su child runs on
// this machine, so the MCP adapter its shell execs is this machine's installed
// helper — the SAME path every local pane this machine opens already carries
// (helper/session's LocalSpawner takes it from the daemon's own
// os.Executable). Reading it from this process's environment, which is what
// the builder used to do, names a path that belongs to whoever launched the
// backend rather than to the child being composed: a backend started inside a
// pane inherits that pane's LOCAL path, which is another generation's binary
// (nocx-e2bws).
//
// Read under the opener's own lock, per grant, for the reason the endpoint is:
// the install happens at Start and this builder is wired at New.
func (o *localHelperOpener) installedHelperBinary() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.installed.Binary
}

// toolEndpoint answers the tool socket this backend runs, for the pane about
// to be spawned on it — or empty, which is the state a backend with no tool
// surface is in and not "not configured yet".
//
// It is read under the opener's own lock, and it is read PER PANE on purpose
// (nocx-50w7p.18): the endpoint belongs to the coordinator that opens the
// pane, and this opener serves several panes at once. Handing it to the daemon
// once — which is what a `NOCX_TOOL_SOCKET` in the daemon's own environment
// was — made it a fact about whichever coordinator started that daemon.
// agents is what a pane's shell offers, read per spawn so an edit reaches the
// next pane; nil means this build's own set (see the field's own note).
//
// A SET on the wire, because the helper's own rule refuses a free-form string
// list in any operation's params: such a list is argv, and a helper that takes
// argv is a remote shell (D3, proto.SpawnParams.Agents).
func (o *localHelperOpener) agents() map[string]bool {
	if o.agentNames == nil {
		return nil
	}
	names := o.agentNames()
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

func (o *localHelperOpener) toolEndpoint() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.toolSocketPath
}

// OpenHosted opens a pane on this machine's helper.
//
// TWO KINDS OF DESTINATION ARE THIS OPENER'S, and since nocx-50w7p.5 they are
// the two a session can have. A LOCAL destination is a shell the daemon forks on
// this machine. A REMOTE one is a shell channel on a connection the daemon
// DIALS — `spawn-ssh`, a second op beside `spawn` because every shape on this
// wire is closed, so a destination folded into `spawn` would be a payload an
// older generation REJECTS while a new op is one it answers `unknown_op` to.
//
// That second arm is the owner's invariant made true: there is no ssh connection
// without a helper, so an ssh pane is a pane THIS machine's helper hosts, and the
// coordinator's own dial — the `svc.Open` fallback that used to answer a
// destination no helper claimed — is gone with it. ADR-0057 is why there is no
// third arm: locally there is no Tier A fallback, so a helper that cannot be
// reached is a refusal naming what failed rather than a second way to connect.
//
// It answers selected=false only for a destination that is not this machine's,
// which is now the empty Kind alone. A destination this opener owns is ALWAYS
// its own, including when it cannot be served — see the file header: answering
// "not mine" for a broken helper is exactly the fallback ADR-0057 refuses.
// A helper that retires its last session can close this coordinator's cached
// connection while a new open is arriving. A spawn already admitted is held by
// the helper lifecycle; if retirement wins first, wait for that connection to
// close and make one fresh open against the endpoint. The durable pane claim is
// reused, so an admitted spawn whose reply was lost returns its original
// session rather than creating another one.
func (o *localHelperOpener) OpenHosted(ctx context.Context, cfg session.Config, claim string) (transport.HostedSessionOpen, bool, error) {
	if o == nil || (cfg.Kind != session.KindLocal && cfg.Kind != session.KindRemote) {
		return transport.HostedSessionOpen{}, false, nil
	}
	if cfg.PlainSSH != nil {
		generation := transport.PaneOpeningGeneration(ctx)
		if driver := o.paneConnections(); generation != 0 && driver != nil {
			if ctx.Err() != nil || !driver.SelectPlain(cfg.PaneID, generation, hostconn.PlainReason(cfg.PlainSSHReason)) {
				return transport.HostedSessionOpen{}, true, context.Canceled
			}
			id, selected, ok := driver.PlainBinding(cfg.PaneID, generation)
			if !ok {
				return transport.HostedSessionOpen{}, true, context.Canceled
			}
			if cfg.ProfileMatchAmbiguous {
				driver.NoteAmbiguousProfileMatch(cfg.PaneID, selected)
			}
			transport.BindPaneConnection(ctx, selected)
			ctx = context.WithValue(ctx, plainSSHBindingKey{}, plainSSHBinding{id: id, generation: selected})
		}
		return o.openHostedReusing(ctx, cfg, claim)
	}
	// ONE RESOLUTION FOR THIS WHOLE ATTEMPT (nocx-u0yy1). hostedOpeners has
	// already taken it when this opener was reached through the dispatch; a
	// caller that asked this opener directly has not, and the retry below must
	// not recompute a destination it already knows — a helper instance that
	// retired mid-open is the same machine as the one that answers next.
	if cfg.Kind == session.KindRemote && cfg.Remote != nil {
		if _, ok := ctx.Value(openSSHTargetKey{}).(openSSHTarget); !ok {
			target, err := o.resolvePaneTarget(ctx, cfg)
			if err != nil {
				return transport.HostedSessionOpen{}, true, err
			}
			ctx = withOpenSSHTarget(ctx, cfg.Host, target)
		}
	}
	return o.openHostedReusing(ctx, cfg, claim)
}

// openHostedReusing retries once after a lost helper instance.
func (o *localHelperOpener) openHostedReusing(ctx context.Context, cfg session.Config, claim string) (transport.HostedSessionOpen, bool, error) {
	var retryOwner string
	for attempt := 0; attempt < 2; attempt++ {
		opened, selected, client, err := o.openHostedOnce(ctx, cfg, claim, retryOwner)
		if err == nil || attempt == 1 || !retryableLocalHelperOpen(err) {
			return opened, selected, err
		}
		next, resolveErr := o.resolveSpawnOwner(ctx)
		if resolveErr != nil {
			return transport.HostedSessionOpen{}, true, resolveErr
		}
		if client != nil && string(next.Generation) != client.BuildHash() {
			if !helperDraining(err) {
				return opened, selected, err
			}
			continue
		}
		if client != nil && !helperDraining(err) {
			retryOwner = client.BuildHash()
		}
		if err := o.waitForClientLoss(ctx, client); err != nil {
			return transport.HostedSessionOpen{}, true, fmt.Errorf("wait for the retiring local helper: %w", err)
		}
	}
	return transport.HostedSessionOpen{}, true, errors.New("local helper open retry exhausted")
}

func (o *localHelperOpener) hostedSpawn(c *helperclient.Client) hostedSpawn {
	return hostedSpawn{
		client: c, registry: o.registry,
		lifecycle: o.kernel, loss: o.lifecycleLoss,
		reserveLifecycleLane: o.reserveLifecycleLane, abandonLifecycleLane: o.abandonLifecycleLane,
		publishScreen:      o.publishScreen,
		publishEffect:      o.publishEffect,
		blockRows:          o.blockRows,
		environmentEntries: o.environmentEntries,
		cursors:            o.lifecycleCursors,
		stopping:           o.lifecycleStopping,
		// The handshake bound, stated here rather than left to the adapter:
		// how long a shell may take to prove itself before the pane falls
		// back to a conventional terminal is a product decision, and this is
		// the composition root.
		helloTimeout: lifecycle.HelloTimeout,
		log:          o.log,
	}
}

func (o *localHelperOpener) openHostedOnce(ctx context.Context, cfg session.Config, claim, retryOwner string) (transport.HostedSessionOpen, bool, *helperclient.Client, error) {
	if o == nil || (cfg.Kind != session.KindLocal && cfg.Kind != session.KindRemote) {
		return transport.HostedSessionOpen{}, false, nil, nil
	}
	if o.registry == nil {
		return transport.HostedSessionOpen{}, true, nil, errors.New("local helper opener has no session registry")
	}
	c, generation, err := o.connect(ctx)
	if err != nil {
		return transport.HostedSessionOpen{}, true, nil, err
	}
	if retryOwner != "" && retryOwner != generation {
		return transport.HostedSessionOpen{}, true, nil, fmt.Errorf("the previous open lost its answer before the helper changed: %w", helperclient.ErrLost)
	}
	spawn := o.hostedSpawn(c)
	var res hostedSpawnResult
	if cfg.PlainSSH != nil {
		spawn.lifecycle = nil
		spawn.claimKey = claim
		spawn.writeClaim = func(ctx context.Context) error {
			return o.writeSpawnClaim(ctx, cfg, generation, claim)
		}
		res, err = spawn.run(ctx, cfg, func(ctx context.Context, _ *proto.LifecycleLaunch) (helperclient.SessionEntry, error) {
			return c.Spawn(ctx, proto.SpawnParams{
				PlainSSH: cfg.PlainSSH, Cols: cfg.Cols, Rows: cfg.Rows,
				XPixel: cfg.XPixel, YPixel: cfg.YPixel, IdempotencyKey: claim,
				RowBufferBytes: o.rowBuffers.helperBytes(), SessionIdleDays: o.lifetime.daysPtr(),
				ScrollbackLines: o.scrollback.linesPtr(),
			})
		})
		if binding, ok := ctx.Value(plainSSHBindingKey{}).(plainSSHBinding); ok {
			res.ConnectionID, res.BindingGeneration = binding.id, binding.generation
		}
	} else if cfg.Kind == session.KindRemote {
		res, err = o.openSSH(ctx, spawn, cfg, claim, generation)
	} else {
		if cfg.ShellInput {
			// Without a lifecycle lane the existing shell startup keeps its
			// visible prompt, and the grid owns all input from the first key.
			spawn.lifecycle = nil
		}
		// The shell, the argv and the environment are all the daemon's: D3
		// refuses any op whose params carry a free-form []string, and the helper
		// resolves the login shell through the same internal/loginshell this
		// coordinator used to ask. The shell-integration activation environment
		// travels with it: LocalSpawner renders NOCX_SHELL_INTEGRATION,
		// NOCX_PROMPT_MODE and NOCX_SESSION_ID into the script it hands the
		// shell on an inherited descriptor, which is where an integrated shell
		// has always exported them from.
		spawn.claimKey = claim
		spawn.writeClaim = func(ctx context.Context) error {
			return o.writeSpawnClaim(ctx, cfg, generation, claim)
		}
		res, err = spawn.run(ctx, cfg, func(ctx context.Context, life *proto.LifecycleLaunch) (helperclient.SessionEntry, error) {
			return c.Spawn(ctx, proto.SpawnParams{
				Cwd: cfg.Cwd, Cols: cfg.Cols, Rows: cfg.Rows,
				XPixel: cfg.XPixel, YPixel: cfg.YPixel,
				Lifecycle:      life,
				IdempotencyKey: claim,
				// The person's row buffer setting, as it reads now: a
				// changed value applies to the next pane (nocx-2v80t.3.36).
				RowBufferBytes:  o.rowBuffers.helperBytes(),
				SessionIdleDays: o.lifetime.daysPtr(),
				// The person's scrollback budget, as it reads now
				// (nocx-zg3k3.10.1): the budget a pane is born with, while a
				// change reaches the panes already running through the watch.
				ScrollbackLines: o.scrollback.linesPtr(),
				// THIS backend's own tool endpoint, carried per pane
				// (nocx-50w7p.18): the pane's tools belong to the coordinator
				// that opened it, and the daemon cannot know which of its
				// callers that is. Empty when this backend runs none, and the
				// pane then renders no NOCX_TOOL_SOCKET at all — the soft
				// degrade, stated above.
				AgentToolEndpoint: o.toolEndpoint(),
				// The agents this pane's shell wraps (nocx-t5e7d), read now:
				// the record's answer, carried as a list. This is a pane on
				// THIS machine, so its shell is the embedded local tier.
				Agents: o.agents(),
			})
		})
	}
	if err != nil {
		o.dropIfLost(c)
		return transport.HostedSessionOpen{}, true, c, fmt.Errorf("open a pane on this machine's helper: %w", err)
	}
	sid := res.Session.ID()
	// The shell exists now, and the pane's head learns its session id on the
	// same notification that has been telling it about the connection all
	// along (design §5.6). It is a separate observation rather than a field
	// repeated on every later one: a state that did not change must not look
	// like one that did.
	if cfg.PaneID != "" && res.ConnectionID != "" {
		if driver := o.paneConnections(); driver != nil {
			driver.AdoptSession(cfg.PaneID, res.ConnectionID, string(sid), string(res.Session.Identity().InstanceID), res.BindingGeneration)
		}
	}
	// Adoption transferred the shell to the registry, but no pane owns it
	// until this open succeeds. A later refusal ends that ownership; Close
	// would only detach and strand both the registry entry and helper budget.
	rollback := func() {
		if res.AbortLifecycle != nil {
			res.AbortLifecycle()
		}
		if err := o.registry.EndSession(sid); err != nil {
			log.From(ctx).Error("failed local pane could not end its helper session",
				"session", string(sid), "error", err)
		}
	}
	// THE THREE THINGS THAT ARE ABOUT A PROCESS ON THIS MACHINE ARE LOCAL ONLY,
	// and the launch record is what says so: a remote session's branch has no
	// pid and no pgid key AT ALL, because pid 0 — the only value left if a record
	// insisted on carrying one — is the kernel scheduler, and a reader that
	// trusted it would ask the OS about a process this machine never started
	// (helper/proto's launch union; D10's "the launch record is the authority").
	//
	// So the pid is recorded, the shell replacement is watched, and the
	// integration axis is filled in only for a launch that has one. The
	// integration axis is not merely skipped for a remote pane, it is left EMPTY,
	// which on that axis is "do not register" and is exactly right: a remote
	// session's launch-time refusal is the ssh channel's own answer, and
	// registerRemoteIntegration reads it there rather than from here
	// (transport.HostedSessionOpen's own comment).
	remote := res.Entry.RemoteLaunch
	shell := ""
	shellVersion := ""
	var (
		status string
		reason ssh.RefusalReason
	)
	if remote != nil {
		shell, shellVersion, status, reason = remoteIntegrationFacts(cfg, res)
	} else {
		// THE LOCAL BRANCH IS PRESENT EXACTLY WHEN THE PROCESS IS ON THIS
		// MACHINE (nocx-s8mfn): the union carries one branch and the other is
		// absent rather than zero-filled, so a session that described no
		// process at all is a broken answer and is refused by name rather than
		// recorded as a pid of 0.
		launch := res.Entry.Launch
		if launch == nil {
			rollback()
			return transport.HostedSessionOpen{}, true, c, fmt.Errorf(
				"this machine's helper reported no launch record for session %s", sid,
			)
		}
		shell = launch.Shell
		shellVersion = launch.ShellVersion
		if err := o.registry.RecordOwnedProcessPID(sid, launch.Pid); err != nil {
			rollback()
			return transport.HostedSessionOpen{}, true, c, fmt.Errorf("recording local helper launch pid: %w", err)
		}
		if cfg.PlainSSH == nil && !cfg.ShellInput {
			status, reason = localIntegrationStatus(launch, res.LifecycleLane)
			o.watchForReplacement(res.Session, launch.Pid, shell)
		}
	}
	if res.LifecycleLane != "" && o.noteChildDomainParent != nil {
		o.noteChildDomainParent(res.LifecycleTransport, res.LifecycleLane, string(sid), remote == nil)
	}
	out := transport.HostedSessionOpen{
		Session: res.Session,
		// Host and Account are the DESTINATION, and their emptiness is the
		// distinction the readopt pass reads (nocx-ie23r.2, nocx-50w7p.5).
		//
		// A LOCAL launch leaves them empty: Generation says which id space the
		// session belongs to, which is true and is what a verdict needs, and the
		// rest of the route back is a socket this machine dials rather than a
		// saved connection. Filling them in with this machine's name would be
		// inventing a route readopt would then try to resolve as a profile.
		//
		// A REMOTE launch names them, because for that session they are the
		// destination and not this machine — the far host the helper's own launch
		// record echoed, and the account it authenticated as. They are taken from
		// THE HELPER'S RECORD rather than from cfg, which is the difference
		// between what this coordinator asked for and what the daemon actually
		// dialed.
		Generation:              generation,
		LifecycleLane:           res.LifecycleLane,
		StartLifecycle:          res.StartLifecycle,
		AbortLifecycle:          res.AbortLifecycle,
		DetachLifecycle:         res.DetachLifecycle,
		ObserveOutputHoles:      res.ObserveOutputHoles,
		IntegrationShell:        shell,
		IntegrationShellVersion: shellVersion,
		IntegrationStatus:       status,
		IntegrationReason:       reason,
		ConventionalInput:       cfg.ShellInput,
		// The bundle's own outcome, and it is NOT part of the integration axis
		// above (nocx-1kejz.4): a session whose copy did not land may still
		// integrate from a generation already on the far side, so what the
		// axis answers is still unknown at this point. The transport carries
		// this to the pane as its own fact, which is why it rides beside the
		// axis rather than inside it.
		PublishFailure: res.PublishFailure,
		// THE ORDER'S ACCEPTANCE AND ITS BINDING. The first shown shell is
		// hidden until the transport commits this answer, and the generation
		// is what lets a refused open end its own order rather than a newer
		// one (nocx-oalo1.8.8).
		AcceptFirst:       res.AcceptFirst,
		BindingGeneration: res.BindingGeneration,
		Claim:             res.Claim,
	}
	if remote != nil {
		out.Host = remote.Host
		out.Account = remote.User
	}
	// THE SESSION ENTERS THIS DAEMON'S SET (nocx-50w7p.5). It is noted for
	// BOTH destinations, because the set answers "who holds this terminal" and
	// this daemon does — whether the process inside is a PTY it forked here or
	// a shell channel it dialed. That is exactly the fact paneScreen.owner
	// cannot read off the session's kind.
	o.trackHeldSession(res.Session, proto.GenerationID(res.Entry.HostSessionID.Generation))
	return out, true, c, nil
}

func (o *localHelperOpener) trackHeldSession(sess session.Session, generation proto.GenerationID) {
	sid := sess.ID()
	o.noteSessionOwner(sid, generation)
	// THE OTHER END OF THE SET, for a session that ENDS (nocx-50w7p.5). The
	// daemon reports the process's own end on the session, and an owner that
	// went on routing to it would be pointing at a terminal that is gone. It is
	// the shape watchForReplacement already uses on the local half — one
	// goroutine that ends with the session it watches, which is why a pane
	// costs one of these whether it is local or remote — and it is started for
	// BOTH destinations, because the remote one has no shell replacement to
	// watch and would otherwise have nothing observing its end at all.
	//
	// A LOST CONNECTION IS NOT THIS, and nothing is cleared when the socket
	// drops (dropIfLost): the daemon still holds the sessions behind it, which
	// is the whole reason a replacement can take them back.
	//
	// It deliberately does not select on the caller's context: an open's
	// context ends when the request that asked for the pane does, and a watcher
	// that stopped there would forget a session that is still running.
	go func() {
		<-sess.Done()
		o.forgetHeld(sid)
	}()
}

// paneAuthRejection is the sentence a person reads when the far host has
// refused every credential this open offered it (nocx-1ebrs.44).
//
// What it replaces is the helper's own classified chain — "ssh authentication
// failed for u@h: ssh: unable to authenticate, attempted methods [none
// publickey], no supported methods remain" — which is the far side's accounting
// of its handshake and names nothing a person can do. The raw chain is kept in
// the log beside it, which is where a report quotes the fingerprints from.
//
// AND IT NAMES THE CREDENTIAL (ALX-3630). A generic "the password or key it was
// offered" left the owner unable to tell a wrong secret from a broken client:
// his profile's Vault secret held a key the host authorises for another
// account, and nothing on screen said which credential was tried. The
// credential is read from the config this open was built with, through the
// ladder's own arm (ssh.ConnectConfig.DialCredential → Describe), so one
// sentence covers every method and no second switch over the auth fields has
// to exist. The `Open with plain ssh` pointer is the other half: that action
// runs the system's ssh, which signs with the machine's own keys.
//
// The answer is TYPED, not a bare sentence: ssh.ErrAuthRejected is the error
// nocx-1ebrs.18's rule reads ("can another attempt possibly succeed" — no),
// and carrying the sentence as its Reason keeps both halves on one value —
// a caller that must tell a definitive rejection from a transient failure
// still can (TestASSHPaneWhoseCredentialTheServerRefusesAuthenticatesOnce),
// and the person still reads a sentence they can act on. The refusal is
// otherwise unchanged at every other consumer: the retry rules still hold,
// and the host-key evidence still reaches its sheet
// (hostKeyErrorFromHelperRefusal runs first at the spawn).
//
// AND IT NAMES THE STEP, which is not always the destination (ALX-3630
// review): a probe dials every hop of the route, so the credential a server
// refused can be a bastion's, and "for dev@web — the password stored in the
// Vault was not accepted" sends somebody to check a profile the server never
// saw. The refused step arrives on the typed error (ErrAuthRejected.Jump, or
// ErrAuthFailed's own endpoint) and its credential words come from that hop's
// own facts (RouteStep.Credential), so one sentence covers a route of any
// length and no call site has to pass the step by hand.
func paneAuthRejection(ctx context.Context, cfg *ssh.ConnectConfig, user, host string, err error) error {
	// THE REFUSAL MAY BELONG TO A HOP OF THE ROUTE. A probe dials every step
	// (resolveRoute), and a bastion that would not take its password is not the
	// destination: naming the destination there sends a person to check a
	// profile the server never refused (ALX-3630 review). The refused step is
	// the dial's own answer, so it wins over the caller's destination.
	step, isJump := refusedRouteStep(cfg, err)
	if step.Host != "" {
		host = step.Host
		if step.User != "" {
			user = step.User
		}
	}
	credential, check := credentialWords(cfg)
	where := ""
	if isJump {
		credential, check = step.Credential.Describe()
		where = fmt.Sprintf(", %s of this route", jumpHostWords(step.Jump))
	}
	log.From(ctx).Warn("ssh pane: the server rejected every credential this open offered",
		"host", host, "user", user, "jump", step.Jump, "credential", credential, "error", err)
	return &ssh.ErrAuthRejected{
		Host: host,
		User: user,
		Jump: step.Jump,
		Reason: fmt.Sprintf(
			"the server rejected the sign-in for %s@%s%s — %s was not accepted; check %s, then try again, or use Open with plain ssh",
			user, host, where, credential, check,
		),
	}
}

// refusedRouteStep answers the step of the route a refusal is about: the one
// the error names, when it names one, and otherwise the destination the caller
// passed in.
//
// It reads the identity off the typed errors this package already switches on
// rather than off the sentence — a hop's name is not something to parse out of
// "ssh authentication failed for dev@bastion".
func refusedRouteStep(cfg *ssh.ConnectConfig, err error) (ssh.RouteStep, bool) {
	user, host, jump := "", "", 0
	var rejected *ssh.ErrAuthRejected
	var failed *ssh.ErrAuthFailed
	switch {
	case errors.As(err, &rejected):
		user, host, jump = rejected.User, rejected.Host, rejected.Jump
	case errors.As(err, &failed):
		user, host, jump = failed.User, failed.Host, failed.Jump
	}
	if host == "" {
		return ssh.RouteStep{}, false
	}
	step, ok := cfg.JumpStep(jump)
	if !ok {
		// A hop the route no longer names — or the destination, which is not a
		// RouteStep: its credential words are the config's own.
		return ssh.RouteStep{Host: host, User: user}, false
	}
	if step.User == "" {
		step.User = user
	}
	return step, true
}

// jumpHostWords names a hop's position in the words a person reads. One owner
// for the phrasing, so the log line and the sentence cannot disagree about
// which host is meant.
func jumpHostWords(jump int) string {
	switch jump {
	case 1:
		return "the first jump host"
	case 2:
		return "the second jump host"
	case 3:
		return "the third jump host"
	}
	return fmt.Sprintf("jump host %d", jump)
}

// credentialWords is what a refused sign-in calls the credential it offered,
// and the one place an absent config degrades: an open built without one cannot
// say which method it tried, and naming a method it never used would be worse
// than saying nothing.
func credentialWords(cfg *ssh.ConnectConfig) (credential, check string) {
	if cfg == nil {
		return "the credential this connection uses", "the credential and the account"
	}
	return cfg.DialCredential().Describe()
}

// remoteIntegrationFacts answers, for a remote shell, what the integration axis
// reads and which shell it names.
//
// ONE OWNER, TWO CALLERS (AD-8). An ordinary open reports these as part of its
// answer, and a quiet swap's winner enters the axis through this same function
// (swapPaneShell below): both shells were spawned by the same hostedSpawn.run,
// and nobody but this opener saw which binary the daemon started. Deriving the
// facts twice is how a swapped pane would end up on an axis entry that
// disagrees with the one its own open answered with.
//
// THE ORDER SAW THE DOMAIN GO LIVE BEFORE THE OPEN ANSWERED is the
// `IntegrationProved` arm: the kernel's prompt_ready is the same fact the axis
// consumes, and it was published while the pane's lane had no session to route
// to, so `starting` would make a working, integrated pane wait out the startup
// bound and then read as conventional.
func remoteIntegrationFacts(cfg session.Config, res hostedSpawnResult) (shell, shellVersion, status string, reason ssh.RefusalReason) {
	remote := res.Entry.RemoteLaunch
	if remote == nil {
		return "", "", "", ssh.ReasonNone
	}
	shell = remote.Shell
	if shell == "" && cfg.Remote != nil {
		shell = string(cfg.Remote.Shell)
	}
	if shell == "" {
		shell = "unknown"
	}
	switch {
	case res.IntegrationProved:
		return shell, "", transport.IntegrationIntegrated, ssh.ReasonNone
	case res.IntegrationReason != ssh.ReasonNone:
		return shell, "", transport.IntegrationConventional, res.IntegrationReason
	}
	return shell, "", "", ssh.ReasonNone
}

func (o *localHelperOpener) localSwappedShell(cfg session.Config, res hostedSpawnResult) transport.HostedSessionOpen {
	sid := res.Session.ID()
	// THE SET THAT ANSWERS "WHO HOLDS THIS TERMINAL" (nocx-50w7p.5): the winner
	// was hidden while it raced, so nothing had noted it yet, and a screen read
	// or an inventory after the swap must find it by the same predicate as the
	// shell it replaced.
	o.noteSessionOwner(sid, proto.GenerationID(res.Entry.HostSessionID.Generation))
	if res.LifecycleLane != "" && o.noteChildDomainParent != nil {
		o.noteChildDomainParent(res.LifecycleTransport, res.LifecycleLane, string(sid), false)
	}
	shell, shellVersion, status, reason := remoteIntegrationFacts(cfg, res)
	hosted := transport.HostedSessionOpen{
		Session:                 res.Session,
		Generation:              res.Entry.HostSessionID.Generation,
		LifecycleLane:           res.LifecycleLane,
		StartLifecycle:          res.StartLifecycle,
		AbortLifecycle:          res.AbortLifecycle,
		DetachLifecycle:         res.DetachLifecycle,
		ObserveOutputHoles:      res.ObserveOutputHoles,
		IntegrationShell:        shell,
		IntegrationShellVersion: shellVersion,
		IntegrationStatus:       status,
		IntegrationReason:       reason,
		PublishFailure:          res.PublishFailure,
	}
	if cfg.Remote != nil {
		hosted.Host = cfg.Host
		hosted.Account = cfg.Remote.User
	}
	return hosted
}

// swapPaneShell hands the transport the shell a quiet swap has just made the
// pane's (design §5.2, nocx-oalo1.8.8).
//
// THE TRANSPORT'S HALF COMES BEFORE THE STORE'S, and the order is the point
// (ALX-2156 §2): the winner's receiver, output pump, exit monitor, lifecycle
// lane and integration axis have to exist before anything publishes its id, or
// the renderer adopts a session this process cannot serve and the pane sits on
// its startup composer.
//
// NOTHING HERE IS A SECOND ADOPTION. The order adopted the shell through the
// same hostedSpawn.run every hosted pane uses; what this adds is the facts the
// transport would otherwise only have learned from an open answer that never
// mentioned this session. A nil hook is a build or a test with no transport
// watching, and the swap then publishes the store's binding alone.
func (o *localHelperOpener) swapPaneShell(ctx context.Context, cfg session.Config, shown session.ID,
	connectionID string, generation uint64,
	commit func(func() error) (func(), bool, error),
	store func(context.Context, string, string, string) error, reveal func() error,
	hosted transport.HostedSessionOpen,
) error {
	if hosted.Session == nil {
		return nil
	}
	sid := hosted.Session.ID()
	if o.adoptSwappedShell == nil {
		// NO TRANSPORT IS WATCHING (a backend with none wired, or a test that
		// wired only the opener). The commit is still one act: the driver's
		// conditional adoption runs the store transaction inside it and the
		// winner is revealed after it, which is the same order the transport
		// enforces when it is present.
		if commit == nil {
			return fmt.Errorf("hand the proved shell to the transport: no pane driver is wired")
		}
		emit, ok, err := commit(func() error {
			if store == nil {
				return nil
			}
			return store(ctx, cfg.PaneID, string(shown), string(sid))
		})
		if err != nil {
			return fmt.Errorf("hand the proved shell to the transport: %w", err)
		}
		if !ok {
			return fmt.Errorf("hand the proved shell to the transport: the pane no longer shows %s", shown)
		}
		if reveal != nil {
			if rerr := reveal(); rerr != nil {
				emit()
				return fmt.Errorf("hand the proved shell to the transport: %w", rerr)
			}
		}
		emit()
		return nil
	}
	swap := transport.PaneShellSwap{
		PaneID: cfg.PaneID, Shown: shown, Hosted: hosted,
		ConnectionID: connectionID, BindingGeneration: generation,
		Commit: commit, Store: store, Reveal: reveal,
	}
	if err := o.adoptSwappedShell(swap); err != nil {
		return fmt.Errorf("hand the proved shell to the transport: %w", err)
	}
	return nil
}

// openSSH hosts an ssh pane on this machine's helper: the daemon dials the far
// host and the session's process is the shell channel it opens (nocx-50w7p.5).
//
// # The division this function is
//
// The DESTINATION IS RESOLVED HERE AND DIALED THERE. This half contributes the
// two things a helper may not decide for itself: the ADDRESS — an alias through
// ~/.ssh/config, merged with that config's own defaults — and the
// AUTHORIZATION, because a linked credential may only be spent on the endpoint
// its profile names and this process is the party holding that binding. What
// crosses is an address, an account and a REFERENCE to material, so the helper
// holds no secret at rest and cannot dial what this coordinator has not
// authorised (ssh.WireDestination's own comment, which is one conversion rather
// than a copy per consumer).
//
// # Why the claim rides this spawn
//
// L7's rule is that a pane's claim is durable BEFORE the first irreversible
// effect, and the effect here is a shell on somebody else's machine. A
// coordinator that dies between this spawn and the binding it writes leaves a
// claim naming a session nothing recorded, and the repeat passes the SAME key
// so the helper answers with the session the first attempt made instead of
// forking a second far shell (proto.SSHSpawnParams' comment on the field). That
// is why the key is a parameter rather than minted below, and why the empty
// string is not passed: an open with no claim is an open owed no promise.
func (o *localHelperOpener) openSSH(ctx context.Context, spawn hostedSpawn, cfg session.Config, claim, helperGeneration string) (_ hostedSpawnResult, err error) {
	if cfg.Remote == nil {
		// Unreachable from the wire — resolveRemote builds this before Kind is
		// set to Remote — and named rather than panicked on, because the two
		// facts are written by different statements in different files.
		return hostedSpawnResult{}, errors.New("open an ssh pane on this machine's helper: the config carries no destination")
	}
	target, err := sshTargetFor(ctx, o.resolveTarget, cfg.Host, session.SSHOptionsFromConfig(cfg.Remote)...)
	if err != nil {
		return hostedSpawnResult{}, fmt.Errorf("resolve the ssh pane's destination: %w", err)
	}
	// A pane a person opened may stop and ask a question about a key the
	// configuration names (ADR-zb1e12cx). The record lives for exactly this
	// attempt: a background reconnect dials with none open.
	attemptID, endAttempt := o.attempts.begin(ctx, target)
	defer endAttempt()
	binding, err := o.bindSSHConnection(ctx, cfg, spawn.client, target)
	if err != nil {
		return hostedSpawnResult{}, err
	}
	defer func() {
		if isLocalNetworkDialRefusal(err) {
			releaseProvisionalSSHBinding(ctx, binding, cfg.PaneID)
			err = localNetworkOpenRefusal(ctx)
		}
	}()
	connectionID, bindingGeneration := binding.connectionID, binding.generation
	// THE GENERATION THE LAUNCH NAMES HAS TO BE ON THE FAR SIDE BEFORE THE
	// LAUNCH IS ASKED FOR (nocx-50w7p.21).
	//
	// A helper-hosted ssh pane runs the SCRIPT carrier: the daemon builds
	// stage-1 and a start command that execs `$HOME/.nocx/launch`, and the far
	// shell's own first check is `[ -x "$HOME/.nocx/launch" ]` — which is a
	// fact only a PUBLISH creates. Until this line nothing published for this
	// route: the trigger lived in RealClient.Connect's startPublish, and that
	// whole dial half is compiled out of a coordinator built without
	// nocx_local_ssh (ssh_real_dial.go). So the bundle was never written, the
	// far side refused the generation, and the pane degraded to a conventional
	// terminal with a hello-timeout — the defect measured by the epic's e2e
	// (nocx-50w7p.21).
	//
	// IT IS SEQUENCED BEFORE THE SPAWN, NOT CONCURRENT WITH IT, and the
	// ordering is the design's rather than a preference: §6.1's barrier (steps
	// 4-5) exists so stage-1 cannot re-prove a generation while the write is
	// still in flight, and the party that would wait here is the DAEMON, which
	// has no gate to wait on — spawn_ssh.go says exactly that where it builds
	// its bootstrap plan with `Ordered` nil. What this call does is make that
	// honest: by the time the spawn op is sent, the publish has reached its
	// terminal outcome. The cost is on a wall-clock that only starts when the
	// shell exists, so it takes nothing from the far side's bootstrap budget.
	//
	// The FAILURE IS NOT A REFUSAL (design §6.1 step 5, §6.4): a publish that
	// could not commit leaves any generation already there byte-identical, so
	// the pane still opens and the far side decides for itself. It is not
	// reported as this open's error, because ADR-0004 makes an ordinary usable
	// terminal the one thing no failure path may suppress.
	//
	// AND IT IS NOT SILENT EITHER (nocx-1kejz.4). The design's rule is that a
	// failed publish decides nothing about the session — it is not a refusal —
	// and that was read as "so the person need not be told", with a single
	// slog line as the whole of the record. That is the soft degrade
	// AGENTS.md refuses by name. So the cause is logged AND its classified
	// reason rides the open's result out to the pane, which states what was
	// not delivered and what the tab is doing instead; the design's ordering
	// and its degrade are both untouched, because telling somebody about an
	// outcome is not the same act as letting that outcome decide validity.
	//
	// KEEP THE CONNECTION ALIVE ACROSS THE PUBLISH AND THE SPAWN
	// (nocx-xn63t.6.6). publishForPane's own reference is acquired and
	// released entirely inside EnsureInstalledRemote (helper_publish.go's
	// PublishBundle: "the lease is acquired first and released last" is a
	// promise about ITS OWN two ops, not about what comes after it), and the
	// spawn below acquires ITS OWN, separate reference a moment later
	// (sshsvc.Service.OpenShell's acquirePooled). Nothing bridged the two, so
	// the publish's last reference dropped the pool's refcount to zero and
	// the helper closed the connection (probeLease.end) before the spawn ever
	// asked for one: a destination resolving no stored credential
	// authenticates TWICE for what is one person's one "Connect" click, and
	// the SECOND ask has nobody left to answer it — measured as
	// e2e/connection-password.spec.ts's first-open case leaving a "Password
	// for {profile}" prompt standing forever after the first one is
	// answered. Held here, before either side acquires its own, and released
	// only once the spawn has had the chance to acquire its own (or failed
	// to), so the publish's lease and the spawn's channel land on the SAME
	// connection — which is what this file's own header and
	// helper_publish.go's already claim happens ("one authentication for one
	// machine") and what the shared pool key (AD-4) exists for.
	var authenticatedFingerprint string
	var integrationReason ssh.RefusalReason
	if remote := cfg.Remote; integrationReason == ssh.ReasonNone && remote != nil && (o.modes != nil ||
		(remote.RemoteInstaller != nil && hostmode.Mode(remote.IntegrationMode).DeliversScripts())) {
		endHold := diagnostics.Stage(ctx, diagnostics.StageHold)
		hold, herr := o.holdConnection(ctx, target, attemptID)
		endHold(herr)
		if herr == nil {
			authenticatedFingerprint = hold.Fingerprint()
		}
		if o.modes != nil {
			// Only an authenticated lease identifies the host whose mode may
			// authorise publication and launch. A failed hold or missing key
			// must not reuse another acceptable key's answer.
			mode := hostmode.Raw
			probed, _ := ctx.Value(sshIntegrationModeFingerprintKey{}).(string)
			switch {
			case authenticatedFingerprint == "":
				integrationReason = ssh.ReasonHostKeyUnconfirmed
			case probed == "":
				mode = hostModeFor(o.modes, authenticatedFingerprint)
			case probed == authenticatedFingerprint:
				mode = hostmode.Mode(remote.IntegrationMode)
			default:
				integrationReason = ssh.ReasonHostKeyUnconfirmed
			}
			remote.IntegrationMode = string(mode)
		}
		if herr != nil {
			var khErr *ssh.ErrKnownHostsParse
			if isLocalNetworkDialRefusal(herr) || errors.As(herr, &khErr) {
				return hostedSpawnResult{}, herr
			}
			// A DEFINITIVE REJECTION IS THE ANSWER, NOT A SETBACK
			// (nocx-1ebrs.18). The hold is an optimisation, so every failure
			// that might still be recovered below is only a warning — but a
			// server that has REFUSED the credential will refuse the publish's
			// lease and the spawn's channel too, and each of those is another
			// handshake with the same wrong answer. That is how one click
			// became five failed authentication rounds on the far host's own
			// journal, which on a host running fail2ban, MaxAuthTries or
			// pam_faillock is how a person locks themselves out of their own
			// machine. So it is reported here, once, and nothing below is
			// tried: `no supported methods remain` is the server saying stop.
			if definitiveAuthRejection(herr) {
				return hostedSpawnResult{}, fmt.Errorf(
					"open an ssh pane on this machine's helper: %w",
					paneAuthRejection(ctx, cfg.Remote, target.User, target.Host, herr),
				)
			}
			if o.log != nil {
				o.log.Warn("ssh pane: could not hold the connection across the publish; the spawn may re-authenticate",
					"host", cfg.Host, "error", herr)
			}
		} else {
			defer func() { _ = hold.Close() }()
		}
	}
	// The launch preference is per shell. Keep the host's delivery policy
	// for consent and future opens, even when this shell uses native input.
	launchMode := hostmode.Mode(cfg.Remote.IntegrationMode)
	if cfg.ShellInput {
		launchMode = hostmode.Raw
	}
	if !launchMode.DeliversScripts() {
		spawn.lifecycle = nil
	}
	// WHAT THE PERSON IS TOLD WHEN THE COPY DID NOT LAND (nocx-1kejz.4).
	//
	// The reason is taken HERE, at the branch that already had to decide
	// whether this was a refusal or a degrade, and it rides the result out to
	// the pane. Before it, the failure had exactly one destination — the log
	// line below — and a person got a tab that behaved as though delivery had
	// been configured while nocx knew it had not: the soft degrade AGENTS.md
	// refuses, drawn by us.
	//
	// It is a REASON and never the error's text. A publish failure is an SFTP
	// status code and a path, which is meaningful in a log and meaningless in
	// a pane (nocx-viil), so the chain stays in the log line below and the
	// vocabulary in internal/shellintegration is what crosses.
	publishFailure := shellintegration.PublishFailureNone
	endPublish := diagnostics.Stage(ctx, diagnostics.StagePublish)
	cfg.Remote.HostKeyFingerprint = authenticatedFingerprint
	o.recordConfirmedConnection(connectionID, target, authenticatedFingerprint)
	var perr error
	if !cfg.ShellInput {
		perr = o.publishForPane(ctx, cfg)
	}
	endPublish(perr)
	if perr != nil {
		var khErr *ssh.ErrKnownHostsParse
		if isLocalNetworkDialRefusal(perr) || errors.As(perr, &khErr) {
			return hostedSpawnResult{}, perr
		}
		if hostKeyPinMismatch(perr) {
			authenticatedFingerprint = ""
			cfg.Remote.HostKeyFingerprint = ""
			cfg.Remote.IntegrationMode = string(hostmode.Raw)
			launchMode = hostmode.Raw
			integrationReason = ssh.ReasonHostKeyUnconfirmed
			spawn.lifecycle = nil
		}
		// AND A FAILED PUBLISH NEVER COSTS A SECOND AUTHENTICATION.
		//
		// A publish that failed on a connection which is UP — the far side
		// named no home, the bundle would not commit, the sftp subsystem is
		// absent — is the case below: the pane degrades to a conventional
		// shell, which ADR-0004 and §6.1 step 5 make the one thing no failure
		// path may suppress, and no credential is offered again because the
		// pooled connection the spawn inherits is already authenticated.
		//
		// A publish that failed because the SERVER REFUSED THE CREDENTIAL is
		// the other case, and it is not a publish failure at all: there is no
		// authenticated connection to degrade onto, and the spawn that follows
		// would authenticate a third time to be told the same no. It is
		// reported, once, and the open stops here.
		if definitiveAuthRejection(perr) {
			return hostedSpawnResult{}, fmt.Errorf(
				"open an ssh pane on this machine's helper: %w",
				paneAuthRejection(ctx, cfg.Remote, target.User, target.Host, perr),
			)
		}
		// THE LOGGER IS OPTIONAL and the failure is not: a test that wires an
		// opener without one must still get the fail-open behaviour below
		// rather than a panic, so the log line is guarded rather than assumed.
		publishFailure = shellintegration.PublishFailureReasonOf(perr)
		if o.log != nil {
			o.log.Warn("ssh pane: the shell integration bundle could not be published; the far side may find no generation",
				"host", cfg.Host, "reason", publishFailure, "error", perr)
		}
	}
	if publishFailure == shellintegration.PublishFailureNone {
		diagnostics.NotePublish(ctx, "ok")
	} else {
		diagnostics.NotePublish(ctx, "failed:"+string(publishFailure))
	}
	params := o.sshSpawnParams(cfg, target, claim, launchMode, authenticatedFingerprint)
	params.Destination.SignAttemptID = attemptID
	// THE SHELL IS OPENED THROUGH THE OPEN ORDER WHEN THERE IS ONE TO RACE
	// (design §5.2, nocx-oalo1.8.3). A destination this build can integrate
	// gets channel 1 and, when it has not proved itself inside the pause, the
	// plain channel in front of it. Everything else — a raw destination, a
	// build with no lifecycle kernel, a pane no driver was ever given — keeps
	// the single shell this open has always opened, which is also the shape a
	// backend test that wires no transport sees.
	//
	// It is decided HERE and not in the transport because only this function
	// can spawn a shell, and only the driver knows the pane whose attempt the
	// order publishes.
	var res hostedSpawnResult
	orderDriver, orderClock, orderPause := o.orderParts()
	if orderApplies(cfg, spawn, bindingGeneration, orderDriver) {
		plainSpawn := spawn
		// A PLAIN SHELL HAS NO ACCEPTED DOMAIN: the spawn carries no lifecycle
		// launch, so the helper opens one login shell with no command and
		// nothing waits for a hello it will never receive.
		plainSpawn.lifecycle = nil
		plainParams := params
		plainParams.IntegrationMode = proto.SSHMode(hostmode.Raw)
		plainParams.Lifecycle = nil
		// TWO CHANNELS ARE TWO REQUESTS. The claim names one spawn, and the
		// helper answers a claim it already resolved with the session it made
		// — which is what makes a retried open idempotent and what would make
		// the fallback "open" the integrated shell a second time. The plain
		// attempt is a different shell, so it carries a different key, and
		// claimSpawn wrote that key durably before either spawn (L7).
		plainParams.IdempotencyKey = claimPlainKey(claim)
		// THE HIDDEN CANDIDATE'S ROW IS THE SPAWN'S FIRST CONSEQUENCE (design
		// §5.2, nocx-oalo1.8.3). Each attempt carries its own key, its own
		// generation and the route this open actually resolved, and the row
		// records no pane: the pane is the winner's, published by Show.
		spawn.bindSpawned = o.bindSpawnedSession(cfg, claim)
		spawn.unbindSpawned = o.unbindSpawnedSession()
		// EACH ATTEMPT WRITES ITS OWN CLAIM, with the generation this
		// machine's helper speaks for: the two shells are two requests, and
		// the binding later completes the winner's row (ALX-2174).
		spawn.claimKey = claim
		spawn.writeClaim = func(ctx context.Context) error {
			return o.writeSpawnClaim(ctx, cfg, helperGeneration, claim)
		}
		plainSpawn.bindSpawned = o.bindSpawnedSession(cfg, plainParams.IdempotencyKey)
		plainSpawn.unbindSpawned = spawn.unbindSpawned
		plainSpawn.claimKey = plainParams.IdempotencyKey
		plainSpawn.writeClaim = func(ctx context.Context) error {
			return o.writeSpawnClaim(ctx, cfg, helperGeneration, plainParams.IdempotencyKey)
		}
		carrier := &paneOrderCarrier{
			opener: o, driver: orderDriver, cfg: cfg,
			ctx:        context.WithoutCancel(ctx),
			binder:     o.binder,
			integrated: spawn, plain: plainSpawn,
			integratedParams: params, plainParams: plainParams,
			connectionID: connectionID, generation: bindingGeneration,
		}
		// STARTORDER IS THE SIGN-IN LINE. Every answer a person owed was given
		// in the hold above, so the pause begins here and cannot have counted
		// that time (design §5.2, C13's waiting_person rule).
		var shown panedriver.Shown
		shown, err = orderDriver.StartOrder(ctx, cfg.PaneID, carrier, orderClock, orderPause)
		if err == nil {
			res = carrier.result(shown)
			integrationReason = carrier.IntegrationReason()
		}
	} else {
		// The spawn and the adoption are staged INSIDE hostedSpawn.run, which
		// both routes share: a second pair here would name one wait twice.
		spawn.claimKey = claim
		spawn.writeClaim = func(ctx context.Context) error {
			return o.writeSpawnClaim(ctx, cfg, helperGeneration, claim)
		}
		res, err = spawn.run(ctx, cfg, func(ctx context.Context, life *proto.LifecycleLaunch) (helperclient.SessionEntry, error) {
			params.Lifecycle = life
			return spawn.client.SpawnSSH(ctx, params)
		})
		if err != nil && params.HostKeyFingerprint != "" && hostKeyPinMismatch(err) {
			// The new key may be trusted, but it has not authorised this
			// integration. The order path decides this in its own carrier,
			// where the plain shell is already the next attempt; this is the
			// single-spawn path's copy of the same rule.
			params.HostKeyFingerprint = ""
			params.IntegrationMode = proto.SSHMode(hostmode.Raw)
			params.Lifecycle = nil
			cfg.Remote.HostKeyFingerprint = ""
			cfg.Remote.IntegrationMode = string(hostmode.Raw)
			spawn.lifecycle = nil
			integrationReason = ssh.ReasonHostKeyUnconfirmed
			res, err = spawn.run(ctx, cfg, func(ctx context.Context, _ *proto.LifecycleLaunch) (helperclient.SessionEntry, error) {
				return spawn.client.SpawnSSH(ctx, params)
			})
		}
	}
	if err != nil {
		// A pane open that hit an unrecorded or changed host key is the
		// coordinator's own accept-on-first-use flow waiting to be asked, not
		// a spawn failure: session.spawn-ssh's refusal carries the same
		// evidence a probe's does (sshsvc.classifyChannelError feeds both),
		// and without this rebuild it reaches handleOpen as an opaque
		// "Terminal failed to start" with no evidence for
		// hostKeyInfoFromError to find — the defect connection-password
		// .spec.ts:307 measured: the "Unknown host key" dialog never
		// appeared at open time.
		if hk := hostKeyErrorFromHelperRefusal(err); hk != err {
			return res, hk
		}
		if kh := knownHostsErrorFromHelperRefusal(err); kh != err {
			return res, kh
		}
		// And the server's "no" to every credential becomes a sentence a
		// person acts on (nocx-1ebrs.44), not the handshake's own accounting.
		// A cancelled prompt and a coordinator with nowhere to ask keep their
		// own answers — a decision and a state, not a rejection.
		if definitiveAuthRejection(err) {
			return res, paneAuthRejection(ctx, cfg.Remote, target.User, target.Host, err)
		}
		return res, err
	}
	// BOUND TO THE SESSION THE HELPER REPORTED, which is the id the interval
	// will be created under when this pane's agent enrols and a person answers.
	// The launch carried the bearer; this is the only place that learns which
	// session it was for.
	o.spawnTokens.record(res.Session.ID(), params.AgentToolToken)
	// AND THE PANE IS TOLD WHAT DID NOT LAND (nocx-1kejz.4). Attached to a
	// result that exists, because a pane that never opened has nobody to tell —
	// and the open's own error, which is the right answer there, is already on
	// its way back.
	res.PublishFailure = publishFailure
	res.IntegrationReason = integrationReason
	// THE CONNECTION THIS SHELL RIDES, carried to the adoption so a late one
	// from a connection the pane has since left is refused (internal/panedriver's
	// AdoptSession).
	res.ConnectionID = connectionID
	res.BindingGeneration = bindingGeneration
	// THE FINGERPRINT THIS SPAWN'S OWN HANDSHAKE JUST VERIFIED, read back by
	// the storage identity it was resolved under (nocx-y6fh7 items 5, 6): the
	// coordinator's verifyHostKey reverse handler recorded it moments ago, on
	// this same goroutine's own request. A miss is ordinary for a mode this
	// generation never verifies a key for (there is none today, but a future
	// caller with no host-key step must not be refused for lacking one) and
	// is silently skipped rather than failing the open — the fingerprint is
	// consumed by a consent decision and by nothing this pane's own use
	// needs to exist.
	if fp, ok := o.hostKeys.lookup(target.KnownHostsAddr); ok && o.registry != nil {
		if rerr := o.registry.RecordHostKeyFingerprint(res.Session.ID(), fp); rerr != nil && o.log != nil {
			o.log.Warn("ssh pane: the verified host key could not be recorded on its session",
				"host", cfg.Host, "error", rerr)
		}
	}
	return res, nil
}

// sshSpawnParams is the ONE constructor of an ssh pane's spawn request.
//
// ONE CONSTRUCTOR, TWO CARRIERS (ALX-2174). The local order's plain shell and
// the far order's plain shell are the same request: the same destination, the
// same credential reference, the same pin, the same geometry and the same
// per-pane limits. A second copy would agree on the day it was written and
// disagree the first time either moved, and the disagreement would be a shell
// on a host the person did not choose.
func (o *localHelperOpener) sshSpawnParams(cfg session.Config, target ssh.DialTarget, claim string, mode hostmode.Mode, pin string) proto.SSHSpawnParams {
	return proto.SSHSpawnParams{
		// The person's row buffer setting, as it reads now (nocx-2v80t.3.36).
		RowBufferBytes:  o.rowBuffers.helperBytes(),
		SessionIdleDays: o.lifetime.daysPtr(),
		// The person's scrollback budget, as it reads now (nocx-zg3k3.10.1):
		// the budget a pane is born with, while a change reaches the panes
		// already running through the watch.
		ScrollbackLines: o.scrollback.linesPtr(),
		// ConnectionName and ProfileID ride on WireDestination itself now
		// (internal/ssh's resolveDialEndpoint reads them off the resolved
		// config), so every destination this coordinator builds — this
		// spawn, the shell-integration publish before it, a probe lease, a
		// proxied channel — carries the SAME identity from ONE resolution,
		// rather than each caller stamping its own copy (nocx-y6fh7 item 4,
		// round 3: the publish's own destination was the one that reached a
		// person first, and it had no such stamp until this moved here).
		Destination: ssh.WireDestination(target),
		// Refuse a replacement connection presenting a different key.
		HostKeyFingerprint: pin,
		// The two facts the far launcher is built for, read off the config the
		// registry accepted rather than off the caller's spec: the shell pin a
		// profile may carry (nocx-pu4.1) and the integration mode the host
		// record answered. Their vocabularies are the same closed sets, and an
		// EMPTY mode is not a gap to fill in here — it means "this destination
		// was never asked", which hostmode.Mode's own gate answers as the
		// default does (AD-8, one owner for that question).
		Shell:           proto.SSHShellKind(cfg.Remote.Shell),
		IntegrationMode: proto.SSHMode(mode),

		Cols:   cfg.Cols,
		Rows:   cfg.Rows,
		XPixel: cfg.XPixel,
		YPixel: cfg.YPixel,
		// NO Cwd, and the absence is the wire's rule rather than an omission:
		// this generation cannot move a far login shell, so `spawn-ssh` refuses a
		// non-empty cwd by name instead of accepting a value nothing acts on. The
		// launch record keeps the `cwd` key and reports it empty for the same
		// reason.
		IdempotencyKey: claim,
		// THIS backend's endpoint, per spawn, for the reason the local arm gives:
		// the pane's tools belong to the coordinator that opened it, and one
		// account's daemon serves several coordinators (D12). The two FAR-HOST
		// paths are deliberately left empty, and since the owner's decision of
		// 2026-09-14 that is a POLICY rather than a gap (nocx-e2bws): agent
		// orchestration works where a nocx helper is INSTALLED on the machine,
		// the bridge the agent runs IS that helper, and the integration bundle
		// carries no executable — so a pane this machine's helper carries on a
		// host with no helper of its own has no tool surface at all, and the
		// shape that says so is the one that names no path.
		//
		// It arrives at this opener exactly in the case the reason describes:
		// the far host's own helper declined or is not installed (the registry
		// asks it first), so there is nothing there for the pane's agent to
		// reach.
		AgentToolEndpoint: o.toolEndpoint(),
		// AND THAT IS SAID OUT LOUD, as a code the far shell renders into the
		// sentence a person reads: "path is not configured" would send them
		// looking for a setting no host has.
		AgentToolsAbsent: string(shellintegration.AgentToolsNoHelperOnHost),
		// THE PANE'S BEARER, MINTED WITH THE LAUNCH (nocx-50w7p.16). It has to
		// travel with the spawn because the far launcher renders it into the
		// frame the shell reads — and the shell is running before a person has
		// answered anything about this pane, which is why the interval that
		// gives it meaning cannot be what mints it.
		AgentToolToken: mintToolToken(),
		// THE HELPER IS THE PARTY HOLDING THIS CONNECTION (ADR-0057), so it is
		// the only party that can arm a prober against it — nocx-y6fh7 item 6.
		// Read off the same resolved config sshOptionsFromConfig already
		// carried these two fields onto (session.go's own comment on why
		// KeepaliveInterval is the one that "cost a person their session"
		// when it was silently dropped once already); a profile with none
		// configured sends zero, honestly, and this helper starts no prober.
		KeepaliveIntervalMS: cfg.Remote.KeepaliveInterval.Milliseconds(),
	}
}

func (o *localHelperOpener) farOrderPlainCandidate(ctx context.Context, cfg session.Config, client *helperclient.Client, target ssh.DialTarget, helperGeneration, claim string) (transport.HostedSessionOpen, error) {
	if client == nil {
		return transport.HostedSessionOpen{}, errors.New("the far order's plain shell has no helper client")
	}
	if cfg.Remote == nil {
		return transport.HostedSessionOpen{}, errors.New("the far order's plain shell has no destination")
	}
	key := claimPlainKey(claim)
	hiddenCfg := cfg
	hiddenCfg.Hidden = true
	spawn := o.hostedSpawn(client)
	spawn.lifecycle = nil
	spawn.claimKey = key
	spawn.writeClaim = func(ctx context.Context) error {
		return o.writeSpawnClaim(ctx, cfg, helperGeneration, key)
	}
	spawn.bindSpawned = o.bindSpawnedSession(hiddenCfg, key)
	spawn.unbindSpawned = o.unbindSpawnedSession()
	res, err := spawn.run(ctx, hiddenCfg, func(ctx context.Context, _ *proto.LifecycleLaunch) (helperclient.SessionEntry, error) {
		params := o.sshSpawnParams(cfg, target, key, hostmode.Raw, cfg.Remote.HostKeyFingerprint)
		return client.SpawnSSH(ctx, params)
	})
	if err != nil {
		return transport.HostedSessionOpen{}, err
	}
	o.trackHeldSession(res.Session, proto.GenerationID(res.Entry.HostSessionID.Generation))
	host, account := cfg.Host, target.User
	if remote := res.Entry.RemoteLaunch; remote != nil {
		if remote.Host != "" {
			host = remote.Host
		}
		if remote.User != "" {
			account = remote.User
		}
	}
	return transport.HostedSessionOpen{
		Session: res.Session, Generation: helperGeneration,
		Host: host, Account: account, Fingerprint: cfg.Remote.HostKeyFingerprint,
		ObserveOutputHoles: res.ObserveOutputHoles,
		Claim:              key,
		ConventionalInput:  true,
	}, nil
}

func (o *localHelperOpener) writeSpawnClaim(ctx context.Context, cfg session.Config, generation, id string) error {
	if id == "" {
		return nil
	}
	sess := content.Session{
		ID:              id,
		ClaimGeneration: generation,
		Host:            cfg.Host,
		ProfileID:       cfg.ProfileID,
		Route:           transport.SessionRouteOf(cfg),
	}
	if cfg.Remote != nil {
		sess.Account = cfg.Remote.User
		sess.Fingerprint = cfg.Remote.HostKeyFingerprint
	}
	return transport.WriteSpawnClaim(ctx, sess)
}

// endOpenOrder ends the open order this machine's opener is racing for a pane.
// It is the transport's seam for "the open this order served failed after its
// shell existed", which the order itself cannot see: its lifetime is the pane's.
func (o *localHelperOpener) endOpenOrder(paneID string, generation uint64) {
	if driver := o.paneConnections(); driver != nil {
		driver.EndOrderAt(paneID, generation)
	}
}

// orderParts answers the open order's injected time and its pause. Nil/zero is
// the product's own, and a test that sets either gets exactly what it set.
func (o *localHelperOpener) orderParts() (*panedriver.Driver, panedriver.Clock, time.Duration) {
	o.mu.Lock()
	clock, pause := o.orderClock, o.orderPause
	o.mu.Unlock()
	if clock == nil {
		clock = hostconn.RealClock{}
	}
	if pause <= 0 {
		pause = panedriver.DefaultOpenPause
	}
	return o.paneConnections(), clock, pause
}

// claimPlainKey is the durable key the plain attempt carries, derived from the
// open's own claim the way claimSpawn wrote it. One function so the key the
// claim row was written under and the key the spawn carries cannot drift.
func claimPlainKey(claim string) string {
	if claim == "" {
		return ""
	}
	return claim + "-plain"
}

// bindSpawnedSession is the store's half of one order attempt: the row naming
// the helper's session, written before the lifecycle leg starts and before
// anything attaches (design §5.2, nocx-oalo1.8.3). Nil binder records nothing.
func (o *localHelperOpener) bindSpawnedSession(cfg session.Config, claim string) func(context.Context, helperclient.SessionEntry) error {
	if o.binder == nil {
		return nil
	}
	return func(ctx context.Context, entry helperclient.SessionEntry) error {
		zero := uint64(0)
		bind := content.Session{
			ID:         entry.HostSessionID.Session,
			Generation: entry.HostSessionID.Generation,
			Host:       cfg.Host,
			ProfileID:  cfg.ProfileID,
			// THE ROUTE IS THE OPEN'S OWN, resolved once by the caller that
			// dialed — the same value recordHostedBinding writes when this
			// row is completed, so the two cannot disagree about where the
			// session lives.
			Route:            transport.SessionRouteOf(cfg),
			LifecycleApplied: &zero,
		}
		if cfg.Remote != nil {
			bind.Account = cfg.Remote.User
			bind.Fingerprint = cfg.Remote.HostKeyFingerprint
		}
		// THE HELPER'S OWN LAUNCH RECORD WINS over the config: it is what the
		// daemon actually dialed, and recordHostedBinding takes the completed
		// row's Host and Account from the same place.
		if entry.RemoteLaunch != nil {
			bind.Host = entry.RemoteLaunch.Host
			bind.Account = entry.RemoteLaunch.User
		}
		return o.binder.BindSpawnedSession(ctx, bind, claim)
	}
}

// unbindSpawnedSession removes the row a failed adoption leaves. It is called
// only after the far side confirmed the end, so a live shell is never left
// with no row reconciling can find.
func (o *localHelperOpener) unbindSpawnedSession() func(context.Context, session.ID) error {
	if o.binder == nil {
		return nil
	}
	return func(ctx context.Context, sid session.ID) error {
		return o.binder.DeleteSession(ctx, string(sid))
	}
}

// orderApplies answers whether this open has an order to race: a pane with a
// binding, a driver to publish through, a lifecycle kernel for the integrated
// attempt to prove itself with, and a mode that delivers scripts. Any of those
// missing is a single shell, which is the product this open had before the
// order existed and the only sensible answer for a destination that never
// integrates.
func orderApplies(cfg session.Config, spawn hostedSpawn, bindingGeneration uint64, driver *panedriver.Driver) bool {
	return cfg.Remote != nil &&
		cfg.PaneID != "" &&
		bindingGeneration != 0 &&
		driver != nil &&
		spawn.lifecycle != nil &&
		hostmode.Mode(cfg.Remote.IntegrationMode).DeliversScripts()
}

// publishForPane writes the shell-integration bundle onto the destination an
// ssh open is about to dial, through THIS MACHINE'S HELPER, when this pane's
// mode asks for the script carrier (nocx-50w7p.21).
//
// # It asks the value that already knows, and it asks twice for nothing
//
// `cfg.Remote.RemoteInstaller` is the installer the open was built with —
// stamped by the connection resolver for a saved profile and by the transport
// for a direct host (nocx-mlm7 P8) — and it is the SAME value
// internal/ssh's startPublish handed to this publish before this route
// existed. So there is no second publisher and no new seam: this file calls
// the carrier the config already carries, which is also what keeps one
// destination one authentication (helper_publish.go's pool key is the
// resolved destination).
//
// The MODE GATE is asked of the mode (`hostmode.Mode.DeliversScripts`), the one
// owner of "does this destination integrate" (AD-8), and it is asked
// with the same input the daemon asks it with — the mode that is about to
// travel in the spawn params. A `raw` pane publishes nothing, and a nil
// installer publishes nothing, which is not a refusal: a build wiring no
// installer is a build that integrates nothing, and the open proceeds to the
// same plain shell either way.
//
// The destination is named the way the pane names it — the host and the
// options this open is about to resolve with — so the publish's lease and
// the pane's channel are ELIGIBLE to land on one pooled connection (AD-4's
// key is the resolved destination). Eligible is not automatic: this call by
// itself acquires and fully releases its own reference before returning
// (helper_publish.go's PublishBundle), so whether it actually shares a
// connection with the spawn that follows depends on the CALLER keeping the
// pool's refcount above zero across the gap — see openSSH's holdConnection.
func (o *localHelperOpener) publishForPane(ctx context.Context, cfg session.Config) error {
	remote := cfg.Remote
	if remote == nil || remote.RemoteInstaller == nil {
		return nil
	}
	if !hostmode.Mode(remote.IntegrationMode).DeliversScripts() {
		return nil
	}
	if err := remote.RemoteInstaller.EnsureInstalledRemote(
		ctx, cfg.Host, session.SSHOptionsFromConfig(remote)...,
	); err != nil {
		return fmt.Errorf("publish the shell integration bundle on %s: %w", cfg.Host, err)
	}
	return nil
}

// holdConnection acquires a probe lease on the already-resolved destination
// for no reason but to keep the helper's pooled connection referenced
// (refcount above zero) across two operations that otherwise dial it
// independently: the script-mode publish (publishForPane) and the
// interactive spawn that follows it in openSSH. Neither of those knows about
// the other's reference, so without a third one bridging them the first to
// finish drops the pool to zero and the helper closes the connection —
// nocx-xn63t.6.6, see openSSH's own comment for the measurement.
//
// The lease is a probeCommands and never asked a probe: acquiring it is the
// whole of what it is for, and the caller releases it once the spawn has had
// its chance to acquire its own.
func (o *localHelperOpener) holdConnection(ctx context.Context, target ssh.DialTarget, attemptID string) (probeCommands, error) {
	helper, err := o.probeHelper(ctx)
	if err != nil {
		return nil, err
	}
	destination := ssh.WireDestination(target)
	destination.SignAttemptID = attemptID
	lease, err := helper.AcquireProbeLease(ctx, proto.LeaseParams{Destination: destination})
	if err != nil {
		// TRANSLATED, so the caller can act on WHY rather than only on the
		// sentence: a refused credential is *ssh.ErrAuthRejected after this,
		// and openSSH stops at the first one instead of letting the publish and
		// the spawn authenticate again (nocx-1ebrs.18).
		return nil, translateProbeRefusal(target.Host, err)
	}
	return lease, nil
}

// localIntegrationStatus is what this open already knows about the pane's
// shell integration, in the axis's own vocabulary.
//
// The local pty factory reported this because it was the only thing that knew
// which binary it had exec'd. That is still the rule; the knower has changed.
// The helper's launch record names the shell it actually started, and whether
// a lifecycle lane was established says whether anything is expected to
// answer — so the two facts the axis needs are both in hand at this point and
// nowhere else.
//
// An empty status means "do not register", which is how "conventional by
// design" is expressed. A shell nocx has no local tier for is NOT that: it is
// a session that asked to be integrated and will not be, and saying so out
// loud is the whole of nocx-wwz0.
func localIntegrationStatus(launch *helperclient.LaunchRecord, lane lifecycle.LaneID) (string, ssh.RefusalReason) {
	if launch.Shell == "" {
		return "", ssh.ReasonNone
	}
	if launch.IntegrationRefusal != "" {
		switch launch.IntegrationRefusal {
		case string(shellintegration.ReasonUnsupportedFishStartup):
			return transport.IntegrationConventional, ssh.ReasonUnsupportedFishStartup
		case string(shellintegration.ReasonUnsupportedShell):
			return transport.IntegrationConventional, ssh.ReasonUnsupportedShell
		default:
			return transport.IntegrationConventional, ssh.ReasonUnknown
		}
	}
	kind := shellintegration.LocalShellKind(launch.Shell)
	if kind == shellintegration.ShellUnknown || (kind == shellintegration.ShellFish && lane == "") {
		return transport.IntegrationConventional, ssh.ReasonUnsupportedShell
	}
	if lane == "" {
		return "", ssh.ReasonNone
	}
	return transport.IntegrationStarting, ssh.ReasonNone
}

// watchForReplacement asks the observer to say when the shell the DAEMON
// started stops being the process running under its pid — the takeover
// nocx-cgzc measured, where a wrapper execs out of the user's own startup file
// milliseconds after the fork and the product finds out ten seconds later.
//
// The pid comes off the helper's launch record now rather than off a child
// this process forked, and that is the whole of what moved: the observation is
// a kernel question about a pid on THIS machine, the daemon runs under the
// same account (D12), and nothing about it needed the watcher to be the
// parent. It stays a SECOND detector — the handshake bound is still the first
// — so a platform that cannot observe an exec degrades to exactly the product
// that shipped before it, which is why the failure is a Debug line.
//
// THE WATCH ENDS WITH THE SESSION, and that end is what the session's own Done
// is read for. The pid is the OS's to reuse the moment the shell is reaped, so
// a registration that outlived its session would be a watch on somebody else's
// process. It used to be released by the pty wrapper's Close, which is a
// wrapper this coordinator no longer holds; the session is the thing it holds
// now, and it ends at exactly the same moment.
func (o *localHelperOpener) watchForReplacement(sess session.Session, pid int, shell string) {
	sid := sess.ID()
	if sid == "" || pid <= 0 || shell == "" || o.procs == nil || o.reportShellReplaced == nil {
		return
	}
	stop, err := o.procs.Started(pid, shell, func(obs procwatch.Observation) {
		o.log.Info("the shell this session started was replaced before it answered",
			"session", string(sid), "pid", obs.PID, "started", shell, "observed", obs.Name)
		o.reportShellReplaced(string(sid), obs.Name)
	})
	if err != nil {
		o.log.Debug("this session's shell is not watched for replacement",
			"session", string(sid), "error", err)
		return
	}
	go func() {
		<-sess.Done()
		stop()
	}()
}

// connect answers with the connection to this machine's daemon, opening one if
// there is none, and with the generation behind it.
//
// The handshake is performed on every fresh connection and is NOT skipped
// locally: the socket's name carries 64 bits of the generation, the hello-ok
// carries the whole content hash, and a stale binary under ~/.nocx is likelier
// on the machine where builds land than on a server (D21).
// screenClient is the route a pane's screen is read through: this machine's
// daemon, and the handle it knows the session by.
//
// It reuses connect, so a coordinator that already holds the connection pays
// nothing for the answer, and one that does not dials the daemon exactly as an
// open would — the same endpoint, the same generation, no second route.
func (o *localHelperOpener) screenClient(ctx context.Context, sid string) (*helperclient.Client, helperclient.HostSessionID, error) {
	// A RE-ATTACHED SESSION'S OWN CONNECTION FIRST (nocx-ie23r.5). It is not an
	// optimisation: that connection is named for the generation the session
	// actually lives on, which after an update is not the one this build
	// installed, and a frame asked for from the wrong generation's daemon is a
	// refusal — a pane whose output flows and whose screen cannot be read.
	if conn, ok := o.reattachedConn(session.ID(sid)); ok {
		return conn.client, helperclient.HostSessionID{
			Generation: string(conn.generation), Session: sid,
		}, nil
	}
	o.mu.Lock()
	owner, installed := o.held[session.ID(sid)], o.installed.Generation
	o.mu.Unlock()
	if owner != "" && owner != installed {
		c, err := o.olderTransportClient(ctx, owner)
		return c, helperclient.HostSessionID{Generation: string(owner), Session: sid}, err
	}
	c, generation, err := o.connectInstalled(ctx, version.BuildIdentity{})
	if err != nil {
		return nil, helperclient.HostSessionID{}, err
	}
	return c, helperclient.HostSessionID{Generation: generation, Session: sid}, nil
}

// heldSessions answers the sessions THIS coordinator is holding on this
// machine's daemon, as the daemon itself describes them (nocx-s8mfn).
//
// # Why it is here and not a second derivation in the transport
//
// "Which helper holds this session" already had ONE owner — this opener, asked
// through holds() and screenClient by paneScreen.owner — and the inventory RPC
// was asking a different party for the same fact, which is why it answered "no
// active helper" for every ssh pane this machine's daemon was carrying. So the
// inventory asks the owner: the sessions whose carrier is this daemon, reached
// over the SAME connection a frame read would use.
//
// # What it asks the daemon for, and what it filters
//
// One ask per connection, for the whole set the daemon holds, narrowed to the
// sessions THIS coordinator opened or took back. The narrowing is not
// decoration: one account's daemon serves several coordinators (D12), and an
// unfiltered answer would put another window's panes into this coordinator's
// inventory — rows whose process facts belong to a session nobody here has a
// pane for.
//
// A TWO-BRANCH GROUPING, because after an update this machine's daemon is not
// one process: a session that was taken back rides the generation its binding
// named (reattached), while one opened since rides the installed generation.
// One ask per distinct connection is what keeps the answer from costing a round
// trip per pane.
//
// A NIL ANSWER MEANS THIS OPENER HOLDS NOTHING, which is not the same fact as
// an answered-empty inventory: nobody was asked. The caller keeps that
// distinction (helperSessionInventories.Sessions), because a coordinator with
// no local panes must still be able to answer for its far ones.
//
// # It never starts a daemon on its own account
//
// Every connection it asks through is one screenClient resolves: the session's
// own re-attached connection when it has one, and otherwise `connect`, which is
// the connection every pane this coordinator opened already rides. Nothing here
// opens a connection to a daemon that no pane of ours is on.
func (o *localHelperOpener) heldSessions(ctx context.Context) ([]helperclient.SessionEntry, error) {
	o.mu.Lock()
	ids := make([]session.ID, 0, len(o.held))
	for sid := range o.held {
		ids = append(ids, sid)
	}
	o.mu.Unlock()
	if len(ids) == 0 {
		return nil, nil
	}
	// The connections to ask, with the session ids each is responsible for.
	// ONE ASK PER CONNECTION is what this group of lists buys; the order is not
	// a contract and is not made one here — `held` is a map, the registry's own
	// half of the aggregate is a map too, and every reader of the answer finds
	// its entry by session id rather than by position.
	type ask struct {
		client   *helperclient.Client
		sessions map[string]struct{}
	}
	var asks []*ask
	byClient := make(map[*helperclient.Client]*ask, 1)
	for _, sid := range ids {
		c, id, err := o.screenClient(ctx, string(sid))
		if err != nil {
			return nil, err
		}
		a, ok := byClient[c]
		if !ok {
			a = &ask{client: c, sessions: make(map[string]struct{})}
			byClient[c] = a
			asks = append(asks, a)
		}
		a.sessions[id.Session] = struct{}{}
	}

	out := make([]helperclient.SessionEntry, 0, len(ids))
	for _, a := range asks {
		entries, err := a.client.Sessions(ctx)
		if err != nil {
			// A daemon that could not answer fails the whole read, for the
			// reason the registry's own aggregate gives: a partial list must
			// never be read as a complete inventory.
			return nil, err
		}
		for _, entry := range entries {
			if _, mine := a.sessions[entry.HostSessionID.Session]; mine {
				out = append(out, entry)
			}
		}
	}
	return out, nil
}

// Release gives up the connection opened for a session that did not come back
// (the local route's own method, called on the failure arm). It closes the
// connection and forgets it, so a refused re-attachment — another coordinator
// holding the keyboard, a transport that would not take the session — costs
// nothing that outlives the attempt. Safe on a session that has no connection,
// which is the ordinary case here.
func (o *localHelperOpener) Release(sid string) {
	key := session.ID(sid)
	o.mu.Lock()
	conn, ok := o.reattached[key]
	delete(o.reattached, key)
	// THE SESSION LEAVES THIS DAEMON'S SET HERE (nocx-50w7p.5). Release is the
	// seam at which this process stops being the party that holds the pane, so
	// it is the same seam the re-attached connection leaves by — one act, one
	// place, rather than a second concept with its own lifetime.
	delete(o.held, key)
	o.mu.Unlock()
	if ok {
		_ = conn.client.Close()
	}
}

// reattachedConn answers the connection a re-attached session rides, if it has
// one. Read under the opener's own lock, and by the same key sessionConn writes.
func (o *localHelperOpener) reattachedConn(sid session.ID) (localSessionConn, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	conn, ok := o.reattached[sid]
	return conn, ok
}

func helperConnectionEvents(panes *panedriver.Driver, far *farHelperConnections) func(string, proto.ConnectionStateEvent) {
	return func(source string, ev proto.ConnectionStateEvent) {
		if panes != nil {
			panes.ApplyFrom(source, ev)
		}
		if far != nil {
			far.Apply(source, ev)
		}
	}
}

func (o *localHelperOpener) connect(ctx context.Context) (*helperclient.Client, string, error) {
	c, generation, err := o.connectSelected(ctx)
	if errors.Is(err, endpoint.ErrGenerationChanged) {
		// The owner changed before we sent a spawn. Resolve it again without
		// waiting for the displaced helper or closing its live connections.
		c, generation, err = o.connectSelected(ctx)
	}
	if errors.Is(err, endpoint.ErrGenerationChanged) {
		return nil, "", refuseLocalHelperUnreachable(err)
	}
	return c, generation, err
}

func (o *localHelperOpener) connectSelected(ctx context.Context) (*helperclient.Client, string, error) {
	selected, err := o.resolveSpawnOwner(ctx)
	if err != nil {
		return nil, "", err
	}
	o.mu.Lock()
	installed, dir := o.installed, o.dir
	o.mu.Unlock()
	if selected.Generation == installed.Generation {
		c, generation, connectErr := o.connectInstalled(ctx, selected.Release)
		if connectErr != nil {
			return c, generation, connectErr
		}
		if selected.Release != (version.BuildIdentity{}) {
			admission, refreshErr := endpoint.OpenGenerationAdmission(dir)
			if refreshErr == nil {
				refreshErr = admission.RefreshRelease(ctx, selected.Generation, selected.Release)
			}
			if errors.Is(refreshErr, endpoint.ErrGenerationChanged) {
				return nil, "", refreshErr
			}
			if refreshErr != nil {
				return nil, "", refuseLocalHelperUnreachable(refreshErr)
			}
		}
		o.sweepAfterLocalActivation(ctx, dir, installed)
		return c, generation, nil
	}
	home := filepath.Dir(filepath.Dir(dir))
	binary := deploy.InstalledPath(home, helperlocal.Platform(), string(selected.Generation))
	c, err := o.transportClient(ctx, selected.Generation, binary, selected.Release)
	if err != nil {
		return nil, "", refuseLocalHelperUnreachable(err)
	}
	_ = o.adoptConnectionTable(ctx, c)
	return c, string(selected.Generation), nil
}

func (o *localHelperOpener) sweepAfterLocalActivation(ctx context.Context, dir string, installed helperlocal.Installed) {
	o.mu.Lock()
	if o.installed != installed || o.sweptInstalled || ctx.Err() != nil {
		o.mu.Unlock()
		return
	}
	o.sweptInstalled = true
	o.mu.Unlock()

	// Installation alone does not publish a generation. Repeat the sweep
	// after connecting so the published owner can retire empty predecessors.
	home := filepath.Dir(filepath.Dir(dir))
	sweep, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	helperlocal.RetireStale(sweep, home, installed)
}

func (o *localHelperOpener) resolveSpawnOwner(ctx context.Context) (endpoint.GenerationSelection, error) {
	o.mu.Lock()
	installed, dir, installFailure := o.installed, o.dir, o.installFailure
	o.mu.Unlock()
	if installed.Generation == "" || installed.Binary == "" || dir == "" {
		if installFailure == nil {
			installFailure = errNoLocalGeneration
		}
		return endpoint.GenerationSelection{}, refuseLocalHelperNotInstalled(installFailure)
	}
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		return endpoint.GenerationSelection{}, refuseLocalHelperUnreachable(err)
	}
	release := version.Identity()
	if _, err := time.Parse(time.RFC3339, release.BuiltAt); err != nil {
		release = version.BuildIdentity{}
	}
	return admission.ResolveSpawn(ctx, endpoint.GenerationSelection{
		Generation: installed.Generation, Release: release, SSH: true,
	})
}

func (o *localHelperOpener) connectInstalled(ctx context.Context, release version.BuildIdentity) (*helperclient.Client, string, error) {
	o.mu.Lock()
	installed, dir, existing, reverse, paneConns := o.installed, o.dir, o.client, o.reverse, o.paneConns
	farConns := o.farConnections
	installFailure := o.installFailure
	o.mu.Unlock()

	if installed.Binary == "" || installed.Generation == "" || dir == "" {
		// WHY, not only THAT: a generation that was never installed carries
		// the install's own error with it when there was one, and the
		// sentinel's sentence when there was not (nocx-ie23r.4).
		if installFailure == nil {
			installFailure = errNoLocalGeneration
		}
		return nil, "", refuseLocalHelperNotInstalled(installFailure)
	}
	if existing != nil {
		select {
		case <-existing.Done():
			// A retired daemon closes every coordinator connection. Forget only
			// this client, then let endpoint.Ensure reuse a serving daemon or
			// start the installed generation below.
			o.dropIfLost(existing)
		default:
			_ = o.adoptConnectionTable(ctx, existing)
			return existing, string(installed.Generation), nil
		}
	}
	c, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir: dir, Generation: installed.Generation, Binary: installed.Binary,
		Release: release,
		Log:     o.log,
		// The answers this coordinator gives the helper when it dials
		// (helper_reverse.go). Read under the lock with everything else the
		// connection is built from, so a connection is opened with ONE view of
		// what this coordinator can answer.
		Reverse: reverse,
		// THE CONNECTION'S OBSERVATIONS COME BACK ON THIS CONNECTION (design
		// §5.6): the helper that dials reports each pane's connection state
		// here, and the driver maps it to the panes bound to that connection.
		OnConnectionEvent: helperConnectionEvents(paneConns, farConns),
	})
	if err != nil {
		o.mu.Lock()
		o.connectFailure = "unreachable"
		o.mu.Unlock()
		return nil, "", refuseLocalHelperUnreachable(err)
	}
	o.mu.Lock()
	o.connectFailure = ""
	if o.client == nil {
		o.client = c
		o.connectedAt = time.Now()
		o.mu.Unlock()
		_ = o.adoptConnectionTable(ctx, c)
		return c, string(installed.Generation), nil
	}
	// A second open raced this one and stored its connection first. The loser
	// closes its OWN rather than replacing a client other panes are already
	// attached through — and it closes it outside the lock, because closing a
	// carrier is a syscall and holding the opener's mutex across one would
	// stall every other pane's open.
	winner := o.client
	o.mu.Unlock()
	_ = c.Close()
	_ = o.adoptConnectionTable(ctx, winner)
	return winner, string(installed.Generation), nil
}

func (o *localHelperOpener) isInstalledTransport(c *helperclient.Client) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.client == c
}

// olderTransportClient keeps one subscription carrier per previous generation
// reached by readopt. Attachment clients keep their own session lifetimes.
func (o *localHelperOpener) olderTransportClient(ctx context.Context, generation proto.GenerationID) (*helperclient.Client, error) {
	return o.transportClient(ctx, generation, "", version.BuildIdentity{})
}

func (o *localHelperOpener) transportClient(ctx context.Context, generation proto.GenerationID, binary string, release version.BuildIdentity) (*helperclient.Client, error) {
	o.mu.Lock()
	existing, dir, panes, reverse := o.olderTransport[generation], o.dir, o.paneConns, o.reverse
	farConns := o.farConnections
	if existing != nil {
		select {
		case <-existing.Done():
			// Keep the daemon's identity routable until a new carrier wins.
			delete(o.tableReads, existing)
		default:
			o.mu.Unlock()
			return existing, nil
		}
	}
	o.mu.Unlock()
	c, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir: dir, Generation: generation, Binary: binary, Release: release, Log: o.log, Reverse: reverse,
		OnConnectionEvent: helperConnectionEvents(panes, farConns),
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errLocalEndpointUnreachable, err)
	}
	o.mu.Lock()
	winner := o.olderTransport[generation]
	if winner == existing {
		if o.olderTransport == nil {
			o.olderTransport = make(map[proto.GenerationID]*helperclient.Client)
		}
		o.olderTransport[generation] = c
		winner = c
	}
	o.mu.Unlock()
	if winner != c {
		_ = c.Close()
		return winner, nil
	}
	return c, nil
}

// LocalSessions reaches this machine's daemon for the generation a carried-over
// binding names, and answers with the sessions it holds.
//
// IT DIALS THE GENERATION THE BINDING NAMES, NOT THE ONE THAT IS INSTALLED. The
// socket's name carries the generation (endpoint.Path), and the binding carries
// the generation its session was spawned by. Those two are the same only while
// the build has not changed — and the case that matters is exactly the one
// where it has: a person updates nocx, the OLD daemon is still holding their
// shells, and the generation to ask about is the old one. Asking the installed
// generation instead would report every surviving session as unreachable the
// first time somebody updated, which is a falsehood about half the users.
//
// IT NEVER STARTS A DAEMON, and that is not an optimisation: a probe that
// spawned a helper would turn "was this session still there" into a process
// nobody asked for, and would make the answer to the question depend on the
// act of asking it. So the Binary is EMPTY — this caller may not start one,
// which is a state helperlocal.Config names in its own words — and a machine
// with nothing serving answers endpoint.ErrNoEndpoint. A failure, and therefore
// `unknown`: never `absent`, because nothing said the session was gone.
//
// A NIL ANSWER MEANS NOBODY MAY BE ASKED: no endpoint directory, or no
// generation to name. The caller's own `noInventory` stands.
//
// THE CONNECTION IS RELEASED BEFORE THIS RETURNS, whatever the answer, and
// that is stated here because it is the one thing an ask's caller must know:
// nothing of the ask outlives the question. What carries a re-attached pane's
// attachment is the coordinator's own connection to this machine's daemon,
// which Attach takes and whose generation is the one the binding named.
func (o *localHelperOpener) LocalSessions(ctx context.Context, generation string) ([]helperclient.SessionEntry, error) {
	o.mu.Lock()
	dir := o.dir
	o.mu.Unlock()
	if dir == "" || generation == "" {
		return nil, nil
	}
	c, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir:        dir,
		Generation: proto.GenerationID(generation),
		// EMPTY: this caller may not start a helper. See this method's own
		// doc — a probe is not a spawn.
		Binary: "",
		Log:    o.log,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errLocalEndpointUnreachable, err)
	}
	defer func() { _ = c.Close() }()
	entries, err := c.Sessions(ctx)
	if err != nil {
		// WRAPPED IN THE SAME SENTINEL, and this half is the one that is easy
		// to miss: a handshake that completed and a connection that then went
		// away reports a loss, not a dial failure, and an unwrapped one would
		// fall through to causeFor's generic branches and be described as a
		// host that refused or timed out. It is still this machine's helper
		// that did not answer the question.
		return nil, fmt.Errorf("%w: %w", errLocalEndpointUnreachable, err)
	}
	return entries, nil
}

// ClaimGeneration names the install generation this opener will spawn under,
// read at claim time (transport.ClaimGenerationNamer, nocx-oalo1.8.7).
//
// It is the generation the durable claim is written under, and therefore the
// only generation a later restart may ask "is the request this key named still
// running". Reading it BEFORE the spawn is the point: a build updated between
// the claim and the restart changes what is installed, and the claim must name
// the daemon that actually holds the key table.
func (o *localHelperOpener) ClaimGeneration() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.installed.Generation)
}

// CloseClaimedSession asks ONE install generation whether the request a durable
// claim recorded is over, and settles it when it is (nocx-oalo1.8.7, design
// §5.2).
//
// IT MAY NOT START A DAEMON, exactly as LocalSessions may not: a claim is only
// live if something is already serving its generation's socket, and a probe
// that started a helper would answer its own question with a process nobody
// asked for. Binary is therefore empty; a generation with nothing serving
// answers endpoint.ErrNoEndpoint, which is an error and leaves the claim for a
// later start.
//
// The generation is the CLAIM'S, not what this build installed: a person who
// updated nocx still has the old daemon holding the shell the old claim refers
// to, and asking the new generation would answer for a key table that never
// held it.
func (o *localHelperOpener) CloseClaimedSession(ctx context.Context, generation, key string) (helperclient.ClaimOutcome, error) {
	o.mu.Lock()
	dir := o.dir
	o.mu.Unlock()
	if dir == "" || generation == "" || key == "" {
		return helperclient.ClaimUnknown, nil
	}
	c, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir:        dir,
		Generation: proto.GenerationID(generation),
		// EMPTY: this caller may not start a helper. See this method's own doc.
		Binary: "",
		Log:    o.log,
	})
	if err != nil {
		return helperclient.ClaimUnknown, fmt.Errorf("%w: %w", errLocalEndpointUnreachable, err)
	}
	defer func() { _ = c.Close() }()
	outcome, err := c.CloseClaimedSession(ctx, generation, key)
	if err != nil {
		return helperclient.ClaimUnknown, fmt.Errorf("%w: %w", errLocalEndpointUnreachable, err)
	}
	return outcome, nil
}

// Attach takes this machine's daemon attachment for a session that is still
// running, over the connection THIS SESSION is re-attached on (hostedCarrier).
//
// THE CONNECTION IS PER SESSION AND NAMED BY THE BINDING'S GENERATION, not by
// what this build installed, and the reason is the one the ask already gives: a
// person updates nocx, the OLD daemon is holding their shells, and the generation
// to attach to is the old one. What that costs is stated where the pane's two
// halves meet — screenClient resolves the same connection, so the frame read and
// the attachment are always the same daemon.
//
// IT MAY NOT START A DAEMON, for the same reason the ask may not: a session is
// only there if something is already serving it, and a re-attachment that could
// start a helper would answering its own question with a process nobody asked
// for. Binary is therefore EMPTY, and nothing serving answers ErrNoEndpoint.
//
// THE CONNECTION OUTLIVES THIS CALL and is owned by the opener, closed when the
// coordinator closes (see sessionConn). It cannot be closed when the session
// ends, tempting as that is: the attachment lives ON the connection, and the
// session's own teardown sends its detach over it — a close raced against that
// would detach nothing and report the session's close as a failure. The
// attachment's own Close is what releases the daemon's subscriber; this
// connection then sits idle until the coordinator goes, which is exactly what
// the ordinary open's shared connection does between panes.
func (o *localHelperOpener) Attach(ctx context.Context, params proto.AttachParams, opts ...helperclient.AttachOption) (*helperclient.AttachedSession, error) {
	c, err := o.sessionConn(ctx, params.Session.Generation, params.Session.Session)
	if err != nil {
		return nil, err
	}
	return c.Attach(ctx, params, opts...)
}

// AdoptLifecycle asks this machine's daemon for the identity a taken-back
// session's shell is still speaking with (hostedCarrier, nocx-k6p18.31), over
// the SAME connection the attachment will be made on.
//
// The same connection, and not a new one, for a reason specific to this call:
// what it answers is the capability the shell has been stamping its frames
// with, handed to the holder the daemon considers the session's own
// coordinator. Asking over a connection that is not about to hold the session
// would be a second caller asking to be handed somebody else's authority.
// sessionConn is what makes "same" true — it opens the connection on the first
// of these two calls and answers with it on the second.
func (o *localHelperOpener) AdoptLifecycle(ctx context.Context, id helperclient.HostSessionID) (*proto.LifecycleLaunch, error) {
	c, err := o.sessionConn(ctx, proto.GenerationID(id.Generation), id.Session)
	if err != nil {
		return nil, err
	}
	return c.AdoptLifecycle(ctx, id)
}

// LifecycleComplete carries one already-authenticated completion DOWN over
// the SAME connection the re-attachment rides (hostedCarrier): the replacing
// coordinator's kernel authenticates the shell's completions, and the helper
// session that owns the pane is addressed on the connection that holds it —
// sessionConn's own pairing, for the reason AdoptLifecycle above gives.
func (o *localHelperOpener) LifecycleComplete(ctx context.Context, params proto.LifecycleCompleteParams) error {
	c, err := o.sessionConn(ctx, params.Session.Generation, params.Session.Session)
	if err != nil {
		return err
	}
	return c.LifecycleComplete(ctx, params)
}

// LifecycleEntered is LifecycleComplete's sibling for an authenticated
// environment entry (nocx-2v80t.3.21) — the same connection, for the same
// reason.
func (o *localHelperOpener) LifecycleEntered(ctx context.Context, params proto.LifecycleEnteredParams) error {
	c, err := o.sessionConn(ctx, params.Session.Generation, params.Session.Session)
	if err != nil {
		return err
	}
	return c.LifecycleEntered(ctx, params)
}

// localSessionConn is one re-attached session's connection: the client, and the
// generation its endpoint is named for — carried together because the screen
// read needs both, and a handle addressed to the wrong generation names nothing.
type localSessionConn struct {
	client     *helperclient.Client
	generation proto.GenerationID
}

// sessionConn answers with the connection one re-attached session rides,
// opening it on the first call for that session and reusing it afterwards.
//
// IT IS THE LOCAL ANALOGUE OF helperRegistry.hosts, and for the same reason:
// a pane's screen read has to reach the daemon that holds the session, and
// after an update that daemon is not the one this build installed. The remote
// route answers that with the helper channel it keeps per session (hostFor);
// this is the same map one carrier over, and it is deliberately the opener's
// rather than a second map anywhere else — `hosts` and this are the two
// halves of one fact, "which daemon holds this session", told per carrier.
//
// The daemon is DIALED AND NEVER STARTED: a session a binding names is held by
// a helper that is already serving, and this is only ever reached after the ask
// proved exactly that.
func (o *localHelperOpener) sessionConn(ctx context.Context, generation proto.GenerationID, sid string) (*helperclient.Client, error) {
	key := session.ID(sid)
	o.mu.Lock()
	if conn, ok := o.reattached[key]; ok {
		o.mu.Unlock()
		return conn.client, nil
	}
	dir := o.dir
	o.mu.Unlock()
	if dir == "" || generation == "" {
		return nil, errNoLocalGeneration
	}
	c, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir: dir, Generation: generation,
		// EMPTY: a re-attachment reaches a daemon that is serving, and never
		// starts one. See Attach's own doc.
		Binary: "",
		Log:    o.log,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errLocalEndpointUnreachable, err)
	}
	o.mu.Lock()
	if existing, ok := o.reattached[key]; ok {
		o.mu.Unlock()
		_ = c.Close()
		return existing.client, nil
	}
	if o.reattached == nil {
		o.reattached = map[session.ID]localSessionConn{}
	}
	o.reattached[key] = localSessionConn{client: c, generation: generation}
	o.mu.Unlock()
	return c, nil
}

// retryableLocalHelperOpen is the one refusal that means the helper generation
// is already retiring, plus transport loss while an open was in flight. A
// caller retries only after the old client ends; ordinary spawn refusals stay
// final and keep the shared client.
func retryableLocalHelperOpen(err error) bool {
	if errors.Is(err, helperclient.ErrLost) {
		return true
	}
	return helperDraining(err)
}

func helperDraining(err error) bool {
	var refusal *helperclient.RefusalError
	return errors.As(err, &refusal) && refusal.Code == proto.ErrCodeDraining
}

// helperRetireWaitTimeout bounds an open's wait for a retiring local
// generation's connection to end (nocx-398ca).
//
// The wait is for an EVENT — the daemon that refused the spawn with `draining`
// closing the connection it is no longer admitting on — and an event with no
// bound is not one. A daemon can refuse new spawns while it still has an
// admission in flight (lifecycle's closingAdmissions), and that admission may
// itself be a spawn waiting on a person at a password prompt: the connection
// then stays open for minutes, and this wait held the open — and its
// execution-lane permit — for exactly as long. Past this bound the open
// reports the refusal it already has, and a fresh one starts a fresh
// generation.
//
// Thirty seconds is the product's own shell-setup budget
// (remoteShellSetupTimeout): the event waited for is a daemon finishing the
// work it had already admitted, not network work of its own. A var so a test
// shrinks it rather than waiting it out, like gitOpenTimeout.
var helperRetireWaitTimeout = 30 * time.Second

// waitForClientLoss waits for the retiring generation to close its existing
// connections before the next open calls endpoint.Ensure. This is an event
// from the helper, not a guessed delay — and it is BOUNDED, because an event
// nobody can wait out would hold the open for ever (helperRetireWaitTimeout).
func (o *localHelperOpener) waitForClientLoss(ctx context.Context, c *helperclient.Client) error {
	if c == nil {
		return nil
	}
	timer := time.NewTimer(helperRetireWaitTimeout)
	defer timer.Stop()
	select {
	case <-c.Done():
		o.dropIfLost(c)
		return nil
	case <-timer.C:
		return fmt.Errorf("the retiring helper did not end its connection within %s", helperRetireWaitTimeout)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// dropIfLost forgets a connection that has ended, so the next open dials
// again. A connection that is merely refusing one spawn — a budget, a bad
// key — is KEPT: every other pane on this machine is attached through it, and
// tearing it down because one open failed would end their sessions to tidy up
// this one's failure.
func (o *localHelperOpener) dropIfLost(c *helperclient.Client) {
	select {
	case <-c.Done():
	default:
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.client == c {
		o.lastInstalledTransportInstance = c.InstanceID()
		o.client = nil
		delete(o.tableReads, c)
		o.connectedAt = time.Time{}
		o.connectFailure = "connection lost"
	}
}

// HelperStatus is what app.diagnostics may say about this machine's helper
// (nocx-3an1s.1.8): whether a connection is up, how long it has been up, and a
// bounded code when it is not. It never carries a path, an address or an
// error's text.
func (o *localHelperOpener) HelperStatus() diagnostics.HelperStatus {
	if o == nil {
		return diagnostics.HelperStatus{Known: true, Failure: "no helper opener"}
	}
	o.mu.Lock()
	c, since, failure, installed := o.client, o.connectedAt, o.connectFailure, o.installed
	o.mu.Unlock()
	if installed.Binary == "" {
		return diagnostics.HelperStatus{Known: true, Failure: "no helper installed"}
	}
	if c == nil {
		if failure == "" {
			failure = "no connection from this server"
		}
		return diagnostics.HelperStatus{Known: true, Failure: failure}
	}
	select {
	case <-c.Done():
		return diagnostics.HelperStatus{Known: true, Failure: "connection lost"}
	default:
	}
	connectedFor := time.Duration(0)
	if !since.IsZero() {
		connectedFor = time.Since(since)
	}
	return diagnostics.HelperStatus{Known: true, Connected: true, ConnectedFor: connectedFor}
}

// close releases the connection to the local daemon. It does NOT end the
// sessions behind it, and that is the point of the whole epic: the daemon goes
// on holding them, and the next coordinator asks it what it holds.
func (o *localHelperOpener) close() {
	o.mu.Lock()
	c := o.client
	o.client = nil
	kept := make([]*helperclient.Client, 0, len(o.reattached)+len(o.olderTransport))
	for _, conn := range o.reattached {
		kept = append(kept, conn.client)
	}
	o.reattached = nil
	for _, peer := range o.olderTransport {
		kept = append(kept, peer)
	}
	o.olderTransport = nil
	o.tableReads = nil
	o.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	// The re-attached panes' connections go with the coordinator, which is the
	// closing event they were given rather than the session's own end: the
	// daemon's subscriber was already released by the attachment's detach, and
	// what is left here is an idle socket per re-attached pane.
	for _, conn := range kept {
		_ = conn.Close()
	}
}

type sshPaneBinding struct {
	local            *localHelperOpener
	helperGeneration string
	client           *helperclient.Client
	connectionID     string
	generation       uint64
	confirmHostKey   func(string)
	authenticate     func(context.Context) (*platformLease, error)
}

type sshPaneBindingKey struct{}

type paneHold struct {
	locked chan struct{}
	refs   int
}

func (o *localHelperOpener) lockPaneHold(ctx context.Context, paneID string) (func(), error) {
	o.paneHoldsMu.Lock()
	if o.paneHolds == nil {
		o.paneHolds = make(map[string]*paneHold)
	}
	hold := o.paneHolds[paneID]
	if hold == nil {
		hold = &paneHold{locked: make(chan struct{}, 1)}
		o.paneHolds[paneID] = hold
	}
	hold.refs++
	o.paneHoldsMu.Unlock()
	unref := func() {
		o.paneHoldsMu.Lock()
		defer o.paneHoldsMu.Unlock()
		hold.refs--
		if hold.refs == 0 {
			delete(o.paneHolds, paneID)
		}
	}
	select {
	case hold.locked <- struct{}{}:
		return func() {
			<-hold.locked
			unref()
		}, nil
	case <-ctx.Done():
		unref()
		return nil, ctx.Err()
	}
}

// bindSSHConnection binds both delivery routes before selection can dial,
// deploy or start a far helper. The helper derives the identity its own acquire
// uses without opening a socket, so the pane sees the first handshake stage
// before its shell exists. The binding travels through fallback on the open's
// context so the same open never binds twice.
func (o *localHelperOpener) bindSSHConnection(ctx context.Context, cfg session.Config, client *helperclient.Client, target ssh.DialTarget) (sshPaneBinding, error) {
	if binding, ok := ctx.Value(sshPaneBindingKey{}).(sshPaneBinding); ok && binding.client == client {
		return binding, nil
	}
	if cfg.PaneID == "" {
		return sshPaneBinding{}, nil
	}
	unlock, lockErr := o.lockPaneHold(ctx, cfg.PaneID)
	if lockErr != nil {
		return sshPaneBinding{}, lockErr
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return sshPaneBinding{}, err
	}
	driver := o.paneConnections()
	fence, readopting := ctx.Value(readoptFenceKey{}).(readoptFence)
	if readopting && driver != nil && !fence.live(driver, cfg.PaneID) {
		return sshPaneBinding{}, errPaneMovedOn
	}
	policy := "never"
	if o.reconnectPolicy != nil {
		policy = o.reconnectPolicy()
	}
	id, err := client.BindConnection(ctx, ssh.WireDestination(target), cfg.PaneID, policy)
	if err != nil {
		if readopting && ctx.Err() != nil {
			// A reply can be lost after the helper registered the hold.
			releaseProvisionalSSHBinding(ctx, sshPaneBinding{client: client}, cfg.PaneID)
		}
		return sshPaneBinding{}, fmt.Errorf("name the ssh pane's connection: %w", err)
	}
	// THE CONNECTION AND THE DESTINATION TOGETHER, which is the pair the far
	// helper's decision is keyed by. The fingerprint is the pin the open was
	// built with when it has one; the authenticated value arrives a few lines
	// later in openSSH and updates this same entry.
	if o.farConnections != nil && o.isInstalledTransport(client) {
		fingerprint := ""
		if cfg.Remote != nil {
			fingerprint = hostKeyPinFromOptions(session.SSHOptionsFromConfig(cfg.Remote))
		}
		o.farConnections.Observe(farhelper.Connection{
			ID:                 id,
			Destination:        ssh.WireDestination(target),
			HostKeyFingerprint: fingerprint,
			State:              hostconn.Opening,
		})
	}
	transport.NotePaneSSHTarget(ctx, target)
	binding := sshPaneBinding{client: client, connectionID: id, confirmHostKey: func(fp string) {
		o.recordConfirmedConnection(id, target, fp)
	}}
	if driver != nil {
		// A RE-ADOPTION BINDS UNDER ITS FENCE (nocx-btsii); an open binds
		// unconditionally, because an open IS the new owner of the pane.
		if readopting {
			if !fence.live(driver, cfg.PaneID) {
				releaseProvisionalSSHBinding(ctx, binding, cfg.PaneID)
				return sshPaneBinding{}, errPaneMovedOn
			}
			generation, err := driver.RebindReadopt(client.InstanceID(), cfg.PaneID, id, fence.sessionID, fence.lifetime, fence.requireFact)
			if err != nil {
				// THE CONNECTION THIS ATTEMPT NAMED HAS NO PANE (nocx-btsii).
				// The helper was already asked to name it, so a refusal that
				// simply returned would leave a provisional hold nobody rides —
				// the same hold the consent path releases when its open stops.
				releaseProvisionalSSHBinding(ctx, binding, cfg.PaneID)
				if errors.Is(err, panedriver.ErrStaleEpoch) {
					return sshPaneBinding{}, errPaneMovedOn
				}
				return sshPaneBinding{}, err
			}
			binding.generation = generation
		} else {
			binding.generation = driver.BindFrom(client.InstanceID(), cfg.PaneID, id)
		}
		if cfg.ProfileMatchAmbiguous {
			driver.NoteAmbiguousProfileMatch(cfg.PaneID, binding.generation)
		}
		transport.BindPaneConnection(ctx, binding.generation)
	}
	return binding, nil
}

// recordConfirmedConnection is the one writer of a connection's confirmed host
// key to the far-helper source. Both open branches reach it: the local opener
// from its own authenticated lease, the remote branch from the lease that
// selected the far host's mode, and readopt from the adopted shell's
// verified host key.
func (o *localHelperOpener) recordConfirmedConnection(connectionID string, target ssh.DialTarget, fingerprint string) {
	if o.farConnections == nil || connectionID == "" || fingerprint == "" {
		return
	}
	o.farConnections.Observe(farhelper.Connection{
		ID:                 connectionID,
		Destination:        ssh.WireDestination(target),
		HostKeyFingerprint: fingerprint,
	})
}

// sshIntegrationModeFingerprintKey carries the authenticated selection into the local spawn.
type sshIntegrationModeFingerprintKey struct{}

// hostedOpeners is the one seam the transport asks, and the only thing in the
// composition root that knows a destination has two possible helpers.
//
// It is a DISPATCH and never a policy: the two openers each answer for what
// they own, and this only decides which one is asked first. Putting the branch
// here rather than inside either opener is what keeps `helperRegistry.
// OpenHosted` — already the most conditional function in its file — from
// growing another arm.
type hostedOpeners struct {
	local  *localHelperOpener
	remote *helperRegistry
}

// EndOpenOrder ends the open order racing for a pane, using the pane driver shared by the local and far opening paths.
func (h *hostedOpeners) EndOpenOrder(paneID string, generation uint64) {
	if h == nil || h.local == nil {
		return
	}
	h.local.endOpenOrder(paneID, generation)
}

// OpenHosted binds the SSH transport, selects the shell owner from the
// authenticated host record, and keeps the connection leased until that
// owner has acquired its own reference.
func (h *hostedOpeners) OpenHosted(ctx context.Context, cfg session.Config, claim string) (transport.HostedSessionOpen, bool, error) {
	if cfg.Kind == session.KindLocal || cfg.PlainSSH != nil {
		return h.local.OpenHosted(ctx, cfg, claim)
	}
	// THE ATTEMPT RESOLVES ITS DESTINATION ONCE (nocx-u0yy1).
	//
	// Everything that follows — the early bind, the far host's platform probe,
	// the script publish, the far helper's lane and socket, and this machine's
	// spawn — is one open and must answer one destination. Asking the resolver
	// per step is what let a probe authenticate on the alias's Port and the
	// shell go to 22 when ~/.ssh/config changed in between (ALX-999/ALX-1005).
	// A host the resolver cannot answer is refused here, before any step has
	// dialed.
	var target ssh.DialTarget
	if cfg.Remote != nil {
		resolved, err := h.local.resolvePaneTarget(ctx, cfg)
		if err != nil {
			return transport.HostedSessionOpen{}, true, err
		}
		target = resolved
		ctx = withOpenSSHTarget(ctx, cfg.Host, target)
	}
	var binding sshPaneBinding
	if cfg.PaneID != "" && cfg.Remote != nil && h.local.paneConnections() != nil {
		client, helperGeneration, err := h.local.connect(ctx)
		if err != nil {
			return transport.HostedSessionOpen{}, true, err
		}
		binding, err = h.local.bindSSHConnection(ctx, cfg, client, target)
		if err != nil {
			return transport.HostedSessionOpen{}, true, err
		}
		binding.local = h.local
		binding.helperGeneration = helperGeneration
		binding.authenticate = func(ctx context.Context) (*platformLease, error) {
			attemptID, endAttempt := h.local.attempts.begin(ctx, target)
			defer endAttempt()
			lease, err := h.local.holdConnection(ctx, target, attemptID)
			if err != nil {
				return nil, markJumpHostKeyError(target, err)
			}
			return &platformLease{helperProbeLease: &helperProbeLease{lease: lease}, host: target.Host}, nil
		}
		ctx = context.WithValue(ctx, sshPaneBindingKey{}, binding)
	}
	opened, hold, selected, err := h.remote.openHoldingLease(ctx, cfg, claim)
	defer hold.release()
	if selected {
		// Consent and Local Network waits own their next open. Release this
		// attempt's provisional hold so the helper does not dial in parallel.
		var ask *transport.ErrHelperConsentNeeded
		waitForLocalNetwork := isLocalNetworkDialRefusal(err)
		if waitForLocalNetwork || errors.As(err, &ask) {
			releaseProvisionalSSHBinding(ctx, binding, cfg.PaneID)
		}
		if waitForLocalNetwork {
			return opened, true, localNetworkOpenRefusal(ctx)
		}
		if err == nil && opened.Session != nil && binding.connectionID != "" && opened.AcceptFirst == nil {
			h.local.paneConnections().AdoptSession(cfg.PaneID, binding.connectionID, string(opened.Session.ID()), string(opened.Session.Identity().InstanceID), binding.generation)
		}
		return opened, true, err
	}
	if hold != nil && hold.modeFingerprint != "" {
		ctx = context.WithValue(ctx, sshIntegrationModeFingerprintKey{}, hold.modeFingerprint)
	}
	return h.local.OpenHosted(ctx, cfg, claim)
}

func releaseProvisionalSSHBinding(ctx context.Context, binding sshPaneBinding, paneID string) {
	if binding.client == nil {
		return
	}
	detached := context.WithoutCancel(ctx)
	scope := catalog.BeginInternal(detached, catalog.OpInternalSshRelease)
	defer scope.Complete()
	releaseCtx, cancel := context.WithDeadline(catalog.WithScope(detached, scope), scope.Deadline())
	defer cancel()
	if err := binding.client.ReleaseConnection(releaseCtx, paneID); err != nil {
		log.From(ctx).Warn("SSH open could not release its provisional connection", "pane", paneID, "error", err)
	}
}

var _ transport.HelperSessionOpener = (*hostedOpeners)(nil)
