package claude

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

var testModels = []map[string]any{
	{"value": "default", "resolvedModel": "claude-opus-5-6", "displayName": "Opus"},
	{"value": "sonnet", "resolvedModel": "claude-sonnet-5-6", "displayName": "Sonnet"},
}

func fakeLaunchConnector(t *testing.T) (*Connector, string, string) {
	t.Helper()
	dir := t.TempDir()
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "logged_in"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFakeClaude(t, dir)
	env := []string{
		"PATH=" + dir + ":" + os.Getenv("PATH"),
		"FAKE_CLAUDE_STATE=" + state,
	}
	dataDir := t.TempDir()
	c := NewWithBase(dataDir, nil, probeBase(env))
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c, dir, state
}

func argValue(t *testing.T, argv []string, flag string) string {
	t.Helper()
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == flag {
			return argv[i+1]
		}
	}
	t.Fatalf("argv is missing %s: %+v", flag, argv)
	return ""
}

func TestConversationSessionIDIsDeterministicLowercaseUUID(t *testing.T) {
	first := conversationSessionID("pane-1")
	second := conversationSessionID("pane-1")
	other := conversationSessionID("pane-2")
	if len(first) != 36 || strings.ToLower(first) != first || strings.Count(first, "-") != 4 {
		t.Fatalf("session ID %q is not a lowercase UUID", first)
	}
	if first != second {
		t.Fatalf("session ID changed for same conversation: %q vs %q", first, second)
	}
	if first == other {
		t.Fatalf("distinct conversations collided on %q", first)
	}
}

func TestStartUsesPrivateIsolatedLaunchAndCleansUp(t *testing.T) {
	c, _, _ := fakeLaunchConnector(t)
	workDir := t.TempDir()
	spec := harness.TurnSpec{
		ConversationID: "conversation-1",
		Text:           "hello",
		Dir:            workDir,
		Model:          "sonnet",
		SystemPrompt:   "exact instructions",
		Tools: harness.ToolBridge{
			Command: []string{"/opt/bridge", "mcp"},
			Env:     []string{"NOCX_BEARER=bridge-only-secret", "EMPTY="},
		},
	}
	launch, err := c.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	cleaned := false
	t.Cleanup(func() {
		if !cleaned {
			_ = launch.Cleanup()
		}
	})
	if launch.Dir != workDir {
		t.Fatalf("launch dir = %q, want %q", launch.Dir, workDir)
	}
	sessionUUID := conversationSessionID(spec.ConversationID)
	mcpPath := argValue(t, launch.Argv, "--mcp-config")
	if !strings.HasPrefix(mcpPath, filepath.Join(c.dataDir, "claude", "configs")+string(filepath.Separator)) {
		t.Fatalf("MCP config is not private: %q", mcpPath)
	}
	info, err := os.Stat(mcpPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("MCP config mode = %v, %v", info, err)
	}
	rawConfig, err := os.ReadFile(mcpPath) //nolint:gosec // connector-owned private config
	if err != nil {
		t.Fatal(err)
	}
	var mcpDoc struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err = json.Unmarshal(rawConfig, &mcpDoc); err != nil {
		t.Fatal(err)
	}
	server, ok := mcpDoc.MCPServers[serverName]
	if !ok || len(mcpDoc.MCPServers) != 1 || server.Command != "/opt/bridge" || !slices.Equal(server.Args, []string{"mcp"}) || server.Env["NOCX_BEARER"] != "bridge-only-secret" || server.Env["EMPTY"] != "" {
		t.Fatalf("MCP config = %+v", mcpDoc)
	}
	joined := strings.Join(launch.Argv, "\x00")
	if strings.Contains(joined, "bridge-only-secret") {
		t.Fatal("bridge bearer leaked into Claude argv")
	}
	for _, entry := range launch.Env {
		if strings.Contains(entry, "bridge-only-secret") {
			t.Fatal("bridge bearer leaked into Claude environment")
		}
	}
	runnerPath := launch.Argv[0]
	if runnerPath != filepath.Join(mcpPath+".d", "run-claude.sh") {
		t.Fatalf("runner path = %q", runnerPath)
	}
	runnerInfo, err := os.Stat(runnerPath)
	if err != nil || runnerInfo.Mode().Perm() != 0o700 {
		t.Fatalf("runner mode = %v, %v", runnerInfo, err)
	}
	runnerRaw, err := os.ReadFile(runnerPath) //nolint:gosec // connector-owned private runner
	if err != nil || !strings.Contains(string(runnerRaw), "kill -s KILL -- -$$") || !strings.Contains(string(runnerRaw), "exec 3<&0") {
		t.Fatalf("runner = %q, %v", runnerRaw, err)
	}
	wantTail := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--tools", "",
		"--strict-mcp-config",
		"--mcp-config", mcpPath,
		"--setting-sources", "",
		"--allowedTools", "mcp__nocx__*",
		"--append-system-prompt", "exact instructions",
		"--model", "claude-sonnet-5-6",
		"--session-id", sessionUUID,
	}
	if !slices.Equal(launch.Argv[1:], wantTail) {
		t.Fatalf("argv = %+v\nwant  %+v", launch.Argv[1:], wantTail)
	}
	envMap := map[string]string{}
	for _, entry := range launch.Env {
		key, value, _ := strings.Cut(entry, "=")
		envMap[key] = value
	}
	if !strings.HasSuffix(envMap["NOCX_CLAUDE_BIN"], "/claude") {
		t.Fatalf("NOCX_CLAUDE_BIN = %q", envMap["NOCX_CLAUDE_BIN"])
	}
	if envMap["DISABLE_AUTOUPDATER"] != "1" || envMap["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" {
		t.Fatalf("launch env = %+v", envMap)
	}
	if envMap["CLAUDE_CONFIG_DIR"] != filepath.Join(c.dataDir, "claude", "config") {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q", envMap["CLAUDE_CONFIG_DIR"])
	}
	if err := launch.Cleanup(); err != nil {
		t.Fatal(err)
	}
	cleaned = true
	if _, err := os.Stat(mcpPath); !os.IsNotExist(err) {
		t.Fatalf("MCP config survived cleanup: %v", err)
	}
	if _, err := os.Stat(mcpPath + ".d"); !os.IsNotExist(err) {
		t.Fatalf("private launch dir survived cleanup: %v", err)
	}
}

func TestStartWithoutToolsWritesEmptyMCPServers(t *testing.T) {
	c, _, _ := fakeLaunchConnector(t)
	launch, err := c.Start(t.Context(), harness.TurnSpec{
		ConversationID: "no-tools",
		Dir:            t.TempDir(),
		Model:          "claude-opus-5-6",
		SystemPrompt:   "system",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = launch.Cleanup() })
	mcpPath := argValue(t, launch.Argv, "--mcp-config")
	raw, err := os.ReadFile(mcpPath) //nolint:gosec // connector-owned private config
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"mcpServers":{}}` {
		t.Fatalf("empty MCP config = %q", raw)
	}
	if got := argValue(t, launch.Argv, "--model"); got != "claude-opus-5-6" {
		t.Fatalf("model = %q", got)
	}
}

func TestSweepOrphanConfigsRemovesOnlyDeadOwners(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "claude", "configs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dead := exec.Command("true")
	if err := dead.Start(); err != nil {
		t.Fatal(err)
	}
	deadPID := dead.Process.Pid
	if err := dead.Wait(); err != nil {
		t.Fatal(err)
	}
	deadConfig := filepath.Join(dir, "session-"+strconv.Itoa(deadPID)+"-orphan.json")
	deadDir := deadConfig + ".d"
	liveConfig := filepath.Join(dir, "session-"+strconv.Itoa(os.Getpid())+"-live.json")
	liveDir := liveConfig + ".d"
	other := filepath.Join(dir, "unrelated.json")
	for _, path := range []string{deadDir, liveDir} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "run-claude.sh"), []byte("orphan"), 0o700); err != nil { //nolint:gosec // executable fixture requires owner execute
			t.Fatal(err)
		}
	}
	for _, path := range []string{deadConfig, liveConfig, other} {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sweepOrphanConfigs(context.Background(), dataDir)
	for _, path := range []string{deadConfig, deadDir} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("dead orphan %s survived sweep: %v", path, err)
		}
	}
	for _, path := range []string{liveConfig, liveDir, other} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("live artifact %s was swept: %v", path, err)
		}
	}
}

func TestResumeCheckpointsNativeTranscriptPrefixAndResumesByUUID(t *testing.T) {
	c, _, _ := fakeLaunchConnector(t)
	workDir := t.TempDir()
	spec := harness.TurnSpec{
		ConversationID: "record-conversation",
		Dir:            workDir,
		Model:          "claude-opus-5-6",
		SystemPrompt:   "system",
	}
	configDir := filepath.Join(c.dataDir, "claude", "config")
	sessionUUID := conversationSessionID(spec.ConversationID)
	transcriptDir := filepath.Join(configDir, "projects", "-tmp-project")
	if err := os.MkdirAll(transcriptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(transcriptDir, sessionUUID+".jsonl")
	header := "{\"type\":\"api-request-route\",\"route\":\"firstParty\"}\n"
	if err := os.WriteFile(transcript, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}

	checkModelsPayload := map[string]any{"models": modelsPayload()}
	firstLaunch, err := c.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	// Start removes a harmless transcript with no conversation entries before launch.
	if _, statErr := os.Stat(transcript); !os.IsNotExist(statErr) {
		t.Fatalf("harmless unrecorded transcript survived Start: %v", statErr)
	}
	cd, ok := c.NewCodec(harness.SessionInfo{ConversationID: spec.ConversationID}, firstLaunch).(*codec)
	if !ok {
		t.Fatal("NewCodec did not return the Claude codec")
	}
	plan := cd.BeginTurn(spec)
	if err = plan[0].Check(checkModelsPayload); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(transcript, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	appendLine(t, transcript, `{"type":"queue-operation","operation":"enqueue"}`)
	appendLine(t, transcript, `{"type":"user","message":{"role":"user","content":"hello"},"uuid":"u1"}`)
	appendLine(t, transcript, `{"type":"assistant","message":{"id":"m1","role":"assistant","model":"claude-opus-5-6","content":[{"type":"text","text":"hi"}]}}`)
	decoded, err := cd.Decode([]byte(`{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","result":"hi","usage":{"input_tokens":1,"output_tokens":2},"modelUsage":{"claude-opus-5-6":{"inputTokens":1,"outputTokens":2}}}`))
	if err != nil || len(decoded.Events) == 0 || decoded.Events[len(decoded.Events)-1].Kind != harness.EventEnd {
		t.Fatalf("result decode = %+v, %v", decoded, err)
	}
	info, err := os.Stat(transcript)
	if err != nil {
		t.Fatal(err)
	}
	if got := cd.tracker.ReadBytes(); got != info.Size() {
		t.Fatalf("checkpoint read %d bytes, want file size %d", got, info.Size())
	}
	if got := cd.tracker.Writes(); got != 1 {
		t.Fatalf("marker writes = %d, want 1", got)
	}
	markerPath := filepath.Join(c.dataDir, "claude", "resume", markerKey(spec.ConversationID)+".json")
	markerRaw, err := os.ReadFile(markerPath) //nolint:gosec // connector-owned resume marker
	if err != nil {
		t.Fatal(err)
	}
	var marker harness.ResumeMarker
	if err = json.Unmarshal(markerRaw, &marker); err != nil {
		t.Fatal(err)
	}
	if marker.SessionFile != transcript || marker.Bytes != info.Size() || marker.SHA256 == "" {
		t.Fatalf("marker = %+v (size %d)", marker, info.Size())
	}
	if err = firstLaunch.Cleanup(); err != nil {
		t.Fatal(err)
	}

	secondLaunch, err := c.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = secondLaunch.Cleanup() })
	if got := argValue(t, secondLaunch.Argv, "--resume"); got != sessionUUID {
		t.Fatalf("--resume = %q, want %q", got, sessionUUID)
	}
	if slices.Contains(secondLaunch.Argv, "--session-id") {
		t.Fatalf("resumed launch passed --session-id: %+v", secondLaunch.Argv)
	}
	codec2, ok := c.NewCodec(harness.SessionInfo{ConversationID: spec.ConversationID}, secondLaunch).(*codec)
	if !ok {
		t.Fatal("NewCodec did not return the Claude codec after resume")
	}
	if !codec2.reusedResume {
		t.Fatal("restart did not reuse pre-spawn validated resume prefix")
	}
	plan = codec2.BeginTurn(spec)
	if err = plan[0].Check(checkModelsPayload); err != nil {
		t.Fatal(err)
	}
	extra := "{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"followup\"},\"uuid\":\"u2\"}\n"
	appendLine(t, transcript, strings.TrimSuffix(extra, "\n"))
	if _, err = codec2.Decode([]byte(`{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","result":"second","usage":{"input_tokens":2,"output_tokens":3}}`)); err != nil {
		t.Fatal(err)
	}
	if got := codec2.tracker.ReadBytes(); got != int64(len(extra)) {
		t.Fatalf("post-restart checkpoint read %d bytes, want appended %d", got, len(extra))
	}
	if got := codec2.tracker.Writes(); got != 1 {
		t.Fatalf("post-restart writes = %d, want 1", got)
	}

	// A truncated transcript is detected before the next launch.
	if err = os.WriteFile(transcript, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Start(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "conversation session was lost") {
		t.Fatalf("truncated transcript Start error = %v", err)
	}
	// A missing transcript with a persisted marker is also lost.
	if err = os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Start(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "conversation session was lost") {
		t.Fatalf("missing transcript Start error = %v", err)
	}
	// An invalid marker fails as a lost conversation instead of starting fresh.
	if err = os.WriteFile(markerPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Start(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "invalid resume record") {
		t.Fatalf("invalid marker Start error = %v", err)
	}
}

func TestStartRejectsUnrecordedNativeConversationHistory(t *testing.T) {
	c, _, _ := fakeLaunchConnector(t)
	spec := harness.TurnSpec{ConversationID: "orphan-history", Dir: t.TempDir(), Model: "claude-opus-5-6", SystemPrompt: "system"}
	sessionUUID := conversationSessionID(spec.ConversationID)
	transcriptDir := filepath.Join(c.dataDir, "claude", "config", "projects", "-tmp-project")
	if err := os.MkdirAll(transcriptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(transcriptDir, sessionUUID+".jsonl")
	if err := os.WriteFile(transcript, []byte("{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"old\"}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Start(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "persisted history has no resume record") {
		t.Fatalf("unrecorded history error = %v", err)
	}
}

func modelsPayload() []any {
	models := make([]any, 0, len(testModels))
	for _, model := range testModels {
		models = append(models, model)
	}
	return models
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // private test transcript
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteString(line + "\n"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
}

func markerKey(conversationID string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(conversationID)))
}
