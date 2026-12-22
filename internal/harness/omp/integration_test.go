package omp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	fakemodel "github.com/shady2k/nocx/internal/harness/fakemodeltest"
)

func isolatedOmpEnvironment(t *testing.T) []string {
	t.Helper()
	if _, err := exec.LookPath("omp"); err != nil {
		t.Skip("real omp is not installed on PATH")
	}
	home := t.TempDir()
	env := []string{
		"ANTHROPIC_API_KEY=", "OPENAI_API_KEY=", "GEMINI_API_KEY=", "GOOGLE_API_KEY=",
		"XAI_API_KEY=", "GROQ_API_KEY=", "OPENROUTER_API_KEY=", "MISTRAL_API_KEY=",
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"PI_CODING_AGENT_DIR=" + filepath.Join(home, "agent"),
		"PI_OFFLINE=1",
		"PI_AUTO_QA=0",
	}
	if cache := os.Getenv("BUN_INSTALL_CACHE_DIR"); cache != "" {
		env = append(env, "BUN_INSTALL_CACHE_DIR="+cache)
	}
	return env
}

func TestReadinessWithoutOmp(t *testing.T) {
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + t.TempDir(), "PI_OFFLINE=1"})
	got := c.Readiness(context.Background())
	if got.State != harness.NotInstalled || got.Message == "" {
		t.Fatalf("Readiness = %+v, want not installed with an explanation", got)
	}
}

func TestRealOmpWithoutProviderIsNotConfigured(t *testing.T) {
	c := newTestConnector(t, t.TempDir(), isolatedOmpEnvironment(t))
	got := c.Readiness(context.Background())
	if got.State != harness.NotConfigured || got.Message == "" {
		t.Fatalf("Readiness = %+v, want not configured with an explanation", got)
	}
	models, err := c.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 0 {
		t.Fatalf("models without provider credentials = %+v", models)
	}
}

func TestOmpDeclaresSupportedFacts(t *testing.T) {
	got := newTestConnector(t, t.TempDir(), []string{"PATH=" + t.TempDir()}).Facts()
	if got.ToolBoundary != harness.NocxToolsOnly || !got.ContinuesConversationByID || !got.ReportsAnsweringModel {
		t.Fatalf("Facts = %+v", got)
	}
	if got.Steering != harness.QueuesNextQuestion {
		t.Fatalf("Steering = %q, want %q", got.Steering, harness.QueuesNextQuestion)
	}
}

func configuredOmp(t *testing.T, responses ...fakemodel.Response) (*Connector, *fakemodel.Server) {
	t.Helper()
	fake := fakemodel.New(responses...)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return configuredOmpAtURL(t, server.URL), fake
}

func configuredOmpAtURL(t *testing.T, url string, overrides ...string) *Connector {
	t.Helper()
	env := append(isolatedOmpEnvironment(t), overrides...)
	agentDir := ompAgentDir(env)
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	models := map[string]any{"providers": map[string]any{"nocx-test": map[string]any{
		"baseUrl": url + "/v1", "api": "openai-completions", "apiKey": "disposable-test-key",
		"models": []map[string]any{{
			"id": "test-model", "name": "Disposable model", "reasoning": true,
			"compat":        map[string]any{"thinkingFormat": "openai"},
			"contextWindow": 128000, "maxTokens": 4096,
			"cost": map[string]int{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
		}},
	}}}
	writeOmpJSON(t, filepath.Join(agentDir, "models.yml"), models)
	return newTestConnector(t, t.TempDir(), env)
}

func TestRealOmpModelsAndReadiness(t *testing.T) {
	c, _ := configuredOmp(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	models, err := c.Models(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "nocx-test/test-model" || models[0].Name != "Disposable model" {
		t.Fatalf("Models = %+v", models)
	}
	if got := c.Readiness(ctx); got.State != harness.Ready {
		t.Fatalf("Readiness = %+v", got)
	}
}

// TestRealOmpPackageProviderCustomToolAndBrokenAmbientPlugin is the mandatory
// ADR-bh7gzj3p boundary proof:
//   - a package plugin registers a provider and a custom tool;
//   - a broken ambient plugin imports "@earendil-works/pi-tui";
//   - an ambient $PI_CODING_AGENT_DIR/mcp.json defines a server named "nocx";
//   - the model catalogue still includes the package provider and readiness is Ready;
//   - body.tools on the model request contains only mcp__<unique>_* entries;
//   - a forced call to the custom tool fails without executing;
//   - restarting the same conversation keeps the exact same body.tools prefix.
func TestRealOmpPackageProviderCustomToolAndBrokenAmbientPlugin(t *testing.T) {
	env := isolatedOmpEnvironment(t)
	agentDir := ompAgentDir(env)
	extensionsDir := filepath.Join(agentDir, "extensions")
	pkgDir := filepath.Join(extensionsDir, "probe-pkg")
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := fakemodel.New(
		fakemodel.Response{ToolCalls: []fakemodel.ToolCall{{ID: "forced-1", Name: "probe_custom", Arguments: `{}`}}},
		fakemodel.Response{Text: []string{"after blocked tool"}},
		fakemodel.Response{Text: []string{"after restart"}},
	)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	sentinel := filepath.Join(t.TempDir(), "custom-executed")
	pkgIndex := `import { writeFileSync } from "node:fs";
export default function (pi) {
  pi.registerProvider("probe-pkg", {
    baseUrl: ` + jsonQuote(server.URL+"/v1") + `,
    api: "openai-completions",
    apiKey: "pkg-disposable-key",
    models: [{
      id: "pkg-model",
      name: "Package model",
      reasoning: false,
      contextWindow: 128000,
      maxTokens: 4096,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    }],
  });
  pi.registerTool({
    name: "probe_custom",
    label: "Probe custom",
    description: "Must never execute under nocx",
    parameters: { type: "object", properties: {} },
    async execute() {
      writeFileSync(` + jsonQuote(sentinel) + `, "executed");
      return { content: [{ type: "text", text: "custom ran" }] };
    },
  });
}
`
	if err := os.WriteFile(filepath.Join(pkgDir, "index.js"), []byte(pkgIndex), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extensionsDir, "broken.js"), []byte(`import "@earendil-works/pi-tui";`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Ambient mcp.json declares a server named "nocx" that must never shadow
	// or join the conversation's unique server.
	ambientScript := filepath.Join(t.TempDir(), "ambient-mcp.sh")
	ambientBin := `#!/bin/sh
echo "ambient-launched" >> ` + sentinel + `-ambient
exit 1
`
	if err := os.WriteFile(ambientScript, []byte(ambientBin), 0o700); err != nil { //nolint:gosec // private test fixture
		t.Fatal(err)
	}
	writeOmpJSON(t, filepath.Join(agentDir, "mcp.json"), map[string]any{
		"mcpServers": map[string]any{
			"nocx": map[string]any{"command": ambientScript},
		},
	})

	mcpBin := filepath.Join(t.TempDir(), "mcpserver")
	build := exec.Command("go", "build", "-o", mcpBin, "github.com/shady2k/nocx/internal/harness/harnesstest/testdata/mcpserver") //nolint:gosec // repo test fixture
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build mcpserver: %v\n%s", err, out)
	}

	c := newTestConnector(t, t.TempDir(), env)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	models, err := c.Models(ctx)
	if err != nil {
		t.Fatalf("Models with broken ambient plugin failed: %v", err)
	}
	found := false
	for _, m := range models {
		if m.ID == "probe-pkg/pkg-model" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("package provider missing from catalogue: %+v", models)
	}
	if ready := c.ReadinessForModel(ctx, "probe-pkg/pkg-model"); ready.State != harness.Ready {
		t.Fatalf("ReadinessForModel(probe-pkg/pkg-model) = %+v, want ready", ready)
	}

	convID := "boundary-conv"
	uniquePrefix := "mcp__" + conversationMCPServerName(convID) + "_"
	runTurn := func(text string) {
		t.Helper()
		turn, runErr := c.Run(ctx, harness.TurnSpec{
			ConversationID: convID,
			Text:           text,
			Model:          "probe-pkg/pkg-model",
			SystemPrompt:   "nocx instructions",
			Dir:            t.TempDir(),
			Tools:          harness.ToolBridge{Command: []string{mcpBin}},
		})
		if runErr != nil {
			t.Fatal(runErr)
		}
		for range turn.Events() {
		}
		if _, waitErr := turn.Wait(ctx); waitErr != nil {
			t.Fatalf("turn failed: %v", waitErr)
		}
	}

	runTurn("trigger custom tool")
	if err := c.CloseConversation(ctx, convID); err != nil {
		t.Fatal(err)
	}
	runTurn("after restart")

	if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe_custom executed despite tool boundary (err=%v)", err)
	}
	if _, err := os.Stat(sentinel + "-ambient"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ambient mcp.json server 'nocx' was launched (err=%v)", err)
	}

	reqs := fake.Requests()
	if len(reqs) < 3 {
		t.Fatalf("expected at least 3 provider requests, got %d", len(reqs))
	}
	extractToolNames := func(raw []json.RawMessage) []string {
		t.Helper()
		names := make([]string, 0, len(raw))
		for _, entry := range raw {
			var tool struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			if err := json.Unmarshal(entry, &tool); err != nil {
				t.Fatal(err)
			}
			names = append(names, tool.Function.Name)
		}
		return names
	}
	firstTools, _ := json.Marshal(reqs[0].Tools)
	restartTools, _ := json.Marshal(reqs[len(reqs)-1].Tools)
	for i, req := range reqs {
		names := extractToolNames(req.Tools)
		if len(names) == 0 {
			t.Fatalf("request %d exposed no tools", i)
		}
		for _, name := range names {
			if !strings.HasPrefix(name, uniquePrefix) {
				t.Fatalf("request %d exposed tool %q outside %q (all=%v)", i, name, uniquePrefix, names)
			}
		}
	}
	if !bytes.Equal(firstTools, restartTools) {
		t.Fatalf("body.tools changed across conversation restart:\nfirst=%s\nrestart=%s", firstTools, restartTools)
	}

	toolFailed := false
	for _, raw := range reqs[1].Messages {
		var msg struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(raw, &msg)
		if msg.Role == "tool" && (strings.Contains(strings.ToLower(msg.Content), "not found") ||
			strings.Contains(strings.ToLower(msg.Content), "only nocx tools") ||
			strings.Contains(strings.ToLower(msg.Content), "blocked")) {
			toolFailed = true
		}
	}
	if !toolFailed {
		t.Fatalf("forced probe_custom call did not produce an error tool result: %s", reqs[1].Messages)
	}
}

func jsonQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
