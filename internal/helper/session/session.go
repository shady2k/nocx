package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/emulator"
	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/sessionruntime"
)

// One host session: a PTY, its process group, its bounded output window, its
// readers, and the one write capability among them (D3).
//
// # The interval this object draws, and both of its ends
//
// A session exists in the inventory FROM the moment its PTY exists — never
// before, so a spawn that failed leaves nothing to find — UNTIL close-session
// ends it (nocx-k6p18.7). A coordinator dying, a connection being replaced, an
// attachment being dropped and the PROCESS ITSELF exiting are all inside that
// interval: an exited session stays in the inventory carrying its status,
// because the coordinator that will want that status may not exist yet.

// Process is the PTY the helper owns: the seam between this package and
// internal/pty. It is an interface so the service can be tested without a real
// shell, and it is deliberately the SHAPE internal/pty.LocalPty already has —
// this package does not get to invent a second PTY vocabulary.
type Process interface {
	io.ReadWriteCloser
	Resize(ctx context.Context, cols, rows, xpixel, ypixel uint16) error
	// Done closes when the process has ended and WaitErr has been recorded.
	Done() <-chan struct{}
	// WaitErr is what waiting on the process returned, and whether it has
	// been captured yet. Written before Done fires.
	WaitErr() (error, bool)
	Pid() int
	Shell() string
	// ForegroundProcessGroup is the group the terminal is currently giving
	// input to — the OS's answer to "what is running in here right now".
	ForegroundProcessGroup() (int, error)
}

// LifecycleProcess is implemented by a spawner when a session requested the
// authenticated descriptor channel. The helper moves this stream only.
type LifecycleProcess interface {
	Lifecycle() io.ReadWriteCloser
}

// ProcessGroupSignaller is the optional process-group control seam. The
// helper's local PTY implements it; tests and platforms without POSIX process
// groups can omit it and receive a named refusal.
type ProcessGroupSignaller interface {
	SignalProcessGroup(pgid int, sig syscall.Signal) error
}

// SpawnRequest is what the helper decided to launch, after the wire's params
// have been clamped and resolved. The SHELL is not in it: the composition root
// chooses it (see LocalSpawner), because no caller over the wire may name a
// command — host.Register refuses argv-shaped params, and this is the same
// rule one layer in.
type SpawnRequest struct {
	PlainSSH *proto.PlainSSHLaunch
	// Agents is the enabled agent set the launched shell's wrappers are
	// generated from (nocx-t5e7d), carried from the request that asked for the
	// pane and never resolved here: this process must not read the app
	// directory (see proto.SpawnParams.Agents).
	Agents []string
	// SessionID is minted by the helper before launch so the in-memory shell
	// integration can identify the session without an installed script.
	SessionID string
	Cwd       string
	Env       map[string]string
	Cols      uint16
	Rows      uint16
	// XPixel/YPixel are the client's cell metrics in TIOCSWINSZ's own units
	// — the WHOLE text area in pixels — and zero means the client has not
	// measured itself yet. They reach the pty's winsize at spawn; the
	// per-cell metric the runtime commits is decoded at the one boundary,
	// cellGeometry.
	XPixel    uint16
	YPixel    uint16
	Lifecycle *proto.LifecycleLaunch
	// AgentToolToken is the bearer that admits this pane's far agent, minted by
	// the coordinator that asked for the pane (nocx-50w7p.16 for the ssh route,
	// nocx-e2bws for this one). It travels into the launch options and from
	// there into the DESCRIPTOR the shell reads — never the environment block,
	// never argv — because the far agent presents it to the endpoint, which
	// admits nothing a bearer does not answer for.
	//
	// It exists on this request because a pane the far host's own helper spawns
	// is a pane this coordinator cannot admit by process ownership either: the
	// shell is on another machine, and the interval is opened by this value.
	AgentToolToken string
	// AgentToolEndpoint is THIS request's own tool endpoint on the helper's
	// machine — the caller's socket, which the launch renders as the shell's
	// NOCX_TOOL_SOCKET. It is carried per request rather than held by the
	// spawner, because the daemon outlives its callers and serves several of
	// them: a value fixed at the daemon's start describes whichever
	// coordinator started it, and a pane opened by another one would carry
	// it (nocx-50w7p.18). Empty means this caller runs no endpoint, and the
	// launch then renders no NOCX_TOOL_SOCKET at all.
	AgentToolEndpoint string
}

// Spawner starts a shell under a PTY. One implementation reaches internal/pty;
// a test's reaches nothing.
type Spawner interface {
	Spawn(req SpawnRequest) (Process, error)
}

// SSHSpawnRequest is what the helper decided to open on a FAR host, after the
// wire's params have been validated: a resolved destination, the shape of the
// session, and the two launch decisions the spawner needs.
//
// There is no command here, and there is no way to put one: the remote command
// is the launch carrier, built by the spawner from internal/shellintegration.
// What the caller decides is a DESTINATION and whether this session
// integrates, which is the same division SpawnRequest draws between the
// environment and the program.
type SSHSpawnRequest struct {
	// SessionID is minted by the service before the channel is opened, so the
	// launcher can identify the session on the far side without an installed
	// script — the same reason SpawnRequest carries one.
	SessionID string
	// Destination is the resolved address, account and identity. The helper
	// dials exactly this and resolves nothing.
	Destination proto.SSHDestination
	// AcceptOnTrust and HostKeyFingerprint are the caller's two statements
	// about the host key: whether a key nobody recorded may be trusted, and
	// which key the caller expects. See proto.SSHSpawnParams.
	AcceptOnTrust      bool
	HostKeyFingerprint string
	// Reconnect asks the spawner to close the destination's existing
	// connection before it opens the shell (design §5.3: "Reconnect closes the
	// socket first"). A stalled connection is still pooled, so without this the
	// shell joins it and parks behind the dead flow.
	Reconnect bool
	// Shell is the far shell the launcher is built for.
	Shell proto.SSHShellKind
	// Mode is the integration method the HOST keeps, carried through
	// UNINTERPRETED. The gate that decides whether a mode integrates is
	// hostmode.Mode.DeliversScripts() and it has one owner: the spawner asks
	// it, in the build-tagged file, and a second copy of the predicate here
	// would be a second answer to one question (AD-8).
	Mode proto.SSHMode
	// AgentToolEndpoint is THIS request's own tool endpoint on the helper's
	// machine: what every connection arriving on the far-side tool socket is
	// forwarded into. It is a second value beside AgentToolSocketPath because
	// it is a second machine — that one is a path on the far host, this one is
	// a socket here — and it travels per request for the reason SpawnRequest's
	// does: the daemon serves several coordinators, and a pane's tool
	// connections belong to the one that opened the pane (nocx-50w7p.18).
	// Empty means this caller runs no endpoint, and a far socket path with
	// nothing behind it is then refused by name before anything is dialed.
	AgentToolEndpoint string
	// AgentToolToken is the bearer that admits this pane's far agent, minted by
	// the coordinator that opened the pane and handed to the far launcher for
	// the frame it reads into a non-exported variable (nocx-50w7p.16). It is a
	// secret and this struct is not a place it rests: it goes into the launch
	// options, which render it into the descriptor, and nowhere else.
	AgentToolToken string
	// AgentToolsAbsent is why this pane's agent gets no tool surface, from the
	// closed set internal/shellintegration owns, or empty when nocx did not say
	// (nocx-e2bws). It reaches the launcher's environment as a code; the SHELL
	// renders the sentence a person reads.
	AgentToolsAbsent string
	Cols             uint16
	Rows             uint16
	// Lifecycle is the caller's request for the authenticated lifecycle
	// channel. The spawner opens the far side's loopback listener for it,
	// renders its addressing into the launcher, and puts the BEARER in frame 2
	// — never in the command, because a bearer nothing can spend is a
	// credential minted for nobody. A request the pane cannot honour (the far
	// side refused a listener, or the far shell could not be integrated) is
	// refused by name, or answered with a session whose lifecycle window does
	// not exist and whose `adopt-lifecycle` is therefore null.
	Lifecycle *proto.LifecycleLaunch
	// KeepaliveInterval is how often the connection this session rides should
	// be probed, on exactly the terms ssh.ConnectConfig's field already states
	// for the coordinator's non-helper dials — zero means the connection
	// manager's own default, never "no probing": since nocx-oalo1.4.3 the
	// connection's ONE prober is the supervisor's, and a profile's silence has
	// no say in whether a connection is watched. It travels per request
	// because the helper holds the connection (ADR-0057) and has no profile of
	// its own to read an interval from (nocx-y6fh7 item 6).
	KeepaliveInterval time.Duration
	// OnLiveness is called every time this session's prober learns something
	// about the far end's reachability, for as long as the channel is open:
	// whether it answered this round, and the round trip when it did (zero
	// when it did not, or when nothing has been measured yet). Nil is
	// ordinary — a caller that wants no observation (a probe, a test) passes
	// none — and the spawner never invents a value to report through it.
	//
	// Spelled as two primitives rather than internal/ssh's own Reachability
	// type on purpose: this file has no nocx_local_ssh build tag, and
	// internal/ssh is in the untagged helper's forbidden dependency graph
	// (internal/helper/deploy/dependency_test.go) — an ssh client must never
	// reach the artifact written to somebody else's host. The tagged half
	// (spawn_ssh.go) is where Reachability's two fields cross into these two
	// arguments.
	OnLiveness func(responsive bool, roundTrip time.Duration)
}

// SSHSpawner opens one shell channel on a far host and adapts it to Process.
//
// # Why it is a separate interface, and why nil is an answer
//
// A session whose process is a remote shell channel needs an ssh client, and a
// helper carries one only when it was built with nocx_local_ssh (plan §1): the
// artifact written to a host we do not own links none. So this seam is nil in
// every untagged build, and a spawn-ssh that reaches one is REFUSED BY NAME
// rather than answered with a session that cannot work — the same answer
// cmd/nocx-helper gives for the whole ssh service, one op in.
//
// It takes a context because the connection to ask is the REQUEST's, not the
// service's: a helper serves several coordinators at once (D12), and the
// credential and the host-key verdict belong to the one that asked.
type SSHSpawner interface {
	SpawnSSH(ctx context.Context, req SSHSpawnRequest) (Process, error)
}

// Inspector is the OS-evidence seam (D10), and it draws two distinctions
// rather than one.
//
// NIL means nobody could be asked at all — a pid the kernel no longer has, or
// a platform with no implementation. Never an empty record, because an empty
// record decodes as "we looked and there is nothing".
//
// A non-nil observation naming a diagnostic in Unavailable means it WAS asked
// and could not answer that one. That case used to look like the first, and it
// is the whole of nocx-k6p18.10: a reader that cannot tell them apart falls
// back to the launch record and shows where a shell started as though it were
// where the shell is (see inspect.go).
type Inspector interface {
	Observe(pid, foregroundPgid int) *proto.Observation
}

// Sink is the connection this helper is currently speaking on. It is a
// per-connection object, bound and released as connections come and go, and
// nothing durable holds a reference to it: an attachment dies with its
// connection, a host session does not (D2).
type Sink interface {
	SendSessionData(proto.SessionFrame) error
	SendLifecycleData(proto.SessionFrame) error
	SendNotification(proto.Notification) error
	// SendScreenFrame writes one screen-plane frame: one part of one full
	// snapshot the session's runtime published, for the subscriber the
	// frame names. The drain that parks on the runtime's Ready is its only
	// caller.
	SendScreenFrame(proto.ScreenDataFrame) error
	// SendOutputRows writes one rows-plane frame: one batch of the rows the
	// session's runtime handed over as they left the screen (nocx-2v80t.3.6),
	// for the subscriber the frame names. The pump that drains the session's
	// row bridge is the only sender; the payload is the document bytes and
	// the frame's own encoding happens here, at the carrier.
	SendOutputRows(proto.OutputRowsFrame) error
	// SendIntervalEnd writes one end marker: one interval's boundary, after
	// every row that belongs to it, on the same ordered carrier.
	SendIntervalEnd(proto.IntervalEndFrame) error
	// SendClearBoundary writes one sighted erase-saved-lines
	// (nocx-2v80t.3.17), on the same ordered carrier as the rows and the
	// end markers, in the position it occurred.
	SendClearBoundary(proto.ClearBoundaryFrame) error
	// SendEffectFrame carries one identity-bearing non-visual runtime effect.
	// It is separate from screen snapshots so re-sending cells cannot repeat it.
	SendEffectFrame(proto.EffectFrame) error
}

// push. It is AD-10's own constant and the same value internal/transport uses,
// restated here rather than imported because the helper may not depend on the
// coordinator's transport — a survival component that must stay compatible
// across generations has no business importing the WebSocket layer (D3).
//
// The floor invariant D8 asks for is enforced against it rather than merely
// documented: Limits refuses a MinWindowBytes at or below two of these, so a
// window's capacity always binds LATER than the credit window. With a window
// no larger than the allowance the pump could never fall behind the base, the
// reset path would be unreachable, and the credit accounting would silently
// become the only bound — a window that looks configured and is not.
const creditLimit = 64 * 1024

// subscriber is one reader of one session's output. The cursor is the
// SUBSCRIBER's and outlives the connection that carried it (D2), which is why
// `ack` is keyed by subscriber and session and never by attachment.
type subscriber struct {
	id                  proto.SubscriberID
	raw                 [16]byte
	outputStartSequence uint64

	// screenCons is this subscriber's own consumer of the session runtime's
	// screen deliveries, and screenDone closes when its drain ends. One per
	// subscriber, because what each reader of the screen is owed differs:
	// a mid-session attacher is owed one snapshot at the current revision
	// while an established reader is owed the stream.
	screenCons  sessionruntime.Consumer
	screenDone  chan struct{}
	screenDrain chan struct{} // session shutdown requests a final pass

	// sent is where this reader's pump has pushed to; acked is what the
	// reader confirmed receiving. sent − max(acked, base) is what is in
	// flight, and creditLimit bounds it.
	//
	// acked is floored at the window's base on a reset, and that is not
	// bookkeeping: without it a reader that reset was still charged for bytes
	// it was never sent, so it sent none, so nothing was acked, so the window
	// stayed shut. internal/transport paid for that lesson in creditFloor and
	// it is the same lesson here.
	sent               proto.StreamOffset
	acked              proto.StreamOffset
	lastBoundaryOffset proto.StreamOffset

	// lifecycleSent/lifecycleAcked are the cursor pair for the independent
	// lifecycle window. They never share PTY offsets.
	lifecycleSent  proto.StreamOffset
	lifecycleAcked proto.StreamOffset

	// cursorMu guards the reader cursor, which the serving pump advances while
	// ack requests may advance the confirmed side concurrently.
	cursorMu sync.Mutex
	wake     *gate

	stop          context.CancelFunc
	done          chan struct{}
	lifecycleWake *gate
	lifecycleDone chan struct{}
	// sink is the connection this subscriber's pump writes to. It is captured
	// at attach: a pump must not start writing to a connection that replaced
	// the one it was attached on.
	sink       Sink
	attachment proto.AttachmentID
}

// subscribersLocked snapshots the bound subscribers under s.mu, the read the
// row pump's fan-out starts from.
func (s *hostSession) subscribersLocked() []*subscriber {
	out := make([]*subscriber, 0, len(s.subs))
	for _, sub := range s.subs {
		out = append(out, sub)
	}
	return out
}

type attachment struct {
	id         proto.AttachmentID
	subscriber proto.SubscriberID
	sink       Sink
}

// hostSession is one PTY and everything the helper knows about it.
type hostSession struct {
	terminationMu sync.Mutex
	lifecycleWin  *window
	// lifecycleLaunch is the coordinator-minted identity this session's
	// shell was started with, kept so a REPLACING coordinator can take the
	// domain over instead of dropping every frame the shell sends
	// (nocx-k6p18.31). Immutable after spawn and nil for a conventional
	// session. It is never part of the inventory: it carries bearer values,
	// and it is answered only to a caller that asks for it by session id.
	lifecycleLaunch *proto.LifecycleLaunch
	id              proto.HostSessionID
	raw             [16]byte
	workspace       proto.WorkspaceID
	// key is the idempotency key the spawn carried, or empty (L7). It is held
	// so the row's removal can release the claim in the same critical section
	// that removes the row — the closing end of the interval "a key names its
	// session from before the fork until the row leaves the inventory". It is
	// never reported: the key is the CALLER's record and the helper is only
	// asked to honour it, not to publish it.
	key              string
	startedAt        time.Time
	idleTTL          time.Duration
	unattachedAt     time.Time // guarded by mu; reset only when last attachment leaves
	expiring         bool      // guarded by mu; fences attach against expiry selection
	launch           proto.LaunchRecord
	proc             Process
	lifecycleCounted bool // guarded by Service.mu; true while the row keeps the daemon alive
	// delivered, answers and withdrawn decide who may end a spawn's session,
	// and all three are guarded by Service.mu because all three are decided in
	// the critical sections that resolve, hand over and report the session's
	// idempotency claim (nocx-ouru5.1.5; nocx-ouru5.1.9 for the counting).
	//
	//   - answers counts the answers that name this session and have not been
	//     reported yet: the spawn that made it, plus every retry the claim has
	//     handed it to. Ownership is a fact about the SET — a retry is given the
	//     id before its own answer is written, so that answer may still be the
	//     one that reaches somebody.
	//   - delivered is true once one of those answers was written to a caller
	//     that was still there. From then on the session is that caller's, and
	//     no later answer's failure may end it.
	//   - withdrawn is true once the last answer has been reported as reaching
	//     nobody and the spawn that made the session has decided to end it. It
	//     stops the claim from handing out a session that is about to be removed.
	//
	// delivered and withdrawn are never both true.
	delivered bool
	answers   int
	withdrawn bool
	win       *window
	// runtime is this session's ONE terminal-state owner (ADR-0066): the
	// emulator, the modes the program set, the committed geometry and the
	// answers to the program's own questions. It is created in spawn before
	// the first byte of output is read, and it lives exactly as long as the
	// session does — an enrolment, an attachment and a coordinator coming and
	// going are all inside that interval and none of them creates it or ends
	// it (requirement 5 of nocx-ygxjv.12).
	runtime                  *sessionruntime.Session
	screenVisibilityRevision uint64 // scoped to the current helper writer, under mu
	// scrollback is the live-history setting this helper session was given.
	// It is separate from the emulator's bounded capture floor: at zero the
	// runtime still captures departures, while historyPage serves no rows.
	scrollback atomic.Uint64

	// screen is the emulator the runtime directs. It is held here for its
	// LIFETIME and not for its behaviour: every read and every write goes
	// through runtime, and Close is this object's to call because a runtime
	// does not own the pair it was handed ("a runtime does not create a
	// terminal, it directs one").
	screen          emulator.Terminal
	log             *slog.Logger
	lifecycleBudget int64
	// owner is this session's one I/O owner (nocx-6q1uh.3, spec §5): the
	// goroutine that alone orders output ingest, runtime replies, client
	// frames, intents and resize, and the only thing that ever calls
	// s.proc.Read or s.proc.Write. It exists for the life of the session
	// exactly like runtime and screen do — built in spawn before the first
	// byte is read, ended in stop.
	owner *sessionOwner
	// tokens is this session's one-shot token book (nocx-6q1uh.4, spec
	// §6.2), the SAME instance finishSpawn binds to owner via SetTokens —
	// this copy is what a snapshot/target RPC handler (nocx-6q1uh.5) reaches
	// through hs rather than through the owner, which it has no handle on.
	tokens *tokenBook
	// now is this session's clock, for the retained-snapshot ring below —
	// s.now (Service's own seam) in production, a fake clock in a test that
	// wants to drive snapshotMaxAge without a real wait.
	now func() time.Time
	// snapMu, snapNext and snapRing are the retained-snapshot ring
	// (nocx-6q1uh.4, spec §6.1, snapshots.go): snapNext mints each
	// SnapshotID from 1, and snapRing holds the last snapshotRing of them,
	// indexed by id modulo the ring's width.
	snapMu   sync.Mutex
	snapNext SnapshotID
	snapRing [snapshotRing]*retainedSnapshot

	mu          sync.Mutex
	subs        map[proto.SubscriberID]*subscriber
	attachments map[proto.AttachmentID]*attachment
	// rowMu guards the row bridge's hand-off (rows.go): the runtime's
	// RowStream appends one emission per drained feed under rowMu — an
	// append never blocks the caller, unlike a full channel's send — and the
	// pump below drains them in the same order. rowState is whether the
	// bridge records (nocx-2v80t.3.36), and rowStreamNext is the index one
	// past the last batch the runtime handed over, recorded or not — where
	// the incomplete marker says recording stopped when a marker overflows.
	rowMu               sync.Mutex
	packing             rowPacker // guarded by rowMu
	rowQueue            []rowEmission
	rowState            rowRecording
	rowStreamNext       uint64
	outputStartRow      uint64
	outputStartAnchor   *proto.OutputStartScreenAnchor
	outputStartKnown    bool
	outputStartSequence uint64
	// rowWake wakes the pump when the queue was empty and a new emission
	// arrived; capacity 1, because a pending wake means "the queue is
	// non-empty" and coalesces the same way a watermark does — the pump
	// drains to empty before waiting on it again, so a coalesced wake
	// never loses an emission.
	rowWake chan struct{}
	// rowsDone ends the pump; rowsConfirmed is the coordinator's
	// acknowledged "written up to here" mark (rows.go).
	// rowBufferBytes bounds the row buffer — the bytes the queue may hold,
	// set at spawn from the person's setting (nocx-2v80t.3.36) — and
	// rowQueuedBytes is what it holds now; rowsIncomplete counts every block
	// that ended without its rows: a buffer overflow (nocx-2v80t.3.36) and
	// every emission the shutdown drain gave up on (nocx-2v80t.3.54).
	// owedMarker is an incomplete marker no subscriber took, stated before
	// the next delivery (rows.go, nocx-2v80t.3.38). The pump's alone.
	owedMarker            *rowEmission
	rowBufferBytes        int64
	rowQueuedBytes        int64 // FIFO owner's charge in rowPool
	rowPool               rowBytePool
	resendWindow          []retainedRowSpan // original indexed rows kept until a proven prefix ack
	resendReclaimed       uint64
	rowsIncomplete        atomic.Uint64
	rowBufferOverflows    atomic.Uint64 // ADR-0075 helper-pool exhaustion, distinct from live-tier shortfall
	rowsLiveRetentionLost atomic.Uint64
	rowsDone              chan struct{}
	// rowsDrainDone, once armed by requestRowsDrain, is closed by the pump
	// the moment its queue is next empty with nothing owed (rows.go,
	// nocx-2v80t.3.52) — the event stop() waits on, under rowMu since it is
	// written from stop()'s goroutine and read from the pump's.
	rowsDrainDone chan struct{}
	// The shutdown drain's one-way give-up state, all under rowMu
	// (nocx-2v80t.3.54). rowDrainAbandoned latches the FIRST abandonment:
	// one drain-time send ran past stopGrace, or stop()'s own wait on the
	// drain ran out — past it nothing further is attempted, and whatever is
	// left is stated as a loss rather than silently dropped.
	// rowSending/rowInFlight name the send the pump currently has on the
	// wire, so the side that stops waiting can still count what it cannot
	// see finish; rowSendSeq numbers the sends and rowLossCountedSeq names
	// the one send whose loss the sweep already stated, so the pump
	// returning from that same send never states it twice.
	rowDrainAbandoned bool
	rowSending        bool
	rowInFlight       rowEmission
	rowSendSeq        int
	rowLossCountedSeq int
	rowsConfirmed     uint64
	// resendDue is the row pump's flag (rows.go): an emission reached zero
	// subscribers, a reader was replaced before its detach arrived, or a
	// reader attached while rows remained unconfirmed; in each case the next
	// reader owes a read-back from the retained window
	// (nocx-zg3k3.5.3). Guarded by rowMu because attach/detach arm it too.
	resendDue bool
	// resendEnds is the row pump's list of the interval ends its drops
	// took (rows.go, nocx-zg3k3.5.3): the boundaries the coordinator's
	// return is handed again. Guarded by rowMu — the pump writes it, and
	// a test waits on it as the observable that the drop was recorded.
	resendEnds []droppedEnd
	writer     *proto.SubscriberID
	writerAtt  proto.AttachmentID
	sudoGrant  *hostSudoGrant
	epoch      proto.LeaseEpoch
	exit       *proto.SessionExitStatus
	// exitedAt is when watchExit recorded exit, on the Service's clock seam
	// (s.now, never wall time directly) — what the unclaimed-session TTL and
	// eviction-under-pressure measure age against (nocx-isjh4). Zero while
	// exit is nil.
	exitedAt time.Time
	stopped  bool
}

// exitInfo reports, under one lock, whether this session's shell has exited,
// when, and whether a coordinator currently holds an attachment on it. The
// three are read together because expiry and eviction both ask exactly one
// question of a session — "is this an exited session nobody can still need"
// — and a caller comparing three separately-timed reads could see one that
// exited and was then attached, or was attached and then detached, as
// something it never actually was at any single instant (nocx-isjh4,
// amendments 3 and 4).
func (s *hostSession) exitInfo() (exited bool, at time.Time, attached bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exit != nil, s.exitedAt, len(s.attachments) > 0
}

// pump is gone (nocx-6q1uh.3): reading, ingesting and delivering to the
// window are now the session's I/O owner's (owner.go, ingestOne/drainLocal/
// handleReadEvent), for the reason its own doc names — this method took no
// lock BECAUSE hostSession.write held one across proc.Write, and holding one
// across a write is exactly what stalled a pane whose program floods output
// and never reads its input (nocx-6q1uh.1). The owner replaces the lock
// rather than working around it: everything pump did — ingest before
// delivering to win, log a failure without stopping the move, close the
// window on EOF or an error — is now that goroutine's, and it never
// contends with a write because nothing it does blocks on one.

// lifecyclePump moves raw lifecycle bytes from the helper-owned shell channel
// into its bounded window. No decoder or policy exists on this host.
func (s *hostSession) lifecyclePump(stream io.ReadWriteCloser) {
	buf := make([]byte, pageSize)
	// THE ONE FACT THAT SPLITS THE HELLO FAILURE IN TWO (nocx-n14oo.6).
	//
	// A pane that never integrates ends in a hello-timeout, reported by the
	// backend twenty seconds and one process away, and until this counter
	// nothing anywhere could say WHICH of the two failures it was: a shell
	// that never wrote its hello — the rcfile did not run, or ran and could
	// not reach fd 4 — or a hello that was written and did not survive the
	// carriage. The first byte and the total are the whole of that answer.
	first := true
	var total int
	for {
		n, err := stream.Read(buf)
		if n > 0 {
			if first {
				s.log.Info("lifecycle: the shell wrote its first bytes",
					"session", s.id.Session, "bytes", n)
				first = false
			}
			total += n
			s.lifecycleWin.write(buf[:n])
		}
		if err != nil {
			s.log.Info("lifecycle: the shell's channel ended",
				"session", s.id.Session, "bytes_total", total,
				"wrote_nothing", total == 0, "error", err)
			s.lifecycleWin.close()
			return
		}
	}
}

// watchExit records the process's end. The status is captured from WaitErr,
// which internal/pty writes BEFORE closing Done, so observing Done is enough
// to see it — no additional synchronisation, and no polling.
//
// It does NOT close the window, and that is the correction of a defect this
// code shipped for an hour. The process ending and the OUTPUT ending are two
// events and the second is later: bytes the shell wrote are still in the
// kernel's PTY buffer when it exits, and closing the window on the process's
// death raced the pump's own write of them. What the race produced was a
// reader that attached after an exit, found a window that was both closed and
// empty, concluded the stream was over and stopped — losing the last thing the
// shell ever printed, which is the single most valuable line in the session.
//
// So the window has ONE closer, the pump, and it closes it when the fd ends —
// the only event that means "no more bytes will ever arrive".
func (s *hostSession) watchExit(now func() time.Time, notify func(proto.SessionExit)) {
	<-s.proc.Done()
	err, _ := s.proc.WaitErr()
	exitedAt := now()
	status := proto.SessionExitStatus{Code: 0, At: proto.FormatTime(exitedAt)}
	if err != nil {
		status.Code = -1
		var coder interface{ ExitCode() int }
		if errors.As(err, &coder) {
			status.Code = coder.ExitCode()
		}
		var sig interface{ Signal() int }
		if errors.As(err, &sig) {
			status.Signal = sig.Signal()
		}
		// WHY this process ended, when code/signal alone read identically for
		// two different facts: a shell whose streaming channel ended because
		// the CONNECTION under it ended wraps its WaitErr in a type naming the
		// cause (sshsvc.linkLostError), probed here the SAME
		// optional-interface way as ExitCode/Signal — this file has no build
		// tag and must never import the ssh-tagged package that defines it.
		// Everything else, including a local process's ordinary end and the
		// far side hanging up with no status at all, answers no cause and
		// Cause stays empty.
		var causer interface{ ExitCause() string }
		if errors.As(err, &causer) {
			status.Cause = proto.SessionExitCause(causer.ExitCause())
		}
	}
	s.mu.Lock()
	s.exit = &status
	s.exitedAt = exitedAt
	s.mu.Unlock()

	// What the window actually cost, said once per session. D8 names the cost
	// deliberately because it is spent on somebody else's machine — the worst
	// case on a host is its live session count times the bound, on a VM that
	// may be small — and a bound nobody ever measures is a bound nobody can
	// tell was set wrong.
	base, written := s.win.span()
	s.log.Info("session exited", "session", s.id.Session,
		"code", status.Code, "signal", status.Signal,
		"produced", uint64(written), "retained", uint64(written-base),
		"windowResidentBytes", s.win.allocated(), "windowBytes", s.launch.WindowBytes())

	notify(proto.SessionExit{Session: s.id, Status: status})
}

// entry builds this session's inventory row. The launch record is copied
// unchanged and the observation is taken fresh: authority and evidence, and
// the observation is nil when nobody could be asked (D10).
func (s *hostSession) entry(inspector Inspector) proto.SessionEntry {
	s.mu.Lock()
	writer := s.writer
	epoch := s.epoch
	exit := s.exit
	s.mu.Unlock()

	base, written := s.win.span()
	var lifecycleWindow proto.WindowSpan
	if s.lifecycleWin != nil {
		lbase, lwritten := s.lifecycleWin.span()
		lifecycleWindow = proto.WindowSpan{Base: lbase, Written: lwritten}
	}
	e := proto.SessionEntry{
		Session:         s.id,
		Workspace:       s.workspace,
		StartedAt:       proto.FormatTime(s.startedAt),
		Launch:          s.launch,
		Window:          proto.WindowSpan{Base: base, Written: written},
		LifecycleWindow: lifecycleWindow,
		Writer:          writer,
		WriterEpoch:     0,
		Exit:            exit,
	}
	if writer != nil {
		e.WriterEpoch = epoch
	}
	// THE ONE PLACE A SESSION'S EVIDENCE IS TAKEN, and it is taken only where
	// there is a process on THIS MACHINE to ask about.
	//
	// `s.launch.Pid` used to be read unconditionally, and a session whose
	// process is somewhere else makes that a defect rather than a stale field:
	// the union's remote branch has no pid at all, so the value here would be
	// zero — and pid 0 is the kernel scheduler. The helper would then report
	// the scheduler's argv, start time and state under this session's
	// authority, which is the exact confusion the authority/evidence split
	// exists to prevent. A remote session is observed by NOBODY, and its entry
	// says so the way the schema already means: `observed: null` — "nobody
	// could be asked".
	if inspector != nil && exit == nil && s.launch.IsLocal() {
		fg, err := s.proc.ForegroundProcessGroup()
		if err != nil {
			fg = 0
		}
		e.Observed = inspector.Observe(s.launch.LocalPid(), fg)
	}
	return e
}

// attach makes one subscriber a reader from one offset, and answers where it
// actually stands and whether it may write. The three are separate fields for
// three separate concerns; conflating any two of them is the defect the ABI
// exists to prevent.
func (s *hostSession) attach(p proto.AttachParams, sink Sink, mintAttachment func() proto.AttachmentID, log *slog.Logger) (proto.AttachResult, error) {
	raw, err := proto.SessionBytes(string(p.Subscriber))
	lifecycleResume := proto.Resume{Resumed: true, From: p.LifecycleOffset}
	if s.lifecycleWin != nil {
		lbase, lwritten := s.lifecycleWin.span()
		lifecycleResume = proto.ResumeAt(lbase, lwritten, p.LifecycleOffset)
	}
	if err != nil {
		return proto.AttachResult{}, ErrBadSubscriber
	}

	base, written := s.win.span()
	resume := proto.ResumeAt(base, written, p.Offset)
	att := mintAttachment()
	ctx, stop := context.WithCancel(context.Background())

	s.mu.Lock()
	if s.stopped || s.expiring {
		s.mu.Unlock()
		stop()
		return proto.AttachResult{}, ErrNoSuchSession
	}

	// A newly bound reader needs the retained suffix when rows departed before
	// it attached, and the position mark even when that suffix is empty. Set
	// the obligation before publishing the subscriber under this mutex:
	// nextRowWork takes the same lock to choose between replay and live
	// delivery with its readers. Nobody can bind between that choice and
	// its fan-out snapshot.
	departedRows := uint64(0)
	if s.runtime != nil {
		departedRows = s.runtime.DepartedRowCount()
	}
	s.rowMu.Lock()
	outputStartSequence := s.outputStartSequence
	outputMarkKnown := s.outputStartKnown
	needsReplay := s.runtime != nil && s.rowsConfirmed < departedRows
	if needsReplay || outputMarkKnown {
		s.resendDue = true
	}
	s.rowMu.Unlock()

	// One pump per subscriber: a second attach by the same subscriber
	// REPLACES the first, because a subscriber is one reader and two pumps on
	// one cursor would interleave frames into a stream that must stay ordered.
	// Remove the old attachment record while holding the same mutex as the
	// replacement, so a stale detach can never find the new subscriber.
	var old *subscriber
	previousWriter := s.writerAtt
	oldWriter := false
	if previous, ok := s.subs[p.Subscriber]; ok {
		old = previous
		oldWriter = s.writer != nil && *s.writer == p.Subscriber && s.writerAtt == previous.attachment
		// A replacement can win the race with the old connection's
		// asynchronous detach. In that ordering detach will later find no
		// attachment to remove, so it cannot arm the resend. Replacing a
		// reader is itself proof that its last unconfirmed rows may need
		// replay; rowsConfirmed keeps already-stored output idempotent.
		s.rowMu.Lock()
		s.resendDue = true
		s.rowMu.Unlock()
		delete(s.subs, p.Subscriber)
		delete(s.attachments, previous.attachment)
		if oldWriter {
			s.writer = nil
			s.writerAtt = ""
		}
	}

	sub := &subscriber{
		id: p.Subscriber, raw: raw,
		outputStartSequence: outputStartSequence,
		sent:                resume.From, acked: resume.From,
		lifecycleSent: lifecycleResume.From, lifecycleAcked: lifecycleResume.From,
		wake: newGate(), lifecycleWake: newGate(),
		stop: stop, done: make(chan struct{}), lifecycleDone: make(chan struct{}),
		screenDone:  make(chan struct{}),
		screenDrain: make(chan struct{}),
		sink:        sink, attachment: att,
	}
	s.subs[p.Subscriber] = sub
	s.attachments[att] = &attachment{id: att, subscriber: p.Subscriber, sink: sink}
	if oldWriter && !p.RequestWrite {
		s.writer = &p.Subscriber
		s.writerAtt = att
	}

	grant := proto.WriteGrant{}
	if p.RequestWrite {
		if s.writer != nil && *s.writer != p.Subscriber {
			holder := *s.writer
			grant.Holder = &holder
		} else {
			s.epoch++
			s.writer = &p.Subscriber
			s.writerAtt = att
			grant.Granted = true
			grant.Epoch = s.epoch
		}
	}
	if previousWriter != s.writerAtt {
		s.resetScreenVisibilityLocked()
	}
	s.revokeDisplacedSudoLocked()
	s.mu.Unlock()
	// A subscriber just bound is a new fan-out target for whatever the row
	// pump owes: an owed incomplete marker (rows.go) only ever retries on a
	// wake, and without this the pump has no reason to try again until the
	// next row or end arrives — which is exactly the emission that must not
	// overtake it (nocx-2v80t.3.49). Waking here costs nothing when nothing
	// is owed: the pump dequeues, finds the queue empty, and parks again.
	s.wakeRows()
	s.stopSubscriber(context.Background(), old)
	go s.serve(ctx, sub, log)
	if s.runtime != nil {
		// The screen drain: one consumer per subscriber, because the
		// runtime owes each reader its own stream. It ends with the
		// attachment. The screen pump releases its consumer and refunds any
		// held payloads when it exits.
		sub.screenCons = s.runtime.Consumers().Attach()
		go s.serveScreen(ctx, sub, sub.screenCons)
	} else {
		close(sub.screenDone)
	}
	if s.lifecycleWin != nil {
		go s.serveLifecycle(ctx, sub, log)
	} else {
		close(sub.lifecycleDone)
	}
	return proto.AttachResult{Attachment: att, Resume: resume, LifecycleResume: lifecycleResume, Write: grant}, nil
}

// serve is one subscriber's pump: it reads the window at the subscriber's own
// cursor and writes data frames to the connection it attached on. Several run
// at once, none blocks another, and none blocks the PTY — the window is
// capacity-reclaimed, so a stalled reader costs itself a reset and costs the
// producer nothing (D7, D8).
func (s *hostSession) serve(ctx context.Context, sub *subscriber, log *slog.Logger) {
	defer close(sub.done)
	for {
		if ctx.Err() != nil {
			return
		}

		// Take the wakeups BEFORE reading, so a write or an ack that lands
		// between the read and the park is not lost.
		dataChanged := s.win.changed()
		acked := sub.wake.wait()
		sub.cursorMu.Lock()
		sent, confirmed, lastBoundary := sub.sent, sub.acked, sub.lastBoundaryOffset
		sub.cursorMu.Unlock()

		data, resume, boundary := s.win.readOrdered(sent, lastBoundary)
		if resume.Reset {
			// The live reset: stated, never only logged. The reader clears and
			// resumes at the base, and its credit floor moves with it — a
			// reader charged for bytes it will never be sent can never reopen
			// its window.
			if err := sub.sink.SendNotification(proto.Notification{
				Service: proto.ServiceSession,
				Event:   proto.EventSessionReset,
				Params:  proto.SessionReset{Subscriber: sub.id, Session: s.id, Resume: resume},
			}); err != nil {
				log.Warn("session reset not delivered", "session", s.id.Session, "err", err)
				return
			}
			sub.cursorMu.Lock()
			sub.sent = resume.From
			sub.acked = resume.From
			sub.cursorMu.Unlock()
			continue
		}

		if boundary != nil {
			if err := sub.sink.SendEffectFrame(proto.EffectFrame{
				Session: s.raw, Subscriber: sub.raw,
				Generation: uint64(boundary.At.Generation), EffectID: uint64(boundary.ID),
				StreamOffset: boundary.StreamOffset, ScreenRevision: boundary.ScreenRevision,
				Kind: proto.EffectPromptBoundary,
			}); err != nil {
				nocxlog.From(ctx).Warn("ordered prompt boundary not delivered", "session", s.id.Session, "subscriber", sub.id, "effect_id", uint64(boundary.ID), "err", err)
				return
			}
			sub.cursorMu.Lock()
			sub.lastBoundaryOffset = proto.StreamOffset(boundary.StreamOffset)
			sub.cursorMu.Unlock()
			continue
		}

		if len(data) > 0 {
			// The credit floor is the reader's OWN ack cursor, and nothing
			// else. internal/transport's creditFloor also takes the ring's
			// base, on the sound argument that bytes the ring no longer holds
			// cannot be in flight.
			if sent > confirmed && sent-confirmed >= creditLimit {
				select {
				case <-acked:
				case <-dataChanged:
				case <-ctx.Done():
					return
				}
				continue
			}
			if err := sub.sink.SendSessionData(proto.SessionFrame{
				Session: s.raw, Subscriber: sub.raw, Payload: data,
			}); err != nil {
				// The wire died. The attachment goes; the session, the window
				// and the process do not (D2).
				log.Warn("session data not delivered", "session", s.id.Session, "err", err)
				return
			}
			sub.cursorMu.Lock()
			sub.sent += proto.StreamOffset(len(data))
			sub.cursorMu.Unlock()
			continue
		}

		// Caught up. If the window is closed and nothing is left, the stream
		// is over and so is this pump.
		if s.win.isClosed() {
			_, written := s.win.span()
			sub.cursorMu.Lock()
			done := sub.sent >= written
			sub.cursorMu.Unlock()
			if done {
				return
			}
		}
		select {
		case <-dataChanged:
		case <-acked:
		case <-ctx.Done():
			return
		}
	}
}

// serveScreen is one subscriber's screen drain: it parks on the runtime's
// Ready, Takes the full snapshots the runtime owes it, splits each for the
// carrier and sends the parts. Take refunds the allowance, so a reader that
// keeps up is never capped by what it has already taken away; a reader that
// stops reading is capped, coalesced and told — the runtime's own bound, not
// this pump's. The pump releases its consumer when it ends.
func (s *hostSession) serveScreen(ctx context.Context, sub *subscriber, cons sessionruntime.Consumer) {
	// The attachment context is the drain's: the logger it carries is the
	// one the connection bound, with module and trace already on it.
	log := nocxlog.From(ctx)
	defer close(sub.screenDone)
	defer s.runtime.Consumers().Detach(cons)
	seenEffects := make(map[[2]uint64]struct{})
	draining := false
	for !draining && ctx.Err() == nil {
		select {
		case <-cons.Ready():
		case <-sub.screenDrain:
			draining = true
		case <-ctx.Done():
			return
		}
		for _, frame := range cons.Take() {
			parts, err := proto.SplitScreenDataFrame(s.raw, sub.raw, uint64(frame.Revision), frame.Bytes)
			if err != nil {
				// The sender half of the carrier's named refusal: a
				// document the carrier cannot assemble is a screen the
				// subscriber is TOLD it lost, never a silent drop.
				log.Warn("screen frame not carriable", "session", s.id.Session,
					"subscriber", sub.id, "revision", uint64(frame.Revision), "err", err)
				continue
			}
			for _, p := range parts {
				if ctx.Err() != nil {
					return
				}
				if err := sub.sink.SendScreenFrame(p); err != nil {
					// The wire died. The attachment goes; the session, the
					// window, the process and the runtime do not (D2).
					log.Warn("screen frame not delivered", "session", s.id.Session,
						"subscriber", sub.id, "revision", uint64(frame.Revision), "err", err)
					return
				}
			}
		}
		for _, effect := range cons.Effects() {
			// An ordered prompt boundary is carried by the output-window pump
			// at its byte offset, not by this independently scheduled screen
			// consumer. Re-emitting it here could let it overtake those bytes.
			if effect.Kind == sessionruntime.EffectPromptBoundary && effect.Ordered {
				continue
			}
			identity := [2]uint64{uint64(effect.At.Generation), uint64(effect.ID)}
			if _, seen := seenEffects[identity]; seen {
				continue
			}
			seenEffects[identity] = struct{}{}
			kind, ok := protoEffectKind(effect.Kind)
			if !ok {
				log.Warn("session effect refused: unknown runtime effect kind", "session", s.id.Session, "kind", effect.Kind)
				continue
			}
			body := effect.Body
			if effect.Kind == sessionruntime.EffectCommandSnapshot {
				var err error
				body, err = json.Marshal(effect.CommandNames)
				if err != nil {
					log.Warn("command snapshot could not be encoded", "session", s.id.Session, "effect_id", uint64(effect.ID), "err", err)
					continue
				}
			}
			frame := proto.EffectFrame{
				Session: s.raw, Subscriber: sub.raw,
				Generation: uint64(effect.At.Generation), EffectID: uint64(effect.ID),
				StreamOffset:   effect.StreamOffset,
				ScreenRevision: effect.ScreenRevision,
				Kind:           kind,
				Title:          effect.Title,
				Body:           body,
				EpisodeID:      effect.EpisodeID,
			}
			if ctx.Err() != nil {
				return
			}
			if err := sub.sink.SendEffectFrame(frame); err != nil {
				log.Warn("session effect not delivered", "session", s.id.Session, "subscriber", sub.id, "effect_id", uint64(effect.ID), "err", err)
				return
			}
		}
	}
}

// protoEffectKind is the single explicit translation from the runtime's
// closed vocabulary to the helper carrier's wire values. Unknown runtime
// values are refused rather than narrowed into an unrelated wire kind.
func protoEffectKind(kind sessionruntime.EffectKind) (proto.EffectKind, bool) {
	switch kind {
	case sessionruntime.EffectBell:
		return proto.EffectBell, true
	case sessionruntime.EffectNotification:
		return proto.EffectNotification, true
	case sessionruntime.EffectClipboard:
		return proto.EffectClipboard, true
	case sessionruntime.EffectTitle:
		return proto.EffectTitle, true
	case sessionruntime.EffectCwdReport:
		return proto.EffectCwdReport, true
	case sessionruntime.EffectPromptBoundary:
		return proto.EffectPromptBoundary, true
	case sessionruntime.EffectRecovery:
		return proto.EffectRecovery, true
	case sessionruntime.EffectCommandSnapshot:
		return proto.EffectCommandSnapshot, true

	default:
		return 0, false
	}
}

// serveLifecycle is the FIRST of the three hops the shell's hello takes to
// reach the coordinator's adapter, and until nocx-n14oo.7 it said nothing
// about the two facts that matter: that a frame went out, and what it had
// sent when it stopped. A pump that reports only a FAILED send cannot be told
// apart from one that never had anything to send.
func (s *hostSession) serveLifecycle(ctx context.Context, sub *subscriber, log *slog.Logger) {
	log = log.With("session", s.id.Session, "subscriber", sub.id)
	firstSent := true
	var totalSent int
	defer func() {
		log.Info("lifecycle: the coordinator's pump stopped",
			"bytes_total", totalSent, "sent_nothing", totalSent == 0)
		close(sub.lifecycleDone)
	}()
	for {
		if ctx.Err() != nil {
			return
		}
		changed := s.lifecycleWin.changed()
		acked := sub.lifecycleWake.wait()
		sub.cursorMu.Lock()
		sent, confirmed := sub.lifecycleSent, sub.lifecycleAcked
		sub.cursorMu.Unlock()
		data, resume := s.lifecycleWin.read(sent)
		if resume.Reset {
			_ = sub.sink.SendNotification(proto.Notification{
				Service: proto.ServiceSession, Event: proto.EventSessionReset,
				Params: proto.SessionReset{
					Subscriber: sub.id, Session: s.id,
					Resume: resume, Stream: "lifecycle",
				},
			})
			sub.cursorMu.Lock()
			sub.lifecycleSent, sub.lifecycleAcked = resume.From, resume.From
			sub.cursorMu.Unlock()
			continue
		}
		if len(data) > 0 {
			if sent > confirmed && sent-confirmed >= creditLimit {
				select {
				case <-acked:
				case <-changed:
				case <-ctx.Done():
					return
				}
				continue
			}
			if err := sub.sink.SendLifecycleData(proto.SessionFrame{
				Session: s.raw, Subscriber: sub.raw, Payload: data,
			}); err != nil {
				log.Warn("lifecycle data not delivered", "session", s.id.Session, "err", err)
				return
			}
			if firstSent {
				log.Info("lifecycle: the shell's first bytes went to the coordinator", "bytes", len(data))
				firstSent = false
			}
			totalSent += len(data)
			sub.cursorMu.Lock()
			sub.lifecycleSent += proto.StreamOffset(len(data))
			sub.cursorMu.Unlock()
			continue
		}
		if s.lifecycleWin.isClosed() {
			_, written := s.lifecycleWin.span()
			sub.cursorMu.Lock()
			done := sub.lifecycleSent >= written
			sub.cursorMu.Unlock()
			if done {
				return
			}
		}
		select {
		case <-changed:
		case <-acked:
		case <-ctx.Done():
			return
		}
	}
}

// ack advances one subscriber's confirmed offset. Validated exactly as the
// coordinator's ring validates its own, and for the same two reasons: an
// offset ahead of what was produced would free a reader to be sent bytes that
// do not exist, and one behind the cursor is a stale report.
func (s *hostSession) ack(sink Sink, id proto.SubscriberID, offset proto.StreamOffset) error {
	_, written := s.win.span()
	if offset > written {
		return ErrAckAhead
	}
	s.mu.Lock()
	sub, ok := s.subs[id]
	if !ok || sub.sink != sink {
		s.mu.Unlock()
		return ErrNotAttached
	}
	sub.cursorMu.Lock()
	if offset < sub.acked {
		sub.cursorMu.Unlock()
		s.mu.Unlock()
		return ErrAckBehind
	}
	sub.acked = offset
	sub.cursorMu.Unlock()
	s.mu.Unlock()
	sub.wake.signal()
	return nil
}

func (s *hostSession) ackLifecycle(sink Sink, id proto.SubscriberID, offset proto.StreamOffset) error {
	if s.lifecycleWin == nil {
		if offset != 0 {
			return ErrAckAhead
		}
		return ErrNotAttached
	}
	_, written := s.lifecycleWin.span()
	if offset > written {
		return ErrAckAhead
	}
	s.mu.Lock()
	sub, ok := s.subs[id]
	if !ok || sub.sink != sink {
		s.mu.Unlock()
		return ErrNotAttached
	}
	sub.cursorMu.Lock()
	if offset < sub.lifecycleAcked {
		sub.cursorMu.Unlock()
		s.mu.Unlock()
		return ErrAckBehind
	}
	sub.lifecycleAcked = offset
	sub.cursorMu.Unlock()
	s.mu.Unlock()
	sub.lifecycleWake.signal()
	return nil
}

// detach drops one attachment and reports whether it was holding the write
// capability, because that is the fact the next caller acts on.
func (s *hostSession) detach(sink Sink, att proto.AttachmentID) (bool, bool) {
	s.mu.Lock()
	entry, ok := s.attachments[att]
	if !ok || entry.sink != sink {
		s.mu.Unlock()
		return false, false
	}
	delete(s.attachments, att)
	if len(s.attachments) == 0 {
		s.unattachedAt = s.now()
	}
	released := false
	if s.writerAtt == att && s.writer != nil {
		s.writer = nil
		s.writerAtt = ""
		s.resetScreenVisibilityLocked()
		released = true
	}
	sub := s.subs[entry.subscriber]
	delete(s.subs, entry.subscriber)
	// The departing reader may have taken rows above the confirmed mark —
	// it went away without confirming, exactly what a coordinator's death
	// does to its last in-flight window. The mark is the only dedup line
	// there is, so the next attach owes a read-back from it: arm the
	// resend unconditionally (an empty span reads back nothing). Set
	// under rowMu because the pump owns the flag everywhere else, and
	// wake the pump so a quiet queue still reaches the check.
	s.rowMu.Lock()
	s.resendDue = true
	s.rowMu.Unlock()
	s.wakeRows()
	s.revokeDisplacedSudoLocked()
	s.mu.Unlock()

	s.stopSubscriber(context.Background(), sub)
	return released, true
}

// stopSubscriber cancels the attachment pumps and joins them while ctx
// allows. Replacing an attachment waits for the old pumps before starting
// the new ones. Shutdown can leave an in-flight send to its closing carrier.
func (s *hostSession) stopSubscriber(ctx context.Context, sub *subscriber) {
	if sub == nil {
		return
	}
	sub.stop()
	sub.wake.signal()
	sub.lifecycleWake.signal()
	for _, done := range []<-chan struct{}{sub.done, sub.lifecycleDone, sub.screenDone} {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
}

// drainScreens asks each current screen pump for one last pass after Fail
// published any deferred snapshot. Completion includes writes already taken
// off the runtime queue, because the pump closes screenDone on return.
func (s *hostSession) drainScreens(ctx context.Context) bool {
	s.mu.Lock()
	pumps := make([]<-chan struct{}, 0, len(s.subs))
	for _, sub := range s.subs {
		if sub.screenDrain != nil {
			close(sub.screenDrain)
			pumps = append(pumps, sub.screenDone)
		}
	}
	s.mu.Unlock()

	for _, done := range pumps {
		select {
		case <-done:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// So do the attachments of every other connection, which is what makes this
// safe to call while other coordinators are still connected (D12).
//
// The write capability goes with it when its holder attached on that
// connection — that is what "the write capability is released when its
// connection closes, so a replacing coordinator can take it without
// arbitration" means — and stays put when the holder attached on another.
//
// A nil sink releases everything, which is only shutdown (stop).
func (s *hostSession) releaseConnection(ctx context.Context, sink Sink) {
	s.mu.Lock()
	hadAttachments := len(s.attachments) > 0
	subs := make([]*subscriber, 0, len(s.subs))
	for id, sub := range s.subs {
		if sink != nil && sub.sink != sink {
			continue
		}
		subs = append(subs, sub)
		delete(s.subs, id)
	}
	gone := make(map[proto.SubscriberID]bool, len(subs))
	for _, sub := range subs {
		gone[sub.id] = true
	}
	for id, att := range s.attachments {
		if gone[att.subscriber] {
			delete(s.attachments, id)
		}
	}
	if hadAttachments && len(s.attachments) == 0 {
		s.unattachedAt = s.now()
	}
	if s.writer != nil && gone[*s.writer] {
		s.writer = nil
		s.writerAtt = ""
		s.resetScreenVisibilityLocked()
	}
	s.revokeDisplacedSudoLocked()
	s.mu.Unlock()

	for _, sub := range subs {
		s.stopSubscriber(ctx, sub)
	}
}

// write applies one inbound data frame to the PTY, if and only if it comes
// from the current holder of the write capability at the current lease epoch
// and from the connection that owns that attachment.
//
// It holds s.mu ONLY for the lease checks, which is the fix nocx-6q1uh.1
// asked for stated as a lock-discipline rule: this used to hold s.mu from
// validation through the return of s.proc.Write, which is exactly what let a
// blocked write starve pump's own read-to-window-write interval, since both
// needed the same lock. The write itself is now a submission to this
// session's I/O owner (owner.go), off s.mu entirely — the owner orders it
// against every other input item on its own, and a lease transition here can
// still never land inside somebody else's write, because the owner never
// hands the writer two payloads at once.
//
// This still WAITS for the item's own outcome before answering, unlike a
// client frame's other lane (a resize, an intent): that is a deliberate
// choice beyond what the plan's literal text says, made to keep this
// call's synchronous contract — the caller has always been told whether ITS
// bytes reached the PTY, and changing that to "queued" would be a second,
// unplanned change to what this RPC promises. See the task's report for the
// alternative this rejects and why.
func (s *hostSession) write(sink Sink, f proto.SessionFrame) error {
	s.mu.Lock()
	if s.writer == nil {
		s.mu.Unlock()
		return ErrNoWriter
	}
	attachment, ok := s.attachments[s.writerAtt]
	if !ok || attachment.sink != sink || attachment.subscriber != *s.writer {
		s.mu.Unlock()
		return ErrNotTheWriter
	}
	held, err := proto.SessionBytes(string(*s.writer))
	if err != nil || held != f.Subscriber {
		s.mu.Unlock()
		return ErrNotTheWriter
	}
	if f.Epoch != s.epoch {
		s.mu.Unlock()
		return ErrStaleLease
	}
	s.mu.Unlock()

	done, submitErr := s.owner.submit(ownerItem{kind: itemClientFrame, payload: f.Payload})
	if submitErr != nil {
		return submitErr
	}
	res := <-done
	return res.Err
}

func (s *hostSession) writeLifecycle(ctx context.Context, sink Sink, f proto.SessionFrame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[proto.SubscriberID(proto.SessionHex(f.Subscriber))]
	if !ok || sub.sink != sink {
		return ErrNotAttached
	}
	lp, ok := s.proc.(LifecycleProcess)
	if !ok {
		return ErrNotAttached
	}
	carrier := lp.Lifecycle()
	if carrier == nil {
		return ErrNotAttached
	}
	n, err := carrier.Write(f.Payload)
	nocxlog.From(ctx).Debug("lifecycle: helper carrier write completed",
		"session", s.id.Session, "subscriber", sub.id,
		"bytes", n, "requested_bytes", len(f.Payload), "error", err)
	return err
}

// resize applies one size to the PTY and to the emulator TOGETHER, through the
// runtime's geometry commit. It is the only way a session's size moves: a size
// that reached the PTY without the screen would leave the two disagreeing about
// every cell after a column, and the screen is what the program's own size
// queries are answered from (ADR-0066).
//
// The commit is not atomic and does not pretend to be. If one side refuses,
// the runtime puts the other back to the commit in force and publishes
// nothing, so what is running and what the session describes stay one size —
// see sessionruntime.Session.CommitGeometry, which owns that rule.
//
// It is a submission to the session's I/O owner (spec §5.6) rather than a
// direct call, so a resize can never land between a validated intent and the
// write it is about to make: both travel the owner's one ordered queue, and
// CommitGeometry's own reply — the in-band size report a program that asked
// for one is owed — reaches the PTY through the SAME writer, because
// repairLocked and CommitGeometry hand it to Session.Commit's ReplySink,
// which is this owner.
func (s *hostSession) resize(cols, rows, xpixel, ypixel uint16) error {
	g := cellGeometry(cols, rows, xpixel, ypixel)
	done, submitErr := s.owner.submit(ownerItem{kind: itemResize, resize: &g})
	if submitErr != nil {
		return submitErr
	}
	res := <-done
	return res.Err
}

// stop ends the session's own goroutines and closes the PTY. It is what the
// helper does on shutdown; ending a session on a caller's request is
// close-session and is nocx-k6p18.7's.
//
// It is also where the runtime and its emulator are DESTROYED, which is the
// closing end of the interval they draw: they are created in spawn, before the
// first byte is read, and they end when the session ends and at no other
// moment. A stopped PROCESS does not end them — an exited session stays in the
// inventory carrying its status and its screen until somebody closes it.
//
// The shutdown ORDER (spec §5.7: stop admission, request termination,
// interrupt the writer, read to EOF, resolve queued items, join, close the
// readable side) is owner.stop's, not this method's — this call is graceful
// with no deadline, which is the shape every existing caller of stop already
// expected (nothing here passed a deadline before this task, and nothing
// asks for a forced stop yet; a helper-shutdown caller with a deadline is
// this same owner.stop, called differently, when that caller exists).
// hostSession's own remaining job is exactly what it was: fail the runtime
// and close the screen, in that order, once the owner has confirmed there is
// nothing left for either of them to race.
// stopGrace bounds the final delivery drains after the PTY has stopped.
const stopGrace = 2 * time.Second

func (s *hostSession) stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.mu.Unlock()
	if tailLost := s.owner.stop(true, time.Time{}); tailLost {
		s.log.Warn("session owner: the drain did not reach EOF before shutdown", "session", s.id.Session)
	}
	// A graceful stop with no deadline never itself forces the detach path
	// (spec §5.7) — this call site passes owner.stop none today, unlike a
	// future helper-shutdown caller of this same method (the comment on
	// stop itself). Checked anyway: owner.writerDetached is one-way and
	// sticky, so it is true here only when an EARLIER call on this same
	// owner already forced the detach, and that fact belongs in this
	// session's own shutdown log rather than being silently absorbed into
	// an ordinary close.
	if s.owner.writerDetached() {
		s.log.Warn("session owner: a stuck ssh writer was abandoned before this session closed", "session", s.id.Session)
	}
	// The runtime first, then the screen, and the order is the only one that
	// names what happened: Fail makes the runtime refuse rather than serving a
	// screen that is about to go, and the screen's Close then releases what
	// the emulator owns. A read already in flight can still arrive between the
	// two, which the owner reports as a closed terminal and nothing else.
	if err := s.runtime.Fail("session ended"); err != nil {
		s.log.Debug("session runtime already ended", "session", s.id.Session, "err", err)
	}
	// Fail is itself one of the events that can still hand the row bridge a
	// row — a sighting nobody authenticated authorises nothing (ADR-0024
	// decision 1), so it may be holding rows when the session ends, and Fail
	// is what gives them back (sessionruntime's
	// returnUnauthenticatedCapturesLocked, nocx-2v80t.3.47). Whoever is still
	// attached must get them, or an owed marker already parked
	// (nocx-2v80t.3.38) must resolve, before subscribers are removed and the
	// pump ends — so releaseConnection moved here, AFTER Fail, and this
	// drains the pump BY CONSTRUCTION rather than trusting a select not to
	// race rowsDone's own close (nocx-2v80t.3.52): requestRowsDrain arms a
	// signal the pump can only fire once its queue is actually empty with
	// nothing owed, and Fail's return is the point past which the queue can
	// only shrink — the runtime is unavailable, so nothing can ever enqueue
	// anything into it again.
	//
	// releaseConnection used to run first, before owner.stop and Fail even
	// started: read back to the commit that introduced it (0078b2cb3), that
	// position predates the row bridge (nocx-2v80t.3.6) entirely and was
	// never revisited for it. Moving it here has no other consequence found:
	// owner.stop's own closingSignal (closed at owner.stop's own top,
	// unconditionally) is what already refuses a write or resize reaching the
	// PTY once shutdown has begun, not this call's position; owner.stop's
	// read loop writes the session's output window and calls runtime.Ingest
	// directly, with no dependency on any subscriber pump being alive. The
	// screen pump can also detach its consumer after runtime.Fail.
	// The wait itself is bounded by the same grace the process's own tail
	// gets (stopGrace), not by the pump's good behaviour alone (finding 4):
	// a send already in flight when the drain was armed took
	// deliverForPump's unbounded branch — its drain check ran before the
	// arm — and no arm reaches into a call already running. Past the bound
	// the drain ends by fiat: abandonRowsDrain latches the pump's give-up
	// flag, states the in-flight send's loss by name and every still-queued
	// emission's beside it, and empties the queue, so a pump that much
	// later unblocks attempts nothing more and this call returns within
	// one bound whatever the sink does.
	ctx, cancel := context.WithTimeout(nocxlog.WithLogger(context.Background(), nocxlog.NewSlogAdapter(s.log)), stopGrace)
	defer cancel()
	rowsDrained := s.requestRowsDrain()
	if !s.drainScreens(ctx) {
		nocxlog.From(ctx).Warn("screen drain did not finish before session shutdown", "session", s.id.Session)
	}
	select {
	case <-rowsDrained:
	case <-ctx.Done():
		s.abandonRowsDrain()
	}
	// An in-flight write on a stalled carrier may outlast the drain bound.
	// Cancel its pump without extending the deadline by joining the write.
	s.releaseConnection(ctx, nil)
	// The row pump LAST: the drain above delivered or resolved everything
	// Fail could still produce — or, having run out of grace, ended by fiat
	// with every undelivered emission counted — so nothing is lost by
	// ending the pump now.
	close(s.rowsDone)
	s.finishPacking()
	s.screen.Close()
}
