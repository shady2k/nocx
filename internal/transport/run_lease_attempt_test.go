package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
)

type runAttemptTestConn struct{ name string }

type runAttemptDelivery struct {
	conn      Conn
	requestID string
}

func TestRunLeaseAttemptBindingKeepsConcurrentRunsDistinct(t *testing.T) {
	connA := &runAttemptTestConn{name: "A"}
	connB := &runAttemptTestConn{name: "B"}
	deliveries := make(chan runAttemptDelivery, 2)
	snapshots := 0
	broker := NewBroker(
		func() []Conn {
			snapshots++
			if snapshots == 1 {
				return []Conn{connA}
			}
			return []Conn{connB}
		},
		func(conn Conn, _ string, params json.RawMessage) error {
			var envelope struct {
				RequestID string `json:"requestId"`
			}
			if err := json.Unmarshal(params, &envelope); err != nil {
				return err
			}
			deliveries <- runAttemptDelivery{conn: conn, requestID: envelope.RequestID}
			return nil
		},
	)
	kind := RequestKind{
		NotifyMethod:  "test.runRequest",
		ResolveMethod: "test.runResolved",
		NoClientErr:   errors.New("no client"),
		Resolve: func(json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		},
	}
	first := &runLease{sid: "session-A"}
	second := &runLease{sid: "session-B"}
	firstIDs := make(chan string, 1)
	secondIDs := make(chan string, 1)
	firstKind := kind
	firstKind.BeforeDeliver = func(requestID string) {
		broker.registerRunLease(requestID, first)
		firstIDs <- requestID
	}
	secondKind := kind
	secondKind.BeforeDeliver = func(requestID string) {
		broker.registerRunLease(requestID, second)
		secondIDs <- requestID
	}
	firstDone := make(chan error, 1)
	secondDone := make(chan error, 1)
	go func() {
		var result map[string]any
		firstDone <- broker.Request(context.Background(), firstKind, map[string]string{"run": "first"}, &result)
	}()
	firstID := <-firstIDs
	firstDelivery := <-deliveries
	if firstDelivery.conn != connA || firstDelivery.requestID != firstID {
		t.Fatalf("first run notification = %#v, want connection A and request %q", firstDelivery, firstID)
	}
	go func() {
		var result map[string]any
		secondDone <- broker.Request(context.Background(), secondKind, map[string]string{"run": "second"}, &result)
	}()
	secondID := <-secondIDs
	secondDelivery := <-deliveries
	if secondDelivery.conn != connB || secondDelivery.requestID != secondID {
		t.Fatalf("second run notification = %#v, want connection B and request %q", secondDelivery, secondID)
	}
	if firstID == secondID {
		t.Fatalf("concurrent run request ids collided: %q", firstID)
	}

	if bindFixtureRunAttempt(broker, firstID, "attempt-foreign", connB, first.sid) {
		t.Fatal("connection B bound an attempt to connection A's request")
	}
	if _, ok := broker.runAttemptForLease(first); ok {
		t.Fatal("connection B's refused bind changed connection A's lease")
	}
	if _, started, _ := leaseAccounting(first); started {
		t.Fatal("refused connection bind started accounting")
	}
	if bindFixtureRunAttempt(broker, firstID, "attempt-wrong-session", connA, second.sid) {
		t.Fatal("connection A bound its run request to a different session")
	}
	if !bindFixtureRunAttempt(broker, firstID, "attempt-first", connA, first.sid) {
		t.Fatal("connection A could not bind its own run request")
	}
	if bindFixtureRunAttempt(broker, firstID, "attempt-other", connA, first.sid) {
		t.Fatal("a run request accepted a second attempt binding")
	}
	if !bindFixtureRunAttempt(broker, secondID, "attempt-second", connB, second.sid) {
		t.Fatal("connection B could not bind its own run request")
	}
	if output, started, reason := leaseAccounting(first); output != 0 || started || reason != "" {
		t.Fatalf("first pre-marker accounting = output %d, started %v, reason %q; want zero and inactive", output, started, reason)
	}
	if output, started, reason := leaseAccounting(second); output != 0 || started || reason != "" {
		t.Fatalf("second pre-marker accounting = output %d, started %v, reason %q; want zero and inactive", output, started, reason)
	}
	if broker.startRunLeaseForAttempt("attempt-foreign") {
		t.Fatal("an unknown attempt started a lease")
	}
	if !broker.startRunLeaseForAttempt("attempt-first") {
		t.Fatal("the authenticated attempt could not start its lease")
	}
	if broker.startRunLeaseForAttempt("attempt-first") {
		t.Fatal("the authenticated attempt started its lease twice")
	}
	if !broker.startRunLeaseForAttempt("attempt-second") {
		t.Fatal("the second authenticated attempt could not start its lease")
	}
	if output, started, reason := leaseAccounting(first); output != 0 || !started || reason != "" {
		t.Fatalf("first post-marker accounting = output %d, started %v, reason %q; want zero and active", output, started, reason)
	}
	if output, started, reason := leaseAccounting(second); output != 0 || !started || reason != "" {
		t.Fatalf("second post-marker accounting = output %d, started %v, reason %q; want zero and active", output, started, reason)
	}
	if got, ok := broker.runAttemptForLease(first); !ok || got != "attempt-first" {
		t.Fatal("run request binding lookup returned the wrong attempt")
	}
	if bindFixtureRunAttempt(broker, "foreign-request", "attempt-foreign", connA, first.sid) {
		t.Fatal("a stale request id accepted an attempt binding")
	}
	if got := broker.Resolve("test.runResolved", json.RawMessage(`{"requestId":"`+firstID+`"}`), connA); got.Code != 0 {
		t.Fatalf("first resolution refused: %+v", got)
	}
	if got := broker.Resolve("test.runResolved", json.RawMessage(`{"requestId":"`+secondID+`"}`), connB); got.Code != 0 {
		t.Fatalf("second resolution refused: %+v", got)
	}
	if err := <-firstDone; err != nil {
		t.Fatalf("first request: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second request: %v", err)
	}
	if got, ok := broker.runAttemptForLease(first); !ok || got != "attempt-first" {
		t.Fatalf("first run attempt ended with broker request, got %q (ok=%v)", got, ok)
	}
	if got, ok := broker.runAttemptForLease(second); !ok || got != "attempt-second" {
		t.Fatalf("second run attempt ended with broker request, got %q (ok=%v)", got, ok)
	}
	broker.unregisterRunLease(first)
	broker.unregisterRunLease(second)
	if _, ok := broker.runAttemptForLease(first); ok {
		t.Fatal("first run lease binding survived RequestRun cleanup")
	}
	if _, ok := broker.runAttemptForLease(second); ok {
		t.Fatal("second run lease binding survived RequestRun cleanup")
	}
}

func TestRunLeaseAttemptBindingRejectsUncomparableConnection(t *testing.T) {
	broker := NewBroker(
		func() []Conn { return []Conn{&runAttemptTestConn{name: "A"}} },
		func(Conn, string, json.RawMessage) error { return nil },
	)
	if bindFixtureRunAttempt(broker, "request", "attempt", []byte("not-comparable"), "session-A") {
		t.Fatal("uncomparable connection accepted an attempt binding")
	}
}

// bindFixtureRunAttempt supplies the ID of a fixture already admitted by its kernel.
func bindFixtureRunAttempt(b *Broker, requestID, attemptID string, conn Conn, sid session.ID) bool {
	_, err := b.admitRunAttempt(requestID, conn, sid, "", func(*runLease) (lifecycle.ExecutionAttempt, error) {
		return lifecycle.ExecutionAttempt{ID: lifecycle.AttemptID(attemptID)}, nil
	})
	return err == nil
}
