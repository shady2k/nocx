package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/content"
)

// RunLeaseBound names a lease bound whose enforcement depends on the
// authenticated shell-integration lifecycle.
type RunLeaseBound string

const (
	RunLeaseBoundInactivity RunLeaseBound = "inactivity"
	RunLeaseBoundOutput     RunLeaseBound = "output"
)

// RunLeaseUnavailableBounds maps the configured integration-dependent bounds
// to their wire names. The transport still uses needsShellIntegration as the
// single gate for checking lifecycle availability.
func RunLeaseUnavailableBounds(inactivity, output bool) []RunLeaseBound {
	var bounds []RunLeaseBound
	if inactivity {
		bounds = append(bounds, RunLeaseBoundInactivity)
	}
	if output {
		bounds = append(bounds, RunLeaseBoundOutput)
	}
	return bounds
}

// RunLeaseDegradation carries the bounds that could not be armed for one
// assistant run. It is mutable because the renderer requester discovers the
// availability while the stream is executing, before terminalize publishes
// the final run state.
type RunLeaseDegradation struct {
	mu     sync.Mutex
	bounds []RunLeaseBound
}

func NewRunLeaseDegradation() *RunLeaseDegradation {
	return &RunLeaseDegradation{}
}

func (d *RunLeaseDegradation) Add(bounds ...RunLeaseBound) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, bound := range bounds {
		if bound == "" {
			continue
		}
		seen := false
		for _, existing := range d.bounds {
			if existing == bound {
				seen = true
				break
			}
		}
		if !seen {
			d.bounds = append(d.bounds, bound)
		}
	}
}

func (d *RunLeaseDegradation) Bounds() []RunLeaseBound {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]RunLeaseBound(nil), d.bounds...)
}

type runLeaseDegradationContextKey struct{}

func WithRunLeaseDegradation(ctx context.Context, degradation *RunLeaseDegradation) context.Context {
	return context.WithValue(ctx, runLeaseDegradationContextKey{}, degradation)
}

func RunLeaseDegradationFromContext(ctx context.Context) *RunLeaseDegradation {
	if ctx == nil {
		return nil
	}
	degradation, _ := ctx.Value(runLeaseDegradationContextKey{}).(*RunLeaseDegradation)
	return degradation
}

// FrameRegion is an absolute buffer row span [Start, End) of a session's
// screen. The owning runtime interprets it against its current buffer and
// returns the same range with the captured buffer identity. Nil means "the
// visible screen".
type FrameRegion struct {
	Start int
	End   int
}

// ScreenCaptureSource reads a session's screen from its owning backend
// runtime. The capture body stays opaque here: the helper publishes one
// coherent frame, and the executor decodes only the fields its result contract
// needs (including its absolute row range and buffer identity), never the full
// frame type.
type ScreenCaptureSource interface {
	// RequestScreen reads sessionID's screen from its owning backend runtime
	// and returns the capture body (rows, cursor, absolute range, identity).
	// A session the run cannot read must be refused HERE or before: the
	// capability check happens before this call, and a failed capture is a
	// returned error, never a hang.
	RequestScreen(ctx context.Context, sessionID string, region *FrameRegion) (json.RawMessage, error)
}

// SessionReadSources are the backend-owned sources used by the worker tool
// endpoint's session.read executor. A nil member fails closed when that read
// path is invoked; production composition supplies both from the transport.
type SessionReadSources struct {
	Sessions      SessionSource
	ScreenCapture ScreenCaptureSource
}

// RendererRequester is the assistant's live-session command-submission seam.
// Command submission remains renderer-orchestrated; it is independent of the
// narrow backend-owned screen-capture source.
type RendererRequester interface {
	// RequestRun asks the renderer to submit command to sessionID's lane
	// through the same submit path a person uses — the renderer's ordinary
	// orchestration (block, ledger entry, attempt, output artifact, all
	// minted at submit; design §4.1) — to wait for the completion, and to
	// resolve with the run body: the entry id, the exit status and a window
	// of the output (design §4.4). The backend never writes to the PTY
	// (design §2.1 — rejected, not open for re-litigation). A session the
	// run cannot use must be refused HERE or before: the capability check
	// happens before this call, and a refused or failed submission is a
	// returned error, never a hang.
	RequestRun(ctx context.Context, sessionID string, command string) (json.RawMessage, error)
}

// RunOrigin identifies the exact Ask action that requested a command.
// It is carried from the kernel's recorded attempt, never from model arguments.
type RunOrigin struct {
	RunID         string
	TurnEntryID   string
	ActionEntryID string
}

type runOriginContextKey struct{}

func WithRunOrigin(ctx context.Context, origin RunOrigin) context.Context {
	return context.WithValue(ctx, runOriginContextKey{}, origin)
}

func RunOriginFromContext(ctx context.Context) (RunOrigin, bool) {
	origin, ok := ctx.Value(runOriginContextKey{}).(RunOrigin)
	return origin, ok
}

// RunDecision is what a continuation says about a run the quiet bound asked
// about: keep waiting, or stop it. Two values and no third — "do nothing" is
// not an answer a party who was asked may give, and leaving a command
// running with nobody watching is what the bound exists to prevent.
type RunDecision string

const (
	// RunKeepWaiting re-attaches to the SAME execution. It never re-submits
	// the command: the renderer was never told to cancel and the process has
	// been running the whole time.
	RunKeepWaiting RunDecision = "continue"
	// RunStop terminalizes the execution — INT → TERM → KILL against its own
	// process group — and the run reports the stop, not a timeout.
	RunStop RunDecision = "stop"
)

// ErrRunNotWaiting is the answer to a continuation that names a run id nothing
// in the backend is waiting on any more: the run was answered by an ending
// nobody was waiting for, the id was never real, or its park was already read.
//
// IT SAYS NOTHING ABOUT THE COMMAND, AND THAT IS THE POINT (review finding 1 of
// ALX-2919). "Nothing is waiting here" and "the command ended" are different
// facts: a wait that expired says nothing to the program it was waiting on, so
// the program may still be running. The sentence this value carries is read by
// the model, so it may not claim a completion — or a delivery — that nothing
// established.
//
// IT IS AN ANSWER AND NOT A FAILED RUN, and the distinction is the whole
// reason it is a named value. A command can finish in the moment between
// nocx asking about its silence and the model answering — that is a RACE THE
// MODEL CANNOT WIN and did nothing wrong by losing. Killing the turn for it
// would punish the model for answering a question we asked. The kernel turns
// this into a sentence the model reads and carries on from, the way it
// already does for a refusal and for a lease bound.
var ErrRunNotWaiting = errors.New("no command is waiting under that run id — nocx is no longer waiting on it, which says nothing about whether the command is still running")

// RunWaiter is the continuation seam of the run lease's quiet bound
// (ADR-0020 decision 2, nocx-6dzxq). It is deliberately SEPARATE from
// RendererRequester rather than a fifth method on it: a requester with no
// parked run to continue implements nothing, and session.wait says so
// honestly instead of every fake in the tree growing a method it has no
// answer for. The transport implements both.
//
// The runID is the one the still-running answer named. It is not a session,
// not a command and not a ledger entry: it is the exact execution the model
// was asked about, so an answer can never land on a different command that
// happens to be running in the same pane.
type RunWaiter interface {
	RequestRunWait(ctx context.Context, runID string, decision RunDecision) (json.RawMessage, error)
}

// runQuietBoundContextKey carries the model's own quiet bound for ONE call
// from the tool executor down to the transport that arms the lease.
//
// It travels in the context rather than in RequestRun's signature for the
// reason RunLeaseDegradation does: the bound is per-call wiring that only
// the transport consumes, the interface is implemented by every fake in the
// tree, and a fifth parameter on a seam four packages deep buys nothing that
// a context value does not.
type runQuietBoundContextKey struct{}

type runWaitSessionContextKey struct{}

// WithRunWaitSession binds a continuation to the calling Ask's session.
func WithRunWaitSession(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, runWaitSessionContextKey{}, sessionID)
}

// RunWaitSessionFromContext returns the session authorized for this call.
func RunWaitSessionFromContext(ctx context.Context) string {
	sid, _ := ctx.Value(runWaitSessionContextKey{}).(string)
	return sid
}

// WithRunQuietBound states the quiet bound this ONE call asked for. Zero (or
// absent) means the call asked for nothing and the person's setting applies
// unchanged. It is an ASK: the transport clamps it to the person's ceiling
// and never widens past it (ADR-0047 — a program may ask; it never chooses).
func WithRunQuietBound(ctx context.Context, d time.Duration) context.Context {
	if d <= 0 {
		return ctx
	}
	return context.WithValue(ctx, runQuietBoundContextKey{}, d)
}

// RunQuietBoundFromContext reads the quiet bound this call asked for.
func RunQuietBoundFromContext(ctx context.Context) time.Duration {
	if ctx == nil {
		return 0
	}
	d, _ := ctx.Value(runQuietBoundContextKey{}).(time.Duration)
	return d
}

// RunStillRunningError is the QUIET BOUND'S QUESTION, and it is not a
// failure: nothing was terminalized, the command is still executing, and the
// renderer was never told to cancel. It exists because the model is reachable
// only through a tool result, so the attempt has to END in order to ask —
// see internal/transport/run_park.go for why the alternative (a new
// mid-run push) was refused.
//
// It carries what the model needs to answer: which run to answer about, the
// bound that fired, how much of the person's ceiling is left, and how many
// times this same question has already been answered on this execution.
type RunStillRunningError struct {
	// RunID is the handle session.wait continues or stops the execution
	// with.
	RunID string
	// Quiet is the silence bound that fired.
	Quiet time.Duration
	// Remaining is what is left of the person's wall-clock ceiling. It is
	// the number that makes "keep waiting" a decision rather than a reflex:
	// the model can see that the command cannot outlive it.
	Remaining time.Duration
	// Renewals is how many times "keep waiting" has already been answered
	// for this execution. Zero on the first ask.
	Renewals int
	// ClampedFrom is what this call asked for when it asked for MORE than
	// the person allows, and zero otherwise. A clamp is stated, never
	// silent.
	ClampedFrom time.Duration
	// EntryID is the ledger entry the renderer minted for the command. It
	// is here for the same reason RunLeaseError carries one: the block
	// EXISTS — a person is looking at it — and the command→turn edge must be
	// written even though this call is ending without the command's result.
	// Empty when the store wrote no row.
	EntryID string
}

func (e *RunStillRunningError) Error() string {
	return "run still running: " + RunStillRunningSentence("", e)
}

// RunStillRunningSentence is what the model reads. It names the bound that
// fired, its value, what is left of the ceiling, and the continuation — in
// words, because the model acts on the sentence and not on a reason code.
//
// The person is deliberately not mentioned as somebody to wake: the ladder
// is "the lease asks the model; the model may ask the person if it needs
// to", and which of those the model does is its own judgement, taken through
// the paths it already has.
func RunStillRunningSentence(tool string, e *RunStillRunningError) string {
	if e == nil {
		return ""
	}
	call := "the command"
	if tool != "" {
		call = "your call to " + tool
	}
	s := "STILL RUNNING: " + call + " has printed nothing for " +
		humanDuration(e.Quiet) + " and has NOT been stopped — it is still executing. " +
		"Judge whether that silence is expected for this command: a stuck mount, a compile with no progress output and a wedged process all look like this. " +
		"Answer with session.wait on run id " + e.RunID +
		": \"continue\" keeps waiting on the SAME execution (it is not restarted), \"stop\" ends it. " +
		"It will be stopped anyway in " + humanDuration(e.Remaining) + ", which is the limit the person set and which you cannot extend."
	if e.Renewals > 0 {
		s += " You have already chosen to keep waiting " + plural(e.Renewals, "time", "times") + " on this command."
	}
	if e.ClampedFrom > 0 {
		s += " You asked for a quiet bound of " + humanDuration(e.ClampedFrom) +
			"; the person's limit is " + humanDuration(e.Quiet) + ", so that is what was used."
	}
	return s
}

// humanDuration writes a lease bound in words, always — "10 minutes",
// "90 seconds" as "1 minute 30 seconds" — so the number the model is told is
// spelled the way the settings screen spells it and the way the rest of the
// sentence around it is spelled. Go's own "1m30s" was the one token in that
// paragraph a reader had to decode, and a bound the model misreads is a
// bound it plans badly against.
func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "no time at all"
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		s := int(d / time.Second)
		if s == 0 {
			return "under a second"
		}
		return plural(s, "second", "seconds")
	}
	minutes := int(d / time.Minute)
	seconds := int((d % time.Minute) / time.Second)
	if seconds == 0 {
		return plural(minutes, "minute", "minutes")
	}
	return plural(minutes, "minute", "minutes") + " " + plural(seconds, "second", "seconds")
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func plural(n int, one, many string) string {
	return strconv.Itoa(n) + " " + pluralWord(n, one, many)
}

// RunLeaseError reports why a run wait ended and the verdict of any Stop
// for its execution. EntryID identifies the backend's original attempt when
// the broker authorized that binding.
type RunLeaseError struct {
	Reason            content.TerminationReason
	Err               error
	EntryID           string
	SubmissionExpired bool
	// StopUnconfirmed reports that the original attempt may still be running.
	StopUnconfirmed bool
	// StopOutcome carries the Stop policy's outcome for presentation.
	StopOutcome string
	// StopAlreadyEnded records exact completion before any Stop delivery.
	StopAlreadyEnded bool
}

func (e *RunLeaseError) Error() string {
	return fmt.Sprintf("run lease: %s: %v", e.Reason, e.Err)
}

func (e *RunLeaseError) Unwrap() error { return e.Err }

// RunLeaseSentence names the outcome of the lease bound. Both the model-facing
// tool result and the transport runState use this vocabulary.
func RunLeaseSentence(reason content.TerminationReason, submissionExpired bool) string {
	if submissionExpired {
		return "the run submission expired before execution started"
	}
	switch reason {
	case content.TermTimeout:
		return "the command did not finish within its wall-clock deadline and was terminalized"
	case content.TermInactivity:
		// Reachable only for a lease with no quiet-bound answerer at all.
		// The ordinary path no longer terminalizes on silence: it parks and
		// asks (RunStillRunningSentence).
		return "the command was terminalized for inactivity: it produced no output for too long"
	case content.TermAgentDeclined:
		return "you were asked whether to keep waiting for this command and answered stop, so it was ended"
	case content.TermOutputBudget:
		return "the command was terminalized: its output exceeded the budget, and was bounded rather than truncated"
	default:
		return "the command was terminalized by its lease"
	}
}

// RunLeaseOutcomeSentence is the ONE sentence a lease error is described by,
// in the model's words and in the block's. RunLeaseSentence names the bound;
// this adds the one case where the bound's decision was made and its effect
// was not shown — a stop that could not be confirmed (ALX-2836).
func RunLeaseOutcomeSentence(e *RunLeaseError) string {
	if e == nil {
		return ""
	}
	if e.StopAlreadyEnded {
		return "the original command had already finished"
	}
	if e.StopUnconfirmed {
		sentence := RunStopUnconfirmedSentence(e.StopOutcome)
		switch e.Reason {
		case content.TermTimeout:
			return "the command reached its wall-clock deadline and " + sentence
		case content.TermOutputBudget:
			return "the command's output exceeded the budget and " + sentence
		default:
			return sentence
		}
	}
	return RunLeaseSentence(e.Reason, e.SubmissionExpired)
}

// RunStopUnconfirmedSentence names a stop that was decided and not shown. The
// outcome is the session.signal vocabulary, and each word means something
// different to a reader: unavailable because there is nothing here to signal,
// held because the shell has not begun the command, unproven over a command
// that may well still be running, or answered by nothing at all because the
// run never named the execution it was stopping.
func RunStopUnconfirmedSentence(outcome string) string {
	switch outcome {
	case "unsupported":
		return "this session has no local process group nocx can signal, so the stop was not delivered and the command may still be running"
	case "held":
		return "the stop is waiting for a command the shell has not started yet, so nothing has been signalled and the command may still be running"
	case "unreconciled":
		return "nocx could not confirm the command stopped, so it may still be running"
	default:
		return "the stop did not name the command it was meant to end, so nocx cannot say the stop reached it and the command may still be running"
	}
}

// RunLeaseUnavailableSentence names a bound that could not be armed because
// shell integration was unavailable. This is separate from RunLeaseSentence:
// one describes a bound that ended a command, while the other describes a
// bound that never applied and therefore must not become a termination reason.
func RunLeaseUnavailableSentence(bound RunLeaseBound) string {
	switch bound {
	case RunLeaseBoundInactivity:
		return "the inactivity bound is not active because shell integration is unavailable"
	case RunLeaseBoundOutput:
		return "the output bound is not active because shell integration is unavailable"
	default:
		return "this lease bound is not active because shell integration is unavailable"
	}
}
