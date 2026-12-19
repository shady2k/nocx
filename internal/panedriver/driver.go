// Package panedriver is the coordinator's binding between a pane and the SSH
// connection it rides (design §5.1, §5.6; nocx-oalo1.5.3).
//
// # What it owns, and what it does not
//
// The HELPER owns a connection's state: it dials, it probes, it decides. The
// TRANSPORT owns the wire: it knows which renderer opened a pane and it refuses
// an epoch it has already moved past. This package owns the one fact neither of
// them can: WHICH connection a pane rides, and therefore what that pane is told
// when the connection says something.
//
// A pane is bound at open, before the shell exists (design §5.5), using the
// identity the helper answers for the resolved destination. Several panes may
// share one connection and one connection may serve several panes; an
// observation of the connection becomes one observation of each pane, each with
// its own epoch. A pane that is not bound to a connection has nothing to be
// told, and an observation of a connection no pane rides is recorded for the
// next pane that binds to it.
//
// # Why it imports nothing from the transport or the connection
//
// The design's §5.1.1 sets the direction: this package consumes the helper
// protocol's neutral event and produces a neutral snapshot, and the composition
// root adapts the snapshot to the transport's wire shape. Importing the wire
// would put the renderer's vocabulary inside the party that decides what is
// true, and importing internal/ssh would build the SSH client into tests that
// need to assert a mapping.
package panedriver

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/log"
)

// Transport is one state of a connection, in the neutral terms the wire's
// transport object uses. Only the fields the state makes true are set.
type Transport struct {
	State          string
	Reason         hostconn.PlainReason
	Stage          string
	Person         string
	Cause          string
	KnownHostsPath string
	KnownHostsLine int
	Attempt        int
	StateMs        int64
	LookAnsweredAt time.Time
	HasLook        bool
	PlainShells    int
	HasPlainShells bool
}

// Quality is the round-trip measurement and its grade.
type Quality struct {
	RoundTripMs int64
	Slow        bool
}

// Reconnect is the one action a person may take on this pane (design §5.6,
// §5.8). Its PRESENCE is the offer; EndsShells is how many shells would end if
// it is pressed, hops included (design §5.4).
//
// Reopens routes a pane-local action to RequestReopen. The driver can reopen
// a pane, promote its ready shell or restore its connection binding. Other
// offers claim the existing transport through the connection supervisor.
type Reconnect struct {
	EndsShells int
	Reopens    bool
}

// HelperState is the far helper axis as pane.connection carries it: the
// backend's fold of the transport and the far helper's own decision
// (ADR-727g63tr decision 2). The renderer draws this value and derives
// nothing, which is why it is a type here rather than a pair of booleans.
type HelperState string

const (
	HelperStarting    HelperState = "starting"
	HelperServing     HelperState = "serving"
	HelperUnavailable HelperState = "unavailable"
	HelperPaused      HelperState = "paused"
)

// The actions a surface may offer. None is the ordinary value; host-settings
// opens the host record's mode; refresh redials a helper that was serving and
// is gone, and never installs one.
const (
	HelperActionNone         = "none"
	HelperActionHostSettings = "host-settings"
	HelperActionRefresh      = "refresh"
)

// Helper is one reading of the axis. Reason is empty while starting or
// serving, and Action is always one of the three above.
type Helper struct {
	State  HelperState
	Reason string
	Action string
}

// HelperSource is the far helper axis this package reads. It is declared here,
// in this package's own neutral terms, because panedriver maps a pane to a
// connection and must not depend on the party that decides the axis
// (ADR-8; design §5.10: "panedriver reads the axis through an interface it
// declares"). The composition root adapts internal/farhelper to it.
//
// Axis answers the current reading of one connection, and Watch reports every
// later one. Refresh asks the owner to redial the helper already installed;
// it never installs, and the owner refuses it when no refresh is offered.
type HelperSource interface {
	Axis(connectionID string) (Helper, bool)
	Watch(fn func(connectionID string, helper Helper)) (stop func())
	Refresh(ctx context.Context, connectionID string) error
}

// normalizeHelper makes a reading expressible on the wire: an absent state is
// the starting axis, and an absent action is none.
func normalizeHelper(h Helper) Helper {
	if h.State == "" {
		h.State = HelperStarting
	}
	if h.Action == "" {
		h.Action = HelperActionNone
	}
	return h
}

// The refusals a press can meet, each a different sentence for the surface that
// sent it (the transport maps them to wire refusals).
var (
	// ErrUnknownPane is a reconnect for a pane this driver was never told about.
	ErrUnknownPane = errors.New("panedriver: no such pane")
	// ErrStaleEpoch is a press about a connection state that has moved on.
	ErrStaleEpoch = errors.New("panedriver: the connection epoch is stale")
	// ErrNoOffer means nothing on this pane can be pressed: a healthy
	// connection has no button, and a withdrawn one is not offered again by an
	// old frame.
	ErrNoOffer = errors.New("panedriver: no reconnect is offered for this pane")
	// ErrReconnecting is a second press while one reconnect is running.
	ErrReconnecting = errors.New("panedriver: a reconnect is already running for this pane")
	// ErrNoHelperRefresh means no refresh is offered on this observation: the
	// helper is not lost, or the axis is a decision no button changes.
	ErrNoHelperRefresh = errors.New("panedriver: no helper refresh is offered for this pane")
)

// Attempt is the open order's state (design §5.2): which way the pane's shell
// was shown, and what became of the candidate behind it. Before an order runs
// every member is `none`, which is the honest answer for a pane no order has
// reached.
type Attempt struct {
	Shown     string
	Candidate string
	Reason    string
}

// ShellFailure is the actionable refusal of a pane shell, not its connection.
//
// Sequence is the REFUSAL's own identity (nocx-oalo1.25). A pane keeps its last
// refusal on every observation until a replacement shell is adopted, so the
// same refusal is published many times under many epochs. A surface that asks
// the person something about it has to be able to tell that republication from
// a genuinely new refusal — the method question is raised once per answer, and
// a frame that names a new sequence is the only thing that may raise it again.
type ShellFailure struct {
	Code     int
	Message  string
	Data     any
	Sequence uint64
	// Retryable says this refusal is a WAIT (design §5.4, C16): nobody could
	// be asked whether the pane's shell is still there, so the driver keeps
	// trying on its own and the surface states a wait rather than asking a
	// person to press a button. False is an answer — a route that no longer
	// leads there, a helper that answered and does not hold the shell, one that
	// would not give it back — and nothing retries those.
	Retryable bool
}

// Snapshot is one pane's observation, ready to be carried to the renderer.
type Snapshot struct {
	ProfileMatchAmbiguous bool
	Generation            uint64
	ShellFailure          *ShellFailure
	PaneID                string
	ConnectionID          string
	ConnectionEpoch       uint64
	ConnectionSequence    uint64
	InstanceID            string
	SessionID             string
	Transport             Transport
	Quality               *Quality
	Attempt               Attempt
	// Reconnect is present exactly when the backend offers the person the
	// action on this observation.
	Reconnect *Reconnect
	// Helper is the connection's far helper axis. It is always expressible:
	// an axis nobody has decided yet is starting, never an absent member.
	Helper     Helper
	ObservedAt time.Time
}

// Driver maps connection observations to the panes bound to them.
type Driver struct {
	log log.Logger

	mu       sync.Mutex
	instance string
	publish  func(Snapshot)
	// panes is every pane this coordinator has bound, keyed by the renderer's
	// own id. Its size is bounded by what a person opened.
	panes map[string]*binding
	// conns is the newest observation of each connection any pane has been
	// bound to. Keeping it is what lets a pane binding AFTER the dial learn
	// the state the connection is already in — the ordinary case for a second
	// pane on a host that is already connected.
	conns map[connectionKey]*connection

	// helperAxisInstance owns the far-helper axis. Transport observations
	// are scoped independently to the instance named by each pane binding.
	helperAxisInstance string
	// action replaces shells after the connection supervisor restores transport.
	action         func(context.Context, string, uint64) error
	nextGeneration uint64
	// lifetimes names the BINDING EPISODE of each pane id this coordinator has
	// ever bound, and nextLifetime mints the next token. It is what a
	// re-adoption is fenced against (nocx-btsii): a generation alone cannot
	// answer "was this pane bound while I was working?", because a pane that
	// was bound and closed again is absent exactly as a pane nobody has ever
	// touched — the review's race, and the reason a late adoption of a shell
	// from a durable row must be refused even though the pane looks empty.
	//
	// AN ENTRY OUTLIVES ITS BINDING, deliberately. Forgetting one on Unbind
	// would restore exactly the ambiguity this map exists to remove; the cost
	// is one uint64 per pane id this process opened, and a coordinator restart
	// starts the map again.
	lifetimes    map[string]uint64
	nextLifetime uint64

	// helpers is the far helper axis, and helperStop ends the subscription it
	// installed. The axis belongs to the connection, so one source serves every
	// pane; the driver's only job is to carry its readings to the panes bound
	// to that connection.
	helpers    HelperSource
	helperStop func()
	// retryDelay is how long the automatic attempt loop waits before its next
	// try, given how many it has made. It is a field rather than a constant
	// because a test that must not sleep needs it to be zero, and because the
	// policy is the driver's own — no timer in a test may decide whether the
	// loop works.
	retryDelay func(attempt int) time.Duration
}

// connectionKey pairs the destination digest with the helper process that
// owns its transport and sequences. Pane-local bindings have no instance.
type connectionKey struct {
	instance     string
	connectionID string
}

// binding is one pane's side: which connection it rides, how many observations
// it has been given, and the session a shell ended up in when one was adopted.
type binding struct {
	paneID string
	connectionKey
	epoch      uint64
	sessionID  string
	generation uint64
	lost       bool
	replacing  bool
	// The transport keeps its reconnect guard until the callback returns,
	// even after it has adopted a new binding for the same shell.
	activeAction *shellAction
	shellFailure *ShellFailure
	// openingFailure is a pane-local channel refusal, not connection state: a
	// shared connection may still carry another pane's live shell.
	openingFailure bool
	// retry is the automatic attempt loop a RETRYABLE refusal starts: how
	// many attempts it has made, and the channel that ends it. Zero and nil
	// are the resting state.
	retry     int
	retryDone chan struct{}
	// failures counts what this binding has been told, which is how far
	// shellFailure.Sequence has got (nocx-oalo1.25).
	failures uint64
	// attempt is the pane's open order (design §5.2, nocx-oalo1.8.3): which
	// way the shell was shown and what became of the candidate. It is the
	// PANE's fact, not the connection's — several panes may ride one
	// connection and each has its own open order.
	attempt               Attempt
	profileMatchAmbiguous bool
	// orderCancel ends the open order racing for this pane. It is a CHILD of
	// ctx, so the order outlives the open that started it (a swap can arrive
	// later) while the pane leaving, a new open, or an open that failed after
	// its shell existed all end it. Nil is the resting state.
	orderCancel    context.CancelFunc
	switchToBlocks chan struct{}
	readopt        *readoptRecovery
	ctx            context.Context
	cancel         context.CancelFunc
}

// connection is the newest observation of one connection, with the panes
// currently bound to it.
type connection struct {
	seq       uint64
	transport Transport
	quality   *Quality
	observed  time.Time
	panes     map[string]struct{}
	helper    Helper
}

// New builds the driver over one backend instance.
func New(instanceID string, logger log.Logger) *Driver {
	if logger == nil {
		logger = log.NewSlogAdapter(nil)
	}
	d := &Driver{
		log:      logger,
		instance: instanceID,
		panes:    make(map[string]*binding),
		conns:    make(map[connectionKey]*connection),
	}
	return d
}

// SetAction installs the shell replacement callback. Its third argument is the
// expected binding generation, not an observation epoch. It runs once per held
// shell after a loss returns to connected. Its context ends when the pane
// closes; the open path must check it
// before registering the replacement shell. The supervisor owns retry policy.
func (d *Driver) SetAction(fn func(context.Context, string, uint64) error) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.action = fn
	d.mu.Unlock()
}

// ConnectionID answers which connection a live pane rides without exposing mutable binding state.
func (d *Driver) ConnectionID(paneID string) (string, bool) {
	key, ok := d.connectionOf(paneID, "", false)
	return key.connectionID, ok
}

// SessionConnectionID returns the far-helper route of the pane's adopted session.
// An older shell on a rebound pane cannot borrow its replacement's route.
func (d *Driver) SessionConnectionID(paneID, sessionID string) (string, bool) {
	if sessionID == "" {
		return "", false
	}
	key, ok := d.connectionOf(paneID, sessionID, true)
	return key.connectionID, ok
}

// HelperConnection returns the route and owner of a pane that can use the
// far-helper registry. Its unqualified connection IDs are local to its owner.
func (d *Driver) HelperConnection(paneID string) (id, instance string, ok bool) {
	key, ok := d.connectionOf(paneID, "", true)
	return key.connectionID, key.instance, ok
}

func (d *Driver) connectionOf(paneID, sessionID string, forHelper bool) (connectionKey, bool) {
	if d == nil || paneID == "" {
		return connectionKey{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.panes[paneID]
	if b == nil || b.connectionID == "" || (sessionID != "" && b.sessionID != sessionID) ||
		(forHelper && b.instance != d.helperAxisInstance) {
		return connectionKey{}, false
	}
	return b.connectionKey, true
}

// HelperInstance answers which helper owns the pane's current transport.
func (d *Driver) HelperInstance(paneID string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.panes[paneID]; b != nil {
		return b.instance
	}
	return ""
}

// Unbind forgets one pane and cancels its shell replacement lifetime.
func (d *Driver) Unbind(paneID string) {
	if d == nil || paneID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nextLifetimeLocked(paneID)
	if b := d.panes[paneID]; b != nil {
		b.stopReadoptRecovery()
		d.stopRetryLocked(b)
		if b.orderCancel != nil {
			b.orderCancel()
			b.orderCancel = nil
		}
		b.cancel()
		if c := d.conns[b.connectionKey]; c != nil {
			delete(c.panes, paneID)
		}
		delete(d.panes, paneID)
	}
}

// PaneClosed is the transport's seam name for Unbind: a pane left the layout,
// so its binding and replacement lifetime go with it.
func (d *Driver) PaneClosed(paneID string) { d.Unbind(paneID) }

// StartOrder runs one pane's open order (design §5.2, nocx-oalo1.8.3).
//
// The composition root supplies the carriage that opens the two channels; the
// driver supplies what only it knows — the pane's lifetime and the attempt
// state its snapshots carry. The attempt is published through the same
// snapshot path every other pane fact uses, so a surface reads one shape.
//
// THE ORDER'S LIFETIME IS THE BINDING'S, not ctx's. ctx bounds the race as the
// caller asked it (an open request cancelled mid-race opens nothing more), and
// the binding's lifetime outlives the request because a swap may arrive after
// the open answered — and Unbind cancels it, which is what closes the hidden
// candidate when the pane leaves.
//
// StartOrder is called AT SIGN-IN. That is design §5.2's rule stated as an
// order of acts rather than as a clock reading: the time a person spent
// answering a password prompt happened before this call, so no timer could have
// counted it. The pause begins at the first line of the order.
func (d *Driver) StartOrder(ctx context.Context, paneID string, carrier OrderCarrier, clock Clock, pause time.Duration) (Shown, error) {
	return d.startOrder(ctx, paneID, carrier, clock, pause, false)
}

// StartFixedOrder selects the pane's owner once. A candidate that misses
// readiness is cancelled before the order opens the ordinary SSH shell.
func (d *Driver) StartFixedOrder(ctx context.Context, paneID string, carrier OrderCarrier, clock Clock, pause time.Duration) (Shown, error) {
	return d.startOrder(ctx, paneID, carrier, clock, pause, true)
}

func (d *Driver) startOrder(ctx context.Context, paneID string, carrier OrderCarrier, clock Clock, pause time.Duration, fixed bool) (Shown, error) {
	if d == nil || carrier == nil {
		return Shown{}, ErrUnknownPane
	}
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil {
		d.mu.Unlock()
		return Shown{}, ErrUnknownPane
	}
	generation := b.generation
	// THE ORDER'S LIFETIME IS A CHILD OF THE BINDING'S: it outlives the open
	// request (a swap may arrive after the answer), and it ends when the pane
	// leaves (ctx) or when the open that started it failed (EndOrder).
	lifetime, cancel := context.WithCancel(b.ctx)
	order := NewOrder(carrier, clock, pause, lifetime, func(a Attempt) {
		d.attemptChanged(paneID, generation, a)
	})
	order.fixed = fixed
	b.orderCancel = cancel
	b.switchToBlocks = order.switchToBlocks
	d.mu.Unlock()

	order.SignIn()
	return order.Run(ctx)
}

// EndOrder ends the open order racing for a pane, if one is running.
//
// THE OPEN THAT STARTED IT IS NOT THE ORDER'S LIFETIME. The order keeps
// watching channel 1 after the first shell is shown, because the swap may come
// later and the pane outlives the request. But an open that failed AFTER its
// shell existed — a binding write that was refused, a coordinator refusing the
// session — must not leave that watcher alive to adopt a shell onto a pane
// nobody accepted, so the caller that owns the open's failure ends it here.
func (d *Driver) EndOrder(paneID string) {
	if d == nil || paneID == "" {
		return
	}
	d.mu.Lock()
	b := d.panes[paneID]
	var cancel context.CancelFunc
	if b != nil {
		cancel, b.orderCancel = b.orderCancel, nil
	}
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// EndOrderAt ends the open order THIS binding generation started, and only it.
//
// THE OPEN THAT FAILED IS NOT THE PANE'S IDENTITY. EndOrder cancels whatever
// order the pane holds now, which is wrong when a refused open and a newer open
// for the same pane overlap: the older caller would cancel the newer order and
// end a shell nobody had refused. The generation the open was bound under is the
// fact that tells the two apart, and zero means the open never reached a real
// binding, so it started no order at all.
func (d *Driver) EndOrderAt(paneID string, generation uint64) {
	if d == nil || paneID == "" || generation == 0 {
		return
	}
	d.mu.Lock()
	b := d.panes[paneID]
	var cancel context.CancelFunc
	if b != nil && b.generation == generation {
		cancel, b.orderCancel = b.orderCancel, nil
	}
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// attemptChanged records one open-order state on the pane and tells every pane
// bound to its connection — which is the one this state describes — on a frame
// of its own. An unchanged state is not republished: a state that did not move
// must not look like one that did.
func (d *Driver) attemptChanged(paneID string, generation uint64, attempt Attempt) {
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.generation != generation || b.attempt == attempt {
		d.mu.Unlock()
		return
	}
	b.attempt = attempt
	c := d.conns[b.connectionKey]
	if c == nil {
		d.mu.Unlock()
		return
	}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
}

// SetPublisher installs the one function snapshots leave through. It is a
// setter because the transport is built after the opener that opens panes, the
// same late-binding the other open-path seams use; until it is set, snapshots
// are produced and dropped, which is the truth for a backend nobody is attached
// to.
func (d *Driver) SetPublisher(fn func(Snapshot)) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.publish = fn
	d.mu.Unlock()
}

// SetHelperSource installs the far helper axis and subscribes to its changes.
// Every later reading of a connection this driver already knows reaches every
// pane bound to it, in the same frame the connection's transport uses, because
// the axis is a fact of the CONNECTION and not of a panel or a pane
// (ADR-727g63tr decision 2).
//
// A connection bound before the source was installed is reconciled here, so a
// pane never stays at the default starting axis once an owner can answer.
func (d *Driver) SetHelperSource(source HelperSource) {
	if d == nil {
		return
	}
	d.mu.Lock()
	stop := d.helperStop
	d.helperStop = nil
	d.helpers = source
	known := make([]string, 0, len(d.conns))
	if source != nil {
		for key := range d.conns {
			if key.instance == d.helperAxisInstance {
				known = append(known, key.connectionID)
			}
		}
	}
	d.mu.Unlock()
	if stop != nil {
		stop()
	}
	if source == nil {
		return
	}
	watch := source.Watch(d.helperChanged)
	d.mu.Lock()
	d.helperStop = watch
	d.mu.Unlock()
	for _, connectionID := range known {
		if helper, ok := source.Axis(connectionID); ok {
			d.helperChanged(connectionID, helper)
		}
	}
}

// helperChanged folds one axis reading into a connection this driver knows and
// republishes it to every pane bound there. A connection with no pane is left
// alone: a pane binding later asks the source directly, so there is nothing to
// remember for it.
func (d *Driver) helperChanged(connectionID string, helper Helper) {
	d.mu.Lock()
	c := d.conns[connectionKey{instance: d.helperAxisInstance, connectionID: connectionID}]
	if c == nil {
		d.mu.Unlock()
		return
	}
	helper = normalizeHelper(helper)
	if c.helper == helper {
		d.mu.Unlock()
		return
	}
	c.helper = helper
	snaps := make([]Snapshot, 0, len(c.panes))
	for paneID := range c.panes {
		if b := d.panes[paneID]; b != nil {
			snaps = append(snaps, d.snapshotLocked(paneID, b, c))
		}
	}
	d.mu.Unlock()
	for _, snap := range snaps {
		d.emit(snap)
	}
}

// RefreshHelper carries a person's refresh press to the connection's helper
// owner. The press is accepted only against the observation that offered it:
// the axis must still read unavailable(helper-lost, refresh), and the epoch
// must be the pane's newest. It never installs anything; the owner redials the
// helper it already has.
func (d *Driver) RefreshHelper(ctx context.Context, paneID string, epoch uint64) error {
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || ctx.Err() != nil || b.ctx.Err() != nil {
		d.mu.Unlock()
		return ErrUnknownPane
	}
	if b.epoch != epoch {
		d.mu.Unlock()
		return ErrStaleEpoch
	}
	c := d.conns[b.connectionKey]
	if c == nil || !helperOffersRefresh(c.helper) {
		d.mu.Unlock()
		return ErrNoHelperRefresh
	}
	connectionID := b.connectionID
	source := d.helpers
	d.mu.Unlock()
	if source == nil {
		return ErrNoHelperRefresh
	}
	return source.Refresh(ctx, connectionID)
}

// helperOffersRefresh is the one offer the refresh action may appear on
// (ADR-727g63tr decision 2): a helper that was serving and is gone. An absent
// decision (a mode, a refused consent, a failed install) carries no button.
func helperOffersRefresh(h Helper) bool {
	return h.State == HelperUnavailable && h.Reason == "helper-lost" && h.Action == HelperActionRefresh
}

// Bind records that a pane rides a connection, and answers the observation the
// pane is owed right now: the connection's current state if it has one, or the
// opening the pane was just bound for.
//
// Every bind clears the old session, including a reconnect to the same
// connection. The returned generation belongs to this open and must accompany
// adoption. It is unique across pane closes, so an older open cannot adopt into
// a newly created pane with the same id.
func (d *Driver) Bind(paneID, connectionID string) uint64 {
	return d.BindFrom("", paneID, connectionID)
}

// BindFrom binds a pane to the helper instance that owns its transport.
func (d *Driver) BindFrom(instance, paneID, connectionID string) uint64 {
	if d == nil || paneID == "" || connectionID == "" {
		return 0
	}
	d.mu.Lock()
	generation, snap := d.bindLocked(paneID, connectionKey{instance, connectionID}, "")
	d.mu.Unlock()
	d.emit(snap)
	return generation
}

// RebindReadopt is Bind for a shell this coordinator is taking BACK across a
// restart or a transport loss (nocx-btsii).
//
// IT IS THE SAME BIND WITH ONE QUESTION IN FRONT OF IT: is this pane still the
// one the capture named? A re-adoption is asynchronous — an inventory, an
// attach, a dial — and a new open can bind the pane while it runs. That open is
// somebody's live shell, so a late readopt that reached Bind unconditionally
// would move the pane, mint a newer generation and leave the open's own
// adoption describing a connection the pane no longer rides. Both checks are
// under the driver's lock with the write they guard.
//
// captured is the lifetime PaneLifetime answered before the readopt did any
// work. A pane that has been bound since — even one bound and closed again,
// which answers zero the way a pane nobody touched does — belongs to somebody
// else, and only a pane that already shows THIS session may be republished: the
// pane is already showing it, and republishing is how a repeated recovery keeps
// its identity instead of renumbering it.
func (d *Driver) RebindReadopt(instance, paneID, connectionID, sessionID string, captured uint64, requireFact bool) (uint64, error) {
	if d == nil || paneID == "" || connectionID == "" || sessionID == "" {
		return 0, ErrUnknownPane
	}
	d.mu.Lock()
	if d.lifetimes[paneID] != captured {
		d.mu.Unlock()
		return 0, ErrStaleEpoch
	}
	// A PANE AN OPEN HAS BOUND AND NOT YET ADOPTED A SHELL IS THE OPEN'S
	// (b.sessionID is empty): it is being opened right now, and a re-adoption
	// of a durable row would take the pane away from the shell that open is
	// about to show.
	if b := d.panes[paneID]; b != nil &&
		(b.sessionID != sessionID || (b.readopt != nil && b.readopt.shellEnded())) {
		d.mu.Unlock()
		return 0, ErrStaleEpoch
	}
	key := connectionKey{instance, connectionID}
	if requireFact {
		c := d.conns[key]
		if c == nil || c.seq == 0 || c.transport.State == proto.ConnectionOpening || releasedRest(c.transport) {
			d.mu.Unlock()
			return 0, ErrUnconfirmedTransport
		}
	}
	generation, snap := d.bindLocked(paneID, key, sessionID)
	d.mu.Unlock()
	d.emit(snap)
	return generation, nil
}

// PaneLifetime answers the token of the pane's current binding episode, or zero
// when this pane id has never been bound since this coordinator started.
//
// A RE-ADOPTION CAPTURES IT BEFORE IT DOES ANY WORK, and every write it makes
// answers for that token (RebindReadopt, AdoptPlainSession,
// MarkTransportUnverified). Zero is a real answer — "nothing has ever occupied
// this pane" — and it is why the token cannot be the generation: a pane that an
// open bound and then closed answers zero again, so a late result would look
// exactly like a cold start and would publish a shell nobody asked for.
func (d *Driver) PaneLifetime(paneID string) uint64 {
	if d == nil || paneID == "" {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lifetimes[paneID]
}

// nextLifetimeLocked mints the token of one binding episode and records it
// against the pane id, under the caller's lock. Every write that gives a pane a
// binding goes through it, so two episodes of one pane id never share a token.
func (d *Driver) nextLifetimeLocked(paneID string) uint64 {
	d.nextLifetime++
	if d.lifetimes == nil {
		d.lifetimes = make(map[string]uint64)
	}
	d.lifetimes[paneID] = d.nextLifetime
	return d.nextLifetime
}

// bindLocked is Bind's body, under the caller's lock: it answers the generation
// and the observation the caller must publish once it has let the lock go. A
// publisher takes this same mutex, so emitting from here would deadlock.
func (d *Driver) bindLocked(paneID string, key connectionKey, sessionID string) (uint64, Snapshot) {
	d.nextLifetimeLocked(paneID)
	b := d.panes[paneID]
	if b != nil && b.connectionKey != key {
		if old := d.conns[b.connectionKey]; old != nil {
			delete(old.panes, paneID)
			// A PROVISIONAL BINDING LEAVES NO EMPTY CONNECTION BEHIND. The
			// coordinator paints the pane's first frame before the helper has
			// named the connection, then binds the real one; an empty entry
			// kept by that first id would be a map that grows with every open.
			if len(old.panes) == 0 && b.instance == "" {
				delete(d.conns, b.connectionKey)
			}
		}
	}
	if b == nil {
		b = &binding{paneID: paneID}
		b.ctx, b.cancel = context.WithCancel(context.Background())
		d.panes[paneID] = b
	}
	b.stopReadoptRecovery()
	b.connectionKey = key
	// A NEW OPEN ENDS THE PREVIOUS ONE'S ORDER: two orders racing for one pane
	// would each try to show a shell, and the loser's is closed on every exit
	// from its own race.
	if b.orderCancel != nil {
		b.orderCancel()
		b.orderCancel = nil
	}
	d.nextGeneration++
	b.generation = d.nextGeneration
	b.sessionID = sessionID
	b.openingFailure = false
	// A NEW OPEN STARTS WITH NO ATTEMPT. The order this open runs publishes
	// its own state; last open's answer describes a shell that is gone.
	b.attempt = Attempt{Shown: ShownNone, Candidate: CandidateNone}
	b.profileMatchAmbiguous = false
	// This open owns the new shell; a previous attempt's loss must not
	// launch a second open when this attempt connects.
	b.lost = false
	if sessionID == "" {
		b.activeAction = nil
	}
	generation := b.generation
	c := d.conns[key]
	if c == nil {
		c = &connection{panes: make(map[string]struct{})}
		d.conns[key] = c
	}
	c.panes[paneID] = struct{}{}
	// THE AXIS IS READ AT THE BIND, because the source replays nothing and a
	// pane binding after the decision must learn what it already decided. An
	// unknown connection keeps the zero reading, which snapshotLocked renders
	// as starting.
	if key.instance != "" && key.instance != d.helperAxisInstance {
		c.helper = detachedFarHelper()
	} else if d.helpers != nil && key.instance == d.helperAxisInstance {
		if helper, ok := d.helpers.Axis(key.connectionID); ok {
			c.helper = normalizeHelper(helper)
		}
	}
	c.helper = normalizeHelper(c.helper)
	// THE FIRST OBSERVATION IS PUBLISHED HERE, BEFORE ANY NETWORK. A pane
	// bound for an open has begun at `resolve`, and the renderer is owed that
	// stage on the same frame the tab exists; waiting for the helper's own
	// first observation left the pane with no pane.connection at all for as
	// long as the probe took (measured ~1 s, and minutes on a struggling
	// host). The state is cached like any other observation, so a second pane
	// binding later still learns the truth the helper has since told. It is
	// not invented per observation: it is the opening THIS BIND is.
	if c.transport.State == "" {
		c.transport = Transport{State: proto.ConnectionOpening, Stage: "resolve"}
	}
	return generation, d.snapshotLocked(paneID, b, c)
}

// SelectPlain moves the current open to its own process connection. A new
// generation fences callbacks from the SSH supervisor and the prior order.
func (d *Driver) SelectPlain(paneID string, generation uint64, reason hostconn.PlainReason) bool {
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.generation != generation {
		d.mu.Unlock()
		return false
	}
	if reason == hostconn.PlainReasonUserRequested && !b.openingFailure {
		if current := d.conns[b.connectionKey]; current == nil || current.transport.State != proto.ConnectionFailed {
			d.mu.Unlock()
			return false
		}
	}
	c := d.rebindProcessLocked(b, plainConnectionID(generation),
		Transport{State: "plain", Reason: reason},
		Helper{State: HelperUnavailable, Reason: "plain-ssh", Action: HelperActionNone})
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
	return true
}

// AdoptPlainSession publishes the process fact of a pane whose shell is the
// person's own ssh, for a coordinator that re-adopted that shell across a
// restart (nocx-btsii).
//
// THE COLD START IS WHY IT EXISTS. An ordinary open runs an order that selects
// the plain route (SelectPlain), so the pane has a generation the selection is
// fenced against. A restart has no order: the session's process was forked by a
// coordinator that is gone, and the surviving shell is the whole of what is
// known. Without this call that pane's connection is never observed at all, and
// its head claims a dial forever over a process that is signed in and drawing.
//
// THE REASON IS OPTIONAL AND NEVER INVENTED. `plain` states why the system's ssh
// owns the pane, and a row written before that cause was recorded answers empty.
// Empty publishes `Plain SSH` and no cause: the daemon's launch record proves
// the process, not the why. A shell the pane is ALREADY showing is republished
// under the same canonical id; a different live shell on that pane is refused,
// and so is any adoption whose captured generation is no longer the pane's — a
// newer open took it while this attempt was in flight.
func (d *Driver) AdoptPlainSession(paneID, sessionID, instanceID string, reason hostconn.PlainReason, captured uint64) bool {
	if d == nil || paneID == "" || sessionID == "" {
		return false
	}
	d.mu.Lock()
	if d.lifetimes[paneID] != captured {
		d.mu.Unlock()
		return false
	}
	b := d.panes[paneID]
	if b != nil && b.sessionID != sessionID {
		// A pane an open has bound and not yet shown a shell is that open's,
		// and so is a pane showing a different shell.
		d.mu.Unlock()
		return false
	}
	if instanceID != "" && d.instance != "" && instanceID != d.instance {
		// ONE DRIVER IS ONE BACKEND INCARNATION (AD-7): an identity minted by
		// another one is not this pane's shell, whatever the pane looks like.
		d.mu.Unlock()
		return false
	}
	if b == nil {
		b = &binding{paneID: paneID}
		b.ctx, b.cancel = context.WithCancel(context.Background())
		d.panes[paneID] = b
	}
	c := d.rebindProcessLocked(b, canonicalPlainConnectionID(sessionID),
		Transport{State: "plain", Reason: reason},
		Helper{State: HelperUnavailable, Reason: "plain-ssh", Action: HelperActionNone})
	b.sessionID = sessionID
	if instanceID != "" && d.instance == "" {
		d.instance = instanceID
	}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
	return true
}

// MarkTransportUnverified publishes that this pane's shell is ALIVE and that
// this backend has no authoritative fact about what carries it (nocx-btsii).
//
// IT IS THE FACT THAT REPLACES A SPINNER. An ordinary SSH pane is re-adopted
// with its shell intact and its rebind refused — the destination no longer
// resolves, the helper will not name the connection — and publishing nothing
// leaves the head claiming a dial over a shell that is signed in and drawing.
// `unknown` says exactly what is known (a shell exists) and what is not (its
// transport), which is the truth a person can act on; `connected` would be an
// invented success and `ended` an invented loss.
//
// AN AUTHORITATIVE FACT WINS. If this pane already shows this session and the
// driver holds an observation of it that is not this one, nothing is published.
// A pane showing a DIFFERENT session is not this attempt's, and neither is a
// pane a newer open has bound (the captured lifetime).
func (d *Driver) MarkTransportUnverified(paneID, sessionID, instanceID string, captured uint64) bool {
	return d.markTransportUnverified(paneID, sessionID, instanceID, captured, nil)
}

func (d *Driver) markTransportUnverified(paneID, sessionID, instanceID string, captured uint64, recovery *readoptRecovery) bool {
	if d == nil || paneID == "" || sessionID == "" {
		return false
	}
	d.mu.Lock()
	if d.lifetimes[paneID] != captured {
		d.mu.Unlock()
		return false
	}
	if instanceID != "" && d.instance != "" && instanceID != d.instance {
		// ONE DRIVER IS ONE BACKEND INCARNATION (AD-7): an identity minted by
		// another one is not this pane's shell, whatever the pane looks like.
		d.mu.Unlock()
		return false
	}
	b := d.panes[paneID]
	if b != nil {
		if b.sessionID != sessionID {
			d.mu.Unlock()
			return false
		}
		if c := d.conns[b.connectionKey]; c != nil && c.transport.State != "" && c.transport.State != "unknown" {
			d.mu.Unlock()
			return false
		}
	} else {
		b = &binding{paneID: paneID}
		b.ctx, b.cancel = context.WithCancel(context.Background())
		d.panes[paneID] = b
	}
	c := d.rebindProcessLocked(b, unverifiedConnectionID(sessionID),
		Transport{State: "unknown"},
		Helper{State: HelperUnavailable, Reason: "transport-unverified", Action: HelperActionNone})
	b.sessionID = sessionID
	if instanceID != "" && d.instance == "" {
		d.instance = instanceID
	}
	if recovery != nil {
		b.readopt = recovery
		recovery.ctx, recovery.cancel = context.WithCancel(b.ctx)
		recovery.lifetime = d.lifetimes[paneID]
		d.startReadoptRecoveryLocked(b, c, true)
		return true
	}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
	return true
}

// rebindProcessLocked moves one pane onto the connection its own process is,
// and answers the connection it is now bound to.
//
// ONE BODY, THREE CALLERS — an open's selection, a restart's adoption, and the
// fact that a shell is alive while its transport is not confirmed — because
// those are the same change to one binding, and three copies would agree until
// the first of them moved. The caller owns the fence and the session's name:
// this only performs the rebind.
func (d *Driver) rebindProcessLocked(b *binding, connectionID string, transport Transport, helper Helper) *connection {
	d.nextLifetimeLocked(b.paneID)
	b.stopReadoptRecovery()
	if old := d.conns[b.connectionKey]; old != nil {
		delete(old.panes, b.paneID)
		if len(old.panes) == 0 && b.instance == "" {
			delete(d.conns, b.connectionKey)
		}
	}
	if b.orderCancel != nil {
		b.orderCancel()
		b.orderCancel = nil
	}
	d.stopRetryLocked(b)
	b.connectionKey = connectionKey{connectionID: connectionID}
	d.nextGeneration++
	b.generation = d.nextGeneration
	b.sessionID = ""
	b.lost = false
	b.activeAction = nil
	b.replacing = false
	b.openingFailure = false
	b.shellFailure = nil
	b.attempt = Attempt{Shown: ShownNone, Candidate: CandidateNone}
	b.profileMatchAmbiguous = false
	c := &connection{
		transport: transport,
		helper:    helper,
		panes:     map[string]struct{}{b.paneID: {}},
	}
	d.conns[b.connectionKey] = c
	return c
}

// plainConnectionID names a plain selection while it is still the OPEN's, and
// it exists for one interval: from SelectPlain to the adoption that names the
// shell. Every open has its own generation, so two panes selecting plain at the
// same moment never share it. The canonical id is the process's own, and
// adoption is what makes it stand.
func plainConnectionID(replaced uint64) string {
	return fmt.Sprintf("plain:%d", replaced)
}

// canonicalPlainConnectionID names one system ssh PROCESS: the session the
// daemon forked it as and nothing else (nocx-btsii).
//
// IT IS THE SESSION ID AND NOT THE GENERATION, because two restored plain tabs
// are two processes: a generation-based id handed both of them `plain:0`, the
// second overwrote the first's entry — reason, helper axis, pane list — and a
// later bind of the second deleted a connection the first still rode. It is also
// what survives a takeover: a re-adoption of the same shell keeps the same id, so
// the panels and the renderer that already know it are not renumbered under a
// republished fact.
func canonicalPlainConnectionID(sessionID string) string {
	return "plain:" + sessionID
}

// unverifiedConnectionID names a live shell whose transport this backend cannot
// confirm. It is never pooled: nothing may ride a connection nobody described.
func unverifiedConnectionID(sessionID string) string {
	return "unverified:" + sessionID
}

// NoteAmbiguousProfileMatch records a notice on the generation that resolved it.
func (d *Driver) NoteAmbiguousProfileMatch(paneID string, generation uint64) {
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.generation != generation || b.profileMatchAmbiguous {
		d.mu.Unlock()
		return
	}
	b.profileMatchAmbiguous = true
	snap := d.snapshotLocked(paneID, b, d.conns[b.connectionKey])
	d.mu.Unlock()
	d.emit(snap)
}

// PlainBinding names the result of SelectPlain while that selection still owns the pane.
func (d *Driver) PlainBinding(paneID string, replaced uint64) (string, uint64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := plainConnectionID(replaced)
	if b := d.panes[paneID]; b != nil && b.connectionID == id {
		return id, b.generation, true
	}
	return "", 0, false
}

// CauseNoChannel is the transport cause design §5.2 names for the one open that
// reached a signed-in connection and got no session channel at all: channel 1
// was closed and the plain shell in its place was refused too. There is no
// shell, which is why the way out is the pane's own open and not a reconnect.
const CauseNoChannel = "no-channel"

// FailOpening settles the opening an open published. If the opener fails before
// the real Bind — a helper that will not answer, a destination that does not
// resolve, a connection the helper will not name — the pane is left with the
// opening forever unless somebody closes it here.
//
// A REAL BINDING IS SETTLED ONLY BY ONE VERDICT (review item 6 of PR #900). A
// host that refused both session channels answers AFTER the opener has named the
// connection, so that refusal is about the real binding and nobody else owns it:
// the supervisor never observed a connection, and the pane would otherwise count
// "Connecting" with no button. Every other failure on a real binding still
// belongs to the connection's supervisor, which is why only the no-channel
// verdict crosses this line.
//
// THE CAUSE IS READ HERE, because this is the owner of the state a pane reads.
// A `NoChannelError` is not a lost link: the far side answered, refused both
// channels, and there is no shell to claim — design §5.2 names that
// `failed(no-channel)` and gives the person one action, their pane's own open
// again. Everything else stays ended/lost-link, which is the honest shape of an
// open that never reached a connection.
func (d *Driver) FailOpening(paneID string, generation uint64, cause error) {
	if d == nil || paneID == "" {
		return
	}
	refused := refusedEveryChannel(cause)
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.generation != generation {
		d.mu.Unlock()
		return
	}
	c := d.conns[b.connectionKey]
	if c == nil || (b.connectionID != "pending:"+paneID && c.transport.State != "plain" && !refused) {
		// A real connection already owns its own failure.
		d.mu.Unlock()
		return
	}
	// The open has finished. A reconnect offered by its failure can start again.
	b.replacing = false
	if c.transport.State == "plain" {
		c.transport = Transport{State: proto.ConnectionEnded, Cause: "released"}
		c.helper.Reason = "connection"
		snap := d.snapshotLocked(paneID, b, c)
		d.mu.Unlock()
		d.emit(snap)
		return
	}
	if refused {
		b.openingFailure = true
	} else {
		c.transport = Transport{State: proto.ConnectionEnded, Cause: "lost-link"}
	}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
}

// refusedEveryChannel reports whether an open ended in the state design §5.2
// names failed(no-channel): the far side granted no session channel, which is
// the order's own verdict and never a guess made from an error's prose.
func refusedEveryChannel(cause error) bool {
	var noChannel *NoChannelError
	return errors.As(cause, &noChannel)
}

// CommitSwap moves the pane onto the shell a quiet swap proved, under ONE
// driver lock and one store transaction.
//
// THE STALE ANSWER IS THE REASON THIS EXISTS. AdoptSession rejects a stale
// binding SILENTLY, which is right for an open whose shell nobody is waiting
// for and wrong for a swap that has to decide whether to move the store too:
// here the caller must know whether the pane still shows fromSession before it
// writes anything. The check and the memory change happen under one lock, and
// the store callback runs between them so a refused transaction leaves the
// driver exactly as it was.
//
// THE SNAPSHOT IS RETURNED, NOT EMITTED. The caller holds the transport's pane
// fence and the publisher takes it again; emitting here would take one mutex
// under another, so the caller emits after it has released its own.
func (d *Driver) CommitSwap(paneID, connectionID string, generation uint64,
	fromSession, toSession, instanceID string, store func() error,
) (func(), bool, error) {
	if d == nil || paneID == "" || connectionID == "" || fromSession == "" || toSession == "" || fromSession == toSession {
		return nil, false, nil
	}
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.connectionID != connectionID || b.generation != generation || b.sessionID != fromSession {
		d.mu.Unlock()
		return nil, false, nil
	}
	if store != nil {
		if err := store(); err != nil {
			d.mu.Unlock()
			return nil, false, err
		}
	}
	b.sessionID = toSession
	if instanceID != "" && d.instance == "" {
		d.instance = instanceID
	}
	b.openingFailure = false
	b.shellFailure = nil
	b.lost = false
	b.replacing = false
	d.stopRetryLocked(b)
	c := d.conns[b.connectionKey]
	if c == nil || c.transport.State == "" {
		d.mu.Unlock()
		return func() {}, true, nil
	}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	return func() { d.emit(snap) }, true, nil
}

// CurrentSession answers which session this pane is showing, and whether the
// binding the caller holds is still the current one. It is the read side of
// AdoptSession's fence, for a caller that must decide BEFORE it writes to the
// store: an open order's quiet swap may only take the pane from the session
// that is on it, and only while the open that started it still owns the
// binding. An empty session with true is a pane bound and not shown yet — the
// first shell's case.
func (d *Driver) CurrentSession(paneID, connectionID string, generation uint64) (string, bool) {
	if d == nil || paneID == "" {
		return "", false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.panes[paneID]
	if b == nil || b.connectionID != connectionID || b.generation != generation {
		return "", false
	}
	return b.sessionID, true
}

// AdoptSession records a shell only if its open still owns the binding.
// Connection identity alone is insufficient: overlapping opens and reconnects
// can use the same connection id and complete in reverse order.
func (d *Driver) AdoptSession(paneID, connectionID, sessionID, instanceID string, generation uint64) {
	if d == nil || paneID == "" || connectionID == "" || sessionID == "" {
		return
	}
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.connectionID != connectionID || b.generation != generation {
		// A pane that was never bound has no connection to name, and a pane
		// that has moved on is not the pane this shell belongs to.
		d.mu.Unlock()
		return
	}
	// RebindReadopt already named this shell and cleared the previous loss.
	// A loss observed since then still needs recovery when the link returns.
	// A fresh open, in contrast, owns the shell it just created.
	b.lost = b.lost && b.sessionID == sessionID
	b.sessionID = sessionID
	b.openingFailure = false
	b.shellFailure = nil
	b.replacing = false
	d.stopRetryLocked(b)
	c := d.conns[b.connectionKey]
	if c == nil {
		c = &connection{panes: map[string]struct{}{paneID: {}}}
		d.conns[b.connectionKey] = c
	}
	if instanceID != "" && d.instance == "" {
		d.instance = instanceID
	}
	if c.transport.State == "" {
		d.mu.Unlock()
		return
	}
	// A PLAIN CONNECTION TAKES ITS PROCESS'S NAME AT ADOPTION (nocx-btsii).
	// The open's provisional id answered "which selection is this" for the
	// interval before the shell existed; from here the pane's connection IS
	// the daemon's session, so the id is the one a takeover, a second tab and
	// a repeated recovery all agree about.
	if c.transport.State == "plain" {
		d.renameLocked(b, canonicalPlainConnectionID(sessionID))
	}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
}

// renameLocked moves one pane's binding to another id for the SAME connection,
// under the caller's lock. Nothing else about the binding moves: the
// observation, the panes riding it and the epoch counter belong to the
// connection, and only its name is the pane's to change.
func (d *Driver) renameLocked(b *binding, connectionID string) {
	if b.connectionID == connectionID {
		return
	}
	c := d.conns[b.connectionKey]
	delete(d.conns, b.connectionKey)
	b.connectionID = connectionID
	if c != nil {
		d.conns[b.connectionKey] = c
	}
}

// ShellFailed records the pane-local refusal without changing connection truth.
//
// A RETRYABLE REFUSAL IS A WAIT, NOT AN END (design §5.4, C16). The only thing
// that answered is "I could not ask", and the shell may be alive and accepting
// keystrokes; the pane is owed another attempt without a person watching it.
// The loop below is that attempt: it waits its own backoff, re-reads the
// binding, and launches the same action the reconnect would — while the pane
// lives, the connection is still connected, and the refusal is still a wait.
func (d *Driver) ShellFailed(ctx context.Context, paneID string, generation uint64, code int, message string, data any, retryable bool, retainedSessionID string) {
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.generation != generation || ctx.Err() != nil {
		d.mu.Unlock()
		return
	}
	c := d.conns[b.connectionKey]
	if c == nil {
		d.mu.Unlock()
		return
	}
	// A soft reconnect that still owns this shell must keep its identity.
	// RebindReadopt uses it to distinguish recovery from a new open.
	if b.sessionID != retainedSessionID {
		b.sessionID = ""
	}
	b.replacing = false
	// A NEW REFUSAL IS A NEW FACT, never a republication of the last one: the
	// sequence is what a surface uses to decide whether it already asked about
	// this, and two identical refusals must not share one.
	b.failures++
	b.shellFailure = &ShellFailure{Code: code, Message: message, Data: data, Sequence: b.failures, Retryable: retryable}
	if retryable {
		// A remote bridge can fail while its shared SSH connection stays up.
		b.lost = true
		// KEEP THE ATTEMPT COUNT across consecutive waits so the backoff
		// actually escalates (1 s, 2 s, 4 s, 8 s, 15 s); only stopping the
		// loop resets it.
		d.cancelRetryTimerLocked(b)
		d.armRetryLocked(b, c)
	} else {
		d.stopRetryLocked(b)
	}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
}

// detachedFarHelper describes a transport with no far-helper route in this
// coordinator. A retained SSH shell can still be connected on that transport.
func detachedFarHelper() Helper {
	return Helper{State: HelperUnavailable, Reason: "connection", Action: HelperActionNone}
}

// SetHelperAxisInstance names the installed helper that supplies the far
// helper axis. A previous owner keeps its SSH facts but loses that route.
func (d *Driver) SetHelperAxisInstance(instance string) {
	d.mu.Lock()
	previous := d.helperAxisInstance
	if previous == instance {
		d.mu.Unlock()
		return
	}
	d.helperAxisInstance = instance
	var snaps []Snapshot
	for key, c := range d.conns {
		if key.instance == previous && previous != "" {
			c.helper = detachedFarHelper()
			for paneID := range c.panes {
				snaps = append(snaps, d.snapshotLocked(paneID, d.panes[paneID], c))
			}
		}
	}
	d.mu.Unlock()
	for _, snap := range snaps {
		d.emit(snap)
	}
}

// ApplyFrom folds one connection observation into every pane bound to it.
//
// An observation that is not newer than the last applied for its connection is
// REFUSED: it describes an older moment, whatever order it arrived in, and
// applying it would move a pane's state backwards. That is the late-event rule
// design §5.6 states as "a late one is refused", at the connection's boundary
// rather than the pane's, because the sequence belongs to the connection.
// The observation belongs to the helper instance that reported it.
func (d *Driver) ApplyFrom(source string, ev proto.ConnectionStateEvent) {
	if d == nil || ev.ConnectionID == "" {
		return
	}
	transport, quality, err := fromEvent(ev)
	if err != nil {
		d.log.Warn("pane connection event refused", "connection", ev.ConnectionID, "error", err)
		return
	}
	d.mu.Lock()
	key := connectionKey{source, ev.ConnectionID}
	c := d.conns[key]
	if c == nil {
		c = &connection{panes: make(map[string]struct{})}
		d.conns[key] = c
	}
	if c.transport.State == "plain" || ev.Seq <= c.seq {
		d.mu.Unlock()
		return
	}
	c.seq = ev.Seq
	c.transport, c.quality, c.observed = transport, quality, time.Now()
	if c.transport.State != proto.ConnectionConnected &&
		c.transport.State != "" &&
		c.transport.State != "plain" &&
		(c.helper.State == HelperServing ||
			(c.helper.State == HelperUnavailable && c.helper.Reason == "helper-lost")) {
		// Wait no longer than the transport event itself: once the transport
		// leaves connected, a live helper axis cannot stay serving while the
		// far helper registry finishes folding the same connection event.
		c.helper = Helper{State: HelperPaused, Reason: "connection", Action: HelperActionNone}
	}
	snaps := make([]Snapshot, 0, len(c.panes))
	type replacement struct {
		pane       string
		binding    *binding
		ctx        context.Context
		generation uint64
	}
	var replacements []replacement
	for paneID := range c.panes {
		if b := d.panes[paneID]; b != nil {
			snaps = append(snaps, d.snapshotLocked(paneID, b, c))
			if ev.State == proto.ConnectionEnded && ev.Cause == "released" {
				// Consent can release a probe-only hold before the first shell
				// exists. Its retry opens the shell, not the return callback.
				b.lost = false
			} else if ev.State == proto.ConnectionReconnecting || ev.State == proto.ConnectionEnded || ev.State == proto.ConnectionFailed {
				b.lost = true
			}
			if ev.State == proto.ConnectionConnected && b.shellFailure != nil && b.shellFailure.Retryable &&
				b.retryDone == nil && !b.replacing {
				d.armRetryLocked(b, c)
			}
			if b.claimReturnLocked(c) {
				replacements = append(replacements, replacement{paneID, b, b.ctx, b.generation})
			}
		}
	}
	action := d.action
	d.mu.Unlock()
	for _, snap := range snaps {
		d.emit(snap)
	}
	if action != nil {
		for _, r := range replacements {
			d.launchAction(r.ctx, r.pane, r.binding, r.generation, action)
		}
	}
}

// RequestReopen consumes a pane-local Reconnect offer. It promotes a ready
// candidate, reopens a pane that needs a shell, or rebinds a registered shell
// whose transport could not be confirmed during readopt.
func (d *Driver) RequestReopen(ctx context.Context, paneID string, epoch uint64) error {
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || ctx.Err() != nil || b.ctx.Err() != nil {
		d.mu.Unlock()
		return ErrUnknownPane
	}
	if b.epoch != epoch {
		d.mu.Unlock()
		return ErrStaleEpoch
	}
	c := d.conns[b.connectionKey]
	if c == nil {
		d.mu.Unlock()
		return ErrNoOffer
	}
	if b.readopt != nil {
		if c.transport.Cause != CauseReadoptBind || b.readopt.finished() {
			d.mu.Unlock()
			return ErrNoOffer
		}
		d.startReadoptRecoveryLocked(b, c, false)
		return nil
	}
	// A refused shell is pressable while its connection works. A released
	// connection can be reopened. A ready candidate already has a live shell
	// and belongs to the open order that can adopt it.
	retryShell := b.shellFailure != nil && c.transport.State == proto.ConnectionConnected
	readyCandidate := b.shellFailure == nil && c.transport.State == proto.ConnectionConnected &&
		b.attempt.Shown == ShownPlain && b.attempt.Candidate == CandidateReady
	// A HOST THAT REFUSED EVERY CHANNEL REOPENS THE PANE TOO (review item 6 of
	// PR #900). Its offer says Reopens, and the one action it names is this
	// press; accepting only `released` here left the button a person was shown
	// refusing its own state.
	if !retryShell && !b.openingFailure && !reopensPane(c.transport) && !readyCandidate {
		d.mu.Unlock()
		return ErrNoOffer
	}
	if b.replacing {
		d.mu.Unlock()
		return ErrReconnecting
	}
	if readyCandidate {
		if b.orderCancel == nil || b.switchToBlocks == nil {
			d.mu.Unlock()
			return ErrNoOffer
		}
		select {
		case <-b.switchToBlocks:
			d.mu.Unlock()
			return ErrReconnecting
		default:
			close(b.switchToBlocks)
		}
		d.mu.Unlock()
		return nil
	}
	// A PRESS JOINS THE ATTEMPT, NEVER A SECOND ONE: the automatic loop a
	// waiting refusal started is ended here, and this call becomes the attempt
	// in flight.
	d.stopRetryLocked(b)
	action := d.action
	if action == nil {
		d.mu.Unlock()
		return ErrNoOffer
	}
	b.replacing = true
	generation := b.generation
	cancelOrder := b.orderCancel
	b.orderCancel = nil
	d.mu.Unlock()
	if cancelOrder != nil {
		cancelOrder()
	}
	d.launchAction(b.ctx, paneID, b, generation, action)
	return nil
}

func (b *binding) claimReturnLocked(c *connection) bool {
	if c == nil || c.transport.State != proto.ConnectionConnected || !b.lost ||
		b.replacing || b.shellFailure != nil || b.activeAction != nil {
		return false
	}
	b.replacing = true
	return true
}

// A retry can run on the same binding before its predecessor returns.
// Only the current call may release the guard and consume a pending return.
type shellAction struct {
	sessionID string
}

// BeginShellRecovery spans the transport's exclusive reconnect operation,
// including direct soft reconnects. Finish runs after the guard is released.
func (d *Driver) BeginShellRecovery(pane string, generation uint64) func(bool) {
	d.mu.Lock()
	b := d.panes[pane]
	if b == nil || b.generation != generation || b.sessionID == "" {
		d.mu.Unlock()
		return func(bool) {}
	}
	call := &shellAction{sessionID: b.sessionID}
	b.activeAction = call
	d.mu.Unlock()
	return func(success bool) {
		d.mu.Lock()
		if b.activeAction != call {
			d.mu.Unlock()
			return
		}
		b.activeAction = nil
		// A second return can arrive while the transport is still committing
		// the first recovery. A later return goes through ApplyFrom instead.
		next, action := b.generation, d.action
		again := success && action != nil && d.panes[pane] == b && next != generation &&
			b.sessionID == call.sessionID && b.claimReturnLocked(d.conns[b.connectionKey])
		d.mu.Unlock()
		if again {
			d.launchAction(b.ctx, pane, b, next, action)
		}
	}
}

func (d *Driver) launchAction(ctx context.Context, pane string, b *binding, generation uint64, action func(context.Context, string, uint64) error) {
	d.mu.Lock()
	live := d.panes[pane] == b && b.generation == generation && ctx.Err() == nil
	d.mu.Unlock()
	if live {
		go func() { _ = action(ctx, pane, generation) }()
	}
}

// cancelRetryTimerLocked ends a pending retry timer without clearing the
// backoff attempt count, so the next wait continues escalating.
func (d *Driver) cancelRetryTimerLocked(b *binding) {
	if b.retryDone != nil {
		close(b.retryDone)
		b.retryDone = nil
	}
}

// stopRetryLocked ends a running automatic attempt loop, if there is one.
func (d *Driver) stopRetryLocked(b *binding) {
	d.cancelRetryTimerLocked(b)
	b.retry = 0
}

// armRetryLocked starts the automatic attempt loop for a waiting refusal. The
// caller holds the lock and has already stopped any predecessor: one loop per
// binding, so two attempts can never be in flight for one pane.
func (d *Driver) armRetryLocked(b *binding, c *connection) {
	if d.action == nil || c.transport.State != proto.ConnectionConnected || !b.lost {
		return
	}
	done := make(chan struct{})
	b.retryDone = done
	attempt := b.retry
	b.retry++
	ctx := b.ctx
	pane := b.paneID
	generation := b.generation
	go d.retryShell(ctx, pane, generation, attempt, done)
}

// retryShell is one turn of the automatic attempt loop: wait, then re-read
// whether the attempt is still wanted and launch the same action a person's
// press would.
//
// EVERY REASON TO STOP IS A STATE THE LOOP READS AGAIN, not a channel someone
// has to remember to close: a pane that left, a shell that was adopted, a
// connection that moved on, a refusal that stopped being a wait. That is what
// makes the loop safe to leave running across a rebind.
func (d *Driver) retryShell(ctx context.Context, paneID string, generation uint64, attempt int, done chan struct{}) {
	timer := time.NewTimer(d.retryBackoff(attempt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-done:
		return
	case <-timer.C:
	}
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.generation != generation || b.retryDone != done {
		d.mu.Unlock()
		return
	}
	b.retryDone = nil
	if b.replacing || b.shellFailure == nil || !b.shellFailure.Retryable || ctx.Err() != nil {
		d.mu.Unlock()
		return
	}
	c := d.conns[b.connectionKey]
	if c == nil || c.transport.State != proto.ConnectionConnected || !b.lost {
		d.mu.Unlock()
		return
	}
	// A further retryable refusal will arm the next timer.
	b.replacing = true
	action := d.action
	paneCtx := b.ctx
	d.mu.Unlock()
	if action == nil {
		return
	}
	d.launchAction(paneCtx, paneID, b, generation, action)
}

// snapshotLocked mints the pane's next epoch and renders what it is owed. The
// epoch is minted at OBSERVATION and monotonic per pane, which is what lets the
// transport and the renderer refuse an older one.
func (d *Driver) snapshotLocked(paneID string, b *binding, c *connection) Snapshot {
	b.epoch++
	transport := c.transport
	quality := c.quality
	if b.openingFailure {
		// The channel refusal belongs to this pane, not to the shared SSH
		// connection. Keep it visible through subsequent connection events.
		transport = Transport{State: proto.ConnectionFailed, Cause: CauseNoChannel}
		quality = nil
	}
	offer := offerFor(transport)
	if b.readopt != nil {
		offer = nil
		if transport.Cause == CauseReadoptBind && !b.readopt.finished() {
			offer = &Reconnect{Reopens: true}
		}
	}
	if !b.openingFailure && b.shellFailure != nil && c.transport.State == proto.ConnectionConnected {
		offer = &Reconnect{EndsShells: 0, Reopens: true}
	}
	// A PROVED SHELL BEHIND A SHOWN PLAIN ONE IS THE PERSON'S TO TAKE (design
	// §5.2, §5.8; nocx-oalo1.8.4; ADR-bdq2sbjy, "a connected pane's second press
	// opens a shell with blocks"). The order keeps that shell alive and says so
	// with `candidate: ready`; what it may NOT do is replace a shell somebody
	// has typed into, so the one action it can offer is a NEW shell over the
	// integration that proved itself ("a new shell only on request"). One shell
	// ends — this pane's own, whose work the press takes with it — which is the
	// number the button says before the press rather than after it.
	if !b.openingFailure && b.shellFailure == nil && b.attempt.Shown == ShownPlain && b.attempt.Candidate == CandidateReady {
		offer = &Reconnect{EndsShells: 1, Reopens: true}
	}
	return Snapshot{
		Generation:            b.generation,
		ShellFailure:          b.shellFailure,
		PaneID:                paneID,
		ConnectionID:          b.connectionID,
		ConnectionEpoch:       b.epoch,
		ConnectionSequence:    c.seq,
		InstanceID:            d.instance,
		SessionID:             b.sessionID,
		Transport:             transport,
		Quality:               quality,
		Attempt:               b.attempt,
		ProfileMatchAmbiguous: b.profileMatchAmbiguous,
		Reconnect:             offer,
		Helper:                normalizeHelper(c.helper),
		ObservedAt:            time.Now(),
	}
}

// emit hands one snapshot to the transport, outside the lock: a publisher that
// took this mutex would let a slow socket block every pane's state.
func (d *Driver) emit(s Snapshot) {
	d.mu.Lock()
	publish := d.publish
	d.mu.Unlock()
	if publish != nil {
		publish(s)
	}
}

// offerFor answers whether this observation offers the person a Reconnect, and
// what pressing it would end.
//
// THE OFFER DOES NOT DEPEND ON THE POLICY (design §5.4, §5.8). `ask` and
// `never` differ in what the backend does BY ITSELF, not in whether a person
// may choose; `auto` reconnects without asking and still shows the button while
// an attempt is in flight. So the rule is about the connection's state only:
//
//   - stalled with a plain shell: the flow has stopped answering and closing it
//     would end work, so the person is the one who decides (§5.3), and the
//     number they are told is the shells the connection carries, hops included.
//   - reconnecting, failed, ended: the connection is not usable; pressing is
//     the way out (§5.3, "Reconnect is the way out").
//   - opening, waiting_person, connected: nothing to reconnect.
//
// AN ENDED CONNECTION NOBODY HOLDS REOPENS THE PANE (nocx-oalo1.25). `ended`
// with cause `released` is the last holder letting go, and the supervisor's own
// claim is refused when it has no holder — which is what a person met on the
// first SSH connection: the probe-only connection of a helper-consent refusal
// is released on purpose (its own open run answers the question), the pane
// stays and is offered the button, and pressing it asked a supervisor that had
// nothing left to give. The offer is right — the person's work is that pane —
// so the press is the pane's open again rather than a claim on the transport.
func offerFor(t Transport) *Reconnect {
	if t.Cause == CauseReadoptBind {
		// Only a recovery that still owns a live shell supplies this offer.
		return nil
	}
	switch t.State {
	case proto.ConnectionStalled:
		if t.HasPlainShells && t.PlainShells > 0 {
			return &Reconnect{EndsShells: t.PlainShells}
		}
		return nil
	case proto.ConnectionReconnecting, proto.ConnectionFailed, proto.ConnectionEnded:
		ends := 0
		if t.HasPlainShells {
			ends = t.PlainShells
		}
		return &Reconnect{EndsShells: ends, Reopens: reopensPane(t)}
	}
	return nil
}

// releasedRest reports whether an ended connection is the last holder letting
// go, which is the one state in which nothing can be claimed on it.
func releasedRest(t Transport) bool {
	return t.State == proto.ConnectionEnded && t.Cause == "released"
}

// reopensPane answers whether pressing Reconnect is the PANE's own open again
// rather than a claim on the connection's transport, which is what decides
// which of the transport's two actions the press runs.
//
// TWO ENDINGS HAVE NOTHING TO CLAIM. `released` is the last holder letting go
// (nocx-oalo1.25), and `no-channel` is a host that refused every session
// channel of a first open (design §5.2, nocx-oalo1.8.8): no supervisor holds a
// connection there, so a press that asked one would be answered with nothing.
// The person's work is that pane, so the press is the pane's open.
func reopensPane(t Transport) bool {
	if releasedRest(t) {
		return true
	}
	return t.State == proto.ConnectionFailed && t.Cause == CauseNoChannel
}

// fromEvent converts the helper protocol's event into this package's neutral
// state, refusing a state or an accompanying field the contract does not admit.
func fromEvent(ev proto.ConnectionStateEvent) (Transport, *Quality, error) {
	// THE FIELDS ARE TAKEN PER STATE, and a field the state does not own is
	// REFUSED rather than ignored. A flat struct makes that a real possibility —
	// a connected event carrying a stage decodes perfectly — and copying it
	// would publish a renderer payload the stricter pane.connection schema
	// forbids, from a helper payload its own schema accepted.
	t := Transport{State: ev.State, StateMs: ev.StateMs}
	forbidden := func(fields map[string]string) error {
		for value, name := range fields {
			if value != "" {
				return fmt.Errorf("%s carries %s", ev.State, name)
			}
		}
		return nil
	}
	ownStage, ownPerson, ownCause := "", "", ""
	switch ev.State {
	case proto.ConnectionOpening:
		if ev.Stage == "" {
			return Transport{}, nil, fmt.Errorf("opening with no stage")
		}
		if err := forbidden(map[string]string{ev.Person: "person", ev.Cause: "cause"}); err != nil {
			return Transport{}, nil, err
		}
		if ev.Attempt != 0 {
			return Transport{}, nil, fmt.Errorf("opening carries attempt")
		}
		ownStage = ev.Stage
	case proto.ConnectionWaitingPerson:
		if ev.Person == "" {
			return Transport{}, nil, fmt.Errorf("waiting_person with no person")
		}
		if err := forbidden(map[string]string{ev.Stage: "stage", ev.Cause: "cause"}); err != nil {
			return Transport{}, nil, err
		}
		if ev.Attempt != 0 {
			return Transport{}, nil, fmt.Errorf("waiting_person carries attempt")
		}
		ownPerson = ev.Person
	case proto.ConnectionConnected:
		if err := forbidden(map[string]string{ev.Stage: "stage", ev.Person: "person", ev.Cause: "cause"}); err != nil {
			return Transport{}, nil, err
		}
		if ev.Attempt != 0 {
			return Transport{}, nil, fmt.Errorf("connected carries attempt")
		}
		t.PlainShells, t.HasPlainShells = ev.PlainShells, true
	case proto.ConnectionStalled:
		if err := forbidden(map[string]string{ev.Stage: "stage", ev.Person: "person", ev.Cause: "cause"}); err != nil {
			return Transport{}, nil, err
		}
		if ev.Attempt != 0 {
			return Transport{}, nil, fmt.Errorf("stalled carries attempt")
		}
		t.PlainShells, t.HasPlainShells = ev.PlainShells, true
	case proto.ConnectionReconnecting:
		if ev.Attempt < 1 {
			return Transport{}, nil, fmt.Errorf("reconnecting with attempt %d", ev.Attempt)
		}
		if ev.Cause != "lost-link" && ev.Cause != "silence" {
			return Transport{}, nil, fmt.Errorf("reconnecting with invalid cause %q", ev.Cause)
		}
		if err := forbidden(map[string]string{ev.Stage: "stage", ev.Person: "person"}); err != nil {
			return Transport{}, nil, err
		}
		ownCause = ev.Cause
	case proto.ConnectionFailed, proto.ConnectionEnded:
		valid := false
		if ev.State == proto.ConnectionFailed {
			// known-hosts-invalid is THIS side's trust store being unusable.
			// It is a failed state and not a wait: there is no question a
			// person can answer from a host-key sheet, and no retry reads a
			// different file.
			valid = ev.Cause == "host-key-changed" || ev.Cause == "auth-rejected" ||
				ev.Cause == "no-auth-method" || ev.Cause == "known-hosts-invalid"
		} else {
			valid = ev.Cause == "lost-link" || ev.Cause == "released" || ev.Cause == "silence" || ev.Cause == "tainted"
		}
		if !valid {
			return Transport{}, nil, fmt.Errorf("%s with invalid cause %q", ev.State, ev.Cause)
		}
		if err := forbidden(map[string]string{ev.Stage: "stage", ev.Person: "person"}); err != nil {
			return Transport{}, nil, err
		}
		if ev.Attempt != 0 {
			return Transport{}, nil, fmt.Errorf("%s carries attempt", ev.State)
		}
		ownCause = ev.Cause
	default:
		return Transport{}, nil, fmt.Errorf("state %q is not a connection state", ev.State)
	}
	if ev.KnownHosts != nil {
		if ev.State != proto.ConnectionFailed || ev.Cause != "known-hosts-invalid" {
			return Transport{}, nil, fmt.Errorf("%s(%s) carries knownHosts", ev.State, ev.Cause)
		}
		if ev.KnownHosts.Path == "" {
			return Transport{}, nil, fmt.Errorf("knownHosts with empty path")
		}
		if ev.KnownHosts.Line < 0 {
			return Transport{}, nil, fmt.Errorf("knownHosts with negative line %d", ev.KnownHosts.Line)
		}
		t.KnownHostsPath = ev.KnownHosts.Path
		t.KnownHostsLine = ev.KnownHosts.Line
	}
	t.Stage, t.Person, t.Cause, t.Attempt = ownStage, ownPerson, ownCause, ev.Attempt
	if ev.LookAnsweredAt != "" {
		at, err := time.Parse(time.RFC3339, ev.LookAnsweredAt)
		if err != nil {
			return Transport{}, nil, fmt.Errorf("lookAnsweredAt %q: %w", ev.LookAnsweredAt, err)
		}
		t.LookAnsweredAt, t.HasLook = at, true
	}
	var quality *Quality
	if ev.RoundTripMs > 0 || ev.Slow {
		quality = &Quality{RoundTripMs: ev.RoundTripMs, Slow: ev.Slow}
	}
	return t, quality, nil
}

// SetRetryBackoff installs the automatic attempt loop's wait between tries,
// given how many attempts it has made. It is a setter rather than a constant
// so a test that must not sleep can make it zero: the loop's correctness is not
// a question about wall-clock time, and a test that waited would be asserting
// the timer rather than the decision.
func (d *Driver) SetRetryBackoff(fn func(attempt int) time.Duration) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.retryDelay = fn
	d.mu.Unlock()
}

func (d *Driver) retryBackoff(attempt int) time.Duration {
	d.mu.Lock()
	override := d.retryDelay
	d.mu.Unlock()
	if override != nil {
		return override(attempt)
	}
	// Double from one second up to the supervisor's cap (design §5.3).
	const capDelay = 15 * time.Second
	delay := time.Second
	for i := 0; i < attempt && delay < capDelay; i++ {
		delay *= 2
	}
	return min(delay, capDelay)
}
