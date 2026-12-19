package panedriver

// The open order (design §5.2, nocx-oalo1.8.3).
//
// One pane, two ways to give it a shell. Channel 1 is the INTEGRATED attempt:
// the far side's helper if it is already installed, or the script carrier —
// never an install, because installation left the open path in nocx-oalo1.8.2
// and an upload must not stand between a person and a prompt. Channel 2 is a
// plain shell, opened only when channel 1 has not proved itself before the
// pause expires.
//
// # What "proves itself" means, and why this package cannot decide it
//
// The accepted domain reaching prompt_ready, past HELLO and ACCEPT (ADR-0024
// §3), is the only proof. It arrives from the lifecycle kernel, never from the
// byte stream: reading a prompt out of the terminal is the thing AD-6 forbids,
// and a marker in the output is exactly what a hostile program can print. So
// the carrier turns the kernel's fact into a closed channel and this file never
// looks at a byte.
//
// # Why the machine lives here
//
// internal/panedriver may not import internal/ssh, x/crypto, transport, app or
// the resolver (§5.1.1, C19/C20); its own snapshot is the only thing it
// produces, and the composition root adapts that to the wire. The order is the
// same kind of fact: which shell a pane is shown, and what became of the other
// attempt. It is tested against an in-memory carrier with no ssh anywhere in
// the graph, which is what makes every branch of the order assertable without
// a server.
//
// # One visible shell at a time (AD-7)
//
// The candidate that has not been shown holds no pane: the renderer is never
// told its session, and this package publishes only the attempt. When the
// integrated shell proves itself after the fallback, the swap is a new session
// on the pane (the renderer's own rebind) and the plain shell is closed — but
// only if no byte of the person's input ever reached it. A person who typed
// keeps typing; the head says the integrated shell is ready and a new shell
// waits for an explicit request.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/hostconn"
)

// DefaultOpenPause is how long channel 1 has to prove itself before the plain
// shell is shown (design §5.2: "tuned from stage records"). It is exported so
// the composition root can state it once and a test can substitute a value
// without inventing a second default.
const DefaultOpenPause = 3 * time.Second

// The attempt's vocabulary, once. These are the wire's own closed sets
// (contracts/pane.connection.schema.json's attempt object); naming them here
// keeps a typo from travelling to a renderer that would refuse the frame.
const (
	ShownNone       = "none"
	ShownIntegrated = "integrated"
	ShownPlain      = "plain"

	CandidateNone   = "none"
	CandidateTrying = "trying"
	CandidateReady  = "ready"
	CandidateFailed = "failed"
)

// Clock is the order's only source of time.
//
// It is hostconn's interface rather than a second copy: the supervisor already
// owns "time is injected, a test waits on an observable", and a second clock
// would be a second answer to what an interval is (design §10). The alias
// costs nothing at a call site — hostconn.RealClock in production,
// hostconntest.Clock in a test — and it keeps this package free of any timer
// it cannot hand to a test.
type Clock = hostconn.Clock

// Candidate is one shell channel the order may race. It says only what the
// order needs to know; who opened it, over what transport, and which session it
// became are the carrier's business.
type Candidate interface {
	// Ready closes when this shell may be shown. An integrated candidate
	// closes it on the accepted domain's prompt_ready; a plain candidate is
	// ready the moment its channel exists.
	Ready() <-chan struct{}
	// Failed receives this candidate's failure once. It must be buffered so a
	// failure that lands while nobody selects is not lost, and it is read at
	// most once by the order: a shell that failed as a candidate has no second
	// meaning.
	Failed() <-chan error
	// Typed reports whether any byte of the person's input has been released
	// to this shell. A resize is control, not input, and does not count.
	Typed() bool
}

// OrderCarrier opens the two channels the order races and carries out what the
// order decides. The composition root implements it over the helper; the tests
// implement it in memory.
type OrderCarrier interface {
	// Integrated starts channel 1: the installed helper, or the script
	// carrier. It NEVER installs anything. Returning an error means the
	// channel never existed; a candidate that exists and then fails says so
	// on Failed.
	Integrated(ctx context.Context) (Candidate, error)
	// Plain starts channel 2: one plain login shell.
	Plain(ctx context.Context) (Candidate, error)
	// Show makes a candidate the pane's shell. It is the swap, and the
	// renderer's half is a rebind onto the session the candidate became.
	Show(candidate Candidate) error
	// Close ends a candidate and answers once the far side has confirmed the
	// channel is gone (C21's observable, never a delay). A shell that has
	// already proved itself is not the order's to close.
	Close(ctx context.Context, candidate Candidate) error
	// Refused reports whether err is the far side declining to grant a
	// session channel at all — MaxSessions, ordinarily, because the unproven
	// integrated candidate holds the last one. It is the one failure the
	// order reacts to by closing that candidate and opening plain in its
	// place.
	Refused(err error) bool
}

// UnprovenCloser atomically orders candidate proof against retirement for a
// refused plain channel. A false result means the candidate proved first.
type UnprovenCloser interface {
	CloseUnproven(context.Context, Candidate) (bool, error)
}

// FatalError marks a channel-1 failure the order must not fall back from: the
// reason a plain shell would meet too (a refused credential, a host key nobody
// accepted, a destination this side cannot reach). A fallback from one of those
// is a second authentication against a server that has already said no.
type FatalError struct{ Err error }

// Error is the cause's own sentence.
func (e *FatalError) Error() string { return e.Err.Error() }

// Unwrap reaches the cause.
func (e *FatalError) Unwrap() error { return e.Err }

// NoChannelError is the order's answer when the far side granted no session
// channel at all: channel 1 was closed and the plain shell in its place was
// refused too. Refusal carries the server's own words, which is what the
// person is shown and what a Reconnect retries.
type NoChannelError struct {
	Refusal error
	// Cause is the channel-1 failure that made the plain attempt necessary,
	// when there was one. It is context, never a second refusal.
	Cause error
}

// Error names the state and the server's refusal.
func (e *NoChannelError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("the far side granted no session channel: %v (after %v)", e.Refusal, e.Cause)
	}
	return fmt.Sprintf("the far side granted no session channel: %v", e.Refusal)
}

// Unwrap reaches the server's refusal.
func (e *NoChannelError) Unwrap() error { return e.Refusal }

// ErrPaneGone is the order's end when the pane it was racing for left the
// layout. It is not a failure of a channel: there is nobody to show one to.
var ErrPaneGone = errors.New("panedriver: the pane left before the open order finished")

// Shown is what the order answered first: which shell the pane is shown, and
// the candidate that became it. The caller reads the session off the candidate
// it supplied.
type Shown struct {
	// Channel is ShownIntegrated or ShownPlain.
	Channel string
	// Shell is the candidate that was shown.
	Shell Candidate
}

// GatedCandidate is a candidate whose shell admits the person's input through
// a lock the order can share.
//
// INPUT ADMISSION AND THE SWAP DECISION ARE ONE CRITICAL SECTION (nocx-oalo1.8.8).
// The helper writes an intent's bytes before its reply lands, so Typed() still
// reads false in that window; without the gate the order closes a shell the
// person's input was released to. The gate also keeps a new byte from slipping
// between the Typed read and the close. The writer holds it from BEFORE the
// byte is written until the byte is recorded; the order holds it from before
// Typed is read until the replaced shell is closed. A candidate that does not
// implement this interface — a test carrier, or a shell no client may type into
// yet — has no such input to order.
type GatedCandidate interface {
	Candidate
	InputGate() sync.Locker
}

// InitialBinding is the composition root's statement that the plain shell the
// order answered first has actually been bound to its pane.
//
// THE ORDER ANSWERS BEFORE THE BINDING EXISTS (nocx-oalo1.8.8). Run returns the
// plain shell; the caller then adopts it in the driver and writes its row. A
// prompt_ready that lands in that interval must not be acted on: Show would see
// no shown session and treat the candidate as the pane's first shell, and the
// close would take out the shell the open is about to return. A carrier that
// implements this interface says when the binding is complete; a carrier
// without one has no late candidate behind a plain shell to order.
type InitialBinding interface {
	// PlainBound closes once the first shown shell is bound to its pane.
	PlainBound() <-chan struct{}
}

// Order is one pane's open order. It is used once.
type Order struct {
	carrier  OrderCarrier
	clock    Clock
	pause    time.Duration
	lifetime context.Context
	publish  func(Attempt)
	fixed    bool

	signInOnce sync.Once
	signIn     chan struct{}

	// The driver closes this channel once to accept a ready candidate.
	switchToBlocks chan struct{}
}

// NewOrder builds one pane's open order.
//
// lifetime is the PANE's, not the open request's: the order keeps watching
// channel 1 after the plain shell is shown, and a swapped shell may arrive long
// after the open's caller has gone. signIn is SignIn, which the caller runs when
// the transport has finished signing in — the pause does not begin before that,
// so a person answering a password prompt never spends it.
func NewOrder(carrier OrderCarrier, clock Clock, pause time.Duration, lifetime context.Context, publish func(Attempt)) *Order {
	if clock == nil {
		clock = hostconn.RealClock{}
	}
	if pause <= 0 {
		pause = DefaultOpenPause
	}
	if lifetime == nil {
		lifetime = context.Background()
	}
	if publish == nil {
		publish = func(Attempt) {}
	}
	return &Order{
		carrier:        carrier,
		clock:          clock,
		pause:          pause,
		lifetime:       lifetime,
		publish:        publish,
		signIn:         make(chan struct{}),
		switchToBlocks: make(chan struct{}),
	}
}

// SignIn records that the transport has signed in. It is idempotent, and it is
// the ONLY thing that starts the pause: Run waits for it, so a person's time at
// a password prompt is not the attempt's time.
func (o *Order) SignIn() {
	o.signInOnce.Do(func() { close(o.signIn) })
}

// Run executes the order until the pane has a shell or no shell could be
// opened.
//
// The return is the FIRST shown shell. Channel 1 may still be running: when the
// fallback was plain, a goroutine keeps watching it and either swaps quietly or
// publishes that it is ready, which is design §5.2's whole delayed half. That
// goroutine ends with the pane's lifetime or with the candidate.
func (o *Order) Run(ctx context.Context) (Shown, error) {
	select {
	case <-o.signIn:
	case <-ctx.Done():
		return Shown{}, ctx.Err()
	case <-o.lifetime.Done():
		return Shown{}, ErrPaneGone
	}

	// THE ATTEMPT IS SAID BEFORE ANY CHANNEL: the pane's head is owed the fact
	// that something other than "none" is being tried, from the first moment
	// the order runs. This is also the state a fast integrated open supersedes
	// a shell later.
	o.attempt(Attempt{Shown: ShownNone, Candidate: CandidateTrying})

	pause := o.clock.After(o.pause)
	// CHANNEL 1 IS STARTED IN THE BACKGROUND SO THE PAUSE IS THE ONLY BOUND.
	// A spawn op that hangs, a far side that accepts nothing: neither may
	// extend the time before the person has a shell. The pause starts with
	// sign-in and runs whether or not channel 1 has answered by its end.
	opened := make(chan integrationOpen, 1)
	candidateCtx := ctx
	cancelCandidate := func() {}
	if o.fixed {
		candidateCtx, cancelCandidate = context.WithCancel(ctx)
		defer cancelCandidate()
	}
	go func() {
		candidate, err := o.carrier.Integrated(candidateCtx)
		opened <- integrationOpen{candidate: candidate, err: err}
	}()

	var integrated Candidate
	for {
		if integrated == nil {
			select {
			case <-ctx.Done():
				// The candidate that answers later is still closed; the wait
				// for it must not hold the answer, because a spawn that never
				// returns is exactly the case cancellation is for.
				go o.closeWhenOpened(opened)
				return Shown{}, ctx.Err()
			case <-o.lifetime.Done():
				go o.closeWhenOpened(opened)
				return Shown{}, ErrPaneGone
			case first := <-opened:
				if first.err != nil {
					return o.plainInstead(ctx, first.err, nil)
				}
				integrated = first.candidate
				continue
			case <-pause:
				return o.expired(ctx, cancelCandidate, opened, nil)
			}
		}
		select {
		case <-ctx.Done():
			o.close(integrated)
			return Shown{}, ctx.Err()
		case <-o.lifetime.Done():
			o.close(integrated)
			return Shown{}, ErrPaneGone
		case <-integrated.Ready():
			if o.fixed {
				select {
				case <-pause:
					return o.expired(ctx, cancelCandidate, opened, integrated)
				default:
				}
			}
			// Q10: a healthy host paints no raw screen and opens one channel.
			// Nothing else is asked of the carrier and nothing else is opened.
			if err := o.carrier.Show(integrated); err != nil {
				o.close(integrated)
				return o.plainInstead(ctx, err, nil)
			}
			o.attempt(Attempt{Shown: ShownIntegrated, Candidate: CandidateNone})
			return Shown{Channel: ShownIntegrated, Shell: integrated}, nil
		case err := <-integrated.Failed():
			// A candidate that failed before the pause ended is no reason to
			// keep the person waiting for the rest of it: C2 and Q7 want input
			// reaching a shown shell, and the plain one is what can take it.
			// The failed channel — which may be a living shell whose integration
			// never proved itself — does not outlive the race.
			o.close(integrated)
			return o.plainInstead(ctx, err, nil)
		case <-pause:
			return o.expired(ctx, cancelCandidate, opened, integrated)
		}
	}
}

func (o *Order) expired(ctx context.Context, cancel context.CancelFunc, opened <-chan integrationOpen, integrated Candidate) (Shown, error) {
	if !o.fixed {
		return o.fallback(ctx, opened, integrated)
	}
	cancel()
	released := make(chan error, 1)
	go func() {
		if integrated == nil {
			integrated = (<-opened).candidate
		}
		released <- o.closeCandidate(integrated)
	}()
	return o.plainInstead(ctx, errors.New("the helper shell did not become ready"), released)
}

// integrationOpen is channel 1's answer, sent once.
type integrationOpen struct {
	candidate Candidate
	err       error
}

// plainInstead shows a plain shell because channel 1 failed or could not be
// adopted before the pause ran out. The attempt says what became of channel 1,
// which is the one line the person is told (design §5.2, "attempt fails → raw
// stays, reason in one line").
func (o *Order) plainInstead(ctx context.Context, cause error, released <-chan error) (Shown, error) {
	if fatal, ok := fatalOf(cause); ok {
		o.attempt(Attempt{Shown: ShownNone, Candidate: CandidateFailed, Reason: fatal})
		return Shown{}, cause
	}
	reason := oneLine(cause)
	out, err := o.openPlain(ctx, nil, nil, released)
	if err != nil {
		return Shown{}, o.noChannel(err, cause)
	}
	if o.fixed {
		if err := o.carrier.Show(out.plain); err != nil {
			o.close(out.plain)
			return Shown{}, o.noChannel(err, cause)
		}
	}
	o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: reason})
	return Shown{Channel: ShownPlain, Shell: out.plain}, nil
}

// fallback shows a plain shell because the pause expired while channel 1 was
// still trying. integrated is channel 1 when it had already answered, nil when
// the pause beat it; in that case a goroutine keeps waiting for it so a late
// proof still becomes the quiet swap.
func (o *Order) fallback(ctx context.Context, opened <-chan integrationOpen, integrated Candidate) (Shown, error) {
	// TWO DIFFERENT REASONS WHY integrated IS NIL AT THIS POINT, and the
	// attempt must not conflate them:
	//   - it was nil on entry, so the pause beat channel 1's own answer and a
	//     spawn is still in flight — the candidate is TRYING;
	//   - openPlain closed it because the far side would not grant a second
	//     session (MaxSessions) — there is no candidate left, and the attempt
	//     says none.
	out, err := o.openPlain(ctx, opened, integrated, nil)
	if err != nil {
		switch {
		case out.candidate != nil:
			o.close(out.candidate)
		case !out.consumed && opened != nil:
			// The pause beat channel 1's own answer and no shell was shown:
			// the candidate that answers later is still this order's to close
			// (design §5.2: the hidden candidate is bounded on every exit).
			go o.closeWhenOpened(opened)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrPaneGone) {
			return Shown{}, err
		}
		return Shown{}, o.noChannel(err, nil)
	}
	if out.winner != nil {
		if serr := o.carrier.Show(out.winner); serr != nil {
			o.attempt(Attempt{Shown: ShownNone, Candidate: CandidateFailed, Reason: oneLine(serr)})
			o.close(out.winner)
			return Shown{}, serr
		}
		o.attempt(Attempt{Shown: ShownIntegrated, Candidate: CandidateNone})
		return Shown{Channel: ShownIntegrated, Shell: out.winner}, nil
	}
	plain := out.plain
	if out.closed {
		// The unproven candidate is gone and the plain shell took its slot.
		// Nothing is behind the shown shell, so `none` is the honest state —
		// the same meaning it has after a fast integrated win.
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateNone})
		return Shown{Channel: ShownPlain, Shell: plain}, nil
	}
	switch {
	case out.candidate != nil:
		// A candidate exists — answered but unproven — so it is TRYING until
		// it proves itself, fails, or the pane ends.
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateTrying})
		go o.watch(out.candidate, plain)
	case out.failure != nil:
		// Channel 1 answered with a failure while its slot was being asked
		// for; the plain shell is shown and there is nothing left behind it.
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: oneLine(out.failure)})
	case out.consumed:
		// The in-flight answer was consumed and left no candidate to watch.
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateNone})
	default:
		// The pause beat channel 1's own answer and it is still in flight.
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateTrying})
		go o.watchLate(opened, plain)
	}
	return Shown{Channel: ShownPlain, Shell: plain}, nil
}

// plainOpen is what opening channel 2 decided, including what became of channel
// 1 while the plain spawn was in flight. The fields are disjoint on purpose:
// plain, winner, or the state of a candidate left behind one describes the
// answer.
type plainOpen struct {
	// plain is channel 2, when it was granted.
	plain Candidate
	// winner is channel 1, when it proved itself before plain was shown.
	winner Candidate
	// candidate is an unproven channel 1 the order still holds; the caller
	// watches it behind the plain shell.
	candidate Candidate
	// failure is channel 1's own failure, when it answered with one.
	failure error
	// closed is true when the candidate whose slot stood in the way has been
	// closed and the far side's release confirmed.
	closed bool
	// consumed is true when the in-flight channel 1's answer was read here.
	consumed bool
}

// openPlain opens channel 2, closing the unproven integrated candidate when the
// far side refuses the session it would need. MaxSessions is the case: the
// server grants one channel and channel 1 holds it, so closing the attempt and
// opening the plain shell in its place is the only way a person gets a prompt.
//
// TWO REFUSALS NEED TWO DIFFERENT ANSWERS (nocx-oalo1.8.8):
//
//   - a candidate is already in hand: if it has proved itself, it is NOT the
//     order's to close, so the refusal is answered by showing it; otherwise
//     its slot is released before the one more ask.
//   - the candidate is still in flight: the refusal may be ITS hold on the
//     slot, so the order waits for channel 1's own answer before asking again.
//     A proof there is shown; an unproven shell is closed and its slot freed;
//     an error frees nothing and the ask is made.
//
// The close CONFIRMS THE FAR SIDE'S RELEASE before the retry (C21): a started
// channel cannot become a login shell, so the slot has to be given back, and
// the answer is the channel's own end rather than a delay. The carrier states
// how it knows; this function only orders the two acts.
func (o *Order) openPlain(ctx context.Context, opened <-chan integrationOpen, integrated Candidate, released <-chan error) (plainOpen, error) {
	out := plainOpen{candidate: integrated}
	plain, err := o.carrier.Plain(ctx)
	if err == nil {
		// Both shells are still hidden. Integration may have reached the
		// prompt during plain adoption, even if its spawn was pending at the
		// pause. Never delay a usable plain shell waiting for that answer.
		if integrated == nil && opened != nil {
			select {
			case first := <-opened:
				out.consumed = true
				if first.err == nil {
					out.candidate = first.candidate
				} else if _, fatal := fatalOf(first.err); !fatal {
					out.failure = first.err
				}
			default:
			}
		}
		if out.candidate != nil && readyNow(out.candidate) {
			o.close(plain)
			return plainOpen{winner: out.candidate}, nil
		}
		out.plain = plain
		return out, nil
	}
	if !o.carrier.Refused(err) {
		return out, err
	}
	// THE CALLER MAY HAVE NO CANDIDATE AT ALL (design §5.2): plainInstead
	// reaches here when channel 1 answered an error rather than a shell, with
	// neither a held candidate nor a spawn still in flight. The switch then
	// falls straight through to the one more ask.
	switch {
	case released != nil:
		// The fixed order already discarded its expired candidate. Only a
		// refused plain open waits for that candidate's channel to close.
		select {
		case releaseErr := <-released:
			if releaseErr != nil {
				return out, fmt.Errorf("close the expired integrated candidate: %w", releaseErr)
			}
		case <-ctx.Done():
			return out, ctx.Err()
		case <-o.lifetime.Done():
			return out, ErrPaneGone
		}
	case integrated != nil:
		if readyNow(integrated) {
			// A candidate that proved itself while the plain channel was being
			// refused is the shell the pane should be shown. Closing it for a
			// slot it no longer needs is the defect this recheck closes.
			out.candidate = nil
			out.winner = integrated
			return out, nil
		}
		// The only candidate still held when plain is refused is an unproven
		// one whose session slot is the thing standing in the way.
		closed, cerr := o.closeUnproven(integrated)
		if cerr != nil {
			return out, fmt.Errorf("close the unproven integrated candidate: %w", cerr)
		}
		out.candidate = nil
		if !closed {
			out.winner = integrated
			return out, nil
		}
		out.closed = true
	case opened != nil:
		// THE SLOT MAY BELONG TO A SPAWN THE ORDER HAS NOT BEEN HANDED YET.
		// Asking plain again before that answer would spend the one more ask
		// on a refusal this order itself is causing.
		first, ok, werr := o.awaitFirstChannel(ctx, opened)
		if !ok {
			return out, werr
		}
		out.consumed = true
		switch {
		case first.err != nil:
			if _, fatal := fatalOf(first.err); !fatal {
				// A connection-level failure is not an integration verdict
				// about a shell that was already shown; watchLate makes the
				// same distinction for the same reason.
				out.failure = first.err
			}
		case first.candidate != nil:
			if readyNow(first.candidate) {
				out.winner = first.candidate
				return out, nil
			}
			closed, cerr := o.closeUnproven(first.candidate)
			if cerr != nil {
				out.candidate = first.candidate
				return out, fmt.Errorf("close the unproven integrated candidate: %w", cerr)
			}
			if !closed {
				out.winner = first.candidate
				return out, nil
			}
			out.closed = true
		}
	}
	// ONE MORE ASK. The second refusal is the host's answer and becomes the
	// no-channel state; a first refusal that was only the release race is
	// answered by the helper's own release barrier.
	plain, err = o.carrier.Plain(ctx)
	if err == nil {
		out.plain = plain
		return out, nil
	}
	if o.carrier.Refused(err) {
		return out, &NoChannelError{Refusal: err, Cause: out.failure}
	}
	return out, err
}

// awaitFirstChannel waits for the in-flight channel 1's answer. Cancellation
// and the pane's end are the two ways the wait itself can fail; both leave the
// candidate for closeWhenOpened, because it has not been handed over yet.
func (o *Order) awaitFirstChannel(ctx context.Context, opened <-chan integrationOpen) (integrationOpen, bool, error) {
	select {
	case first := <-opened:
		return first, true, nil
	case <-ctx.Done():
		return integrationOpen{}, false, ctx.Err()
	case <-o.lifetime.Done():
		return integrationOpen{}, false, ErrPaneGone
	}
}

// readyNow answers whether a candidate has proved itself at this instant,
// without waiting for a proof that has not arrived.
func readyNow(candidate Candidate) bool {
	select {
	case <-candidate.Ready():
		return true
	default:
		return false
	}
}

// noChannel publishes the terminal attempt state and answers the caller with
// the server's refusal. Anything that is not "no session channel" keeps its own
// error, because the person is owed the reason the shell was not opened rather
// than a sentence about channels.
func (o *Order) noChannel(err error, cause error) error {
	var noChannel *NoChannelError
	if errors.As(err, &noChannel) {
		// A cause named by the opener itself (a late channel-1 failure that
		// freed the slot, not a refusal) is kept when the caller has none to
		// add.
		if cause != nil {
			noChannel.Cause = cause
		}
		o.attempt(Attempt{
			Shown:     ShownNone,
			Candidate: CandidateFailed,
			Reason:    "no-channel: " + oneLine(noChannel.Refusal),
		})
		return noChannel
	}
	o.attempt(Attempt{Shown: ShownNone, Candidate: CandidateFailed, Reason: oneLine(err)})
	return err
}

// watchLate waits for channel 1 to answer after the pause already showed a
// plain shell.
//
// It reads the pane's lifetime and NOT the open request's: a pane outlives the
// socket that asked for it (AD-9), so a request that ended after the answer is
// not a reason to stop watching for the shell that would be swapped in.
func (o *Order) watchLate(opened <-chan integrationOpen, plain Candidate) {
	select {
	case <-o.lifetime.Done():
		go o.closeWhenOpened(opened)
		return
	case first := <-opened:
		switch {
		case first.err != nil:
			if _, fatal := fatalOf(first.err); fatal {
				// A connection-level failure is not an integration verdict
				// about a shell that was already shown: saying "candidate
				// failed" here would blame the attempt for the transport.
				return
			}
			o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: oneLine(first.err)})
		case first.candidate != nil:
			o.watch(first.candidate, plain)
		}
	}
}

// watch is the delayed half of the order (design §5.2): channel 1 is still
// running behind a shown plain shell.
//
// The person decides with their first keystroke. No byte in the plain shell and
// the swap is quiet: the integrated shell becomes the pane's and the plain one
// is closed. One byte in it and the plain shell stays live — the integrated
// shell is announced ready, and a switch waits for an explicit request, because
// replacing a shell somebody is typing into is not a quiet act.
func (o *Order) watch(integrated Candidate, plain Candidate) {
	if !o.awaitInitialBinding() {
		o.close(integrated)
		return
	}
	select {
	case <-o.lifetime.Done():
		// The pane left. The hidden candidate is this order's and is closed
		// here; the shown shell belongs to the transport's own teardown.
		o.close(integrated)
	case err := <-integrated.Failed():
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: oneLine(err)})
		o.close(integrated)
	case <-integrated.Ready():
		// THE DECISION IS ONE CRITICAL SECTION WITH INPUT ADMISSION
		// (nocx-oalo1.8.8). Typed() alone is a stale read while the helper's
		// reply is in flight, and a byte admitted after the read would still
		// land in the shell this branch is about to close. The gate is the
		// one lock both sides share: admission holds it from before the write
		// until the byte is recorded, and this branch holds it from here until
		// the replaced shell is closed.
		gate := inputGateOf(plain)
		if gate != nil {
			gate.Lock()
		}
		if plain.Typed() {
			// Leave the shown shell available for input until the person
			// confirms the switch. Take the gate again for adoption and close.
			if gate != nil {
				gate.Unlock()
			}
			o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateReady})
			select {
			case <-o.lifetime.Done():
				o.close(integrated)
				return
			case err := <-integrated.Failed():
				o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: oneLine(err)})
				o.close(integrated)
				return
			case <-o.switchToBlocks:
			}
			if gate != nil {
				gate.Lock()
			}
		}
		if gate != nil {
			defer gate.Unlock()
		}
		if o.lifetime.Err() != nil {
			o.close(integrated)
			return
		}
		if err := o.carrier.Show(integrated); err != nil {
			o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: oneLine(err)})
			o.close(integrated)
			return
		}
		o.attempt(Attempt{Shown: ShownIntegrated, Candidate: CandidateNone})
		o.close(plain)
	}
}

// awaitInitialBinding parks the swap decision until the plain shell the order
// answered first is actually bound to its pane. A proof that lands before that
// binding would make Show treat the late candidate as the pane's first shell
// and would close the shell the open is about to return (nocx-oalo1.8.8). The
// barrier is explicit: the composition root closes it after the binding, so no
// goroutine's scheduling decides when the decision may be made.
func (o *Order) awaitInitialBinding() bool {
	binding, ok := o.carrier.(InitialBinding)
	if !ok {
		return true
	}
	select {
	case <-binding.PlainBound():
		return true
	case <-o.lifetime.Done():
		return false
	}
}

// inputGateOf answers the candidate's admission lock, or nil for a candidate
// that takes no input the order has to order against itself.
func inputGateOf(candidate Candidate) sync.Locker {
	gated, ok := candidate.(GatedCandidate)
	if !ok {
		return nil
	}
	return gated.InputGate()
}

// closeWhenOpened closes a candidate that arrives after nobody is waiting for
// it, so the hidden channel is bounded by the order even on the paths that end
// at a cancellation (design §5.2: "closed on every exit from the race").
func (o *Order) closeWhenOpened(opened <-chan integrationOpen) {
	first := <-opened
	if first.candidate != nil && first.err == nil {
		o.close(first.candidate)
	}
}

// close ends a hidden candidate. The context is the pane's, detached from
// cancellation: the pane may be going away, and the channel must still be
// closed rather than leaked.
func (o *Order) close(candidate Candidate) {
	_ = o.closeCandidate(candidate)
}

func (o *Order) closeUnproven(candidate Candidate) (bool, error) {
	if closer, ok := o.carrier.(UnprovenCloser); ok {
		return closer.CloseUnproven(context.WithoutCancel(o.lifetime), candidate)
	}
	if readyNow(candidate) {
		return false, nil
	}
	return true, o.closeCandidate(candidate)
}

func (o *Order) closeCandidate(candidate Candidate) error {
	if candidate == nil {
		return nil
	}
	return o.carrier.Close(context.WithoutCancel(o.lifetime), candidate)
}

// attempt publishes one attempt state.
func (o *Order) attempt(a Attempt) {
	a.Reason = oneLineString(a.Reason)
	o.publish(a)
}

// fatalOf answers the cause a fallback must not be attempted from.
func fatalOf(err error) (string, bool) {
	var fatal *FatalError
	if errors.As(err, &fatal) && fatal.Err != nil {
		return oneLine(fatal.Err), true
	}
	return "", false
}

// oneLine is a failure as the attempt's reason: one line, bounded, never a
// multi-line chain a surface would have to cut itself.
func oneLine(err error) string {
	if err == nil {
		return ""
	}
	return oneLineString(err.Error())
}

func oneLineString(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	const maxReason = 160
	if len(s) <= maxReason {
		return s
	}
	cut := maxReason
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}
