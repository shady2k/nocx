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
			ReadyFile    string `json:"readyFile"`
		}
		if err = json.Unmarshal(raw, &cfgData); err != nil {
			t.Fatal(err)
		}
		wantReady := filepath.Join(filepath.Dir(launch.PromptPath), "shim-ready.json")
		if cfgData.ServerPrefix != "mcp__"+wantServer+"_" || cfgData.PromptFile != launch.PromptPath || cfgData.ReadyFile != wantReady {
			t.Fatalf("config: %+v (want readyFile=%q)", cfgData, wantReady)
		}
		if slices.Contains(launch.Argv, "--no-extensions") {
			t.Fatalf("launch must not pass --no-extensions: %+v", launch.Argv)
		}
		joined := strings.Join(launch.Argv, " ")
		if !strings.Contains(joined, "--session-dir "+filepath.Join(c.dataDir, "omp", "sessions", wantUUID)) ||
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
	prefix := "mcp__" + server + "_"
	allowed := map[string]any{"dumpTools": []any{map[string]any{"name": prefix + "probe"}}}
	readyFile := filepath.Join(filepath.Dir(launch.PromptPath), "shim-ready.json")
	// Without the shim's positive readiness marker, even a clean dumpTools must fail.
	if err := plan[0].Check(allowed); err == nil {
		t.Fatal("missing shim readiness marker was accepted")
	}
	// Missing dumpTools must fail even after the shim marker is written.
	writeReady := func(srvPrefix string, tools []string) {
		t.Helper()
		raw, err := json.Marshal(struct {
			ServerPrefix string   `json:"serverPrefix"`
			Tools        []string `json:"tools"`
		}{srvPrefix, tools})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(readyFile, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeReady("mcp__other_", []string{"mcp__other_probe"})
	if err := plan[0].Check(allowed); err == nil {
		t.Fatal("mismatched shim readiness prefix was accepted")
	}
	writeReady(prefix, []string{"probe_custom"})
	if err := plan[0].Check(allowed); err == nil {
		t.Fatal("foreign tool in shim readiness marker was accepted")
	}
	writeReady(prefix, []string{})
	if err := plan[0].Check(allowed); err == nil {
		t.Fatal("empty shim readiness marker with MCP bridge was accepted")
	}
	writeReady(prefix, []string{prefix + "probe"})
	if err := plan[0].Check(map[string]any{}); err == nil {
		t.Fatal("missing dumpTools was accepted")
	}
	if err := plan[0].Check(allowed); err != nil {
		t.Fatalf("allowed dumpTools with confirmed shim rejected: %v", err)
	}
	leaked := map[string]any{"dumpTools": []any{map[string]any{"name": prefix + "probe"}, map[string]any{"name": "probe_custom"}}}
	if err := plan[0].Check(leaked); err == nil {
		t.Fatal("ambient tool in dumpTools was not rejected")
	}
	empty := map[string]any{"dumpTools": []any{}}
	if err := plan[0].Check(empty); err == nil {
		t.Fatal("empty dumpTools with configured MCP bridge was not rejected")
	}
	// Tool-less turns still require both dumpTools and shim readiness confirmation.
	noToolsSpec := harness.TurnSpec{ConversationID: spec.ConversationID, Dir: t.TempDir()}
	noToolsPlan := cd.BeginTurn(noToolsSpec)
	writeReady(prefix, []string{})
	if err := noToolsPlan[0].Check(map[string]any{}); err == nil {
		t.Fatal("tool-less turn accepted missing dumpTools")
	}
	if err := os.Remove(readyFile); err != nil {
		t.Fatal(err)
	}
	if err := noToolsPlan[0].Check(map[string]any{"dumpTools": []any{}}); err == nil {
		t.Fatal("tool-less turn accepted missing shim readiness marker")
	}
}

func TestStartRejectsUnrecordedNativeHistoryBeforeSpawn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		wantErr bool
	}{
		{
			name:    "nonempty native history without marker",
			content: `{"type":"session","id":"s"}` + "\n" + `{"type":"message","id":"m1","message":{"role":"user","content":"hi"}}` + "\n",
			wantErr: true,
		},
		{
			name:    "corrupt native session without marker",
			content: "not valid json\n",
			wantErr: true,
		},
		{
			name:    "header only native file without messages",
			content: `{"type":"session","id":"s"}` + "\n",
			wantErr: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			convID := "unrecorded-conv"
			uuid := conversationSessionID(convID)
			sessionsDir := filepath.Join(dataDir, "omp", "sessions", uuid)
			if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			native := filepath.Join(sessionsDir, "2026-12-22T00-00-00-000Z_"+uuid+".jsonl")
			if err := os.WriteFile(native, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			// Empty PATH proves rejection occurs strictly inside Start before spawning omp.
			c := newTestConnector(t, dataDir, []string{"PATH=" + t.TempDir()})
			launch, err := c.Start(context.Background(), harness.TurnSpec{ConversationID: convID, Dir: t.TempDir()})
			if tc.wantErr {
				if err == nil || !strings.Contains(strings.ToLower(err.Error()), "lost") {
					t.Fatalf("Start = %+v, err=%v; want lost error before spawn", launch, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("header-only file rejected: %v", err)
			}
			_ = launch.Cleanup()
		})
	}
}

func TestStartIgnoresOtherConversationsNativeHistory(t *testing.T) {
	dataDir := t.TempDir()
	convID := "unrelated-conv-target"
	otherID := conversationSessionID("other-conv")
	sessionsDir := filepath.Join(dataDir, "omp", "sessions", otherID)
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(sessionsDir, "2026-12-22T00-00-00-000Z_"+otherID+".jsonl")
	if err := os.WriteFile(other, []byte("not valid json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestConnector(t, dataDir, []string{"PATH=" + t.TempDir()})
	launch, err := c.Start(context.Background(), harness.TurnSpec{ConversationID: convID, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("Start read another conversation's history: %v", err)
	}
	_ = launch.Cleanup()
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
