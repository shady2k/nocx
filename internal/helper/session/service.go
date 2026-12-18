// Package session is the helper's PTY-owning service — the name
// internal/helper/host reserved and refused to register until now (D15).
//
// It is what makes the helper the INTEGRATION rather than a script: the helper
// is the shell's PARENT, so nothing has to be inserted into an rc file and
// nothing has to be delivered by SFTP, and the session it owns outlives the
// coordinator that asked for it (level-1 design D1, D3, D10).
//
// # What it owns, and what it must never own
//
// Owns: the PTY and its process group, the bounded output window, the session
// inventory, exit status, and the enforcement of one writer.
//
// Never owns: blocks, the ledger, content.db, UI state, product policy, or a
// human-authored name. Fat infrastructure, thin product — a survival component
// that must stay compatible across generations has no business carrying
// SQLCipher and a vault. On names specifically: the helper may report DERIVED
// diagnostics, because those are facts about a process and the OS is their
// source; it may not persist a name a person typed. A friendly alias is a
// local projection owned by the local server. One owner ever.
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/sessionruntime"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/sudoask"
)

// LifecycleDataPlane receives opaque lifecycle bytes from the coordinator.
// The helper only routes them to the shell-owned carrier.
type LifecycleDataPlane interface {
	LifecycleData(context.Context, proto.SessionFrame)
}

// The refusals this service can answer with. Each is a fact the caller can act
// on: ErrNoSuchSession is the ANSWER that a session does not exist — which is
// what the coordinator's reconciliation turns into the `absent` verdict — and
// it is emphatically not what a failed connection produces, because that is
// `unknown` and never a verdict (level-1 D5).
var (
	ErrNoSuchSession = errors.New("session: no such session in this generation")
	// ErrSessionsActive refuses session.stop: the daemon still holds sessions,
	// and ending them is the coordinator's decision (D1a), not this op's.
	ErrSessionsActive = errors.New("session: this generation still holds sessions")
	ErrNotAttached    = errors.New("session: subscriber is not attached")
	ErrBadSubscriber  = errors.New("session: subscriber id is not 32 hex characters")
	ErrAckAhead       = errors.New("session: ack is ahead of what was produced")
	ErrConfirmAhead   = errors.New("session: the confirmed-written mark is ahead of what departed")
	ErrAckBehind      = errors.New("session: ack is behind the current cursor")
	ErrNoWriter       = errors.New("session: no attachment holds the write capability")
	ErrNotTheWriter   = errors.New("session: this subscriber does not hold the write capability")
	ErrStaleLease     = errors.New("session: the frame carries a stale lease epoch")
	ErrBudget         = errors.New("session: the helper's aggregate window budget is exhausted")
	ErrSpawn          = errors.New("session: the shell could not be started")
	ErrSignal         = errors.New("session: signal is invalid or unavailable")
	ErrBadPlainSSH    = errors.New("session: invalid system SSH launch")
	ErrBadIdleDays    = errors.New("session: idle days must be at least zero")
	ErrBadKey         = errors.New("session: the idempotency key is longer than the protocol allows")
	// ErrReplay is a capture the helper will not feed to an emulator: a
	// geometry it refuses to allocate, marks it cannot honour, or a chunk the
	// terminal would not take. It is BadParams rather than internal because
	// the caller composed the request and can fix it.
	ErrReplay = errors.New("session: the capture cannot be replayed")
	// ErrNoSSHSpawner is a spawn-ssh this BUILD cannot answer: a helper built
	// without nocx_local_ssh links no ssh client, so it has nothing to open a
	// remote channel with (plan §1). It is not a misconfiguration the caller
	// can repair in the request — it is a fact about the binary, which is why
	// it carries its own code rather than being reported as a failed spawn:
	// the caller's action is to use a helper built for this machine, not to
	// retry or to look at the host.
	ErrNoSSHSpawner = errors.New("session: this helper's build has no ssh client")
	// ErrBadSSHParams is a spawn-ssh the helper will not perform because the
	// REQUEST is incomplete: no host, a port outside the range, no user, no
	// credential reference. It is a separate sentinel from ErrNoSSHSpawner on
	// purpose — a caller that reads `no_ssh_client` goes looking at the binary,
	// and one that reads `bad_params` goes looking at its own request. Folding
	// the two would send every malformed request to the wrong place.
	ErrBadSSHParams = errors.New("session: the ssh spawn request is incomplete")
	// ErrCwdUnsupported is a spawn-ssh naming a directory for the far shell.
	// This generation cannot honour one: a remote session's starting directory
	// belongs to the far account, the launcher carries no way to move it, and
	// the only route that could would be a caller-supplied command, which this
	// wire refuses (D3). It is REFUSED rather than ignored — a field that
	// accepted a value nothing acts on is the shape a later generation starts
	// reading under a caller that never expected it to.
	ErrCwdUnsupported = errors.New("session: a remote session's directory cannot be named on this wire")
	// ErrRemotePgid is a signal addressed to a process GROUP of the far host.
	// A group number is that kernel's namespace, this helper cannot see it,
	// and the ssh protocol's signal request addresses the channel's command
	// and nothing else — so a named group is refused by name rather than
	// silently sent to the wrong thing.
	ErrRemotePgid = errors.New("session: a remote process group cannot be addressed from this host")
)

// budgetRefusal is the one refusal an exhausted helper budget gives. It names
// the reservation, not printed text, and the only action that frees an existing
// one: the setting governs future reservations and cannot shrink the live ones.
func budgetRefusal(committed, budget int64) error {
	return fmt.Errorf("%w: %d of %d bytes reserved for output windows and row buffers. Close sessions you no longer need to release their reservations. Lower \"Output buffer on the shell's machine\" in Settings for smaller future reservations; changing it does not free existing ones", ErrBudget, committed, budget)
}

// Limits are the helper's bounds on output windows: D8 asks for all three,
// because raising a default sixteenfold makes simultaneous pressure real, and
// the cost is spent on somebody else's machine.
type Limits struct {
	// DefaultWindowBytes is what a spawn that names no bound gets.
	DefaultWindowBytes int64
	// MinWindowBytes is the floor, and it is strictly and meaningfully above
	// creditLimit rather than above it by one byte: a window that binds before
	// the credit window turns ordinary flow control into data loss.
	MinWindowBytes int64
	// MaxWindowBytes is the ceiling. A floor alone stops one misconfiguration
	// and does nothing about a corrupted or extreme value.
	MaxWindowBytes int64
	// BudgetBytes is the helper-wide aggregate. The worst case on a host is
	// its live session count times the bound, in the helper's memory, on a VM
	// that may be small — so the sum is bounded too. A LIVE shell is never
	// evicted to make room for a new one — killing somebody's running shell
	// for that reason is not a memory-management decision the helper is
	// entitled to take, and that half of the original rule stands. What no
	// longer holds is "nothing is evicted": an EXITED session nobody has
	// attached to since is not somebody's running work, and a spawn that
	// would otherwise be refused first closes those, oldest exit first,
	// before it is refused (nocx-isjh4, owner decision 2026-09-15,
	// amendment 4).
	BudgetBytes int64
	// UnclaimedSessionTTL is the fallback unattached lifetime when spawn carries
	// no SessionIdleDays. Production uses three days (ADR-v7xk8mq8); tests may
	// shorten the interval through this existing clock seam. It applies to
	// live and exited records alike, from spawn or last attachment release.
	UnclaimedSessionTTL time.Duration
	// DefaultRowBufferBytes, MinRowBufferBytes and MaxRowBufferBytes are
	// the row buffer's bounds (nocx-2v80t.3.38): what a spawn naming none
	// gets, the floor a request is raised to, and the ceiling. The buffer
	// draws on BudgetBytes with the window (AD-10). Zero takes the package
	// defaults of the same names.
	DefaultRowBufferBytes int64
	MinRowBufferBytes     int64
	MaxRowBufferBytes     int64
}

// DefaultLimits are D8's numbers: a 4 MiB default raised from the coordinator
// ring's shipped 256 KiB, a floor four times the credit limit, a ceiling that
// bounds one corrupted value, and an aggregate that bounds the sum.
func DefaultLimits() Limits {
	return Limits{
		DefaultWindowBytes:  4 << 20,
		MinWindowBytes:      4 * creditLimit,
		MaxWindowBytes:      64 << 20,
		BudgetBytes:         512 << 20,
		UnclaimedSessionTTL: unclaimedSessionTTLDefault,
		// The row buffer (nocx-2v80t.3.38): see the constants' own comment.
		DefaultRowBufferBytes: DefaultRowBufferBytes,
		MinRowBufferBytes:     MinRowBufferBytes,
		MaxRowBufferBytes:     MaxRowBufferBytes,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.DefaultWindowBytes <= 0 {
		l.DefaultWindowBytes = d.DefaultWindowBytes
	}
	if l.MinWindowBytes <= 0 {
		l.MinWindowBytes = d.MinWindowBytes
	}
	if l.MaxWindowBytes <= 0 {
		l.MaxWindowBytes = d.MaxWindowBytes
	}
	if l.BudgetBytes <= 0 {
		l.BudgetBytes = d.BudgetBytes
	}
	if l.UnclaimedSessionTTL <= 0 {
		l.UnclaimedSessionTTL = d.UnclaimedSessionTTL
	}
	if l.MinRowBufferBytes <= 0 {
		l.MinRowBufferBytes = d.MinRowBufferBytes
	}
	if l.MaxRowBufferBytes <= 0 {
		l.MaxRowBufferBytes = d.MaxRowBufferBytes
	}
	if l.DefaultRowBufferBytes <= 0 {
		l.DefaultRowBufferBytes = d.DefaultRowBufferBytes
	}
	if l.MaxRowBufferBytes < l.MinRowBufferBytes {
		l.MaxRowBufferBytes = l.MinRowBufferBytes
	}
	l.DefaultRowBufferBytes = min(max(l.DefaultRowBufferBytes, l.MinRowBufferBytes), l.MaxRowBufferBytes)
	// D8's floor is ENFORCED, not merely documented, and the reason is
	// measurable rather than aesthetic. The per-subscriber pump runs at most
	// creditLimit ahead of the reader's acks, so with a window no larger than
	// that allowance the pump can never fall behind the window's base: the
	// reset path becomes unreachable and the credit accounting silently
	// becomes the only bound. That is a window that looks configured and is
	// not, which is worse than either setting. Two credit windows is the
	// smallest bound that is meaningfully above one.
	if floor := int64(2 * creditLimit); l.MinWindowBytes < floor {
		l.MinWindowBytes = floor
	}
	if l.MaxWindowBytes < l.MinWindowBytes {
		l.MaxWindowBytes = l.MinWindowBytes
	}
	if l.DefaultWindowBytes < l.MinWindowBytes {
		l.DefaultWindowBytes = l.MinWindowBytes
	}
	if l.DefaultWindowBytes > l.MaxWindowBytes {
		l.DefaultWindowBytes = l.MaxWindowBytes
	}
	return l
}

// Options are the service's dependencies, wired at the composition root
// (cmd/nocx-helper). Everything the service reaches outside itself is here:
// the spawner, the OS inspector, the clock and the id source.
type Options struct {
	SudoBroker *sudoask.Broker
	// Generation is this content-addressed install. Every session this
	// service mints is qualified by it, so a durable handle addresses its
	// generation rather than needing a lookup service (D10).
	Generation proto.GenerationID
	// ReserveGeneration holds admission on this host until a spawn finishes.
	// A nil release with no error means another generation owns admission.
	ReserveGeneration func(context.Context) (release func(), err error)
	Spawner           Spawner
	// SSHSpawner opens a session whose process is a shell channel on a far
	// host (nocx-50w7p.4). NIL IS A BUILD FACT, not a misconfiguration: a
	// helper built without nocx_local_ssh links no ssh client, so it has
	// nothing to open a remote channel with, and the op is refused by name
	// rather than answered with a session that could never carry bytes.
	SSHSpawner SSHSpawner
	// Inspector is optional: nil means this helper offers no OS evidence,
	// which is the honest answer on a platform that has none.
	Inspector Inspector
	// Screen builds the emulator each session's runtime is created over
	// (ADR-0066): the screen, the modes and the answers to the program's own
	// questions. Nil is the shipped engine — see defaultScreen, which is the
	// one place that choice is named — so production leaves it nil and the
	// seam exists for a test that needs a screen it can read back.
	Screen ScreenFactory
	Log    *slog.Logger
	Limits Limits
	// Now and NewID are seams for tests. Production leaves them nil.
	Now   func() time.Time
	NewID func() ([16]byte, error)
	// SweepInterval is how often the unclaimed-session sweep (sweepExpired)
	// runs ON ITS OWN, independent of a caller asking the inventory or
	// spawning (nocx-isjh4, owner review 2026-09-15): those two lazy call
	// sites never fire for a helper nobody calls again, which is
	// exactly the orphan case amendment 3 exists for. Zero (the production
	// default) uses defaultSweepInterval; tests that want to observe the
	// scheduled sweep fire set it small and wait on state, never on a
	// duration — the interval is real wall-clock time, D5's own clock
	// seam (Now) is what the sweep still measures a session's age against.
	SweepInterval time.Duration
	// StartupGrace bounds a daemon NOBODY HAS REACHED: it expires while no
	// client is bound and no session has ever been owned. The composition
	// root supplies MeasuredStartupGrace; zero disables the grace for services
	// used outside the daemon runtime (including unit tests).
	StartupGrace time.Duration
	// ConnectedGrace bounds a daemon that HAS a client and has never owned a
	// session — the coordinator is on its way to a spawn. It replaces
	// StartupGrace the moment the first client binds, because from then on
	// the question is not whether the helper was reached but whether its
	// client abandoned it. The composition root supplies ConnectedIdleGrace.
	ConnectedGrace time.Duration
	// LifecycleTimers schedules the two deadlines above. Nil uses
	// time.AfterFunc; a test supplies one so it can fire a deadline at the
	// moment the rule is about rather than wait for a clock.
	LifecycleTimers LifecycleTimers
	// OnDrained is called once after admission closes because the startup
	// (or connected-idle) grace expired empty, or the final session ended.
	// The daemon uses it to stop accepting before releasing its endpoint.
	OnDrained func()
}

// Service is the helper's `session` service.
type Service struct {
	sudoBroker *sudoask.Broker
	generation proto.GenerationID
	lifecycle  *daemonLifecycle
	spawner    Spawner
	sshSpawner SSHSpawner
	inspector  Inspector
	screen     ScreenFactory
	log        *slog.Logger
	limits     Limits
	now        func() time.Time
	newID      func() ([16]byte, error)
	// sweepStop ends the scheduled sweep goroutine (nocx-isjh4); closed
	// exactly once, by sweepStopOnce, from Close.
	sweepStop     chan struct{}
	sweepStopOnce sync.Once
	// sweepDone closes when the scheduled sweep goroutine has actually
	// returned, so Close can wait for it rather than leaving it to exit on
	// its own time — the same shape every other owned goroutine in this
	// service (watchExit, the output pumps) is stopped by, via hs.stop.
	sweepDone chan struct{}

	mu       sync.Mutex
	sessions map[string]*hostSession
	// keys are the live idempotency claims (L7), one entry per key that a
	// spawn is holding or has resolved. It is guarded by the same mutex as
	// sessions BECAUSE the two are one fact: `keys[k].session != ""` implies
	// `sessions[keys[k].session]` exists, and the only way to keep that true
	// is to change both under one lock.
	keys   map[string]*keyClaim
	budget int64
	// sinks are the connections currently bound, and there may be SEVERAL:
	// D12 is same-UID trust, so any nocx under that account may connect, and
	// the helper's accept loop serves them all at once. It is deliberately a
	// field rather than a constructor argument: the service outlives every
	// connection it serves, which is the whole of D1.
	//
	// It is a set rather than one value because the alternative was measured
	// and it is wrong: with "the newest connection wins", a second coordinator
	// binding silently stole the first one's data frames, and the FIRST one's
	// release then found it no longer held the slot and dropped nothing — so a
	// dead connection's write capability was never released and no later
	// coordinator could ever take it.
	sinks map[Sink]struct{}
	// attachSeq mints attachment ids, which are disposable and never reach
	// the ledger (D2) — so a counter is enough and a random id would only
	// suggest otherwise.
	attachSeq uint64
}

// Compile-time proof that this satisfies the host's extension points: a
// service, a coder of its own refusals, and a receiver of data-plane frames.
var (
	_ host.Service          = (*Service)(nil)
	_ host.RefusalCoder     = (*Service)(nil)
	_ host.DataPlane        = (*Service)(nil)
	_ host.ResponseObserver = (*Service)(nil)
)

// New builds the service. It starts nothing: a helper with no sessions holds
// no PTY, and the first spawn is what makes this generation resident.
func New(opts Options) *Service {
	return newWithLifecycleTimer(opts, nil)
}

// newWithLifecycleTimer is the deterministic constructor seam for daemon
// lifecycle tests. Production leaves afterFunc nil and uses time.AfterFunc.
func newWithLifecycleTimer(opts Options, afterFunc lifecycleAfterFunc) *Service {
	s := &Service{
		generation: opts.Generation,
		spawner:    opts.Spawner,
		sudoBroker: opts.SudoBroker,
		sshSpawner: opts.SSHSpawner,
		inspector:  opts.Inspector,
		screen:     opts.Screen,
		log:        opts.Log,
		limits:     opts.Limits.withDefaults(),
		now:        opts.Now,
		newID:      opts.NewID,
		sessions:   make(map[string]*hostSession),
		keys:       make(map[string]*keyClaim),
		sinks:      make(map[Sink]struct{}),
		sweepStop:  make(chan struct{}),
		sweepDone:  make(chan struct{}),
	}
	if s.screen == nil {
		s.screen = defaultScreen
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = defaultAbsenceNow
	}
	if s.newID == nil {
		s.newID = randomID
	}
	if afterFunc == nil && opts.LifecycleTimers != nil {
		afterFunc = func(d time.Duration, f func()) lifecycleTimer {
			return opts.LifecycleTimers.AfterFunc(d, f)
		}
	}
	if afterFunc == nil {
		s.lifecycle = newDaemonLifecycle(opts.StartupGrace, opts.ConnectedGrace, opts.OnDrained)
	} else {
		s.lifecycle = newDaemonLifecycleWithTimer(opts.StartupGrace, opts.ConnectedGrace, opts.OnDrained, afterFunc)
	}
	s.lifecycle.reserveGeneration = opts.ReserveGeneration
	interval := opts.SweepInterval
	if interval <= 0 {
		interval = defaultSweepInterval
	}
	// RUN ON ITS OWN SCHEDULE, not only when a caller happens to ask
	// something (nocx-isjh4, owner review): a helper nobody calls again is
	// exactly the orphan case D-amendment 3 exists for, and inventory/spawn
	// (the two lazy hooks — WindowBytesInUse is a pure observer and sweeps
	// nothing) never fire for it. The interval is real wall-clock
	// time — a ticker, not the injectable Now — because scheduling WHEN to
	// look is a different question from what a session's age is measured
	// against once looked at; sweepExpired still measures age with s.now
	// alone, so a test can drive that half with a fake clock and this half
	// with a real, short interval, without the two seams touching each other.
	go s.sweepLoop(interval)
	return s
}

// sweepLoop runs sweepExpired on a fixed real-time schedule until Close
// stops it. It is a goroutine because the service otherwise starts none of
// its own — spawn's watchers and pumps are per-session — and this is the
// one piece of upkeep no session's own lifecycle can be asked to carry.
func (s *Service) sweepLoop(interval time.Duration) {
	defer close(s.sweepDone)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.sweepStop:
			return
		case <-ticker.C:
			s.sweepExpired()
		}
	}
}

// Admit reserves the daemon's right to keep serving until the returned release
// is called. It is the same reservation a spawn takes, because it answers the
// same question — "is work in progress that the daemon must not be retired
// under" — and the fs service takes it for the life of every open write
// session so the last hosted session's drain waits for a commit or an abort
// (nocx-oalo1.12.5).
func (s *Service) Admit() (func(), error) { return s.lifecycle.admit() }

// AdmitSSH holds this generation while an SSH resource is active.
func (s *Service) AdmitSSH() (func(), error) { return s.lifecycle.admitSSH() }

// ConnectionPanelWork is the host.PanelWork capability: this connection has
// asked `git` or `fs` for something, so it is not a client on its way to a
// spawn and ConnectedIdleGrace has nothing left to ask about it
// (nocx-oalo1.12.5).
func (s *Service) ConnectionPanelWork(*host.Host) { s.lifecycle.panelWorking() }

// panelWorkedSink is the optional extra a connection may implement: its own
// record of having asked for panel work (host.Host.PanelWorked). It is asked
// at release rather than remembered here, because the connection is the thing
// that asked and a second record of it would be a copy that could drift.
type panelWorkedSink interface{ PanelWorked() bool }

// Bind adds sink to the connections this service speaks on and returns the
// release that ends it. Releasing drops every attachment made ON THAT
// CONNECTION — an attachment IS a connection and its lease (D2) — and touches
// no session, no window, no process, and no other connection's attachments.
//
// The interval, both ends named: from Bind until the returned release, frames
// produced for a subscriber that attached on that connection go to that sink
// and to nothing else; after it they go nowhere and are not queued for a
// connection that may never come. A coordinator that drained into no consumer
// would be a second window with its own capacity and owner, which is the thing
// this design has one of (D16).
//
// Several connections may be bound at once and none displaces another: the
// helper's accept loop puts one protocol engine on each, and this is the seam
// where "process-scoped registry, connection-scoped engines" is actually
// enforced rather than described.
func (s *Service) Bind(sink Sink) (release func()) {
	// THE CONNECTION IS A LIFECYCLE FACT, and this is where it is counted: a
	// daemon a coordinator has reached is in use, so the startup deadline —
	// which asks whether it was ever reached — stops being asked. The count
	// is per bound connection and ends with the release below, which bounds a
	// daemon nobody ever spawned on from the moment its client leaves.
	s.lifecycle.clientBound()
	s.mu.Lock()
	s.sinks[sink] = struct{}{}
	s.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.sinks, sink)
			live := s.live()
			s.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), stopGrace)
			defer cancel()
			for _, hs := range live {
				hs.releaseConnection(ctx, sink)
			}
			// The connection's own errand decides what happens to the bound: a
			// panel client that asked git or fs is armed again only now, and a
			// client that asked nothing is the abandoned coordinator the bound
			// exists for (nocx-oalo1.12.5, nocx-398ca).
			worked := false
			if panel, ok := sink.(panelWorkedSink); ok {
				worked = panel.PanelWorked()
			}
			s.lifecycle.clientReleased(worked)
		})
	}
}

// Close ends every session this helper holds. It is process shutdown, not a
// caller's request: ending one session deliberately is close-session and is
// nocx-k6p18.7's verb.
//
// It also stops the scheduled sweep goroutine (nocx-isjh4) and waits for it
// to actually exit, the same way every other goroutine this service owns is
// stopped by hs.stop below — a Close that returned while the sweep was still
// running could race a caller's own read of a Service it was just told is
// finished with.
func (s *Service) Close() {
	s.lifecycle.stop()
	s.sweepStopOnce.Do(func() { close(s.sweepStop) })
	<-s.sweepDone

	s.mu.Lock()
	live := s.live()
	s.sessions = make(map[string]*hostSession)
	// Every claim goes with the rows it named: a key outliving the inventory
	// it points into would answer a retry with a session that no longer
	// exists. In-flight claims are released by their own spawn, which either
	// resolves into the new map or removes itself from it.
	s.keys = make(map[string]*keyClaim)
	s.budget = 0
	s.sinks = make(map[Sink]struct{})
	s.mu.Unlock()
	for _, hs := range live {
		hs.stop()
	}
}

// WindowBytesInUse is the aggregate this helper has committed. Exported so the
// budget can be asserted on rather than inferred from behaviour.
//
// It does NOT sweep (nocx-isjh4, coordinator review 2026-09-15): it has no
// production caller — it exists for a caller to OBSERVE the budget, and an
// observer that changes what it observes cannot tell a real effect from its
// own side effect. TestTheScheduledSweepReleasesAnOrphanedSessionOnItsOwn
// passed with the scheduled loop deleted entirely, because this method's own
// sweep was doing the work the test meant to be checking — a defect in the
// test caught by AGENTS.md's own rules 1 and 2, not a caveat to note and
// move past. The sweep still runs lazily wherever a caller other than a pure
// observer touches the service — inventory() and evictForBudget (spawn's own
// budget check) — and on its own schedule (sweepLoop).
func (s *Service) WindowBytesInUse() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.budget
}

// live lists the sessions. The caller must hold s.mu.
func (s *Service) live() []*hostSession {
	out := make([]*hostSession, 0, len(s.sessions))
	for _, hs := range s.sessions {
		out = append(out, hs)
	}
	return out
}

// --- host.Service -----------------------------------------------------------

func (s *Service) Name() string { return proto.ServiceSession }

func (s *Service) Ops() []string {
	return []string{
		proto.OpSpawn, proto.OpSpawnSSH, proto.OpSessions, proto.OpAttach, proto.OpAck,
		proto.OpConfirmRows,
		proto.OpDetach, proto.OpResize, proto.OpCloseSession, proto.OpCloseClaimedSession, proto.OpSignal,
		proto.OpAdoptLifecycle, proto.OpLifecycleComplete, proto.OpLifecycleEntered, proto.OpScreen, proto.OpScreenCapture, proto.OpScreenResend, proto.OpScreenVisibility, proto.OpReplay,
		proto.OpSnapshot, proto.OpTarget, proto.OpIntent, proto.OpIntentStatus, proto.OpAccessBump,
		proto.OpSetScrollback,
		proto.OpHistoryPage, proto.OpOpenSudoTicket, proto.OpRevokeSudoTicket,
		proto.OpStop,
	}
}

func (s *Service) ParamsSchema(op string) *host.Schema {
	switch op {
	case proto.OpOpenSudoTicket, proto.OpRevokeSudoTicket:
		return host.SchemaFor(proto.SudoTicketRef{})
	case proto.OpSpawn:
		return host.SchemaFor(proto.SpawnParams{})
	case proto.OpSpawnSSH:
		return host.SchemaFor(proto.SSHSpawnParams{})
	case proto.OpSessions:
		return host.SchemaFor(proto.SessionsParams{})
	case proto.OpStop:
		return host.SchemaFor(proto.StopParams{})
	case proto.OpAttach:
		return host.SchemaFor(proto.AttachParams{})
	case proto.OpAck:
		return host.SchemaFor(proto.AckParams{})
	case proto.OpConfirmRows:
		return host.SchemaFor(proto.ConfirmRowsParams{})
	case proto.OpDetach:
		return host.SchemaFor(proto.DetachParams{})
	case proto.OpResize:
		return host.SchemaFor(proto.ResizeParams{})
	case proto.OpCloseSession:
		return host.SchemaFor(proto.CloseSessionParams{})
	case proto.OpCloseClaimedSession:
		return host.SchemaFor(proto.CloseClaimedSessionParams{})
	case proto.OpSignal:
		return host.SchemaFor(proto.SignalParams{})
	case proto.OpAdoptLifecycle:
		return host.SchemaFor(proto.AdoptLifecycleParams{})
	case proto.OpScreen:
		return host.SchemaFor(proto.ScreenParams{})
	case proto.OpScreenCapture:
		return host.SchemaFor(proto.ScreenCaptureParams{})
	case proto.OpScreenResend:
		return host.SchemaFor(proto.ScreenResendParams{})
	case proto.OpScreenVisibility:
		return host.SchemaFor(proto.ScreenVisibilityParams{})
	case proto.OpReplay:
		return host.SchemaFor(proto.ReplayParams{})
	case proto.OpHistoryPage:
		return host.SchemaFor(proto.HistoryPageParams{})
	case proto.OpSnapshot:
		return host.SchemaFor(proto.SnapshotParams{})
	case proto.OpTarget:
		return host.SchemaFor(proto.TargetParams{})
	case proto.OpIntent:
		return host.SchemaFor(proto.IntentParams{})
	case proto.OpIntentStatus:
		return host.SchemaFor(proto.IntentStatusParams{})
	case proto.OpAccessBump:
		return host.SchemaFor(proto.AccessBumpParams{})
	case proto.OpLifecycleComplete:
		return host.SchemaFor(proto.LifecycleCompleteParams{})
	case proto.OpLifecycleEntered:
		return host.SchemaFor(proto.LifecycleEnteredParams{})
	case proto.OpSetScrollback:
		return host.SchemaFor(proto.SetScrollbackParams{})
	}
	return nil
}

// intentServiceMutations are the two ops a caller's cancelled context must
// never be read as "not executed" (D11, nocx-6q1uh.6, spec §6.5's own
// framing: "transport cancellation never implies not executed"). session.intent
// runs to its commit point once the owner has it — bytes on a PTY cannot be
// recalled, and a half-applied bump would leave some queued intents refused
// under the new epoch and others still judged by the old one. Every other op
// here is a single read with nothing to half-apply.
var intentServiceMutations = map[string]bool{
	proto.OpIntent:     true,
	proto.OpAccessBump: true,
}

// RefusesCancel: session.intent and session.access-bump refuse cancellation
// (above); every other operation here is short and none half-applies — the
// long-running thing is the SESSION, and a session is not a request.
func (s *Service) RefusesCancel(op string) bool { return intentServiceMutations[op] }

// Refusal codes this service's errors for the wire, so the coordinator
// switches on a code rather than on a message. ErrNoSuchSession is the one
// that matters most: the coordinator's reconciliation turns exactly this code
// into the `absent` verdict, and anything it cannot recognise stays `unknown`.
func (s *Service) Refusal(err error) (string, json.RawMessage) {
	// A REFUSAL MADE BY ANOTHER SERVICE CROSSES UNCHANGED, and it comes first
	// because it is the only arm whose code this service did not invent.
	//
	// spawn-ssh asks the ssh service to open a channel, and everything that can
	// go wrong there — an unreachable host, a credential the server refuses, a
	// host key that changed, a sealed vault the coordinator answered with — is
	// already a refusal in the caller's own vocabulary, carrying the evidence
	// the coordinator rebuilds its typed error from. Dropping that code here
	// and reporting `internal` instead would tell every caller that the helper
	// broke, while the host-key sheet that should have been raised never was:
	// the exact conflation internal/helper/sshsvc's own classifier exists to
	// prevent, one service over.
	var refusal *proto.Refusal
	if errors.As(err, &refusal) {
		return refusal.Code, refusal.Details
	}
	switch {
	case errors.Is(err, ErrDraining):
		return proto.ErrCodeDraining, nil
	case errors.Is(err, ErrSessionsActive):
		return proto.ErrCodeSessionsActive, nil
	case errors.Is(err, ErrNoSuchSession):
		return proto.ErrCodeNoSuchSession, nil
	case errors.Is(err, ErrNotAttached), errors.Is(err, ErrBadSubscriber),
		errors.Is(err, ErrAckAhead), errors.Is(err, ErrAckBehind), errors.Is(err, ErrBadKey), errors.Is(err, ErrBadIdleDays), errors.Is(err, ErrBadPlainSSH):
		return proto.ErrCodeBadParams, nil
	case errors.Is(err, ErrNoWriter), errors.Is(err, ErrNotTheWriter), errors.Is(err, ErrStaleLease), errors.Is(err, errSudoTicketUnavailable):
		return proto.ErrCodeWriteRefused, nil
	case errors.Is(err, ErrBudget):
		return proto.ErrCodeWindowBudget, nil
	case errors.Is(err, ErrSignal):
		return proto.ErrCodeBadParams, nil
	case errors.Is(err, ErrReplay):
		return proto.ErrCodeBadParams, nil
	case errors.Is(err, ErrSpawn):
		return proto.ErrCodeSpawnFailed, nil
	case errors.Is(err, ErrNoSSHSpawner):
		return proto.ErrCodeNoSSHClient, nil
	case errors.Is(err, ErrCwdUnsupported), errors.Is(err, ErrRemotePgid), errors.Is(err, ErrBadSSHParams), errors.Is(err, errBadFence), errors.Is(err, errBadEntry):
		return proto.ErrCodeBadParams, nil
	case errors.Is(err, errBadTargetKind):
		return proto.ErrCodeBadParams, nil
	// session.target's own refusals (nocx-6q1uh.6, spec §6.1, §6.2): a
	// transport-level code rather than an IntentResult.refusal, because
	// target mints nothing a caller could poll session.intent-status for —
	// there is no token yet to name one by.
	case errors.Is(err, ErrSnapshotGone):
		return "snapshot_gone", nil
	case errors.Is(err, ErrCapacity):
		return "capacity", nil
	}
	return "", nil
}

func (s *Service) Call(ctx context.Context, op string, params json.RawMessage) (any, error) {
	switch op {
	case proto.OpOpenSudoTicket:
		var p proto.SudoTicketRef
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.openSudoTicket(ctx, p)
	case proto.OpRevokeSudoTicket:
		var p proto.SudoTicketRef
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.revokeSudoTicket(ctx, p)
	case proto.OpSpawn:
		var p proto.SpawnParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.spawn(ctx, p)
	case proto.OpSpawnSSH:
		var p proto.SSHSpawnParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.spawnSSH(ctx, p)
	case proto.OpSessions:
		var p proto.SessionsParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.inventory(p), nil
	case proto.OpStop:
		var p proto.StopParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.stop()
	case proto.OpAttach:
		var p proto.AttachParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.attach(ctx, p)
	case proto.OpAck:
		var p proto.AckParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		hs, err := s.find(p.Session)
		if err != nil {
			return nil, err
		}
		sink, _ := host.ConnectionFrom(ctx).(Sink)
		// ONE READER OWNS EACH CURSOR (nocx-2v80t.3.44). An ack that names a
		// lifecycle offset is the LIFECYCLE reader's, and it acks that cursor
		// alone. Its Offset is the PTY position it read beside the lifecycle
		// one, carried because the wire has always required the field, and
		// the PTY reader acks that cursor itself, concurrently: when the PTY
		// reader's newer ack lands first, the piggybacked offset is behind
		// the cursor, and judging it refused the whole ack and lost the
		// lifecycle offset it was sent for. So it is not judged and not
		// applied here. The field stays on the wire for the generations that
		// still apply it.
		if p.LifecycleOffset != nil {
			if err := hs.ackLifecycle(sink, p.Subscriber, *p.LifecycleOffset); err != nil {
				return nil, err
			}
			return proto.AckResult{}, nil
		}
		if err := hs.ack(sink, p.Subscriber, p.Offset); err != nil {
			return nil, err
		}
		return proto.AckResult{}, nil
	case proto.OpConfirmRows:
		var p proto.ConfirmRowsParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		hs, err := s.find(p.Session)
		if err != nil {
			return nil, err
		}
		sink, _ := host.ConnectionFrom(ctx).(Sink)
		if err := hs.confirmRows(sink, p.Subscriber, p.UpToRow); err != nil {
			return nil, err
		}
		return proto.ConfirmRowsResult{}, nil
	case proto.OpScreen:
		var p proto.ScreenParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.readScreen(p)
	case proto.OpScreenCapture:
		var p proto.ScreenCaptureParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.readScreenCapture(p)
	case proto.OpScreenResend:
		var p proto.ScreenResendParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.resendScreen(p)
	case proto.OpScreenVisibility:
		var p proto.ScreenVisibilityParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		hs, err := s.find(p.Session)
		if err != nil {
			return nil, err
		}
		sink, _ := host.ConnectionFrom(ctx).(Sink)
		return hs.setScreenVisibility(sink, p)
	case proto.OpReplay:
		var p proto.ReplayParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.replay(p)
	case proto.OpHistoryPage:
		var p proto.HistoryPageParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.historyPage(p)
	case proto.OpSnapshot:
		var p proto.SnapshotParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.snapshot(p)
	case proto.OpTarget:
		var p proto.TargetParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.target(p)
	case proto.OpIntent:
		var p proto.IntentParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.intent(ctx, p)
	case proto.OpIntentStatus:
		var p proto.IntentStatusParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.intentStatus(p)
	case proto.OpAccessBump:
		var p proto.AccessBumpParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.accessBump(p)
	case proto.OpLifecycleComplete:
		var p proto.LifecycleCompleteParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.lifecycleComplete(ctx, p)
	case proto.OpLifecycleEntered:
		var p proto.LifecycleEnteredParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.lifecycleEntered(ctx, p)
	case proto.OpDetach:
		var p proto.DetachParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		sink, _ := host.ConnectionFrom(ctx).(Sink)
		return s.detach(sink, p), nil
	case proto.OpResize:
		var p proto.ResizeParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		hs, err := s.find(p.Session)
		if err != nil {
			return nil, err
		}
		// Through the runtime, so the PTY and the emulator take the size
		// together and the commit in force is the one both are running at. The
		// request's context is not threaded: the commit is two ioctls and a
		// write on fds this process owns, and there is no partial state for a
		// cancellation to leave behind.
		if err := hs.resize(p.Cols, p.Rows, p.XPixel, p.YPixel); err != nil {
			return nil, err
		}
		return proto.ResizeResult{}, nil
	case proto.OpCloseSession:
		var p proto.CloseSessionParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		drains, err := s.closeSession(p)
		if err != nil {
			return nil, err
		}
		return closedSession{drains: drains}, nil
	case proto.OpCloseClaimedSession:
		var p proto.CloseClaimedSessionParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		outcome, drains, err := s.closeClaimedSession(ctx, p)
		if err != nil {
			return nil, err
		}
		return closedClaimedSession{
			CloseClaimedSessionResult: proto.CloseClaimedSessionResult{Outcome: outcome},
			drains:                    drains,
		}, nil
	case proto.OpSignal:
		var p proto.SignalParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		if err := s.signal(p); err != nil {
			return nil, err
		}
		return proto.SignalResult{}, nil
	case proto.OpAdoptLifecycle:
		var p proto.AdoptLifecycleParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		hs, err := s.find(p.Session)
		if err != nil {
			return nil, err
		}
		return proto.AdoptLifecycleResult{Lifecycle: hs.lifecycleLaunch}, nil
	case proto.OpSetScrollback:
		var p proto.SetScrollbackParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		hs, err := s.find(p.Session)
		if err != nil {
			return nil, err
		}
		// Through the runtime, the way a resize is: the runtime's mutex
		// makes the application indivisible against a feed, and the adapter
		// re-baselines its departed-rows measurement across it, so the prune
		// the new budget takes is never reported as a loss.
		if err := hs.runtime.ApplyScrollback(p.MaxLines); err != nil {
			return nil, err
		}
		hs.scrollback.Store(p.MaxLines)
		return proto.SetScrollbackResult{}, nil
	}
	return nil, fmt.Errorf("session: no op %q", op)
}

func decode(raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, into)
}

// --- the operations ---------------------------------------------------------

// spawn starts a shell under a new PTY and returns its inventory entry.
//
// The ORDER here is the whole of the partial-failure story, and each step
// names what is true if the next one fails:
//
//  1. clamp the bound and reserve it against the aggregate budget. A refusal
//     here has forked NOTHING — a budget checked after the fork would leave
//     an orphan shell every time it refused.
//  2. mint the id and spawn with it. The id is not visible in the inventory
//     until the PTY exists, but the spawner needs it to activate the
//     in-memory shell integration without an installed script. A spawn or id
//     failure releases the reservation and returns with no entry or process.
//  3. allocate the window, record the launch and register. Only now is the
//     session findable — which is the opening end of the interval "a session
//     is in the inventory from the moment its PTY exists".
//  4. start the output pump and the exit watcher. Both are attached to a
//     session that already exists, so a process that exits between step 3 and
//     step 4 is still observed: the watcher sees an already-closed Done.
//
// Before all four, and only when the caller minted one, comes the idempotency
// claim (L7) — see claimKey. It is FIRST because the whole point of it is to
// precede the first irreversible effect, and the budget reservation in step 1
// is already one: a repeat that reserved a second window before discovering it
// was a repeat would refuse itself at the budget on a helper with one session
// left in it.
// agentSet turns the wire's set of names into the list the launcher renders
// wrappers from, in a stable order so two requests that offer the same agents
// are the same request.
func agentSet(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for name, offered := range set {
		if offered {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Service) spawn(ctx context.Context, p proto.SpawnParams) (_ proto.SpawnResult, err error) {
	finishAdmission, admissionErr := s.lifecycle.admitSpawn(ctx)
	if admissionErr != nil {
		return proto.SpawnResult{}, admissionErr
	}
	defer finishAdmission()

	// THE PANE LAUNCH, SAID OUT LOUD (nocx-n14oo.2). This is where a pane's
	// shell is actually started, and the three ways it can fail below used to
	// return an ErrSpawn that named a cause nowhere. A backend waiting thirty
	// seconds for a hello it will never get learns from these lines which
	// shell was started, with what geometry, and whether it was given a
	// lifecycle carrier at all.
	ctx, lg, end := nocxlog.Start(ctx, nocxlog.NewSlogAdapter(s.log), "helper.session.spawn",
		"cwd", p.Cwd, "cols", p.Cols, "rows", p.Rows,
		"workspace", p.Workspace, "lifecycle_requested", p.Lifecycle != nil)
	defer func() { end(err) }()
	if plainErr := validatePlainSpawn(p); plainErr != nil {
		return proto.SpawnResult{}, fmt.Errorf("%w: %v", ErrBadPlainSSH, plainErr)
	}
	if p.SessionIdleDays != nil && *p.SessionIdleDays < 0 {
		return proto.SpawnResult{}, ErrBadIdleDays
	}
	if len(p.IdempotencyKey) > proto.MaxIdempotencyKey {
		return proto.SpawnResult{}, fmt.Errorf("%w: %d characters, the limit is %d",
			ErrBadKey, len(p.IdempotencyKey), proto.MaxIdempotencyKey)
	}
	claim, existing, err := s.claimKey(ctx, p.IdempotencyKey)
	if err != nil {
		return proto.SpawnResult{}, err
	}
	if existing != nil {
		return proto.SpawnResult{Entry: existing.entry(s.inspector), Reused: true}, nil
	}
	// From here the claim is HELD: every return below either resolves it onto
	// a registered session or releases it, and there is no path between them.
	spawned := false
	defer func() {
		if !spawned {
			s.releaseKey(claim)
		}
	}()

	bound := s.clamp(p.WindowBytes)
	reserved := bound
	if p.Lifecycle != nil {
		reserved += bound
	}
	rowBuffer := s.clampRowBuffer(p.RowBufferBytes)

	// Eviction under pressure (nocx-isjh4): closes exited, unattached
	// sessions oldest-exit-first when reserved would not otherwise fit,
	// BEFORE the refusal below is decided — so a spawn that fits once they
	// are gone never sees ErrBudget at all. A live shell, or an exited
	// session a coordinator still holds, is never touched here.
	s.evictForBudget(reserved + rowBuffer)

	s.mu.Lock()
	committed := s.budget
	rowBuffer, fits := s.fitRowBufferLocked(reserved, rowBuffer)
	if !fits {
		s.mu.Unlock()
		// The total is read UNDER the lock and carried out of it: reporting it
		// from the field after unlocking is a read of shared state that another
		// spawn may already have changed, which is a data race whatever it
		// prints.
		return proto.SpawnResult{}, budgetRefusal(committed, s.limits.BudgetBytes)
	}
	reserved += rowBuffer
	s.budget += reserved
	s.mu.Unlock()

	cols, rows := p.Cols, p.Rows
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}

	raw, err := s.newID()
	if err != nil {
		s.mu.Lock()
		s.budget -= reserved
		s.mu.Unlock()
		lg.Error("helper: could not mint a session id", "error", err)
		return proto.SpawnResult{}, fmt.Errorf("%w: %v", ErrSpawn, err)
	}
	lg = lg.With("session", proto.SessionHex(raw))

	proc, err := s.spawner.Spawn(SpawnRequest{
		PlainSSH:  p.PlainSSH,
		SessionID: proto.SessionHex(raw),
		Cwd:       p.Cwd,
		Env:       p.Env,
		Cols:      cols,
		Rows:      rows,
		XPixel:    p.XPixel,
		YPixel:    p.YPixel,
		Lifecycle: p.Lifecycle,
		// The shell's agent wrappers come from the record the CALLER read
		// (nocx-t5e7d): a fact of the request, like the endpoint below, and
		// never this daemon's, which has no profile to read. The wire carries
		// a set and this is where it becomes the list the launcher takes.
		Agents: agentSet(p.Agents),
		// The pane's tool endpoint is THIS request's and never this daemon's:
		// the endpoint socket is keyed by the generation, so several
		// coordinators ride one daemon (D12) and the caller that opened the
		// pane is the only party that knows which endpoint its tools belong
		// to (nocx-50w7p.18).
		AgentToolEndpoint: p.AgentToolEndpoint,
		// The bearer the launch stages for this pane's agent (nocx-e2bws), on
		// the same terms as the ssh route's: a fact about THIS request, minted
		// by the coordinator that asked for the pane.
		AgentToolToken: p.AgentToolToken,
	})
	if err != nil {
		s.mu.Lock()
		s.budget -= reserved
		s.mu.Unlock()
		lg.Error("helper: the pane's shell could not be started", "error", err)
		return proto.SpawnResult{}, fmt.Errorf("%w: %v", ErrSpawn, err)
	}

	var integrationRefusal, shellVersion string
	if facts, ok := proc.(interface{ IntegrationLaunchFacts() (string, string) }); ok {
		integrationRefusal, shellVersion = facts.IntegrationLaunchFacts()
	}
	return s.finishSpawn(claim, proc, proto.LaunchRecord{
		Kind: proto.LaunchKindLocal,
		Local: &proto.LocalLaunchRecord{
			PlainSSH:           p.PlainSSH != nil,
			Shell:              proc.Shell(),
			IntegrationRefusal: integrationRefusal,
			ShellVersion:       shellVersion,
			Cwd:                resolvedCwd(p.Cwd, proc),
			Pid:                proc.Pid(),
			Pgid:               processGroup(proc),
			Cols:               cols,
			Rows:               rows,
			WindowBytes:        bound,
			RowBufferBytes:     rowBuffer,
		},
	}, spawnShape{
		sessionID: proto.SessionHex(raw), raw: raw, workspace: p.Workspace, key: p.IdempotencyKey,
		cols: cols, rows: rows, xpixel: p.XPixel, ypixel: p.YPixel, bound: bound, reserved: reserved,
		idleDays: p.SessionIdleDays, rowBuffer: rowBuffer, scrollback: scrollbackOf(p.ScrollbackLines), lifecycle: p.Lifecycle,
	}, lg, &spawned)
}

// spawnSSH opens a session whose process is a shell channel on a FAR host
// (nocx-50w7p.4).
//
// It is the same walk as spawn with three differences, and each is a fact
// about what a remote session is rather than a variation of taste:
//
//   - the process comes from the SSHSpawner, which dials through this
//     machine's helper-side ssh client and asks THIS request's coordinator
//     connection for the credential and the host-key verdict;
//   - the launch record is the union's SSH branch, which carries no pid, no
//     pgid and no resolved cwd, because this machine has none of those facts;
//   - the inventory's observed evidence stays null, because the OS-evidence
//     seam answers about pids of THIS machine and there is no such pid here.
//
// Everything else — the idempotency claim, the budget, the runtime beside the
// process, the window, the exit watcher — is the same code, and it is the same
// code on purpose: a second copy of "a session is registered once its process
// exists" is where the two kinds of session would start disagreeing.
func (s *Service) spawnSSH(ctx context.Context, p proto.SSHSpawnParams) (_ proto.SpawnResult, err error) {
	finishAdmission, admissionErr := s.lifecycle.admitSpawn(ctx)
	if admissionErr != nil {
		return proto.SpawnResult{}, admissionErr
	}
	defer finishAdmission()

	ctx, lg, end := nocxlog.Start(ctx, nocxlog.NewSlogAdapter(s.log), "helper.session.spawn-ssh",
		"host", p.Destination.Host, "port", p.Destination.Port, "user", p.Destination.User,
		"cols", p.Cols, "rows", p.Rows, "mode", p.IntegrationMode, "lifecycle_requested", p.Lifecycle != nil)
	defer func() { end(err) }()

	// THE BUILD, FIRST, because it decides whether the rest of this function
	// can mean anything. A helper without the tag links no ssh client, so
	// there is no dial to make and no request that would work: the caller is
	// told what the binary is rather than what this request was.
	if s.sshSpawner == nil {
		return proto.SpawnResult{}, fmt.Errorf("%w: build with nocx_local_ssh to open ssh panes", ErrNoSSHSpawner)
	}
	if verr := validateSSHSpawn(p); verr != nil {
		// Renamed rather than assigned to the named return: this function's
		// `err` is the one its deferred end() reports, and a shadowed error
		// there is a failure whose cause and whose report can disagree.
		return proto.SpawnResult{}, verr
	}
	if p.SessionIdleDays != nil && *p.SessionIdleDays < 0 {
		return proto.SpawnResult{}, ErrBadIdleDays
	}
	if len(p.IdempotencyKey) > proto.MaxIdempotencyKey {
		return proto.SpawnResult{}, fmt.Errorf("%w: %d characters, the limit is %d",
			ErrBadKey, len(p.IdempotencyKey), proto.MaxIdempotencyKey)
	}
	claim, existing, err := s.claimKey(ctx, p.IdempotencyKey)
	if err != nil {
		return proto.SpawnResult{}, err
	}
	if existing != nil {
		return proto.SpawnResult{Entry: existing.entry(s.inspector), Reused: true}, nil
	}
	// From here the claim is HELD, exactly as in spawn: every return either
	// resolves it onto a registered session or releases it.
	spawned := false
	defer func() {
		if !spawned {
			s.releaseKey(claim)
		}
	}()

	bound := s.clamp(p.WindowBytes)
	reserved := bound
	if p.Lifecycle != nil {
		reserved += bound
	}
	rowBuffer := s.clampRowBuffer(p.RowBufferBytes)

	// See spawn's identical step: eviction under pressure runs before the
	// refusal below is decided (nocx-isjh4).
	s.evictForBudget(reserved + rowBuffer)

	s.mu.Lock()
	committed := s.budget
	rowBuffer, fits := s.fitRowBufferLocked(reserved, rowBuffer)
	if !fits {
		s.mu.Unlock()
		// The total is read UNDER the lock and carried out of it: reporting it
		// from the field after unlocking is a read of shared state that another
		// spawn may already have changed, which is a data race whatever it
		// prints.
		return proto.SpawnResult{}, budgetRefusal(committed, s.limits.BudgetBytes)
	}
	reserved += rowBuffer
	s.budget += reserved
	s.mu.Unlock()

	cols, rows := p.Cols, p.Rows
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	raw, err := s.newID()
	if err != nil {
		s.mu.Lock()
		s.budget -= reserved
		s.mu.Unlock()
		lg.Error("helper: could not mint a session id", "error", err)
		return proto.SpawnResult{}, fmt.Errorf("%w: %v", ErrSpawn, err)
	}
	lg = lg.With("session", proto.SessionHex(raw))

	// Minted before the dial so the liveness sink can name a session that
	// does not exist as a *hostedSession yet — the same reason spawn's own
	// exit watcher is armed against a raw id (finishSpawn) rather than
	// waiting for one.
	hostID := proto.HostSessionID{Generation: s.generation, Session: proto.SessionHex(raw)}

	proc, err := s.sshSpawner.SpawnSSH(ctx, SSHSpawnRequest{
		SessionID:          proto.SessionHex(raw),
		Destination:        p.Destination,
		Reconnect:          p.Reconnect,
		AcceptOnTrust:      p.AcceptOnTrust,
		HostKeyFingerprint: p.HostKeyFingerprint,
		Shell:              p.Shell,
		Mode:               p.IntegrationMode,
		// The pane's bearer, on the same terms as the endpoint above: a fact
		// about THIS request (nocx-50w7p.16).
		AgentToolToken: p.AgentToolToken,
		// Per request, for the same reason `spawn`'s is (nocx-50w7p.18):
		// what arrives on the far-side tool socket is FOR the coordinator
		// that opened this pane, and only that coordinator can name its own
		// endpoint on this machine.
		AgentToolEndpoint: p.AgentToolEndpoint,
		// Why there is no tool surface on this pane, when the caller said: a
		// code from internal/shellintegration's closed set, rendered into the
		// launch's environment for the shell to name to a person (nocx-e2bws).
		AgentToolsAbsent: p.AgentToolsAbsent,
		Cols:             cols,
		Rows:             rows,
		Lifecycle:        p.Lifecycle,
		// The helper is the party holding this connection (ADR-0057), so it
		// is the only party that can arm a prober against it — nocx-y6fh7
		// item 6. A dead connection needs no separate report: the prober
		// gives up by closing the transport, which ends this session's
		// channel exactly as any other end does, and notifyExit below
		// carries it from there. This sink is for the non-terminal half —
		// the far end answering late or not yet — which has no exit to ride.
		KeepaliveInterval: time.Duration(p.KeepaliveIntervalMS) * time.Millisecond,
		OnLiveness: func(responsive bool, roundTrip time.Duration) {
			s.notifyLiveness(hostID, responsive, roundTrip)
		},
	})
	if err != nil {
		s.mu.Lock()
		s.budget -= reserved
		s.mu.Unlock()
		lg.Error("helper: the remote shell channel could not be opened", "error", err)
		// The refusal is the ssh service's own where it has one — a sealed
		// vault, a changed host key, an unreachable host are all *proto.Refusal
		// with a code the coordinator already switches on — and only what has
		// no code becomes a spawn failure. Wrapping everything as ErrSpawn
		// would send a person to look at the request when the answer is about
		// the host.
		var refusal *proto.Refusal
		if errors.As(err, &refusal) {
			return proto.SpawnResult{}, err
		}
		return proto.SpawnResult{}, fmt.Errorf("%w: %v", ErrSpawn, err)
	}

	return s.finishSpawn(claim, proc, proto.LaunchRecord{
		Kind: proto.LaunchKindSSH,
		SSH: &proto.SSHLaunchRecord{
			Host:        p.Destination.Host,
			Port:        p.Destination.Port,
			User:        p.Destination.User,
			IdentityRef: p.Destination.Identity.CredentialOf().Ref,
			Shell:       string(shellKindOrAuto(p.Shell)),
			// Empty, always: this helper resolved no directory on the far
			// side. See proto.SSHLaunchRecord.
			Cwd:            "",
			Cols:           cols,
			Rows:           rows,
			WindowBytes:    bound,
			RowBufferBytes: rowBuffer,
		},
	}, spawnShape{
		sessionID: proto.SessionHex(raw), raw: raw, workspace: p.Workspace, key: p.IdempotencyKey,
		cols: cols, rows: rows, xpixel: p.XPixel, ypixel: p.YPixel, bound: bound, reserved: reserved,
		idleDays: p.SessionIdleDays, rowBuffer: rowBuffer, scrollback: scrollbackOf(p.ScrollbackLines), lifecycle: p.Lifecycle,
	}, lg, &spawned)
}

// validateSSHSpawn refuses a remote spawn the helper will not perform, before
// the claim is taken or anything is dialed.
func validateSSHSpawn(p proto.SSHSpawnParams) error {
	switch {
	case p.Destination.Host == "":
		return fmt.Errorf("%w: no host", ErrBadSSHParams)
	case p.Destination.Port <= 0 || p.Destination.Port > 65535:
		return fmt.Errorf("%w: port %d", ErrBadSSHParams, p.Destination.Port)
	case p.Destination.User == "":
		return fmt.Errorf("%w: no user", ErrBadSSHParams)
	// The interactive rung is the one auth kind whose identity carries no
	// reference BY DESIGN (proto.SSHIdentity's own comment: "the interactive
	// rung — a person — carries neither"): there is nothing stored to name
	// before the far side has even asked a question. Refusing it here was
	// this check reading every auth kind through the password/key rule,
	// which turned the ordinary "the profile named nothing, ask a person"
	// path into ErrBadSSHParams before the ask could happen.
	case p.Destination.Identity.Auth != proto.SSHAuthInteractive && p.Destination.Identity.CredentialOf().Ref == "":
		return fmt.Errorf("%w: no credential reference", ErrBadSSHParams)
	}
	if p.Cwd != "" {
		return fmt.Errorf("%w: %q", ErrCwdUnsupported, p.Cwd)
	}
	switch p.Shell {
	case "", proto.SSHShellAuto, proto.SSHShellBash, proto.SSHShellZsh, proto.SSHShellUnknown:
	default:
		return fmt.Errorf("%w: shell %q is not one this helper launches", ErrBadSSHParams, p.Shell)
	}
	// The reason code is a CLOSED SET internal/shellintegration owns
	// (agenttools.go: the codes, the environment variable's name and the
	// render), and this asks the OWNER rather than keeping a second copy of the
	// list. A code this build's shells cannot turn into a sentence is refused
	// rather than exported: a shell handed one would report nothing at all, or
	// worse, a sentence about a state nobody is in (nocx-e2bws).
	if p.AgentToolsAbsent != "" && !shellintegration.AgentToolsAbsent(p.AgentToolsAbsent).Known() {
		return fmt.Errorf("%w: agent tools absent reason %q is not one this helper knows", ErrBadSSHParams, p.AgentToolsAbsent)
	}
	// AND IT MAY NOT CONTRADICT A PATH — there is no path left to contradict,
	// since the ssh route's far-host paths were deleted with the case they
	// served (nocx-e2bws): a pane this machine's helper carries on a host with
	// no helper of its own has no tool surface, and says so.
	return nil
}

// shellKindOrAuto resolves the empty default, which the wire allows because it
// is the ordinary value: a caller that has not pinned a tier means "the far
// side decides".
func shellKindOrAuto(kind proto.SSHShellKind) proto.SSHShellKind {
	if kind == "" {
		return proto.SSHShellAuto
	}
	return kind
}

// The row buffer's bounds (nocx-2v80t.3.36). The value is the person's
// setting and travels at spawn; these are what the helper does with it.
// DefaultRowBufferBytes is what a spawn naming none gets, sized from the
// queue it replaces: 256 batches of one feed's departures, a feed departing
// about one 80-column screen, is 256 × 24 rows × 80 cells × 40 bytes ≈ 20 MB.
// MaxRowBufferBytes is the ceiling, because the memory is spent on the
// machine the helper runs on, whatever the coordinator asks for: 256 MiB,
// half the default aggregate budget, so one session can never take it all.
//
// MinRowBufferBytes is the floor (nocx-2v80t.3.38): 4 MiB holds one closing
// screen of 400 columns × 250 rows — 100,000 cells at about 41 bytes each
// (emissionBytes: a 40-byte cell and its grapheme), ≈ 3.9 MiB — with the
// incomplete marker beside it. A smaller buffer could not carry one end
// marker whole, and every block would end incomplete at its first boundary.
// A request below it is raised to it; the aggregate budget never shrinks a
// buffer below it either, and a spawn that cannot fit it is refused. These
// are DefaultLimits' values; Limits carries them so the composition root
// owns them like the window's.
const (
	DefaultRowBufferBytes int64 = 20 << 20
	MinRowBufferBytes     int64 = 4 << 20
	MaxRowBufferBytes     int64 = 256 << 20
)

// clampRowBuffer applies the helper's floor and ceiling to a spawn's
// requested buffer; the aggregate budget is applied where the budget is
// committed (fitRowBufferLocked).
func (s *Service) clampRowBuffer(requested int64) int64 {
	switch {
	case requested <= 0:
		return s.limits.DefaultRowBufferBytes
	case requested < s.limits.MinRowBufferBytes:
		return s.limits.MinRowBufferBytes
	case requested > s.limits.MaxRowBufferBytes:
		return s.limits.MaxRowBufferBytes
	}
	return requested
}

// fitRowBufferLocked applies the helper-wide aggregate to a clamped row
// buffer, after the window's own reservation (AD-10, nocx-2v80t.3.38): the
// row buffer is spent on this machine exactly as the window is, so it counts
// against the same budget. A session asking for more than is left gets what
// is left, never below the floor; with less than the floor left, it does not
// fit. Called under s.mu.
func (s *Service) fitRowBufferLocked(reserved, want int64) (int64, bool) {
	left := s.limits.BudgetBytes - s.budget - reserved
	if left < s.limits.MinRowBufferBytes {
		return 0, false
	}
	return min(want, left), true
}

// spawnShape is everything finishSpawn needs that is not the process itself:
// the identity the session is registered under, the window accounting already
// reserved, and the lifecycle request (which decides whether a second window is
// reserved for the descriptor channel).
type spawnShape struct {
	idleDays  *int
	sessionID string
	// raw is the same id in the data plane's spelling. It travels BESIDE the
	// hex rather than being derived from it in finishSpawn, because the bytes
	// are what newID produced and the hex is what was made from them: parsing
	// the hex back would be a second derivation of one fact, with a failure
	// arm that can only fire if the first one is already broken.
	raw       [16]byte
	workspace proto.WorkspaceID
	key       string
	cols      uint16
	rows      uint16
	// xpixel/ypixel are the client's cell metrics in TIOCSWINSZ's whole-area
	// units, zero meaning unmeasured. They reach the one decode,
	// cellGeometry, in finishSpawn.
	xpixel   uint16
	ypixel   uint16
	bound    int64
	reserved int64
	// rowBuffer is the session's row buffer bound, clamped (nocx-2v80t.3.36).
	rowBuffer int64
	// scrollback is the session's scrollback budget in physical lines,
	// resolved from the spawn (nil named none and took the default;
	// nocx-zg3k3.10.1).
	scrollback uint64
	lifecycle  *proto.LifecycleLaunch
}

// finishSpawn builds the session around a process that ALREADY EXISTS: the
// terminal beside it, the window, the launch record, the inventory row, and the
// three goroutines that serve it.
//
// It is the second half of both spawn and spawn-ssh, and it is one function
// rather than two copies because these are the steps that must agree about the
// intervals D5 and D10 are written in: the session enters the inventory once
// its process exists and not before, its claim resolves in the same critical
// section that adds the row, and the runtime is created before the first byte
// is read.
//
// On failure it releases the budget reservation and closes the process, and
// reports `spawned` false through the pointer so the caller's deferred
// releaseKey runs — there is no path on which a claim is resolved onto a
// session that was never registered, and none on which a reserved window is
// leaked by a spawn that produced nothing.
func (s *Service) finishSpawn(claim *keyClaim, proc Process, launch proto.LaunchRecord, shape spawnShape, lg nocxlog.Logger, spawned *bool) (proto.SpawnResult, error) {
	release := func() {
		_ = proc.Close()
		s.mu.Lock()
		s.budget -= shape.reserved
		s.mu.Unlock()
	}
	rt, screen, err := newSessionRuntime(s.screen, proc, shape.sessionID, shape.cols, shape.rows, shape.xpixel, shape.ypixel)
	if err != nil {
		// Nothing has been read from this process and nothing has been
		// registered, so the spawn has produced nothing: end it rather than
		// leave a process running with no terminal state behind it, give the
		// reserved window back, and report the refusal the caller acts on.
		release()
		lg.Error("helper: the session's terminal could not be created", "error", err)
		return proto.SpawnResult{}, fmt.Errorf("%w: %v", ErrSpawn, err)
	}
	if shape.lifecycle != nil {
		if (shape.lifecycle.Recovery == "") != (shape.lifecycle.RecoveryEpisodeID == "") {
			screen.Close()
			release()
			lg.Error("helper: incomplete private recovery expectation")
			return proto.SpawnResult{}, fmt.Errorf("%w: incomplete recovery expectation", ErrSpawn)
		}
		if shape.lifecycle.Recovery != "" {
			if err := rt.SetRecoveryExpectation(shape.lifecycle.Recovery, shape.lifecycle.RecoveryEpisodeID); err != nil {
				screen.Close()
				release()
				lg.Error("helper: invalid private recovery expectation")
				return proto.SpawnResult{}, fmt.Errorf("%w: invalid recovery expectation", ErrSpawn)
			}
		}
	}
	win := newWindow(shape.bound)
	// The one I/O owner (nocx-6q1uh.3, spec §5), built over the runtime and
	// bound to it as its ReplySink BEFORE anything ever reads from proc — no
	// byte has been read yet (newSessionRuntime's whole reason for running
	// here rather than lazily), so there is no window in which Ingest could
	// run with no sink bound.
	owner := newSessionOwner(proc, rt, win, s.log)
	rt.SetReplies(owner)
	// The session's scrollback budget (nocx-zg3k3.10.1), applied BEFORE the
	// first byte is read: the retention the session keeps from birth is the
	// one its coordinator named, never the adapter's unlimited clearing. A
	// budget that cannot be applied fails the spawn — a session left
	// unlimited would be a state the person's setting says cannot exist,
	// and "the emulator refused" is a sentence about this pane, not a
	// default to run under.
	if err := rt.ApplyScrollback(shape.scrollback); err != nil {
		// The screen/runtime were created, but no session was registered and
		// no reader owns the terminal yet. Release the emulator as well as the
		// process and budget so this failed spawn leaves no setup resources
		// behind.
		screen.Close()
		release()
		lg.Error("helper: the session's scrollback budget could not be applied", "error", err)
		return proto.SpawnResult{}, fmt.Errorf("%w: %v", ErrSpawn, err)
	}
	// The session's one token book (nocx-6q1uh.4, spec §6.2), drawn over
	// THIS incarnation and bound to the owner before anything can submit a
	// token-bearing intent — the same ordering guarantee SetReplies already
	// gives Ingest. hs below gets the same instance, for the RPC handlers
	// (nocx-6q1uh.6) that mint and verify through hs rather than the owner.
	tokens := newTokenBook(rt.Incarnation(), s.now)
	owner.SetTokens(tokens)
	// The runtime's control epoch is granted lazily, by the first
	// session.intent this session ever receives (hostSession.ensureControl,
	// intent_ops.go) — not here. Granting it eagerly at spawn would make
	// ensureControl's own grant path dead code in every production spawn,
	// since it checks-then-grants and would always find one already in
	// force; see intent_ops.go's package doc for why the grant belongs
	// there instead.
	lifecycleWin := (*window)(nil)
	lifecycleBudget := int64(0)
	var lifecycleCarrier io.ReadWriteCloser
	if lp, ok := proc.(LifecycleProcess); ok {
		lifecycleCarrier = lp.Lifecycle()
		if lifecycleCarrier != nil {
			lifecycleWin = newWindow(shape.bound)
			lifecycleBudget = shape.bound
		}
	}
	if shape.lifecycle != nil && lifecycleWin == nil {
		s.mu.Lock()
		s.budget -= shape.bound
		s.mu.Unlock()
		// A LIFECYCLE ASKED FOR AND NOT GIVEN. The caller will now wait out a
		// hello budget for a channel that does not exist, and until this line
		// the only sign of it was that timeout, ten seconds later and in
		// another process. The ordinary cause is a launcher that declined the
		// far shell (an unsupported shell kind), which is a session that
		// integrates nothing rather than a failure of the pane; a helper whose
		// far listener was REFUSED never reaches this line, because spawn-ssh
		// refuses that request by name instead (sshsvc.OpenPaneListeners).
		lg.Warn("helper: a lifecycle channel was asked for and the launcher provided none")
	}
	hs := &hostSession{
		id:              proto.HostSessionID{Generation: s.generation, Session: shape.sessionID},
		raw:             shape.raw,
		workspace:       shape.workspace,
		key:             shape.key,
		startedAt:       s.now(),
		unattachedAt:    s.now(),
		idleTTL:         sessionIdleTTL(shape.idleDays, s.limits.UnclaimedSessionTTL),
		proc:            proc,
		win:             win,
		runtime:         rt,
		screen:          screen,
		owner:           owner,
		tokens:          tokens,
		now:             s.now,
		lifecycleWin:    lifecycleWin,
		lifecycleBudget: lifecycleBudget,
		// Retained for the life of the session, and only when there is a
		// window behind it: a launch kept for a shell that never got a
		// channel would be an identity a replacing coordinator could adopt
		// and then hear nothing on (nocx-k6p18.31).
		lifecycleLaunch: adoptableLaunch(shape.lifecycle, lifecycleWin),
		log:             s.log,
		launch:          launch,
		subs:            make(map[proto.SubscriberID]*subscriber),
		attachments:     make(map[proto.AttachmentID]*attachment),
		rowWake:         make(chan struct{}, 1),
		rowsDone:        make(chan struct{}),
		rowBufferBytes:  shape.rowBuffer,
		// THIS SPAWN OWES AN ANSWER that will name the session, and it is the
		// first of them: a retry handed the session adds its own before it can
		// answer (nocx-ouru5.1.9).
		answers: 1,
	}
	hs.scrollback.Store(shape.scrollback)
	// The book's tokens report themselves under this session's id — minted
	// one line above, so it could not be named at newTokenBook time.
	tokens.bindSession(hs.id)
	// The row stream bridge (nocx-2v80t.3.6), bound like SetReplies before
	// anything can read the process: the pump starts before owner.run does,
	// so the first feed's departures already have somewhere to go.
	rt.SetRowStream(&rowBridge{hs: hs})

	s.mu.Lock()
	hs.lifecycleCounted = true
	s.sessions[hs.id.Session] = hs
	s.lifecycle.sessionStarted()
	// The claim resolves onto the row in the SAME critical section that adds
	// it, so no reader can ever see a resolved claim naming a session the
	// inventory does not hold.
	s.resolveKeyLocked(claim, hs.id.Session)
	*spawned = true
	s.mu.Unlock()
	go owner.run()
	go hs.serveRows()
	if lifecycleCarrier != nil {
		go hs.lifecyclePump(lifecycleCarrier)
	}
	go hs.watchExit(s.now, s.notifyExit)

	lg.Info("session spawned", "session", hs.id.Session, "generation", string(s.generation),
		"kind", string(launch.Kind), "shell", launch.Shell(),
		"pid", launch.LocalPid(), "pgid", launch.LocalPgid(), "windowBytes", shape.bound,
		// The fact the hello-timeout hangs on: a pane with no carrier can
		// never authenticate, and that is knowable here rather than a
		// deadline later.
		"lifecycle_carrier", lifecycleCarrier != nil)
	return proto.SpawnResult{Entry: hs.entry(s.inspector)}, nil
}

// noteSpawnAnswer records what became of ONE answer that carried a session's id,
// and ends the session when that was the last answer and none of them reached
// anybody (nocx-ouru5.1.5, GitHub #689; nocx-ouru5.1.9 for the set).
//
// THE CASE, IN FULL. The person withdraws a slow open — the Operations row's
// Cancel is an `rpc.cancel`, the renderer going away or the tab being closed is
// the same event one layer down, and a far route's answer bound is the third —
// and the withdrawal reaches this daemon as a cancelled request. A fork is not
// recallable: by the time anybody knows, the shell exists and this service has
// registered it, with its output window, row buffer and lifecycle window
// reserved. The absence sweep would retain it for its configured lifetime,
// and indefinitely if expiry is disabled. Nothing can close it by name,
// because the only place its name exists is an answer nobody read.
//
// WHY IT IS THE HELPER'S TO DO, and not the coordinator's. The coordinator
// cannot: in exactly this case it never learned the session id. The helper is
// the only party that both made the session and knows what became of the answer
// — and it learns that from the host, at the one instant the question can be
// answered (Host's AnswerDelivery: the caller had gone, or the frame could not
// be written at all).
//
// OWNERSHIP IS DECIDED ONCE, OVER THE WHOLE SET OF ANSWERS. A session's id can
// be in more than one answer at a time: the spawn that made it, and every retry
// the idempotency claim handed it to before that answer was written
// (nocx-ouru5.1.9 — a hand-over is an answer still to come, not a delivery). So
// this counts rather than guesses:
//
//   - each answer takes one off `answers` as it is reported;
//   - an answer that REACHED somebody sets `delivered`, which is final: the id
//     is that caller's and no later failure may end the session;
//   - the session is ended only when the LAST answer has been reported and none
//     of them reached anybody.
//
// AND THE KEY IS HELD CLOSED UNTIL THE SHELL IS GONE. The claim is marked
// closing under this lock, so no retry can take it, and `closed` is closed only
// after removeSession has stopped the process — a retry that was waiting then
// forks beside nothing rather than beside a shell that is still running.
func (s *Service) noteSpawnAnswer(id proto.HostSessionID, delivery host.AnswerDelivery) {
	s.mu.Lock()
	hs, live := s.sessions[id.Session]
	if !live || hs.id.Generation != id.Generation {
		// Already gone: its budget is back and there is nothing to release.
		s.mu.Unlock()
		return
	}
	if hs.answers > 0 {
		hs.answers--
	}
	if !delivery.Withdrawn {
		// SOMEBODY WAS TOLD. Whatever becomes of the other answers naming this
		// session, the id is out and the session is theirs.
		hs.delivered = true
		s.mu.Unlock()
		return
	}
	if hs.delivered || hs.withdrawn || hs.answers > 0 {
		// Somebody holds it, this decision is already taken, or another answer
		// naming it is still to be written and may yet be read.
		s.mu.Unlock()
		return
	}
	hs.withdrawn = true
	var claim *keyClaim
	if hs.key != "" {
		if held, ok := s.keys[hs.key]; ok && held.session == hs.id.Session {
			held.closing = true
			claim = held
		}
	}
	s.mu.Unlock()
	s.log.Info("helper: every answer naming a session reached nobody; ending it",
		"session", hs.id.Session)
	s.lifecycle.fireDrained(s.removeSession(hs, "spawn-abandoned"))
	if claim != nil {
		// THE KEY IS FREE ONLY NOW: removeSession has stopped the process.
		close(claim.closed)
	}
}

// keyClaim is one live idempotency claim (L7). It is a pointer held by the
// spawn that took it, so a claim that has been replaced in the map — released
// and re-taken by a later spawn — can never be resolved or released by the
// first one: identity is the check, never the key string.
type keyClaim struct {
	// key is empty for a caller that minted none. A claim with no key is a
	// claim on nothing: it is never in the map, and resolving or releasing it
	// does nothing, which is what keeps the keyless path free of branches.
	key string
	// done closes when the spawn holding this claim finished, either way. A
	// repeat that arrives mid-flight waits on it rather than forking.
	done chan struct{}
	// session is the row this claim resolved onto, set under s.mu exactly
	// once. Empty means the claim is still in flight.
	session string
	// closing is true once the spawn that owns this claim has decided to end
	// the session it names, and closed is closed when that session's process is
	// GONE. A retry that finds closing set waits for closed instead of forking
	// (nocx-ouru5.1.9): the key must not be free while the shell it named is
	// still running, or one key would briefly have two live shells.
	closing bool
	closed  chan struct{}
}

// claimKey takes the caller's idempotency claim, or answers with the session
// that already holds it.
//
// THE INTERVAL, BOTH ENDS NAMED: a key names its session from BEFORE the fork
// — the claim is registered here, under the same mutex the inventory is
// guarded by, and the spawner is not called until it is held — until the row
// it named LEAVES THE INVENTORY, which is closeSession or Close and nothing
// else. Between those two moments exactly one session in this generation
// answers to that key, and a spawn repeated with it returns that session's
// entry rather than forking a second shell. A spawn that fails releases its
// claim at the failure, so the key is reusable immediately and a pane is never
// wedged by an attempt that produced nothing.
//
// The end is the ROW and not the process, deliberately: a session whose shell
// has exited keeps its row and its exit status until somebody closes it (D5
// makes that row the answer reconciliation reads), so the key must go on
// naming it. Forking a fresh shell over a row whose exit status nobody has
// read yet would be the coordinator losing the thing it came back for.
//
// Three answers: a claim to hold (existing nil), an existing session to return
// (existing non-nil), or the caller's context ending while another spawn holds
// the same key.
func (s *Service) claimKey(ctx context.Context, key string) (claim *keyClaim, existing *hostSession, err error) {
	if key == "" {
		// No claim was minted, so there is nothing to hold and nothing to
		// promise: two keyless spawns are two sessions, as they always were.
		return &keyClaim{done: make(chan struct{}), closed: make(chan struct{})}, nil, nil
	}
	for {
		s.mu.Lock()
		held, ok := s.keys[key]
		if !ok {
			c := &keyClaim{key: key, done: make(chan struct{}), closed: make(chan struct{})}
			s.keys[key] = c
			s.mu.Unlock()
			return c, nil, nil
		}
		if held.session != "" {
			// Resolved. The invariant that both maps are written under this
			// one mutex is what makes the lookup total rather than hopeful.
			hs, live := s.sessions[held.session]
			// A HAND-OVER IS AN ANSWER STILL TO BE WRITTEN, not a delivery
			// (nocx-ouru5.1.9). The retry is about to be given the id, but until
			// its own answer is on the wire somebody has still not been told —
			// so the session owes one more answer, and it is the set of them
			// that decides whether the session may end.
			if live && !hs.withdrawn && !held.closing {
				hs.answers++
				s.mu.Unlock()
				return nil, hs, nil
			}
			if held.closing {
				// THE SHELL IS STILL GOING, so the key is not free yet. Waiting
				// here — outside the lock — is what keeps one key from having
				// two live shells: the retry forks only once the process this
				// claim named has ended (nocx-ouru5.1.9).
				closed := held.closed
				s.mu.Unlock()
				select {
				case <-closed:
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				}
				continue
			}
			// A CLAIM THAT NAMES A SESSION NOBODY MAY HAVE IS A CLAIM ON
			// NOTHING: the row is gone, or the spawn that made it has decided to
			// end it because its own answer reached nobody. Answering with it
			// would hand a caller a shell that is about to die, so the claim is
			// released and the caller forks its own — which is also what the
			// arm below does for a claim pointing at no row at all.
			if s.keys[key] == held {
				delete(s.keys, key)
			}
			s.mu.Unlock()
			continue
		}
		// In flight. Waiting is what makes the claim precede the fork for a
		// CONCURRENT repeat too — the case the whole mechanism exists for,
		// since a coordinator's retry can race its own first attempt over a
		// second connection.
		s.mu.Unlock()
		select {
		case <-held.done:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

// resolveKeyLocked binds a held claim to the row that was just registered. The
// caller holds s.mu.
func (s *Service) resolveKeyLocked(c *keyClaim, session string) {
	if c.key != "" {
		c.session = session
	}
	close(c.done)
}

// releaseKey gives a claim back after a spawn that produced no row. It is
// idempotent by construction — the deferred release runs only when the spawn
// did not resolve — and it removes the map entry only if this claim is still
// the one in it.
func (s *Service) releaseKey(c *keyClaim) {
	if c.key != "" {
		s.mu.Lock()
		if s.keys[c.key] == c {
			delete(s.keys, c.key)
		}
		s.mu.Unlock()
	}
	close(c.done)
}

// closeSession ends the PTY first, then removes its inventory row and releases
// the reserved window budget. The row is present until this operation starts
// and absent after it returns; a disconnect alone never reaches this path.
//
// It is also the closing end of the idempotency interval: the claim goes with
// the row, in the same critical section, so the next spawn carrying that key
// forks a new session instead of being handed one that no longer exists.
//
// It reports whether this close ended the daemon's last session, and does not
// drain: that waits for the answer to be written (ResponseWritten).
func (s *Service) closeSession(p proto.CloseSessionParams) (bool, error) {
	hs, err := s.find(p.Session)
	if err != nil {
		return false, err
	}
	drained := s.removeSession(hs, "close-session")
	return drained, hs.owner.terminationError()
}

// closeClaimedSession settles the spawn a durable claim recorded, by the key
// that claim was written under (nocx-oalo1.8.7, design §5.2). It answers one of
// proto's three outcomes and, for `closed`, whether ending that session ended
// the daemon's last one.
//
// THE INTERVAL THIS MUST NOT ANSWER INSIDE: from the moment a spawn with this
// key starts until the row it names has LEFT THE INVENTORY, `absent` is a lie —
// a shell may be about to exist, or may exist and still be running. So the
// answer waits, twice, on the states claimKey already keeps: `done` while the
// spawn is in flight (it closes when the claim resolves or is released), and
// `closed` while some other closer is ending the row the key named (it closes
// only once the process is gone). Neither wait holds s.mu, and the caller's own
// context is the only bound — a coordinator's restart pass supplies one, and a
// context that ends here is answered `unknown`, never `absent`.
//
// THE CLOSE ITSELF IS THE ORDINARY ONE. closeSession is called with the row's
// own id, so the key's closing end is the same critical section that deletes
// the row and releases the claim (removeSession) — one closer, not a second
// implementation that could drift from it. Nothing is spawned, and a key this
// generation does not hold is never closed "by guess": another generation's
// session is somebody else's, and the generation check below refuses to look.
func (s *Service) closeClaimedSession(ctx context.Context, p proto.CloseClaimedSessionParams) (proto.ClaimOutcome, bool, error) {
	if p.Key == "" {
		// No key can ever be in the table: a spawn that minted none holds a
		// claim on nothing (claimKey's own arm), so there is no request this
		// could be racing.
		return proto.ClaimOutcomeAbsent, false, nil
	}
	if p.Generation != s.generation {
		// ONE PROCESS'S KEY TABLE. A key asked about in another generation
		// names nothing here, and "nothing here" is not evidence the request
		// is over — an older or newer daemon may still be holding it. Only
		// the generation the claim was written to may answer `absent`, which
		// is the whole reason the params carry a generation at all.
		return proto.ClaimOutcomeUnknown, false, nil
	}
	for {
		s.mu.Lock()
		claim, held := s.keys[p.Key]
		if !held {
			s.mu.Unlock()
			return proto.ClaimOutcomeAbsent, false, nil
		}
		switch {
		case claim.session == "":
			// IN FLIGHT. The retry that arrives mid-spawn must not be told
			// the key is free; it is told which state to wait on and waits
			// outside the lock.
			done := claim.done
			s.mu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return proto.ClaimOutcomeUnknown, false, nil
			}
			continue
		case claim.closing:
			// SOMEBODY IS ALREADY ENDING THE ROW THIS KEY NAMED (a spawn whose
			// answer reached nobody, noteSpawnAnswer). The key becomes free
			// only when the process is gone, which is what `closed` reports.
			closed := claim.closed
			s.mu.Unlock()
			select {
			case <-closed:
			case <-ctx.Done():
				return proto.ClaimOutcomeUnknown, false, nil
			}
			continue
		}
		hs, live := s.sessions[claim.session]
		if !live {
			// A CLAIM THAT NAMES NO ROW IS A CLAIM ON NOTHING — the same
			// judgement claimKey makes, repaired the same way, so neither
			// caller leaves the other a map entry it would have to tolerate.
			if s.keys[p.Key] == claim {
				delete(s.keys, p.Key)
			}
			s.mu.Unlock()
			continue
		}
		s.mu.Unlock()
		drained, err := s.closeSession(proto.CloseSessionParams{Session: hs.id})
		if err == nil {
			return proto.ClaimOutcomeClosed, drained, nil
		}
		if !errors.Is(err, ErrNoSuchSession) {
			// THE CLOSER FAILED ON A ROW THIS GENERATION STILL HOLDS: the
			// process would not be terminated, and removeSession deliberately
			// keeps the record. The request is not known to be over, so the
			// outcome is unknown and the error travels beside it for the log.
			return proto.ClaimOutcomeUnknown, false, err
		}
		// THE ROW LEFT THE INVENTORY BETWEEN THE READ AND THE CLOSE — another
		// closer (an explicit close, the TTL sweep, a budget eviction) won the
		// race. Whether the KEY is over is a different question: the same
		// critical section deletes both, so a key still present here belongs
		// either to the claim this call was about (the row is gone but the
		// invariant it relied on is not — never answer absent on a state
		// nobody can explain) or to a NEW request that took the key the moment
		// it was freed. Closing that would be closing somebody else's shell,
		// and answering absent would licence a delete of its row, so the one
		// honest answer is unknown.
		s.mu.Lock()
		_, still := s.keys[p.Key]
		s.mu.Unlock()
		if !still {
			return proto.ClaimOutcomeAbsent, false, nil
		}
		return proto.ClaimOutcomeUnknown, false, nil
	}
}

// removeSession is the one closer behind closeSession, the unclaimed-session
// expiry sweep and eviction under budget pressure (nocx-isjh4): three
// CALLERS of one closer, never three closers that could drift apart the way
// AGENTS.md warns a second implementation always does. It ends the PTY
// first, then removes the inventory row and releases the reserved window
// budget and key claim in the same critical section that removes it —
// exactly closeSession's own contract, restated here as the single
// implementation.
//
// reason names WHICH of the four callers reached this session — logged
// rather than left implicit, because the coordinator's own "session closed"
// line is deliberately the SAME phrase for its own two verbs (Reg.Close and
// Reg.EndSession, session.go's own comment), so this is the one place a
// helper-hosted session's actual end can be told apart from a mere
// coordinator detach at all (nocx-y6fh7 item D, round 3): "close-session"
// means a coordinator explicitly asked (a pane leaving the layout, a shell
// exit persisted, an explicit close, a failed open, a killed participant —
// every proto.OpCloseSession caller collapses to this one reason on this
// side of the wire, because the helper cannot see which of them asked);
// "unclaimed-ttl" and "budget-pressure" are this helper's own housekeeping,
// never a coordinator's doing; and "spawn-abandoned" is a spawn whose answer
// had nobody left to reach it — the caller withdrew, or its transport died,
// while the shell was being made, so the id minted here was never delivered
// and no later party could ever name the session (answerSpawn,
// nocx-ouru5.1.5).
//
// It returns whether the removal ended the daemon's last session; the caller
// fires the drain, because only the caller knows whether an answer is still
// owed to somebody first.
func (s *Service) removeSession(hs *hostSession, reason string) bool {
	hs.terminationMu.Lock()
	defer hs.terminationMu.Unlock()
	s.log.Info("helper: ending a host session", "session", hs.id.Session, "reason", reason)
	hs.mu.Lock()
	alreadyStopped := hs.stopped
	hs.mu.Unlock()
	if alreadyStopped && hs.owner.terminationError() != nil {
		hs.owner.retryTermination()
	}
	hs.stop()
	if err := hs.owner.terminationError(); err != nil {
		s.log.Warn("helper: session termination failed; retaining record", "session", hs.id.Session, "reason", reason, "err", err)
		return false
	}

	s.mu.Lock()
	removed := false
	endedLifetime := false
	if current, ok := s.sessions[hs.id.Session]; ok && current == hs {
		removed = true
		endedLifetime = hs.lifecycleCounted
		hs.lifecycleCounted = false
		delete(s.sessions, hs.id.Session)
		if hs.key != "" {
			if claim, held := s.keys[hs.key]; held && claim.session == hs.id.Session {
				delete(s.keys, hs.key)
			}
		}
		s.budget -= hs.launch.WindowBytes() + hs.lifecycleBudget + hs.rowBufferBytes
	}
	shouldDrain := removed && endedLifetime && s.lifecycle.markSessionEnded()
	s.mu.Unlock()
	return shouldDrain
}

// sessionIdleTTL resolves the spawn setting without overflowing a duration.
func sessionIdleTTL(days *int, fallback time.Duration) time.Duration {
	if days == nil {
		return fallback
	}
	if *days <= 0 {
		return 0
	}
	const day = 24 * time.Hour
	if uint64(*days) > uint64((1<<63-1)/day) {
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(*days) * day
}

// sweepExpired uses the same scheduled and lazy entry points for live and
// exited sessions. Only a real attachment protects a session (ADR-v7xk8mq8).
func (s *Service) sweepExpired() {
	now := s.now()
	s.mu.Lock()
	candidates := s.live()
	s.mu.Unlock()
	for _, hs := range candidates {
		hs.mu.Lock()
		due := len(hs.attachments) == 0 && hs.idleTTL > 0 && now.Sub(hs.unattachedAt) >= hs.idleTTL
		if due {
			hs.expiring = true
		}
		hs.mu.Unlock()
		if due {
			s.lifecycle.fireDrained(s.removeSession(hs, "unattached-ttl"))
		}
	}
}

// evictForBudget runs sweepExpired first — a session already past its TTL is
// freed before a live one is ever considered for by-pressure eviction — and
// then, only if reserved still would not fit the aggregate budget, closes
// exited, unattached sessions oldest-exit-first until it does or none are
// left eligible (nocx-isjh4, owner amendment 4). It never touches a live
// shell or an exited session a coordinator is attached to; the caller's own
// budget check after this returns is what actually refuses the spawn, so
// eviction that could not free enough still leaves the spawn's normal
// refusal in force.
func (s *Service) evictForBudget(reserved int64) {
	s.sweepExpired()

	s.mu.Lock()
	fits := s.budget+reserved <= s.limits.BudgetBytes
	candidates := s.live()
	s.mu.Unlock()
	if fits {
		return
	}

	type evictable struct {
		hs   *hostSession
		at   time.Time
		size int64
	}
	var pool []evictable
	for _, hs := range candidates {
		exited, at, attached := hs.exitInfo()
		if !exited || attached {
			continue
		}
		pool = append(pool, evictable{hs: hs, at: at, size: hs.launch.WindowBytes() + hs.lifecycleBudget + hs.rowBufferBytes})
	}
	sort.Slice(pool, func(i, j int) bool { return pool[i].at.Before(pool[j].at) })

	for _, c := range pool {
		s.mu.Lock()
		fits = s.budget+reserved <= s.limits.BudgetBytes
		s.mu.Unlock()
		if fits {
			return
		}
		s.lifecycle.fireDrained(s.removeSession(c.hs, "budget-pressure"))
	}
}

const maxSignal = 64

// signal sends a bounded POSIX signal to the process group recorded at spawn.
// The launch pgid is authoritative: looking up the current foreground group
// could signal an unrelated command after the session changed state.
func (s *Service) signal(p proto.SignalParams) error {
	if p.Signal <= 0 || p.Signal > maxSignal {
		return fmt.Errorf("%w: %d is outside 1..%d", ErrSignal, p.Signal, maxSignal)
	}
	hs, err := s.find(p.Session)
	if err != nil {
		return err
	}
	signaller, ok := hs.proc.(ProcessGroupSignaller)
	if !ok {
		return fmt.Errorf("%w: process groups are unavailable", ErrSignal)
	}
	// Zero means the session's own group, which is what every level-1 caller
	// asked for and what the launch record names. A caller that named a group
	// gets that group — see SignalParams.Pgid for why that is addressing and
	// not authority.
	// For a session whose process is on another machine, "the session's own
	// group" resolves to ZERO: this helper owns no group there, the launch
	// record carries none, and the process's own signaller reads zero as "the
	// session's own process" and sends the channel's signal request. A caller
	// that NAMED a group on such a session is refused by that signaller, by
	// name, rather than having its request pointed at a number from a
	// different kernel's namespace (ErrRemotePgid).
	pgid := p.Pgid
	if pgid <= 0 {
		pgid = hs.launch.LocalPgid()
	}
	if err := signaller.SignalProcessGroup(pgid, syscall.Signal(p.Signal)); err != nil {
		return fmt.Errorf("%w: %v", ErrSignal, err)
	}
	return nil
}

// clamp applies D8's floor and ceiling to what the coordinator asked for, and
// the result is REPORTED in the launch record: a caller whose request was
// clamped must be able to see that it was.
func (s *Service) clamp(want int64) int64 {
	if want <= 0 {
		want = s.limits.DefaultWindowBytes
	}
	if want < s.limits.MinWindowBytes {
		want = s.limits.MinWindowBytes
	}
	if want > s.limits.MaxWindowBytes {
		want = s.limits.MaxWindowBytes
	}
	return want
}

// stop answers session.stop: the daemon ends, unless it still holds a session.
//
// The refusal is checked in the same critical section that closes admission
// (lifecycle.requestStop), so a spawn admitted after this answer cannot exist —
// a session starting under a caller that is deleting the tree would be a
// session with no generation to run from.
func (s *Service) stop() (proto.StopResult, error) {
	s.sweepExpired()
	if !s.lifecycle.requestStop() {
		return proto.StopResult{}, ErrSessionsActive
	}
	return proto.StopResult{Stopping: true}, nil
}

// inventory is D10: the helper holds the PTYs, so it is the only thing that
// can answer. The workspace filter is D15's reservation on the read side and
// is empty in every level-1 call.
func (s *Service) inventory(p proto.SessionsParams) proto.SessionsResult {
	// Swept first (nocx-isjh4): a coordinator asking what this helper holds
	// must not be answered with a row that has already outlived its
	// unclaimed TTL, and a test advancing a fake clock and then reading the
	// inventory is asking exactly that question.
	s.sweepExpired()

	s.mu.Lock()
	live := s.live()
	s.mu.Unlock()

	// Never null: a decoder distinguishing "no sessions" from "no answer"
	// needs the empty inventory to arrive as an empty array.
	out := make([]proto.SessionEntry, 0, len(live))
	for _, hs := range live {
		if p.Workspace != "" && hs.workspace != p.Workspace {
			continue
		}
		out = append(out, hs.entry(s.inspector))
	}
	return proto.SessionsResult{Sessions: out}
}

// attach reads the connection out of the REQUEST rather than out of the
// service, because the service has several and only the request knows which
// one asked. Binding a subscriber's pump to "the current connection" was the
// defect the socket surfaced: with two coordinators connected, the second one
// to bind received the first one's bytes.
func (s *Service) attach(ctx context.Context, p proto.AttachParams) (proto.AttachResult, error) {
	hs, err := s.find(p.Session)
	if err != nil {
		return proto.AttachResult{}, err
	}
	sink, ok := host.ConnectionFrom(ctx).(Sink)
	if !ok || sink == nil {
		return proto.AttachResult{}, ErrNotAttached
	}
	s.mu.Lock()
	_, bound := s.sinks[sink]
	s.mu.Unlock()
	if !bound {
		return proto.AttachResult{}, ErrNotAttached
	}
	return hs.attach(p, sink, s.mintAttachment, s.log)
}

func (s *Service) detach(sink Sink, p proto.DetachParams) proto.DetachResult {
	s.mu.Lock()
	live := s.live()
	s.mu.Unlock()
	for _, hs := range live {
		if released, found := hs.detach(sink, p.Attachment); found {
			return proto.DetachResult{ReleasedWrite: released}
		}
	}
	// An attachment that is already gone is not an error: a detach racing a
	// dropped connection is the ordinary case, and the caller's intent — this
	// attachment is over — is satisfied either way.
	return proto.DetachResult{}
}

// find resolves a durable handle, generation included. A handle minted by
// ANOTHER generation names nothing here: two generations are resident at once
// and each mints its own ids, so serving a foreign handle by ignoring its
// qualification would eventually hand a caller somebody else's PTY.
func (s *Service) find(id proto.HostSessionID) (*hostSession, error) {
	if id.Generation != s.generation {
		return nil, fmt.Errorf("%w: %s is generation %q, this is %q", ErrNoSuchSession, id.Session, id.Generation, s.generation)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hs, ok := s.sessions[id.Session]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoSuchSession, id.Session)
	}
	return hs, nil
}

func (s *Service) mintAttachment() proto.AttachmentID {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attachSeq++
	return proto.AttachmentID(fmt.Sprintf("att-%d", s.attachSeq))
}

// notifyExit publishes the final process status to EVERY bound connection.
// Process exit is not the end of the helper's session record: the daemon keeps
// that record, and its lifecycle count, until removeSession closes the row
// after coordinator close-session or bounded unclaimed-session eviction. With
// nobody connected the status is not lost: it is in the entry, and the
// inventory is what a replacing coordinator asks first.
func (s *Service) notifyExit(e proto.SessionExit) {
	s.mu.Lock()
	sinks := make([]Sink, 0, len(s.sinks))
	for sink := range s.sinks {
		sinks = append(sinks, sink)
	}
	s.mu.Unlock()
	for _, sink := range sinks {
		if err := sink.SendNotification(proto.Notification{
			Service: proto.ServiceSession, Event: proto.EventSessionExit, Params: e,
		}); err != nil {
			s.log.Warn("exit notification not delivered", "session", e.Session.Session, "err", err)
		}
	}
}

// roundTripMillis states an answered probe's round trip in the unit the wire
// carries, and NEVER as the zero that means "nothing measured one".
//
// proto.SessionLiveness.RoundTripMS is whole milliseconds and reads zero as
// "unresponsive, or a first round with nothing yet to measure", and the
// coordinator's session.applyObservation keeps the PREVIOUS measurement when
// it reads zero — an unanswered probe says nothing about how fast the host
// answers, so a slow grade must outlive it. Both are right, and together they
// make a truncated measurement poisonous: a loopback probe answers in a few
// hundred microseconds, truncates to zero, and the 800 ms that once made the
// host slow stands for as long as the host answers quickly. The grade then
// never leaves slow (measured: e2e/ssh-reconnect.spec.ts:312 watched a link
// answer again for a minute and stay marked slow). An answer shorter than the
// wire's unit is reported as that unit rather than as no answer.
func roundTripMillis(d time.Duration) int64 {
	if ms := d.Milliseconds(); ms > 0 {
		return ms
	}
	return 1
}

// notifyLiveness tells every bound connection what an ssh session's own
// keepalive prober just learned about the far end (nocx-y6fh7 item 6). It is
// notifyExit's sibling and shares its whole argument: a coordinator watching
// this session must hear it whether or not another coordinator also is, and
// nothing here is durable state the way an exit's status is (the OLD grade
// is simply superseded by the next probe, and a coordinator that missed one
// round learns the current answer on the very next).
func (s *Service) notifyLiveness(id proto.HostSessionID, responsive bool, roundTrip time.Duration) {
	s.mu.Lock()
	sinks := make([]Sink, 0, len(s.sinks))
	for sink := range s.sinks {
		sinks = append(sinks, sink)
	}
	s.mu.Unlock()
	live := proto.SessionLiveness{Session: id, Responsive: responsive}
	if responsive && roundTrip > 0 {
		live.RoundTripMS = roundTripMillis(roundTrip)
	}
	for _, sink := range sinks {
		if err := sink.SendNotification(proto.Notification{
			Service: proto.ServiceSession, Event: proto.EventSessionLiveness, Params: live,
		}); err != nil {
			s.log.Warn("liveness notification not delivered", "session", id.Session, "err", err)
		}
	}
}

// SessionData routes one inbound data-plane frame to its session's PTY. It is
// host.DataPlane, and it is the only path by which a byte a person typed
// reaches the shell.
//
// Every refusal here is a DROP with a log line, never a torn-down connection:
// a coordinator holding a handle this generation no longer has is the ordinary
// case across a restart, not an attack, and the frame's own bytes are never
// interpreted on the way past (AD-6).
func (s *Service) SessionData(ctx context.Context, f proto.SessionFrame) {
	hex := proto.SessionHex(f.Session)
	s.mu.Lock()
	hs, ok := s.sessions[hex]
	s.mu.Unlock()
	if !ok {
		s.log.Warn("session data frame dropped: no such session", "session", hex, "bytes", len(f.Payload))
		return
	}
	sink, _ := host.ConnectionFrom(ctx).(Sink)
	if err := hs.write(sink, f); err != nil {
		s.log.Warn("session write refused", "session", hex, "subscriber", proto.SessionHex(f.Subscriber),
			"epoch", uint64(f.Epoch), "bytes", len(f.Payload), "err", err)
	}
}

// LifecycleData routes opaque lifecycle bytes to the shell-owned carrier.
func (s *Service) LifecycleData(ctx context.Context, f proto.SessionFrame) {
	hex := proto.SessionHex(f.Session)
	s.mu.Lock()
	hs, ok := s.sessions[hex]
	s.mu.Unlock()
	if !ok {
		s.log.Warn("lifecycle data frame dropped: no such session", "session", hex, "bytes", len(f.Payload))
		return
	}
	sink, _ := host.ConnectionFrom(ctx).(Sink)
	if err := hs.writeLifecycle(ctx, sink, f); err != nil {
		s.log.Warn("lifecycle write refused", "session", hex, "subscriber", proto.SessionHex(f.Subscriber),
			"bytes", len(f.Payload), "err", err)
	}
}

// completionWaitReport is how long a completion may wait on the session
// runtime before it is reported. An ordinary completion is a lock and a
// short decision (sub-millisecond); a second is a thousand times that, and
// reporting at that bound keeps a report out of every ordinary run while
// catching the hold this exists for long before its delivery budget.
const completionWaitReport = time.Second

// lifecycleComplete hands one already-authenticated completion to the session
// runtime that owns the pane (owner decision 2026-09-19). This side adds no
// gate: the coordinator's kernel has validated version, domain liveness,
// transport binding, epoch, capability and the sequence rule, and the
// runtime's own incarnation check is the only judging the fact receives
// here. What this op does is resolve WHICH runtime — the generation-qualified
// handle every other op addresses sessions by — decode the fence's fixed
// wire spelling, and deliver all three untouched. A session this generation
// does not hold is ErrNoSuchSession, the answer the coordinator's
// reconciliation already reads; a nonce that is not 64 lowercase hex
// characters never came from an accepted completion, so it is refused as
// malformed rather than zero-filled into a rendezvous nothing sighted.
func (s *Service) lifecycleComplete(ctx context.Context, p proto.LifecycleCompleteParams) (proto.LifecycleCompleteResult, error) {
	hs, err := s.find(p.Session)
	if err != nil {
		return proto.LifecycleCompleteResult{}, err
	}
	nonce, err := fenceNonceFromWire(p.Nonce)
	if err != nil {
		return proto.LifecycleCompleteResult{}, err
	}
	// THE WAIT IS THE SYMPTOM (nocx-xn63t.6.47). Completed takes the
	// runtime's lock for a single short decision, so a call that does not
	// return promptly is the lock's HOLDER being long — the ingest watchdog
	// on the owner's side names that holder from the other side
	// (ingestwatch.go). This half names the completion's own wait, so a
	// recurrence carries both numbers and the two are read together.
	started := time.Now()
	hs.runtime.Completed(sessionruntime.Incarnation{
		Session:    sessionruntime.SessionID(p.Incarnation.Session),
		Generation: sessionruntime.Generation(p.Incarnation.Generation),
	}, nonce, exitCodeFromWire(p.ExitCode))
	if waited := time.Since(started); waited >= completionWaitReport {
		// Through the REQUEST's context, so this line joins the exchange that
		// was waiting and is printed with the test's own trace_id
		// (nocx-xn63t.6.47).
		nocxlog.From(ctx).Warn("lifecycle-complete waited on the session runtime",
			"session", p.Session.Session,
			"waited_ms", waited.Milliseconds())
	}
	return proto.LifecycleCompleteResult{}, nil
}

// lifecycleEntered hands one already-authenticated environment entry to the
// session runtime that owns the pane (nocx-2v80t.3.21). Like
// lifecycleComplete this adds no gate: the coordinator's kernel has already
// accepted the confirmed environment change, and the runtime's own
// incarnation check is the only judging this side of the wire does. There is
// no fence to decode — the op carries none (OpLifecycleEntered's own doc) —
// so this is a shorter version of lifecycleComplete with nothing to decode
// but the session, the incarnation and the entry's identity. The identity is
// what makes the op idempotent (nocx-2v80t.3.28): the runtime seals one
// interval per entry, so a delivery the coordinator retried after an attempt
// that timed out but landed seals nothing a second time. An entry with no
// identity could not be told from its own retry, and is refused as malformed
// rather than sealed on trust.
//
// ctx is the request's own context, and it is HONOURED (nocx-2v80t.3.31):
// every request runs on a goroutine of its own, so the handler of an attempt
// the downlink timed out and cancelled can run after that attempt's retry
// landed, and after further entries — and must then change nothing. The
// runtime judges the context under the lock the seal takes.
func (s *Service) lifecycleEntered(ctx context.Context, p proto.LifecycleEnteredParams) (proto.LifecycleEnteredResult, error) {
	hs, err := s.find(p.Session)
	if err != nil {
		return proto.LifecycleEnteredResult{}, err
	}
	if p.Entry == "" {
		return proto.LifecycleEnteredResult{}, errBadEntry
	}
	if err := hs.runtime.SealEnvironmentEntry(ctx, sessionruntime.Incarnation{
		Session:    sessionruntime.SessionID(p.Incarnation.Session),
		Generation: sessionruntime.Generation(p.Incarnation.Generation),
	}, sessionruntime.EnvironmentEntryID(p.Entry)); err != nil {
		return proto.LifecycleEnteredResult{}, err
	}
	return proto.LifecycleEnteredResult{}, nil
}

// fenceNonceFromWire decodes the completion's fence: exactly 64 LOWERCASE
// hex characters, the same fixed-width spelling the launch's bearer values
// use. Anything else is errBadFence.
func fenceNonceFromWire(spelling string) (sessionruntime.FenceNonce, error) {
	var nonce sessionruntime.FenceNonce
	raw, err := hex.DecodeString(spelling)
	if err != nil || len(raw) != len(nonce) || spelling != strings.ToLower(spelling) {
		return nonce, errBadFence
	}
	copy(nonce[:], raw)
	return nonce, nil
}

// exitCodeFromWire unwraps the exit status. Null means the shell named none;
// the runtime consumes the completion's exit code as an int today, and a
// completion without one carries zero there — the value is never read back
// as a fact, so this is a spelling conversion and not a fabrication.
func exitCodeFromWire(exit *int) int {
	if exit == nil {
		return 0
	}
	return *exit
}

// resolvedCwd records where the shell actually started. An empty request is
// answered with the ANSWER rather than with the blank the caller sent, because
// a launch record repeating the request would be a record of the request.
func resolvedCwd(requested string, proc Process) string {
	if c, ok := proc.(interface{ Cwd() string }); ok {
		return c.Cwd()
	}
	return requested
}

// processGroup is the group the helper will signal. creack/pty starts the
// shell with Setsid, so the child leads its own group and pgid == pid by
// construction; the syscall is the cross-check and the construction is the
// authority, which is why a failure falls back rather than failing the spawn.
func processGroup(proc Process) int {
	if g, ok := proc.(interface{ ProcessGroup() int }); ok {
		return g.ProcessGroup()
	}
	return proc.Pid()
}

func randomID() ([16]byte, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return b, err
}

// adoptableLaunch is the guard on what may be handed back for adoption: the
// launch, but only for a session that actually got a lifecycle window.
//
// The two can differ. A spawn may carry a launch and still produce no
// channel — the spawner declines shell integration for a shell it does not
// support, and the process then satisfies no LifecycleProcess. Handing the
// launch back for such a session would let a replacing coordinator adopt a
// domain nothing will ever speak on, and the product would show a pane
// reporting itself integrated while no command in it ever produces a block:
// the exact silent degrade this op exists to end, reintroduced one layer up.
func adoptableLaunch(launch *proto.LifecycleLaunch, win *window) *proto.LifecycleLaunch {
	if launch == nil || win == nil {
		return nil
	}
	return launch
}

// errBadFence refuses a completion op whose nonce is not the kernel fence's
// fixed wire spelling — 64 lowercase hex characters, 32 bytes. This is wire
// decoding, not a gate: a fence the kernel accepted is exactly 32 bytes, so a
// value that does not decode never came from an accepted completion, and
// zero-filling it instead would hand the runtime a rendezvous nothing
// sighted.
var errBadFence = errors.New("session: the completion's nonce is not a 64-character hex fence")

// errBadEntry refuses an environment-entry op that names no entry
// (nocx-2v80t.3.28). The entry's identity is what keeps a retried delivery
// from sealing a second interval, so an op without one is malformed wire,
// not a boundary to seal on trust.
var errBadEntry = errors.New("session: the environment entry names no entry")

// closedSession is close-session's answer as this service returns it to the
// host. It marshals exactly as proto.CloseSessionResult — the unexported field
// never reaches the wire — and carries to ResponseWritten whether this close
// ended the daemon's last session.
type closedSession struct {
	proto.CloseSessionResult
	drains bool
}

// closedClaimedSession is close-claimed-session's answer as this service
// returns it to the host: the typed result plus the one fact the answer's
// WRITE decides. It is a second type rather than a shared one because the two
// results are different shapes and folding them would make the response
// observer switch on a union nothing declares.
type closedClaimedSession struct {
	proto.CloseClaimedSessionResult
	drains bool
}

// ResponseWritten drains the daemon once writing the answer to the close that
// ended its last session has been attempted (host.ResponseObserver). A failed
// write still must drain: admission is already closed, and keeping this daemon
// alive cannot deliver the lost answer.
//
// The drain stops the daemon, and stopping it closes every connection — the
// one carrying that answer included. Fired inside the handler, as it once
// was, it raced the host's write of the answer, and a caller closing its last
// pane waited for a reply that the closed socket had swallowed. Admission is
// already shut when the handler returns (markSessionEnded), so deferring the
// drain to here opens no window in which a spawn could be acknowledged.
func (s *Service) ResponseWritten(_ context.Context, op string, result any, delivery host.AnswerDelivery) {
	switch op {
	case proto.OpCloseSession:
		if closed, ok := result.(closedSession); ok {
			s.lifecycle.fireDrained(closed.drains)
		}
	case proto.OpCloseClaimedSession:
		// THE SAME DRAIN AS close-session'S: settling a claim may end the
		// last session this daemon holds exactly as an explicit close may, and
		// stopping the daemon before the answer is on the wire would swallow
		// the answer the caller is waiting for (closedSession's own comment).
		if closed, ok := result.(closedClaimedSession); ok {
			s.lifecycle.fireDrained(closed.drains)
		}
	case proto.OpStop:
		// THE SAME ORDER AS THE TWO CLOSES ABOVE, for the same reason: the
		// daemon's end closes every connection, the one carrying this answer
		// included, so a caller waiting for "stopping" must have it on the
		// wire before the daemon starts going away.
		if stopped, ok := result.(proto.StopResult); ok && stopped.Stopping {
			s.lifecycle.fireDrained(true)
		}
	case proto.OpSpawn, proto.OpSpawnSSH:
		// THE ANSWER CARRIED THIS SESSION'S ONLY NAME (nocx-ouru5.1.5). If its
		// caller had already withdrawn when the frame was written, the name
		// reached nobody and the session can never be closed by anybody else;
		// releaseUnheardSpawn ends it, unless a retry was handed it first.
		if !delivery.Withdrawn {
			return
		}
		if spawned, ok := result.(proto.SpawnResult); ok {
			s.noteSpawnAnswer(spawned.Entry.Session, delivery)
		}
	}
}
