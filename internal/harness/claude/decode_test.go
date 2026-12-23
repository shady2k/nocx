package claude

import (
	"errors"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

func newTestStreamDecoder() *streamDecoder {
	promptID := ""
	return &streamDecoder{
		outcome:    &harness.Outcome{},
		promptID:   &promptID,
		hasTools:   true,
		model:      "claude-opus-5-6",
		sessionID:  "session-1",
		tracker:    &nativeResumeTracker{},
		checkpoint: func() error { return nil },
	}
}

func decodeAll(t *testing.T, d *streamDecoder, lines ...string) (events []harness.Event, responses []*harness.Response) {
	t.Helper()
	for _, line := range lines {
		decoded, err := d.decodeLine([]byte(line))
		if err != nil {
			t.Fatalf("decode %s: %v", line, err)
		}
		events = append(events, decoded.Events...)
		if decoded.Response != nil {
			responses = append(responses, decoded.Response)
		}
	}
	return events, responses
}

func TestDecoderMapsAnswerThinkingToolsAndResultWithoutDuplicates(t *testing.T) {
	d := newTestStreamDecoder()
	events, _ := decodeAll(t, d,
		`{"type":"system","subtype":"init","model":"claude-opus-5-6","tools":["mcp__nocx__echo"],"mcp_servers":[{"name":"nocx","status":"connected","source":"dynamic"}]}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"plan"}}}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","model":"claude-opus-5-6","content":[{"type":"text","text":"Hello"},{"type":"tool_use","id":"toolu_1","name":"mcp__nocx__echo","input":{}}]}}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","model":"claude-opus-5-6","content":[{"type":"tool_use","id":"toolu_1","name":"mcp__nocx__echo","input":{}}]}}`,
		`{"type":"assistant","message":{"id":"m2","role":"assistant","model":"claude-opus-5-6","content":[{"type":"tool_use","id":"toolu_2","name":"mcp__nocx__hang","input":{}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"ok"}]}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"duplicate"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","result":"final text must not duplicate streamed text","usage":{"input_tokens":3,"output_tokens":5,"cache_read_input_tokens":2,"cache_creation_input_tokens":1},"modelUsage":{"claude-opus-5-6":{"inputTokens":3,"outputTokens":5,"cacheReadInputTokens":2,"cacheCreationInputTokens":1}}}`,
	)
	wantKinds := []harness.EventKind{
		harness.EventAnswerDelta, harness.EventReasoningDelta,
		harness.EventToolStarted, harness.EventToolStarted,
		harness.EventToolFinished, harness.EventEnd,
	}
	if len(events) != len(wantKinds) {
		t.Fatalf("events = %+v", events)
	}
	for i, kind := range wantKinds {
		if events[i].Kind != kind {
			t.Fatalf("event %d = %+v, want %s", i, events[i], kind)
		}
	}
	if events[0].Text != "Hel" || events[1].Text != "plan" {
		t.Fatalf("deltas = %+v", events[:2])
	}
	if events[2].Tool.Name != "mcp__nocx__echo" || events[2].Tool.ID != "toolu_1" || events[2].Tool.AgentCallKey != "toolu_1" {
		t.Fatalf("tool start = %+v", events[2].Tool)
	}
	if events[3].Tool.Name != "mcp__nocx__hang" || events[3].Tool.ID != "toolu_2" {
		t.Fatalf("second tool start = %+v", events[3].Tool)
	}
	if events[4].Tool.Name != "mcp__nocx__echo" || events[4].Tool.ID != "toolu_1" {
		t.Fatalf("tool finish = %+v", events[4].Tool)
	}
	end := events[5].Outcome
	if end == nil || end.Model != "claude-opus-5-6" || end.Usage == nil {
		t.Fatalf("end outcome = %+v", end)
	}
	if *end.Usage != (harness.Usage{InputTokens: 3, OutputTokens: 5, CacheReadTokens: 2, CacheWriteTokens: 1}) {
		t.Fatalf("usage = %+v", *end.Usage)
	}
	if decoded, err := d.decodeLine([]byte(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"late"}}}`)); err != nil || len(decoded.Events) != 0 {
		t.Fatalf("decoder emitted after terminal: %+v, %v", decoded.Events, err)
	}
}

func TestDecoderFallsBackToResultTextAndModelUsageWithoutUsage(t *testing.T) {
	d := newTestStreamDecoder()
	events, _ := decodeAll(t, d,
		`{"type":"result","subtype":"success","terminal_reason":"completed","result":"answer from result","modelUsage":{"claude-sonnet-5-6":{"inputTokens":7,"outputTokens":9,"cacheReadInputTokens":1,"cacheCreationInputTokens":2}}}`,
	)
	if len(events) != 2 || events[0].Kind != harness.EventAnswerDelta || events[0].Text != "answer from result" || events[1].Kind != harness.EventEnd {
		t.Fatalf("events = %+v", events)
	}
	outcome := events[1].Outcome
	if outcome.Model != "claude-sonnet-5-6" || outcome.Usage == nil || *outcome.Usage != (harness.Usage{InputTokens: 7, OutputTokens: 9, CacheReadTokens: 1, CacheWriteTokens: 2}) {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestDecoderFailureMapping(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  []string
	}{
		{
			name:  "aborted streaming",
			lines: []string{`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming","errors":["interrupted"]}`},
			want:  []string{"interrupted", "aborted_streaming"},
		},
		{
			name:  "aborted tools even when marked success",
			lines: []string{`{"type":"result","subtype":"success","is_error":false,"terminal_reason":"aborted_tools"}`},
			want:  []string{"aborted_tools"},
		},
		{
			name:  "resume target not found",
			lines: []string{`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"completed","startup_failure_reason":"resume_target_not_found","errors":["No conversation found with session ID: abc"]}`},
			want:  []string{"Claude Code conversation session was lost", "No conversation found with session ID: abc"},
		},
		{
			name:  "result error without details",
			lines: []string{`{"type":"result","subtype":"error_during_execution","is_error":true}`},
			want:  []string{"error_during_execution"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestStreamDecoder()
			events, _ := decodeAll(t, d, tc.lines...)
			if len(events) != 1 || events[0].Kind != harness.EventFailure || events[0].Failure == nil {
				t.Fatalf("events = %+v", events)
			}
			for _, want := range tc.want {
				if !strings.Contains(events[0].Failure.Reason, want) {
					t.Fatalf("failure reason = %q, want %q", events[0].Failure.Reason, want)
				}
			}
		})
	}
}

func TestDecoderRejectsBoundaryViolations(t *testing.T) {
	cases := []struct {
		name  string
		init  string
		want  string
		pin   string
		tools bool
	}{
		{
			name:  "foreign MCP server",
			init:  `{"type":"system","subtype":"init","tools":["mcp__nocx__echo"],"mcp_servers":[{"name":"nocx","status":"connected"},{"name":"evil","status":"connected"}]}`,
			want:  "foreign MCP server",
			tools: true,
		},
		{
			name:  "failed MCP server",
			init:  `{"type":"system","subtype":"init","tools":["mcp__nocx__echo"],"mcp_servers":[{"name":"nocx","status":"failed"}]}`,
			want:  "did not connect",
			tools: true,
		},
		{
			name:  "tool outside boundary",
			init:  `{"type":"system","subtype":"init","tools":["Bash"],"mcp_servers":[{"name":"nocx","status":"connected"}]}`,
			want:  "outside nocx's boundary",
			tools: true,
		},
		{
			name:  "missing nocx MCP tools",
			init:  `{"type":"system","subtype":"init","tools":[],"mcp_servers":[{"name":"nocx","status":"connected"}]}`,
			want:  "started without its nocx MCP tools",
			tools: true,
		},
		{
			name:  "changed pinned model",
			init:  `{"type":"system","subtype":"init","model":"claude-sonnet-5-6","tools":["mcp__nocx__echo"],"mcp_servers":[{"name":"nocx","status":"connected"}]}`,
			want:  "changed the pinned model",
			pin:   "claude-opus-5-6",
			tools: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestStreamDecoder()
			d.hasTools = tc.tools
			d.pinnedModel = tc.pin
			if _, err := d.decodeLine([]byte(tc.init)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("decode error = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestDecoderRejectsPermissionRequestAndAuthRetry(t *testing.T) {
	t.Run("permission request", func(t *testing.T) {
		d := newTestStreamDecoder()
		if _, err := d.decodeLine([]byte(`{"type":"control_request","request_id":"p1","request":{"subtype":"can_use_tool","tool_name":"mcp__nocx__echo"}}`)); err == nil || !strings.Contains(err.Error(), "permission") {
			t.Fatalf("decode error = %v, want permission rejection", err)
		}
	})
	t.Run("auth retry fails before result", func(t *testing.T) {
		d := newTestStreamDecoder()
		if _, err := d.decodeLine([]byte(`{"type":"system","subtype":"api_retry","error":"authentication_failed","error_status":401,"attempt":1,"max_retries":10}`)); err == nil || !strings.Contains(err.Error(), "authentication failed") {
			t.Fatalf("decode error = %v, want authentication failure", err)
		}
	})
	t.Run("overloaded retry waits for result", func(t *testing.T) {
		d := newTestStreamDecoder()
		events, _ := decodeAll(t, d, `{"type":"system","subtype":"api_retry","error":"overloaded","error_status":529,"attempt":1}`)
		if len(events) != 0 {
			t.Fatalf("events = %+v", events)
		}
	})
}

func TestDecoderPromptAcknowledgementMatchesCommandUUIDOnce(t *testing.T) {
	d := newTestStreamDecoder()
	*d.promptID = "prompt-1"
	_, responses := decodeAll(t, d,
		`{"type":"command_lifecycle","command_uuid":"other","state":"started"}`,
		`{"type":"command_lifecycle","command_uuid":"prompt-1","state":"queued"}`,
		`{"type":"command_lifecycle","command_uuid":"prompt-1","state":"started"}`,
	)
	if len(responses) != 1 || responses[0].ID != "prompt-1" || responses[0].Error != "" {
		t.Fatalf("responses = %+v", responses)
	}
	payload, ok := responses[0].Payload.(map[string]any)
	if !ok || payload["state"] != "queued" {
		t.Fatalf("payload = %+v", responses[0].Payload)
	}
	d2 := newTestStreamDecoder()
	*d2.promptID = "prompt-2"
	_, responses = decodeAll(t, d2, `{"type":"command_lifecycle","command_uuid":"prompt-2","state":"cancelled"}`)
	if len(responses) != 1 || responses[0].Error != "claude cancelled the prompt" {
		t.Fatalf("cancelled response = %+v", responses)
	}
}

func TestDecoderPropagatesCheckpointFailure(t *testing.T) {
	d := newTestStreamDecoder()
	d.checkpoint = func() error { return errors.New("disk full") }
	if _, err := d.decodeLine([]byte(`{"type":"result","subtype":"success","terminal_reason":"completed","result":"hello"}`)); err == nil || !strings.Contains(err.Error(), "checkpoint claude session: disk full") {
		t.Fatalf("checkpoint error = %v", err)
	}
}

func TestDecoderDoesNotCheckpointStartupFailure(t *testing.T) {
	d := newTestStreamDecoder()
	d.checkpoint = func() error { return errors.New("missing transcript") }
	events, _ := decodeAll(t, d, `{"type":"result","subtype":"error_during_execution","is_error":true,"startup_failure_reason":"resume_target_not_found","errors":["No conversation found"]}`)
	if len(events) != 1 || events[0].Failure == nil || !strings.Contains(events[0].Failure.Reason, "conversation session was lost") {
		t.Fatalf("events = %+v", events)
	}
}

func TestCodecEncodesCommandsAndPromptUUID(t *testing.T) {
	c := &codec{}
	raw, err := c.Encode("id-1", harness.Command{Name: "prompt", Payload: map[string]any{"text": "question"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"message":{"content":[{"text":"question","type":"text"}],"role":"user"},"type":"user","uuid":"id-1"}` + "\n"
	if string(raw) != want {
		t.Fatalf("encoded prompt = %s, want %s", raw, want)
	}
	raw, err = c.Encode("id-2", harness.Command{Name: "interrupt"})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"request":{"subtype":"interrupt"},"request_id":"id-2","type":"control_request"}` + "\n"
	if string(raw) != want {
		t.Fatalf("encoded interrupt = %s, want %s", raw, want)
	}
	if _, ok := c.SteerCommand("steer"); ok {
		t.Fatal("claude must not advertise steering")
	}
	if steps := c.Setup(); len(steps) != 1 || steps[0].Command.Name != "initialize" {
		t.Fatalf("setup = %+v", steps)
	}
}
