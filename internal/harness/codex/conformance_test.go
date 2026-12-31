package codex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/harness/harnesstest"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestRealCodexConformance(t *testing.T) {
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex is not installed on PATH")
	}
	harnesstest.Run(t, realCodexDriver)
}

type codexHostConfig struct {
	DataDir string   `json:"dataDir"`
	Env     []string `json:"env"`
	Model   string   `json:"model"`
}

type scriptUsage struct {
	InputTokens     int
	OutputTokens    int
	CacheReadTokens int
}

type scriptDelta struct {
	Text     string
	Thinking string
	Gate     <-chan struct{}
}

type scriptStep struct {
	Deltas     []scriptDelta
	Tool       bool
	Exec       string
	Usage      *scriptUsage
	StatusCode int
	Error      string
	Gate       <-chan struct{}
}

type fakeResponses struct {
	mu       sync.Mutex
	steps    []scriptStep
	requests [][]byte
	changed  chan struct{}
}

func newFakeResponses(steps ...scriptStep) *fakeResponses {
	return &fakeResponses{steps: steps, changed: make(chan struct{})}
}

func (f *fakeResponses) Requests() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.requests...)
}

func (f *fakeResponses) WaitRequests(ctx context.Context, n int) error {
	for {
		f.mu.Lock()
		if len(f.requests) >= n {
			f.mu.Unlock()
			return nil
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (f *fakeResponses) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, readErr := io.ReadAll(r.Body)
	if readErr != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	var request struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &request)
	f.mu.Lock()
	index := len(f.requests)
	f.requests = append(f.requests, raw)
	close(f.changed)
	f.changed = make(chan struct{})
	var step scriptStep
	if index < len(f.steps) {
		step = f.steps[index]
	} else {
		step = scriptStep{Deltas: []scriptDelta{{Text: "done"}}}
	}
	f.mu.Unlock()
	if step.Gate != nil {
		select {
		case <-step.Gate:
		case <-r.Context().Done():
			return
		}
	}
	if step.StatusCode != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(step.StatusCode)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": step.Error, "type": "invalid_request_error"}})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no flusher", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "close")
	emit := func(event string, payload map[string]any) bool {
		payload["type"] = event
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	responseID := fmt.Sprintf("resp-%d", index+1)
	if !emit("response.created", map[string]any{"response": map[string]any{
		"id": responseID, "object": "response", "created_at": 0, "status": "in_progress",
		"model": request.Model, "output": []any{}, "parallel_tool_calls": false, "tool_choice": "auto", "tools": []any{},
	}}) {
		return
	}
	var output []any
	if step.Tool || step.Exec != "" {
		toolIndex := 0
		if len(step.Deltas) > 0 {
			var text strings.Builder
			for _, delta := range step.Deltas {
				if delta.Gate != nil {
					select {
					case <-delta.Gate:
					case <-r.Context().Done():
						return
					}
				}
				text.WriteString(delta.Text)
			}
			msg := map[string]any{
				"id": "msg_1", "type": "message", "status": "completed", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text.String(), "annotations": []any{}}},
			}
			if !emit("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"id": "msg_1", "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}}) ||
				!emit("response.content_part.added", map[string]any{"item_id": "msg_1", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}) ||
				!emit("response.output_text.delta", map[string]any{"item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": text.String()}) ||
				!emit("response.output_text.done", map[string]any{"item_id": "msg_1", "output_index": 0, "content_index": 0, "text": text.String()}) ||
				!emit("response.content_part.done", map[string]any{"item_id": "msg_1", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": text.String(), "annotations": []any{}}}) ||
				!emit("response.output_item.done", map[string]any{"output_index": 0, "item": msg}) {
				return
			}
			output = append(output, msg)
			toolIndex = 1
		}
		script := `const r = await tools.mcp__nocx__probe({note:"from-model"}); text(JSON.stringify(r));`
		if step.Exec != "" {
			script = step.Exec
		}
		item := map[string]any{"id": "ctc_1", "type": "custom_tool_call", "status": "completed", "call_id": "call_1", "name": "exec", "input": script}
		if !emit("response.output_item.added", map[string]any{"output_index": toolIndex, "item": map[string]any{"id": "ctc_1", "type": "custom_tool_call", "status": "in_progress", "call_id": "call_1", "name": "exec", "input": ""}}) ||
			!emit("response.custom_tool_call_input.delta", map[string]any{"item_id": "ctc_1", "output_index": toolIndex, "delta": script}) ||
			!emit("response.custom_tool_call_input.done", map[string]any{"item_id": "ctc_1", "output_index": toolIndex, "input": script}) ||
			!emit("response.output_item.done", map[string]any{"output_index": toolIndex, "item": item}) {
			return
		}
		output = append(output, item)
	} else {
		type openItem struct {
			kind       string
			id         string
			index      int
			text       strings.Builder
			closeEvent func() bool
		}
		var items []*openItem
		var message, reasoning *openItem
		nextIndex := 0
		open := func(kind string) *openItem {
			if kind == "message" && message != nil {
				return message
			}
			if kind == "reasoning" && reasoning != nil {
				return reasoning
			}
			id := fmt.Sprintf("msg_%d", index+1)
			if kind == "reasoning" {
				id = fmt.Sprintf("rs_%d", index+1)
			}
			item := &openItem{kind: kind, id: id, index: nextIndex}
			nextIndex++
			items = append(items, item)
			if kind == "message" {
				message = item
				item.closeEvent = func() bool {
					text := item.text.String()
					if !emit("response.output_text.done", map[string]any{"item_id": item.id, "output_index": item.index, "content_index": 0, "text": text}) {
						return false
					}
					if !emit("response.content_part.done", map[string]any{"item_id": item.id, "output_index": item.index, "content_index": 0, "part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}) {
						return false
					}
					return emit("response.output_item.done", map[string]any{"output_index": item.index, "item": map[string]any{
						"id": item.id, "type": "message", "status": "completed", "role": "assistant",
						"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
					}})
				}
				if !emit("response.output_item.added", map[string]any{"output_index": item.index, "item": map[string]any{"id": item.id, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}}) ||
					!emit("response.content_part.added", map[string]any{"item_id": item.id, "output_index": item.index, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}) {
					return item
				}
			} else {
				reasoning = item
				item.closeEvent = func() bool {
					text := item.text.String()
					if !emit("response.reasoning_summary_text.done", map[string]any{"item_id": item.id, "output_index": item.index, "summary_index": 0, "text": text}) {
						return false
					}
					if !emit("response.reasoning_summary_part.done", map[string]any{"item_id": item.id, "output_index": item.index, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": text}}) {
						return false
					}
					return emit("response.output_item.done", map[string]any{"output_index": item.index, "item": map[string]any{
						"id": item.id, "type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": text}},
					}})
				}
				if !emit("response.output_item.added", map[string]any{"output_index": item.index, "item": map[string]any{"id": item.id, "type": "reasoning", "summary": []any{}}}) ||
					!emit("response.reasoning_summary_part.added", map[string]any{"item_id": item.id, "output_index": item.index, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": ""}}) {
					return item
				}
			}
			return item
		}
		for _, delta := range step.Deltas {
			if delta.Gate != nil {
				select {
				case <-delta.Gate:
				case <-r.Context().Done():
					return
				}
			}
			if delta.Text != "" {
				item := open("message")
				item.text.WriteString(delta.Text)
				if !emit("response.output_text.delta", map[string]any{"item_id": item.id, "output_index": item.index, "content_index": 0, "delta": delta.Text}) {
					return
				}
			}
			if delta.Thinking != "" {
				item := open("reasoning")
				item.text.WriteString(delta.Thinking)
				if !emit("response.reasoning_summary_text.delta", map[string]any{"item_id": item.id, "output_index": item.index, "summary_index": 0, "delta": delta.Thinking}) {
					return
				}
			}
		}
		for _, item := range items {
			if !item.closeEvent() {
				return
			}
			if item.kind == "message" {
				text := item.text.String()
				output = append(output, map[string]any{
					"id": item.id, "type": "message", "status": "completed", "role": "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
				})
			} else {
				text := item.text.String()
				output = append(output, map[string]any{
					"id": item.id, "type": "reasoning",
					"summary": []any{map[string]any{"type": "summary_text", "text": text}},
				})
			}
		}
	}
	response := map[string]any{
		"id": responseID, "object": "response", "created_at": 0, "status": "completed",
		"model": request.Model, "output": output,
	}
	if step.Usage != nil {
		response["usage"] = map[string]any{
			"input_tokens":          step.Usage.InputTokens,
			"output_tokens":         step.Usage.OutputTokens,
			"total_tokens":          step.Usage.InputTokens + step.Usage.OutputTokens,
			"input_tokens_details":  map[string]any{"cached_tokens": step.Usage.CacheReadTokens},
			"output_tokens_details": map[string]any{"reasoning_tokens": 0},
		}
	}
	if !emit("response.completed", map[string]any{"response": response}) {
		return
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func realCodexDriver(t *testing.T, s harnesstest.DriverSetup) harnesstest.Fixture {
	t.Helper()
	if s.HostConfig != "" {
		var cfg codexHostConfig
		if err := json.Unmarshal([]byte(s.HostConfig), &cfg); err != nil {
			t.Fatal(err)
		}
		c := NewWithBase(cfg.DataDir, cfg.Env, harness.Base{Environment: codexBaseEnvironment})
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		if _, err := c.Models(context.Background()); err != nil {
			t.Fatalf("warm codex catalogue: %v", err)
		}
		return harnesstest.Fixture{Harness: c, Model: cfg.Model, WorkingDirectoryRoot: filepath.Join(cfg.DataDir, "codex", "workspaces")}
	}
	real, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed on PATH")
	}
	gate := make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(gate) }) }
	t.Cleanup(unblock)
	var steps []scriptStep
	const toolName = "mcp__nocx__probe"
	switch s.Scenario {
	case harnesstest.Ordered:
		steps = []scriptStep{{Deltas: []scriptDelta{{Text: "Hel"}, {Thinking: "thinking", Gate: gate}, {Text: "lo"}}, Usage: &scriptUsage{InputTokens: 3, OutputTokens: 5, CacheReadTokens: 2}}}
	case harnesstest.Steering, harnesstest.CancelStream:
		steps = []scriptStep{{Deltas: []scriptDelta{{Text: "Hel"}, {Text: "lo", Gate: gate}}}}
	case harnesstest.ParentStream:
		steps = []scriptStep{{Deltas: []scriptDelta{{Text: "Hel"}}, Tool: true}}
	case harnesstest.Tool, harnesstest.CancelTool, harnesstest.ParentTool:
		steps = []scriptStep{{Tool: true}, {Deltas: []scriptDelta{{Text: "final"}}}}
	case harnesstest.ParentIdle:
		steps = []scriptStep{{Gate: gate}}
	case harnesstest.Failure:
		steps = []scriptStep{{StatusCode: 400, Error: "the provider is down"}}
	default:
		steps = []scriptStep{{Deltas: []scriptDelta{{Text: "first answer"}}}, {Deltas: []scriptDelta{{Text: "first answer"}}}, {Deltas: []scriptDelta{{Text: "first answer"}}}}
	}
	fake := newFakeResponses(steps...)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	root := codexTestRoot(t)
	bindir := filepath.Join(root, "bin")
	writeCodexWrapper(t, real, bindir)
	home := filepath.Join(root, "home")
	dataDir := filepath.Join(root, "data")
	if err = os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(bindir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(dataDir, "codex", "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dataDir, "codex", "home", "config.toml")
	writeCodexConfig(t, configPath, server.URL, "gpt-6.3-astra")
	env := []string{
		"PATH=" + bindir + ":" + os.Getenv("PATH"),
		"HOME=" + home,
		"OPENAI_API_KEY=sk-fake",
		"NOCX_CODEX_OBSERVATIONS=" + s.Dir,
	}
	base := harness.Base{Environment: codexBaseEnvironment}
	if s.Scenario == harnesstest.CancelTool {
		gatePath := filepath.Join(s.Dir, "cancel-tool")
		if err = syscall.Mkfifo(gatePath, 0o600); err != nil {
			t.Fatal(err)
		}
		base.Tools = func(context.Context, harness.SessionInfo) (harness.ToolSession, harness.ToolBridge, error) {
			bridge := harness.ToolBridge{Command: []string{s.ToolServerPath}, Env: []string{
				"MCP_BLOCK=1", "MCP_BLOCKEDFILE=" + filepath.Join(s.Dir, "blocked"), "MCP_CANCEL_GATE=" + gatePath,
				"MCP_PIDFILE=" + filepath.Join(s.Dir, "server.pid"), "NOCX_TEST_SECRET=bridge-only-secret",
			}}
			return &codexCancelToolSession{gate: gatePath}, bridge, nil
		}
	}
	c := NewWithBase(dataDir, env, base)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	snapshot, err := c.catalog(context.Background())
	if err != nil {
		t.Fatalf("warm codex catalogue: %v", err)
	}
	model := snapshot.defaultModel()
	if model == "" {
		t.Fatal("codex reported no default model")
	}
	writeCodexConfig(t, configPath, server.URL, model)
	rawHost, _ := json.Marshal(codexHostConfig{DataDir: dataDir, Env: c.env, Model: model})
	ready := func() {
		switch s.Scenario {
		case harnesstest.CancelTool, harnesstest.ParentTool:
			_ = readCodexFile(t, s.Dir, "blocked")
		default:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if waitErr := fake.WaitRequests(ctx, 1); waitErr != nil {
				t.Fatal(waitErr)
			}
		}
	}
	workspace := filepath.Join(dataDir, "codex", "workspaces", fmt.Sprintf("%x", sha256.Sum256([]byte("conversation-1"))))
	return harnesstest.Fixture{
		Harness:              c,
		Model:                model,
		ToolName:             toolName,
		WorkingDirectoryRoot: filepath.Join(dataDir, "codex", "workspaces"),
		HostConfig:           string(rawHost),
		Release:              unblock,
		Ready:                ready,
		Prompt: func() harnesstest.Prompt {
			reqs := fake.Requests()
			if len(reqs) == 0 {
				t.Fatal("no provider request")
			}
			return codexPrompt(t, reqs[len(reqs)-1], workspace)
		},
		AgentPID:         func() int { return codexPID(t, s.Dir) },
		AgentEnvironment: func() string { return readCodexFile(t, s.Dir, "environment") },
		ToolResult: func() string {
			reqs := fake.Requests()
			if len(reqs) == 0 {
				t.Fatal("no provider request")
			}
			return string(reqs[len(reqs)-1])
		},
		ChangeDefaultModel: func() string {
			t.Helper()
			other := ""
			for _, candidate := range snapshot.models {
				if id := candidate.id(); id != model {
					other = id
					break
				}
			}
			if other == "" {
				t.Fatal("codex reported only one model")
			}
			writeCodexConfig(t, configPath, server.URL, other)
			c.InvalidateCatalogue()
			return other
		},
	}
}

func codexTestRoot(t *testing.T) string {
	t.Helper()
	where, err := os.UserCacheDir()
	if err != nil || where == "" || strings.HasPrefix(filepath.Clean(where), "/tmp") {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil || home == "" {
			t.Fatal("no directory outside /tmp available for CODEX_HOME fixture")
		}
		where = filepath.Join(home, ".cache")
	}
	if mkErr := os.MkdirAll(where, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	root, err := os.MkdirTemp(where, "nocx-codex-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func writeCodexConfig(t *testing.T, path, serverURL, model string) {
	t.Helper()
	content := fmt.Sprintf(`model = %q
model_provider = "fake"
approval_policy = "never"
sandbox_mode = "read-only"
project_doc_max_bytes = 0
web_search = "disabled"

[model_providers.fake]
name = "fake"
base_url = %q
env_key = "OPENAI_API_KEY"
wire_api = "responses"

[skills]
include_instructions = false

[mcp_servers]
`, model, serverURL+"/v1")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeCodexWrapper(t *testing.T, real, bindir string) {
	t.Helper()
	if err := os.MkdirAll(bindir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1" = "app-server" ]; then
	printf '%s\n' "$$" > "$NOCX_CODEX_OBSERVATIONS/agent.pid"
	pwd -P > "$NOCX_CODEX_OBSERVATIONS/cwd"
	env > "$NOCX_CODEX_OBSERVATIONS/environment"
fi
exec ` + shellQuote(real) + ` "$@"
`
	if err := os.WriteFile(filepath.Join(bindir, "codex"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
		t.Fatal(err)
	}
}

func codexBaseEnvironment(context.Context) ([]string, error) {
	env := os.Environ()
	sanitized := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch {
		case strings.HasPrefix(key, "CODEX_"),
			strings.HasPrefix(key, "OPENAI_"),
			key == "NOCX_CODEX_OBSERVATIONS",
			key == "HOME",
			key == "PATH":
			continue
		}
		sanitized = append(sanitized, entry)
	}
	return sanitized, nil
}

func readCodexFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	waittest.WaitFor(t, "codex observation "+name, func() bool {
		raw, err := os.ReadFile(path) //nolint:gosec // isolated fixture observation in t.TempDir
		return err == nil && len(raw) > 0
	})
	raw, err := os.ReadFile(path) //nolint:gosec // isolated fixture observation in t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func codexPID(t *testing.T, dir string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readCodexFile(t, dir, "agent.pid")))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func codexPrompt(t *testing.T, raw []byte, workspace string) harnesstest.Prompt {
	t.Helper()
	var body struct {
		Model string `json:"model"`
		Input []struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"input"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	prompt := harnesstest.Prompt{Model: body.Model, Dir: workspace, History: string(raw)}
	var system []string
	for _, item := range body.Input {
		if item.Type != "message" {
			continue
		}
		var text strings.Builder
		for _, part := range item.Content {
			text.WriteString(part.Text)
		}
		switch item.Role {
		case "developer":
			system = append(system, text.String())
		case "user":
			value := strings.TrimSpace(text.String())
			if value != "" && !strings.HasPrefix(value, "<environment_context>") {
				prompt.Text = value
			}
		}
	}
	prompt.SystemPrompt = strings.Join(system, "\n")
	return prompt
}

type codexCancelToolSession struct {
	gate string
	once sync.Once
	err  error
}

func (*codexCancelToolSession) BeginTurn(harness.TurnAuthority) error { return nil }
func (s *codexCancelToolSession) EndTurn(context.Context) error {
	s.once.Do(func() {
		f, err := os.OpenFile(s.gate, os.O_WRONLY|syscall.O_NONBLOCK, 0o600) //nolint:gosec // test FIFO in t.TempDir
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENXIO) {
				s.err = err
			}
			return
		}
		defer func() { _ = f.Close() }()
		_, s.err = f.Write([]byte("cancel"))
	})
	return s.err
}
func (*codexCancelToolSession) Pending() bool                { return false }
func (*codexCancelToolSession) Retire(context.Context) error { return nil }

func TestRealCodexResumeAfterProcessClose(t *testing.T) {
	real := realCodexForTest(t)
	root := codexTestRoot(t)
	bindir := filepath.Join(root, "bin")
	writeCodexWrapper(t, real, bindir)
	fake := newFakeResponses(
		scriptStep{Deltas: []scriptDelta{{Text: "first answer"}}},
		scriptStep{Deltas: []scriptDelta{{Text: "second answer"}}},
	)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	home := filepath.Join(root, "home")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "codex", "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCodexConfig(t, filepath.Join(dataDir, "codex", "home", "config.toml"), server.URL, "gpt-6.3-astra")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	c := NewWithBase(dataDir, []string{
		"PATH=" + bindir + ":" + os.Getenv("PATH"),
		"HOME=" + home,
		"OPENAI_API_KEY=sk-fake",
		"NOCX_CODEX_OBSERVATIONS=" + root,
	}, harness.Base{Environment: codexBaseEnvironment})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	run := func(text string) string {
		t.Helper()
		turn, err := c.Run(context.Background(), harness.TurnSpec{
			ConversationID: "resume-conversation", Text: text, SystemPrompt: "system",
			Model: "gpt-6.3-astra", Dir: work,
		})
		if err != nil {
			t.Fatalf("Run %q: %v", text, err)
		}
		var answer strings.Builder
		for event := range turn.Events() {
			switch event.Kind {
			case harness.EventAnswerDelta:
				answer.WriteString(event.Text)
			case harness.EventFailure:
				t.Fatalf("turn %q failed: %+v", text, event.Failure)
			case harness.EventEnd:
			}
		}
		if _, err = turn.Wait(context.Background()); err != nil {
			t.Fatalf("Wait %q: %v", text, err)
		}
		return answer.String()
	}
	if got := run("hello"); got != "first answer" {
		t.Fatalf("first answer = %q", got)
	}
	if err := c.CloseConversation(context.Background(), "resume-conversation"); err != nil {
		t.Fatalf("CloseConversation: %v", err)
	}
	if got := run("followup"); got != "second answer" {
		t.Fatalf("second answer = %q", got)
	}
	requests := fake.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider received %d requests, want 2", len(requests))
	}
	if !strings.Contains(string(requests[1]), "first answer") || !strings.Contains(string(requests[1]), "followup") {
		t.Fatalf("resumed request lost conversation history: %.800s", requests[1])
	}
}

func readonlyPatchScript() string {
	patch := "*** Begin Patch\n*** Add File: readonly-usage-probe.txt\n+usage probe\n*** End Patch\n"
	quoted, err := json.Marshal(patch)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf(`let patchResult;
try { patchResult = "called: " + JSON.stringify(await tools.apply_patch(%s)); }
catch (e) { patchResult = "error: " + String(e); }
text(JSON.stringify({patchResult}));`, quoteForScript(quoted))
}

// quoteForScript turns the JSON string bytes into a JavaScript string literal;
// JSON quoting is a subset of JavaScript string syntax.
func quoteForScript(raw []byte) string { return string(raw) }

func newRealCodexTestConnector(t *testing.T, steps ...scriptStep) (*Connector, *fakeResponses, string) {
	t.Helper()
	real := realCodexForTest(t)
	root := codexTestRoot(t)
	bindir := filepath.Join(root, "bin")
	writeCodexWrapper(t, real, bindir)
	fake := newFakeResponses(steps...)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	home := filepath.Join(root, "home")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "codex", "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCodexConfig(t, filepath.Join(dataDir, "codex", "home", "config.toml"), server.URL, "gpt-6.3-astra")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	c := NewWithBase(dataDir, []string{
		"PATH=" + bindir + ":" + os.Getenv("PATH"),
		"HOME=" + home,
		"OPENAI_API_KEY=sk-fake",
		"NOCX_CODEX_OBSERVATIONS=" + root,
	}, harness.Base{Environment: codexBaseEnvironment})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c, fake, work
}

func runCodexTurn(t *testing.T, c *Connector, work, conversation, text string) (harness.Outcome, []harness.Event) {
	t.Helper()
	turn, err := c.Run(context.Background(), harness.TurnSpec{
		ConversationID: conversation, Text: text, Model: "gpt-6.3-astra", Dir: work,
	})
	if err != nil {
		t.Fatalf("Run %q: %v", text, err)
	}
	events := make([]harness.Event, 0, 8)
	for event := range turn.Events() {
		events = append(events, event)
	}
	outcome, err := turn.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait %q: %v (events=%+v)", text, err, events)
	}
	return outcome, events
}

func assertCodexUsage(t *testing.T, stage string, got *harness.Usage, input, output, cacheRead int) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: usage is missing, want input=%d output=%d cacheRead=%d", stage, input, output, cacheRead)
	}
	if got.InputTokens != input || got.OutputTokens != output || got.CacheReadTokens != cacheRead {
		t.Fatalf("%s: usage = %+v, want input=%d output=%d cacheRead=%d", stage, got, input, output, cacheRead)
	}
}

func TestRealCodexUsageAcrossCallsTurnsAndMissingMetric(t *testing.T) {
	c, fake, work := newRealCodexTestConnector(t,
		scriptStep{Exec: readonlyPatchScript(), Usage: &scriptUsage{InputTokens: 3, OutputTokens: 5, CacheReadTokens: 2}},
		scriptStep{Deltas: []scriptDelta{{Text: "two calls done"}}, Usage: &scriptUsage{InputTokens: 7, OutputTokens: 11, CacheReadTokens: 4}},
		scriptStep{Deltas: []scriptDelta{{Text: "next turn done"}}, Usage: &scriptUsage{InputTokens: 13, OutputTokens: 17, CacheReadTokens: 9}},
		scriptStep{Deltas: []scriptDelta{{Text: "missing metric done"}}},
		scriptStep{Deltas: []scriptDelta{{Text: "zero metric done"}}, Usage: &scriptUsage{}},
	)
	first, events := runCodexTurn(t, c, work, "usage-conversation", "make two model calls")
	if first.Model != "gpt-6.3-astra" {
		t.Fatalf("first turn model = %q, want confirmed canonical model", first.Model)
	}
	assertCodexUsage(t, "two calls in one turn", first.Usage, 10, 16, 6)
	if requests := fake.Requests(); len(requests) != 2 {
		t.Fatalf("after two-call turn provider requests = %d, want 2", len(requests))
	}
	if len(events) == 0 || events[len(events)-1].Kind != harness.EventEnd {
		t.Fatalf("first turn events = %+v", events)
	}

	second, _ := runCodexTurn(t, c, work, "usage-conversation", "next turn")
	assertCodexUsage(t, "next turn after two calls", second.Usage, 13, 17, 9)
	if requests := fake.Requests(); len(requests) != 3 {
		t.Fatalf("after second turn provider requests = %d, want 3", len(requests))
	}

	missing, _ := runCodexTurn(t, c, work, "usage-conversation", "response without metric")
	if missing.Usage != nil {
		t.Fatalf("missing metric materialized as %+v, want nil", missing.Usage)
	}
	zero, _ := runCodexTurn(t, c, work, "usage-conversation", "response with zero metric")
	assertCodexUsage(t, "explicit zero metric", zero.Usage, 0, 0, 0)
	if requests := fake.Requests(); len(requests) != 5 {
		t.Fatalf("after five turns provider requests = %d, want 5", len(requests))
	}
}

func TestRealCodexCancelPreservesConfirmedUsage(t *testing.T) {
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	c, fake, work := newRealCodexTestConnector(t,
		scriptStep{Exec: readonlyPatchScript(), Usage: &scriptUsage{InputTokens: 3, OutputTokens: 5, CacheReadTokens: 2}},
		scriptStep{Deltas: []scriptDelta{{Text: "partial", Gate: gate}}},
	)
	turn, err := c.Run(context.Background(), harness.TurnSpec{
		ConversationID: "usage-cancel", Text: "make a tool call then a second call", Model: "gpt-6.3-astra", Dir: work,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err = fake.WaitRequests(ctx, 2); err != nil {
		t.Fatalf("wait for second model call: %v", err)
	}
	if err = turn.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	events := make([]harness.Event, 0, 4)
	for event := range turn.Events() {
		events = append(events, event)
	}
	outcome, waitErr := turn.Wait(context.Background())
	if !errors.Is(waitErr, harness.ErrCancelled) {
		t.Fatalf("Wait = %v, want ErrCancelled (events=%+v)", waitErr, events)
	}
	assertCodexUsage(t, "cancel after first confirmed model call", outcome.Usage, 3, 5, 2)
	if len(events) == 0 {
		t.Fatal("cancelled turn produced no terminal event")
	}
	terminal := events[len(events)-1]
	if terminal.Kind != harness.EventFailure || terminal.Failure == nil || terminal.Failure.Reason != "cancelled" {
		t.Fatalf("terminal event = %+v, want cancelled failure", terminal)
	}
	assertCodexUsage(t, "cancelled terminal event", terminal.Outcome.Usage, 3, 5, 2)
}
