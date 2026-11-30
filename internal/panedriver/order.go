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

// Order is one pane's open order. It is used once.
type Order struct {
	carrier  OrderCarrier
	clock    Clock
	pause    time.Duration
	lifetime context.Context
	publish  func(Attempt)

	signInOnce sync.Once
	signIn     chan struct{}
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
		carrier:  carrier,
		clock:    clock,
		pause:    pause,
		lifetime: lifetime,
		publish:  publish,
		signIn:   make(chan struct{}),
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
	go func() {
		candidate, err := o.carrier.Integrated(ctx)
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
					return o.plainInstead(ctx, first.err)
				}
				integrated = first.candidate
				continue
			case <-pause:
				return o.fallback(ctx, opened, nil)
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
			// Q10: a healthy host paints no raw screen and opens one channel.
			// Nothing else is asked of the carrier and nothing else is opened.
			if err := o.carrier.Show(integrated); err != nil {
				o.close(integrated)
				return o.plainInstead(ctx, err)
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
			return o.plainInstead(ctx, err)
		case <-pause:
			return o.fallback(ctx, opened, integrated)
		}
	}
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
func (o *Order) plainInstead(ctx context.Context, cause error) (Shown, error) {
	if fatal, ok := fatalOf(cause); ok {
		o.attempt(Attempt{Shown: ShownNone, Candidate: CandidateFailed, Reason: fatal})
		return Shown{}, cause
	}
	reason := oneLine(cause)
	plain, _, err := o.openPlain(ctx, nil)
	if err != nil {
		return Shown{}, o.noChannel(err, cause)
	}
	o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: reason})
	return Shown{Channel: ShownPlain, Shell: plain}, nil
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
	inFlight := integrated == nil
	plain, closed, err := o.openPlain(ctx, &integrated)
	if err != nil {
		if integrated != nil {
			o.close(integrated)
		} else {
			// The pause beat channel 1's own answer and no shell was shown:
			// the candidate that answers later is still this order's to close
			// (design §5.2: the hidden candidate is bounded on every exit).
			go o.closeWhenOpened(opened)
		}
		return Shown{}, o.noChannel(err, nil)
	}
	if closed {
		// The unproven candidate is gone and the plain shell took its slot.
		// Nothing is behind the shown shell, so `none` is the honest state —
		// the same meaning it has after a fast integrated win.
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateNone})
		return Shown{Channel: ShownPlain, Shell: plain}, nil
	}
	// A candidate exists — answered but unproven, or still in flight — so it
	// is TRYING until it proves itself, fails, or the pane ends.
	o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateTrying})
	if inFlight {
		go o.watchLate(opened, plain)
	} else {
		go o.watch(integrated, plain)
	}
	return Shown{Channel: ShownPlain, Shell: plain}, nil
}

// openPlain opens channel 2, closing the unproven integrated candidate when the
// far side refuses the session it would need. MaxSessions is the case: the
// server grants one channel and channel 1 holds it, so closing the attempt and
// opening the plain shell in its place is the only way a person gets a prompt.
//
// The close CONFIRMS THE FAR SIDE'S RELEASE before the retry (C21): a started
// channel cannot become a login shell, so the slot has to be given back, and
// the answer is the channel's own end rather than a delay. The carrier states
// how it knows; this function only orders the two acts.
func (o *Order) openPlain(ctx context.Context, integrated *Candidate) (Candidate, bool, error) {
	plain, err := o.carrier.Plain(ctx)
	if err == nil {
		return plain, false, nil
	}
	if !o.carrier.Refused(err) {
		return nil, false, err
	}
	closed := false
	// THE CALLER MAY HAVE NO CANDIDATE AT ALL (design §5.2): plainInstead
	// reaches here when channel 1 answered an error rather than a shell, and
	// the only candidate still held when plain is refused is the one that
	// covers the slot. Dereferencing a nil one crashed the backend on exactly
	// the path this function exists to end — the second refusal, which the
	// person must read as failed(no-channel).
	if integrated != nil && *integrated != nil {
		// A candidate that has already proved itself never reaches here: Run
		// adopts it the moment it is ready, so the only candidate still held
		// when plain is refused is an unproven one whose session slot is the
		// thing standing in the way.
		if cerr := o.closeCandidate(*integrated); cerr != nil {
			return nil, false, fmt.Errorf("close the unproven integrated candidate: %w", cerr)
		}
		*integrated = nil
		closed = true
	}
	// ONE MORE ASK. The second refusal is the host's answer and becomes the
	// no-channel state; a first refusal that was only the release race is
	// answered by the helper's own release barrier.
	plain, err = o.carrier.Plain(ctx)
	if err == nil {
		return plain, closed, nil
	}
	if o.carrier.Refused(err) {
		return nil, closed, &NoChannelError{Refusal: err}
	}
	return nil, closed, err
}

// noChannel publishes the terminal attempt state and answers the caller with
// the server's refusal. Anything that is not "no session channel" keeps its own
// error, because the person is owed the reason the shell was not opened rather
// than a sentence about channels.
func (o *Order) noChannel(err error, cause error) error {
	var noChannel *NoChannelError
	if errors.As(err, &noChannel) {
		noChannel.Cause = cause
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
	select {
	case <-o.lifetime.Done():
		// The pane left. The hidden candidate is this order's and is closed
		// here; the shown shell belongs to the transport's own teardown.
		o.close(integrated)
	case err := <-integrated.Failed():
		o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: oneLine(err)})
		o.close(integrated)
	case <-integrated.Ready():
		if plain.Typed() {
			// The integrated shell is kept: it is what an explicit switch
			// would move the pane onto. Nobody else owns it, so this order
			// closes it when the pane ends.
			o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateReady})
			o.watchAfterReady(integrated)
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

// watchAfterReady bounds an integrated shell that proved itself behind a shown
// plain one and is waiting for the explicit switch.
//
// It is closed when the pane ends — the switch is another stage's action, and a
// hidden shell must not outlive the layout that would have shown it — and a
// failure that arrives in that interval is published as the fallback's reason,
// because a candidate that dies before anybody switches to it is not "ready"
// for anybody.
func (o *Order) watchAfterReady(candidate Candidate) {
	go func() {
		select {
		case <-o.lifetime.Done():
			o.close(candidate)
		case err := <-candidate.Failed():
			o.attempt(Attempt{Shown: ShownPlain, Candidate: CandidateFailed, Reason: oneLine(err)})
			o.close(candidate)
		}
	}()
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
