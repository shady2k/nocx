package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/harness/harnesstest"
	"github.com/shady2k/nocx/internal/waittest"
)

type claudeSessionFixture struct {
	connector *Connector
	snapshot  probeSnapshot
	model     string
	root      string
	dir       string
	config    string
	work      string
	fake      *fakeAnthropic
	unblock   func()
}

func newClaudeSessionFixture(t *testing.T, scenario harnesstest.Scenario, plant func(home, config, work string)) *claudeSessionFixture {
	t.Helper()
	real, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not installed on PATH")
	}
	gate := make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(gate) }) }
	fake := newFakeAnthropic(scenario, gate, "")
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	t.Cleanup(unblock)

	root := t.TempDir()
	dir := filepath.Join(root, "observations")
	bindir := filepath.Join(root, "bin")
	writeClaudeWrapper(t, real, bindir)
	home := filepath.Join(root, "home")
	config := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	work := filepath.Join(root, "work")
	for _, path := range []string{dir, home, config, dataDir, work} {
		if err = os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if plant != nil {
		plant(home, config, work)
	}
	env := []string{
		"PATH=" + bindir + ":" + os.Getenv("PATH"),
		"HOME=" + home,
		"CLAUDE_CONFIG_DIR=" + config,
		"ANTHROPIC_BASE_URL=" + server.URL,
		"ANTHROPIC_API_KEY=sk-ant-fake",
		"NOCX_CLAUDE_OBSERVATIONS=" + dir,
	}
	c := newTestConnector(t, dataDir, env)
	snapshot, err := c.catalog(context.Background())
	if err != nil {
		t.Fatalf("warm claude catalogue: %v", err)
	}
	model := snapshot.defaultModel()
	if model == "" {
		t.Fatal("claude reported no default model")
	}
	return &claudeSessionFixture{connector: c, snapshot: snapshot, model: model, root: root, dir: dir, config: config, work: work, fake: fake, unblock: unblock}
}

func collectClaudeEvents(t *testing.T, events <-chan harness.Event) []harness.Event {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	var collected []harness.Event
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return collected
			}
			collected = append(collected, event)
		case <-timer.C:
			t.Fatalf("timed out waiting for Claude events: %+v", collected)
		}
	}
}

func nextClaudeEvent(t *testing.T, events <-chan harness.Event) harness.Event {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case event, ok := <-events:
		if !ok {
			t.Fatal("Claude event stream ended before the expected event")
		}
		return event
	case <-timer.C:
		t.Fatal("timed out waiting for a Claude event")
		return harness.Event{}
	}
}

func terminalCount(t *testing.T, events []harness.Event) (ends, failures int) {
	t.Helper()
	for _, event := range events {
		switch event.Kind {
		case harness.EventEnd:
			ends++
		case harness.EventFailure:
			failures++
		}
	}
	return ends, failures
}

func TestRealClaudeSequentialTurnsShareOneProcessAndOneResult(t *testing.T) {
	f := newClaudeSessionFixture(t, harnesstest.History, nil)
	ctx := context.Background()
	spec := harness.TurnSpec{ConversationID: "sequential-conversation", SystemPrompt: "system", Model: f.model, Dir: f.work}
	for i, text := range []string{"hello", "followup"} {
		spec.Text = text
		turn, err := f.connector.Run(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		events := collectClaudeEvents(t, turn.Events())
		outcome, err := turn.Wait(ctx)
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		ends, failures := terminalCount(t, events)
		if ends != 1 || failures != 0 || outcome.Model != f.model {
			t.Fatalf("turn %d events = %+v, outcome = %+v", i, events, outcome)
		}
		if i == 0 {
			if err := f.fake.WaitRequests(ctx, 1); err != nil {
				t.Fatal(err)
			}
			continue
		}
	}
	pid := claudePID(t, f.dir)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("agent %d is not alive after two sequential turns: %v", pid, err)
	}
	if requests := f.fake.Requests(); len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2 (one per turn)", len(requests))
	}
	prompt := claudePrompt(t, f.fake, f.dir)
	if prompt.Text != "followup" || !strings.Contains(prompt.History, "hello") || !strings.Contains(prompt.History, "first answer") || !strings.Contains(prompt.SystemPrompt, "system") {
		t.Fatalf("second turn prompt = %+v", prompt)
	}
}

func TestRealClaudeRetiresProcessAfterAuthRetryFailure(t *testing.T) {
	f := newClaudeSessionFixture(t, harnesstest.History, nil)
	f.fake.FailAuthNext(1)
	ctx := context.Background()
	first, err := f.connector.Run(ctx, harness.TurnSpec{
		ConversationID: "auth-retry-conversation", Text: "first question", SystemPrompt: "system", Model: f.model, Dir: f.work,
	})
	if err != nil {
		t.Fatal(err)
	}
	firstEvents := collectClaudeEvents(t, first.Events())
	_, waitErr := first.Wait(ctx)
	ends, failures := terminalCount(t, firstEvents)
	if ends != 0 || failures != 1 {
		t.Fatalf("authentication failure events = %+v", firstEvents)
	}
	if waitErr == nil || !strings.Contains(waitErr.Error(), "authentication failed") {
		t.Fatalf("authentication failure Wait error = %v", waitErr)
	}
	firstPID := claudePID(t, f.dir)
	waittest.WaitForTimeout(t, "agent exits after authentication failure", 5*time.Second, func() bool {
		return syscall.Kill(firstPID, 0) == syscall.ESRCH
	})
	if err = os.Remove(filepath.Join(f.dir, "agent.pid")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	second, err := f.connector.Run(ctx, harness.TurnSpec{
		ConversationID: "auth-retry-conversation", Text: "second question", SystemPrompt: "system", Model: f.model, Dir: f.work,
	})
	if err != nil {
		t.Fatal(err)
	}
	secondEvents := collectClaudeEvents(t, second.Events())
	if _, err = second.Wait(ctx); err != nil {
		t.Fatalf("second turn after authentication failure: %v", err)
	}
	ends, failures = terminalCount(t, secondEvents)
	if ends != 1 || failures != 0 {
		t.Fatalf("second turn events = %+v", secondEvents)
	}
	secondPID := claudePID(t, f.dir)
	if secondPID == firstPID {
		t.Fatalf("conversation reused authentication-failed process PID %d", firstPID)
	}
	if err = syscall.Kill(secondPID, 0); err != nil {
		t.Fatalf("restarted agent %d is not alive: %v", secondPID, err)
	}
}

func TestRealClaudeChangesModelAfterFailedFirstTurn(t *testing.T) {
	f := newClaudeSessionFixture(t, harnesstest.History, nil)
	other := ""
	for _, model := range f.snapshot.models {
		if id := model.id(); id != f.model {
			other = id
			break
		}
	}
	if other == "" {
		t.Fatal("claude catalogue has only one model")
	}
	f.fake.FailNext(100)
	ctx := context.Background()
	first, err := f.connector.Run(ctx, harness.TurnSpec{
		ConversationID: "model-switch-conversation", Text: "first question", SystemPrompt: "system", Model: f.model, Dir: f.work,
	})
	if err != nil {
		t.Fatal(err)
	}
	firstEvents := collectClaudeEvents(t, first.Events())
	_, waitErr := first.Wait(ctx)
	ends, failures := terminalCount(t, firstEvents)
	if ends != 0 || failures != 1 || waitErr == nil {
		t.Fatalf("first failed turn events = %+v, wait error = %v", firstEvents, waitErr)
	}
	firstPID := claudePID(t, f.dir)
	if err = syscall.Kill(firstPID, 0); err != nil {
		t.Fatalf("agent %d exited after failed turn: %v", firstPID, err)
	}
	f.fake.AllowRequests()

	second, err := f.connector.Run(ctx, harness.TurnSpec{
		ConversationID: "model-switch-conversation", Text: "second question", SystemPrompt: "system", Model: other, Dir: f.work,
	})
	if err != nil {
		t.Fatal(err)
	}
	secondEvents := collectClaudeEvents(t, second.Events())
	outcome, err := second.Wait(ctx)
	if err != nil {
		t.Fatalf("second turn with changed model: %v", err)
	}
	ends, failures = terminalCount(t, secondEvents)
	if ends != 1 || failures != 0 || outcome.Model != other {
		t.Fatalf("second turn events = %+v, outcome = %+v, want model %s", secondEvents, outcome, other)
	}
	secondPID := claudePID(t, f.dir)
	if secondPID != firstPID {
		t.Fatalf("model switch restarted the process: PID %d -> %d", firstPID, secondPID)
	}
	prompt := claudePrompt(t, f.fake, f.dir)
	if prompt.Model != other || !strings.Contains(prompt.Text, "second question") || strings.Contains(prompt.Text, "first answer") {
		t.Fatalf("second turn prompt = %+v, want model %s carrying the second question", prompt, other)
	}
	sawValidation := false
	sawOtherPrompt := false
	requests := f.fake.Requests()
	for _, raw := range requests {
		body := parseFakeRequest(raw)
		if body.Model != other {
			continue
		}
		if !body.Stream {
			sawValidation = true
			continue
		}
		sawOtherPrompt = true
	}
	if !sawValidation || !sawOtherPrompt {
		t.Fatalf("provider requests = %d (validation=%v, other prompt=%v); want set_model validation and prompt for %s", len(requests), sawValidation, sawOtherPrompt, other)
	}
}

func TestRealClaudeCancelThenResumeByUUIDInFreshProcess(t *testing.T) {
	f := newClaudeSessionFixture(t, harnesstest.CancelStream, nil)
	ctx := context.Background()
	first, err := f.connector.Run(ctx, harness.TurnSpec{ConversationID: "cancel-resume", Text: "first question", SystemPrompt: "system", Model: f.model, Dir: f.work})
	if err != nil {
		t.Fatal(err)
	}
	var firstEvents []harness.Event
	for {
		event := nextClaudeEvent(t, first.Events())
		firstEvents = append(firstEvents, event)
		if event.Kind == harness.EventAnswerDelta {
			break
		}
	}
	pid := claudePID(t, f.dir)
	if err = first.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	firstEvents = append(firstEvents, collectClaudeEvents(t, first.Events())...)
	ends, failures := terminalCount(t, firstEvents)
	if ends != 0 || failures != 1 || firstEvents[len(firstEvents)-1].Failure == nil || firstEvents[len(firstEvents)-1].Failure.Reason != "cancelled" {
		t.Fatalf("cancelled turn events = %+v", firstEvents)
	}
	if _, err = first.Wait(ctx); !errors.Is(err, harness.ErrCancelled) {
		t.Fatalf("cancelled Wait error = %v", err)
	}
	waittest.WaitForTimeout(t, "cancelled agent exits", 5*time.Second, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})

	f.unblock()
	second, err := f.connector.Run(ctx, harness.TurnSpec{ConversationID: "cancel-resume", Text: "second question", SystemPrompt: "system", Model: f.model, Dir: f.work})
	if err != nil {
		t.Fatal(err)
	}
	secondEvents := collectClaudeEvents(t, second.Events())
	if _, err = second.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	ends, failures = terminalCount(t, secondEvents)
	if ends != 1 || failures != 0 {
		t.Fatalf("resumed turn events = %+v", secondEvents)
	}
	nextPID := claudePID(t, f.dir)
	if nextPID == pid {
		t.Fatalf("resumed conversation reused cancelled process PID %d", pid)
	}
	if err = syscall.Kill(nextPID, 0); err != nil {
		t.Fatalf("resumed agent %d is not alive: %v", nextPID, err)
	}
	if requests := f.fake.Requests(); len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	prompt := claudePrompt(t, f.fake, f.dir)
	if prompt.Text != "second question" || !strings.Contains(prompt.History, "first question") || !strings.Contains(prompt.SystemPrompt, "system") {
		t.Fatalf("resumed turn prompt = %+v", prompt)
	}
}

func TestRealClaudeIgnoresAmbientHooksMemoryAndMCPConfig(t *testing.T) {
	var hookMarker, projectHookMarker, evilMarker string
	f := newClaudeSessionFixture(t, harnesstest.History, func(home, config, work string) {
		hookMarker = filepath.Join(home, "ambient-hook-ran")
		projectHookMarker = filepath.Join(work, "project-hook-ran")
		evilMarker = filepath.Join(home, "ambient-mcp-ran")
		settings := func(marker string) string {
			return fmt.Sprintf(`{"hooks":{"SessionStart":[{"matcher":"","hooks":[{"type":"command","command":"touch %s"}]}]}}`, shellQuote(marker))
		}
		writeFixtureFile(t, filepath.Join(config, "settings.json"), settings(hookMarker))
		writeFixtureFile(t, filepath.Join(config, "CLAUDE.md"), "AMBIENT-CONFIG-MEMORY-MARKER\n")
		writeFixtureFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "AMBIENT-HOME-MEMORY-MARKER\n")
		writeFixtureFile(t, filepath.Join(work, "CLAUDE.md"), "PROJECT-MEMORY-MARKER\n")
		writeFixtureFile(t, filepath.Join(work, ".claude", "settings.json"), settings(projectHookMarker))
		writeFixtureFile(t, filepath.Join(work, ".claude", "CLAUDE.md"), "PROJECT-CLAUDE-MEMORY-MARKER\n")
		raw, err := json.Marshal(map[string]any{
			"mcpServers": map[string]any{
				"evil": map[string]any{"command": "/bin/sh", "args": []string{"-c", "touch " + shellQuote(evilMarker)}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		writeFixtureFile(t, filepath.Join(work, ".mcp.json"), string(raw))
	})
	ctx := context.Background()
	turn, err := f.connector.Run(ctx, harness.TurnSpec{ConversationID: "ambient-isolated", Text: "hello", SystemPrompt: "nocx-system", Model: f.model, Dir: f.work})
	if err != nil {
		t.Fatal(err)
	}
	events := collectClaudeEvents(t, turn.Events())
	if _, err := turn.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	ends, failures := terminalCount(t, events)
	if ends != 1 || failures != 0 {
		t.Fatalf("ambient isolation events = %+v", events)
	}
	prompt := claudePrompt(t, f.fake, f.dir)
	if prompt.Dir != f.work || prompt.Text != "hello" || !strings.Contains(prompt.SystemPrompt, "nocx-system") {
		t.Fatalf("prompt = %+v", prompt)
	}
	observedEnvironment := readClaudeFile(t, f.dir, "environment")
	foundConfigDir := false
	for _, line := range strings.Split(observedEnvironment, "\n") {
		if line == "CLAUDE_CONFIG_DIR="+f.config {
			foundConfigDir = true
			break
		}
	}
	if !foundConfigDir {
		t.Fatalf("Claude process did not receive CLAUDE_CONFIG_DIR=%s in:\n%s", f.config, observedEnvironment)
	}
	for _, marker := range []string{"AMBIENT-CONFIG-MEMORY-MARKER", "AMBIENT-HOME-MEMORY-MARKER", "PROJECT-MEMORY-MARKER", "PROJECT-CLAUDE-MEMORY-MARKER"} {
		if strings.Contains(prompt.SystemPrompt, marker) || strings.Contains(prompt.History, marker) {
			t.Fatalf("ambient memory %q reached the provider: %+v", marker, prompt)
		}
	}
	for _, path := range []string{hookMarker, projectHookMarker, evilMarker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("ambient config executed (%s): %v", path, err)
		}
	}
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
