package transport

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestPanelApprovalUsesOwningWindowAndRetiresOnCancellation(t *testing.T) {
	ws, stop := newServerPanelWSServer(t)
	defer stop()
	conn := connectWS(t, ws)
	var owner uint64
	waittest.WaitFor(t, "panel window to register", func() bool {
		ws.connsMu.Lock()
		defer ws.connsMu.Unlock()
		for registered := range ws.conns {
			owner = registered.id
		}
		return owner != 0
	})
	other := connectWS(t, ws)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	q := assistant.EffectQuestion{
		Principal: assistant.ServerPanelPrincipal, OperationID: "bound-action",
		Binding: assistant.EffectBinding{Owner: owner, Host: "bound-host"},
		Tool:    "files.edit", Arguments: json.RawMessage(`{"path":"/tmp/file"}`),
		ArgHash: "exact-arguments", Effect: content.EffectMutateDestructive,
	}
	answer := make(chan bool, 1)
	go func() { answer <- ws.ApproveEffect(ctx, q) }()
	ask := readNotification(t, conn, "agent.approvalRequested", 4*time.Second)
	validateJSON(t, loadSchema(t, "agent.approvalRequested.schema.json"), ask, "panel approval request")
	var question agentApprovalRequested
	if err := json.Unmarshal(ask, &question); err != nil || question.OperationID != q.OperationID ||
		question.RunID != "" || question.PanelHost != "bound-host" {
		t.Fatalf("operation binding = %+v, %v", question, err)
	}
	params := map[string]any{
		"runId": "", "operationId": q.OperationID, "attempt": 1, "tool": q.Tool,
		"callId": q.OperationID, "argHash": q.ArgHash, "approved": true, "scope": "once",
	}
	if _, rpcErr := approveOverWire(t, other, params, 2); rpcErr == nil {
		t.Fatal("another window settled the panel question")
	}
	cancel()
	if <-answer {
		t.Fatal("revoked operation was approved")
	}
	retired := readNotification(t, conn, "agent.approvalRetired", 4*time.Second)
	validateJSON(t, loadSchema(t, "agent.approvalRetired.schema.json"), retired, "panel approval retirement")
	if _, rpcErr := approveOverWire(t, conn, params, 3); rpcErr == nil {
		t.Fatal("a late answer settled the retired question")
	}

	q.OperationID = "bound-action-2"
	ownCtx, endOwn := context.WithTimeout(t.Context(), 8*time.Second)
	defer endOwn()
	go func() { answer <- ws.ApproveEffect(ownCtx, q) }()
	readNotification(t, conn, "agent.approvalRequested", 4*time.Second)
	params["operationId"], params["callId"] = q.OperationID, q.OperationID
	params["argHash"] = "changed"
	if _, rpcErr := approveOverWire(t, conn, params, 4); rpcErr == nil {
		t.Fatal("arguments that were not shown received approval")
	}
	params["argHash"] = q.ArgHash
	result, rpcErr := approveOverWire(t, conn, params, 5)
	if rpcErr != nil || result.State != "settled" || !<-answer {
		t.Fatalf("the owning window could not approve its operation: %+v, %+v", result, rpcErr)
	}
}
