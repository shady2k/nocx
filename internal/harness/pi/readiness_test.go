package pi

import (
	"context"
	"encoding/json"
	"errors"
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
