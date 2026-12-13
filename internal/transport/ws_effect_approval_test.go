package transport

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/storage"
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

func TestPanelAlwaysApprovalSavesOnlyTheShownCommandForThePanel(t *testing.T) {
	store := storage.NewDocumentStore(t.TempDir())
	panelPolicy := assistant.NewGlobalPolicyStore(store, "server-panel-policy.json")
	agentPolicy := assistant.NewGlobalPolicyStore(store, "agent-policy.json")
	ws, stop := newServerPanelWSServer(t, WithServerPanelPolicy(panelPolicy), WithAgentPolicy(agentPolicy))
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

	command := "unknown-command status"
	inv := assistant.CanonicalInvocation(command)
	q := assistant.EffectQuestion{
		Principal: assistant.ServerPanelPrincipal, OperationID: "always-action",
		Binding: assistant.EffectBinding{Owner: owner, Host: "bound-host"},
		Tool:    "session.run", Arguments: json.RawMessage(`{"command":"unknown-command status"}`),
		ArgHash: "exact-arguments", Effect: content.EffectDelegate, Invocation: inv,
	}
	answer := make(chan bool, 1)
	go func() { answer <- ws.ApproveEffect(t.Context(), q) }()
	ask := readNotification(t, conn, "agent.approvalRequested", 4*time.Second)
	validateJSON(t, loadSchema(t, "agent.approvalRequested.schema.json"), ask, "panel exact approval request")
	var question agentApprovalRequested
	if err := json.Unmarshal(ask, &question); err != nil || !question.Standing.Available ||
		question.Standing.Rule != command {
		t.Fatalf("standing offer = %+v, %v", question.Standing, err)
	}
	params := json.RawMessage(`{"runId":"","operationId":"always-action","attempt":1,"tool":"session.run","callId":"always-action","argHash":"exact-arguments","approved":true,"scope":"always"}`)
	validateJSON(t, loadSchema(t, "agent.approve.schema.json"), params, "panel exact approval answer")
	result, rpcErr := approveOverWireRaw(t, conn, params, 2)
	if rpcErr != nil || result.State != "settled" || !<-answer {
		t.Fatalf("panel answer = %+v, %+v", result, rpcErr)
	}
	panel := assistant.NewGlobalPolicyStore(store, "server-panel-policy.json").Policy()
	if got := panel.DecisionForInvocation(content.EffectDelegate, inv); got != content.DecisionPermit {
		t.Fatalf("exact command after reopening the policy = %s", got)
	}
	for _, different := range []struct {
		command string
		effect  content.Effect
	}{
		{"unknown-command restart", content.EffectDelegate},
		{"unknown-command status # ignored", content.EffectDelegate},
		{command, content.EffectCrossBoundary},
	} {
		if got := panel.DecisionForInvocation(different.effect, assistant.CanonicalInvocation(different.command)); got != content.DecisionAsk {
			t.Fatalf("rule also reaches %#v = %s", different, got)
		}
	}
	if got := agentPolicy.Policy().DecisionForInvocation(content.EffectDelegate, inv); got != content.DecisionAsk {
		t.Fatalf("agent policy inherited panel authority: %s", got)
	}
	agentRule, refusal := content.StandingRule(assistant.CanonicalInvocation("agent-command status"))
	if refusal.Refused() {
		t.Fatal(refusal.Reason)
	}
	agentRule.GrantedUnder = content.EffectDelegate
	if _, err := agentPolicy.SetRule(agentRule); err != nil {
		t.Fatal(err)
	}
	if got := panelPolicy.Policy().DecisionForInvocation(content.EffectDelegate, assistant.CanonicalInvocation("agent-command status")); got != content.DecisionAsk {
		t.Fatalf("panel policy inherited agent authority: %s", got)
	}
}
