package transport

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	agentharness "github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/harness/fakeagent/protocol"
)

func (*fakeAgentService) PinConversationModel(context.Context, string, string, string) error {
	return nil
}

func (*fakeAgentService) ConversationModel(context.Context, string, string) (string, error) {
	return "", nil
}

func (*fakeAgentService) AgentChat(_ context.Context, anchor, _ string) (content.AgentChat, error) {
	return content.AgentChat{Conversation: anchor}, nil
}

func (*fakeAgentService) SetAgentChat(context.Context, string, string, content.AgentChat) error {
	return content.ErrNotImplemented
}

type modelPinHarness struct {
	agentharness.Harness
	mu     sync.Mutex
	specs  []agentharness.TurnSpec
	models []agentharness.Model
}

func newModelPinHarness(t *testing.T, models ...string) *modelPinHarness {
	t.Helper()
	askHarnessParallel(t)
	actor := newScriptedAgent(t, protocol.Script{Steps: []protocol.Step{{Kind: protocol.StepEnd, Model: models[0]}}})
	h := &modelPinHarness{Harness: actor.harness}
	for _, id := range models {
		h.models = append(h.models, agentharness.Model{ID: id})
	}
	return h
}

func (h *modelPinHarness) Models(context.Context) ([]agentharness.Model, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]agentharness.Model(nil), h.models...), nil
}

func (h *modelPinHarness) Run(ctx context.Context, spec agentharness.TurnSpec) (agentharness.Turn, error) {
	h.mu.Lock()
	h.specs = append(h.specs, spec)
	h.mu.Unlock()
	return h.Harness.Run(ctx, spec)
}

func (h *modelPinHarness) modelAt(i int) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.specs[i].Model
}

func TestConversationRolePinsActualDefaultOverTheWire(t *testing.T) {
	backend := newModelPinHarness(t, "actual-model", "changed-role")
	h := newAskHarnessWithOpts(t, answerScript("unused"), withSingleAgentHarness("test", backend))
	sid := openLocalSession(t, h.conn)
	ask := func(id string) {
		t.Helper()
		_, rpcErr := askOverWire(t, h.conn, map[string]any{"askId": id, "sessionId": sid, "question": "why?", "cwd": "/repo", "attachedContent": []any{}}, 2)
		if rpcErr != nil {
			t.Fatalf("ask: %+v", rpcErr)
		}
		readNotification(t, h.conn, "agent.runState", 5*time.Second)
	}
	ask("pin-first")
	if got := backend.modelAt(0); got != "" {
		t.Fatalf("unassigned = %q", got)
	}
	raw := jsonrpcCall(t, h.conn, "roles.assign", map[string]any{"agentId": "test", "role": "answering", "model": "changed-role"})
	if isErrorResponse(t, raw) {
		t.Fatalf("assign: %s", raw)
	}
	ask("pin-second")
	if got := backend.modelAt(1); got != "actual-model" {
		t.Fatalf("next model = %q", got)
	}
	backend.mu.Lock()
	backend.models = []agentharness.Model{{ID: "changed-role"}}
	backend.mu.Unlock()
	res, rpcErr := askOverWire(t, h.conn, map[string]any{"askId": "pin-third", "sessionId": sid, "question": "why?", "cwd": "/repo", "attachedContent": []any{}}, 3)
	if rpcErr != nil || res.Model != "actual-model" {
		t.Fatalf("prepared response for the pinned model: %+v, error %+v", res, rpcErr)
	}
	assertModelFailure(t, h, res.RunID, "model is no longer offered", "actual-model")
}

func TestConversationRoleChosenAndRemovedModelOverTheWire(t *testing.T) {
	backend := newModelPinHarness(t, "chosen")
	h := newAskHarnessWithOpts(t, answerScript("unused"), withSingleAgentHarness("test", backend))
	sid := openLocalSession(t, h.conn)
	raw := jsonrpcCall(t, h.conn, "roles.assign", map[string]any{"agentId": "test", "role": "answering", "model": "chosen"})
	if isErrorResponse(t, raw) {
		t.Fatalf("assign: %s", raw)
	}
	res, rpcErr := askOverWire(t, h.conn, map[string]any{"askId": "chosen-first", "sessionId": sid, "question": "why?", "cwd": "/repo", "attachedContent": []any{}}, 2)
	if rpcErr != nil {
		t.Fatalf("ask: %+v", rpcErr)
	}
	raw = readNotification(t, h.conn, "agent.runState", 5*time.Second)
	validateJSON(t, loadSchema(t, "agent.runState.schema.json"), raw, "actual model on the wire")
	var terminal agentRunState
	if err := json.Unmarshal(raw, &terminal); err != nil {
		t.Fatal(err)
	}
	entry, err := h.db.Ledger().Entry(t.Context(), res.EntryID)
	if err != nil || entry == nil || len(entry.Executions) != 1 {
		t.Fatalf("restorable turn = %+v, %v", entry, err)
	}
	var facts content.RunFacts
	if err := json.Unmarshal([]byte(entry.Executions[0].Payload), &facts); err != nil {
		t.Fatal(err)
	}
	if res.Model != "" || backend.modelAt(0) != "chosen" || terminal.Model != "chosen" || facts.Model != terminal.Model {
		t.Fatalf("prepared model %q, started %q, terminal %+v, durable %+v", res.Model, backend.modelAt(0), terminal, facts)
	}
	// A different pane/session has no conversation pin and resolves the role anew.
	sid2 := openLocalSession(t, h.conn)
	backend.mu.Lock()
	backend.models = nil
	backend.mu.Unlock()
	res, rpcErr = askOverWire(t, h.conn, map[string]any{"askId": "chosen-removed", "sessionId": sid2, "question": "why?", "cwd": "/repo", "attachedContent": []any{}}, 3)
	if rpcErr != nil || res.Model != "" {
		t.Fatalf("prepared response after model removal: %+v, error %+v", res, rpcErr)
	}
	assertModelFailure(t, h, res.RunID, "model is no longer offered", "chosen")
	if model, err := h.db.Ledger().ConversationModel(t.Context(), sid2, "test"); err != nil || model != "" {
		t.Fatalf("failed run pinned model %q, error %v", model, err)
	}
}

func assertModelFailure(t *testing.T, h *askHarness, runID int64, parts ...string) {
	t.Helper()
	raw := readNotification(t, h.conn, "agent.runState", 5*time.Second)
	validateJSON(t, loadSchema(t, "agent.runState.schema.json"), raw, "model failure on the wire")
	var terminal agentRunState
	if err := json.Unmarshal(raw, &terminal); err != nil {
		t.Fatal(err)
	}
	if terminal.RunID != runID || terminal.State != "failed" || terminal.Model != "" {
		t.Fatalf("startup failure = %+v", terminal)
	}
	for _, part := range parts {
		if !strings.Contains(terminal.Error, part) {
			t.Fatalf("startup failure = %q, want %q", terminal.Error, part)
		}
	}
}

type heldModelCheck struct {
	agentharness.Harness
	entered chan struct{}
	unblock chan struct{}
	ready   agentharness.Readiness
}

func (h *heldModelCheck) CheckModel(ctx context.Context, _ string) (agentharness.Readiness, error) {
	close(h.entered)
	select {
	case <-ctx.Done():
		return agentharness.Readiness{}, ctx.Err()
	case <-h.unblock:
		return h.ready, nil
	}
}

func TestAgentAskAcknowledgesBeforeReadiness_OverTheWireConformsToContract(t *testing.T) {
	for _, ready := range []agentharness.Readiness{
		{State: agentharness.NotInstalled, Message: "Install pi to use this agent."},
		{State: agentharness.NotConfigured, Message: "pi's credentials are invalid."},
	} {
		t.Run(string(ready.State), func(t *testing.T) {
			backend := &heldModelCheck{
				Harness: newScriptedAgent(t, answerScript("must not answer")).harness,
				entered: make(chan struct{}), unblock: make(chan struct{}), ready: ready,
			}
			h := newAskHarnessWithOpts(t, answerScript("unused"), withSingleAgentHarness("test", backend))
			sid := openLocalSession(t, h.conn)
			params := map[string]any{
				"askId": "held-readiness", "sessionId": sid, "question": "why?", "cwd": "/repo",
				"attachedContent": []any{},
			}
			raw := jsonrpcCallWithID(t, h.conn, "agent.ask", params, 2)
			var reply struct {
				Result json.RawMessage `json:"result"`
			}
			if err := json.Unmarshal(raw, &reply); err != nil {
				t.Fatal(err)
			}
			validateJSON(t, loadSchema(t, "agent.ask.schema.json"), reply.Result, "prepared while readiness is held")
			var prepared agentAskResponse
			if err := json.Unmarshal(reply.Result, &prepared); err != nil || prepared.State != "prepared" || prepared.Model != "" {
				t.Fatalf("prepared = %+v, %v", prepared, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			select {
			case <-backend.entered:
			case <-ctx.Done():
				t.Fatal("the acknowledged run did not reach readiness")
			}
			replay, rpcErr := askOverWire(t, h.conn, params, 3)
			if rpcErr != nil || replay.RunID != prepared.RunID || !replay.Replayed {
				t.Fatalf("replayed response = %+v, error %+v", replay, rpcErr)
			}
			close(backend.unblock)
			assertModelFailure(t, h, prepared.RunID, ready.Message)
			if model, err := h.db.Ledger().ConversationModel(t.Context(), sid, "test"); err != nil || model != "" {
				t.Fatalf("failed run pinned model %q, error %v", model, err)
			}
		})
	}
}

type modelReadyHarness struct{ *modelPinHarness }

func (*modelReadyHarness) Readiness(context.Context) agentharness.Readiness {
	return agentharness.Readiness{State: agentharness.NotConfigured, Message: "native default unavailable"}
}

func (*modelReadyHarness) ReadinessForModel(_ context.Context, model string) agentharness.Readiness {
	if model == "chosen" {
		return agentharness.Readiness{State: agentharness.Ready}
	}
	return agentharness.Readiness{State: agentharness.NotConfigured, Message: "chosen model unavailable"}
}

func TestConversationRoleChosenDoesNotRequireNativeDefault(t *testing.T) {
	backend := &modelReadyHarness{modelPinHarness: newModelPinHarness(t, "chosen")}
	h := newAskHarnessWithOpts(t, answerScript("unused"), withSingleAgentHarness("test", backend))
	raw := jsonrpcCall(t, h.conn, "roles.assign", map[string]any{"agentId": "test", "role": "answering", "model": "chosen"})
	if isErrorResponse(t, raw) {
		t.Fatalf("assign: %s", raw)
	}
	sid := openLocalSession(t, h.conn)
	_, rpcErr := askOverWire(t, h.conn, map[string]any{"askId": "chosen-ready", "sessionId": sid, "question": "why?", "cwd": "/repo", "attachedContent": []any{}}, 2)
	if rpcErr != nil {
		t.Fatalf("chosen model refused: %+v", rpcErr)
	}
	readNotification(t, h.conn, "agent.runState", 5*time.Second)
}

func TestConversationRoleMissingReportedModelIsVisible(t *testing.T) {
	svc := &fakeAgentService{}
	h := newGapHandlers(svc, nil, nil)
	h.harness = newScriptedAgent(t, answerScript("unused")).harness
	rc := gapRunContext()
	r := &gapResponder{}
	h.terminalize(t.Context(), rc, "completed", "completed", "", r)
	if r.runState == nil || len(r.runState.Notices) != 1 || !strings.Contains(r.runState.Notices[0], "cannot promise") {
		t.Fatalf("missing-model warning: %+v", r.runState)
	}
}

func TestAgentNewChat_OverTheWireConformsToContract(t *testing.T) {
	backend := newModelPinHarness(t, "actual-model", "another-model")
	h := newAskHarnessWithOpts(t, answerScript("unused"), withSingleAgentHarness("test", backend))
	sid := openLocalSession(t, h.conn)
	other := openLocalSession(t, h.conn)

	ask := func(id string) {
		t.Helper()
		_, rpcErr := askOverWire(t, h.conn, map[string]any{"askId": id, "sessionId": sid, "question": "why?", "cwd": "/repo", "attachedContent": []any{}}, 2)
		if rpcErr != nil {
			t.Fatalf("ask: %+v", rpcErr)
		}
		readNotification(t, h.conn, "agent.runState", 5*time.Second)
	}
	status := func(sessionID string, active bool, model string) {
		t.Helper()
		raw := jsonrpcCall(t, h.conn, "agent.status", map[string]any{"sessionId": sessionID})
		var reply struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatal(err)
		}
		validateJSON(t, loadSchema(t, "agent.status.schema.json"), reply.Result, "chat status")
		var got harnessStatusResult
		if err := json.Unmarshal(reply.Result, &got); err != nil {
			t.Fatal(err)
		}
		if !got.Answering.Ready || got.Answering.ChatActive != active ||
			(model != "" && (got.Answering.Model == nil || *got.Answering.Model != model)) ||
			(model == "" && got.Answering.Model != nil) {
			t.Fatalf("status = %s, want active=%t model=%q", raw, active, model)
		}
	}
	start := func(model any) {
		t.Helper()
		raw := jsonrpcCall(t, h.conn, "agent.newChat", map[string]any{"sessionId": sid, "model": model})
		var reply struct {
			Result json.RawMessage `json:"result"`
			Error  *RPCError       `json:"error"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil || reply.Error != nil {
			t.Fatalf("new chat: %s (%v)", raw, err)
		}
		validateJSON(t, loadSchema(t, "agent.newChat.schema.json"), reply.Result, "new chat")
	}

	ask("chat-first")
	status(sid, true, "actual-model")
	start("another-model")
	status(sid, false, "another-model")
	status(other, false, "")
	ask("chat-second")
	backend.mu.Lock()
	first, second := backend.specs[0], backend.specs[1]
	backend.mu.Unlock()
	if first.ConversationID == second.ConversationID || second.Model != "another-model" {
		t.Fatalf("new ask used %s / %q after %s", second.ConversationID, second.Model, first.ConversationID)
	}
	start(nil)
	status(sid, false, "")
}

func TestAgentNewChat_DTOConformsToContract(t *testing.T) {
	validateJSON(t, loadSchema(t, "agent.newChat.schema.json"), mustMarshal(agentNewChatResult{OK: true}), "new chat")
}
