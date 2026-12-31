package codex

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

func TestThreadSetupSendsResolvedModelNameAndReportsConfirmedModel(t *testing.T) {
	snapshot := probeSnapshot{loggedIn: true, models: []codexModel{
		{ID: "model-alias", Model: "gpt-6.3-astra", DisplayName: "Astra"},
	}}
	resolved := snapshot.resolveModel("model-alias")
	if resolved != "gpt-6.3-astra" {
		t.Fatalf("resolveModel(alias) = %q, want canonical name", resolved)
	}
	c := &codec{model: resolved, workspaceDir: t.TempDir(), resumePath: filepath.Join(t.TempDir(), "resume.json"), openTools: map[string]string{}, deltaSeen: map[string]bool{}}
	raw, err := c.Encode("1", harness.Command{Name: "thread"})
	if err != nil {
		t.Fatalf("Encode thread: %v", err)
	}
	if strings.Contains(string(raw), `"model":"model-alias"`) {
		t.Fatalf("thread/start sent the catalogue id instead of the resolved name: %s", raw)
	}
	if !strings.Contains(string(raw), `"model":"gpt-6.3-astra"`) {
		t.Fatalf("thread/start did not send the resolved model name: %s", raw)
	}
	steps := c.Setup()
	if len(steps) != 2 || steps[1].Check == nil {
		t.Fatalf("Setup steps = %+v", steps)
	}
	payload := map[string]any{
		"model":  "gpt-6.3-astra",
		"thread": map[string]any{"id": "thr-1", "path": "/tmp/rollout.jsonl"},
	}
	if err = steps[1].Check(payload); err != nil {
		t.Fatalf("thread Check: %v", err)
	}
	if c.outcome.Model != "gpt-6.3-astra" || c.model != "gpt-6.3-astra" {
		t.Fatalf("confirmed model = %q outcome = %q", c.model, c.outcome.Model)
	}
	if model := steps[1].Model(); model != "gpt-6.3-astra" {
		t.Fatalf("Step.Model = %q", model)
	}
}

func TestThreadSetupRequiresConfirmedModelAndRejectsMismatch(t *testing.T) {
	makeCodec := func(want string) *codec {
		return &codec{model: want, workspaceDir: t.TempDir(), resumePath: filepath.Join(t.TempDir(), "resume.json"), openTools: map[string]string{}, deltaSeen: map[string]bool{}}
	}
	steps := makeCodec("gpt-6.3-astra").Setup()[1]
	if err := steps.Check(map[string]any{"thread": map[string]any{"id": "thr-1"}}); err == nil {
		t.Fatal("thread setup without any confirmed model was accepted")
	}
	if err := steps.Check(map[string]any{"model": "other-model", "thread": map[string]any{"id": "thr-1"}}); err == nil {
		t.Fatal("thread setup that opened another model was accepted")
	}
	if err := steps.Check(map[string]any{"model": "gpt-6.3-astra", "thread": map[string]any{"id": "thr-1", "model": "other-model"}}); err == nil {
		t.Fatal("thread setup with conflicting top-level and thread models was accepted")
	}
	// A default turn has no requested model: only the thread response confirms it.
	defaultCodec := makeCodec("")
	if err := defaultCodec.Setup()[1].Check(map[string]any{
		"model":  "gpt-6.3-astra",
		"thread": map[string]any{"id": "thr-1"},
	}); err != nil {
		t.Fatalf("default model confirmation: %v", err)
	}
	defaultCodec.BeginTurn(harness.TurnSpec{Text: "hello"})
	if defaultCodec.outcome.Model != "gpt-6.3-astra" {
		t.Fatalf("default outcome model = %q", defaultCodec.outcome.Model)
	}
}

func TestCodexDoesNotClaimSteering(t *testing.T) {
	facts := (&Connector{}).Facts()
	if facts.Steering != harness.QueuesNextQuestion {
		t.Fatalf("Steering = %q, want QueuesNextQuestion without a truthfully recoverable steer cancel", facts.Steering)
	}
	c := &codec{}
	if _, ok := c.SteerCommand("steer this"); ok {
		t.Fatal("codec accepted a steer while Facts declares QueuesNextQuestion")
	}
}

func TestCodecDecodePartiallyConfirmsUsageAndDistinguishesMissing(t *testing.T) {
	c := &codec{openTools: map[string]string{}, deltaSeen: map[string]bool{}, promptSent: true, currentTurnID: "turn-1"}
	if _, err := c.Decode([]byte(`{"jsonrpc":"2.0","method":"thread/tokenUsage/updated","params":{"turnId":"turn-1","tokenUsage":{"last":{"inputTokens":4,"outputTokens":2,"cachedInputTokens":1}}}}`)); err != nil {
		t.Fatalf("usage notification: %v", err)
	}
	if c.outcome.Usage == nil || c.outcome.Usage.InputTokens != 4 || c.outcome.Usage.OutputTokens != 2 || c.outcome.Usage.CacheReadTokens != 1 {
		t.Fatalf("usage after first call = %+v", c.outcome.Usage)
	}
	if _, err := c.Decode([]byte(`{"jsonrpc":"2.0","method":"thread/tokenUsage/updated","params":{"turnId":"turn-1","tokenUsage":{"last":{"inputTokens":6,"outputTokens":3,"cachedInputTokens":2}}}}`)); err != nil {
		t.Fatalf("second usage notification: %v", err)
	}
	if c.outcome.Usage.InputTokens != 10 || c.outcome.Usage.OutputTokens != 5 || c.outcome.Usage.CacheReadTokens != 3 {
		t.Fatalf("usage after two calls = %+v", c.outcome.Usage)
	}
	zero := &codec{openTools: map[string]string{}, deltaSeen: map[string]bool{}, promptSent: true, currentTurnID: "turn-1"}
	if _, err := zero.Decode([]byte(`{"jsonrpc":"2.0","method":"thread/tokenUsage/updated","params":{"turnId":"turn-1","tokenUsage":{"last":{"inputTokens":0,"outputTokens":0,"cachedInputTokens":0}}}}`)); err != nil {
		t.Fatal(err)
	}
	if zero.outcome.Usage == nil || zero.outcome.Usage.InputTokens != 0 || zero.outcome.Usage.OutputTokens != 0 || zero.outcome.Usage.CacheReadTokens != 0 {
		t.Fatalf("explicit zero usage = %+v", zero.outcome.Usage)
	}
	missing := &codec{openTools: map[string]string{}, deltaSeen: map[string]bool{}, promptSent: true, currentTurnID: "turn-1"}
	if _, err := missing.Decode([]byte(`{"jsonrpc":"2.0","method":"turn/started","params":{"turn":{"id":"turn-1"}}}`)); err != nil {
		t.Fatal(err)
	}
	if missing.outcome.Usage != nil {
		t.Fatalf("missing usage metric materialized as %+v", missing.outcome.Usage)
	}
}

func TestRefusalReplyUsesSharedEnvelopeEncoding(t *testing.T) {
	reply, err := refusalReply(json.RawMessage(`"7"`), "mcpServer/elicitation/request", nil)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := parseRPCFrame(reply)
	if err != nil {
		t.Fatalf("refusal reply is not a valid frame: %v (%s)", err, reply)
	}
	if frame.Kind != rpcResponse || frame.IDDisplay != "7" || string(frame.Result) != `{"action":"decline"}` {
		t.Fatalf("frame = %+v (%s)", frame, reply)
	}
}
