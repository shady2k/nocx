package app

// The composition root's carriage for the open order (design §5.2,
// nocx-oalo1.8.3).
//
// internal/panedriver decides WHAT the order does — channel 1, the pause, the
// fallback, the quiet swap. This file is the half that can actually open a
// shell: two spawns through this machine's helper over one connection, the
// readiness of the integrated one out of the lifecycle kernel, and the end of a
// candidate on both sides.
//
// # What is deliberately inherited rather than rebuilt
//
// The spawn itself is hostedSpawn.run, the same three acts every hosted pane
// has always gone through (spawn, attach, adopt), so a candidate is a real
// helper session with a real attachment and a real registry entry — the loser
// is ended, never left behind. Readiness is the lifecycle kernel's prompt_ready
// (ADR-0024 §3), carried out of the cursor by hostedSpawn.promptReady, so no
// byte is ever read to decide it (AD-6). A channel refusal is classified by the
// helper's own refusal code, which is probeoutcome's class one process out.
//
// # The hidden candidate is not a session the renderer knows
//
// Adopting into the pane is Show, and Show is the only act that publishes a
// session id. Until then the candidate rides the same helper connection and the
// same lifecycle lane as any shell, and the pane has no name for it (AD-7).

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/lifecyclechannel"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
)

// paneOrderCarrier is one pane's open order over this machine's helper.
// sessionBinder is the store's narrow view of ONE binding (design §5.2,
// nocx-oalo1.8.3): record the session a spawn produced while ending the claim
// it was asked under, move the pane to the shell the order chose, and remove a
// row the teardown has closed. content stays the single writer of the rows and
// panedriver the single owner of the race; this interface is only how the
// composition root's carrier reaches those two decisions without re-deriving
// either.
type sessionBinder interface {
	BindSpawnedSession(ctx context.Context, sess content.Session, claim string) error
	SwapSessionPane(ctx context.Context, paneID, fromID, toID string) error
	DeleteSession(ctx context.Context, id string) error
}

type paneOrderCarrier struct {
	opener *localHelperOpener
	driver *panedriver.Driver
	cfg    session.Config
	// ctx is the open's exchange without its cancellation: a quiet swap runs
	// after the request that ordered it has gone (AD-9), and the store write
	// must still land.
	ctx context.Context
	// binder is the store seam above. Nil is an order with no store, which
	// records nothing and shows what it can.
	binder sessionBinder
	// integrated and plain are the same seam with one difference that matters:
	// the plain one carries no lifecycle kernel, because a raw login shell has
	// no accepted domain to prove.
	integrated hostedSpawn
	plain      hostedSpawn
	// integratedOpen and plainOpen are the far route's carriers (ALX-2174).
	// The far helper's shell has its own attach, adoption and lifecycle, and
	// this machine's helper supplies the plain shell; neither is spawn.run on
	// the local carrier. Nil keeps the local script/raw arms above.
	integratedOpen func(ctx context.Context, shell *orderedShell) (transport.HostedSessionOpen, error)
	plainOpen      func(ctx context.Context) (transport.HostedSessionOpen, error)

	mu               sync.Mutex
	integratedParams proto.SSHSpawnParams
	plainParams      proto.SSHSpawnParams
	// integrationReason is a coordinator-side refusal decided during the race
	// (the approved install met a different host). It rides the open's result
	// exactly as it did before the order existed.
	integrationReason ssh.RefusalReason

	connectionID string
	generation   uint64

	// plainBound closes when the transport has ACCEPTED the first shown
	// shell. The order's delayed half waits on it before it may swap a proved
	// candidate in: until the open answer is committed and the transport has
	// installed the shell's machinery, a swap would move a pane onto a session
	// nothing can serve, and it would also close the shell the open is about
	// to return (nocx-oalo1.8.8).
	plainBound chan struct{}
	boundOnce  sync.Once
	// firstSID is the first shell the order answered with, and acceptOnce
	// makes its publication one act no matter how many callers ask.
	firstSID   string
	acceptOnce sync.Once
}

var _ panedriver.OrderCarrier = (*paneOrderCarrier)(nil)

func (c *paneOrderCarrier) Integrated(ctx context.Context) (panedriver.Candidate, error) {
	c.mu.Lock()
	params := c.integratedParams
	open := c.integratedOpen
	c.mu.Unlock()
	shell := newOrderedShell()
	shell.proven = true
	shell.claim = string(params.IdempotencyKey)
	if open != nil {
		// THE FAR HELPER'S CARRIER. Its proof and its loss are wired into the
		// cursor the spawn builds, so this call only starts the leg and keeps
		// the candidate's lifetime.
		hosted, err := open(ctx, shell)
		if err != nil {
			if farIntegrationFatal(err) {
				return nil, &panedriver.FatalError{Err: err}
			}
			return nil, err
		}
		shell.claim = hosted.Claim
		shell.res = hostedSpawnResult{Session: hosted.Session, Hosted: &hosted, Claim: hosted.Claim}
		if hosted.StartLifecycle != nil {
			hosted.StartLifecycle()
		}
		go shell.watchSession()
		return shell, nil
	}
	spawn := c.integrated
	// READINESS AND LOSS ARE PER CANDIDATE, not per connection: two channels
	// on one connection have two lifecycle legs, and the one that matters is
	// the one being raced.
	spawn.promptReady = shell.proved
	spawn.lifecycleLoss = func(loss lifecyclechannel.Loss) {
		// failedWith drops it by itself when the domain has already proved
		// itself; a later loss is the shown shell's integration and belongs to
		// the integration axis, not to this race.
		shell.failedWith(fmt.Errorf("the accepted domain was lost before prompt_ready: %s", loss.Cause))
	}
	// HIDDEN UNTIL SHOWN (nocx-oalo1.8.7, design §5.2): a candidate is a real
	// helper session with a real lifecycle leg, and it is NOT a session any
	// client may see or attach to until Show makes it the pane's. The registry
	// records that fact at adoption, so no second list has to be kept.
	hiddenCfg := c.cfg
	hiddenCfg.Hidden = true
	res, err := spawn.run(ctx, hiddenCfg, func(ctx context.Context, life *proto.LifecycleLaunch) (helperclient.SessionEntry, error) {
		p := params
		// THE GATE TRAVELS WITH THE LAUNCH, exactly as the single-spawn path
		// has always had it: spawnFunc receives the leg's identity and only the
		// caller knows which op carries it.
		p.Lifecycle = life
		return spawn.client.SpawnSSH(ctx, p)
	})
	if err != nil {
		return nil, c.classify(err)
	}
	shell.res = res
	// THE LEG IS PUMPED HERE, before the shell is the pane's. A hidden
	// candidate has no renderer to start it, and a bridge nobody pumped would
	// report a hello-timeout for a shell that was healthy all along.
	res.StartLifecycle()
	go shell.watchSession()
	return shell, nil
}

func (c *paneOrderCarrier) Plain(ctx context.Context) (panedriver.Candidate, error) {
	c.mu.Lock()
	params := c.plainParams
	open := c.plainOpen
	c.mu.Unlock()
	shell := newOrderedShell()
	shell.claim = string(params.IdempotencyKey)
	if open != nil {
		hosted, err := open(ctx)
		if err != nil {
			return nil, err
		}
		shell.claim = hosted.Claim
		shell.res = hostedSpawnResult{Session: hosted.Session, Hosted: &hosted, Claim: hosted.Claim}
		shell.proved()
		shell.tapInput()
		return shell, nil
	}
	spawn := c.plain
	// A HIDDEN CANDIDATE IS ONE THAT HAS NOT BEEN SHOWN, and this is the second
	// of the order's two (nocx-oalo1.8.7). The plain shell is often shown within
	// the same call — but it is still adopted by the order and published by
	// Show, so its visibility has the one owner both attempts share.
	hiddenCfg := c.cfg
	hiddenCfg.Hidden = true
	spawnPlain := func(params proto.SSHSpawnParams) (hostedSpawnResult, error) {
		return spawn.run(ctx, hiddenCfg, func(ctx context.Context, life *proto.LifecycleLaunch) (helperclient.SessionEntry, error) {
			p := params
			p.Lifecycle = life
			return spawn.client.SpawnSSH(ctx, p)
		})
	}
	res, err := spawnPlain(params)
	if err != nil && hostKeyPinMismatch(err) {
		// THE PIN IS THE CALLER'S EXPECTATION, NOT THE HOST'S DECISION. The
		// single-spawn path has always retried without it, letting the host-key
		// verdict — the coordinator's own known_hosts sheet — decide, and a
		// plain shell that met a pin refused by the far side must do the same
		// rather than turn a question into an open that never happens.
		_ = c.classify(err)
		c.mu.Lock()
		params = c.plainParams
		c.mu.Unlock()
		res, err = spawnPlain(params)
	}
	if err != nil {
		if c.isChannelRefusal(err) {
			// THE REFUSAL IS THE ORDER'S TO READ (MaxSessions): it is the one
			// error the order reacts to by closing channel 1.
			return nil, err
		}
		return nil, c.classify(err)
	}
	shell.res = res
	// A plain shell is ready when it exists: there is no acceptance to wait
	// for, and the person's keystrokes are what will prove the shell usable.
	shell.proved()
	shell.tapInput()
	return shell, nil
}

func (c *paneOrderCarrier) Show(candidate panedriver.Candidate) error {
	shell, ok := candidate.(*orderedShell)
	if !ok || shell == nil {
		return errors.New("open order: show a candidate this carrier did not open")
	}
	if c.driver == nil {
		return errors.New("open order: this open has no pane binding to show a shell on")
	}
	sid := string(shell.res.Session.ID())
	// THE SWAP IS ONE STEP WITH ONE OWNER. The driver answers whether the
	// open that started this order still owns the pane, and which session it
	// is showing now: a pane that has moved on (a reopen, a close) is not the
	// pane this shell belongs to, and the order closes the candidate instead
	// of publishing a shell onto somebody else's pane. The same answer says
	// whether this is the first shell (nothing shown yet) or a quiet swap
	// (another session is shown and this one takes its place).
	shown, current := c.driver.CurrentSession(c.cfg.PaneID, c.connectionID, c.generation)
	if !current {
		return fmt.Errorf("open order: the pane %s is no longer bound to this open", c.cfg.PaneID)
	}
	// THE FIRST SHOWN SHELL IS ADOPTED HERE AND PUBLISHED ELSEWHERE. Its
	// publication waits for the transport's acceptance (AcceptFirst), because
	// a registry that names a session before the open answer is committed is
	// a session a client may attach to while the open that made it is still
	// deciding not to return it (nocx-oalo1.8.8). A fast integrated win takes
	// this branch too, so both outcomes of the race are revealed by the same
	// act.
	if shown == "" {
		c.driver.AdoptSession(c.cfg.PaneID, c.connectionID,
			sid, string(shell.res.Session.Identity().InstanceID), c.generation)
		return nil
	}
	if shown == sid {
		// A candidate that is already the pane's shell has nothing to move.
		return nil
	}
	// THE QUIET SWAP IS ONE COMMIT AND THE TRANSPORT OWNS IT (design §5.2;
	// nocx-oalo1.8.8). The winner was never the answer to an `open`, so the
	// transport must install its receiver, pump, monitor, lane and axis
	// BEFORE anything publishes the id — and the store's move, the driver's
	// adoption and the publication must be one transaction, or a pane this
	// process cannot serve outlives a refusal.
	//
	// The proof fact travels on the COPY: the opener converts it into the
	// integration axis, and a conversion that read the stale value would
	// register `starting` for a shell that proved itself before the swap. A
	// carrier with no opener is a test that wired no transport, and then the
	// driver's own commit is all there is to do.
	proven := shell.proven
	if c.opener == nil {
		emit, ok, err := c.driver.CommitSwap(c.cfg.PaneID, c.connectionID, c.generation,
			shown, sid, string(shell.res.Session.Identity().InstanceID), nil)
		if err != nil {
			return fmt.Errorf("open order: move pane %s to the proved shell: %w", c.cfg.PaneID, err)
		}
		if !ok {
			return fmt.Errorf("open order: the pane %s is no longer bound to this open", c.cfg.PaneID)
		}
		emit()
		return nil
	}
	res := shell.res
	res.IntegrationProved = proven
	if err := c.opener.swapPaneShell(c.context(), c.cfg, session.ID(shown),
		c.connectionID, c.generation, c.commitSwap(shell, session.ID(shown), session.ID(sid)),
		c.swapStore(), c.reveal(sid), res); err != nil {
		return fmt.Errorf("open order: hand the proved shell on pane %s to the transport: %w",
			c.cfg.PaneID, err)
	}
	return nil
}

// commitSwap is the driver's conditional commit, closed over the binding this
// order raced under. The transport runs the store transaction inside it.
func (c *paneOrderCarrier) commitSwap(shell *orderedShell, shown, to session.ID) func(func() error) (func(), bool, error) {
	if c.driver == nil {
		return nil
	}
	instanceID := ""
	if shell != nil && shell.res.Session != nil {
		instanceID = string(shell.res.Session.Identity().InstanceID)
	}
	return func(run func() error) (func(), bool, error) {
		return c.driver.CommitSwap(c.cfg.PaneID, c.connectionID, c.generation,
			string(shown), string(to), instanceID, run)
	}
}

// swapStore is the store's half of a quiet swap, or nil for a carrier wired
// without one. It is a callback because the transport runs it INSIDE the one
// commit: a transaction that ran outside the fence could move a pane this
// process had already stopped serving.
func (c *paneOrderCarrier) swapStore() func(context.Context, string, string, string) error {
	if c.binder == nil {
		return nil
	}
	return func(ctx context.Context, paneID, fromID, toID string) error {
		return c.binder.SwapSessionPane(ctx, paneID, fromID, toID)
	}
}

// reveal publishes the swapped shell. It runs under the transport's pane fence
// and BEFORE the driver's snapshot is emitted, so the observation that names
// the new shell never arrives ahead of the session it names.
func (c *paneOrderCarrier) reveal(sid string) func() error {
	if c.opener == nil || c.opener.registry == nil {
		return nil
	}
	return func() error { return c.publish(sid) }
}

// PlainBound is the order's InitialBinding. It closes when the transport has
// accepted the first shown shell; see the field's comment.
func (c *paneOrderCarrier) PlainBound() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.plainBound == nil {
		c.plainBound = make(chan struct{})
	}
	return c.plainBound
}

// AcceptFirst is the transport's acceptance of the first shown shell: it
// publishes the winner and opens the order's first-bind barrier. It is
// idempotent because both open paths call it once and a retry must not publish
// twice.
func (c *paneOrderCarrier) AcceptFirst() error {
	var err error
	c.acceptOnce.Do(func() {
		if c.firstSID != "" {
			err = c.publish(c.firstSID)
		}
		c.mu.Lock()
		if c.plainBound == nil {
			c.plainBound = make(chan struct{})
		}
		bound := c.plainBound
		c.mu.Unlock()
		c.boundOnce.Do(func() { close(bound) })
	})
	return err
}

// publish makes the shell Show has just adopted a session every client-facing
// surface may see (nocx-oalo1.8.7). An opener with no registry is a test that
// wired no product and has nothing to publish to; a registry that no longer
// holds the id answers so, and the order treats that as a failed show rather
// than leaving an invisible shell somebody believes is on screen.
func (c *paneOrderCarrier) publish(sid string) error {
	if c.opener == nil || c.opener.registry == nil {
		return nil
	}
	return c.opener.registry.Publish(session.ID(sid))
}

// context is the open's exchange without its cancellation, or a background
// one when the carrier was built without it (a test).
func (c *paneOrderCarrier) context() context.Context {
	if c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

func (c *paneOrderCarrier) Close(_ context.Context, candidate panedriver.Candidate) error {
	shell, ok := candidate.(*orderedShell)
	if !ok || shell == nil {
		return errors.New("open order: close a candidate this carrier did not open")
	}
	shell.end()
	if c.opener == nil || c.opener.registry == nil || shell.res.Session == nil {
		return nil
	}
	// THE FAR SIDE'S RELEASE IS THE CHANNEL'S OWN END (C21). EndSession reaches
	// the helper's close-session op, which ends the shell's process and removes
	// its row; for an ssh channel that means the far side answered the channel
	// close, which is the observable the order waits for and not a delay. A
	// later open on the same connection pays the pool's release barrier as
	// always (internal/ssh's newSession), so a release that raced this close is
	// answered by the far side rather than assumed.
	sid := shell.res.Session.ID()
	if err := c.opener.registry.EndSession(sid); err != nil {
		return fmt.Errorf("end the %s candidate: %w", sid, err)
	}
	// THE FAR CANDIDATE'S OWN CARRIER GOES WITH IT. Its lane, tools and client
	// belong to this shell alone; the serving lease other panes share is not
	// touched (ALX-2174).
	if shell.res.Hosted != nil {
		if shell.res.Hosted.AbortLifecycle != nil {
			shell.res.Hosted.AbortLifecycle()
		}
		if shell.res.Hosted.AbortCarrier != nil {
			shell.res.Hosted.AbortCarrier()
		}
	}
	// THE ROW GOES WITH THE CONFIRMED END. A hidden candidate or a replaced
	// plain shell has no pane and nobody who will ever show it, so its restore
	// key is removed once the far side has confirmed the channel is gone —
	// never before, or a close that failed would leave a live shell with no
	// row reconciling can find. Entries keep their rows (ON DELETE SET NULL),
	// so the closed history survives this.
	if c.binder != nil {
		if derr := c.binder.DeleteSession(c.context(), string(sid)); derr != nil {
			// The end is confirmed and the row is now only stale: the age
			// sweep and reconciliation both judge a row with no live shell,
			// so a failed delete is reported and not retried here.
			return fmt.Errorf("remove the %s candidate's restore key: %w", sid, derr)
		}
	}
	return nil
}

func (c *paneOrderCarrier) Refused(err error) bool { return c.isChannelRefusal(err) }

// CloseUnproven retires a candidate that did not prove itself, atomically with
// the proof it races (design §5.2; nocx-oalo1.8.8).
//
// THE TWO OUTCOMES ARE ONE INSTANT. The order asks this when the far side
// refused the plain channel and the candidate's slot stands in the way: a
// candidate that proved before the question must NOT be closed, because it is
// the shell the pane should be shown, and a check made before a close that then
// waited on the far side would leave a window in which the proof arrives and is
// thrown away. The retirement is recorded under the same lock as the proof, and
// only a candidate that wins that race is closed.
func (c *paneOrderCarrier) CloseUnproven(ctx context.Context, candidate panedriver.Candidate) (bool, error) {
	shell, ok := candidate.(*orderedShell)
	if !ok || shell == nil {
		return false, errors.New("open order: close a candidate this carrier did not open")
	}
	if !shell.retire() {
		return false, nil
	}
	return true, c.Close(ctx, candidate)
}

// result answers the spawn result of the shell the order showed. The order's
// Shown carries the candidate, and this carrier is the one that made it, so the
// mapping is a type assertion and never a lookup that could disagree.
func (c *paneOrderCarrier) result(shown panedriver.Shown) hostedSpawnResult {
	shell, ok := shown.Shell.(*orderedShell)
	if !ok || shell == nil {
		return hostedSpawnResult{}
	}
	res := shell.res
	if res.Claim == "" {
		res.Claim = shell.claim
	}
	// THE ORDER ONLY SHOWS THE INTEGRATED SHELL AFTER ITS DOMAIN PROVED
	// ITSELF, so the fact is the returned channel and not a second reading.
	res.IntegrationProved = shown.Channel == panedriver.ShownIntegrated
	// THE OPEN ANSWER IS THE ONE PLACE A FIRST WINNER IS REVEALED. The
	// transport calls this once it has committed the answer and installed the
	// shell's machinery, and it closes the barrier a late proof waits on.
	c.firstSID = string(shell.res.Session.ID())
	res.AcceptFirst = c.AcceptFirst
	return res
}

// IntegrationReason is the refusal decided while the order ran.
func (c *paneOrderCarrier) IntegrationReason() ssh.RefusalReason {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.integrationReason
}

// classify turns a spawn failure into what the order must do with it.
//
// A CHANNEL REFUSAL IS NOT FATAL: it is the far side declining this channel,
// and the plain shell is the whole point of the fallback. Everything else — a
// refused credential, a host key nobody accepted, a destination this side
// cannot reach, a cancelled request — is a reason a plain shell would meet too,
// and retrying would be a second authentication against a server that has
// already answered. The one exception is the PIN: it is the caller's own
// expectation rather than the host's decision, so it is dropped and the plain
// shell is tried without it, which is the retry the single-spawn path has
// always made.
func (c *paneOrderCarrier) classify(err error) error {
	if err == nil {
		return nil
	}
	if hostKeyPinMismatch(err) {
		c.mu.Lock()
		c.integrationReason = ssh.ReasonHostKeyUnconfirmed
		c.plainParams.HostKeyFingerprint = ""
		c.plainParams.IntegrationMode = proto.SSHMode(hostmode.Raw)
		c.plainParams.Lifecycle = nil
		c.mu.Unlock()
		return err
	}
	if c.isChannelRefusal(err) {
		return err
	}
	return &panedriver.FatalError{Err: err}
}

// isChannelRefusal answers whether err is the far side refusing the session
// channel itself — MaxSessions, ordinarily, and the one case the order turns
// into "close the unproven candidate and open plain in its place".
func (c *paneOrderCarrier) isChannelRefusal(err error) bool {
	var refusal *helperclient.RefusalError
	return errors.As(err, &refusal) && refusal.Code == proto.ErrCodeChannelRefused
}

// farIntegrationFatal answers whether a far candidate's failure is one a plain
// shell would meet too: a host key nobody accepted, a refused credential, a
// consent decision the person has not given. A far helper PROCESS that timed
// out or died is not one of those, and the plain channel is exactly the shell
// that gives the person a prompt (ALX-2174).
func farIntegrationFatal(err error) bool {
	if err == nil {
		return false
	}
	if hostKeyPinMismatch(err) || definitiveAuthRejection(err) {
		return true
	}
	var knownHosts *ssh.ErrKnownHostsParse
	if errors.As(err, &knownHosts) {
		return true
	}
	var rejected *ssh.ErrAuthRejected
	if errors.As(err, &rejected) {
		return true
	}
	var ask *transport.ErrHelperConsentNeeded
	return errors.As(err, &ask)
}

// orderedShell is one candidate: a real helper-hosted shell, plus the two
// channels the order reads it through.
type orderedShell struct {
	res hostedSpawnResult

	ready  chan struct{}
	failed chan error
	typed  atomic.Bool

	proveOnce sync.Once
	endOnce   sync.Once
	ended     chan struct{}

	// proven says which channel this candidate is. It is the fact the opener
	// converts into the integration axis, and it must be read from the shell
	// that proved rather than inferred from the order's answer: a quiet swap
	// happens while the open is still watching.
	proven bool
	// claim is the idempotency key this candidate's spawn carried. The binding
	// completes this key's row, not the open's first key (ALX-2174).
	claim string
	// gate is the admission lock this shell shares with its input writers while
	// it is the pane's plain shell. It is installed on the session so the
	// transport's intent path takes the same lock the order takes.
	gate sync.Locker

	// stateMu orders "proved" against a failure or a retirement that arrives at
	// the same moment: a leg that proved itself and then lost its domain is the
	// shown shell's integration, never a candidate that failed — and a candidate
	// that proved before a retirement is never closed for a slot it no longer
	// needs.
	stateMu sync.Mutex
	provedF bool
	retired bool
}

func newOrderedShell() *orderedShell {
	return &orderedShell{
		ready:  make(chan struct{}),
		failed: make(chan error, 1),
		ended:  make(chan struct{}),
	}
}

func (s *orderedShell) Ready() <-chan struct{} { return s.ready }
func (s *orderedShell) Failed() <-chan error   { return s.failed }
func (s *orderedShell) Typed() bool            { return s.typed.Load() }

func (s *orderedShell) proved() {
	s.proveOnce.Do(func() {
		s.stateMu.Lock()
		s.provedF = true
		s.stateMu.Unlock()
		close(s.ready)
	})
}

// retire records that the order is ending this candidate for a slot the plain
// channel needs. It answers false when the proof won the same instant: that
// shell is the pane's, not the order's to close.
func (s *orderedShell) retire() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.provedF {
		return false
	}
	s.retired = true
	return true
}

// failedWith records this candidate's first failure. The second is dropped: a
// candidate has one end, and the order reads it once. A failure that arrives
// after the proof is not the candidate's at all — the shell is already the
// one the pane would show — so it is dropped there.
func (s *orderedShell) failedWith(err error) {
	s.stateMu.Lock()
	if s.provedF {
		s.stateMu.Unlock()
		return
	}
	s.stateMu.Unlock()
	select {
	case s.failed <- err:
	default:
	}
}

// end marks the candidate closed: no watcher may report a failure for a shell
// this side ended on purpose.
func (s *orderedShell) end() {
	s.endOnce.Do(func() { close(s.ended) })
}

// watchSession answers "the shell ended before it proved itself". A plain
// candidate is never watched: it is shown, and its end is the person's shell
// exiting rather than the race's answer.
func (s *orderedShell) watchSession() {
	select {
	case <-s.ended:
	case <-s.ready:
	case <-s.res.Session.Done():
		select {
		case <-s.ready:
			// THE READY CANDIDATE'S OWN END IS NOT DROPPED. A shell that
			// proved itself and exited before the person asked for it is not
			// "ready" for anybody, and the order reports that on the same
			// channel it reports every other candidate failure. failedWith
			// deliberately drops a failure after the proof because that is the
			// SHOWN shell's integration loss; this is the hidden shell's end,
			// and it has no other reporter.
			s.reportAfterReady(errors.New("the proved shell ended before it was shown"))
		default:
			s.failedWith(errors.New("the shell ended before its integration proved itself"))
		}
	}
}

// reportAfterReady sends an end that happened AFTER this candidate proved
// itself. It bypasses the proof guard on purpose; see watchSession.
func (s *orderedShell) reportAfterReady(err error) {
	select {
	case s.failed <- err:
	default:
	}
}

// tapInput counts what actually reached the plain shell. The session is the one
// owner of "a byte went to this terminal" (internal/session's input tap), so a
// resize — control, not input — cannot make the order keep a shell the person
// never typed into.
func (s *orderedShell) tapInput() {
	// ONE LOCK ORDERS ADMISSION AGAINST THE SWAP (nocx-oalo1.8.8). The writer
	// holds it from before the byte is written until the tap has recorded it;
	// the order holds it from before Typed is read until the replaced shell is
	// closed. Installing it HERE is what makes both sides one lock: the
	// transport reaches the same mutex through the session's InputGate.
	gate := &sync.Mutex{}
	s.gate = gate
	if gated, ok := s.res.Session.(interface{ SetInputGate(sync.Locker) }); ok {
		gated.SetInputGate(gate)
	}
	tapper, ok := s.res.Session.(interface{ SetInputTap(func(int)) })
	if !ok {
		return
	}
	tapper.SetInputTap(func(n int) {
		if n > 0 {
			s.typed.Store(true)
		}
	})
}

// InputGate is the GatedCandidate half: the lock the order and the input writer
// share, or nil for a shell nothing may type into yet.
func (s *orderedShell) InputGate() sync.Locker { return s.gate }
