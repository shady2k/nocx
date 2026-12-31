package claude

import (
	"context"
	"encoding/json"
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

func TestRealClaudeConformance(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude is not installed on PATH")
	}
	harnesstest.Run(t, realClaudeDriver)
}

type claudeHostConfig struct {
	DataDir string
	Env     []string
	Model   string
}

type fakeAnthropic struct {
	mu           sync.Mutex
	requests     []json.RawMessage
	changed      chan struct{}
	gate         chan struct{}
	scenario     harnesstest.Scenario
	toolName     string
	seq          int
	failNext     int
	authFailNext int
}

func newFakeAnthropic(scenario harnesstest.Scenario, gate chan struct{}, toolName string) *fakeAnthropic {
	return &fakeAnthropic{changed: make(chan struct{}), gate: gate, scenario: scenario, toolName: toolName}
}

func (f *fakeAnthropic) addRequest(raw json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, append(json.RawMessage(nil), raw...))
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeAnthropic) Requests() []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]json.RawMessage, len(f.requests))
	copy(out, f.requests)
	return out
}

func (f *fakeAnthropic) FailNext(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext += n
}

func (f *fakeAnthropic) FailAuthNext(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authFailNext += n
}

func (f *fakeAnthropic) AllowRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext = 0
	f.authFailNext = 0
}

func (f *fakeAnthropic) WaitRequests(ctx context.Context, n int) error {
	for {
		f.mu.Lock()
		if len(f.requests) >= n {
			f.mu.Unlock()
			return nil
		}
		wait := f.changed
		f.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type fakeContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

type fakeMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type fakeRequest struct {
	Model    string          `json:"model"`
	System   json.RawMessage `json:"system"`
	Messages []fakeMessage   `json:"messages"`
	Stream   bool            `json:"stream"`
}

func flatten(stringOrBlocks json.RawMessage) (string, bool) {
	if len(stringOrBlocks) == 0 {
		return "", false
	}
	var text string
	if json.Unmarshal(stringOrBlocks, &text) == nil {
		return text, false
	}
	var blocks []fakeContentBlock
	if json.Unmarshal(stringOrBlocks, &blocks) != nil {
		return "", false
	}
	var parts []string
	hasToolResult := false
	for _, block := range blocks {
		switch block.Type {
		case "text":
			parts = append(parts, block.Text)
		case "tool_result":
			hasToolResult = true
			inner, _ := flatten(block.Content)
			parts = append(parts, inner)
		}
	}
	return strings.Join(parts, "\n"), hasToolResult
}

func parseFakeRequest(raw json.RawMessage) fakeRequest {
	var body fakeRequest
	_ = json.Unmarshal(raw, &body)
	return body
}

func (f *fakeAnthropic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages" {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	body := parseFakeRequest(raw)
	f.mu.Lock()
	fail := f.failNext > 0
	if fail {
		f.failNext--
	}
	authFail := false
	if !fail && f.authFailNext > 0 {
		authFail = true
		f.authFailNext--
	}
	f.mu.Unlock()
	if authFail {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`))
		f.addRequest(raw)
		return
	}
	if fail || f.scenario == harnesstest.Failure {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"the provider is down"}}`))
		f.addRequest(raw)
		return
	}
	f.addRequest(raw)
	model := body.Model
	if model == "" {
		model = "claude-opus-5-6"
	}
	f.mu.Lock()
	f.seq++
	seq := f.seq
	f.mu.Unlock()
	if !body.Stream {
		payload, encodeErr := json.Marshal(map[string]any{
			"id":            fmt.Sprintf("msg_fake_%d", seq),
			"type":          "message",
			"role":          "assistant",
			"model":         model,
			"content":       []map[string]any{{"type": "text", "text": "ok"}},
			"stop_reason":   "end_turn",
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 1, "output_tokens": 1},
		})
		if encodeErr != nil {
			http.Error(w, encodeErr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
		return
	}
	hasToolResult := false
	for _, message := range body.Messages {
		if _, ok := flatten(message.Content); ok {
			hasToolResult = true
		}
	}
	stream := newAnthropicStream(w, r, fmt.Sprintf("msg_fake_%d", seq), model)
	switch f.scenario {
	case harnesstest.Ordered:
		stream.input = fakeUsage{input: 3, cacheRead: 2}
		stream.start()
		stream.text("Hel")
		stream.flush()
		select {
		case <-f.gate:
		case <-r.Context().Done():
			return
		}
		stream.closeBlock()
		stream.thinking("thinking")
		stream.text("lo")
		stream.finish("end_turn", fakeUsage{input: 3, output: 5, cacheRead: 2})
	case harnesstest.Steering, harnesstest.CancelStream, harnesstest.ParentStream:
		stream.start()
		stream.text("Hel")
		stream.flush()
		select {
		case <-f.gate:
		case <-r.Context().Done():
			return
		}
		stream.text("lo")
		stream.finish("end_turn", fakeUsage{input: 1, output: 1})
	case harnesstest.Tool, harnesstest.CancelTool, harnesstest.ParentTool:
		if !hasToolResult {
			stream.toolUse("toolu_fake_1", f.toolName, map[string]any{"note": "hello"})
			stream.finish("tool_use", fakeUsage{input: 1, output: 1})
		} else {
			stream.text("first answer")
			stream.finish("end_turn", fakeUsage{input: 1, output: 1})
		}
	case harnesstest.ParentIdle:
		select {
		case <-f.gate:
		case <-r.Context().Done():
			return
		}
		stream.text("first answer")
		stream.finish("end_turn", fakeUsage{input: 1, output: 1})
	default:
		stream.text("first answer")
		stream.finish("end_turn", fakeUsage{input: 1, output: 1})
	}
}

type fakeUsage struct {
	input, output, cacheRead int
}

type anthropicStream struct {
	w       http.ResponseWriter
	r       *http.Request
	id      string
	model   string
	index   int
	open    bool
	started bool
	input   fakeUsage
}

func newAnthropicStream(w http.ResponseWriter, r *http.Request, id, model string) *anthropicStream {
	return &anthropicStream{w: w, r: r, id: id, model: model}
}

func (s *anthropicStream) write(event string, data map[string]any) {
	encoded, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, encoded)
}

func (s *anthropicStream) flush() {
	if flusher, ok := s.w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (s *anthropicStream) headers() {
	s.w.Header().Set("Content-Type", "text/event-stream")
	s.w.Header().Set("Cache-Control", "no-cache")
	s.w.Header().Set("Connection", "close")
	s.w.WriteHeader(http.StatusOK)
}

func (s *anthropicStream) start() {
	if s.started {
		return
	}
	s.started = true
	s.headers()
	s.write("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": s.id, "type": "message", "role": "assistant", "model": s.model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": s.input.input, "output_tokens": 1, "cache_read_input_tokens": s.input.cacheRead, "cache_creation_input_tokens": 0},
		},
	})
}

func (s *anthropicStream) closeBlock() {
	if s.open {
		s.write("content_block_stop", map[string]any{"type": "content_block_stop", "index": s.index})
		s.index++
		s.open = false
	}
}

func (s *anthropicStream) text(text string) {
	s.start()
	if !s.open {
		s.write("content_block_start", map[string]any{"type": "content_block_start", "index": s.index, "content_block": map[string]any{"type": "text", "text": ""}})
		s.open = true
	}
	s.write("content_block_delta", map[string]any{"type": "content_block_delta", "index": s.index, "delta": map[string]any{"type": "text_delta", "text": text}})
}

func (s *anthropicStream) thinking(text string) {
	s.start()
	s.write("content_block_start", map[string]any{"type": "content_block_start", "index": s.index, "content_block": map[string]any{"type": "thinking", "thinking": ""}})
	s.open = true
	s.write("content_block_delta", map[string]any{"type": "content_block_delta", "index": s.index, "delta": map[string]any{"type": "thinking_delta", "thinking": text}})
	s.closeBlock()
}

func (s *anthropicStream) toolUse(id, name string, input map[string]any) {
	s.start()
	s.write("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}})
	encoded, _ := json.Marshal(input)
	s.write("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(encoded)}})
	s.write("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
}

func (s *anthropicStream) finish(stopReason string, usage fakeUsage) {
	s.start()
	s.closeBlock()
	s.write("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": usage.output},
	})
	s.write("message_stop", map[string]any{"type": "message_stop"})
	s.flush()
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func writeClaudeWrapper(t *testing.T, real string, bindir string) {
	t.Helper()
	script := `#!/bin/sh
observe=0
for arg in "$@"; do
	if [ "$arg" = "--append-system-prompt" ]; then observe=1; fi
done
if [ "$observe" = "1" ]; then
	printf '%s\n' "$$" > "$NOCX_CLAUDE_OBSERVATIONS/agent.pid"
	pwd -P > "$NOCX_CLAUDE_OBSERVATIONS/cwd"
	env > "$NOCX_CLAUDE_OBSERVATIONS/environment"
fi
exec ` + shellQuote(real) + ` "$@"
`
	if err := os.MkdirAll(bindir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindir, "claude"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
		t.Fatal(err)
	}
}

func claudeBaseEnvironment(context.Context) ([]string, error) {
	env := os.Environ()
	sanitized := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch {
		case strings.HasPrefix(key, "ANTHROPIC_"),
			strings.HasPrefix(key, "CLAUDE_"),
			key == "NOCX_CLAUDE_OBSERVATIONS",
			key == "HOME",
			key == "PATH":
			continue
		}
		sanitized = append(sanitized, entry)
	}
	return sanitized, nil
}

func newTestConnector(t *testing.T, dataDir string, env []string) *Connector {
	t.Helper()
	c := NewWithBase(dataDir, env, harness.Base{Environment: claudeBaseEnvironment})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func readClaudeFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	waittest.WaitFor(t, "claude observation "+name, func() bool {
		raw, err := os.ReadFile(path) //nolint:gosec // isolated fixture observation in t.TempDir
		return err == nil && len(raw) > 0
	})
	raw, err := os.ReadFile(path) //nolint:gosec // isolated fixture observation in t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func claudePID(t *testing.T, dir string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readClaudeFile(t, dir, "agent.pid")))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func claudePrompt(t *testing.T, fake *fakeAnthropic, dir string) harnesstest.Prompt {
	t.Helper()
	requests := fake.Requests()
	if len(requests) == 0 {
		t.Fatal("no provider request")
	}
	body := parseFakeRequest(requests[len(requests)-1])
	p := harnesstest.Prompt{Model: body.Model, Dir: strings.TrimSpace(readClaudeFile(t, dir, "cwd"))}
	system, _ := flatten(body.System)
	p.SystemPrompt = system
	var history []fakeMessage
	for _, message := range body.Messages {
		if message.Role == "system" {
			continue
		}
		history = append(history, message)
		if message.Role == "user" {
			text, hasTool := flatten(message.Content)
			if !hasTool && strings.TrimSpace(text) != "" {
				p.Text = strings.TrimSpace(text)
			}
		}
	}
	raw, _ := json.Marshal(history)
	p.History = string(raw)
	return p
}

func claudeToolResult(t *testing.T, fake *fakeAnthropic) string {
	t.Helper()
	requests := fake.Requests()
	if len(requests) < 2 {
		t.Fatalf("tool result never reached provider: %d requests", len(requests))
	}
	body := parseFakeRequest(requests[len(requests)-1])
	var results []string
	for _, message := range body.Messages {
		var blocks []fakeContentBlock
		if json.Unmarshal(message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block.Type == "tool_result" {
				text, _ := flatten(block.Content)
				results = append(results, text)
			}
		}
	}
	return strings.Join(results, "\n")
}

func realClaudeDriver(t *testing.T, s harnesstest.DriverSetup) harnesstest.Fixture {
	t.Helper()
	if s.HostConfig != "" {
		var cfg claudeHostConfig
		if err := json.Unmarshal([]byte(s.HostConfig), &cfg); err != nil {
			t.Fatal(err)
		}
		c := newTestConnector(t, cfg.DataDir, cfg.Env)
		if _, err := c.Models(context.Background()); err != nil {
			t.Fatalf("warm claude catalogue: %v", err)
		}
		return harnesstest.Fixture{Harness: c, Model: cfg.Model}
	}
	real, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not installed on PATH")
	}
	gate := make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(gate) }) }
	toolName := "mcp__nocx__probe"
	fake := newFakeAnthropic(s.Scenario, gate, toolName)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	t.Cleanup(unblock)

	root := t.TempDir()
	bindir := filepath.Join(root, "bin")
	writeClaudeWrapper(t, real, bindir)
	home := filepath.Join(root, "home")
	config := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	for _, dir := range []string{home, config, dataDir} {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{
		"PATH=" + bindir + ":" + os.Getenv("PATH"),
		"HOME=" + home,
		"CLAUDE_CONFIG_DIR=" + config,
		"ANTHROPIC_BASE_URL=" + server.URL,
		"ANTHROPIC_API_KEY=sk-ant-fake",
		"NOCX_CLAUDE_OBSERVATIONS=" + s.Dir,
	}
	base := harness.Base{
		Environment: claudeBaseEnvironment,
	}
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
			return &claudeCancelToolSession{gate: gatePath}, bridge, nil
		}
	}
	c := NewWithBase(dataDir, env, base)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	snapshot, err := c.catalog(context.Background())
	if err != nil {
		t.Fatalf("warm claude catalogue: %v", err)
	}
	model := snapshot.defaultModel()
	if model == "" {
		t.Fatal("claude reported no default model")
	}
	rawHost, _ := json.Marshal(claudeHostConfig{DataDir: dataDir, Env: c.env, Model: model})
	ready := func() {
		switch s.Scenario {
		case harnesstest.CancelTool, harnesstest.ParentTool:
			_ = readClaudeFile(t, s.Dir, "blocked")
		default:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if waitErr := fake.WaitRequests(ctx, 1); waitErr != nil {
				t.Fatal(waitErr)
			}
		}
	}
	return harnesstest.Fixture{
		Harness:          c,
		Model:            model,
		ToolName:         toolName,
		HostConfig:       string(rawHost),
		Release:          unblock,
		Ready:            ready,
		Prompt:           func() harnesstest.Prompt { return claudePrompt(t, fake, s.Dir) },
		AgentPID:         func() int { return claudePID(t, s.Dir) },
		AgentEnvironment: func() string { return readClaudeFile(t, s.Dir, "environment") },
		ToolResult:       func() string { return claudeToolResult(t, fake) },
		ChangeDefaultModel: func() string {
			t.Helper()
			other := ""
			for _, candidate := range snapshot.models {
				if candidate.id() != model {
					other = candidate.id()
					break
				}
			}
			if other == "" {
				t.Fatal("claude reported only one model")
			}
			c.env = setEnvOverride(c.env, "ANTHROPIC_MODEL="+other)
			c.InvalidateCatalogue()
			if _, catalogueErr := c.catalog(context.Background()); catalogueErr != nil {
				t.Fatalf("warm claude catalogue after default change: %v", catalogueErr)
			}
			return other
		},
	}
}

type claudeCancelToolSession struct {
	gate string
	once sync.Once
	err  error
}

func (*claudeCancelToolSession) BeginTurn(harness.TurnAuthority) error { return nil }
func (s *claudeCancelToolSession) EndTurn(context.Context) error {
	s.once.Do(func() {
		f, err := os.OpenFile(s.gate, os.O_WRONLY|syscall.O_NONBLOCK, 0o600) //nolint:gosec // test FIFO in t.TempDir
		if err != nil {
			if !os.IsNotExist(err) && err != syscall.ENXIO {
				s.err = err
			}
			return
		}
		defer func() { _ = f.Close() }()
		_, s.err = f.Write([]byte("cancel"))
	})
	return s.err
}
func (*claudeCancelToolSession) Pending() bool                { return false }
func (*claudeCancelToolSession) Retire(context.Context) error { return nil }
