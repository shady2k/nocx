package transport

// The run lease supervisor (ADR-0020 decision 2), unit-tested with fakes:
// each bound fires its own reason, the escalation reaches the execution's
// process group in INT → TERM → KILL order and only as far as the execution
// forces, awaiting-takeover suspends the lease, and a run that completes
// within its bounds is untouched. The PROCESS side (a real child that
// ignores INT or TERM) is proven in ws_run_lease_test.go with a real pty;
// here the supervisor's decisions are pinned deterministically.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/waittest"
)

// fakeLeaseSession is the lease's process-group seam: it records every
// signal and simulates an execution that dies when the lease's escalation
// reaches the signal that kills it.
type fakeLeaseSession struct {
	mu      sync.Mutex
	signals []syscall.Signal
	// dieOn records the first signal that ends the execution. 0 = nothing
	// ever dies (KILL always ends it: the lease sends KILL regardless).
	dieOn syscall.Signal
}

// The fake is one pty with one job in front of it. The lease's escalation
// now names that job's group once and talks to it (nocx-uvac6.11), so the
// fake answers with a stable group and routes the signal through the same
// bookkeeping SignalForeground has always used — every assertion below still
// reads `signals`.
const fakeLeaseJobGroup = 1

func (f *fakeLeaseSession) ForegroundJob() (int, error) {
	return fakeLeaseJobGroup, nil
}

func (f *fakeLeaseSession) SignalProcessGroup(pgid int, sig syscall.Signal) error {
	if pgid != fakeLeaseJobGroup {
		return pty.ErrNoForeground
	}
	return f.SignalForeground(sig)
}

func (f *fakeLeaseSession) SignalForeground(sig syscall.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sig == 0 {
		// The existence check: the execution is alive until it died.
		if len(f.signals) == 0 {
			return nil
		}
		if f.dieOn == 0 {
			return nil
		}
		for _, s := range f.signals {
			if s == f.dieOn {
				return pty.ErrNoForeground
			}
		}
		return nil
	}
	f.signals = append(f.signals, sig)
	return nil
}

func (f *fakeLeaseSession) got() []syscall.Signal {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]syscall.Signal(nil), f.signals...)
}

// blockForever is the broker request under supervision: it never completes
// until release is closed (the renderer resolved, the ask was cancelled).
func blockForever(release <-chan struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func newUnitLease(cfg RunLeaseConfig) (*runLease, *outputRing) {
	ring := newOutputRing()
	return &runLease{
		sid:                 session.ID("sid-unit"),
		ring:                ring,
		cfg:                 cfg,
		submissionDelivered: true,
	}, ring
}

func leaseErrorOf(t *testing.T, err error) *assistant.RunLeaseError {
	t.Helper()
	var le *assistant.RunLeaseError
	if !errors.As(err, &le) {
		t.Fatalf("supervise returned %v, want a RunLeaseError naming the bound", err)
	}
	return le
}

func TestRunLease_BoundBeforeSubmissionDoesNotEscalateOrClaimTerminalization(t *testing.T) {
	lease, _ := newUnitLease(RunLeaseConfig{
		WallClock:   50 * time.Millisecond,
		SignalGrace: 20 * time.Millisecond,
	})
	lease.submissionDelivered = false

	err := lease.supervise(context.Background(), blockForever(nil))
	le := leaseErrorOf(t, err)
	if !le.SubmissionExpired {
		t.Fatal("lease error says the submission started, want an expired pre-execution submission")
	}
	_, sentence := classifyAskFailure(le, "qwen3")
	if sentence != "the run submission expired before execution started" {
		t.Fatalf("pre-execution sentence = %q, want the submission-expired sentence", sentence)
	}
	if strings.Contains(sentence, "terminalized") {
		t.Fatalf("pre-execution sentence = %q, must not claim terminalization", sentence)
	}
}

func TestRunLease_DeliveredWithoutObservedStartIsUnconfirmed(t *testing.T) {
	lease, _ := newUnitLease(RunLeaseConfig{})
	err := lease.supervise(t.Context(), func(ctx context.Context) error {
		lease.fire(content.TermTimeout)
		return ctx.Err()
	})
	le := leaseErrorOf(t, err)
	if le.SubmissionExpired || !le.StopUnconfirmed || le.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("lease ending = %+v, want an unconfirmed Stop after delivery", *le)
	}
}

// Inactivity parks the run. The wall-clock bound ends the broker wait.
func TestRunLease_InactivityParksWhileTheWallClockStillTerminalizes(t *testing.T) {
	// Wall-clock far longer than the test: only the quiet bound can explain
	// this outcome.
	lease, _ := newParkableLease(RunLeaseConfig{WallClock: 30 * time.Second, Inactivity: 50 * time.Millisecond, SignalGrace: 50 * time.Millisecond})
	err := lease.supervise(context.Background(), func(ctx context.Context) error {
		lease.onAttemptStart()
		return waitOnParkable(lease, nil)(ctx)
	})
	if !errors.Is(err, errRunParked) {
		t.Fatalf("the quiet bound returned %v, want the park — silence is a question, not a verdict", err)
	}

	ceiling, _ := newParkableLease(RunLeaseConfig{WallClock: 50 * time.Millisecond, SignalGrace: 50 * time.Millisecond})
	le := leaseErrorOf(t, ceiling.supervise(context.Background(), waitOnParkable(ceiling, nil)))
	if le.Reason != content.TermTimeout {
		t.Fatalf("reason = %s, want timeout — the ceiling is the bound that ends a run", le.Reason)
	}
}

func TestRunLease_OutputBreaksTheSilence(t *testing.T) {
	// The inactivity clock must restart on output: a command that prints
	// continuously never fires the inactivity bound. Wall-clock is the
	// bound that ends THIS run; the assertion is that inactivity did not.
	lease, ring := newUnitLease(RunLeaseConfig{WallClock: 120 * time.Millisecond, Inactivity: 30 * time.Millisecond, SignalGrace: 50 * time.Millisecond})

	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- lease.supervise(context.Background(), func(ctx context.Context) error {
			lease.onAttemptStart()
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					// The observer fires through the ring's write hook: the
					// lease counts output and re-arms the silence clock.
					if err := ring.write([]byte("x")); err != nil {
						return err
					}
				case <-stop:
					return nil
				}
			}
		})
	}()

	select {
	case err := <-done:
		le := leaseErrorOf(t, err)
		if le.Reason != content.TermTimeout {
			t.Fatalf("reason = %s, want timeout — continuous output broke the silence, so only the wall clock could fire", le.Reason)
		}
	case <-time.After(10 * time.Second):
		close(stop)
		t.Fatal("the lease never fired")
	}
}

func TestRunLease_OutputBudgetFiresAndNamesItself(t *testing.T) {
	lease, ring := newUnitLease(RunLeaseConfig{WallClock: 30 * time.Second, OutputBudget: 100, SignalGrace: 50 * time.Millisecond})

	ready := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		errCh <- lease.supervise(context.Background(), func(ctx context.Context) error {
			close(ready)
			return blockForever(nil)(ctx)
		})
	}()
	<-ready
	lease.onAttemptStart()

	// The execution produces bytes through the ring: the observer hits the
	// budget and the lease terminalizes — the run is bounded, never
	// truncated silently. The writes retry so the observer's arming cannot
	// be raced (the lease arms it in its goroutine); the OUTCOME is the
	// observable, never a duration.
	var leaseErr error
	waittest.WaitForTimeout(t, "output budget to fire", 5*time.Second, func() bool {
		if err := ring.write(make([]byte, 100)); err != nil {
			t.Fatalf("ring write: %v", err)
		}
		select {
		case leaseErr = <-errCh:
			return true
		default:
			return false
		}
	})
	le := leaseErrorOf(t, leaseErr)
	if le.Reason != content.TermOutputBudget {
		t.Fatalf("reason = %s, want output-budget", le.Reason)
	}
}

func TestRunLease_OutputBudgetIgnoresPreStartCommandLine(t *testing.T) {
	lease, ring := newUnitLease(RunLeaseConfig{
		WallClock:    30 * time.Second,
		OutputBudget: 4,
		SignalGrace:  50 * time.Millisecond,
	})

	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- lease.supervise(context.Background(), func(ctx context.Context) error {
			close(ready)
			return blockForever(nil)(ctx)
		})
	}()
	<-ready

	// The shell echoes this command before its authenticated start. The
	// command line is longer than the budget and must not consume it.
	if err := ring.write([]byte("echo a command line longer than budget")); err != nil {
		t.Fatalf("pre-start ring write: %v", err)
	}
	if output, started, reason := leaseAccounting(lease); output != 0 || started || reason != "" {
		t.Fatalf("pre-start accounting = output %d, started %v, reason %q; want untouched", output, started, reason)
	}

	lease.onAttemptStart()
	if output, started, reason := leaseAccounting(lease); output != 0 || !started || reason != "" {
		t.Fatalf("start accounting = output %d, started %v, reason %q; want zero and active", output, started, reason)
	}
	lease.mu.Lock()
	lastOutput := lease.lastOutput
	lease.mu.Unlock()
	if lastOutput.IsZero() {
		t.Fatal("authenticated start did not stamp last output")
	}
	if err := ring.write([]byte("ok")); err != nil {
		t.Fatalf("first command output: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("budget fired after only command output below the bound: %v", err)
	default:
	}
	if err := ring.write([]byte("!")); err != nil {
		t.Fatalf("second command output: %v", err)
	}
	if err := ring.write([]byte("?")); err != nil {
		t.Fatalf("third command output: %v", err)
	}
	le := leaseErrorOf(t, <-done)
	if le.Reason != content.TermOutputBudget {
		t.Fatalf("reason = %s, want output-budget", le.Reason)
	}
	if output, started, _ := leaseAccounting(lease); output != 4 || !started {
		t.Fatalf("final accounting = output %d, started %v; want 4 and active", output, started)
	}
}

func TestRunLease_OutputBurstImmediatelyAfterStartIsCountedOnce(t *testing.T) {
	lease, ring := newUnitLease(RunLeaseConfig{
		WallClock:    30 * time.Second,
		OutputBudget: 8,
		SignalGrace:  50 * time.Millisecond,
	})

	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- lease.supervise(context.Background(), func(ctx context.Context) error {
			close(ready)
			return blockForever(nil)(ctx)
		})
	}()
	<-ready
	lease.onAttemptStart()

	// Two writes can race the lifecycle start in production. Once start has
	// authenticated, both writes belong to this attempt and count exactly once.
	if err := ring.write([]byte("1234")); err != nil {
		t.Fatalf("first output burst: %v", err)
	}
	// A repeated authenticated-start publication must not reset the first
	// burst before the second write.
	lease.onAttemptStart()
	if err := ring.write([]byte("5678")); err != nil {
		t.Fatalf("second output burst: %v", err)
	}
	le := leaseErrorOf(t, <-done)
	if le.Reason != content.TermOutputBudget {
		t.Fatalf("reason = %s, want output-budget", le.Reason)
	}
	if output, started, _ := leaseAccounting(lease); output != 8 || !started {
		t.Fatalf("burst accounting = output %d, started %v; want 8 and active", output, started)
	}
}

func leaseAccounting(l *runLease) (output int64, started bool, reason content.TerminationReason) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.output, l.accountingStarted, l.firedReason
}

func TestRunLease_AwaitingTakeoverSuspendsTheLease(t *testing.T) {
	// A TUI owns the lane: the human owns the execution and the product's
	// bounds no longer apply (ADR-0020 decision 3) — the run request stays
	// pending until the renderer resolves it, and no bound fires.
	lane := newLaneState()
	lease, _ := newUnitLease(RunLeaseConfig{WallClock: 50 * time.Millisecond, Inactivity: 50 * time.Millisecond})
	lease.lane = lane

	release := make(chan struct{})
	errCh := make(chan error, 1)
	go func() { errCh <- lease.supervise(context.Background(), blockForever(release)) }()

	// The transition happens (the renderer reported the alternate screen):
	// the lane callback suspends the lease synchronously. Whether the
	// callback catches the note or the note raced the watch registration,
	// the lease ends suspended — the pre-request state check covers the
	// race — so the observable is polled, never a duration.
	lane.note(session.ID("sid-unit"), "alternate")
	waittest.WaitForTimeout(t, "lease suspension on the awaiting-takeover transition", 5*time.Second, func() bool {
		return leaseSuspended(lease)
	})

	// The lease exposes no expiry event; this duration crosses both configured
	// 50 ms bounds, which is the negative behavior under test.
	time.Sleep(120 * time.Millisecond)
	select {
	case err := <-errCh:
		t.Fatalf("the lease fired while the lane awaited takeover: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("the suspended run must resolve with the renderer's answer, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the suspended run never resolved")
	}
}

// leaseSuspended reads the lease's suspension state (test access to the
// guarded field).
func leaseSuspended(l *runLease) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.suspended
}

func TestRunLease_ShortCommandIsUntouched(t *testing.T) {
	lease, _ := newUnitLease(RunLeaseConfig{WallClock: 30 * time.Second, Inactivity: 30 * time.Second, OutputBudget: 1 << 20})

	release := make(chan struct{})
	close(release) // the renderer resolves promptly
	err := lease.supervise(context.Background(), blockForever(release))
	if err != nil {
		t.Fatalf("a run that completes within its bounds must return the resolution, got %v", err)
	}
}

func TestRunLease_FullyDisabledPassesThrough(t *testing.T) {
	lease, _ := newUnitLease(RunLeaseConfig{})
	want := errors.New("broker failure")
	err := lease.supervise(context.Background(), func(context.Context) error { return want })
	if !errors.Is(err, want) {
		t.Fatalf("a disabled lease must pass the broker result through untouched, got %v", err)
	}
}

func TestRunLease_CancelBeforeSuperviseEmitsNothingAndSignalsNothing(t *testing.T) {
	lease, _ := newUnitLease(RunLeaseConfig{})

	if got := lease.cancelExecution(content.TermUserKilled); got != foregroundNothingRunning {
		t.Fatalf("pre-arm cancel outcome = %q, want %q", got, foregroundNothingRunning)
	}
	called := false
	err := lease.supervise(context.Background(), func(context.Context) error {
		called = true
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("supervise error = %v, want context canceled", err)
	}
	if called {
		t.Fatal("pre-cancelled lease delivered the broker request")
	}
}

func TestRunLease_CancelExecutionAfterDisarmSignalsNothing(t *testing.T) {
	lease, _ := newUnitLease(RunLeaseConfig{})
	if err := lease.supervise(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("supervise: %v", err)
	}

	if got := lease.cancelExecution(content.TermUserKilled); got != foregroundNothingRunning {
		t.Fatalf("late cancel outcome = %q, want %q", got, foregroundNothingRunning)
	}
}

func TestAgentRunControl_RejectsLeaseAttachedAfterCancellation(t *testing.T) {
	control := &agentRunControl{cancelDone: make(chan struct{})}
	if !control.beginCancel() {
		t.Fatal("fresh control refused cancellation")
	}
	lease, _ := newUnitLease(RunLeaseConfig{})
	if control.attachRunLease(lease) {
		t.Fatal("lease attached after cancellation; RequestRun would emit a broker request")
	}
}

func TestRunLeaseError_NamesTheBoundAndCarriesTheReason(t *testing.T) {
	le := &assistant.RunLeaseError{Reason: content.TermInactivity, Err: context.Canceled}
	if !strings.Contains(le.Error(), "inactivity") {
		t.Fatalf("Error() = %q, want the bound named", le.Error())
	}
	if !errors.Is(le, context.Canceled) {
		t.Fatal("Unwrap must expose the underlying terminalization")
	}
	var got *assistant.RunLeaseError
	if !errors.As(le, &got) || got.Reason != content.TermInactivity {
		t.Fatal("errors.As must recover the reason")
	}
}

func TestRunLease_PersonCancelCauseReachesCallBeforeTurnSettlement(t *testing.T) {
	lease, _ := newUnitLease(RunLeaseConfig{})
	started := make(chan struct{})
	done := make(chan error, 1)
	terminal := &assistant.CallTerminal{}
	go func() {
		err := lease.supervise(t.Context(), func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		done <- terminal.Complete(t.Context(), err)
	}()
	<-started
	// The drive and endpoint settlement are deliberately not cancelled yet.
	lease.cancelExecution(content.TermUserKilled)
	err := <-done
	if reason, ok := assistant.TurnEndedReason(err); !ok || reason != content.TermUserKilled {
		t.Fatalf("call verdict before settlement = %v (%q), want person cancellation", err, reason)
	}
}

func TestRunLease_CancelBeforeResumePreservesCause(t *testing.T) {
	for _, reason := range []content.TerminationReason{content.TermUserKilled, content.TermAnswerRevoked} {
		t.Run(string(reason), func(t *testing.T) {
			lease, _ := newUnitLease(RunLeaseConfig{})
			lease.cancelExecution(reason)
			called := false
			err := lease.superviseResume(t.Context(), func(context.Context) error {
				called = true
				return nil
			})
			if got, ok := assistant.TurnEndedReason(err); called || !ok || got != reason {
				t.Fatalf("resume called=%v, cause=%v (%q), want %q", called, err, got, reason)
			}
		})
	}
}
