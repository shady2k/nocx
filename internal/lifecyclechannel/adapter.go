// Package lifecyclechannel implements the local descriptor transport of the
// authenticated lifecycle protocol (docs/lifecycle-protocol.md; ADR-0024
// decision 2): a socketpair whose child end the shell inherits as fd 3 via
// exec.Cmd.ExtraFiles, and an adapter that pumps envelopes between that
// descriptor and the kernel.
//
// The adapter is a pipe, not a policy. It mints one lane and one Pending
// domain on the kernel, frames inbound bytes with the shared codec, delivers
// every mapped envelope to Kernel.Ingest, forwards every skipped garbage
// region to Kernel.NotifyGap, and reports loss to Kernel.TransportLost. It
// has no CurrentDomain accessor and assumes nothing about how many domains a
// transport carries — the kernel's registry is the authority (the future
// helper is a third adapter, not a protocol rewrite). The shell owns the
// event stream; the adapter never synthesizes an event.
//
// The descriptor is deliberately not private: bash's {var} redirection is
// not close-on-exec, so descendants inherit fd 3 (ADR-0024 decision 2,
// measured). That is survivable only because every INBOUND frame must carry
// the epoch's capability, which the kernel verifies before consulting any
// state — and because no frame this adapter WRITES carries it, so a
// descendant reading the descriptor learns nothing it could speak with
// (nocx-aqz7o; the accept used to echo the capability straight back at it).
// A shell that execs another shell therefore needs no adapter action: the
// new image keeps speaking for the same domain (same capability, same
// epoch), and a re-hello within the epoch is a reconnect the kernel accepts
// (protocol §5).
package lifecyclechannel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclecodec"
	"github.com/shady2k/nocx/internal/log"
)

// ErrClosed is returned by Send once the adapter has been closed or lost.
var ErrClosed = errors.New("lifecyclechannel: adapter closed")

// writeTimeout bounds one outbound envelope write. The kernel's outbound
// sends are best-effort (the shell times out its handshake and the session
// stays conventional — the safe direction), so a shell that has stopped
// reading must never wedge the kernel's flush.
const writeTimeout = 5 * time.Second

// Kernel is the slice of the lifecycle kernel the adapter drives. The
// concrete *lifecycle.Kernel satisfies it; the seam exists so the adapter is
// testable and the composition root decides the kernel.
type Kernel interface {
	BindTransport(t lifecycle.TransportID, port lifecycle.Port) error
	RequestDomain(lane lifecycle.LaneID, parent *lifecycle.DomainID, t lifecycle.TransportID) (lifecycle.DomainHandle, error)
	Ingest(ctx context.Context, t lifecycle.TransportID, env lifecycle.Envelope) error
	NotifyGap(t lifecycle.TransportID, d lifecycle.DomainID, garbageBytes, garbageFrames int) error
	TransportLost(t lifecycle.TransportID) error
	Domain(id lifecycle.DomainID) (lifecycle.Domain, bool)
}

// LossCause names which of the adapter's three loss paths fired. lose is
// idempotent and is reached from the hello timer, the pump's end of stream,
// the pump's read error and the session's own Close, and until nocx-dvql it
// recorded none of them: a fully degraded session produced no diagnostic
// line anywhere, and the only line that did appear — endOfStream's "ended
// cleanly" — says the opposite of what happened, because it treats a domain
// lose() already marked Lost as a clean end on the strength of a report
// lose() never made.
type LossCause string

const (
	// LossHelloTimeout is the handshake bound expiring (protocol §5): the
	// transport was established and no acceptable hello arrived inside the
	// window. The session stays conventional, and this is the reason the
	// product shows for it.
	LossHelloTimeout LossCause = "hello-timeout"
	// LossEndOfStream is the shell closing its end of the descriptor.
	LossEndOfStream LossCause = "end-of-stream"
	// LossReadError is the descriptor breaking under the pump.
	LossReadError LossCause = "read-error"
	// LossClosed is the session's own disposal path — Close, from the pty
	// teardown. Not a failure: the session is going away and the product
	// has nothing to say about it.
	LossClosed LossCause = "closed"
	// LossStoreRefused is the store refusing a frame this coordinator
	// applied, on every attempt (ADR-0077): the leg halts, so the pane's
	// channel is gone for this coordinator though the shell's is not, and
	// the next coordinator applies the frame from the cursor.
	LossStoreRefused LossCause = "store-refused"
)

// Loss is one adapter's ending, with the fact `cause=closed` used to omit:
// WHO closed it (nocx-3an1s.1.8). ClosedBy is empty for every cause but
// LossClosed, where the closer is a bounded code such as
// "open-rollback:spawn" — never a path, a host or an error's text.
type Loss struct {
	Cause    LossCause
	ClosedBy string
}

// LossReporter is told which path ended an adapter's transport or which
// expected listener domain failed to prove its capability, keyed by lane.
// It exists because the kernel cannot answer this: a handshake that times
// out never establishes a domain, so the lane's projection never changes and
// no lifecycle fact is published at all — the publisher deliberately
// announces only lanes whose projection moved. The cause is transport
// knowledge (ADR-0024 decision 8: the two losses "must not share a code
// path"), and the composition root routes it to the session integration
// status the product renders. Adapter loss is reported before its
// TransportLost; listener expectation loss does not tear down the shared
// transport.
type LossReporter func(lane lifecycle.LaneID, loss Loss)

// Option configures an Adapter or Listener.
type Option func(*options)

type options struct {
	helloTimeout time.Duration
	setupTimeout time.Duration
	lossReporter LossReporter
	frameScope   FrameScope
	frameOrder   FrameOrder
	frameContext context.Context
}

// FrameOrder admits a whole frame to its lane's FIFO and returns after it is
// applied. The lane covers the parent and any nested shell domains. apply must
// run under the supplied context so ingest already owns the FIFO turn.
type FrameOrder interface {
	OrderLifecycleFrame(ctx context.Context, lane lifecycle.LaneID, apply func(context.Context) error) error
}

// WithFrameOrder passes the turn owner separately when a kernel wrapper only
// exposes the ingest methods. The leg keeps the caller's context values, not
// its cancellation; it outlives the request that opened it.
func WithFrameOrder(ctx context.Context, order FrameOrder) Option {
	return func(o *options) {
		o.frameContext = context.WithoutCancel(ctx)
		o.frameOrder = order
	}
}

func (o options) frameTurn(k Kernel) (context.Context, FrameOrder) {
	ctx, order := o.frameContext, o.frameOrder
	if ctx == nil {
		ctx = context.Background()
	}
	if order == nil {
		order, _ = k.(FrameOrder)
	}
	return ctx, order
}

// FrameScope applies one frame as one unit of work (ADR-0077). consumed is
// the position in this adapter's carrier the frame ends at — every byte the
// decoder has taken, the frame's own and any garbage skipped before it — and
// apply runs the kernel's ingest of it under the context the scope hands it.
// The scope stores the frame's effect and the coordinator's cursor past it
// together, or neither: every write the frame's projection makes under that
// context joins the one transaction, and the cursor is its last statement. A
// refused frame is scoped like any other — the stream carried it and this
// coordinator dealt with it, and resuming before it would only offer it
// again. It runs inside the FIFO turn, before the pump reads the next frame.
//
// kind is the frame's event kind, for the scope's own account of it.
//
// A non-nil return says the frame's effect could NOT be stored: nothing of it
// was, and the cursor has not moved. The adapter then applies nothing more —
// every later frame's effect would be stored past a frame the store does not
// hold — and leaves the frame to the next coordinator, which resumes the
// stream at the cursor and applies it once. ErrFrameLeftForNext is the
// coordinator stopping, and ends the leg quietly, as a handover; any other
// error is the store refusing the frame, and ends it as a stated loss
// (LossStoreRefused), so the pane shows that its channel is gone.
type FrameScope func(ctx context.Context, consumed uint64, kind lifecycle.EventKind, apply func(ctx context.Context)) error

// ErrFrameLeftForNext is a FrameScope's answer for a frame this coordinator
// will not apply because it has begun stopping: nothing of the frame is
// applied — not in the kernel, not in the store — and the cursor has not
// moved, so the next coordinator applies it from there. Not a failure: the
// leg ends as a handover does, with nothing reported.
var ErrFrameLeftForNext = errors.New("lifecyclechannel: the coordinator is stopping; the frame is left for the next one")

// WithFrameScope registers the scope each frame is applied in.
func WithFrameScope(f FrameScope) Option {
	return func(o *options) { o.frameScope = f }
}

// WithHelloTimeout bounds an adapter handshake and listener expectation:
// unless an authenticated hello is accepted within the window, the domain is
// abandoned on an adapter or the listener reports LossHelloTimeout for an
// expected domain. Zero uses lifecycle.HelloTimeout. Test-only in practice;
// the default is the protocol constant.
func WithHelloTimeout(d time.Duration) Option {
	return func(o *options) { o.helloTimeout = d }
}

// WithSetupTimeout gives a newly spawned stream a separate setup budget.
// ObserveShellOutput replaces it with the unchanged hello budget when the
// first post-bootstrap PTY bytes are read. An accepted hello cancels either
// phase, including when the protocol arrives before any terminal output.
// Without this option, a stream retains its immediate hello deadline.
func WithSetupTimeout(d time.Duration) Option {
	return func(o *options) { o.setupTimeout = d }
}

// WithLossReporter registers the sink for an adapter loss or a listener
// expectation timeout. Nil (the default) reports nowhere and the loss is still
// logged.
func WithLossReporter(r LossReporter) Option {
	return func(o *options) { o.lossReporter = r }
}

// Adapter is one local descriptor transport. It implements lifecycle.Port
// (the outbound half the kernel sends accept and refresh_request over) and
// drives the inbound half through the kernel.
type Adapter struct {
	log               log.Logger
	kernel            Kernel
	id                lifecycle.TransportID
	lane              lifecycle.LaneID
	domain            lifecycle.DomainID
	epoch             uint64
	capability        lifecycle.Capability
	recovery          lifecycle.FenceNonce // one-shot recovery fence
	recoveryEpisodeID string
	conn              io.ReadWriteCloser // parent end of the socketpair or a remote carrier
	dec               *lifecyclecodec.Decoder

	helloTimeout time.Duration
	setupTimeout time.Duration
	// closedBy is the bounded code naming the caller of CloseWith, read once
	// by lose while it builds the loss (nocx-3an1s.1.8). Empty for every
	// other end path.
	closedBy string
	// openedAt is when this transport was constructed, so the established
	// line can say how long the far side took to authenticate — the number a
	// hello-timeout is measured against.
	openedAt time.Time
	report   LossReporter
	scope    FrameScope
	order    FrameOrder
	frameCtx context.Context

	mu     sync.Mutex
	closed bool
	loss   sync.Once
	// applying is held by the pump across one frame's application — the
	// detached check and the frame's scope, its ingest and its store — so a
	// Detach that takes it knows no frame is half-applied and none will
	// start (ADR-0077).
	applying         sync.Mutex
	timer            *time.Timer
	timerEpoch       uint64
	handshakeDone    bool
	handshakeExpired bool
	helloStarted     bool
	// pumpDone is closed when the pump goroutine ends — the observable a
	// test waits on to know the pump's own end-of-stream has run.
	pumpDone chan struct{}
}

// NewStream constructs the same authenticated lifecycle adapter over an
// already-owned byte carrier. The caller owns the carrier's attachment
// lifecycle; this constructor only binds and mints the kernel state.
//
// A stream adapter is used by the helper-hosted path: the helper owns the
// descriptor to the shell, while this adapter remains the sole interpreter on
// the coordinator. The carrier may be attached after this call; the decoder
// then simply waits for its first bytes.
func NewStream(logger log.Logger, k Kernel, conn io.ReadWriteCloser, opts ...Option) (*Adapter, error) {
	if conn == nil {
		return nil, errors.New("lifecyclechannel: nil stream")
	}
	o := options{helloTimeout: lifecycle.HelloTimeout}
	for _, opt := range opts {
		opt(&o)
	}
	tptHex, err := randHex(8)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	laneHex, err := randHex(8)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	a := &Adapter{
		log: logger, kernel: k,
		id:   lifecycle.TransportID("tpt-" + tptHex),
		lane: lifecycle.LaneID("lane-" + laneHex),
		conn: conn, helloTimeout: o.helloTimeout, setupTimeout: o.setupTimeout, report: o.lossReporter,
		scope:    o.frameScope,
		openedAt: time.Now(),
	}
	a.frameCtx, a.order = o.frameTurn(k)
	a.dec = lifecyclecodec.NewDecoder(conn, lifecyclecodec.Config{}, a.reportGap)
	bindErr := k.BindTransport(a.id, a)
	if bindErr != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("bind lifecycle transport: %w", bindErr)
	}
	h, err := k.RequestDomain(a.lane, nil, a.id)
	if err != nil {
		if unbinder, ok := k.(interface {
			UnbindTransport(lifecycle.TransportID) error
		}); ok {
			_ = unbinder.UnbindTransport(a.id)
		}
		_ = conn.Close()
		return nil, fmt.Errorf("request lifecycle domain: %w", err)
	}
	a.domain, a.epoch = h.Domain, h.Epoch
	a.capability, a.recovery, a.recoveryEpisodeID = h.Capability, h.Recovery, h.RecoveryEpisodeID
	if o.setupTimeout <= 0 {
		a.helloStarted = true
		a.armHandshakeTimer(a.helloTimeout)
	}
	a.pumpDone = make(chan struct{})
	go a.pump()
	return a, nil
}

// AdoptingKernel is the kernel seam the adopted constructor needs on top of
// Kernel: taking over a domain another coordinator minted. It is a separate
// interface rather than a method on Kernel because every other adapter mints
// its own domain and must not be able to adopt one — and because a fake that
// only ever mints stays a fake that only ever mints.
type AdoptingKernel interface {
	Kernel
	AdoptDomain(lane lifecycle.LaneID, domain lifecycle.DomainID, epoch uint64, capability lifecycle.Capability, recovery lifecycle.FenceNonce, t lifecycle.TransportID) (lifecycle.DomainHandle, error)
}

// NewAdoptedStream re-establishes the coordinator↔helper leg of a lifecycle
// channel whose shell is still speaking the identity it was given at spawn
// (nocx-k6p18.31).
//
// It is NewStream's twin and differs in exactly two things. It does not mint:
// the launch comes back from the helper, which recorded it when it spawned
// the shell, so the lane, domain, epoch and capability are the ones already
// in the shell's memory. And it arms no hello bound: a hello was sent once,
// to the coordinator that is gone, and will never be sent again — the shell's
// end of the channel is a socketpair descriptor the helper still holds, so
// nothing on the far side noticed the replacement and nothing there is
// waiting to be accepted. What ends this transport is the stream ending or
// Close, exactly as for a minted one.
//
// The carrier may be attached after this call; the decoder waits for bytes.
// The caller attaches it at the cursor the previous coordinator stored of
// the last frame it applied (ADR-0077), never at the window's base: the
// helper retains the bytes that coordinator already applied, and replaying
// them into a domain whose capability is unchanged would replay
// authenticated events.
func NewAdoptedStream(logger log.Logger, k AdoptingKernel, conn io.ReadWriteCloser, adopt Launch, opts ...Option) (*Adapter, error) {
	if conn == nil {
		return nil, errors.New("lifecyclechannel: nil stream")
	}
	o := options{helloTimeout: lifecycle.HelloTimeout}
	for _, opt := range opts {
		opt(&o)
	}
	// Decoded BEFORE anything is bound: a launch that cannot authenticate is
	// not a degraded adoption, it is no adoption, and it must leave no
	// transport and no domain behind (the same rule the mint failures follow).
	capability, recovery, err := adopt.secrets()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if adopt.Lane == "" || adopt.Domain == "" || adopt.Epoch == 0 {
		_ = conn.Close()
		return nil, fmt.Errorf("lifecyclechannel: adopted launch is not addressable")
	}
	tptHex, err := randHex(8)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	a := &Adapter{
		log: logger, kernel: k,
		id:   lifecycle.TransportID("tpt-" + tptHex),
		lane: adopt.Lane, domain: adopt.Domain, epoch: adopt.Epoch,
		capability: capability, recovery: recovery, recoveryEpisodeID: adopt.RecoveryEpisodeID,
		conn: conn, helloTimeout: o.helloTimeout, report: o.lossReporter,
		scope:         o.frameScope,
		handshakeDone: true,
	}
	a.frameCtx, a.order = o.frameTurn(k)
	a.dec = lifecyclecodec.NewDecoder(conn, lifecyclecodec.Config{}, a.reportGap)
	if bindErr := k.BindTransport(a.id, a); bindErr != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("bind lifecycle transport: %w", bindErr)
	}
	var adopted lifecycle.DomainHandle
	var aerr error
	if withEpisode, ok := k.(interface {
		AdoptDomainWithEpisode(lifecycle.LaneID, lifecycle.DomainID, uint64, lifecycle.Capability, lifecycle.FenceNonce, string, lifecycle.TransportID) (lifecycle.DomainHandle, error)
	}); ok {
		adopted, aerr = withEpisode.AdoptDomainWithEpisode(a.lane, a.domain, a.epoch, capability, recovery, adopt.RecoveryEpisodeID, a.id)
	} else {
		adopted, aerr = k.AdoptDomain(a.lane, a.domain, a.epoch, capability, recovery, a.id)
	}
	if aerr != nil {
		if unbinder, ok := k.(interface {
			UnbindTransport(lifecycle.TransportID) error
		}); ok {
			_ = unbinder.UnbindTransport(a.id)
		}
		_ = conn.Close()
		return nil, fmt.Errorf("adopt lifecycle domain: %w", aerr)
	}
	a.recoveryEpisodeID = adopted.RecoveryEpisodeID
	logger.Info("lifecycle channel adopted",
		"transport", a.id, "lane", a.lane, "domain", a.domain, "epoch", a.epoch)
	a.pumpDone = make(chan struct{})
	go a.pump()
	return a, nil
}

// secrets decodes the two bearer values of a launch. Both are 64 lowercase
// hex characters on the wire and fixed-width arrays in the kernel; a value
// that is neither is refused rather than silently truncated to zeros, which
// is what a zero capability would be — and a zero capability authenticates
// thirty-two zero bytes.
func (l Launch) secrets() (lifecycle.Capability, lifecycle.FenceNonce, error) {
	var capability lifecycle.Capability
	var recovery lifecycle.FenceNonce
	raw, err := hex.DecodeString(l.Capability)
	if err != nil || len(raw) != len(capability) {
		return capability, recovery, fmt.Errorf("lifecyclechannel: adopted capability is not %d hex bytes", len(capability))
	}
	copy(capability[:], raw)
	if l.Recovery != "" {
		rec, rerr := hex.DecodeString(l.Recovery)
		if rerr != nil || len(rec) != len(recovery) {
			return capability, recovery, fmt.Errorf("lifecyclechannel: adopted recovery fence is not %d hex bytes", len(recovery))
		}
		copy(recovery[:], rec)
	}
	return capability, recovery, nil
}

// Done closes when the adapter's pump has stopped: no frame will be applied
// after it. A caller waiting for frames to be applied waits on this too, so a
// leg that ended short of its target never holds the wait (ADR-0077).
func (a *Adapter) Done() <-chan struct{} {
	return a.pumpDone
}

// Lane returns the adapter's own lane — the addressing tuple it minted and
// bound to the kernel. The session/app wiring uses it to register the lane
// against a session id so published facts route to the right subscriber.
// It is the adapter's own identity, not a current-domain singleton: the
// transport may carry several domains, and this is the one this adapter
// established.
func (a *Adapter) Lane() lifecycle.LaneID {
	return a.lane
}

// Launch carries the addressing tuple the shell's bootstrap must embed: the
// non-secret names (lane, domain, epoch, fd) travel as environment, and the
// capability plus the one-shot recovery fence ride the rcfile TEXT — never
// the environment (ADR-0024 decision 2; protocol §4).
type Launch struct {
	Lane              lifecycle.LaneID
	Domain            lifecycle.DomainID
	Epoch             uint64
	Capability        string // 64 lowercase hex chars
	Recovery          string // 64 lowercase hex chars; the one-shot recovery fence
	RecoveryEpisodeID string // independently minted non-secret runtime correlation id
}

// Launch returns the adapter's own addressing tuple, for the session/app
// wiring to build the shell's bootstrap (the local tier's rcfile). It is
// the adapter's own identity, not a current-domain singleton: the transport
// may carry several domains, and this is the one this adapter established.
func (a *Adapter) Launch() Launch {
	return Launch{
		Lane:              a.lane,
		Domain:            a.domain,
		Epoch:             a.epoch,
		Capability:        hex.EncodeToString(a.capability[:]),
		Recovery:          hex.EncodeToString(a.recovery[:]),
		RecoveryEpisodeID: a.recoveryEpisodeID,
	}
}

// TransportID returns the adapter's own transport id, for the composition
// root's transport-kind registry (the grant builder needs to know whether a
// parent's domains ride the inherited descriptor or a forwarded port).
func (a *Adapter) TransportID() lifecycle.TransportID {
	return a.id
}

// Send implements lifecycle.Port: it frames one outbound envelope (accept,
// refresh_request, domain_grant — the three kinds the kernel sends) onto
// the descriptor. Failures are best-effort: the kernel ignores them and the
// shell times out its handshake in the safe direction. The grant is
// addressed to the parent, which reads it exactly like an accept.
func (a *Adapter) Send(env lifecycle.Envelope) error {
	a.mu.Lock()
	if a.closed || a.handshakeExpired {
		a.mu.Unlock()
		return ErrClosed
	}
	if deadline, ok := a.conn.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = deadline.SetWriteDeadline(time.Now().Add(writeTimeout))
	}
	_, err := lifecyclecodec.Encode(a.conn, env)
	if err == nil && env.Event.Kind == lifecycle.KindAccept {
		a.stopHelloTimerLocked()
	}
	a.mu.Unlock()
	if err != nil {
		a.log.Debug("lifecycle outbound send failed", "kind", env.Event.Kind, "error", err)
		return err
	}
	// The accept reached the shell: the handshake is complete, and ONLY
	// now does either handshake bound stop (decision 9). The publisher
	// flushes accept after committing its frame (ADR-0062); a failed write
	// leaves the timer running rather than Established forever.
	if env.Event.Kind == lifecycle.KindAccept {
		// SAID, because only the FAILURE was. A channel that integrated
		// logged nothing at all, so "did this pane ever authenticate, and how
		// long did it take" could be answered for a pane that failed and not
		// for one that worked — and a comparison needs both sides
		// (nocx-n14oo.6).
		a.log.Info("lifecycle channel established",
			"transport", a.id, "lane", a.lane, "domain", a.domain,
			"after_ms", time.Since(a.openedAt).Milliseconds())
	}
	return nil
}

// Close tears the transport down: the domain ends (TransportLost), the hello
// timer stops, and the pump stops. It is the session-end disposal path, and it
// names no closer — a caller that knows who it is uses CloseWith.
func (a *Adapter) Close() error { return a.CloseWith("") }

// CloseWith is Close, naming the closer. The reason is a bounded code the
// caller owns ("open-rollback:spawn", "adoption-refused", "session-ended"),
// written onto the loss line and handed to the reporter, which is what turns
// a bare `cause=closed` into an answer.
func (a *Adapter) CloseWith(reason string) error {
	if reason != "" {
		a.mu.Lock()
		a.closedBy = reason
		a.mu.Unlock()
	}
	a.lose(LossClosed)
	return nil
}

// Detach ends this adapter's leg as an ORDERLY HANDOVER: the coordinator is
// giving the session back to its helper on its own authority — process
// shutdown, a re-adopt that lost the write-lease — and the helper keeps
// owning both, so the domain is not lost and its open attempts are not this
// kernel's to settle. The kernel hears nothing from this side: a
// coordinator going away is not data from the helper (ADR-0076), and the
// re-adopting coordinator adopts the domain fresh (lifecycle.AdoptDomain).
// The pump's EOF echo afterwards finds the adapter already closed and
// answers for nothing.
//
// This is Close's sibling for the coordinator-detach verb, never a second
// loss cause: a carrier that dies while the coordinator lives still runs
// lose, and a shell that says goodbye still reaches endOfStream's clean
// branch. Shares lose's once, so whichever of detach, loss or disposal runs
// first decides what this leg's end was.
//
// THE FRAME IN FLIGHT IS FINISHED, AND NONE AFTER IT IS STARTED (ADR-0077).
// Detach returns only once no frame is being applied: a frame the kernel is applying
// when the handover arrives completes — its effect and its reported cursor
// both land — and a frame the decoder already buffered behind it is left for
// the next coordinator, which resumes the stream at the cursor this one
// stored. The caller's next act is to let the session's block stream go; a
// frame applied after that would report its cursor with only half its effect
// stored (a start whose ledger entry is written and whose block never opens),
// and the next coordinator, resuming past it, would never open that block.
// The wait is for the frame, not for the pump's exit: a carrier whose blocked
// read a Close does not interrupt (a socketpair descriptor) would otherwise
// hold the handover until the shell spoke again. It is outside the once,
// because the pump's own end may run lose, which shares it. Never call Detach
// from the pump's own goroutine — nothing does: the callers are the
// registry's Close and the re-adopt's lease refusal.
func (a *Adapter) Detach() error {
	a.loss.Do(func() {
		a.log.Info("lifecycle channel detached for handover",
			"transport", a.id, "lane", a.lane, "domain", a.domain)
		a.stopHelloTimer()
		a.mu.Lock()
		a.closed = true
		a.mu.Unlock()
		_ = a.conn.Close()
	})
	a.applying.Lock()
	//nolint:staticcheck // an empty critical section: the wait for the frame in flight IS the point
	a.applying.Unlock()
	return nil
}

// detached reports whether the leg has been handed over (or otherwise ended):
// the pump applies no frame once it is.
func (a *Adapter) detached() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed
}

// lose is the single loss path, executed once: say which caller fired,
// report the cause, notify the kernel, mark the adapter closed, and close
// the descriptor so the pump unblocks. Idempotent under concurrent callers
// (pump EOF, pump read error, hello timeout, explicit Close) — the FIRST
// cause wins, which is the one that actually ended the channel.
//
// The log line is not decoration. All three failure paths converge here, and
// while this function was silent a degraded session left no trace anywhere:
// twenty-two seconds of one on the owner's machine produced zero diagnostic
// lines, in the product or the log (nocx-dvql). The cause is what
// distinguishes "the shell never answered" from "the shell went away", and
// those need different fixes.
func (a *Adapter) lose(cause LossCause) {
	a.loss.Do(func() {
		a.mu.Lock()
		closedBy := a.closedBy
		a.mu.Unlock()
		loss := Loss{Cause: cause, ClosedBy: closedBy}
		a.log.Info("lifecycle channel lost",
			"cause", string(cause), "transport", a.id, "lane", a.lane, "domain", a.domain,
			"closed_by", closedBy)
		// Before TransportLost: that call publishes the kernel's own facts
		// synchronously, and a consumer watching both must not see the fact
		// before the cause that explains it.
		if a.report != nil {
			a.report(a.lane, loss)
		}
		a.stopHelloTimer()
		if err := a.kernel.TransportLost(a.id); err != nil {
			a.log.Warn("lifecycle transport lost notification failed", "error", err)
		}
		a.mu.Lock()
		a.closed = true
		a.mu.Unlock()
		_ = a.conn.Close()
	})
}

// BeginSetup starts the configured setup budget immediately before spawn.
// Construction must precede spawn to mint its identity, but tool preparation
// between those acts is not time a shell has been given to start.
func (a *Adapter) BeginSetup() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.setupTimeout <= 0 || a.timer != nil || a.closed || a.handshakeDone || a.helloStarted {
		return
	}
	a.armHandshakeTimerLocked(a.setupTimeout)
}

// ObserveShellOutput is the first PTY byte, not a protocol sniff. The
// helper forwards PTY reads only after bootstrapDone, so the shell has had
// the terminal by this point. A silent setup stays bounded by its own timer;
// a banner without a hello gets the ordinary hello budget. Either phase ends
// on accept. The adapter alone owns the deadline and its cancellation.
func (a *Adapter) ObserveShellOutput() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.handshakeDone || a.helloStarted {
		return
	}
	a.helloStarted = true
	a.armHandshakeTimerLocked(a.helloTimeout)
}

func (a *Adapter) armHandshakeTimer(d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.armHandshakeTimerLocked(d)
}

func (a *Adapter) armHandshakeTimerLocked(d time.Duration) {
	if a.timer != nil {
		a.timer.Stop()
	}
	a.timerEpoch++
	epoch := a.timerEpoch
	a.timer = time.AfterFunc(d, func() {
		a.mu.Lock()
		if a.closed || a.handshakeDone || a.timerEpoch != epoch {
			a.mu.Unlock()
			return
		}
		// Claim expiry under the same lock as a phase change or accept.
		// A stopped setup callback can never end the newer hello interval.
		a.handshakeDone = true
		a.handshakeExpired = true
		a.mu.Unlock()
		a.lose(LossHelloTimeout)
	})
}

func (a *Adapter) stopHelloTimer() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopHelloTimerLocked()
}

func (a *Adapter) stopHelloTimerLocked() {
	a.handshakeDone = true
	a.timerEpoch++
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
}

// reportGap is the codec's gap sink: every skipped garbage region reaches
// the kernel so the desync budgets are enforced in one place (protocol §6).
// NotifyGap rejects regions for domains that are not live (e.g. garbage
// before the handshake); those are expected and ignored.
func (a *Adapter) reportGap(bytes, frames int) {
	if err := a.kernel.NotifyGap(a.id, a.domain, bytes, frames); err != nil {
		a.log.Debug("lifecycle gap notification rejected",
			"domain", a.domain, "bytes", bytes, "frames", frames, "error", err)
	}
}

// pump moves inbound envelopes and loss into the kernel until the stream
// ends. It is the sole reader of the descriptor.
func (a *Adapter) pump() {
	defer close(a.pumpDone)
	defer func() { _ = a.conn.Close() }()
	for {
		env, err := a.dec.ReadFrame()
		if err == nil {
			a.applying.Lock()
			if a.detached() {
				// Handed over: this frame, even one the decoder already
				// holds, is the next coordinator's to apply (see Detach).
				a.applying.Unlock()
				return
			}
			ierr, serr := a.applyFrame(env)
			if errors.Is(serr, ErrFrameLeftForNext) {
				a.leaveForNext(env.Event.Kind)
				a.applying.Unlock()
				return
			}
			if serr != nil {
				a.halt(serr)
				a.applying.Unlock()
				return
			}
			a.applying.Unlock()
			if ierr != nil {
				// Quarantine (a Desynchronized domain), a rejected
				// candidate, an illegal event: the kernel mutates nothing
				// and this adapter records nothing but the fact.
				a.log.Debug("lifecycle envelope rejected",
					"domain", env.Domain, "kind", env.Event.Kind, "error", ierr)
				continue
			}
			// The hello bound is NOT stopped here: the accept is gated on
			// the renderer's acknowledgement (decision 9) and may be
			// flushed later, so the timer keeps bounding the whole
			// handshake and stops only in Send, when the accept actually
			// goes out.
			//
			// Which is why the ACCEPTED envelope is said as well as the
			// rejected one (nocx-n14oo.8): between an ingest that succeeded
			// and an accept that never went out lies the whole of decision
			// 9, and while only the rejection was logged, "the kernel took
			// the hello and is waiting on a renderer" was indistinguishable
			// from "no envelope ever arrived".
			a.log.Debug("lifecycle envelope ingested",
				"domain", env.Domain, "kind", env.Event.Kind,
				"after_ms", time.Since(a.openedAt).Milliseconds())
			continue
		}
		switch {
		case errors.Is(err, io.EOF):
			// The shell closed its end. A clean exit sends domain_closed
			// first (stream ordering guarantees it precedes EOF); the
			// kernel's read model is the authority on whether the domain
			// ended.
			a.endOfStream()
			return
		case errors.Is(err, lifecyclecodec.ErrScanBudgetExhausted):
			// The kernel revoked the domain (the final gap report crossed
			// a budget). Drain the socket so the shell never blocks on a
			// full buffer; the end-of-stream policy applies when it closes.
			_, _ = io.Copy(io.Discard, a.conn)
			a.endOfStream()
			return
		default:
			if a.detached() {
				// The handover closed the carrier under the read: its echo,
				// not a transport that broke.
				return
			}
			// A read error: the transport broke.
			a.log.Warn("lifecycle transport read error", "error", err)
			a.lose(LossReadError)
			return
		}
	}
}

// applyFrame ingests one frame inside its scope: ingestErr is the kernel's
// verdict on the frame, storeErr says its effect could not be stored.
func (a *Adapter) applyFrame(env lifecycle.Envelope) (ingestErr, storeErr error) {
	apply := func(ctx context.Context) {
		// The carrier owns the FIFO lane, not the untrusted envelope. A
		// mismatched frame is consumed without entering another lane's turn.
		if env.Lane != a.lane {
			ingestErr = lifecycle.ErrWrongLane
			return
		}
		ingestErr = a.kernel.Ingest(ctx, a.id, env)
	}
	frame := func(ctx context.Context) error {
		if a.scope == nil {
			apply(ctx)
			return nil
		}
		return a.scope(ctx, a.dec.Consumed(), env.Event.Kind, apply)
	}
	if a.order == nil {
		storeErr = frame(a.frameCtx)
		return ingestErr, storeErr
	}
	entered := false
	storeErr = a.order.OrderLifecycleFrame(a.frameCtx, a.lane, func(ctx context.Context) error {
		entered = true
		return frame(ctx)
	})
	if !entered && errors.Is(storeErr, context.Canceled) {
		return nil, ErrFrameLeftForNext
	}
	return ingestErr, storeErr
}

// leaveForNext ends the leg without applying the frame in hand, because the
// coordinator is stopping (ErrFrameLeftForNext): a handover, said at info and
// reported to nobody. Called on the pump with applying held.
func (a *Adapter) leaveForNext(kind lifecycle.EventKind) {
	a.loss.Do(func() {
		a.log.Info("lifecycle channel left for the next coordinator: this one is stopping, and the frame in hand is not applied",
			"transport", a.id, "lane", a.lane, "domain", a.domain, "kind", kind)
		a.stopHelloTimer()
		a.mu.Lock()
		a.closed = true
		a.mu.Unlock()
		_ = a.conn.Close()
	})
}

// halt ends the leg after a frame whose effect could not be stored
// (FrameScope): as a handover does — the carrier closed, the kernel not told
// the transport was lost, since nothing about the shell's channel failed —
// so the frame and everything after it are the next coordinator's to apply.
// Called on the pump with applying held.
func (a *Adapter) halt(cause error) {
	a.loss.Do(func() {
		a.log.Error("lifecycle channel halted: a frame's effect could not be stored, so this coordinator applies nothing more and the next one resumes before it",
			"transport", a.id, "lane", a.lane, "domain", a.domain, "error", cause)
		// The pane says so (AGENTS.md: a soft degrade is visible in the
		// product): its channel is gone for this coordinator.
		if a.report != nil {
			a.report(a.lane, Loss{Cause: LossStoreRefused})
		}
		a.stopHelloTimer()
		a.mu.Lock()
		a.closed = true
		a.mu.Unlock()
		_ = a.conn.Close()
	})
}

// endOfStream applies the end-of-stream policy: a domain the shell already
// closed (domain_closed, or a revoked one) ends cleanly; a domain that is
// still live lost its speaker without saying goodbye, so the kernel marks it
// Lost and its open attempts unknown (protocol §12).
func (a *Adapter) endOfStream() {
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if closed {
		// This leg already ended here — an orderly detach or a loss. The
		// EOF is its echo, and the policy ran with the ending.
		a.log.Info("lifecycle transport ended after the leg was already accounted for", "domain", a.domain)
		return
	}
	d, ok := a.kernel.Domain(a.domain)
	if ok {
		switch d.State {
		case lifecycle.DomainClosed, lifecycle.DomainLost:
			// Clean only in the sense that the loss is already accounted
			// for: DomainClosed is the shell saying goodbye, and DomainLost
			// means lose() already ran and already named its cause. That
			// second half used to be a lie by omission — lose() said
			// nothing, so this was the only line and it read as a clean
			// exit for a channel that had just been lost.
			a.log.Info("lifecycle transport ended with the domain already accounted for",
				"domain", a.domain, "state", d.State)
			a.mu.Lock()
			a.closed = true
			a.mu.Unlock()
			return
		}
	}
	a.log.Info("lifecycle transport ended with a live domain; marking lost", "domain", a.domain)
	a.lose(LossEndOfStream)
}

var randReader io.Reader = rand.Reader

// randHex mints this adapter's transport and lane IDENTIFIERS. Neither is an
// authenticator, so a zero value lets nobody in — but the kernel tells one
// transport's domains from another's by exactly this value (the binding check
// is an equality; a mismatch is ErrWrongTransport). With every adapter
// carrying the same pair, two local sessions share a lane and each
// authenticates against the other's domains. The identical function in
// internal/lifecycleremote had the identical hole; both are refusals now
// (nocx-s16k8).
func randHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(randReader, b); err != nil {
		return "", fmt.Errorf("lifecyclechannel: the randomness source failed; no identifier was minted: %w", err)
	}
	return hex.EncodeToString(b), nil
}
