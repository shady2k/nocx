package pi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	// A configured model is ready by being in the catalogue; the check names it.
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
	c := newTestConnector(t, t.TempDir(), []string{"PATH="})
	got := c.Readiness(t.Context())
	if got.State != harness.NotConfigured || !strings.Contains(got.Message, "login shell did not provide a PATH") {
		t.Fatalf("readiness = %+v, want a PATH diagnostic", got)
	}
}

// TestReadinessIsTheCataloguesAnswer holds the core rule of nocx-js5iq: the
// model a turn will run on must be one the RPC session itself offers, and the
// fixture below RECORDS any `pi auth check` launch so a run of this test proves
// the connector never asked a second authority. `pi auth check` builds its own
// registry without extensions and answers `credentials_not_configured` for a
// provider the running pi authenticates in-process (ALX-2605).
func TestReadinessIsTheCataloguesAnswer(t *testing.T) {
	const extensionModel = "shady2k-gateway/GigaChat/GigaChat-4-708B-A41"
	dir := t.TempDir()
	launches := filepath.Join(dir, "launches")
	script := `#!/bin/sh
if [ "$1" = "auth" ]; then
 printf 'auth\n' >> "$LAUNCHES"
 printf '%s\n' '{"status":"not_ready","provider":"shady2k-gateway","reason":"credentials_not_configured"}'
 exit 1
fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"shady2k-gateway","id":"GigaChat/GigaChat-4-708B-A41"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"shady2k-gateway","id":"GigaChat/GigaChat-4-708B-A41"}}}' ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable CLI fixture in private test directory
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "LAUNCHES=" + launches})
	for _, chosen := range []string{"", extensionModel} {
		if got := c.ReadinessForModel(t.Context(), chosen); got.State != harness.Ready {
			t.Fatalf("readiness for %q = %+v, want ready", chosen, got)
		}
	}
	if raw, err := os.ReadFile(launches); err == nil { //nolint:gosec // private test file
		t.Fatalf("readiness asked a second authority: %s", raw)
	}
}

// TestReadinessOfAModelTheCatalogueDoesNotOffer is the negative half: a model
// pi does not offer stays unavailable, and an explicit selection is reported as
// not offered so the surface can offer another one instead of calling the
// person's pi broken.
func TestReadinessOfAModelTheCatalogueDoesNotOffer(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "auth" ]; then exit 0; fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"offered"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"offered"}}}' ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable CLI fixture in private test directory
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir})
	ready, err := c.CheckModel(t.Context(), "fixture/absent")
	if !errors.Is(err, harness.ErrModelNotOffered) {
		t.Fatalf("absent model error = %v, want ErrModelNotOffered", err)
	}
	if ready.State != harness.NotConfigured || !strings.Contains(ready.Message, "fixture/absent") {
		t.Fatalf("absent model readiness = %+v", ready)
	}
	if got := c.Readiness(t.Context()); got.State != harness.Ready {
		t.Fatalf("default readiness = %+v, want the offered default", got)
	}
}

func TestCloseCancelsAndJoinsWarmup(t *testing.T) {
	entered := make(chan struct{})
	exited := make(chan struct{})
	c := NewWithBase(t.TempDir(), nil, harness.Base{
		Environment: func(ctx context.Context) ([]string, error) {
			close(entered)
			defer close(exited)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	c.Warm("fixture/model")
	c.Warm("fixture/another")
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("warmup did not reach the login shell")
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("Close returned before the login shell exited")
	}
	if _, err := c.Models(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cache still accepts probes after Close: %v", err)
	}
}

// TestReadinessRecoversAfterProviderAndCredentialRepairs keeps the repair loop
// honest on the new authority: with nothing configured pi's catalogue is empty;
// once a provider is configured the same read is ready without a manual
// Refresh, because an empty catalogue is never cached as a fact.
func TestReadinessRecoversAfterProviderAndCredentialRepairs(t *testing.T) {
	dir := t.TempDir()
	provider := filepath.Join(dir, "provider")
	script := `#!/bin/sh
models='[]'
if [ -f "$PROVIDER" ]; then models='[{"provider":"fixture","id":"one"}]'; fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '{"type":"response","command":"get_available_models","success":true,"data":{"models":%s}}\n' "$models" ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"one"}}}' ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // private fixture
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "PROVIDER=" + provider})
	if ready := c.Readiness(t.Context()); ready.State != harness.NotConfigured || ready.Message != "Configure a provider in pi, then check again." {
		t.Fatalf("readiness without a provider = %+v", ready)
	}
	if err := os.WriteFile(provider, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ready := c.Readiness(t.Context()); ready.State != harness.Ready {
		t.Fatalf("readiness after configuring the provider = %+v", ready)
	}
}

// TestAuthenticationFailureAtRequestTimeRetiresTheCatalogue is the other half of
// "the request is the authority" (ADR-h2r2thr7): readiness is the catalogue, so
// a key the catalogue cannot see is caught where it bites — the answer — and the
// failure the person reads is the request's own. What the connector owes that
// loop is the retirement: after an authentication failure the NEXT readiness read
// asks pi again instead of repeating the snapshot that let the request through.
func TestAuthenticationFailureAtRequestTimeRetiresTheCatalogue(t *testing.T) {
	for _, tc := range []struct {
		reason  string
		retires bool
	}{
		{"authentication_error: invalid x-api-key", true},
		{"invalid_api_key", true},
		{"401 Unauthorized", true},
		{"no api key found for provider shady2k-gateway", true},
		{"the provider refused the request (500)", false},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			dir := t.TempDir()
			launches := filepath.Join(dir, "launches")
			script := `#!/bin/sh
printf 'catalogue\n' >> "$LAUNCHES"
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"one"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"one"}}}' ;;
 esac
done
`
			if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable CLI fixture in private test directory
				t.Fatal(err)
			}
			c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "LAUNCHES=" + launches})
			if ready := c.Readiness(t.Context()); ready.State != harness.Ready {
				t.Fatalf("readiness = %+v", ready)
			}
			c.TurnFailed(t.Context(), tc.reason, false)
			if ready := c.Readiness(t.Context()); ready.State != harness.Ready {
				t.Fatalf("readiness after the failed turn = %+v", ready)
			}
			raw, err := os.ReadFile(launches) //nolint:gosec // private test file
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.retires {
				want = 2
			}
			if got := strings.Count(string(raw), "catalogue"); got != want {
				t.Fatalf("catalogue launches = %d, want %d: the snapshot was%s retired", got, want, map[bool]string{true: "", false: " not"}[tc.retires])
			}
		})
	}
}

// TestReadinessOfTheRecordedOwnerContract is the transcript from the owner's
// Mac (ALX-2605, 2026-12-03) turned into a fixture. The provider is one the
// STANDALONE registry knows — models.json names it — so `auth check` answers
// `credentials_not_configured`, not `provider_not_found`, and nocx-sv2jb's
// escape could not save it: the RPC session lists the model and runs it, while
// every standalone answer says the key is missing.
//
// The fixture answers exactly the recorded payloads and records each call, so a
// connector that asks the second authority again fails here on both counts.
func TestReadinessOfTheRecordedOwnerContract(t *testing.T) {
	const (
		provider = "shady2k-gateway"
		model    = "deepseek-v4.1-flash"
		chosen   = provider + "/" + model
	)
	dir := t.TempDir()
	asked := filepath.Join(dir, "auth-calls")
	script := `#!/bin/sh
if [ "$1" = "auth" ]; then
 printf '%s\n' "auth $*" >> "$AUTH_CALLS"
 case "$3" in
 --model)
   printf '%s\n' '{"status":"invalid","provider":"shady2k-gateway/deepseek-v4.1-flash","reason":"invalid_state"}'
   exit 2 ;;
 --provider)
   printf '%s\n' '{"status":"not_ready","provider":"shady2k-gateway","reason":"credentials_not_configured"}'
   exit 1 ;;
 esac
 exit 9
fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"shady2k-gateway","id":"deepseek-v4.1-flash","name":"DeepSeek 4.1 Flash"},{"provider":"shady2k-gateway","id":"GigaChat/GigaChat-4-708B-A41","name":"GigaChat 4"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"shady2k-gateway","id":"deepseek-v4.1-flash"}}}' ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable CLI fixture in private test directory
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "AUTH_CALLS=" + asked})
	models, err := c.Models(t.Context())
	if err != nil || !slices.ContainsFunc(models, func(m harness.Model) bool { return m.ID == chosen }) {
		t.Fatalf("catalogue = %+v, %v; want %s", models, err, chosen)
	}
	for _, selection := range []string{"", chosen} {
		if ready := c.ReadinessForModel(t.Context(), selection); ready.State != harness.Ready {
			t.Fatalf("readiness for %q = %+v, want ready while the catalogue offers it", selection, ready)
		}
	}
	if raw, err := os.ReadFile(asked); err == nil { //nolint:gosec // private test file
		t.Fatalf("readiness asked the standalone command whose answer it must ignore: %s", raw)
	}
}

// TestRealPiReadinessOfTheRecordedOwnerContract replays the same transcript on a
// real pi, with the same wiring the owner has: a provider extension registers
// `shady2k-gateway`, and `models.json` names the same provider with a key that
// does not resolve. The catalogue lists the extension's models, and the two
// standalone answers are the owner's own — asserted here, because that is the
// premise the whole rule rests on. Readiness must still be ready on the model
// the running pi offers.
func TestRealPiReadinessOfTheRecordedOwnerContract(t *testing.T) {
	env := isolatedPiEnvironment(t)
	agentDir := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, "PI_CODING_AGENT_DIR=") {
			agentDir = strings.TrimPrefix(entry, "PI_CODING_AGENT_DIR=")
		}
	}
	extensions := filepath.Join(agentDir, "extensions")
	if err := os.MkdirAll(extensions, 0o700); err != nil {
		t.Fatal(err)
	}
	const extension = `import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export default function (pi: ExtensionAPI) {
  pi.registerProvider("shady2k-gateway", {
    name: "SHADY2K-GATEWAY",
    baseUrl: "https://gateway.invalid/v1",
    api: "openai-completions",
    apiKey: "key-the-running-pi-resolves",
    models: [
      { id: "deepseek-v4.1-flash", name: "DeepSeek 4.1 Flash" },
      { id: "GigaChat/GigaChat-4-708B-A41", name: "GigaChat 4" },
    ],
  });
}
`
	if err := os.WriteFile(filepath.Join(extensions, "gateway.ts"), []byte(extension), 0o600); err != nil {
		t.Fatal(err)
	}
	const models = `{"providers":{"shady2k-gateway":{"baseUrl":"https://gateway.invalid/v1","api":"openai-completions","apiKey":"$NOCX_TEST_UNSET_GATEWAY_KEY"}}}`
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}
	const chosen = "shady2k-gateway/deepseek-v4.1-flash"
	c := newTestConnector(t, t.TempDir(), env)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	catalogue, err := c.Models(ctx)
	if err != nil || !slices.ContainsFunc(catalogue, func(m harness.Model) bool { return m.ID == chosen }) {
		t.Fatalf("catalogue = %+v, %v; want %s", catalogue, err, chosen)
	}
	for _, tc := range []struct{ selector, value, reason string }{
		{"--model", chosen, `"reason":"invalid_state"`},
		{"--provider", "shady2k-gateway", `"reason":"credentials_not_configured"`},
	} {
		out, code := piAuthCheck(t, env, agentDir, tc.selector, tc.value)
		if code == 0 || !strings.Contains(out, tc.reason) {
			t.Fatalf("standalone %s %s answered %d %s, want a refusal with %s", tc.selector, tc.value, code, out, tc.reason)
		}
		if strings.Contains(out, "provider_not_found") {
			t.Fatalf("standalone %s %s answered provider_not_found; the owner's case is the other reason: %s", tc.selector, tc.value, out)
		}
	}
	if ready := c.ReadinessForModel(ctx, chosen); ready.State != harness.Ready {
		t.Fatalf("readiness of the model the running pi offers = %+v, want ready", ready)
	}
}

// piAuthCheck runs the standalone command the connector no longer uses. It is
// here to state the PREMISE of the test above at the event that consumes it —
// the exact answers measured on the owner's machine.
func piAuthCheck(t *testing.T, env []string, dir, selector, value string) (string, int) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "pi", "auth", "check", selector, value, "--no-refresh", "--json")
	cmd.Env, cmd.Dir = env, dir
	out, err := cmd.Output()
	if err == nil {
		return strings.TrimSpace(string(out)), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("pi auth check %s %s: %v", selector, value, err)
	}
	return strings.TrimSpace(string(out) + "\n" + string(exit.Stderr)), exit.ExitCode()
}
