package omp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

var lowercaseUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func TestConversationSessionIDIsDeterministicLowercaseUUID(t *testing.T) {
	first := conversationSessionID("pane-1")
	second := conversationSessionID("pane-1")
	other := conversationSessionID("pane-2")
	if !lowercaseUUID.MatchString(first) {
		t.Fatalf("session UUID %q is not a lowercase UUID", first)
	}
	if first != second {
		t.Fatalf("session UUID changed for same conversation: %q vs %q", first, second)
	}
	if first == other {
		t.Fatalf("distinct conversations collided on %q", first)
	}
}

func TestConversationMCPServerNameIsDeterministicAndUnique(t *testing.T) {
	first := conversationMCPServerName("pane-1")
	second := conversationMCPServerName("pane-1")
	other := conversationMCPServerName("pane-2")
	if first == "nocx" || !strings.HasPrefix(first, "nocx_") {
		t.Fatalf("server name %q must be unique and prefixed nocx_", first)
	}
	if first != second {
		t.Fatalf("server name changed on restart: %q vs %q", first, second)
	}
	if first == other {
		t.Fatalf("distinct conversations collided on server name %q", first)
	}
}

func TestSessionLaunchIsPrivateAndUsesShimPackage(t *testing.T) {
	c := newTestConnector(t, t.TempDir(), []string{"PI_OFFLINE=1"})
	spec := harness.TurnSpec{
		ConversationID: "conversation",
		SystemPrompt:   "exact instructions",
		Dir:            t.TempDir(),
		Tools:          harness.ToolBridge{Command: []string{"bridge", "mcp"}, Env: []string{"BEARER=private"}},
	}
	first, err := c.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Cleanup() })
	spec.Dir = t.TempDir()
	second, err := c.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if first.Dir != second.Dir || first.Dir == spec.Dir {
		t.Fatalf("unstable private cwd: %q %q pane %q", first.Dir, second.Dir, spec.Dir)
	}
	entries, err := os.ReadDir(first.Dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("workspace has unexpected files: %v %v", entries, err)
	}
	wantServer := conversationMCPServerName(spec.ConversationID)
	wantUUID := conversationSessionID(spec.ConversationID)
	var configs []string
	var shimDir string
	for _, launch := range []harness.Launch{first, second} {
		var config string
		var gotAutoQA, gotStartup, gotDaemonDir string
		for _, entry := range launch.Env {
			if strings.HasPrefix(entry, "BEARER=") {
				t.Fatal("bridge bearer entered agent environment")
			}
			if v, ok := strings.CutPrefix(entry, "NOCX_OMP_SESSION_FILE="); ok {
				config = v
			}
			if v, ok := strings.CutPrefix(entry, "PI_AUTO_QA="); ok {
				gotAutoQA = v
			}
			if v, ok := strings.CutPrefix(entry, "OMP_MCP_STARTUP_TIMEOUT_MS="); ok {
				gotStartup = v
			}
			if v, ok := strings.CutPrefix(entry, "OMP_DAEMON_DIR="); ok {
				gotDaemonDir = v
			}
		}
		if gotAutoQA != "0" || gotStartup != "0" || gotDaemonDir != filepath.Join(filepath.Dir(launch.PromptPath), "daemon") {
			t.Fatalf("launch env missing PI_AUTO_QA=0, OMP_MCP_STARTUP_TIMEOUT_MS=0, or private OMP_DAEMON_DIR: %+v", launch.Env)
		}
		configs = append(configs, config)
		raw, readErr := os.ReadFile(config) //nolint:gosec // generated private fixture path
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.Contains(string(raw), "private") {
			t.Fatal("bridge bearer entered shim session config")
		}
		info, statErr := os.Stat(config)
		if statErr != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("config permissions: %v %v", info, statErr)
		}
		var cfgData struct {
			ServerPrefix string `json:"serverPrefix"`
			PromptFile   string `json:"promptFile"`
		}
		if err = json.Unmarshal(raw, &cfgData); err != nil {
			t.Fatal(err)
		}
		if cfgData.ServerPrefix != "mcp__"+wantServer+"_" || cfgData.PromptFile != launch.PromptPath {
			t.Fatalf("config: %+v", cfgData)
		}
		if slices.Contains(launch.Argv, "--no-extensions") {
			t.Fatalf("launch must not pass --no-extensions: %+v", launch.Argv)
		}
		joined := strings.Join(launch.Argv, " ")
		if !strings.Contains(joined, "--session-dir "+filepath.Join(c.dataDir, "omp", "sessions")) ||
			!strings.Contains(joined, "--session-id "+wantUUID) ||
			!strings.Contains(joined, "--config "+filepath.Join(filepath.Dir(launch.PromptPath), "config.yml")) ||
			!strings.Contains(joined, "--only-mcp "+wantServer) ||
			!slices.Contains(launch.Argv, "") {
			t.Fatalf("launch argv unexpected: %+v", launch.Argv)
		}
		overlayRaw, readErr := os.ReadFile(filepath.Join(filepath.Dir(launch.PromptPath), "config.yml")) //nolint:gosec // generated private fixture path
		if readErr != nil || string(overlayRaw) != "mcp:\n  shared: false\n" {
			t.Fatalf("config overlay = %q, %v", overlayRaw, readErr)
		}
		shimDir = filepath.Join(filepath.Dir(launch.PromptPath), "shim")
		if !strings.Contains(joined, "-e "+shimDir) {
			t.Fatalf("launch missing shim dir %q: %+v", shimDir, launch.Argv)
		}
		if _, mjsErr := os.Stat(filepath.Join(shimDir, "index.mjs")); !errors.Is(mjsErr, os.ErrNotExist) {
			t.Fatalf("shim must not use index.mjs: %v", mjsErr)
		}
		indexInfo, statErr := os.Stat(filepath.Join(shimDir, "index.js"))
		if statErr != nil || indexInfo.Mode().Perm() != 0o600 {
			t.Fatalf("shim index.js missing or bad mode: %v %v", indexInfo, statErr)
		}
		mcpRaw, readErr := os.ReadFile(filepath.Join(shimDir, ".mcp.json")) //nolint:gosec // generated private fixture path
		if readErr != nil {
			t.Fatal(readErr)
		}
		var mcpDoc struct {
			MCPServers map[string]struct {
				Command string            `json:"command"`
				Args    []string          `json:"args"`
				Env     map[string]string `json:"env"`
			} `json:"mcpServers"`
		}
		if err = json.Unmarshal(mcpRaw, &mcpDoc); err != nil {
			t.Fatal(err)
		}
		if len(mcpDoc.MCPServers) != 1 {
			t.Fatalf(".mcp.json servers = %+v", mcpDoc.MCPServers)
		}
		srv, ok := mcpDoc.MCPServers[wantServer]
		if !ok || srv.Command != "bridge" || !slices.Equal(srv.Args, []string{"mcp"}) || srv.Env["BEARER"] != "private" {
			t.Fatalf(".mcp.json server = %+v (ok=%v)", srv, ok)
		}
	}
	if configs[0] == configs[1] {
		t.Fatal("incarnations share a config file")
	}
	if err := second.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(configs[1]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup left config behind: %v", err)
	}
	if _, err := os.Stat(shimDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup left shim dir behind: %v", err)
	}
}

func TestCodecCancelSteerAndToolBoundaryChecks(t *testing.T) {
	c := newTestConnector(t, t.TempDir(), []string{"PI_OFFLINE=1"})
	spec := harness.TurnSpec{
		ConversationID: "codec-check",
		Dir:            t.TempDir(),
		Tools:          harness.ToolBridge{Command: []string{"bridge"}},
	}
	launch, err := c.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = launch.Cleanup() })
	cd := c.NewCodec(harness.SessionInfo{ConversationID: spec.ConversationID}, launch)
	if _, ok := cd.(harness.SteerRecovery); ok {
		t.Fatal("omp codec must not implement SteerRecovery without a queue command")
	}
	if _, ok := cd.SteerCommand("hello"); ok {
		t.Fatal("omp codec must refuse SteerCommand under QueuesNextQuestion")
	}
	cancel := cd.CancelSequence()
	if len(cancel) != 1 || cancel[0].Name != "abort" {
		t.Fatalf("CancelSequence = %+v, want [abort]", cancel)
	}
	plan := cd.BeginTurn(spec)
	if len(plan) == 0 || !plan[0].Barrier || plan[0].Command.Name != "get_state" {
		t.Fatalf("BeginTurn plan = %+v", plan)
	}
	server := conversationMCPServerName(spec.ConversationID)
	allowed := map[string]any{"dumpTools": []any{map[string]any{"name": "mcp__" + server + "_probe"}}}
	if err := plan[0].Check(allowed); err != nil {
		t.Fatalf("allowed dumpTools rejected: %v", err)
	}
	leaked := map[string]any{"dumpTools": []any{map[string]any{"name": "mcp__" + server + "_probe"}, map[string]any{"name": "probe_custom"}}}
	if err := plan[0].Check(leaked); err == nil {
		t.Fatal("ambient tool in dumpTools was not rejected")
	}
	empty := map[string]any{"dumpTools": []any{}}
	if err := plan[0].Check(empty); err == nil {
		t.Fatal("empty dumpTools with configured MCP bridge was not rejected")
	}
}

func TestOrphanConfigSweepRemovesDeadOwnerOnly(t *testing.T) {
	dataDir := t.TempDir()
	configs := filepath.Join(dataDir, "omp", "configs")
	if err := os.MkdirAll(configs, 0o700); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(configs, "session-999999999-dead.json")
	live := filepath.Join(configs, fmt.Sprintf("session-%d-live.json", os.Getpid()))
	for _, path := range []string{dead, live} {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(path+".d", 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sweepOrphanConfigs(context.Background(), dataDir)
	if _, err := os.Stat(dead); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dead owner config survived sweep: %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("live owner config removed by sweep: %v", err)
	}
}
