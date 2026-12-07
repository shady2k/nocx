package transport

// The run lease (ADR-0020 decision 2) bounds the broker wait by wall time
// and output volume. Inactivity parks the request and asks the model whether
// to keep waiting. A continuation reuses the same request and wall deadline.
// A lane that enters awaiting takeover suspends the bounds.
//
// When a bound fires, the request is withdrawn and the Stop verdict reports
// what the authenticated lifecycle says about the original attempt. The
// broker request runs inline. Timers and existing transport observers cancel
// its context (ADR-0026).

import (
	"context"
	"errors"
	"sync"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/settings"
	"github.com/shady2k/nocx/internal/sudoask"
)

// RunLeaseConfig bounds one run execution. Zero disables the corresponding
// bound; all zero disables the lease entirely (the broker's pre-lease
// timeout applies). The WSServer's defaults are defaultRunLease.
//
// WallClock is independent of shell integration and arms in supervise.
// Inactivity and OutputBudget require an authenticated lifecycle attempt,
// which only shell integration can open; RequestRun refuses a run rather than
// silently advertising either bound when that integration is unavailable.
type RunLeaseConfig struct {
	// WallClock bounds the whole execution, from the run request to the
	// resolution — the bounded ceiling of decision 2. It is the ONLY bound
	// when the renderer never answers at all.
	WallClock time.Duration
	// Inactivity bounds the silence: no output for this long PARKS the
	// execution and asks the model whether to keep waiting. It does not end
	// it — see the ladder in this file's header. Independent of WallClock so
	// a command can be slow AND alive; the timer restarts on every byte,
	// which is what makes silence a different question from duration.
	Inactivity time.Duration
	// OutputBudget bounds what one execution produces, in bytes of
	// terminal output. When it fires the run is terminalized with a reason
	// the block names — bounded visibly, never truncated silently.
	OutputBudget int64
	// SignalGrace bounds each cooperative wait in the manual Stop policy.
	// Zero uses defaultRunSignalGrace.
	SignalGrace time.Duration
}

// needsShellIntegration is the single declaration of which lease bounds
// depend on the authenticated lifecycle attempt. WallClock does not: it is
// armed in supervise before delivery. The output and inactivity observers do.
func (cfg RunLeaseConfig) needsShellIntegration() bool {
	return cfg.Inactivity > 0 || cfg.OutputBudget > 0
}

// DefaultRunLeaseConfig is the production lease's non-settings half, named
// at the composition root the way the lane capacity is: the output budget
// and the escalation grace are product decisions with no control on any
// screen. The two TIME bounds it carries are only fallbacks — the person
// owns them (settings.AgentRunWallClockMinutes and
// settings.AgentRunQuietMinutes), and effectiveRunLease reads them on every
// run. The comment that used to stand here predicted "a future settings
// surface flip one bound in one place"; that surface exists now, and this is
// no longer where either number is decided.
func DefaultRunLeaseConfig() RunLeaseConfig { return defaultRunLease }

// defaultRunLease is the product's lease when NO settings registry is wired
// (a unit test, cmd/devharness). Both time bounds are read back from the
// settings declarations that own them rather than restated, so the number a
// person sees on the screen and the number a registry-less backend uses can
// never drift apart. effectiveRunLease reads the person's current values on
// every run.
//
// A CONSEQUENCE OF 10/10 WORTH KNOWING BEFORE YOU DELETE SOMETHING. The
// quiet timer restarts on every byte of output; the wall clock restarts on
// nothing. With both ceilings at ten minutes the quiet bound therefore
// cannot fire BEFORE the wall clock: a command that has been silent for ten
// minutes has, by construction, also been running for ten. That is not a
// bug and the quiet bound is not dead code — it is exactly the fix the
// reported case needed (a healthy `df` against a stuck mount was being
// killed after two minutes of normal silence), and it becomes load-bearing
// again the moment somebody raises "Stop waiting for an assistant's command after" above
// "Ask about a silent command after", which is what those two settings are
// for. The ordering is the person's to choose; nothing here enforces one.
var defaultRunLease = RunLeaseConfig{
	WallClock:    settingMinutes(settings.AgentRunWallClockMinutes.DefaultValue()),
	Inactivity:   settingMinutes(settings.AgentRunQuietMinutes.DefaultValue()),
	OutputBudget: 4 << 20, // 4 MiB
	SignalGrace:  time.Second,
}

// settingMinutes converts a settings number declared in minutes into a
// duration. One conversion, so the unit stated on the screen and the unit
// the lease is armed with are the same statement.
func settingMinutes(v float64) time.Duration {
	if v <= 0 {
		return 0
	}
	return time.Duration(v * float64(time.Minute))
}

// withAskedQuiet applies the model's own quiet bound to this run's config.
// ADR-0047's spirit binds here: a program may ASK, it never CHOOSES. A call
// asking for LESS silence than the person allows gets exactly what it asked
// for; a call asking for more is clamped to the person's number and the tool
// result says so — a silent clamp would be a bound the model believes in and
// nobody enforces. Zero means the call asked for nothing and the person's
// number applies unchanged.
//
// THIS IS THE ONLY PLACE A MODEL-SUPPLIED BOUND MEETS THE PERSON'S. The wall
// clock has no asked form at all: it is the ceiling, and a renewal that could
// move it would not be a renewal, it would be the removal of the bound.
func (cfg RunLeaseConfig) withAskedQuiet(asked time.Duration) (RunLeaseConfig, bool) {
	if asked <= 0 || cfg.Inactivity <= 0 {
		return cfg, false
	}
	if asked >= cfg.Inactivity {
		return cfg, asked > cfg.Inactivity
	}
	cfg.Inactivity = asked
	return cfg, false
}

// defaultRunSignalGrace is the escalation's per-signal patience when the
// config leaves SignalGrace zero.
const defaultRunSignalGrace = time.Second

// runLeaseSession is what the lease needs from the session it supervises:
// the ability to signal the execution's process group. A local session
// implements it through the pty (which owns the master and discovers the
// foreground group via TIOCGPGRP); a remote session and the stub report
// pty.ErrNoForeground — the escalation is a no-op there and the run is
// terminalized without a kill, which is the honest answer for a host this
// process cannot signal (the remote kill is the remote-footprint bead's
// job, not this one's).
type runLeaseSession interface {
	// SignalForeground is the ONE-SHOT form: signal whatever job is in front
	// right now. It is what an interrupt means and it is all an interrupt
	// needs.
	SignalForeground(sig syscall.Signal) error
	// ForegroundJob names that job's process group, and SignalProcessGroup
	// signals it. An ESCALATION is built out of these two rather than out of
	// repeated SignalForeground calls: the ladder must keep the addressee it
	// started against, or a job that exits between two rungs hands the next
	// rung to whatever the person started in its place (nocx-uvac6.11).
	ForegroundJob() (int, error)
	SignalProcessGroup(pgid int, sig syscall.Signal) error
}

// runLease supervises one run request. It is created per RequestRun and is
// not safe for concurrent use: the OBSERVERS (the ring hook, the timers'
// goroutines, the lane callback) call its methods concurrently, but the
// verdict — firedReason — is read only after every observer is disarmed
// (disarm before the read), so a callback can never be mid-flight when the
// caller decides. State read by observers is guarded by mu.
type runLease struct {
	sudoWaiters         int
	sudoTicket          *sudoask.Ticket
	sudo                protectedSudoRun
	remoteSudoCancelled bool
	revokeSudo          func(lifecycle.AttemptID)
	sid                 session.ID
	ring                *outputRing // nil when there is no output observation
	lane                *laneState  // nil when there is no takeover observation
	attemptCompleted    func(lifecycle.AttemptID) bool
	cfg                 RunLeaseConfig
	// submissionDelivered is the broker-owned fact that the run request
	// reached at least one renderer. It is distinct from accountingStarted:
	// the latter is an authenticated lifecycle observation unavailable on
	// conventional shells. The lifecycle attempt bridge is separate and is
	// used only to name the exact ledger attempt.
	submissionDelivered bool

	// parkC is closed exactly once, by the quiet bound, to tell the broker
	// request to STOP WAITING WITHOUT WITHDRAWING. It is a channel and not a
	// context cancellation on purpose: cancelling the request's context is
	// what makes the broker send agent.runCancel and drop the pending id,
	// which is precisely the kill this bound no longer performs.
	parkC chan struct{}

	mu                sync.Mutex
	cancel            context.CancelCauseFunc
	wallTimer         *time.Timer
	wallDeadline      time.Time
	inactTimer        *time.Timer
	unwatch           func()
	lastOutput        time.Time
	output            int64
	accountingStarted bool
	firedReason       content.TerminationReason
	done              bool
	// turnEnded says the turn that owns this run has closed. A park that ends
	// afterwards owes nobody an answer — the model holding the run id is gone
	// — so its ending is not kept (run_park.go's finishParkedRunDetailed).
	turnEnded     bool
	suspended     bool
	cancelStarted bool
	cancelReason  content.TerminationReason
	// parked is set by the quiet bound and never cleared: it is a fact about
	// THIS wait, and a resumed wait is a new one. renewals counts how many
	// times the model answered "keep waiting" on this execution — carried on
	// the lease because the lease is what the run's bounds belong to, and
	// reported to the model so it can see it is in a loop.
	parked   bool
	renewals int
	// parkedEnd withdraws a parked request when no caller is waiting on it.
	parkedEnd func(reason content.TerminationReason) foregroundOutcome
	// stopClaimed says an explicit Stop owns this park's ending: the bound
	// paths must not withdraw the request or disarm the lease under it, and
	// the Stop must write nothing when one of them got there first.
	stopClaimed bool
	// pinnedAttempt is set by the authorized broker bind and survives
	// withdrawal of the request and removal of the broker bridge.
	pinnedAttempt lifecycle.AttemptID
}

// errRunParked is supervise's answer when the quiet bound asked the model
// instead of killing: not a failure and not a terminalization — the command
// is still running, and the caller must park the broker request rather than
// withdraw it. It never leaves the transport.
var errRunParked = errors.New("run lease: the quiet bound parked the run")

// setParkedEnd installs (or clears, with nil) the parked termination path.
func (l *runLease) setParkedEnd(end func(reason content.TerminationReason) foregroundOutcome) {
	l.mu.Lock()
	l.parkedEnd = end
	l.mu.Unlock()
}

// parkedEndPending reports whether the parked ending is still installed: an
// ending that has taken it owns the withdrawal, and one that fired before the
// path was installed owns nothing.
func (l *runLease) parkedEndPending() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.parkedEnd != nil
}

func (l *runLease) boundAttempt() lifecycle.AttemptID {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pinnedAttempt
}

// boundFired reports whether one of the lease's own bounds ended this run. It
// is the fact that separates a wait which ended under the model's feet — an
// answer the model still owes about the id it was given — from a turn the
// person cancelled, after which no model is left to ask.
func (l *runLease) boundFired() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.firedReason != ""
}

// endTurn records that the turn which owns this run has closed, so a park that
// ends from here on is not kept for an answer nobody can give.
func (l *runLease) endTurn() {
	l.mu.Lock()
	l.turnEnded = true
	l.mu.Unlock()
}

func (l *runLease) turnIsOver() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.turnEnded
}

// takeBack moves a parked lease back under a caller that is waiting again:
// the parked termination path is cleared and the new caller's cancellation
// installed in ONE critical section, so a bound firing in between can never
// find neither of them. It refuses when the run has already ended — a bound
// fired, the person cancelled the turn — which is what the continuation
// reports instead of waiting on an execution that is gone.
func (l *runLease) takeBack(cancel context.CancelCauseFunc) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done || l.firedReason != "" || l.cancelStarted {
		return false
	}
	l.parkedEnd = nil
	l.cancel = cancel
	return true
}

// remainingWallClock is what is left of the person's ceiling. Reported to
// the model with the quiet bound's question so "keep waiting" is a decision
// against a number rather than a reflex. Zero when no wall clock is armed.
func (l *runLease) remainingWallClock() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.wallDeadline.IsZero() {
		return 0
	}
	if d := time.Until(l.wallDeadline); d > 0 {
		return d
	}
	return 0
}

// isParked reports whether the quiet bound asked the model about this run
// AND no verdict has been reached since. The second half is what makes it
// safe to read as "keep this lease alive": a wall clock that fired while the
// model was being asked is a verdict, and a verdict always wins over a
// question — the ceiling ends the run whatever anybody was about to answer.
func (l *runLease) isParked() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.parked && l.firedReason == ""
}

// claimParkedStop takes the ONE decision this lease allows about an explicit
// Stop's ending: whoever claims it acts, and everyone else only reports.
//
// The park has already been taken out of the registry by the answer that
// named it, so this is the second half of one ownership question: a bound that
// fires in this instant (fire, cancelExecution) must not withdraw the request
// and disarm the lease under a Stop that is about to write an interrupt, and a
// Stop must not write when a bound has already ended the run. endedHere says
// another party already finished this ending, so the caller owes the model a
// verdict and not a second withdrawal.
func (l *runLease) claimParkedStop() (claimed, endedElsewhere bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done || l.firedReason != "" || l.cancelStarted || l.parkedEnd == nil {
		return false, true
	}
	l.stopClaimed = true
	return true, false
}

// supervise runs the broker request inline and returns its result or the
// outcome of the first bound to fire. Ending the request withdraws renderer
// authorization. The lease keeps the original attempt ID for its Stop verdict.
func (l *runLease) supervise(ctx context.Context, fn func(ctx context.Context) error) error {
	cfg := l.cfg
	enabled := cfg.WallClock > 0 || cfg.Inactivity > 0 || cfg.OutputBudget > 0
	ctx, cancel := context.WithCancelCause(ctx)
	// A PARKED LEASE IS NOT TORN DOWN. Its wall timer is the person's
	// ceiling, armed once at the first submission and never re-armed, so it
	// keeps running while the model is being asked and across every renewal
	// — which is what makes "renewals stop at the person's number" true by
	// construction rather than by a counter somebody has to remember to
	// check. The caller (RequestRun) hands the still-armed lease to the
	// parked-run registry and replaces its cancellation handle there.
	defer func() {
		if l.isParked() {
			return
		}
		cancel(nil)
		l.disarm()
	}()

	// The cancellation handle is armed before broker delivery even when the
	// ordinary lease bounds are disabled. agent.cancel owns this exact request,
	// so it must be able to withdraw it without restoring the old broad
	// foreground-session signal path.
	l.mu.Lock()
	l.cancel = cancel
	if l.cancelStarted {
		reason := l.cancelReason
		l.mu.Unlock()
		cancel(assistant.TurnEndedCause(reason))
		return context.Cause(ctx)
	}
	if enabled {
		if cfg.WallClock > 0 {
			// ARMED ONCE, HERE, AND NEVER AGAIN. Every continuation of this
			// run re-opens only the quiet interval; this deadline is the
			// person's ceiling and it keeps counting through every park and
			// every renewal. That is what makes the ceiling a ceiling
			// rather than a budget somebody has to remember to decrement.
			l.wallDeadline = time.Now().Add(cfg.WallClock)
			l.wallTimer = time.AfterFunc(cfg.WallClock, func() { l.fire(content.TermTimeout) })
		}
		if l.lane != nil {
			l.unwatch = l.lane.watch(l.sid, l.onLane)
		}
	}
	l.mu.Unlock()
	if enabled && l.ring != nil {
		l.ring.setWriteObserver(func(n int) { l.onOutput(n) })
	}

	// A lane already awaiting takeover (the report raced the run start)
	// suspends the bounds from the first byte. Exact cancellation remains
	// armed: it belongs to this assistant request, not to lane ownership.
	if enabled && l.lane != nil && l.lane.awaitingTakeover(l.sid) {
		l.mu.Lock()
		l.suspended = true
		l.mu.Unlock()
	}

	err := fn(ctx)

	// The quiet bound's outcome is read FIRST and returns without disarming:
	// no bound fired, and the command is
	// still running. errRunParked is the caller's signal to park the broker
	// request and ask the model.
	if l.isParked() {
		return errRunParked
	}

	// Disarm before the verdict: every trigger is stopped or neutered, so
	l.disarm()
	l.mu.Lock()
	reason := l.firedReason
	submitted := l.submissionDelivered
	l.mu.Unlock()
	if reason != "" {
		if !submitted {
			return &assistant.RunLeaseError{Reason: reason, Err: err, SubmissionExpired: true}
		}
		leaseErr, _ := l.stopError(reason, err)
		return leaseErr
	}
	return runRequestCause(ctx, err)
}

// superviseResume supervises a CONTINUATION of an execution that is already
// running: the model answered "keep waiting", so a new caller is waiting on
// the same broker request under the same lease.
//
// It is deliberately not supervise. supervise ARMS the bounds — the wall
// clock above all — and arming them again is precisely the bug this whole
// arrangement exists to avoid: a re-armed ceiling is a ceiling the model can
// push away by asking. So this re-points only the cancellation handle at the
// new caller's context (a bound firing must reach the goroutine that is
// actually waiting) and leaves every timer exactly as it was.
func (l *runLease) superviseResume(ctx context.Context, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	if !l.takeBack(cancel) {
		cancel(nil)
		l.mu.Lock()
		reason := l.firedReason
		cancelReason := l.cancelReason
		l.mu.Unlock()
		if reason != "" {
			leaseErr, _ := l.stopError(reason, context.Canceled)
			return leaseErr
		}
		if cancelReason != "" {
			return assistant.TurnEndedCause(cancelReason)
		}
		return context.Canceled
	}
	defer func() {
		if l.isParked() {
			return
		}
		cancel(nil)
		l.disarm()
	}()

	err := fn(ctx)

	if l.isParked() {
		return errRunParked
	}
	l.disarm()
	l.mu.Lock()
	reason := l.firedReason
	l.mu.Unlock()
	if reason != "" {
		leaseErr, _ := l.stopError(reason, err)
		return leaseErr
	}
	return runRequestCause(ctx, err)
}

// runRequestCause preserves why a broker request was withdrawn. The broker
// observes ctx.Err(), while the terminal decision needs the chosen cause.
func runRequestCause(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) && context.Cause(ctx) != nil {
		return context.Cause(ctx)
	}
	return err
}

// fire records the bound that ended the run and cancels the broker
// request's context. It runs on an observer's goroutine (a timer's, the
// pump's via the ring hook, the read loop's via the lane callback) and must
// not block: idempotent, first fire wins. The broker's own select observes
// the cancellation, drops the pending request id, and returns — a late
// resolution is answered "Unknown request id" (ADR-0026 item 16).
func (l *runLease) fire(reason content.TerminationReason) {
	l.mu.Lock()
	if l.done || l.firedReason != "" || l.suspended {
		l.mu.Unlock()
		return
	}
	l.firedReason = reason
	revokeSudo, attempt := l.revokeSudo, l.pinnedAttempt
	cancel := l.cancel
	parkedEnd := l.parkedEnd
	// A stop that claimed this park's ending withdraws it itself, in the same
	// breath as the interrupt it is about to write (see claimParkedStop).
	// Ending it here as well would disarm the lease under a byte that has not
	// gone out yet.
	if l.stopClaimed {
		parkedEnd = nil
	}
	l.parkedEnd = nil
	l.mu.Unlock()
	if revokeSudo != nil {
		revokeSudo(attempt)
	}
	// The parked callback withdraws the request when no caller is waiting.
	if parkedEnd != nil {
		parkedEnd(reason)
		return
	}
	if cancel != nil {
		cancel(nil)
	}
}

// onAttemptStart begins output and inactivity accounting at the authenticated
// lifecycle start. The ring lock is taken first so a write racing this
// callback is ordered: bytes completed before the start are ignored, while
// bytes written after it are counted exactly once.
//
// The observer is deliberately installed by supervise, before broker
// delivery. This method only opens the accounting interval; it never changes
// the observer under l.mu, preserving ring.mu → l.mu.
func (l *runLease) onAttemptStart() {
	if l.ring != nil {
		l.ring.mu.Lock()
		defer l.ring.mu.Unlock()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done || l.suspended || l.firedReason != "" || l.accountingStarted {
		return
	}
	l.accountingStarted = true
	l.output = 0
	l.lastOutput = time.Now()
	if l.cfg.Inactivity > 0 {
		l.inactTimer = time.AfterFunc(l.cfg.Inactivity, l.checkInactivity)
	}
}

// onOutput is the ring observer: it counts bytes for the budget and stamps
// the last-output time for the inactivity deadline after authenticated start.
// It runs under the ring's lock and never blocks — the budget check fires
// outside the lock.
func (l *runLease) onOutput(n int) {
	l.mu.Lock()
	if !l.accountingStarted || l.done || l.suspended || l.firedReason != "" {
		l.mu.Unlock()
		return
	}
	l.output += int64(n)
	l.lastOutput = time.Now()
	budget := l.cfg.OutputBudget
	hit := budget > 0 && l.output >= budget
	l.mu.Unlock()
	if hit {
		l.fire(content.TermOutputBudget)
	}
}

// checkInactivity is the inactivity timer's own callback — the timer
// re-arms itself while output flows, so the deadline is exact (silence
// since the LAST byte, never the last check). On genuine silence it PARKS
// the run: the model is asked whether the silence is expected, and the
// command is left running while it answers. A pending sudo card suspends
// this deadline until the person answers it.
func (l *runLease) checkInactivity() {
	l.mu.Lock()
	if !l.accountingStarted || l.done || l.suspended || l.parked || l.sudoWaiters > 0 || l.firedReason != "" {
		l.mu.Unlock()
		return
	}
	remaining := l.cfg.Inactivity - time.Since(l.lastOutput)
	if remaining > 0 {
		t := l.inactTimer
		l.mu.Unlock()
		if t != nil {
			t.Reset(remaining)
		}
		return
	}
	// SILENCE IS NOT A VERDICT. No firedReason is recorded — the execution
	// was not terminalized and content.TermInactivity is deliberately not
	// written here — and no context is cancelled, so the renderer is never
	// told to withdraw the command it is running. The park channel is what
	// releases the broker request's wait; the timers stay armed and the wall
	// clock keeps counting.
	l.parked = true
	parkC := l.parkC
	l.mu.Unlock()
	if parkC != nil {
		close(parkC)
	}
}

// resumeQuiet re-opens the quiet interval on a lease that parked: the model
// answered "keep waiting", so the silence is measured again from NOW under
// the (possibly narrower) bound this continuation asked for. The wall timer
// is untouched — that is the point of the whole arrangement.
func (l *runLease) resumeQuiet(quiet time.Duration, parkC chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done || l.firedReason != "" {
		return
	}
	l.parked = false
	l.renewals++
	l.parkC = parkC
	l.cfg.Inactivity = quiet
	l.lastOutput = time.Now()
	if l.inactTimer != nil {
		l.inactTimer.Stop()
		l.inactTimer = nil
	}
	if quiet > 0 && l.accountingStarted {
		l.inactTimer = time.AfterFunc(quiet, l.checkInactivity)
	}
}

// renewalCount is how many times the model answered "keep waiting" on this
// execution. Reported to the model so a loop is visible to the party in it.
func (l *runLease) renewalCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.renewals
}

// onLane is the lane-state callback, fired synchronously by the reporting
// goroutine (the read loop's agent.laneInteractivity handler) on every
// transition. When the lane enters awaiting-takeover the lease SUSPENDS:
// a TUI owns the lane, the human owns the execution, and the product's
// bounds no longer apply to it — killing an interactive program is exactly
// what decision 3 refuses to do. The run request stays pending until the
// renderer resolves (the human finishes, detaches or kills the program and
// the block freezes) or the renderer dies.
func (l *runLease) onLane() {
	l.mu.Lock()
	if l.done || l.suspended || l.firedReason != "" || !l.lane.awaitingTakeover(l.sid) {
		l.mu.Unlock()
		return
	}
	l.suspended = true
	l.mu.Unlock()
	l.disarm()
}

// disarm stops every trigger: the ring hook, both timers and the lane
// watch, and marks the lease done so an in-flight observer callback cannot
// act. Idempotent — called by onLane (suspension) and by supervise on both
// the success and the fired paths. Lock order: ring.mu alone first, then
// mu — the onOutput order.
func (l *runLease) disarm() {
	if l.ring != nil {
		l.ring.setWriteObserver(nil)
	}
	l.mu.Lock()
	l.done = true
	if l.wallTimer != nil {
		l.wallTimer.Stop()
		l.wallTimer = nil
	}
	if l.inactTimer != nil {
		l.inactTimer.Stop()
		l.inactTimer = nil
	}
	unwatch := l.unwatch
	l.unwatch = nil
	l.mu.Unlock()
	if unwatch != nil {
		unwatch()
	}
}

func (l *runLease) stopError(reason content.TerminationReason, err error) (*assistant.RunLeaseError, foregroundOutcome) {
	attempt := l.boundAttempt()
	outcome := stopAddressedAttempt(attempt, l.attemptCompleted)
	return &assistant.RunLeaseError{
		Reason:           reason,
		Err:              err,
		EntryID:          string(attempt),
		StopOutcome:      string(outcome),
		StopUnconfirmed:  outcome == foregroundUnreconciled,
		StopAlreadyEnded: outcome == foregroundNothingRunning,
	}, outcome
}

// cancelExecution withdraws the broker request and returns the verdict for
// its own attempt. A completed lease or a repeated cancellation is inert.
func (l *runLease) cancelExecution(reason content.TerminationReason) foregroundOutcome {
	l.mu.Lock()
	if l.done || l.cancelStarted {
		l.mu.Unlock()
		return foregroundNothingRunning
	}
	l.cancelStarted = true
	l.cancelReason = reason
	revokeSudo := l.revokeSudo
	attempt := l.pinnedAttempt
	cancel := l.cancel
	parkedEnd := l.parkedEnd
	if l.stopClaimed {
		// The explicit stop owns this ending; it withdraws the request after
		// writing the interrupt. Nothing is written by a cancellation.
		parkedEnd = nil
	}
	l.parkedEnd = nil
	l.mu.Unlock()
	if revokeSudo != nil {
		revokeSudo(attempt)
	}
	if parkedEnd != nil {
		return parkedEnd(reason)
	}
	if cancel == nil {
		// The control attached this lease before supervise armed the broker
		// request. Nothing owned by the assistant exists yet: mark the
		// cancellation for supervise to consume, but never signal whatever
		// unrelated foreground group happens to be in the session.
		return foregroundNothingRunning
	}
	outcome := stopAddressedAttempt(l.boundAttempt(), l.attemptCompleted)
	cancel(assistant.TurnEndedCause(reason))
	return outcome
}

// effectiveRunLease returns the bounds THIS run is supervised under: the
// config named by WithRunLease when it names any bound (the package default
// otherwise), with both time bounds replaced by the person's current
// settings whenever a registry is wired.
//
// THIS IS THE SETTINGS→LEASE PATH, and it is read here — once, when a run
// starts — deliberately. The value is snapshotted into the lease at
// construction and never re-read, so changing a number changes what the NEXT
// command is bound by and can never move a bound under a command that is
// already running. A person raising the ceiling does not rescue the command
// that is about to be killed; a person lowering it does not kill one
// mid-flight.
func (s *WSServer) effectiveRunLease() RunLeaseConfig {
	cfg := defaultRunLease
	if s.runLeaseCfg.WallClock > 0 || s.runLeaseCfg.Inactivity > 0 || s.runLeaseCfg.OutputBudget > 0 {
		cfg = s.runLeaseCfg
	}
	if s.settings == nil {
		return cfg
	}
	if v, err := s.settings.GetNumber(settings.AgentRunWallClockMinutes); err == nil {
		cfg.WallClock = settingMinutes(v)
	}
	if v, err := s.settings.GetNumber(settings.AgentRunQuietMinutes); err == nil {
		cfg.Inactivity = settingMinutes(v)
	}
	return cfg
}

// runLeaseIntegrationAvailable reports whether sid currently has an
// authenticated shell-integration lifecycle lane. The integration axis owns
// the current status; the lane registry proves the corresponding lane exists.
// Snapshot both under their locks and never hold either across a broker call.
func (s *WSServer) runLeaseIntegrationAvailable(sid session.ID) bool {
	if s.lifecyclePub == nil {
		return false
	}
	s.integrationMu.Lock()
	st, ok := s.integrations[sid]
	integrated := ok && st.status == IntegrationIntegrated
	s.integrationMu.Unlock()
	if !integrated {
		return false
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	for _, owner := range s.lifecycleLanes {
		if owner == sid {
			return true
		}
	}
	return false
}

// newRunLease builds the lease supervising one run on sid. The session's
// replay ring provides output counts and its lane state signals takeover.
func (s *WSServer) newRunLease(sid session.ID, cfg RunLeaseConfig) *runLease {
	l := &runLease{
		sid:              sid,
		lane:             s.laneInteractivity,
		cfg:              cfg,
		parkC:            make(chan struct{}),
		attemptCompleted: s.attemptCompleted,
	}
	if rx := s.getRx(sid); rx != nil {
		l.ring = rx.ring
	}
	return l
}
