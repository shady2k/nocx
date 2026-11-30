package panedriver_test

// The open order, proved on an in-memory carrier (design §5.2, C19).
//
// Every case here is one branch of the order: a fast integrated shell, the
// pause and the quiet swap, the pause and a person who typed, a candidate that
// answers HELLO and then fails, MaxSessions, the second refusal, and the pause
// that a person spent answering a password prompt. Nothing sleeps: the clock is
// hostconntest's, the carrier's channels are the observable, and every wait is
// on one of them.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/panedriver"
)

// fakeShell is one candidate the fake carrier hands out.
type fakeShell struct {
	name   string
	ready  chan struct{}
	failed chan error
	typed  atomic.Bool

	proveOnce sync.Once
	mu        sync.Mutex
	closed    bool
}

func newShell(name string) *fakeShell {
	return &fakeShell{name: name, ready: make(chan struct{}), failed: make(chan error, 1)}
}

func readyShell(name string) *fakeShell {
	s := newShell(name)
	s.prove()
	return s
}

func (s *fakeShell) Ready() <-chan struct{} { return s.ready }
func (s *fakeShell) Failed() <-chan error   { return s.failed }
func (s *fakeShell) Typed() bool            { return s.typed.Load() }

// prove says the accepted domain reached prompt_ready.
func (s *fakeShell) prove() { s.proveOnce.Do(func() { close(s.ready) }) }

// fail says this candidate failed with err.
func (s *fakeShell) fail(err error) { s.failed <- err }

// typeByte is one keystroke released to this shell.
func (s *fakeShell) typeByte() { s.typed.Store(true) }

func (s *fakeShell) wasClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// fakeCarrier is the in-memory carrier. Hooks are per test and may be nil,
// which is a panic waiting to be read rather than a silent default: a test
// that did not say what a channel is asked to be is not testing anything.
type fakeCarrier struct {
	integrated func(context.Context) (panedriver.Candidate, error)
	plain      func(context.Context) (panedriver.Candidate, error)
	show       func(panedriver.Candidate) error
	closeFn    func(context.Context, panedriver.Candidate) error
	refused    func(error) bool

	mu      sync.Mutex
	actions []string

	opened chan string
	shown  chan panedriver.Candidate
	closed chan panedriver.Candidate
}

func newCarrier() *fakeCarrier {
	return &fakeCarrier{
		opened: make(chan string, 16),
		shown:  make(chan panedriver.Candidate, 16),
		closed: make(chan panedriver.Candidate, 16),
	}
}

func (c *fakeCarrier) note(action string) {
	c.mu.Lock()
	c.actions = append(c.actions, action)
	c.mu.Unlock()
}

func (c *fakeCarrier) actionsSeen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.actions...)
}

func (c *fakeCarrier) Integrated(ctx context.Context) (panedriver.Candidate, error) {
	c.note("integrated")
	c.opened <- "integrated"
	return c.integrated(ctx)
}

func (c *fakeCarrier) Plain(ctx context.Context) (panedriver.Candidate, error) {
	c.note("plain")
	c.opened <- "plain"
	return c.plain(ctx)
}

func (c *fakeCarrier) Show(candidate panedriver.Candidate) error {
	shell, ok := candidate.(*fakeShell)
	if !ok {
		return fmt.Errorf("show: the carrier was given a %T, and only its own *fakeShell can be shown", candidate)
	}
	c.note("show:" + shell.name)
	c.shown <- candidate
	if c.show != nil {
		return c.show(candidate)
	}
	return nil
}

func (c *fakeCarrier) Close(_ context.Context, candidate panedriver.Candidate) error {
	shell, ok := candidate.(*fakeShell)
	if !ok {
		return fmt.Errorf("close: the carrier was given a %T, and only its own *fakeShell can be closed", candidate)
	}
	shell.mu.Lock()
	shell.closed = true
	shell.mu.Unlock()
	c.note("close:" + shell.name)
	c.closed <- candidate
	if c.closeFn != nil {
		return c.closeFn(nil, candidate)
	}
	return nil
}

func (c *fakeCarrier) Refused(err error) bool {
	if c.refused == nil {
		return false
	}
	return c.refused(err)
}

// attemptLog records what the order published.
type attemptLog struct {
	mu       sync.Mutex
	attempts []panedriver.Attempt
	changed  chan panedriver.Attempt
}

func newAttemptLog() *attemptLog {
	return &attemptLog{changed: make(chan panedriver.Attempt, 32)}
}

func (l *attemptLog) publish(a panedriver.Attempt) {
	l.mu.Lock()
	l.attempts = append(l.attempts, a)
	l.mu.Unlock()
	l.changed <- a
}

func (l *attemptLog) all() []panedriver.Attempt {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]panedriver.Attempt(nil), l.attempts...)
}

// waitAttempt waits for a published attempt matching want.
func waitAttempt(t *testing.T, l *attemptLog, what string, want func(panedriver.Attempt) bool) panedriver.Attempt {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case a := <-l.changed:
			if want(a) {
				return a
			}
		case <-deadline:
			t.Fatalf("no attempt matching %s; published so far: %+v", what, l.all())
		}
	}
}

// waitOpened waits for one open of the named channel.
func waitOpened(t *testing.T, c *fakeCarrier, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-c.opened:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("the %s channel was never opened", want)
		}
	}
}

// waitClosed waits for one candidate to be closed.
func waitClosed(t *testing.T, c *fakeCarrier, want *fakeShell) {
	t.Helper()
	select {
	case got := <-c.closed:
		if got != want {
			shell, ok := got.(*fakeShell)
			if !ok {
				t.Fatalf("closed a %T, want %q", got, want.name)
			}
			t.Fatalf("closed %q, want %q", shell.name, want.name)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%q was never closed", want.name)
	}
}

// noOpenOf asserts that the named channel never opens, after everything else
// has settled. It reads the carrier's own ordered log, so it is a fact about
// what the order did rather than about a wait.
func noOpenOf(t *testing.T, c *fakeCarrier, channel string) {
	t.Helper()
	for _, action := range c.actionsSeen() {
		if action == channel {
			t.Fatalf("the %s channel was opened: %v", channel, c.actionsSeen())
		}
	}
}

// startOrder runs one order and answers the result, so a test can advance the
// clock or prove a shell while it is in flight.
type orderRun struct {
	shown panedriver.Shown
	err   error
	done  chan struct{}
}

func startOrder(order *panedriver.Order, ctx context.Context) *orderRun {
	r := &orderRun{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.shown, r.err = order.Run(ctx)
	}()
	return r
}

func (r *orderRun) wait(t *testing.T) (panedriver.Shown, error) {
	t.Helper()
	select {
	case <-r.done:
		return r.shown, r.err
	case <-time.After(5 * time.Second):
		t.Fatal("the order did not answer")
		return panedriver.Shown{}, nil
	}
}

// TestAFastIntegratedShellIsShownAndThePlainChannelNeverOpens is Q10: a healthy
// host paints no raw screen and opens one channel.
func TestAFastIntegratedShellIsShownAndThePlainChannelNeverOpens(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := readyShell("integrated")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) {
		t.Fatal("the plain channel was opened for an integrated shell that had already proved itself")
		return nil, nil
	}
	log := newAttemptLog()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, context.Background(), log.publish)
	order.SignIn()

	shown, err := order.Run(context.Background())
	if err != nil {
		t.Fatalf("the order failed: %v", err)
	}
	if shown.Channel != panedriver.ShownIntegrated || shown.Shell != integrated {
		t.Fatalf("shown %q %v, want the integrated shell", shown.Channel, shown.Shell)
	}
	noOpenOf(t, carrier, "plain")
	if integrated.wasClosed() {
		t.Fatal("the order closed the shell it just showed")
	}
}

// TestThePauseShowsPlainAndAQuietSwapMovesToIntegrated is the delayed half:
// nothing typed, so the integrated shell that arrives late becomes the pane's
// and the plain one is closed.
func TestThePauseShowsPlainAndAQuietSwapMovesToIntegrated(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
	log := newAttemptLog()
	// The pane's lifetime is the test's; the order outlives Run's first answer.
	lifetime, endPane := context.WithCancel(context.Background())
	defer endPane()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
	order.SignIn()

	run := startOrder(order, context.Background())
	waitOpened(t, carrier, "integrated")
	clock.Advance(panedriver.DefaultOpenPause)

	shown, err := run.wait(t)
	if err != nil {
		t.Fatalf("the order failed: %v", err)
	}
	if shown.Channel != panedriver.ShownPlain || shown.Shell != plain {
		t.Fatalf("shown %q, want the plain shell after the pause", shown.Channel)
	}
	waitAttempt(t, log, "plain shown with the candidate still trying", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownPlain && a.Candidate == panedriver.CandidateTrying
	})

	// Channel 1 proves itself afterwards, with nobody having typed.
	integrated.prove()
	waitAttempt(t, log, "the quiet swap", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownIntegrated && a.Candidate == panedriver.CandidateNone
	})
	select {
	case got := <-carrier.shown:
		if got != integrated {
			shell, ok := got.(*fakeShell)
			if !ok {
				t.Fatalf("showed a %T, want the integrated shell", got)
			}
			t.Fatalf("showed %q, want integrated", shell.name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the quiet swap never showed the integrated shell")
	}
	waitClosed(t, carrier, plain)
}

// TestAKeystrokeInThePlainShellKeepsItAndAnnouncesTheCandidate proves the other
// half of §5.2: a person who typed keeps typing, and the head is told the
// integrated shell is ready.
func TestAKeystrokeInThePlainShellKeepsItAndAnnouncesTheCandidate(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
	log := newAttemptLog()
	lifetime, endPane := context.WithCancel(context.Background())
	defer endPane()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
	order.SignIn()

	run := startOrder(order, context.Background())
	waitOpened(t, carrier, "integrated")
	clock.Advance(panedriver.DefaultOpenPause)
	if _, err := run.wait(t); err != nil {
		t.Fatalf("the order failed: %v", err)
	}

	plain.typeByte()
	integrated.prove()
	waitAttempt(t, log, "the candidate ready behind a shell the person is typing in", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownPlain && a.Candidate == panedriver.CandidateReady
	})
	for _, action := range carrier.actionsSeen() {
		if action == "show:integrated" {
			t.Fatalf("the order swapped a shell out from under a person who typed: %v", carrier.actionsSeen())
		}
		if action == "close:plain" {
			t.Fatalf("the order closed the plain shell the person is typing in: %v", carrier.actionsSeen())
		}
	}
}

// TestACandidateThatFailsBehindThePlainShellKeepsPlainAndSaysWhy is C15/Q7: a
// HELLO followed by a failed acceptance leaves the fallback intact and the
// reason in one line.
func TestACandidateThatFailsBehindThePlainShellKeepsPlainAndSaysWhy(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
	log := newAttemptLog()
	lifetime, endPane := context.WithCancel(context.Background())
	defer endPane()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
	order.SignIn()

	run := startOrder(order, context.Background())
	waitOpened(t, carrier, "integrated")
	clock.Advance(panedriver.DefaultOpenPause)
	if _, err := run.wait(t); err != nil {
		t.Fatalf("the order failed: %v", err)
	}

	integrated.fail(errors.New("accept refused: hello before accept\nsecond line"))
	got := waitAttempt(t, log, "the failed candidate", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownPlain && a.Candidate == panedriver.CandidateFailed
	})
	if got.Reason != "accept refused: hello before accept" {
		t.Fatalf("reason = %q, want the failure's first line", got.Reason)
	}
	for _, action := range carrier.actionsSeen() {
		if action == "show:integrated" {
			t.Fatalf("a failed candidate was shown: %v", carrier.actionsSeen())
		}
	}
	waitClosed(t, carrier, integrated)
}

// TestAFailedCandidateBeforeThePauseStillGivesThePersonAPlainShell is C2: input
// reaches a shown shell whatever integration does, and waiting out a pause for
// an attempt that has already failed would be a blank pane for no reason.
func TestAFailedCandidateBeforeThePauseStillGivesThePersonAPlainShell(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
	log := newAttemptLog()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, context.Background(), log.publish)
	order.SignIn()

	run := startOrder(order, context.Background())
	waitOpened(t, carrier, "integrated")
	integrated.fail(errors.New("the launcher declined"))
	shown, err := run.wait(t)
	if err != nil {
		t.Fatalf("the order failed: %v", err)
	}
	if shown.Channel != panedriver.ShownPlain {
		t.Fatalf("shown %q, want plain", shown.Channel)
	}
	got := waitAttempt(t, log, "plain shown after the candidate failed", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownPlain && a.Candidate == panedriver.CandidateFailed
	})
	if got.Reason != "the launcher declined" {
		t.Fatalf("reason = %q", got.Reason)
	}
	// The pause was never spent: the clock was not advanced at all.
}

// TestAFatalCandidateFailureDoesNotOpenAPlainShell: a refused credential or an
// unaccepted host key is a reason a plain shell would meet too, and a fallback
// would be a second authentication against a server that already said no.
func TestAFatalCandidateFailureDoesNotOpenAPlainShell(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) {
		return nil, &panedriver.FatalError{Err: errors.New("authentication failed")}
	}
	carrier.plain = func(context.Context) (panedriver.Candidate, error) {
		t.Fatal("the order opened a plain shell after a connection-level refusal")
		return nil, nil
	}
	log := newAttemptLog()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, context.Background(), log.publish)
	order.SignIn()

	_, err := order.Run(context.Background())
	if err == nil {
		t.Fatal("a fatal candidate failure was swallowed")
	}
	var fatal *panedriver.FatalError
	if !errors.As(err, &fatal) {
		t.Fatalf("error = %v, want *FatalError", err)
	}
	waitAttempt(t, log, "the fatal attempt", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownNone && a.Candidate == panedriver.CandidateFailed
	})
	noOpenOf(t, carrier, "plain")
}

// TestMaxSessionsClosesTheUnprovenCandidateThenOpensPlain is design §5.2's own
// paragraph: a started channel cannot become a login shell, so the candidate is
// closed, its release confirmed, and the plain channel opened in its place.
func TestMaxSessionsClosesTheUnprovenCandidateThenOpensPlain(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	refused := errors.New("open failed: session refused")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	plainCalls := 0
	carrier.plain = func(context.Context) (panedriver.Candidate, error) {
		plainCalls++
		if plainCalls == 1 {
			return nil, refused
		}
		return plain, nil
	}
	carrier.refused = func(err error) bool { return errors.Is(err, refused) }
	// The close is what confirms the release; a close that answers only after
	// the far side has let go is the carrier's contract, so the test records
	// the order it was asked for.
	carrier.closeFn = func(context.Context, panedriver.Candidate) error { return nil }
	log := newAttemptLog()
	lifetime, endPane := context.WithCancel(context.Background())
	defer endPane()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
	order.SignIn()

	run := startOrder(order, context.Background())
	waitOpened(t, carrier, "integrated")
	clock.Advance(panedriver.DefaultOpenPause)
	shown, err := run.wait(t)
	if err != nil {
		t.Fatalf("the order failed: %v", err)
	}
	if shown.Channel != panedriver.ShownPlain {
		t.Fatalf("shown %q, want plain", shown.Channel)
	}
	want := []string{"integrated", "plain", "close:integrated", "plain"}
	got := carrier.actionsSeen()
	if len(got) != len(want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("actions = %v, want %v", got, want)
		}
	}
	if !integrated.wasClosed() {
		t.Fatal("the unproven candidate was never closed")
	}
	waitAttempt(t, log, "plain shown with nothing behind it", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownPlain && a.Candidate == panedriver.CandidateNone
	})
}

// TestAFailedFirstChannelWithARefusedPlainIsNoChannel is design §5.2's
// no-channel state reached from the OTHER side: channel 1 failed before the
// pause expired, so plainInstead asks for a plain shell with no candidate in
// hand, and the far side refuses that too. The person must be told the
// server's own reason — and the order must survive the ask.
//
// The second refusal used to be reachable only through fallback (the pause
// expiring while a candidate was held), which is why a nil candidate on this
// path crashed the backend instead of answering failed(no-channel): openPlain
// dereferenced `integrated` before asking whether there was one.
func TestAFailedFirstChannelWithARefusedPlainIsNoChannel(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	refusal := errors.New("open failed: administratively prohibited")
	// Channel 1 answers an error rather than a candidate: the attempt never
	// became a shell, so there is nothing to close and nothing to hold.
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) {
		return nil, errors.New("the launcher could not start on this host")
	}
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return nil, refusal }
	carrier.refused = func(err error) bool { return errors.Is(err, refusal) }
	log := newAttemptLog()
	lifetime, endPane := context.WithCancel(context.Background())
	defer endPane()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
	order.SignIn()

	// The pause is never spent: channel 1's failure ends the attempt at once.
	shown, err := order.Run(context.Background())
	if shown != (panedriver.Shown{}) {
		t.Fatalf("shown %+v, want no shell", shown)
	}
	var noChannel *panedriver.NoChannelError
	if !errors.As(err, &noChannel) {
		t.Fatalf("error = %v, want a NoChannelError", err)
	}
	if !errors.Is(err, refusal) {
		t.Fatalf("error = %v, want the server's refusal reachable", err)
	}
	got := waitAttempt(t, log, "the no-channel state", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownNone && a.Candidate == panedriver.CandidateFailed
	})
	if want := "no-channel: open failed: administratively prohibited"; got.Reason != want {
		t.Fatalf("reason = %q, want %q", got.Reason, want)
	}
	// ONE MORE ASK is the design's, and it stays: the refusal that ends the
	// order is the second one.
	plains := 0
	for _, action := range carrier.actionsSeen() {
		if action == "plain" {
			plains++
		}
	}
	if plains != 2 {
		t.Fatalf("the plain channel was asked for %d times, want 2 (the refusal and one more ask): %v",
			plains, carrier.actionsSeen())
	}
}

// TestASecondRefusalIsTheNoChannelState is the end of the MaxSessions path: the
// server refuses both, and the pane is told so with the server's own words
// rather than a second silent fallback.
func TestASecondRefusalIsTheNoChannelState(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	refusal := errors.New("open failed: administratively prohibited")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return nil, refusal }
	carrier.refused = func(err error) bool { return errors.Is(err, refusal) }
	log := newAttemptLog()
	lifetime, endPane := context.WithCancel(context.Background())
	defer endPane()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
	order.SignIn()

	run := startOrder(order, context.Background())
	waitOpened(t, carrier, "integrated")
	clock.Advance(panedriver.DefaultOpenPause)
	_, err := run.wait(t)
	var noChannel *panedriver.NoChannelError
	if !errors.As(err, &noChannel) {
		t.Fatalf("error = %v, want a NoChannelError", err)
	}
	if !errors.Is(err, refusal) {
		t.Fatalf("error = %v, want the server's refusal reachable", err)
	}
	got := waitAttempt(t, log, "the no-channel state", func(a panedriver.Attempt) bool {
		return a.Shown == panedriver.ShownNone && a.Candidate == panedriver.CandidateFailed
	})
	if want := "no-channel: open failed: administratively prohibited"; got.Reason != want {
		t.Fatalf("reason = %q, want %q", got.Reason, want)
	}
	waitClosed(t, carrier, integrated)
}

// TestAPersonsTimeAtAPromptDoesNotSpendThePause is the owner's reason for the
// clock starting at sign-in: ten minutes in waiting_person must leave the whole
// pause for the integrated attempt.
func TestAPersonsTimeAtAPromptDoesNotSpendThePause(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
	log := newAttemptLog()
	lifetime, endPane := context.WithCancel(context.Background())
	defer endPane()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)

	// The person spends ten minutes answering. Run is already waiting for the
	// sign-in, so no timer exists yet.
	run := startOrder(order, context.Background())
	clock.Advance(10 * time.Minute)
	order.SignIn()

	waitOpened(t, carrier, "integrated")
	noOpenOf(t, carrier, "plain")

	// The pause is whole from sign-in, not from the moment the person began.
	clock.Advance(panedriver.DefaultOpenPause)
	shown, err := run.wait(t)
	if err != nil {
		t.Fatalf("the order failed: %v", err)
	}
	if shown.Channel != panedriver.ShownPlain {
		t.Fatalf("shown %q, want plain after the pause", shown.Channel)
	}
}

// TestCancellingTheOpenClosesTheHiddenCandidate is the AD-7 bound: the candidate
// that never held a pane must not outlive the race.
func TestCancellingTheOpenClosesTheHiddenCandidate(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) {
		return readyShell("plain"), nil
	}
	log := newAttemptLog()
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, context.Background(), log.publish)
	order.SignIn()
	ctx, cancel := context.WithCancel(context.Background())

	run := startOrder(order, ctx)
	waitOpened(t, carrier, "integrated")
	cancel()
	if _, err := run.wait(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	waitClosed(t, carrier, integrated)
}

// TestAPaneThatLeavesEndsTheOrder is the other cancellation: the pane, not the
// request, is what the order outlives, and its end is not the request's.
func TestAPaneThatLeavesEndsTheOrder(t *testing.T) {
	clock := hostconntest.New()
	carrier := newCarrier()
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) {
		return newShell("integrated"), nil
	}
	carrier.plain = func(context.Context) (panedriver.Candidate, error) {
		return readyShell("plain"), nil
	}
	log := newAttemptLog()
	lifetime, endPane := context.WithCancel(context.Background())
	order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
	order.SignIn()

	run := startOrder(order, context.Background())
	waitOpened(t, carrier, "integrated")
	endPane()
	if _, err := run.wait(t); !errors.Is(err, panedriver.ErrPaneGone) {
		t.Fatalf("error = %v, want ErrPaneGone", err)
	}
}

// TestTheOpenOrdersAttemptReachesThePaneThroughTheDriver is the wiring fact:
// the order's state is a pane's, published on the same snapshot path as its
// transport, and a second pane on the same connection is not given it.
func TestTheOpenOrdersAttemptReachesThePaneThroughTheDriver(t *testing.T) {
	d := panedriver.New("instance-1", nil)
	var mu sync.Mutex
	var snaps []panedriver.Snapshot
	d.SetPublisher(func(s panedriver.Snapshot) {
		mu.Lock()
		snaps = append(snaps, s)
		mu.Unlock()
	})
	d.Bind("pane-1", "conn-1")
	d.Bind("pane-2", "conn-1")

	carrier := newCarrier()
	integrated := readyShell("integrated")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) {
		t.Fatal("a proved integrated shell opened the plain channel")
		return nil, nil
	}
	clock := hostconntest.New()
	shown, err := d.StartOrder(context.Background(), "pane-1", carrier, clock, panedriver.DefaultOpenPause)
	if err != nil {
		t.Fatalf("StartOrder: %v", err)
	}
	if shown.Channel != panedriver.ShownIntegrated {
		t.Fatalf("shown %q, want integrated", shown.Channel)
	}

	mu.Lock()
	defer mu.Unlock()
	var paneOne []panedriver.Attempt
	paneTwoOnlyNone := true
	for _, s := range snaps {
		switch s.PaneID {
		case "pane-1":
			paneOne = append(paneOne, s.Attempt)
		case "pane-2":
			if s.Attempt != (panedriver.Attempt{Shown: panedriver.ShownNone, Candidate: panedriver.CandidateNone}) {
				paneTwoOnlyNone = false
			}
		}
	}
	if !paneTwoOnlyNone {
		t.Fatalf("a second pane on the same connection was told the first pane's open order: %+v", snaps)
	}
	want := []panedriver.Attempt{
		// The bind's own opening frame, before the order runs.
		{Shown: panedriver.ShownNone, Candidate: panedriver.CandidateNone},
		{Shown: panedriver.ShownNone, Candidate: panedriver.CandidateTrying},
		{Shown: panedriver.ShownIntegrated, Candidate: panedriver.CandidateNone},
	}
	if len(paneOne) != len(want) {
		t.Fatalf("pane-1 attempts = %+v, want %+v", paneOne, want)
	}
	for i := range want {
		if paneOne[i] != want[i] {
			t.Fatalf("pane-1 attempts = %+v, want %+v", paneOne, want)
		}
	}
}

// TestEndingTheOrderClosesTheHiddenCandidate is the open's failure arm: an
// order the open no longer needs must not keep waiting for a swap nobody will
// accept.
func TestEndingTheOrderClosesTheHiddenCandidate(t *testing.T) {
	d := panedriver.New("instance-1", nil)
	d.Bind("pane-1", "conn-1")
	d.SetPublisher(func(panedriver.Snapshot) {})

	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
	clock := hostconntest.New()

	shown := make(chan panedriver.Shown, 1)
	go func() {
		got, err := d.StartOrder(context.Background(), "pane-1", carrier, clock, panedriver.DefaultOpenPause)
		if err == nil {
			shown <- got
		}
	}()
	waitOpened(t, carrier, "integrated")
	clock.Advance(panedriver.DefaultOpenPause)
	if got := <-shown; got.Channel != panedriver.ShownPlain {
		t.Fatalf("shown %q, want plain", got.Channel)
	}
	d.EndOrder("pane-1")
	waitClosed(t, carrier, integrated)
}

// TestALateIntegratedCandidateKeepsTheCandidateTrying is the pause expiring
// before carrier.Integrated has answered: channel 1 is still being opened, so
// the attempt says plain is shown and the candidate is still trying — not that
// nothing is coming. The three continuations of that path are the same three
// the early-opening branch has: the quiet swap, the ready-behind-typed-shell
// state, and the failure with its reason.
func TestALateIntegratedCandidateKeepsTheCandidateTrying(t *testing.T) {
	cases := []struct {
		name         string
		continuation func(t *testing.T, carrier *fakeCarrier, integrated, plain *fakeShell, log *attemptLog)
	}{
		{
			name: "a late proof swaps quietly",
			continuation: func(t *testing.T, carrier *fakeCarrier, integrated, plain *fakeShell, log *attemptLog) {
				integrated.prove()
				waitAttempt(t, log, "the quiet swap", func(a panedriver.Attempt) bool {
					return a.Shown == panedriver.ShownIntegrated && a.Candidate == panedriver.CandidateNone
				})
				waitClosed(t, carrier, plain)
			},
		},
		{
			name: "a late proof behind a typed shell is announced ready",
			continuation: func(t *testing.T, carrier *fakeCarrier, integrated, plain *fakeShell, log *attemptLog) {
				plain.typeByte()
				integrated.prove()
				waitAttempt(t, log, "the candidate ready behind a typed shell", func(a panedriver.Attempt) bool {
					return a.Shown == panedriver.ShownPlain && a.Candidate == panedriver.CandidateReady
				})
				for _, action := range carrier.actionsSeen() {
					if action == "show:integrated" || action == "close:plain" {
						t.Fatalf("a typed shell was replaced: %v", carrier.actionsSeen())
					}
				}
			},
		},
		{
			name: "a late failure keeps the reason",
			continuation: func(t *testing.T, carrier *fakeCarrier, integrated, plain *fakeShell, log *attemptLog) {
				integrated.fail(errors.New("the shell never proved itself\nsecond line"))
				got := waitAttempt(t, log, "the late candidate's failure", func(a panedriver.Attempt) bool {
					return a.Shown == panedriver.ShownPlain && a.Candidate == panedriver.CandidateFailed
				})
				if got.Reason != "the shell never proved itself" {
					t.Fatalf("reason = %q, want the failure's first line", got.Reason)
				}
				waitClosed(t, carrier, integrated)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := hostconntest.New()
			carrier := newCarrier()
			integrated := newShell("integrated")
			plain := readyShell("plain")
			release := make(chan struct{})
			carrier.integrated = func(context.Context) (panedriver.Candidate, error) {
				<-release
				return integrated, nil
			}
			carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
			log := newAttemptLog()
			lifetime, endPane := context.WithCancel(context.Background())
			defer endPane()
			order := panedriver.NewOrder(carrier, clock, panedriver.DefaultOpenPause, lifetime, log.publish)
			order.SignIn()

			run := startOrder(order, context.Background())
			// The carrier has been asked for channel 1 and has not answered.
			waitOpened(t, carrier, "integrated")
			clock.Advance(panedriver.DefaultOpenPause)

			shown, err := run.wait(t)
			if err != nil {
				t.Fatalf("the order failed: %v", err)
			}
			if shown.Channel != panedriver.ShownPlain {
				t.Fatalf("shown %q, want plain while channel 1 is still opening", shown.Channel)
			}
			got := waitAttempt(t, log, "the fallback with channel 1 still in flight", func(a panedriver.Attempt) bool {
				return a.Shown == panedriver.ShownPlain
			})
			if got.Candidate != panedriver.CandidateTrying {
				t.Fatalf("the fallback said candidate %q, want %q: a spawn is still in flight and may yet prove itself",
					got.Candidate, panedriver.CandidateTrying)
			}

			// Channel 1 answers after the pause, unseen; the continuation is
			// whichever this case asked for.
			close(release)
			tc.continuation(t, carrier, integrated, plain, log)
		})
	}
}
