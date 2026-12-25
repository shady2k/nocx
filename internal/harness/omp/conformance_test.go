package omp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	fakemodel "github.com/shady2k/nocx/internal/harness/fakemodeltest"
	"github.com/shady2k/nocx/internal/harness/harnesstest"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestRealOmpConformance(t *testing.T) {
	// Stock OMP extracts roughly 157 MiB of versioned native assets on first
	// use. Pay that cost once outside the shared turn deadlines, while keeping
	// every scenario's HOME, configuration and conversations isolated.
	natives := t.TempDir()
	var warm sync.Once
	var warmErr error
	harnesstest.Run(t, func(t *testing.T, s harnesstest.DriverSetup) harnesstest.Fixture {
		return realOmpDriver(t, s, natives, func(c *Connector) error {
			warm.Do(func() { _, warmErr = c.Models(context.Background()) })
			return warmErr
		})
	})
}

type ompHostConfig struct {
	DataDir string
	Env     []string
}

// The observer is a native omp extension that only records process facts.
const ompObserver = `import { writeFileSync } from "node:fs";
import { join } from "node:path";
export default function (pi) {
  const dir = process.env.NOCX_OMP_OBSERVATIONS;
  writeFileSync(join(dir, "agent.pid"), String(process.pid));
  writeFileSync(join(dir, "environment"), JSON.stringify(process.env));
  writeFileSync(join(dir, "cwd"), process.cwd());
  pi.on("before_agent_start", (event) => {
    writeFileSync(join(dir, "native-prompt"), JSON.stringify(event));
  });
}
`

func ompAgentDir(env []string) string {
	for _, v := range env {
		if strings.HasPrefix(v, "PI_CODING_AGENT_DIR=") {
			return strings.TrimPrefix(v, "PI_CODING_AGENT_DIR=")
		}
	}
	return ""
}

func writeOmpJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func installOmpObserver(t *testing.T, c *Connector, dir string) {
	t.Helper()
	extensions := filepath.Join(ompAgentDir(c.env), "extensions")
	if err := os.MkdirAll(extensions, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extensions, "observe.js"), []byte(ompObserver), 0o600); err != nil {
		t.Fatal(err)
	}
	c.env = append(c.env, "NOCX_OMP_OBSERVATIONS="+dir)
	c.InvalidateCatalogue()
}

func readOmpFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	waittest.WaitFor(t, "omp observation "+name, func() bool {
		raw, err := os.ReadFile(path) //nolint:gosec // isolated fixture observation in t.TempDir
		return err == nil && len(raw) > 0
	})
	raw, err := os.ReadFile(path) //nolint:gosec // isolated fixture observation in t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func ompPID(t *testing.T, dir string) int {
	t.Helper()
	n, err := strconv.Atoi(readOmpFile(t, dir, "agent.pid"))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func ompRequestPrompt(t *testing.T, fake *fakemodel.Server, dir string) harnesstest.Prompt {
	t.Helper()
	requests := fake.Requests()
	if len(requests) == 0 {
		t.Fatal("no provider request")
	}
	r := requests[len(requests)-1]
	p := harnesstest.Prompt{Model: "nocx-test/" + r.Model, Dir: readOmpFile(t, dir, "cwd")}
	var history []json.RawMessage
	var sysParts []string
	for _, raw := range r.Messages {
		var msg struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		text := ompMessageText(msg.Content)
		if msg.Role == "system" || msg.Role == "developer" {
			sysParts = append(sysParts, text)
		} else {
			history = append(history, raw)
			if msg.Role == "user" {
				p.Text = stripSystemReminder(text)
			}
		}
	}
	p.SystemPrompt = strings.Join(sysParts, "\n")
	if len(history) > 0 {
		history = history[:len(history)-1]
	}
	raw, _ := json.Marshal(history)
	p.History = string(raw)
	return p
}

func realOmpDriver(t *testing.T, s harnesstest.DriverSetup, natives string, warm func(*Connector) error) harnesstest.Fixture {
	t.Helper()
	if s.HostConfig != "" {
		var cfg ompHostConfig
		if err := json.Unmarshal([]byte(s.HostConfig), &cfg); err != nil {
			t.Fatal(err)
		}
		return harnesstest.Fixture{Harness: newTestConnector(t, cfg.DataDir, cfg.Env), Model: "nocx-test/test-model"}
	}
	gate := make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(gate) }) }
	t.Cleanup(unblock)
	wireToolName := "mcp__" + conversationMCPServerName("conversation-1") + "_probe"
	end := fakemodel.Response{Text: []string{"first answer"}}
	var script []fakemodel.Response
	switch s.Scenario {
	case harnesstest.Ordered:
		script = []fakemodel.Response{{Deltas: []fakemodel.Delta{{Text: "Hel"}, {Thinking: "thinking", Block: gate}, {Text: "lo"}}, Usage: &fakemodel.Usage{InputTokens: 3, OutputTokens: 5, CacheReadTokens: 2}}}
	case harnesstest.Steering, harnesstest.CancelStream:
		script = []fakemodel.Response{{Deltas: []fakemodel.Delta{{Text: "Hel"}, {Text: "lo", Block: gate}}}}
	case harnesstest.ParentStream:
		script = []fakemodel.Response{{Deltas: []fakemodel.Delta{{Text: "Hel"}}, ToolCalls: []fakemodel.ToolCall{{ID: "probe-1", Name: wireToolName, Arguments: `{"note":"hello"}`}}}}
	case harnesstest.Tool, harnesstest.CancelTool, harnesstest.ParentTool:
		script = []fakemodel.Response{{ToolCalls: []fakemodel.ToolCall{{ID: "probe-1", Name: wireToolName, Arguments: `{"note":"hello"}`}}}, end}
	case harnesstest.ParentIdle:
		script = []fakemodel.Response{{Block: gate}}
	case harnesstest.Failure:
		script = []fakemodel.Response{{StatusCode: 400, Error: "the provider is down"}}
	default:
		script = []fakemodel.Response{end, end, end}
	}
	fake := fakemodel.New(script...)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	c := configuredOmpAtURL(t, server.URL, "PI_NATIVES_DIR="+natives)
	if err := warm(c); err != nil {
		t.Fatalf("warm omp native cache: %v", err)
	}
	if s.Scenario == harnesstest.CancelTool {
		gatePath := filepath.Join(s.Dir, "cancel-tool")
		if err := syscall.Mkfifo(gatePath, 0o600); err != nil {
			t.Fatal(err)
		}
		base := harness.Base{Tools: func(context.Context, harness.SessionInfo) (harness.ToolSession, harness.ToolBridge, error) {
			bridge := harness.ToolBridge{Command: []string{s.ToolServerPath}, Env: []string{
				"MCP_BLOCK=1", "MCP_BLOCKEDFILE=" + filepath.Join(s.Dir, "blocked"), "MCP_CANCEL_GATE=" + gatePath,
				"MCP_PIDFILE=" + filepath.Join(s.Dir, "server.pid"), "NOCX_TEST_SECRET=bridge-only-secret",
			}}
			return &ompCancelToolSession{gate: gatePath}, bridge, nil
		}}
		c = NewWithBase(c.dataDir, c.env, base)
		t.Cleanup(func() { _ = c.Close(context.Background()) })
	}
	installOmpObserver(t, c, s.Dir)
	raw, _ := json.Marshal(ompHostConfig{c.dataDir, c.env})
	ready := func() {
		switch s.Scenario {
		case harnesstest.CancelTool, harnesstest.ParentTool:
			_ = readOmpFile(t, s.Dir, "blocked")
		default:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := fake.WaitRequests(ctx, 1); err != nil {
				t.Fatal(err)
			}
		}
	}
	return harnesstest.Fixture{
		Harness:              c,
		Model:                "nocx-test/test-model",
		ToolName:             "mcp__nocx__probe",
		WorkingDirectoryRoot: filepath.Join(c.dataDir, "omp", "workspaces"),
		HostConfig:           string(raw),
		Release:              unblock,
		Ready:                ready,
		Prompt:               func() harnesstest.Prompt { return ompRequestPrompt(t, fake, s.Dir) },
		AgentPID:             func() int { return ompPID(t, s.Dir) },
		AgentEnvironment:     func() string { return readOmpFile(t, s.Dir, "environment") },
		ToolResult: func() string {
			reqs := fake.Requests()
			if len(reqs) < 2 {
				t.Fatal("tool result never reached provider")
			}
			var content []string
			for _, raw := range reqs[len(reqs)-1].Messages {
				var msg struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				}
				_ = json.Unmarshal(raw, &msg)
				if msg.Role == "tool" {
					content = append(content, msg.Content)
				}
			}
			return strings.Join(content, "\n")
		},
		ChangeDefaultModel: func() string {
			t.Helper()
			path := filepath.Join(ompAgentDir(c.env), "models.yml")
			raw, err := os.ReadFile(path) //nolint:gosec // isolated omp models fixture in t.TempDir
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				Providers map[string]map[string]json.RawMessage `json:"providers"`
			}
			if err = json.Unmarshal(raw, &config); err != nil {
				t.Fatal(err)
			}
			provider := config.Providers["nocx-test"]
			var models []map[string]any
			if err = json.Unmarshal(provider["models"], &models); err != nil {
				t.Fatal(err)
			}
			second := map[string]any{}
			for k, v := range models[0] {
				second[k] = v
			}
			second["id"] = "changed-model"
			encoded, err := json.Marshal(append(models, second))
			if err != nil {
				t.Fatal(err)
			}
			provider["models"] = encoded
			writeOmpJSON(t, path, config)
			if err := os.WriteFile(filepath.Join(ompAgentDir(c.env), "config.yml"), []byte("modelRoles:\n  default: nocx-test/changed-model\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return "nocx-test/changed-model"
		},
	}
}

type ompCancelToolSession struct {
	gate string
	once sync.Once
	err  error
}

func (*ompCancelToolSession) BeginTurn(harness.TurnAuthority) error { return nil }
func (s *ompCancelToolSession) EndTurn(context.Context) error {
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
func (*ompCancelToolSession) Pending() bool                { return false }
func (*ompCancelToolSession) Retire(context.Context) error { return nil }

func stripSystemReminder(text string) string {
	for strings.HasPrefix(text, "<system-reminder>") {
		end := strings.Index(text, "</system-reminder>")
		if end < 0 {
			break
		}
		text = text[end+len("</system-reminder>"):]
	}
	return text
}

func ompMessageText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	for _, part := range parts {
		text += part.Text
	}
	return text
}

func TestRealOmpMissingSessionIsReportedLost(t *testing.T) { testRealOmpSessionLost(t, false) }
func TestRealOmpCorruptSessionIsReportedLost(t *testing.T) { testRealOmpSessionLost(t, true) }

func testRealOmpSessionLost(t *testing.T, corrupt bool) {
	t.Helper()
	c, fake := configuredOmp(t, fakemodel.Response{Text: []string{"remembered answer"}}, fakemodel.Response{Text: []string{"must not answer without history"}})
	defer func() { _ = c.Close(context.Background()) }()
	spec := harness.TurnSpec{ConversationID: "lost-conversation", Dir: t.TempDir(), Model: "nocx-test/test-model", Text: "remember this question"}
	turn, err := c.Run(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if _, err = turn.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = c.CloseConversation(context.Background(), spec.ConversationID); err != nil {
		t.Fatal(err)
	}
	sessions := filepath.Join(c.dataDir, "omp", "sessions")
	var removed int
	if err = filepath.WalkDir(sessions, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		removed++
		if corrupt {
			return os.WriteFile(path, []byte("not an omp session\n"), 0o600)
		}
		return os.Remove(path)
	}); err != nil {
		t.Fatal(err)
	}
	if removed == 0 {
		t.Fatal("no native session files to remove")
	}
	spec.Text = "continue the remembered question"
	turn, err = c.Run(context.Background(), spec)
	if err == nil {
		var events []harness.Event
		for ev := range turn.Events() {
			events = append(events, ev)
		}
		_, err = turn.Wait(context.Background())
		if err == nil {
			t.Fatalf("silently answered a lost session: %+v", events)
		}
		if len(events) != 1 || events[0].Kind != harness.EventFailure {
			t.Fatalf("lost session must fail without deltas: %+v", events)
		}
	}
	if !strings.Contains(strings.ToLower(err.Error()), "lost") {
		t.Fatalf("session loss must be explicit: %v", err)
	}
	if requests := fake.Requests(); len(requests) != 1 {
		t.Fatalf("lost session reached provider: %d requests", len(requests))
	}
}
