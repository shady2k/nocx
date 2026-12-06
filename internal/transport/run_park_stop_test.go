package transport

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/sudoask"
)

// Park a real broker request for a known lifecycle attempt, on the same
// session that supplies the foreground spy.
func newParkedStop(t *testing.T, s *heldStopStand, attempt lifecycle.AttemptID) (*WSServer, *runLease, string) {
	t.Helper()
	conn := &runAttemptTestConn{name: "renderer"}
	broker := NewBroker(
		func() []Conn { return []Conn{conn} },
		func(Conn, string, json.RawMessage) error { return nil },
	)
	_, logger := logtest.New(t)
	ws := &WSServer{broker: broker, lifecyclePub: s.pub, registry: s.ws.registry, log: logger}
	ws.RegisterLifecycleLane(s.lane, session.ID(s.sid))
	lease := ws.newRunLease(session.ID(s.sid), RunLeaseConfig{})
	kind := RequestKind{
		NotifyMethod:  "test.runRequest",
		ResolveMethod: "test.runResolved",
		NoClientErr:   errors.New("no renderer"),
		Resolve:       func(json.RawMessage) (json.RawMessage, error) { return json.RawMessage("{}"), nil },
	}
	park := make(chan struct{})
	close(park)
	var body json.RawMessage
	requestID, err := broker.RequestParkable(t.Context(), kind,
		map[string]string{"sessionId": s.sid}, &body, park)
	if !errors.Is(err, ErrRequestParked) {
		t.Fatalf("RequestParkable = %v, want ErrRequestParked", err)
	}
	broker.registerRunLease(requestID, lease)
	if attempt != "" && !bindFixtureRunAttempt(broker, requestID, string(attempt), conn, lease.sid) {
		t.Fatal("the run request refused its own attempt binding")
	}
	ws.parkRun(lease.sid, requestID, kind, lease)
	return ws, lease, requestID
}

func TestRequestRunWait_StopWithoutBoundTargetNeverReadsForeground(t *testing.T) {
	for _, state := range []string{"started", "unstarted", "unknown", "missing", "unbound", "different attempt completed", "original completed"} {
		t.Run(state, func(t *testing.T) {
			s := newHeldStopStand(t)
			s.establish(t)
			s.recorder.fakeForeground.Store(true)
			s.submit(t, 5, "sleep 30")
			original := lifecycle.AttemptID(s.appAttemptID)
			if state != "unstarted" && state != "different attempt completed" {
				s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))
			}
			bound := original
			switch state {
			case "unknown":
				if err := s.pub.TransportLost("T"); err != nil {
					t.Fatalf("lose lifecycle transport: %v", err)
				}
				projection, ok := s.pub.Attempt(original)
				if !ok || projection.State != lifecycle.AttemptUnknown {
					t.Fatalf("transport loss left original at %v, found=%v, want Unknown", projection.State, ok)
				}
			case "different attempt completed":
				s.ingest(t, lifecyclePromptEvt())
				s.ingest(t, lifecyclePromptEvt())
				s.submit(t, 6, "true")
				s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(2)), "true"))
				s.ingest(t, lifecycleCompleteEvt(s.shellIDFor(2), 0, lifecycleFence(0x42)))
			case "missing":
				bound = "missing-attempt"
			case "unbound":
				bound = ""
			case "original completed":
				s.ingest(t, lifecycleCompleteEvt(s.shellIDFor(1), 0, lifecycleFence(0x41)))
			}

			ws, lease, requestID := newParkedStop(t, s, bound)
			_, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, assistant.RunStop)
			leaseErr := leaseErrorOf(t, err)
			// THE ONE STATE THAT MAY WRITE, and it must. A stopped attempt that
			// is open, started and in front is exactly what an addressed Stop
			// exists for; every other row here is a Stop with nothing it may
			// address, and a byte there would land in somebody else's line.
			if state == "started" {
				if got := s.recorder.interrupts(); got != 1 {
					t.Fatalf("interrupts=%d, want exactly one byte for a started attempt", got)
				}
			} else {
				s.recorder.assertNoStopDelivery(t)
			}
			if leaseErr.EntryID != string(bound) || lease.boundAttempt() != bound {
				t.Fatalf("lease error names %q and lease names %q, want %q", leaseErr.EntryID, lease.boundAttempt(), bound)
			}
			if _, ok := ws.broker.runAttemptForLease(lease); ok {
				t.Fatal("the broker bridge outlived the parked run")
			}
			alreadyEnded := state == "original completed"
			if alreadyEnded {
				if !leaseErr.StopAlreadyEnded || leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundNothingRunning) {
					t.Fatalf("Stop = %+v, want exact completion without delivery", *leaseErr)
				}
				return
			}
			if leaseErr.StopAlreadyEnded || !leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundUnreconciled) {
				t.Fatalf("Stop = %+v, want unreconciled", *leaseErr)
			}
			sentence := assistant.RunLeaseOutcomeSentence(leaseErr)
			if !strings.Contains(sentence, "may still be running") || strings.Contains(sentence, "was sent") {
				t.Fatalf("Stop sentence claims delivery or omits uncertainty: %q", sentence)
			}
		})
	}
}

// THE CEILING CAN FIRE WHILE THE MODEL IS STILL DECIDING (review finding 1 of
// ALX-2919). The park is then gone from the live registry before the answer
// arrives, and that answer used to be "nothing is waiting here" — which the
// kernel repeated to the model as "the command finished or was stopped". The
// WAIT is what expired; nothing signalled the command, which may still be
// running. So both decisions about that run id carry the verdict of the same
// Stop policy every other ending uses: NOT STOPPED while the original attempt
// is open, or unknown, or missing.
func TestRequestRunWait_AfterTheParkExpiredReportsNotStopped(t *testing.T) {
	for _, decision := range []assistant.RunDecision{assistant.RunStop, assistant.RunKeepWaiting} {
		t.Run(string(decision), func(t *testing.T) {
			s := newHeldStopStand(t)
			s.establish(t)
			s.recorder.fakeForeground.Store(true)
			s.submit(t, 5, "sleep 30")
			original := lifecycle.AttemptID(s.appAttemptID)
			s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

			ws, lease, requestID := newParkedStop(t, s, original)
			// The person's ceiling expires before the model answers.
			lease.fire(content.TermTimeout)

			_, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, decision)
			leaseErr := leaseErrorOf(t, err)
			s.recorder.assertNoStopDelivery(t)
			if leaseErr.EntryID != string(original) || leaseErr.StopAlreadyEnded ||
				!leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundUnreconciled) {
				t.Fatalf("%s after the park expired = %+v, want an unconfirmed Stop for %q", decision, *leaseErr, original)
			}
			sentence := assistant.RunLeaseOutcomeSentence(leaseErr)
			if !strings.Contains(sentence, "may still be running") || strings.Contains(sentence, "was sent") {
				t.Fatalf("the answer claims delivery or omits the uncertainty: %q", sentence)
			}
			// READ ONCE. A second answer about the same id has no verdict left
			// to carry, and says so without inventing an outcome.
			if _, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, decision); !errors.Is(err, assistant.ErrRunNotWaiting) {
				t.Fatalf("the second answer = %v, want the honest no-wait answer", err)
			}
			s.recorder.assertNoStopDelivery(t)
		})
	}
}

// AND THE SAME ANSWER FOLLOWS THE AUTHENTICATED FACTS AS THEY STAND WHEN THE
// MODEL ASKS. A command that finished after the wait expired, authenticated by
// the lifecycle for that exact attempt, reads as already ended — no delivery
// was made and none is claimed.
func TestRequestRunWait_AfterTheParkExpiredReportsExactCompletion(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	original := lifecycle.AttemptID(s.appAttemptID)
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	ws, lease, requestID := newParkedStop(t, s, original)
	lease.fire(content.TermTimeout)
	s.ingest(t, lifecycleCompleteEvt(s.shellIDFor(1), 0, lifecycleFence(0x41)))

	_, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, assistant.RunStop)
	leaseErr := leaseErrorOf(t, err)
	s.recorder.assertNoStopDelivery(t)
	if !leaseErr.StopAlreadyEnded || leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundNothingRunning) {
		t.Fatalf("answer = %+v, want the exact completion without a delivery", *leaseErr)
	}
	if leaseErr.EntryID != string(original) {
		t.Fatalf("answer names %q, want %q", leaseErr.EntryID, original)
	}
}

// A CONTINUATION STOPS ITS OWN ASK'S COMMAND AND NOBODY ELSE'S (review finding
// of nocx-koa81). The park registry is one table for the whole server, so a
// runId learned anywhere would otherwise address a command outside the
// caller's grant — and with an addressed Stop that means writing Ctrl+C into
// another session.
func TestRequestRunWait_RefusesAnotherSessionsPark(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	original := lifecycle.AttemptID(s.appAttemptID)
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	ws, lease, requestID := newParkedStop(t, s, original)
	_, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), "another-session"), requestID, assistant.RunStop)
	if !errors.Is(err, assistant.ErrRunNotWaiting) {
		t.Fatalf("foreign Stop = %v, want ErrRunNotWaiting", err)
	}
	s.recorder.assertNoStopDelivery(t)
	if _, ok := ws.broker.runAttemptForLease(lease); !ok {
		t.Fatal("the foreign Stop consumed the park; its own Ask can no longer answer for it")
	}

	// The park is still there for the session it belongs to, and that answer
	// is the ordinary Stop verdict rather than the no-wait refusal.
	if _, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, assistant.RunStop); errors.Is(err, assistant.ErrRunNotWaiting) {
		t.Fatalf("the owning Ask was refused its own park: %v", err)
	}
}

// A BOUND THAT ENDED THE RUN FIRST FORBIDS THE BYTE (review finding of
// nocx-koa81). The answer has taken the park out of the registry, but the
// lease's own ending is what decides whether an interrupt may still be
// written — the Stop owns the ending or it does not, and nothing in between.
func TestRequestRunWait_StopClaimedByAnEndingWritesNothing(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	original := lifecycle.AttemptID(s.appAttemptID)
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	ws, lease, requestID := newParkedStop(t, s, original)
	p, expired, ok := ws.parkedRuns.takeAnswer(requestID, session.ID(s.sid))
	if !ok || p == nil || expired != nil {
		t.Fatal("the answer did not take the live park")
	}
	// The ceiling fires between the answer taking the park and the Stop acting.
	lease.fire(content.TermTimeout)

	leaseErr := ws.endParkedRun(assistant.WithRunWaitSession(t.Context(), s.sid), p, content.TermAgentDeclined)
	s.recorder.assertNoStopDelivery(t)
	if !leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("Stop = %+v, want an unconfirmed ending that wrote nothing", *leaseErr)
	}
}

// THE SAME STAND MUST WRITE WHEN THE STOP WINS. Without this control the case
// above would pass on a server that cannot address an attempt at all — which
// is exactly how the first version of it proved nothing (review finding of
// nocx-koa81).
func TestRequestRunWait_StopThatWinsWritesTheByte(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	original := lifecycle.AttemptID(s.appAttemptID)
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	ws, _, requestID := newParkedStop(t, s, original)
	p, expired, ok := ws.parkedRuns.takeAnswer(requestID, session.ID(s.sid))
	if !ok || p == nil || expired != nil {
		t.Fatal("the answer did not take the live park")
	}
	leaseErr := ws.endParkedRun(assistant.WithRunWaitSession(t.Context(), s.sid), p, content.TermAgentDeclined)
	if got := s.recorder.interrupts(); got != 1 {
		t.Fatalf("interrupts=%d, want one byte for the winning Stop", got)
	}
	if leaseErr.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("Stop = %+v, want an unconfirmed ending", *leaseErr)
	}
}

// A BOUND THAT FIRED BEFORE THE PARKED PATH WAS INSTALLED TOOK NOTHING, so the
// answer that takes the park afterwards owes the cleanup. Without it the
// broker keeps a bridge to a lease nobody owns (review finding of nocx-koa81).
func TestRequestRunWait_EndingThatPrecededTheParkStillWithdraws(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	original := lifecycle.AttemptID(s.appAttemptID)
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	ws, lease, requestID := newParkedStop(t, s, original)
	// The window this is about: the ending fires while its parked path is not
	// installed, so nothing is withdrawn; the path is installed afterwards and
	// the park stays published with an ending already behind it.
	lease.setParkedEnd(nil)
	lease.fire(content.TermTimeout)
	lease.setParkedEnd(func(reason content.TerminationReason) foregroundOutcome {
		return ws.finishParkedRun(requestID, lease, reason)
	})

	p, expired, ok := ws.parkedRuns.takeAnswer(requestID, session.ID(s.sid))
	if !ok || p == nil || expired != nil {
		t.Fatal("the answer did not take the park the ending left behind")
	}
	leaseErr := ws.endParkedRun(assistant.WithRunWaitSession(t.Context(), s.sid), p, content.TermAgentDeclined)
	s.recorder.assertNoStopDelivery(t)
	if leaseErr.StopOutcome != string(foregroundUnreconciled) {
		t.Fatalf("Stop = %+v, want an unconfirmed ending", *leaseErr)
	}
	if _, still := ws.broker.runAttemptForLease(lease); still {
		t.Fatal("the broker bridge outlived a park an ending had already left behind")
	}
}

func TestRunLease_EndingsDoNotReadUnboundForeground(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	original := lifecycle.AttemptID(s.appAttemptID)
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	for _, end := range []string{"timeout", "resumed timeout", "turn cancellation"} {
		t.Run(end, func(t *testing.T) {
			lease := s.ws.newRunLease(session.ID(s.sid), RunLeaseConfig{})
			lease.pinnedAttempt = original
			lease.submissionDelivered = true
			run := lease.supervise
			if end == "resumed timeout" {
				run = lease.superviseResume
			}
			err := run(t.Context(), func(ctx context.Context) error {
				if end == "turn cancellation" {
					if outcome := lease.cancelExecution(content.TermUserKilled); outcome != foregroundUnreconciled {
						t.Fatalf("cancel = %q, want unreconciled", outcome)
					}
				} else {
					lease.fire(content.TermTimeout)
				}
				return ctx.Err()
			})
			s.recorder.assertNoStopDelivery(t)
			if end == "turn cancellation" {
				if reason, ok := assistant.TurnEndedReason(err); !ok || reason != content.TermUserKilled {
					t.Fatalf("caller got %v, want the user cancellation cause", err)
				}
			} else {
				leaseErr := leaseErrorOf(t, err)
				if leaseErr.EntryID != string(original) || !leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundUnreconciled) {
					t.Fatalf("lease ending = %+v, want timeout with unreconciled Stop for %q", *leaseErr, original)
				}
			}
		})
	}
}

func TestSessionSignal_ManualStopStillUsesForeground(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	if got := s.stop(t, 5); got != string(foregroundDelivered) {
		t.Fatalf("manual Stop = %q, want delivered", got)
	}
	if reads, signals := s.recorder.foregroundReads.Load(), s.recorder.foregroundSignals.Load(); reads != 1 || signals != 1 {
		t.Fatalf("manual Stop made %d foreground reads and %d signals, want one of each", reads, signals)
	}
}

// THE ENDING AND THE ANSWER MUST NEVER MISS EACH OTHER (review finding of
// ALX-2920). The ceiling can fire while the model is still deciding: the park
// leaves the live set and its ending is recorded for the answer still owed.
// Written as two steps, an answer arriving between them read neither and
// answered "nothing is waiting here" — which the kernel repeats to the model as
// "the command finished or was stopped", a claim about a command that may still
// run.
//
// THE INTERLEAVING IS FORCED, NOT SLEPT FOR. The ending's own verdict
// computation (the lease's authenticated-completion check) is held open until
// the answer has read the registry — the exact instant the two-step version was
// wrong in. There it is ErrRunNotWaiting.
func TestRequestRunWait_AnswerRacingTheExpiryStillReportsNotStopped(t *testing.T) {
	for _, decision := range []assistant.RunDecision{assistant.RunStop, assistant.RunKeepWaiting} {
		t.Run(string(decision), func(t *testing.T) {
			s := newHeldStopStand(t)
			s.establish(t)
			s.recorder.fakeForeground.Store(true)
			s.submit(t, 5, "sleep 30")
			original := lifecycle.AttemptID(s.appAttemptID)
			s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

			ws, lease, requestID := newParkedStop(t, s, original)
			inVerdict := make(chan struct{})
			releaseVerdict := make(chan struct{})
			var verdicts atomic.Int32
			completed := lease.attemptCompleted
			lease.attemptCompleted = func(attempt lifecycle.AttemptID) bool {
				if verdicts.Add(1) == 1 {
					close(inVerdict)
					<-releaseVerdict
				}
				return completed(attempt)
			}
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseVerdict) }) }
			defer release()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				lease.fire(content.TermTimeout)
			}()
			<-inVerdict

			_, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, decision)
			leaseErr := leaseErrorOf(t, err)
			s.recorder.assertNoStopDelivery(t)
			if leaseErr.EntryID != string(original) || leaseErr.StopAlreadyEnded ||
				!leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundUnreconciled) {
				t.Fatalf("%s during the ending = %+v, want an unconfirmed Stop for %q", decision, *leaseErr, original)
			}
			sentence := assistant.RunLeaseOutcomeSentence(leaseErr)
			if !strings.Contains(sentence, "may still be running") || strings.Contains(sentence, "was sent") {
				t.Fatalf("the answer claims delivery or omits the uncertainty: %q", sentence)
			}
			release()
			<-ended
		})
	}
}

// THE TURN THAT OWNS THE PARK IS THE ONLY PARTY THAT CAN STILL ANSWER IT
// (review finding of ALX-2920). An ending is kept for the model's next
// session.wait; when the turn closes instead — the model answers its question
// and never calls again, or calls only after the ceiling already fired — nobody
// can ask, and the record would retain the lease for the life of the server.
func TestParkedRun_TurnEndReleasesTheAnswerItOwes(t *testing.T) {
	for _, state := range []string{"parked", "expired"} {
		t.Run(state, func(t *testing.T) {
			s := newHeldStopStand(t)
			s.establish(t)
			s.recorder.fakeForeground.Store(true)
			s.submit(t, 5, "sleep 30")
			original := lifecycle.AttemptID(s.appAttemptID)
			s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

			ws, lease, requestID := newParkedStop(t, s, original)
			control := &agentRunControl{cancelDone: make(chan struct{}), driveDone: make(chan struct{})}
			if !control.attachRunLease(lease) {
				t.Fatal("the turn refused its own run lease")
			}
			if state == "expired" {
				lease.fire(content.TermTimeout)
			}

			// The registry is handed over by hand HERE on purpose: this test is
			// about what releaseParks does with one. Whether the product ever
			// hands one over is a different question, and it is the one
			// TestParkedRun_TurnEndReleasesThroughTheRegisteredHandler asks.
			h := newGapHandlers(&fakeAgentService{}, nil, nil)
			h.parked = &ws.parkedRuns
			rc := gapRunContext()
			rc.control = control
			h.terminalize(t.Context(), rc, content.RunCompleted, content.TermCompleted, "", &gapResponder{})

			if runs, expired := len(ws.parkedRuns.runs), len(ws.parkedRuns.expired); runs != 0 || expired != 0 {
				t.Fatalf("the closed turn kept %d live and %d ended parks", runs, expired)
			}
			// A bound that fires after the turn is gone still bounds the
			// command — it withdraws the request and escalates — and keeps no
			// verdict for a question nobody can ask.
			lease.fire(content.TermTimeout)
			if runs, expired := len(ws.parkedRuns.runs), len(ws.parkedRuns.expired); runs != 0 || expired != 0 {
				t.Fatalf("a bound after the turn closed kept %d live and %d ended parks", runs, expired)
			}
			s.recorder.assertNoStopDelivery(t)
			// The honest answer is that nocx is not waiting on that id — not a
			// verdict about the command.
			if _, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, assistant.RunStop); !errors.Is(err, assistant.ErrRunNotWaiting) {
				t.Fatalf("an answer after the turn closed = %v, want the honest no-wait answer", err)
			}
			s.recorder.assertNoStopDelivery(t)
		})
	}
}

// ONE ANSWER, AND ONE TAKER (review finding of ALX-2920). Two continuations —
// a repeated tool call, or a retry racing the first — must not both read the
// same ending, and neither may be told the command ended.
func TestRequestRunWait_ConcurrentAnswersConsumeTheEndingOnce(t *testing.T) {
	s := newHeldStopStand(t)
	s.establish(t)
	s.recorder.fakeForeground.Store(true)
	s.submit(t, 5, "sleep 30")
	original := lifecycle.AttemptID(s.appAttemptID)
	s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))

	ws, lease, requestID := newParkedStop(t, s, original)
	lease.fire(content.TermTimeout)

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), requestID, assistant.RunStop)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	verdicts, refusals := 0, 0
	for err := range results {
		var leaseErr *assistant.RunLeaseError
		switch {
		case errors.As(err, &leaseErr):
			if leaseErr.StopAlreadyEnded || !leaseErr.StopUnconfirmed ||
				leaseErr.StopOutcome != string(foregroundUnreconciled) {
				t.Fatalf("concurrent answer = %+v, want an unconfirmed Stop", *leaseErr)
			}
			verdicts++
		case errors.Is(err, assistant.ErrRunNotWaiting):
			refusals++
		default:
			t.Fatalf("concurrent answer = %v, want a verdict or the honest no-wait answer", err)
		}
	}
	if verdicts != 1 || refusals != 1 {
		t.Fatalf("answers = %d verdicts and %d refusals, want exactly one of each", verdicts, refusals)
	}
	s.recorder.assertNoStopDelivery(t)
}

// THE PARK RELEASE IS ONLY REAL IF THE HANDLER THE SERVER BUILDS CARRIES THE
// REGISTRY (review finding of ALX-2920). The test above proves the release
// runs when a handler is handed a registry BY HAND — and that hand-off is
// exactly what hid the defect: the registration's own constructor never passed
// one, so in the product `agentHandlers.parked` was nil and releaseParks
// returned at its first line. buildFor is the ONE place a handler is assembled
// (the agent lane and the revocation path's agentTerminalizer both go through
// it), so this test asks that constructor and parks on the same server's
// registry, with no field filled in beside it.
func TestParkedRun_TurnEndReleasesThroughTheRegisteredHandler(t *testing.T) {
	h := newAskHarness(t, answeringScript())
	handler := h.ws.agentTerminalizer(&gapResponder{})
	if handler.parked != &h.ws.parkedRuns {
		t.Fatalf("the handler built by the registration carries parked=%p, want the server's own registry %p",
			handler.parked, &h.ws.parkedRuns)
	}

	sid := session.ID("park-release-session")
	kind := RequestKind{
		NotifyMethod:  "test.runRequest",
		ResolveMethod: "test.runResolved",
		NoClientErr:   errors.New("no renderer"),
		Resolve:       func(json.RawMessage) (json.RawMessage, error) { return json.RawMessage("{}"), nil },
	}
	// One park still waiting for its answer, and one whose bound already fired
	// and left an ending the model still owes an answer to. A closing turn owes
	// neither, and neither may outlive it.
	liveLease := h.ws.newRunLease(sid, RunLeaseConfig{})
	expiredLease := h.ws.newRunLease(sid, RunLeaseConfig{})
	h.ws.parkRun(sid, "run-still-waiting", kind, liveLease)
	h.ws.parkRun(sid, "run-ended-while-away", kind, expiredLease)
	if _, ok := h.ws.parkedRuns.runs["run-still-waiting"]; !ok {
		t.Fatal("the park still waiting for its answer was not recorded; the release below would prove nothing")
	}
	expiredLease.fire(content.TermTimeout)
	if ending, ok := h.ws.parkedRuns.expired["run-ended-while-away"]; !ok || ending.lease != expiredLease {
		t.Fatalf("the fired bound kept no ending for its own lease: %+v, present=%v", ending, ok)
	}

	control := &agentRunControl{cancelDone: make(chan struct{}), driveDone: make(chan struct{})}
	for _, lease := range []*runLease{liveLease, expiredLease} {
		if !control.attachRunLease(lease) {
			t.Fatal("the turn refused its own run lease")
		}
	}
	rc := gapRunContext()
	rc.control = control
	handler.terminalize(t.Context(), rc, content.RunCompleted, content.TermCompleted, "", &gapResponder{})

	if runs, expired := len(h.ws.parkedRuns.runs), len(h.ws.parkedRuns.expired); runs != 0 || expired != 0 {
		t.Fatalf("the closed turn kept %d live and %d ended parks", runs, expired)
	}
	// A bound that fires after the turn is gone still bounds the command — it
	// withdraws the request — but keeps no verdict for a question nobody can
	// ask.
	liveLease.fire(content.TermTimeout)
	if runs, expired := len(h.ws.parkedRuns.runs), len(h.ws.parkedRuns.expired); runs != 0 || expired != 0 {
		t.Fatalf("a bound after the turn closed kept %d live and %d ended parks", runs, expired)
	}
}

// THE TURN CLOSING AND A BOUND FIRING SETTLE IN EITHER ORDER AND BOTH END WITH
// NOTHING KEPT (review finding of ALX-2920). The ending's decision and the
// turn's release take different locks if either reads the other's state
// outside its own, and the losing order leaves an ending behind a turn nobody
// can ask from. Both orders are run, and the assertion is the same in each:
// the registry holds nothing for that lease.
func TestParkedRun_TurnCloseRacingABoundKeepsNothing(t *testing.T) {
	for i := range 50 {
		registry := &parkedRunRegistry{}
		lease := &runLease{}
		requestID := "run-" + strconv.Itoa(i)
		registry.put(&parkedRun{requestID: requestID, lease: lease})

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			registry.end(requestID, lease, content.TermTimeout, true)
		}()
		go func() {
			defer wg.Done()
			registry.releaseLease(lease)
		}()
		wg.Wait()

		if runs, expired := len(registry.runs), len(registry.expired); runs != 0 || expired != 0 {
			t.Fatalf("iteration %d kept %d live and %d ended parks after the turn closed", i, runs, expired)
		}
	}
}

// An answer that owns the live park must not leave a second answer when the
// already-captured timeout callback subsequently publishes its ending.
func TestParkedRun_AnswerBeforeExpiryIsConsumedOnce(t *testing.T) {
	for _, decision := range []assistant.RunDecision{assistant.RunStop, assistant.RunKeepWaiting} {
		t.Run(string(decision), func(t *testing.T) {
			s := newHeldStopStand(t)
			s.establish(t)
			s.recorder.fakeForeground.Store(true)
			s.submit(t, 5, "sleep 30")
			original := lifecycle.AttemptID(s.appAttemptID)
			s.ingest(t, lifecycleStartEvt(new(s.shellIDFor(1)), "sleep 30"))
			ws, lease, id := newParkedStop(t, s, original)
			p, expired, ok := ws.parkedRuns.takeAnswer(id, session.ID(s.sid))
			if !ok || p == nil || expired != nil {
				t.Fatal("first answer did not take the live park")
			}
			// Models the callback captured before takeBack, after the answer owns p.
			lease.fire(content.TermTimeout)
			var first error
			if decision == assistant.RunStop {
				first = ws.endParkedRun(t.Context(), p, content.TermAgentDeclined)
			} else {
				first = p.lease.superviseResume(t.Context(), func(context.Context) error {
					t.Fatal("an expired lease resumed its broker request")
					return nil
				})
			}
			verdict := leaseErrorOf(t, first)
			if verdict.StopAlreadyEnded || !verdict.StopUnconfirmed || verdict.StopOutcome != string(foregroundUnreconciled) {
				t.Fatalf("first answer = %+v, want unconfirmed outcome", *verdict)
			}
			_, err := ws.RequestRunWait(assistant.WithRunWaitSession(t.Context(), s.sid), id, decision)
			if !errors.Is(err, assistant.ErrRunNotWaiting) {
				t.Fatalf("second answer = %v, want ErrRunNotWaiting", err)
			}
			s.recorder.assertNoStopDelivery(t)
		})
	}
}

func TestRequestRunWaitSettlesParkedSudoTicket(t *testing.T) {
	for _, tc := range []struct {
		name      string
		decision  assistant.RunDecision
		cancelled bool
		reason    sudoask.Reason
	}{
		{name: "stop", decision: assistant.RunStop, reason: sudoask.ReasonStopped},
		{name: "finish", decision: assistant.RunKeepWaiting, reason: sudoask.ReasonDone},
		{name: "card cancelled", decision: assistant.RunKeepWaiting, cancelled: true, reason: sudoask.ReasonCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHeldStopStand(t)
			s.establish(t)
			s.submit(t, 5, "sudo id -u")
			attempt := lifecycle.AttemptID(s.appAttemptID)
			ws, lease, requestID := newParkedStop(t, s, attempt)

			dir, err := os.MkdirTemp("", "nocx-sa")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			broker, err := sudoask.New(sudoask.Config{
				Dir: dir, Exe: exe, UID: coordinator.SelfUID(),
				Peers: coordinator.SystemPeerCredentials{}, Presenter: sudoPasswordPresenter{server: ws},
			})
			if err != nil {
				t.Fatal(err)
			}
			ws.sudoPasswordBroker = broker
			ticket, err := broker.Open(sudoask.Plan{Attempt: string(attempt), Responder: "renderer"})
			if err != nil {
				t.Fatal(err)
			}
			defer ticket.Close()
			lease.sudoTicket = ticket

			if tc.cancelled {
				broker.Revoke(string(attempt), sudoask.ReasonCancelled)
			}
			if tc.decision == assistant.RunKeepWaiting {
				request := ws.broker.pending[requestID]
				for conn := range request.recipients {
					answer := mustMarshal(map[string]string{"requestId": requestID})
					if rpcErr := ws.broker.Resolve(request.kind.ResolveMethod, answer, conn); rpcErr.Code != 0 {
						t.Fatalf("renderer completion refused: %v", rpcErr)
					}
				}
			}
			ctx := assistant.WithRunWaitSession(t.Context(), s.sid)
			_, err = ws.RequestRunWait(ctx, requestID, tc.decision)
			switch {
			case tc.cancelled:
				if err == nil || err.Error() != "sudo_password_cancelled" {
					t.Fatalf("cancelled card returned %v", err)
				}
			case tc.decision == assistant.RunKeepWaiting:
				if err != nil {
					t.Fatal(err)
				}
			}
			if reason := ticket.Outcome().Reason; reason != tc.reason {
				t.Errorf("ticket reason = %q, want %q", reason, tc.reason)
			}
		})
	}
}
