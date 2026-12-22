package omp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

func TestIncrementalCheckpointSkipsUnchangedFramesAndRestartPrefix(t *testing.T) {
	dir := t.TempDir()
	sessionFile := filepath.Join(dir, "native.jsonl")
	header := `{"type":"session","id":"conv"}` + "\n"
	if err := os.WriteFile(sessionFile, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	writeReady := func(launch harness.Launch, prefix string) {
		t.Helper()
		readyFile := filepath.Join(filepath.Dir(launch.PromptPath), "shim-ready.json")
		raw := fmt.Sprintf(`{"serverPrefix":%q,"tools":[%q]}`, prefix, prefix+"probe")
		if err := os.WriteFile(readyFile, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := newTestConnector(t, dir, []string{"PATH=" + t.TempDir()})
	spec := harness.TurnSpec{ConversationID: "multi-turn", Model: "nocx-test/test-model", Dir: t.TempDir(), Tools: harness.ToolBridge{Command: []string{"bridge"}}}
	launch, err := c.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = launch.Cleanup() })
	server := conversationMCPServerName(spec.ConversationID)
	prefix := "mcp__" + server + "_"
	writeReady(launch, prefix)

	cd, ok := c.NewCodec(harness.SessionInfo{ConversationID: spec.ConversationID}, launch).(*codec)
	if !ok {
		t.Fatal("expected *codec")
	}
	plan := cd.BeginTurn(spec)
	if err = plan[0].Check(map[string]any{
		"sessionFile":  sessionFile,
		"messageCount": float64(0),
		"dumpTools":    []any{map[string]any{"name": prefix + "probe"}},
	}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(sessionFile, os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // test fixture
	if err != nil {
		t.Fatal(err)
	}
	appendLine := func(line string) {
		t.Helper()
		if _, writeErr := f.WriteString(line + "\n"); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	const turns = 10
	for i := 0; i < turns; i++ {
		appendLine(fmt.Sprintf(`{"type":"message","id":"u-%d","message":{"role":"user","content":"q%d %s"}}`, i, i, strings.Repeat("x", 200)))
		appendLine(fmt.Sprintf(`{"type":"message","id":"t-%d","message":{"role":"toolResult","toolName":"%sprobe","content":"ok"}}`, i, prefix))
		appendLine(fmt.Sprintf(`{"type":"message","id":"a-%d","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"ans %d"}]}}`, i, i))
		if _, err = cd.Decode([]byte(`{"type":"turn_end"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err = cd.Decode([]byte(`{"type":"prompt_result","id":"","agentInvoked":true,"status":"completed"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err = cd.Decode([]byte(`{"type":"session_settled"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sessionFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := cd.tracker.ReadBytes(); got != info.Size() {
		t.Fatalf("incremental checkpoint read %d bytes, want exact file size %d (O(N) without re-reads)", got, info.Size())
	}
	if got := cd.tracker.Writes(); got != turns {
		t.Fatalf("incremental checkpoint wrote %d times across %d turns, want %d (no duplicate write on prompt_result/session_settled)", got, turns, turns)
	}

	// Simulate restart: Start validates the recorded prefix once before
	// spawn, the codec reuses that validation, and checkpointing reads only
	// bytes appended after the recorded prefix.
	launch2, err := c.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = launch2.Cleanup() })
	writeReady(launch2, prefix)
	cd2, ok := c.NewCodec(harness.SessionInfo{ConversationID: spec.ConversationID}, launch2).(*codec)
	if !ok {
		t.Fatal("expected *codec")
	}
	if !cd2.reusedResume {
		t.Fatal("restart did not reuse the pre-spawn validated resume prefix")
	}
	plan2 := cd2.BeginTurn(spec)
	if err = plan2[0].Check(map[string]any{
		"sessionFile":  sessionFile,
		"messageCount": float64(turns * 3),
		"dumpTools":    []any{map[string]any{"name": prefix + "probe"}},
	}); err != nil {
		t.Fatal(err)
	}
	extra := fmt.Sprintf(`{"type":"message","id":"after-restart","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"resumed"}]}}` + "\n")
	f2, err := os.OpenFile(sessionFile, os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // test fixture
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f2.WriteString(extra); err != nil {
		t.Fatal(err)
	}
	if err := f2.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := cd2.Decode([]byte(`{"type":"turn_end"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := cd2.Decode([]byte(`{"type":"session_settled"}`)); err != nil {
		t.Fatal(err)
	}
	// ReadBytes counts only Checkpoint reads, not the pre-spawn
	// validation pass Start performed; with that pass reused,
	// the post-restart checkpoint reads exactly the appended bytes.
	if got := cd2.tracker.ReadBytes(); got != int64(len(extra)) {
		t.Fatalf("post-restart checkpoint read %d bytes, want only appended %d bytes", got, len(extra))
	}
	if got := cd2.tracker.Writes(); got != 1 {
		t.Fatalf("post-restart checkpoint wrote %d times, want 1", got)
	}
	// Truncating the live session file must be rejected instead of re-hashing silently.
	if err := os.WriteFile(sessionFile, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cd2.Decode([]byte(`{"type":"turn_end"}`)); err == nil {
		t.Fatal("truncated live session file was accepted")
	}
}
