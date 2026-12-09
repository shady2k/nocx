package transport

// run end to end (nocx-tjppv): the headline tool over a REAL socket,
// through the REAL engine. The grant permits run on a live session (the
// harness names the workspace policy preset on the server — the run's
// authority, ADR-0020 decision 5); the model calls the tool; the backend
// asks the renderer through the broker; the renderer (this test, standing
// in for the frontend) answers with the completed run body; and the
// output's text lands in the model's tool message on the SECOND request
// the engine sends. The wire is a party to the contract: every assertion
// is on bytes that actually crossed the socket or the fake provider.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/harness/fakeagent/protocol"
)

func TestResolveRunPreservesRendererRefusal(t *testing.T) {
	const reason = "run: the shell is not at a ready prompt, so the command was not sent — a previous command still owns this session"
	_, err := resolveRun(mustMarshal(runResolvedParams{Outcome: "failed", Error: reason}))
	var refusal *assistant.DispatchRefusalError
	if !errors.As(err, &refusal) || refusal.Method != "session.run" || refusal.Reason != reason {
		t.Fatalf("renderer refusal = %v, want typed session.run refusal carrying %q", err, reason)
	}
}

func TestRunBusyShellReturnsRendererRefusalOverTheWire(t *testing.T) {
	const reason = "run: the shell is not at a ready prompt, so the command was not sent — a previous command still owns this session"
	resultPath := filepath.Join(t.TempDir(), "tool-result")
	script := bridgeToolScript("session.run", map[string]any{"command": "df -h"}, "The shell is busy.")
	script.ResultFile = resultPath
	script.Steps[0].ResultFile = resultPath
	h := newAskHarnessWithOpts(t, script, WithAgentPolicy(autonomousPolicyStore(t)))
	sid := openLocalSession(t, h.conn)
	if _, rpcErr := askOverWire(t, h.conn, map[string]any{
		"askId": "busy-shell", "sessionId": sid, "question": "how much disk is left?", "cwd": "/repo",
	}, 2); rpcErr != nil {
		t.Fatalf("agent.ask: %+v", rpcErr)
	}
	request := readNotification(t, h.conn, "agent.runRequest", 10*time.Second)
	requestID, _, _ := decodeRunRequest(t, request)
	jsonrpcCall(t, h.conn, "agent.runResolved", map[string]any{
		"requestId": requestID, "outcome": "failed", "error": reason,
	})
	if result := h.toolResult(); !strings.Contains(result, reason) || strings.Contains(result, "internal error") {
		t.Fatalf("tool result = %q, want the renderer's refusal", result)
	}
	var state agentRunState
	if err := json.Unmarshal(readNotification(t, h.conn, "agent.runState", 10*time.Second), &state); err != nil {
		t.Fatal(err)
	}
	if state.State != "completed" || state.Error != "" {
		t.Fatalf("runState = %+v, want a completed turn", state)
	}
}

func TestRunRequestUnboundOriginIsExplicitNull(t *testing.T) {
	body, err := json.Marshal(runRequestParams{SessionID: "session", Command: "command"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["origin"]) != "null" {
		t.Fatalf("origin = %s, want explicit null", fields["origin"])
	}
}

type originSpy struct{ calls int }

func (s *originSpy) RequestRun(context.Context, string, string) (json.RawMessage, error) {
	s.calls++
	return nil, nil
}

func TestRunBoundRequesterRejectsInvalidOriginBeforeDelegating(t *testing.T) {
	valid := assistant.RunOrigin{RunID: "1", TurnEntryID: "turn", ActionEntryID: "action"}
	for _, tc := range []struct {
		name     string
		origin   *assistant.RunOrigin
		runID    int64
		turn     string
		accepted bool
	}{
		{"missing", nil, 1, "turn", false},
		{"missing action", &assistant.RunOrigin{RunID: "1", TurnEntryID: "turn"}, 1, "turn", false},
		{"wrong run", &assistant.RunOrigin{RunID: "2", TurnEntryID: "turn", ActionEntryID: "action"}, 1, "turn", false},
		{"wrong turn", &assistant.RunOrigin{RunID: "1", TurnEntryID: "other", ActionEntryID: "action"}, 1, "turn", false},
		{"zero run", &valid, 0, "turn", false},
		{"valid", &valid, 1, "turn", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy := &originSpy{}
			r := runBoundRequester{RendererRequester: spy, runID: tc.runID, turnEntryID: tc.turn}
			ctx := context.Background()
			if tc.origin != nil {
				ctx = assistant.WithRunOrigin(ctx, *tc.origin)
			}
			_, err := r.RequestRun(ctx, "session", "command")
			if (err == nil) != tc.accepted || (spy.calls == 1) != tc.accepted {
				t.Fatalf("err=%v, delegated=%d, accepted=%v", err, spy.calls, tc.accepted)
			}
		})
	}
}

// bridgeToolScript sends an actual call through the process-owned tool bridge.
func bridgeToolScript(name string, args map[string]any, answer string) protocol.Script {
	return protocol.Script{Steps: []protocol.Step{
		{Kind: protocol.StepTool, Name: name, Arguments: args},
		{Kind: protocol.StepAnswer, Text: answer},
		{Kind: protocol.StepEnd, Model: "fixture-model"},
	}}
}

// runResolvedWire is the renderer's answer to a run request: the completed
// run body — entry id, exit status, output window — under the closed
// "completed" outcome, in the exact wire shape validateRunResolvedRaw
// checks.
func runResolvedWire(rid, entryID string, exitCode int, status string, total, start, end int, text string) map[string]any {
	return map[string]any{
		"requestId": rid,
		"outcome":   "completed",
		"entryId":   entryID,
		"exitCode":  exitCode,
		"status":    status,
		"stopped":   false,
		"total":     total,
		"start":     start,
		"end":       end,
		"text":      text,
	}
}

// A completed resolution may name NO entry, and the ingress must let it
// through (nocx-9sqii).
//
// The renderer answers with the id the STORE minted for the command — the
// only id the backend can join anything to, since the caused-by edge is a
// foreign key into entries. That id is minted when the record is written, so
// when the store writes no row (History is off, or the record was dropped)
// there is honestly none to send. Refusing the resolution there would leave
// the request pending until the broker's timeout and fail a command that had
// already run, over a relation that is an arrangement.
//
// The length bound is unchanged: an id that is present is still bounded.
func TestRunResolved_ACompletedOutcomeMayNameNoEntry(t *testing.T) {
	none := runResolvedWire("req-1", "", 0, "success", 1, 0, 1, "ok")
	raw, err := json.Marshal(none)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if msg := validateRunResolvedRaw(raw); msg != "" {
		t.Fatalf("a completed resolution naming no entry was refused: %s", msg)
	}
	missingStop := runResolvedWire("req-1", "", 0, "success", 1, 0, 1, "ok")
	delete(missingStop, "stopped")
	raw, err = json.Marshal(missingStop)
	if err != nil {
		t.Fatalf("marshal missing stopped: %v", err)
	}
	if msg := validateRunResolvedRaw(raw); msg == "" {
		t.Fatal("a completed resolution without the stopped fact was accepted")
	}
	// And the bound still bites: an id longer than the ledger's is refused
	// exactly as it was.
	long := runResolvedWire("req-1", strings.Repeat("x", maxIDRunes+1), 0, "success", 1, 0, 1, "ok")
	raw, err = json.Marshal(long)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if msg := validateRunResolvedRaw(raw); msg == "" {
		t.Fatal("an over-long entry id was accepted")
	}
}

// TestRun_ContextCancellationWithdrawsBeforeExecution proves the first
// protocol phase: cancellation addresses the broker request id, the renderer
// is told to withdraw it, and no command can create an execution artifact.
func TestRun_ContextCancellationWithdrawsBeforeExecution(t *testing.T) {
	h := newAskHarness(t, answerScript())
	sid := openLocalSession(t, h.conn)
	pidFile := t.TempDir() + "/child.pid"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, reqErr := h.ws.RequestRun(ctx, sid, "printf %s $$ > "+pidFile)
		done <- reqErr
	}()
	request := readNotification(t, h.conn, "agent.runRequest", 10*time.Second)
	var req struct {
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(request, &req); err != nil {
		t.Fatalf("runRequest unmarshal: %v", err)
	}
	if req.RequestID == "" {
		t.Fatal("runRequest carries no requestId")
	}

	cancel()
	withdrawal := readNotification(t, h.conn, "agent.runCancel", 10*time.Second)
	var withdrawn struct {
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(withdrawal, &withdrawn); err != nil {
		t.Fatalf("runCancel unmarshal: %v", err)
	}
	if withdrawn.RequestID != req.RequestID {
		t.Fatalf("runCancel requestId = %q, want %q", withdrawn.RequestID, req.RequestID)
	}
	if reqErr := <-done; reqErr == nil || reqErr.Error() != "run: submission expired before execution" {
		t.Fatalf("RequestRun error = %v, want exact pre-execution sentence", reqErr)
	}
	if _, statErr := os.Stat(pidFile); !os.IsNotExist(statErr) {
		t.Fatalf("command created pid file after withdrawal: stat error %v", statErr)
	}
}

// TestRun_EndToEndOverTheRealSocket is criterion 1's backend half: a run
// whose grant permits the tool on a live session submits the command
// through the broker, the renderer's resolution crosses the socket, and the
// command's output lands in the model's tool message. The engine is real,
// the socket is real, the provider is fake; the renderer half is THIS test.
func TestRun_EndToEndOverTheRealSocket(t *testing.T) {
	h := newAskHarnessWithOpts(t, bridgeToolScript("session.run", map[string]any{"command": "ls -la"}, "ok"), WithAgentPolicy(autonomousPolicyStore(t)))
	sid := openLocalSession(t, h.conn)
	res, errObj := askOverWire(t, h.conn, map[string]any{
		"askId":     "ask-run-1",
		"sessionId": sid,
		"question":  "list the files",
		"cwd":       "/repo",
	}, 2)
	if errObj != nil {
		t.Fatalf("ask: %+v", errObj)
	}
	if res.State != "prepared" {
		t.Fatalf("ask state = %q, want prepared", res.State)
	}

	// The announced step and the broker request must identify the same action.
	callRaw := readToolCallPhase(t, h.conn, "started", 10*time.Second)
	var call struct {
		RunID         int64  `json:"runId"`
		EntryID       string `json:"entryId"`
		ActionEntryID string `json:"actionEntryId"`
	}
	if err := json.Unmarshal(callRaw, &call); err != nil {
		t.Fatalf("runToolCall unmarshal: %v", err)
	}

	// The renderer half: the broker's request arrives on the socket, naming
	// the lane the grant permitted, with the command a person would type.
	raw := readNotification(t, h.conn, "agent.runRequest", 10*time.Second)
	if raw == nil {
		t.Fatal("no runRequest within 10s")
	}
	var req struct {
		RequestID string `json:"requestId"`
		SessionID string `json:"sessionId"`
		Command   string `json:"command"`
		Origin    *struct {
			RunID         int64  `json:"runId"`
			TurnEntryID   string `json:"turnEntryId"`
			ActionEntryID string `json:"actionEntryId"`
		} `json:"origin"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("runRequest unmarshal: %v\nraw: %s", err, raw)
	}
	if req.Origin == nil || req.Origin.RunID != call.RunID || req.Origin.TurnEntryID != call.EntryID || req.Origin.ActionEntryID != call.ActionEntryID || call.RunID == 0 || call.EntryID == "" || call.ActionEntryID == "" {
		t.Fatalf("runRequest origin = %+v, announced step = %+v", req.Origin, call)
	}
	if req.RequestID == "" {
		t.Fatal("runRequest carries no requestId")
	}
	if req.SessionID != sid {
		t.Fatalf("runRequest sessionId = %q, want %q", req.SessionID, sid)
	}
	if req.Command != "ls -la" {
		t.Fatalf("runRequest command = %q, want the submitted command", req.Command)
	}

	// Answer with the completed run body, over the same socket: the
	// resolution RPC the broker correlates.
	reply := jsonrpcCall(t, h.conn, "agent.runResolved", runResolvedWire(req.RequestID, "entry-42", 0, "success", 2, 0, 2, "file1\nfile2"))
	var rerr struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(reply, &rerr); err != nil {
		t.Fatalf("resolution response unmarshal: %v", err)
	}
	if rerr.Error != nil {
		t.Fatalf("runResolved refused: %+v", rerr.Error)
	}

	// The engine streams the tool message (the output window) as a delta,
	// then re-asks the model, whose streamed "ok" is the answer. Collect
	// deltas until the run terminalizes.
	var answer string
	var st struct {
		RunID int64  `json:"runId"`
		State string `json:"state"`
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		raw = readNotification(t, h.conn, "agent.runDelta", 10*time.Second)
		var d struct {
			RunID int64  `json:"runId"`
			Text  string `json:"text"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatalf("runDelta unmarshal: %v\nraw: %s", err, raw)
		}
		if d.RunID != res.RunID {
			t.Fatalf("runDelta runId = %d, want %d", d.RunID, res.RunID)
		}
		answer += d.Text
		if strings.Contains(answer, "ok") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("answer never arrived; collected %q", answer)
		}
	}
	raw = readNotification(t, h.conn, "agent.runState", 10*time.Second)
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("runState unmarshal: %v\nraw: %s", err, raw)
	}
	if st.RunID != res.RunID || st.State != "completed" {
		t.Fatalf("runState = runId %d state %q, want %d completed", st.RunID, st.State, res.RunID)
	}

	// The actual bridge result carries the renderer's command output.
	result := h.toolResult()
	if !strings.Contains(result, "file1") || !strings.Contains(result, "file2") {
		t.Fatalf("tool result lacks command output: %s", result)
	}
}
