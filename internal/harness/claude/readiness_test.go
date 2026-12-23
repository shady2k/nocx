package claude

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

const fakeClaudeModels = `[{"value":"default","resolvedModel":"claude-opus-5-6","displayName":"Opus"},{"value":"sonnet","resolvedModel":"claude-sonnet-5-6","displayName":"Sonnet"}]`

func writeFakeClaude(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_CLAUDE_STATE/invocations"
case "$1" in
--version)
	printf 'version\n' >> "$FAKE_CLAUDE_STATE/log"
	printf '2.1.356 (Claude Code)\n'
	exit 0
	;;
auth)
	printf 'auth\n' >> "$FAKE_CLAUDE_STATE/log"
	if [ -f "$FAKE_CLAUDE_STATE/logged_in" ]; then
		printf '{"loggedIn":true,"authMethod":"api_key"}\n'
		exit 0
	fi
	printf '{"loggedIn":false,"authMethod":"none"}\n'
	exit 1
	;;
esac
printf 'catalogue\n' >> "$FAKE_CLAUDE_STATE/log"
models='` + fakeClaudeModels + `'
while IFS= read -r line; do
	request_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
	case "$line" in
	*'"subtype":"initialize"'*)
		printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"claude_code_version":"2.1.356","models":%s}}}\n' "$request_id" "$models"
		;;
	*'"subtype":"list_models"'*)
		printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"models":%s}}}\n' "$request_id" "$models"
		;;
	esac
done
exit 0
`
	path := filepath.Join(dir, "claude")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
		t.Fatal(err)
	}
	return path
}

func probeBase(env []string) harness.Base {
	return harness.Base{Environment: func(context.Context) ([]string, error) { return append([]string(nil), env...), nil }}
}

func countLogLines(t *testing.T, state, kind string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(state, "log")) //nolint:gosec // private fixture state
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == kind {
			count++
		}
	}
	return count
}

func TestReadinessAndCatalogueStatesAndCaching(t *testing.T) {
	dir := t.TempDir()
	state := t.TempDir()
	writeFakeClaude(t, dir)
	env := []string{
		"PATH=" + dir + ":" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"FAKE_CLAUDE_STATE=" + state,
	}
	c := NewWithBase(t.TempDir(), nil, probeBase(env))
	t.Cleanup(func() { _ = c.Close(context.Background()) })

	ready := c.Readiness(t.Context())
	if ready.State != harness.NotConfigured || !strings.Contains(ready.Message, "Sign in") {
		t.Fatalf("no-key readiness = %+v", ready)
	}
	if got := countLogLines(t, state, "version"); got != 1 {
		t.Fatalf("version launches = %d, want 1", got)
	}
	if got := countLogLines(t, state, "auth"); got != 1 {
		t.Fatalf("auth launches = %d, want 1", got)
	}
	if got := countLogLines(t, state, "catalogue"); got != 1 {
		t.Fatalf("catalogue launches = %d, want 1", got)
	}

	if err := os.WriteFile(filepath.Join(state, "logged_in"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	ready = c.Readiness(t.Context())
	if ready.State != harness.Ready {
		t.Fatalf("fake-key readiness = %+v", ready)
	}
	models, err := c.Models(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "claude-opus-5-6" || models[0].Name != "Opus" || models[1].ID != "claude-sonnet-5-6" || models[1].Name != "Sonnet" {
		t.Fatalf("models = %+v", models)
	}
	models[0].ID = "caller mutation"
	again, err := c.Models(t.Context())
	if err != nil || again[0].ID != "claude-opus-5-6" {
		t.Fatalf("catalogue cache mutated: %+v, %v", again, err)
	}
	snapshot := c.Snapshot(t.Context())
	if snapshot.Readiness.State != harness.Ready || len(snapshot.Models) != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if got := countLogLines(t, state, "catalogue"); got != 2 {
		t.Fatalf("catalogue launches after login = %d, want 2", got)
	}
	if got := countLogLines(t, state, "auth"); got != 2 {
		t.Fatalf("auth launches after login = %d, want 2", got)
	}
	if got := countLogLines(t, state, "version"); got != 1 {
		t.Fatalf("version launches after login = %d, want 1", got)
	}
	ready, checkErr := c.CheckModel(t.Context(), "sonnet")
	if checkErr != nil || ready.State != harness.Ready {
		t.Fatalf("alias CheckModel = %+v, %v", ready, checkErr)
	}
	if _, checkErr = c.CheckModel(t.Context(), "missing-model"); !errors.Is(checkErr, harness.ErrModelNotOffered) {
		t.Fatalf("missing model error = %v, want ErrModelNotOffered", checkErr)
	}

	c.InvalidateCatalogue()
	if snapshot = c.Snapshot(t.Context()); snapshot.Readiness.State != harness.Ready {
		t.Fatalf("snapshot after catalogue invalidation = %+v", snapshot)
	}
	if got := countLogLines(t, state, "version"); got != 3 {
		t.Fatalf("version launches after catalogue invalidation = %d, want 3", got)
	}
	if got := countLogLines(t, state, "catalogue"); got != 4 {
		t.Fatalf("catalogue launches after catalogue invalidation = %d, want 4", got)
	}
}

func TestClaudeConfigDirPrefersExplicitOverHomeOrder(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{
			name: "explicit after home",
			env:  []string{"HOME=/home/person", "CLAUDE_CONFIG_DIR=/custom/config"},
			want: "/custom/config",
		},
		{
			name: "last non-empty explicit value",
			env:  []string{"CLAUDE_CONFIG_DIR=/first", "HOME=/home/person", "CLAUDE_CONFIG_DIR=/last"},
			want: "/last",
		},
		{
			name: "last non-empty home",
			env:  []string{"HOME=/home/first", "HOME=/home/second"},
			want: "/home/second/.claude",
		},
		{
			name: "empty explicit falls back to home",
			env:  []string{"HOME=/home/person", "CLAUDE_CONFIG_DIR="},
			want: "/home/person/.claude",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := claudeConfigDir(tc.env); got != tc.want {
				t.Fatalf("claudeConfigDir(%v) = %q, want %q", tc.env, got, tc.want)
			}
		})
	}
}

func TestReadinessMissingBinaryIsNotInstalled(t *testing.T) {
	empty := t.TempDir()
	c := NewWithBase(t.TempDir(), nil, probeBase([]string{"PATH=" + empty, "HOME=" + t.TempDir()}))
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	ready := c.Readiness(t.Context())
	if ready.State != harness.NotInstalled || !strings.Contains(ready.Message, "Install Claude Code") {
		t.Fatalf("missing binary readiness = %+v", ready)
	}
}

func TestRealClaudeReadinessUsesNoProviderRequests(t *testing.T) {
	realPath, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not installed on PATH")
	}
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "readiness must not call the provider", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	makeEnv := func(withKey bool) []string {
		base, baseErr := claudeBaseEnvironment(context.Background())
		if baseErr != nil {
			t.Fatal(baseErr)
		}
		root := t.TempDir()
		env := append(base,
			"PATH="+filepath.Dir(realPath)+":"+os.Getenv("PATH"),
			"HOME="+filepath.Join(root, "home"),
			"CLAUDE_CONFIG_DIR="+filepath.Join(root, "config"),
			"ANTHROPIC_BASE_URL="+server.URL,
			"DISABLE_AUTOUPDATER=1",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		)
		if withKey {
			env = append(env, "ANTHROPIC_API_KEY=sk-ant-fake")
		}
		for _, dir := range []string{filepath.Join(root, "home"), filepath.Join(root, "config")} {
			if mkdirErr := os.MkdirAll(dir, 0o700); mkdirErr != nil {
				t.Fatal(mkdirErr)
			}
		}
		return env
	}

	noKey := NewWithBase(t.TempDir(), nil, probeBase(makeEnv(false)))
	ready := noKey.Readiness(t.Context())
	if ready.State != harness.NotConfigured {
		t.Fatalf("no-key readiness = %+v", ready)
	}
	if err = noKey.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("no-key readiness made %d provider requests", got)
	}

	fakeKey := NewWithBase(t.TempDir(), nil, probeBase(makeEnv(true)))
	t.Cleanup(func() { _ = fakeKey.Close(context.Background()) })
	ready = fakeKey.Readiness(t.Context())
	if ready.State != harness.Ready {
		t.Fatalf("fake-key readiness = %+v", ready)
	}
	models, err := fakeKey.Models(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 5 {
		t.Fatalf("catalogue entries = %d, want five: %+v", len(models), models)
	}
	for _, model := range models {
		if model.ID == "" || model.Name == "" {
			t.Fatalf("incomplete catalogue entry: %+v", model)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("fake-key readiness/catalogue made %d provider requests", got)
	}

	missing := NewWithBase(t.TempDir(), nil, probeBase([]string{"PATH=" + t.TempDir(), "HOME=" + t.TempDir()}))
	t.Cleanup(func() { _ = missing.Close(context.Background()) })
	if ready := missing.Readiness(t.Context()); ready.State != harness.NotInstalled {
		t.Fatalf("missing binary readiness = %+v", ready)
	}
}
