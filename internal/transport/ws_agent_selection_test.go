package transport

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	agentharness "github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/harness/fakeagent/protocol"
	"github.com/shady2k/nocx/internal/waittest"
)

type trackingHarness struct {
	agentharness.Harness
	mu          sync.Mutex
	models      []agentharness.Model
	invalidated []string
	closed      []string
	specs       []agentharness.TurnSpec
}

func (h *trackingHarness) Models(context.Context) ([]agentharness.Model, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]agentharness.Model(nil), h.models...), nil
}

func (h *trackingHarness) InvalidateModelAuth(model string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invalidated = append(h.invalidated, model)
}

func (h *trackingHarness) CloseConversation(ctx context.Context, id string) error {
	h.mu.Lock()
	h.closed = append(h.closed, id)
	h.mu.Unlock()
	if closer, ok := h.Harness.(interface {
		CloseConversation(context.Context, string) error
	}); ok {
		return closer.CloseConversation(ctx, id)
	}
	return nil
}

func (h *trackingHarness) Run(ctx context.Context, spec agentharness.TurnSpec) (agentharness.Turn, error) {
	h.mu.Lock()
	h.specs = append(h.specs, spec)
	h.mu.Unlock()
	return h.Harness.Run(ctx, spec)
}

func TestAgentSelectionRoutesAskSteerCancelAndCloseToSelectedHarness(t *testing.T) {
	piScript := answerScript("from pi")
	ompGate := filepath.Join(t.TempDir(), "omp-gate")
	if err := syscall.Mkfifo(ompGate, 0o600); err != nil {
		t.Fatal(err)
	}
	ompFixture := newQueueingAgent(t, protocol.Script{
		Gate: ompGate,
		Turns: [][]protocol.Step{
			{readFileStep(t), {Kind: protocol.StepAnswer, Text: "from omp"}, {Kind: protocol.StepEnd, Model: "omp/model"}},
			{{Kind: protocol.StepAnswer, Text: "working"}, {Kind: protocol.StepGate}, {Kind: protocol.StepEnd, Model: "omp/model"}},
		},
	})
	piFixture := newScriptedAgent(t, piScript)
	piTrack := &trackingHarness{Harness: piFixture.harness, models: []agentharness.Model{{ID: "pi/model"}}}
	ompTrack := &trackingHarness{Harness: ompFixture.harness, models: []agentharness.Model{{ID: "omp/model"}}}

	h := newAskHarnessWithOpts(t, answerScript("unused"),
		WithAgentHarnesses("pi", map[string]agentharness.Harness{"pi": piTrack, "omp": ompTrack}),
		WithAgentPolicy(askPolicyStore(t)),
	)
	sid := openLocalSession(t, h.conn)

	// Default status points at pi.
	raw := jsonrpcCall(t, h.conn, "agent.status", nil)
	var statusEnv struct {
		Result harnessStatusResult `json:"result"`
	}
	if err := json.Unmarshal(raw, &statusEnv); err != nil {
		t.Fatal(err)
	}
	if !statusEnv.Result.Answering.Ready || statusEnv.Result.Answering.AgentID == nil || *statusEnv.Result.Answering.AgentID != "pi" {
		t.Fatalf("default status = %s, want ready pi", raw)
	}

	// Selecting omp's answering model switches status, invalidates only omp,
	// and routes agent.ask + approval through omp.
	assignRaw := jsonrpcCall(t, h.conn, "roles.assign", map[string]any{"agentId": "omp", "role": "answering", "model": "omp/model"})
	if isErrorResponse(t, assignRaw) {
		t.Fatalf("roles.assign omp: %s", assignRaw)
	}
	ompTrack.mu.Lock()
	ompInv := append([]string(nil), ompTrack.invalidated...)
	ompTrack.mu.Unlock()
	piTrack.mu.Lock()
	piInv := append([]string(nil), piTrack.invalidated...)
	piTrack.mu.Unlock()
	if len(ompInv) != 1 || ompInv[0] != "omp/model" || len(piInv) != 0 {
		t.Fatalf("invalidations: omp=%v pi=%v", ompInv, piInv)
	}

	raw = jsonrpcCall(t, h.conn, "agent.status", nil)
	statusEnv.Result = harnessStatusResult{}
	if err := json.Unmarshal(raw, &statusEnv); err != nil {
		t.Fatal(err)
	}
	if !statusEnv.Result.Answering.Ready || statusEnv.Result.Answering.AgentID == nil || *statusEnv.Result.Answering.AgentID != "omp" || statusEnv.Result.Answering.Model == nil || *statusEnv.Result.Answering.Model != "omp/model" {
		t.Fatalf("omp status = %s, want ready omp/model", raw)
	}

	askRes, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "omp-ask-1", "sessionId": sid, "question": "read the file", "cwd": "/repo",
		"attachedContent": []any{},
	}, 2)
	if errObj != nil {
		t.Fatalf("agent.ask omp: %+v", errObj)
	}
	askedRaw := readNotification(t, h.conn, "agent.approvalRequested", 5*time.Second)
	var asked struct {
		RunID   string `json:"runId"`
		Tool    string `json:"tool"`
		CallID  string `json:"callId"`
		Attempt int    `json:"attempt"`
		ArgHash string `json:"argHash"`
	}
	if err := json.Unmarshal(askedRaw, &asked); err != nil {
		t.Fatal(err)
	}
	gotApproval, approveErr := approveOverWire(t, h.conn, map[string]any{
		"runId": asked.RunID, "attempt": asked.Attempt, "tool": asked.Tool,
		"callId": asked.CallID, "argHash": asked.ArgHash, "approved": true, "scope": "once",
	}, 3)
	if approveErr != nil || gotApproval.State != "streaming" {
		t.Fatalf("approve = %+v, err=%+v", gotApproval, approveErr)
	}
	readNotification(t, h.conn, "agent.runDelta", 5*time.Second)
	stateRaw := readNotification(t, h.conn, "agent.runState", 5*time.Second)
	var st agentRunState
	if err := json.Unmarshal(stateRaw, &st); err != nil || st.State != "completed" {
		t.Fatalf("omp runState = %s (%v)", stateRaw, err)
	}
	entry, err := h.db.Ledger().Entry(t.Context(), askRes.EntryID)
	if err != nil || entry == nil || len(entry.Executions) != 1 {
		t.Fatalf("ledger entry = %+v (%v)", entry, err)
	}
	var facts content.RunFacts
	if err := json.Unmarshal([]byte(entry.Executions[0].Payload), &facts); err != nil || facts.Harness != "omp" {
		t.Fatalf("facts = %+v (%v), want harness omp", facts, err)
	}
	ompTrack.mu.Lock()
	ompSpecs := len(ompTrack.specs)
	ompTrack.mu.Unlock()
	piTrack.mu.Lock()
	piSpecs := len(piTrack.specs)
	piTrack.mu.Unlock()
	if ompSpecs != 1 || piSpecs != 0 {
		t.Fatalf("runs routed wrong: omp=%d pi=%d", ompSpecs, piSpecs)
	}

	// Second turn: steer must observe omp's QueuesNextQuestion fact (not pi's
	// Steers), and cancel must end the omp turn cleanly.
	ask2, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "omp-ask-2", "sessionId": sid, "question": "wait", "cwd": "/repo",
		"attachedContent": []any{},
	}, 4)
	if errObj != nil {
		t.Fatalf("agent.ask omp 2: %+v", errObj)
	}
	readNotification(t, h.conn, "agent.runDelta", 5*time.Second)
	steerRaw := jsonrpcCall(t, h.conn, "agent.steer", map[string]any{"runId": ask2.RunID, "text": "follow up"})
	var steerEnv struct {
		Result agentSteerResponse `json:"result"`
		Error  *RPCError          `json:"error"`
	}
	if err := json.Unmarshal(steerRaw, &steerEnv); err != nil || steerEnv.Error != nil || steerEnv.Result.Outcome != steerNextQuestion {
		t.Fatalf("omp steer = %s (%v), want %s", steerRaw, err, steerNextQuestion)
	}
	cancelRaw := jsonrpcCall(t, h.conn, "agent.cancel", map[string]any{"runId": ask2.RunID})
	if isErrorResponse(t, cancelRaw) {
		t.Fatalf("omp cancel: %s", cancelRaw)
	}
	readNotification(t, h.conn, "agent.runState", 5*time.Second)

	// Clearing omp's model keeps omp active on its default model.
	assignRaw = jsonrpcCall(t, h.conn, "roles.assign", map[string]any{"agentId": "omp", "role": "answering", "model": nil})
	if isErrorResponse(t, assignRaw) {
		t.Fatalf("roles.assign omp default: %s", assignRaw)
	}
	raw = jsonrpcCall(t, h.conn, "agent.status", nil)
	statusEnv.Result = harnessStatusResult{}
	if err := json.Unmarshal(raw, &statusEnv); err != nil {
		t.Fatal(err)
	}
	if statusEnv.Result.Answering.AgentID == nil || *statusEnv.Result.Answering.AgentID != "omp" || statusEnv.Result.Answering.Model != nil {
		t.Fatalf("omp default status = %s, want omp with nil model", raw)
	}

	// Selecting an unregistered agent refuses honestly instead of falling back to pi.
	assignRaw = jsonrpcCall(t, h.conn, "roles.assign", map[string]any{"agentId": "ghost", "role": "answering", "model": "ghost/m"})
	if isErrorResponse(t, assignRaw) {
		t.Fatalf("roles.assign ghost: %s", assignRaw)
	}
	raw = jsonrpcCall(t, h.conn, "agent.status", nil)
	statusEnv.Result = harnessStatusResult{}
	if err := json.Unmarshal(raw, &statusEnv); err != nil {
		t.Fatal(err)
	}
	if statusEnv.Result.Answering.Ready || statusEnv.Result.Answering.Reason == nil || *statusEnv.Result.Answering.Reason != "unavailable" {
		t.Fatalf("ghost status = %s, want unavailable", raw)
	}
	_, errObj = askOverWire(t, h.conn, map[string]any{
		"askId": "ghost-ask", "sessionId": sid, "question": "hi", "cwd": "/repo",
		"attachedContent": []any{},
	}, 5)
	if errObj == nil {
		t.Fatal("agent.ask fell back to pi for unregistered answering agent")
	}

	// Closing the connection closes omp's conversation (and not pi's).
	if err := h.conn.Close(); err != nil {
		t.Fatal(err)
	}
	waittest.WaitFor(t, "disconnect closes omp conversation", func() bool {
		ompTrack.mu.Lock()
		defer ompTrack.mu.Unlock()
		return len(ompTrack.closed) == 1 && ompTrack.closed[0] == sid
	})
	piTrack.mu.Lock()
	piClosed := append([]string(nil), piTrack.closed...)
	piTrack.mu.Unlock()
	if len(piClosed) != 0 {
		t.Fatalf("pi closed unexpectedly: %v", piClosed)
	}
}
