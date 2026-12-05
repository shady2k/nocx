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
