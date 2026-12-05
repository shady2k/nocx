package transport

// One TOOL step, closed by the record (nocx-imadt.1.1, ALX-2838).
//
// THE PROPERTY. A step announces itself (`started`) and later says how it
// ended (`settled`), and what it says is READ from the ledger rather than
// carried from the kernel — so the frame a live turn shows and the
// `caused[].summary` a restored turn reads are the same object, not two
// derivations that agree until one of them changes.
//
// OFF THE REAL SOCKET, through the real engine: the fake is the PROVIDER
// (AGENTS.md testing rule 5). A test that built the notification itself would
// prove the struct is well-formed and nothing about what the server sends.
//
// THE PAIRED END is the call that opened a block: `session.run` submits a
// command, the block it opens IS that call's account (ADR-0040), and the turn
// draws no TOOL row beside it — so nothing settles it, and asserting that is
// what keeps the union from growing a second account of one call.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/harness/fakeagent/protocol"
)

// readToolCallPhase reads the next agent.runToolCall frame of one phase,
// skipping every other frame — including the closing frames of earlier steps,
// which arrive interleaved with the announcements that follow them.
func readToolCallPhase(t *testing.T, conn *websocket.Conn, phase string, d time.Duration) json.RawMessage {
	t.Helper()
	deadline := time.Now().Add(d)
	var seen []string
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for agent.runToolCall phase=%s: %v (frames seen: %v)", phase, err, seen)
		}
		var n struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &n); err != nil || n.Method != "agent.runToolCall" {
			continue
		}
		var got struct {
			Phase string `json:"phase"`
		}
		_ = json.Unmarshal(n.Params, &got)
		seen = append(seen, got.Phase)
		if got.Phase == phase {
			return n.Params
		}
	}
	t.Fatalf("no agent.runToolCall phase=%s within %s; phases seen: %v", phase, d, seen)
	return nil
}

// toolCallStartedFrames collects the `started` announcements while an ask runs
// to its terminal state: the order of the stream is not this test's property,
// but the NUMBER of announcements is.
func toolCallStartedFrames(t *testing.T, conn *websocket.Conn, d time.Duration) (started, settled int) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("collecting tool frames: %v", err)
		}
		var n struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			continue
		}
		if n.Method == "agent.runState" {
			return started, settled
		}
		if n.Method != "agent.runToolCall" {
			continue
		}
		var got struct {
			Phase string `json:"phase"`
		}
		_ = json.Unmarshal(n.Params, &got)
		switch got.Phase {
		case "started":
			started++
		case "settled":
			settled++
		}
	}
	t.Fatalf("no terminal agent.runState within %s", d)
	return started, settled
}

// sameOptionalInt compares two nullable recorded instants by VALUE: two reads
// of one row answer equal numbers, and a pointer comparison would prove only
// that two allocations happened.
func sameOptionalInt(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

type toolSummaryWire struct {
	Outcome    string  `json:"outcome"`
	StartedAt  *int64  `json:"startedAt"`
	DurationMs *int64  `json:"durationMs"`
	Preview    string  `json:"preview"`
	Truncated  *string `json:"truncated"`
}

// The whole chain, on one socket and one store: the announcement, the closing
// frame read from the record, and the restored read answering the SAME object.
func TestAgentRunToolCall_SettlesFromTheRecordAndTheRestoreRepeatsIt(t *testing.T) {
	schema := loadSchema(t, "agent.runToolCall.schema.json")
	h := newAskHarnessWithOpts(t, protocol.Script{Steps: []protocol.Step{
		readFileStep(t),
		{Kind: protocol.StepAnswer, Text: "it says hello"},
		{Kind: protocol.StepEnd, Model: "fixture-model"},
	}}, WithAgentPolicy(autonomousPolicyStore(t)))
	sid := openLocalSession(t, h.conn)
	if _, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "ask-1", "sessionId": sid, "question": "what is in that file?", "cwd": "/repo",
		"attachedContent": []any{},
	}, 1); errObj != nil {
		t.Fatalf("ask: %+v", errObj)
	}

	// 1. The announcement, unchanged in shape.
	startedRaw := readToolCallPhase(t, h.conn, "started", 15*time.Second)
	validateJSON(t, schema, startedRaw, "agent.runToolCall started (real socket)")
	var started struct {
		Phase         string `json:"phase"`
		RunID         int64  `json:"runId"`
		EntryID       string `json:"entryId"`
		ActionEntryID string `json:"actionEntryId"`
		OpensBlock    bool   `json:"opensBlock"`
	}
	if err := json.Unmarshal(startedRaw, &started); err != nil {
		t.Fatalf("started: %v", err)
	}
	if started.Phase != "started" || started.RunID <= 0 || started.EntryID == "" || started.ActionEntryID == "" {
		t.Fatalf("announcement = %s, want a started frame naming its run, turn and action", startedRaw)
	}
	if started.OpensBlock {
		t.Fatalf("files.read announced opensBlock=true: %s", startedRaw)
	}

	// 2. The closing frame: the same identity, and the record's own account.
	settledRaw := readToolCallPhase(t, h.conn, "settled", 15*time.Second)
	validateJSON(t, schema, settledRaw, "agent.runToolCall settled (real socket)")
	var settled struct {
		Phase         string          `json:"phase"`
		RunID         int64           `json:"runId"`
		EntryID       string          `json:"entryId"`
		ActionEntryID string          `json:"actionEntryId"`
		Summary       toolSummaryWire `json:"summary"`
	}
	if err := json.Unmarshal(settledRaw, &settled); err != nil {
		t.Fatalf("settled: %v", err)
	}
	if settled.RunID != started.RunID || settled.EntryID != started.EntryID ||
		settled.ActionEntryID != started.ActionEntryID {
		t.Fatalf("settled identity %+v does not match the announcement %+v — the row would be updated in the wrong place",
			settled, started)
	}
	if settled.Summary.Outcome != "success" {
		t.Fatalf("outcome = %q, want success: the call ran and the record says so", settled.Summary.Outcome)
	}
	if settled.Summary.StartedAt == nil || settled.Summary.DurationMs == nil {
		t.Fatalf("summary = %+v, want the attempt's recorded interval", settled.Summary)
	}
	if settled.Summary.Preview == "" {
		t.Fatalf("summary = %+v, want a prefix of the recorded result", settled.Summary)
	}
	// The preview is the RETAINED body's first line, not a second rendering of
	// the call: it is a prefix of the result the tool really returned, and it is
	// bounded to the declared width.
	flat := strings.Join(strings.Fields(h.toolResult()), " ")
	if !strings.HasPrefix(flat, settled.Summary.Preview) {
		t.Fatalf("preview = %q, want a prefix of the recorded result %q", settled.Summary.Preview, flat)
	}
	if n := len([]rune(settled.Summary.Preview)); n > content.StepPreviewRunes {
		t.Fatalf("preview is %d runes, want at most %d", n, content.StepPreviewRunes)
	}
	if strings.ContainsAny(settled.Summary.Preview, "\n\r") {
		t.Fatalf("preview carries a line break: %q", settled.Summary.Preview)
	}

	// 3. The restore: the turn's own detail read, off the same store, answers
	//    the same object. `entryId` is the turn the step was announced under.
	resp := jsonrpcCall(t, h.conn, "ledger.get", map[string]any{"id": settled.EntryID})
	var got struct {
		Result struct {
			Caused []struct {
				EntryID    string           `json:"entryId"`
				Kind       string           `json:"kind"`
				OpensBlock bool             `json:"opensBlock"`
				Summary    *toolSummaryWire `json:"summary"`
			} `json:"caused"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &got); err != nil {
		t.Fatalf("ledger.get: %v\nraw: %s", err, resp)
	}
	var restored *toolSummaryWire
	for _, c := range got.Result.Caused {
		if c.EntryID == settled.ActionEntryID {
			restored = c.Summary
		}
	}
	if restored == nil {
		t.Fatalf("ledger.get caused[] carries no summary for %s: %s", settled.ActionEntryID, resp)
	}
	// Compared field by field: two reads of one row answer equal VALUES, and
	// comparing pointers would only prove that two allocations happened.
	if restored.Outcome != settled.Summary.Outcome || restored.Preview != settled.Summary.Preview {
		t.Fatalf("the restored summary %+v differs from the live one %+v — a step would say two things",
			*restored, settled.Summary)
	}
	if !sameOptionalInt(restored.StartedAt, settled.Summary.StartedAt) ||
		!sameOptionalInt(restored.DurationMs, settled.Summary.DurationMs) ||
		!sameOptionalString(restored.Truncated, settled.Summary.Truncated) {
		t.Fatalf("the restored summary %+v differs from the live one %+v — a step would say two things",
			*restored, settled.Summary)
	}
}

// The block-opening call is settled by nothing: its block is the account.
//
// The run is CANCELLED rather than finished on purpose: `session.run` submits a
// command and waits for its outcome, so the announcement is the whole of what
// this surface says about it. A person's Stop closes the attempt, and even
// then the block-opening call raises no closing frame — the block it opened is
// that call's account (ADR-0040).
func TestAgentRunToolCall_ACallThatOpenedABlockIsNeverSettled(t *testing.T) {
	h := newAskHarnessWithOpts(t, protocol.Script{Steps: []protocol.Step{
		{Kind: protocol.StepTool, Name: "session.run", Arguments: map[string]any{"command": "df -h"}},
		{Kind: protocol.StepAnswer, Text: "41G free"},
		{Kind: protocol.StepEnd, Model: "fixture-model"},
	}}, WithAgentPolicy(autonomousPolicyStore(t)))

	sid := openLocalSession(t, h.conn)
	if _, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "ask-1", "sessionId": sid, "question": "how much disk is left?", "cwd": "/repo",
		"attachedContent": []any{},
	}, 1); errObj != nil {
		t.Fatalf("ask: %+v", errObj)
	}

	startedRaw := readToolCallPhase(t, h.conn, "started", 15*time.Second)
	var started struct {
		RunID      int64 `json:"runId"`
		OpensBlock bool  `json:"opensBlock"`
	}
	if err := json.Unmarshal(startedRaw, &started); err != nil {
		t.Fatalf("started: %v", err)
	}
	if !started.OpensBlock {
		t.Fatalf("session.run announced opensBlock=false: %s", startedRaw)
	}

	// The Stop closes the attempt. The request is written RAW and its answer is
	// read by the collector below, deliberately: a helper that reads the response
	// would consume the terminal agent.runState on the way to it.
	cancel, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "agent.cancel",
		"params": map[string]any{"runId": started.RunID},
	})
	if err != nil {
		t.Fatalf("marshal cancel: %v", err)
	}
	if err := h.conn.WriteMessage(websocket.TextMessage, cancel); err != nil {
		t.Fatalf("agent.cancel: %v", err)
	}

	startedFrames, settled := toolCallStartedFrames(t, h.conn, 20*time.Second)
	if startedFrames != 0 {
		t.Fatalf("started frames after the Stop = %d, want none: the call was announced once", startedFrames)
	}
	if settled != 0 {
		t.Fatalf("settled frames = %d, want none: the block the command opened is this call's account", settled)
	}
}
