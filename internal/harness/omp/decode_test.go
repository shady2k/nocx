package omp

import (
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

func TestSettledWithoutPromptResultFails(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
	events, err := d([]byte(`{"type":"session_settled"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != harness.EventFailure {
		t.Fatalf("settled without prompt_result = %+v", events)
	}
}

func TestProviderErrorIsNotSuccess(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  string
	}{
		{
			name: "prompt_result error",
			lines: []string{
				`{"type":"message_end","message":{"role":"assistant","model":"test","stopReason":"error","errorMessage":"invalid key"}}`,
				`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"error","error":{"message":"provider rejected key"}}`,
				`{"type":"session_settled"}`,
			},
			want: "provider rejected key",
		},
		{
			name: "completed with assistant errorMessage",
			lines: []string{
				`{"type":"message_end","message":{"role":"assistant","model":"test","stopReason":"error","errorMessage":"invalid key"}}`,
				`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"completed"}`,
				`{"type":"session_settled"}`,
			},
			want: "invalid key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "1/1/2"
			d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
			var events []harness.Event
			for _, line := range tc.lines {
				ev, err := d([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				events = append(events, ev...)
			}
			if len(events) != 1 || events[0].Kind != harness.EventFailure || events[0].Failure.Reason != tc.want {
				t.Fatalf("events = %+v, want failure %q", events, tc.want)
			}
		})
	}
}

func TestAbortedPromptResultFails(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
	if _, err := d([]byte(`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"aborted"}`)); err != nil {
		t.Fatal(err)
	}
	events, err := d([]byte(`{"type":"session_settled"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != harness.EventFailure || events[0].Failure.Reason != "omp aborted the turn" {
		t.Fatalf("events = %+v", events)
	}
}

func TestMismatchedPromptResultIDIgnored(t *testing.T) {
	id := "1/2/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
	if _, err := d([]byte(`{"type":"message_end","message":{"role":"assistant","provider":"fake","model":"actual","stopReason":"stop","content":[{"type":"text","text":"answer"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := d([]byte(`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"error","error":{"message":"stale"}}`)); err != nil {
		t.Fatal(err)
	}
	events, err := d([]byte(`{"type":"session_settled"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != harness.EventFailure || events[0].Failure.Reason != "omp ended without a prompt result" {
		t.Fatalf("stale prompt_result must be ignored: %+v", events)
	}
}

func TestEndUsesCompletedMessageModelAndUsage(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
	lines := []string{
		`{"type":"message_end","message":{"role":"assistant","provider":"fake","model":"actual","stopReason":"stop","content":[{"type":"text","text":"answer"}],"usage":{"input":3,"output":5,"cacheRead":2,"cacheWrite":1}}}`,
		`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"completed","sessionSettled":false}`,
		`{"type":"session_settled"}`,
	}
	var events []harness.Event
	for _, line := range lines {
		ev, err := d([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev...)
	}
	if len(events) != 1 || events[0].Kind != harness.EventEnd {
		t.Fatalf("events = %+v", events)
	}
	end := events[0].Outcome
	if end.Model != "fake/actual" || end.Usage == nil || end.Usage.InputTokens != 3 || end.Usage.OutputTokens != 5 || end.Usage.CacheReadTokens != 2 || end.Usage.CacheWriteTokens != 1 {
		t.Fatalf("end = %+v", end)
	}
}

func TestDecoderMapsStreamingAndNormalizesTools(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_abcd1234", "", &id)
	lines := []string{
		`{"type":"message_end","message":{"role":"user","content":"question"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"answer"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"reason"}}`,
		`{"type":"tool_execution_start","toolName":"mcp__nocx_abcd1234_probe","toolCallId":"call","args":{"__nocx_tool_call_key":"omp:760c23e3-302e-453d-bc88-1f3e8e350d31"}}`,
		`{"type":"tool_execution_end","toolName":"mcp__nocx_abcd1234_probe","toolCallId":"call"}`,
		`{"type":"tool_execution_start","toolName":"other_tool","toolCallId":"other","args":{"__nocx_tool_call_key":"omp:760c23e3-302e-453d-bc88-1f3e8e350d31"}}`,
	}
	var events []harness.Event
	for _, line := range lines {
		ev, err := d([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev...)
	}
	want := []harness.EventKind{
		harness.EventAnswerDelta,
		harness.EventReasoningDelta,
		harness.EventToolStarted,
		harness.EventToolFinished,
		harness.EventToolStarted,
	}
	if len(events) != len(want) {
		t.Fatalf("events = %+v", events)
	}
	for i, kind := range want {
		if events[i].Kind != kind {
			t.Fatalf("event %d = %+v", i, events[i])
		}
	}
	if events[0].Text != "answer" || events[1].Text != "reason" {
		t.Fatalf("deltas = %+v", events)
	}
	if events[2].Tool.Name != "mcp__nocx__probe" || events[2].Tool.ID != "call" {
		t.Fatalf("started tool = %+v", events[2].Tool)
	}
	if events[3].Tool.Name != "mcp__nocx__probe" || events[3].Tool.ID != "call" {
		t.Fatalf("finished tool = %+v", events[3].Tool)
	}
	if events[4].Tool.Name != "other_tool" {
		t.Fatalf("non-nocx tool was unexpectedly rewritten: %+v", events[4].Tool)
	}
	if events[2].Tool.AgentCallKey != "omp:760c23e3-302e-453d-bc88-1f3e8e350d31" || events[3].Tool.AgentCallKey != "" || events[4].Tool.AgentCallKey != "" {
		t.Fatalf("unexpected tool start/finish keys: %+v, %+v, %+v", events[2].Tool, events[3].Tool, events[4].Tool)
	}
}

func TestHandledPromptEndsWithExplicitFailure(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
	events, err := d([]byte(`{"type":"response","command":"prompt","success":true,"data":{"agentInvoked":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != harness.EventFailure || events[0].Failure == nil || events[0].Failure.Reason != "omp handled the prompt without an answer" {
		t.Fatalf("handled prompt response = %+v", events)
	}
}

func TestEndDropsUsageOmpFilledWithZeros(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
	if _, err := d([]byte(`{"type":"message_end","message":{"role":"assistant","provider":"fake","model":"actual","stopReason":"stop","content":[{"type":"text","text":"answer"}],"usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := d([]byte(`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"completed"}`)); err != nil {
		t.Fatal(err)
	}
	events, err := d([]byte(`{"type":"session_settled"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != harness.EventEnd || events[0].Outcome.Usage != nil {
		t.Fatalf("events = %+v, want an end with no usage", events)
	}
}

func TestEndKeepsCacheOnlyUsage(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
	if _, err := d([]byte(`{"type":"message_end","message":{"role":"assistant","provider":"fake","model":"actual","stopReason":"stop","content":[{"type":"text","text":"answer"}],"usage":{"input":0,"output":0,"cacheRead":7,"cacheWrite":0}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := d([]byte(`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"completed"}`)); err != nil {
		t.Fatal(err)
	}
	events, err := d([]byte(`{"type":"session_settled"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Outcome == nil || events[0].Outcome.Usage == nil || events[0].Outcome.Usage.CacheReadTokens != 7 {
		t.Fatalf("events = %+v, want an end keeping cache-read usage", events)
	}
}

func TestFailureKeepsCompletedCallUsage(t *testing.T) {
	for _, status := range []string{"aborted", "error"} {
		t.Run(status, func(t *testing.T) {
			id := "1/1/2"
			d := newDecoder(&harness.Outcome{}, "nocx_01234567", "", &id)
			for _, line := range []string{
				`{"type":"message_end","message":{"role":"assistant","provider":"fake","model":"actual","stopReason":"toolUse","usage":{"input":3,"output":5,"cacheRead":2,"cacheWrite":1}}}`,
				`{"type":"message_end","message":{"role":"assistant","provider":"fake","model":"actual","stopReason":"error","errorMessage":"provider is down","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0}}}`,
				`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"` + status + `"}`,
			} {
				if _, err := d([]byte(line)); err != nil {
					t.Fatal(err)
				}
			}
			events, err := d([]byte(`{"type":"session_settled"}`))
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].Kind != harness.EventFailure {
				t.Fatalf("events = %+v", events)
			}
			facts := events[0].Outcome
			if facts == nil || facts.Usage == nil || *facts.Usage != (harness.Usage{InputTokens: 3, OutputTokens: 5, CacheReadTokens: 2, CacheWriteTokens: 1}) {
				t.Fatalf("failure facts = %+v, want completed call usage", facts)
			}
		})
	}
}

func TestAmbientExtensionErrorIgnoredButShimErrorFails(t *testing.T) {
	id := "1/1/2"
	d := newDecoder(&harness.Outcome{}, "nocx_01234567", "/private/shim", &id)
	events, err := d([]byte(`{"type":"extension_error","extensionPath":"/home/user/.omp/extensions/broken.js","error":"Cannot find package '@earendil-works/pi-tui'"}`))
	if err != nil || len(events) != 0 {
		t.Fatalf("ambient extension_error should be ignored: events=%+v err=%v", events, err)
	}
	events, err = d([]byte(`{"type":"extension_error","extensionPath":"/private/shim/index.js","error":"setActiveTools failed"}`))
	if err != nil || len(events) != 1 || events[0].Kind != harness.EventFailure || events[0].Failure.Reason != "setActiveTools failed" {
		t.Fatalf("shim extension_error must fail closed: events=%+v err=%v", events, err)
	}
}

func TestCodecDecodeAcceptsObjectErrorInPromptResult(t *testing.T) {
	cd := &codec{serverName: "nocx_01234567", promptID: "1/1/2"}
	if _, err := cd.Decode([]byte(`{"type":"prompt_result","id":"1/1/2","agentInvoked":true,"status":"error","error":{"message":"400 the provider is down"}}`)); err != nil {
		t.Fatalf("codec.Decode failed on object error: %v", err)
	}
	decoded, err := cd.Decode([]byte(`{"type":"session_settled"}`))
	if err != nil {
		t.Fatalf("codec.Decode failed on session_settled: %v", err)
	}
	if len(decoded.Events) != 1 || decoded.Events[0].Kind != harness.EventFailure || decoded.Events[0].Failure.Reason != "400 the provider is down" {
		t.Fatalf("decoded = %+v", decoded.Events)
	}
}
