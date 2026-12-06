package transport

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
)

func TestLifecycleAbandonAttempt_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "lifecycle.abandonAttempt.schema.json")
	for _, abandoned := range []bool{false, true} {
		validateJSON(t, schema, mustMarshal(lifecycleAbandonAttemptResult{Abandoned: abandoned}), "lifecycle.abandonAttempt DTO")
	}
}

func TestLifecycleAbandonAttempt_OverTheWireConformsToContract(t *testing.T) {
	e, pub, lane, domain, sid, db := newLifecycleLedgerEnv(t, true)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 2, lifecyclePromptEvt()))
	owner, _ := e.ws.getRx(session.ID(sid)).getSubscriber()
	const reqID = "fixture-run-request"
	broker := e.ws.broker
	broker.mu.Lock()
	broker.pending[reqID] = &pendingRequest{recipients: map[Conn]struct{}{owner: {}}}
	broker.runLeases[reqID] = &runLease{sid: session.ID(sid)}
	broker.mu.Unlock()
	t.Cleanup(func() {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		delete(broker.pending, reqID)
		delete(broker.runLeases, reqID)
		delete(broker.runAttempts, reqID)
	})
	params := lifecycleSubmitParams(string(domain.Domain), "printf first")
	params["source"] = "assistant"
	params["requestId"] = reqID
	a := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", params, 41))

	// Only the submitting connection may withdraw, even after the broker
	// has discarded its live request and attempt bookkeeping.
	broker.mu.Lock()
	delete(broker.pending, reqID)
	delete(broker.runLeases, reqID)
	delete(broker.runAttempts, reqID)
	broker.mu.Unlock()

	schema := loadSchema(t, "lifecycle.abandonAttempt.schema.json")
	check := func(raw json.RawMessage, want bool) {
		t.Helper()
		var response struct {
			Result json.RawMessage  `json:"result"`
			Error  *jsonrpcErrorObj `json:"error"`
		}
		if err := json.Unmarshal(raw, &response); err != nil || response.Error != nil {
			t.Fatalf("abandon response: %s (%v)", raw, err)
		}
		validateJSON(t, schema, response.Result, "lifecycle.abandonAttempt over the wire")
		var result lifecycleAbandonAttemptResult
		if err := json.Unmarshal(response.Result, &result); err != nil || result.Abandoned != want {
			t.Fatalf("abandon response: %s (%v), want abandoned=%t", raw, err, want)
		}
	}
	withdraw := map[string]string{"attemptId": a.ID}
	foreign := connectWS(t, e.ws)
	t.Cleanup(func() { _ = foreign.Close() })
	check(jsonrpcCallWithID(t, foreign, "lifecycle.abandonAttempt", withdraw, 42), false)
	if got, _ := pub.Attempt(lifecycle.AttemptID(a.ID)); got.State != lifecycle.AttemptOpen {
		t.Fatalf("foreign withdrawal changed attempt A: %+v", got)
	}
	check(jsonrpcCallWithID(t, e.conn, "lifecycle.abandonAttempt", withdraw, 43), true)
	aRow, err := db.Ledger().Entry(context.Background(), a.ID)
	if err != nil || aRow == nil || aRow.Phase != content.PhaseClosed || aRow.Status != content.EntryUnknown {
		t.Fatalf("withdrawn ledger row = %+v, %v", aRow, err)
	}
	b := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "printf next"), 44))
	check(jsonrpcCallWithID(t, e.conn, "lifecycle.abandonAttempt", withdraw, 45), false)
	if got, _ := pub.Attempt(lifecycle.AttemptID(b.ID)); got.State != lifecycle.AttemptOpen {
		t.Fatalf("repeated withdrawal changed attempt B: %+v", got)
	}
}
