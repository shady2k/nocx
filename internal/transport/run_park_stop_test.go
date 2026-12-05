package transport

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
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
	if attempt != "" && !broker.bindRunAttempt(requestID, string(attempt), conn) {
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
			_, err := ws.RequestRunWait(t.Context(), requestID, assistant.RunStop)
			leaseErr := leaseErrorOf(t, err)
			s.recorder.assertNoStopDelivery(t)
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

			_, err := ws.RequestRunWait(t.Context(), requestID, decision)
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
			if _, err := ws.RequestRunWait(t.Context(), requestID, decision); !errors.Is(err, assistant.ErrRunNotWaiting) {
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

	_, err := ws.RequestRunWait(t.Context(), requestID, assistant.RunStop)
	leaseErr := leaseErrorOf(t, err)
	s.recorder.assertNoStopDelivery(t)
	if !leaseErr.StopAlreadyEnded || leaseErr.StopUnconfirmed || leaseErr.StopOutcome != string(foregroundNothingRunning) {
		t.Fatalf("answer = %+v, want the exact completion without a delivery", *leaseErr)
	}
	if leaseErr.EntryID != string(original) {
		t.Fatalf("answer names %q, want %q", leaseErr.EntryID, original)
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
			lease.pinAttempt(original)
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
