// Package farhelper owns one fact per connection: whether the nocx helper on
// the far host is reachable, and if not, why and what a person can do about it.
//
// # Why it exists, and what it owns
//
// ADR-727g63tr decision 2: the availability of a far helper is a fact of the
// CONNECTION, not of a pane, a panel or an open. Git, Files and Ports all ask
// the same connection the same question, and a second owner of that question
// would answer it differently the first time a panel asked a moment late. So
// this package decides once per connection generation and decision revision,
// keeps the decision, and hands out a client; it publishes nothing itself.
//
// # What decides, and what it may reach
//
// The decision is mode, recorded consent, platform, install, dial and hello, in
// that order (design §5.10, lifecycle scenarios 2-7 and 10). The remote steps
// are interfaces this package declares — Probe, Install, Dial — and the
// composition root implements them over the local helper and the install
// machinery it already has. This package therefore imports no ssh client and
// no transport; the dependency test beside the tests refuses those edges, and
// only these packages are allowed: hostconn, helper/client, helper/proto,
// hostmode, consent, log and the release identity in version.
//
// # The two fences
//
// Every remote result is tagged with the connection GENERATION it was started
// under and with the DECISION REVISION (mode or consent) current at the time.
// Before any remote effect the inputs are read again, and before publishing a
// successful hello they are read again; a result tagged with an older pair is
// dropped. A transport generation is replaced on a new link; the revision moves
// when the host's mode or the machine's consent changes, which is what makes a
// mode change during an install cancel the work and discard its late answer.
//
// # What it deliberately does not do
//
// It never asks a person. The connect-time ask (ADR-0069, ADR-0105) is the open
// path's, and this package only reads the recorded answers. A connection with no
// recorded consent is absent(consent-pending). It never installs on a host whose
// mode is not helper, and never installs before a shell exists on the connection
// or while the transport grades itself slow (C9).
package farhelper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/version"
)

// State is the helper axis as a surface draws it. It is the backend's fold of
// the transport and this package's own state (ADR-727g63tr decision 2), never a
// value a renderer derives.
type State string

const (
	// StateStarting is a connection whose decision is still running.
	StateStarting State = "starting"
	// StateServing is a reachable far helper.
	StateServing State = "serving"
	// StateUnavailable is a decision that will not change without a person or
	// a new connection: a mode, an absent consent, a platform, a failed
	// install, a refused exec, a version mismatch, or a helper that was
	// serving and is gone.
	StateUnavailable State = "unavailable"
	// StatePaused is an axis whose transport is not connected. An absent one
	// stays unavailable through the pause: the decision did not change.
	StatePaused State = "paused"
)

// Reason is the closed set of reasons a surface may be told. It is the wire's
// vocabulary (ADR-727g63tr decision 2) and the one this package decides.
type Reason string

const (
	ReasonModeRaw             Reason = "mode-raw"
	ReasonModeScript          Reason = "mode-script"
	ReasonConsentPending      Reason = "consent-pending"
	ReasonConsentDenied       Reason = "consent-denied"
	ReasonUnsupportedPlatform Reason = "unsupported-platform"
	ReasonInstallFailed       Reason = "install-failed"
	ReasonExecForbidden       Reason = "exec-forbidden"
	ReasonVersionMismatch     Reason = "version-mismatch"
	ReasonHelperLost          Reason = "helper-lost"
	ReasonConnection          Reason = "connection"
)

// Action is the one thing a surface may offer. It never installs or accepts
// anything (ADR-0068): host settings opens the host record's mode, refresh
// redials a helper that is already installed.
type Action string

const (
	ActionNone         Action = "none"
	ActionHostSettings Action = "host-settings"
	ActionRefresh      Action = "refresh"
)

// Status is the published axis: {state, reason, action}. Reason is empty while
// serving or starting, and ActionNone is the value both carry.
type Status struct {
	State  State
	Reason Reason
	Action Action
}

// Unavailable is the typed refusal Acquire answers when the axis is not
// serving. A caller reaches it with errors.As, which is the whole reason it is
// a type rather than a formatted error: the refusal carries the reason and the
// action the surface would draw.
type Unavailable struct {
	Reason Reason
	Action Action
}

func (e *Unavailable) Error() string {
	if e.Action == "" || e.Action == ActionNone {
		return "far helper unavailable: " + string(e.Reason)
	}
	return fmt.Sprintf("far helper unavailable: %s (%s)", e.Reason, e.Action)
}

// ErrUnconfirmedRemoteEffect means a submitted install or dial could not be
// proven complete. The registry refuses uninstall rather than deleting files
// under an operation it cannot account for.
var ErrUnconfirmedRemoteEffect = errors.New("farhelper: remote operation completion could not be confirmed")

// The errors the remote seams answer with. They are this package's own because
// the composition root's probe and dial already have their own sentinels, and
// translating them at the adapter is one place rather than a classification
// this package would have to grow for each of them.
var (
	ErrUnsupportedPlatform = errors.New("farhelper: no helper is built for this platform")
	ErrExecForbidden       = errors.New("farhelper: the host refused the helper exec")
	ErrVersionMismatch     = errors.New("farhelper: the helper answered a different version")
)

// Platform is the far host's kernel and machine, in Go's vocabulary. It is
// declared here rather than imported from deploy so this package's import list
// stays the one the design names.
type Platform struct {
	GOOS   string
	GOARCH string
}

// Installed is a completed install of the far helper: the directory that names
// the machine's install and the content hash that names the build.
type Installed struct {
	Dir        string
	Generation string
	// Release describes this artifact, including when the host selected a
	// different artifact than the one supplied by this coordinator.
	Release version.BuildIdentity
}

// installMachine names the far host as a row shows it: `user@host`, or the
// bare host when the destination carries no account. It is a display name and
// the only thing about the destination a row carries — the install directory
// never goes on the wire.
func installMachine(d proto.SSHDestination) string {
	if d.User != "" && d.Host != "" {
		return d.User + "@" + d.Host
	}
	return d.Host
}

// newInstallOperationID mints the opaque identity of one attempt. Sixteen
// random bytes: never reused, so a late callback from an old attempt can never
// address a newer one's row. An empty answer is a host with no entropy, and
// the attempt then draws no row at all rather than a row nobody can name.
func newInstallOperationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

// Target is one resolved destination, plus the connection identity the work is
// fenced by. The destination is resolved by the coordinator before it reaches
// here: this package reads no ssh config and holds no credential.
type Target struct {
	ConnectionID       string
	Destination        proto.SSHDestination
	HostKeyFingerprint string
	Generation         uint64
}

// Connection is one observation of a connection, as this package needs it.
//
// It is the coordinator's own shape rather than the wire's, for the same reason
// hostconn.Facts is: a decision needs a state, a generation, a quality grade and
// a shell count together, and the wire's per-pane event does not carry all four
// (the `connections` op of stage A does, and the composition root adapts it).
//
// GENERATION IS THE TRANSPORT GENERATION, not the install hash. It is the fence
// a late result is dropped by; the install hash travels in Installed.
type Connection struct {
	// ID is the helper's connection id, derived from the resolved destination.
	ID string
	// Destination is the resolved destination the connection dials.
	Destination proto.SSHDestination
	// HostKeyFingerprint is the machine's host key, observed at dial time; it
	// keys the host's mode and the machine's consent.
	HostKeyFingerprint string
	// Generation is which of the transport's LINKS this observation is about,
	// as the helper reports it. A result tagged with an older generation is
	// dropped.
	Generation uint64
	// State is hostconn's own state name. Only Connected makes the axis able
	// to serve; every other state pauses it.
	State hostconn.Kind
	// Slow is the transport's quality grade. C9 forbids installing while it is
	// true.
	Slow bool
	// ShellReady means the server accepted a terminal shell or exec request
	// on this link and the channel is still open. C9 gates installation on
	// this fact and healthy quality. Finding and using an existing build
	// does not require a shell.
	ShellReady bool
	// Seq orders observations of one connection. Zero means the source has no
	// ordering to offer, and the observation is applied as the newest.
	Seq uint64
}

// Connections is the source of connection observations. The composition root
// supplies it: the local helper's `connections` answer is the table — a
// connection no pane rides included — and the same coordinator's
// connection-state stream keeps it current.
type Connections interface {
	// List answers the connections the local helper holds right now, panes or
	// no panes. A coordinator restart rebuilds its entries from this.
	List() []Connection
	// Watch reports every later observation. The current list is NOT replayed:
	// the registry subscribes before List. Callbacks run on a goroutine that
	// must not wait: only O(1) enqueue and context cancellation are permitted.
	Watch(fn func(Connection)) (stop func())
}

// Modes and Consents are the two stores a decision reads. Their Watch is called
// on every change, with no key: the registry re-reads the record it cares about
// and moves the decision revision only when that record changed.
type Modes interface {
	Lookup(fingerprint string) (hostmode.Mode, bool)
	// Watch callbacks must not wait; only O(1) enqueue and context cancellation.
	Watch(fn func()) (stop func())
}

type Consents interface {
	Lookup(fingerprint string) (consent.Answer, bool)
	// Watch callbacks must not wait; only O(1) enqueue and context cancellation.
	Watch(fn func()) (stop func())
}

// Prober asks the far host what it is. It is one bounded command and writes
// nothing.
type Prober interface {
	Probe(ctx context.Context, target Target) (Platform, error)
}

// InstallStage is what a background install is doing, in the two words the
// deploy package uses for it. It is declared here rather than imported from
// deploy for the reason Platform is (see the comment above it): this package's
// import list is the design's own row, and the composition root is where the
// two vocabularies meet.
type InstallStage string

const (
	// InstallStageCopying is the payload moving to the host. It is the first
	// measurable step, which is where a row begins.
	InstallStageCopying InstallStage = "copying"
	// InstallStageChecking is the verification read that proves what arrived
	// hashes to the install directory's name. It counts no bytes.
	InstallStageChecking InstallStage = "checking"
)

// InstallProgress is the install's own account of what it is doing, for the
// row a person is watching. It is called on the installing goroutine, never
// concurrently, and total is zero where the stage counts nothing (deploy's
// own Progress contract).
type InstallProgress func(stage InstallStage, written, total int64)

// Installer writes the helper artifact for the probed platform and answers
// where it landed and which build it is.
type Installer interface {
	// Find is read-only and is not gated by C9; only a required upload is gated.
	Find(ctx context.Context, target Target, platform Platform) (Installed, bool, error)
	// Install writes the artifact. progress reports the install's own steps to
	// the row this package owns; a nil progress is the ordinary case for a
	// caller with nothing to draw.
	Install(ctx context.Context, target Target, platform Platform, progress InstallProgress) (Installed, error)
}

// InstallRow is one background install as its observer is told it: the
// attempt's identity, the machine's display name, and what the install is
// doing. NOTHING ELSE travels — no install directory, no credential, no raw
// error — because a row is read out of the context that started the work and
// a path on the wire would outlive that context in a log or a screenshot.
type InstallRow struct {
	// OperationID names ONE attempt and is never reused.
	OperationID string
	// Revision is monotonic within the attempt; the first published event is 1.
	Revision uint64
	// Machine is the far host as a person names it (`user@host`, or the bare
	// host when no account is known).
	Machine string
	// Stage is what the install is doing.
	Stage InstallStage
	// Done and Total are the stage's counters; Total zero means the stage's
	// progress is not measurable.
	Done, Total int64
}

// InstallRowObserver is told one background install's row while it runs: the
// first measurable step, every later step worth redrawing, and the one moment
// the row must go. Started and Progress are called on the installing
// goroutine; Ended is called on the entry's own goroutine, which is why a
// cancelled attempt loses its row without waiting on a stuck remote write.
type InstallRowObserver interface {
	Started(row InstallRow)
	Progress(row InstallRow)
	Ended(operationID string)
}

// Dialer opens a lane to the installed helper and completes the hello. A
// returned client is owned by this package from that moment: it is closed when
// the axis leaves serving, when the connection ends, and on Close.
type Dialer interface {
	Dial(ctx context.Context, target Target, installed Installed) (*client.Client, error)
}

// SpawnResolver resolves the selected helper on the authenticated target.
type SpawnResolver interface {
	ResolveSpawn(ctx context.Context, target Target, candidate Installed) (Installed, error)
}

// Config is everything a Registry needs. Every remote seam must be present; a
// composition that has none answers exec-forbidden rather than panicking.
type Config struct {
	Connections Connections
	Modes       Modes
	Consents    Consents
	Probe       Prober
	Install     Installer
	Dial        Dialer
	Spawn       SpawnResolver
	// InstallRows, when present, is told the row of every background helper
	// install this registry starts. Nil draws nothing.
	InstallRows InstallRowObserver
	Clock       hostconn.Clock
	Log         log.Logger
}

// Registry is the per-connection table. Entries live for the connection's life:
// created when the connection is first reported, removed when it ends or fails,
// never on a pane's close.
type Registry struct {
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc

	retiring    sync.WaitGroup
	publishMu   sync.Mutex
	mu          sync.Mutex
	entries     map[string]*entry
	actors      map[*entry]struct{}
	closing     map[string]map[*entry]<-chan struct{}
	unconfirmed map[string]bool
	watchers    map[uint64]func(string, Status)
	nextWatch   uint64
	closed      bool

	stopConns    func()
	stopModes    func()
	stopConsents func()
}

// New builds the registry and starts deciding for the connections already
// present. It answers a working registry even with a nil source (a composition
// that feeds it later), and a nil remote seam makes every decision
// exec-forbidden rather than crashing a background goroutine.
func New(cfg Config) *Registry {
	if cfg.Clock == nil {
		cfg.Clock = hostconn.RealClock{}
	}
	if cfg.Log == nil {
		cfg.Log = log.NewSlogAdapter(nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Registry{
		cfg:      cfg,
		ctx:      ctx,
		cancel:   cancel,
		entries:  make(map[string]*entry),
		actors:   make(map[*entry]struct{}),
		closing:  make(map[string]map[*entry]<-chan struct{}),
		watchers: make(map[uint64]func(string, Status)),
	}
	// SUBSCRIBE BEFORE THE LIST, so an observation racing the initial read is
	// delivered rather than lost. A duplicate is harmless: the entry applies
	// the same facts twice.
	if cfg.Connections != nil {
		r.stopConns = cfg.Connections.Watch(r.observe)
		for _, c := range cfg.Connections.List() {
			r.observe(c)
		}
	}
	if cfg.Modes != nil {
		r.stopModes = cfg.Modes.Watch(r.storeChanged)
	}
	if cfg.Consents != nil {
		r.stopConsents = cfg.Consents.Watch(r.storeChanged)
	}
	return r
}

// Close retires every current decision and waits for its client to close,
// before the caller closes the local transport carrying the far lanes.
// It does not wait for remote steps that ignore cancellation: their late
// clients are closed when those steps return.
func (r *Registry) Close() {
	if r == nil {
		return
	}
	if r.stopConns != nil {
		r.stopConns()
	}
	if r.stopModes != nil {
		r.stopModes()
	}
	if r.stopConsents != nil {
		r.stopConsents()
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.retiring.Wait()
		return
	}
	r.closed = true
	entries := make([]*entry, 0, len(r.entries))
	for id, e := range r.entries {
		entries = append(entries, e)
		delete(r.entries, id)
	}
	r.mu.Unlock()
	r.cancel()
	for _, e := range entries {
		e.close()
	}
	r.retiring.Wait()
}

// Watch registers fn for every published axis change. It answers the function
// that ends the subscription; calling that twice is harmless. The callback is
// made outside the registry's lock and must not block: it is the party that
// draws the axis, not a step in deciding it.
func (r *Registry) Watch(fn func(connectionID string, status Status)) (stop func()) {
	if r == nil || fn == nil {
		return func() {}
	}
	r.mu.Lock()
	r.nextWatch++
	id := r.nextWatch
	r.watchers[id] = fn
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.watchers, id)
			r.mu.Unlock()
		})
	}
}

// Axis answers the current status of one connection, and whether this registry
// knows it.
func (r *Registry) Axis(connectionID string) (Status, bool) {
	e := r.entry(connectionID)
	if e == nil {
		return Status{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.statusLocked(), true
}

// Serving returns the current serving lease without waiting or starting work.
// The lease is revoked via its context when the axis leaves serving.
func (r *Registry) Serving(connectionID string) (*Lease, bool) {
	e := r.entry(connectionID)
	if e == nil {
		return nil, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.servingLocked()
}

func (e *entry) servingLocked() (*Lease, bool) {
	if e.ctx.Err() != nil || e.statusLocked().State != StateServing || e.client == nil || e.servingCtx == nil || e.installed == nil {
		return nil, false
	}
	if e.servingCtx.Err() != nil {
		return nil, false
	}
	select {
	case <-e.client.Done():
		return nil, false
	default:
	}
	installed := *e.installed
	return &Lease{
		client: e.client, Ctx: e.servingCtx, Installed: installed,
		HostKeyFingerprint: e.conn.HostKeyFingerprint, target: e.target(e.decisionState),
	}, true
}

// ResolveShell reads the actual owner for a new shell even when the actor's
// client is still connected to a superseded generation.
func (r *Registry) ResolveShell(ctx context.Context, lease *Lease) (Installed, error) {
	return r.resolveSpawn(ctx, lease.target, lease.Installed)
}

func (r *Registry) resolveSpawn(ctx context.Context, target Target, candidate Installed) (Installed, error) {
	if r.cfg.Spawn == nil {
		return candidate, nil
	}
	return r.cfg.Spawn.ResolveSpawn(ctx, target, candidate)
}

// Acquire answers a lease on the connection's far helper. It waits while the
// axis is starting, and otherwise answers the client with a context that ends
// when the axis leaves serving, or *Unavailable with the reason a surface would
// draw.
//
// It does not start anything: a caller never causes an install, an install is
// the background decision's. The caller's own context bounds the wait for a
// decision that is still starting.
func (r *Registry) Acquire(ctx context.Context, connectionID string) (*Lease, error) {
	return r.acquire(ctx, connectionID, "")
}

// AcquireShell waits for the authenticated host's helper before a pane can
// spawn. A waiting pane lets the connection's decision install on a healthy
// link before a terminal channel exists.
func (r *Registry) AcquireShell(ctx context.Context, connectionID, fingerprint string) (*Lease, error) {
	if fingerprint == "" {
		return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if lease, ready := r.Serving(connectionID); ready && lease.HostKeyFingerprint == fingerprint {
		return lease, nil
	}
	return r.acquire(ctx, connectionID, fingerprint)
}

func (r *Registry) acquire(ctx context.Context, connectionID, shellFingerprint string) (*Lease, error) {
	e := r.entry(connectionID)
	if e == nil {
		return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
	}
	var retryID uint64
	canRequestRetry := shellFingerprint != ""
	var inputsChecked <-chan struct{}
	if shellFingerprint != "" {
		e.mu.Lock()
		if e.shellWaiters == nil {
			e.shellWaiters = make(map[string]int)
		}
		e.shellWaiters[shellFingerprint]++
		// The user's consent may have changed while the actor still has a
		// refusal cached. Let the decision owner read the stores once more.
		if !e.closed && !e.frozen && e.phase == phaseAbsent && !outcomeAbsent(e.reason) {
			if e.shellInputs == nil {
				e.shellInputs = make(chan struct{})
			}
			inputsChecked = e.shellInputs
		}
		e.mu.Unlock()
		e.notify()
		defer func() {
			e.mu.Lock()
			e.shellWaiters[shellFingerprint]--
			if e.shellWaiters[shellFingerprint] == 0 {
				delete(e.shellWaiters, shellFingerprint)
			}
			e.mu.Unlock()
		}()
	}
	if inputsChecked != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ctx.Done():
			return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
		case <-inputsChecked:
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e.mu.Lock()
		if e.closed || e.ctx.Err() != nil {
			e.mu.Unlock()
			return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
		}
		if e.frozen && (shellFingerprint != "" || e.phase != phaseAbsent) {
			e.mu.Unlock()
			return nil, &Unavailable{Reason: ReasonHelperLost, Action: ActionNone}
		}
		openingShell := shellFingerprint != "" && e.conn.State == hostconn.Opening
		awaitingFingerprint := shellFingerprint != "" && e.conn.HostKeyFingerprint == ""
		if shellFingerprint != "" && !openingShell &&
			(!e.connectedLocked() || (!awaitingFingerprint && e.conn.HostKeyFingerprint != shellFingerprint)) {
			e.mu.Unlock()
			return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
		}
		if canRequestRetry && !openingShell && !awaitingFingerprint {
			// An open that arrived during authentication gets its one retry
			// once the authenticated connection is ready.
			canRequestRetry = false
			if e.shellCanRetryLocked() {
				retryID = e.workID
				e.shellRetry = retryID
				e.notify()
			}
		}
		awaitingRetry := retryID != 0 && retryID == e.workID && e.shellCanRetryLocked()
		if !openingShell && !awaitingFingerprint && !awaitingRetry {
			switch e.phase {
			case phaseServing:
				if lease, ready := e.servingLocked(); ready {
					e.mu.Unlock()
					if shellFingerprint != "" && lease.HostKeyFingerprint != shellFingerprint {
						return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
					}
					return lease, nil
				}
			case phaseAbsent, phaseBroken:
				status := e.statusLocked()
				e.mu.Unlock()
				return nil, &Unavailable{Reason: status.Reason, Action: status.Action}
			case phaseDeciding:
				if !e.connectedLocked() {
					e.mu.Unlock()
					return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
				}
			}
		}
		ready := e.ready
		e.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ctx.Done():
			return nil, &Unavailable{Reason: ReasonConnection, Action: ActionNone}
		case <-ready:
		}
	}
}

// Refresh redials the helper already installed on a connection that had one,
// and never installs. It is offered only for helper-lost; a call on an absent
// axis or on one with no install is a no-op, not an install.
func (r *Registry) Refresh(_ context.Context, connectionID string) error {
	e := r.entry(connectionID)
	if e == nil {
		return &Unavailable{Reason: ReasonConnection, Action: ActionNone}
	}
	e.refresh()
	return nil
}

func (r *Registry) entry(connectionID string) *entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entries[connectionID]
}

// observe applies one connection observation. An ended or failed connection
// removes the entry: its lifetime is the connection's, never a pane's.
func (r *Registry) observe(c Connection) {
	if c.ID == "" {
		return
	}
	if c.State == hostconn.Ended || c.State == hostconn.Failed {
		r.remove(c.ID)
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	e := r.entries[c.ID]
	if e == nil {
		e = newEntry(r, c)
		r.freezeEntryLocked(c.HostKeyFingerprint, e)
		r.actors[e] = struct{}{}
		r.entries[c.ID] = e
		r.retiring.Add(1)
		e.start()
		r.mu.Unlock()
		return
	}
	r.freezeEntryLocked(c.HostKeyFingerprint, e)
	e.apply(c)
	r.mu.Unlock()
}

func (r *Registry) remove(connectionID string) {
	r.mu.Lock()
	e := r.entries[connectionID]
	delete(r.entries, connectionID)
	if e != nil {
		e.close()
	}
	r.mu.Unlock()
}

// storeChanged re-reads the mode and consent for every entry. The stores report
// "something changed", not which record: each entry decides whether the change
// is about its own machine, and only that one moves its revision.
func (r *Registry) storeChanged() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		e.inputsChanged()
	}
}

// decide runs one step of an entry's decision. It is a method on the registry
// because this is the seam the stage's own check names — `deadcode -whylive
// '…/internal/farhelper.(*Registry).decide'` must answer a path from main — and
// because a step is the registry's work, not a value the entry owns.
func (r *Registry) decide(e *entry) {
	e.advance()
}

func (r *Registry) publishEntry(e *entry, status Status) {
	// Delivery is serialized separately from map access. A replacement's
	// frame follows an already-authorized old callback, never precedes it.
	// Callbacks may read Axis/Acquire; no registry/state lock is held here.
	r.publishMu.Lock()
	defer r.publishMu.Unlock()
	r.mu.Lock()
	current := r.entries[e.id] == e
	// A retired actor may publish its final status only while the identity
	// remains absent. A replacement owns all subsequent frames for that ID.
	if status.State == StateUnavailable && e.ctx.Err() == nil && r.entries[e.id] == nil {
		e.mu.Lock()
		current = e.closed
		e.mu.Unlock()
	}
	r.mu.Unlock()
	if current {
		r.publish(e.id, status)
	}
}

// endInstallRow removes one attempt's row, exactly once, if it was ever
// shown. It is called after the entry's own lock is released, because the
// observer is a party that enqueues a frame and a reducer must never wait on
// one.
func (r *Registry) endInstallRow(a *installAttempt) {
	if r == nil || a == nil {
		return
	}
	a.end(r.cfg.InstallRows)
}

func (r *Registry) publish(connectionID string, status Status) {
	r.mu.Lock()
	watchers := make([]func(string, Status), 0, len(r.watchers))
	for _, fn := range r.watchers {
		watchers = append(watchers, fn)
	}
	r.mu.Unlock()
	for _, fn := range watchers {
		fn(connectionID, status)
	}
}

// Lease is the far helper client and its serving lifetime. Ctx is cancelled the
// moment the axis leaves serving; the client is this registry's to close, so a
// holder must not close it.
type Lease struct {
	client             *client.Client
	Ctx                context.Context
	Installed          Installed
	HostKeyFingerprint string
	target             Target
}

// Client reads the registry-owned client. Only Acquire can supply it; a zero
// lease carries no authority to reach a far host. Holders must not close it.
func (l *Lease) Client() *client.Client {
	if l == nil {
		return nil
	}
	return l.client
}
