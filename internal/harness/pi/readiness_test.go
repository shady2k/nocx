package pi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

func TestRealPiConnectorOwnsReadiness(t *testing.T) {
	c, _ := configuredPi(t)
	if got := c.Readiness(context.Background()); got.State != harness.Ready {
		t.Fatalf("configured pi readiness = %+v", got)
	}
}

func TestRealPiReadinessUsesDefaultAndChosenModel(t *testing.T) {
	c, _ := configuredPi(t)
	agentDir := ""
	for _, entry := range c.env {
		if strings.HasPrefix(entry, "PI_CODING_AGENT_DIR=") {
			agentDir = strings.TrimPrefix(entry, "PI_CODING_AGENT_DIR=")
		}
	}
	// Select a configured model's provider explicitly, not an argument-less auth probe.
	if got := c.ReadinessForModel(context.Background(), "nocx-test/test-model"); got.State != harness.Ready {
		t.Fatalf("chosen readiness = %+v", got)
	}
	settings, _ := json.Marshal(map[string]string{"defaultProvider": "nocx-test", "defaultModel": "test-model"})
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.Readiness(context.Background()); got.State != harness.Ready {
		t.Fatalf("default readiness = %+v", got)
	}
	if got := c.ReadinessForModel(context.Background(), "missing-provider/missing-model"); got.State != harness.NotConfigured {
		t.Fatalf("invalid selection = %+v", got)
	}
}

func TestReadinessWithoutLoginPathReportsAnEnvironmentFailure(t *testing.T) {
	c := newTestConnector(t.TempDir(), []string{"PATH="})
	got := c.Readiness(t.Context())
	if got.State != harness.NotConfigured || !strings.Contains(got.Message, "login shell did not provide a PATH") {
		t.Fatalf("readiness = %+v, want a PATH diagnostic", got)
	}
}

func TestReadinessAuthUsesPiSentenceAndInvalidCredentials(t *testing.T) {
	for _, tc := range []struct{ code, sentence, state, expected string }{
		{"1", "Sign in to the selected provider.", `"model":{"provider":"fixture","id":"selected"}`, "fixture/selected"},
		{"2", "broken credentials", `"model":{"provider":"fixture","id":"selected"}`, "fixture/selected"},
		{"1", "No default model.", ``, "fixture/first"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			dir := t.TempDir()
			script := `#!/bin/sh
if [ "$1" = "auth" ]; then
 printf '%s' "$4" > "$MODEL_LOG"
 printf '%s\n' '` + tc.sentence + `'
 exit ` + tc.code + `
fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"first"},{"provider":"fixture","id":"selected"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{` + tc.state + `}}' ;;
 esac
done
`
			if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable CLI fixture in private test directory
				t.Fatal(err)
			}
			modelLog := filepath.Join(dir, "selected-model")
			c := newTestConnector(t.TempDir(), []string{"PATH=" + dir, "MODEL_LOG=" + modelLog})
			got := c.Readiness(context.Background())
			selected, err := os.ReadFile(modelLog) //nolint:gosec // private test file
			if err != nil || string(selected) != tc.expected {
				t.Fatalf("default model selection %q: %v", selected, err)
			}
			c.ReadinessForModel(context.Background(), "fixture/first")
			selected, err = os.ReadFile(modelLog) //nolint:gosec // private test file
			if err != nil || string(selected) != "fixture/first" {
				t.Fatalf("chosen model selection %q: %v", selected, err)
			}
			if got.State != harness.NotConfigured || !strings.Contains(got.Message, tc.sentence) {
				t.Fatalf("readiness = %+v", got)
			}
			if tc.code == "2" && !strings.Contains(got.Message, "credentials are invalid") {
				t.Fatalf("invalid readiness = %+v", got)
			}
		})
	}
}

func TestPiReadinessAuthJSON(t *testing.T) {
	const extension = "shady2k-gateway/GigaChat/GigaChat-4-708B-A41"
	for _, tc := range []struct {
		name, chosen, want string
		state              harness.ReadinessState
	}{
		{"cold agent default from RPC", "", "pi is ready to answer.", harness.Ready},
		{"extension fallback by provider", extension, "pi is ready to answer.", harness.Ready},
		{"extension identified on model check", "extension/another", "pi is ready to answer.", harness.Ready},
		{"builtin missing credentials", "anthropic/claude-sonnet-4-5", "Configure credentials for the selected provider in pi, then check again.", harness.NotConfigured},
		{"builtin invalid credentials after provider fallback", "builtin/invalid", "pi's credentials are invalid.", harness.NotConfigured},
		{"builtin expired credentials", "builtin/expired", "pi's credentials have expired.", harness.NotConfigured},
		{"legacy invalid marker", "legacy/invalid", "pi's credentials are invalid.", harness.NotConfigured},
		{"legacy unsupported JSON option", "legacy/flag", "pi is ready to answer.", harness.Ready},
		{"absent model", "extension/absent", "The selected model is not in pi's catalogue: extension/absent", harness.NotConfigured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := `#!/bin/sh
if [ "$1" = "auth" ]; then
 case "$4" in
 legacy/flag)
   if [ "$6" = "--json" ]; then printf '%s\n' 'Unknown option: --json' >&2; exit 2; fi
   exit 0 ;;
 legacy/invalid) printf '%s\n' invalid; exit 2 ;;
 esac
 [ "$5" = "--no-refresh" ] && [ "$6" = "--json" ] || exit 9
 case "$4" in
 shady2k-gateway/GigaChat/GigaChat-4-708B-A41)
   printf '%s\n' '{"status":"invalid","provider":"shady2k-gateway/GigaChat/GigaChat-4-708B-A41","reason":"invalid_state"}'; exit 2 ;;
 shady2k-gateway)
   printf '%s\n' '{"status":"not_ready","provider":"shady2k-gateway","reason":"provider_not_found"}'
   printf '%s\n' 'a diagnostic on stderr' >&2; exit 1 ;;
 extension/another)
   printf '%s\n' '{"status":"not_ready","provider":"extension","reason":"provider_not_found"}'; exit 1 ;;
 anthropic/claude-sonnet-4-5)
   printf '%s\n' '{"status":"not_ready","provider":"anthropic","reason":"credentials_not_configured"}'; exit 1 ;;
 builtin/invalid)
   printf '%s\n' '{"status":"invalid","provider":"builtin","reason":"invalid_state"}'; exit 2 ;;
 builtin)
   printf '%s\n' '{"status":"invalid","provider":"builtin","reason":"invalid_credentials"}'; exit 2 ;;
 builtin/expired)
   printf '%s\n' '{"status":"not_ready","provider":"builtin","reason":"expired"}'; exit 1 ;;
 esac
 exit 9
fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"anthropic","id":"claude-sonnet-4-5"},{"provider":"shady2k-gateway","id":"GigaChat/GigaChat-4-708B-A41"},{"provider":"extension","id":"another"},{"provider":"builtin","id":"invalid"},{"provider":"builtin","id":"expired"},{"provider":"legacy","id":"invalid"},{"provider":"legacy","id":"flag"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"shady2k-gateway","id":"GigaChat/GigaChat-4-708B-A41"}}}' ;;
 esac
done
`
			if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable CLI fixture in private test directory
				t.Fatal(err)
			}
			c := newTestConnector(t.TempDir(), []string{"PATH=" + dir})
			if got := c.ReadinessForModel(t.Context(), tc.chosen); got.State != tc.state || got.Message != tc.want {
				t.Fatalf("readiness = %+v, want %s: %s", got, tc.state, tc.want)
			}
		})
	}
}
