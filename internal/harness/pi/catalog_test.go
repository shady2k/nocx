package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestReadinessAndModelsShareCatalogue(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "launches")
	// A fixture that RECORDS an auth launch rather than refusing it: the
	// assertion below is that `pi auth check` is never run, because readiness
	// is the answer of the same RPC session that lists the models (nocx-js5iq).
	script := `#!/bin/sh
if [ "$1" = "auth" ]; then
 printf 'auth\n' >> "$LAUNCH_LOG"
 exit 0
fi
if [ "$3" != "--no-session" ]; then exit 1; fi
printf 'catalogue\n' >> "$LAUNCH_LOG"
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"one"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"one"}}}' ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
		t.Fatal(err)
	}
	shellEntered := make(chan struct{})
	releaseShell := make(chan struct{})
	var shells atomic.Int32
	c := NewWithBase(t.TempDir(), []string{"PATH=" + dir, "LAUNCH_LOG=" + log}, harness.Base{
		Environment: func(ctx context.Context) ([]string, error) {
			if shells.Add(1) == 1 {
				close(shellEntered)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-releaseShell:
				}
			}
			return nil, nil
		},
	})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	c.Warm("fixture/one")
	<-shellEntered
	results := make(chan harness.Readiness, 6)
	for range cap(results) {
		go func() { results <- c.ReadinessForModel(t.Context(), "fixture/one") }()
	}
	close(releaseShell)
	for range cap(results) {
		if ready := <-results; ready.State != harness.Ready {
			t.Fatalf("Readiness = %+v", ready)
		}
	}
	if ready := c.Readiness(t.Context()); ready.State != harness.Ready {
		t.Fatalf("warm default readiness = %+v", ready)
	}
	if _, err := c.sessionEnvironment(t.Context()); err != nil {
		t.Fatal(err)
	}
	models, modelErr := c.Models(context.Background())
	if modelErr != nil || len(models) != 1 {
		t.Fatalf("Models = %+v, %v", models, modelErr)
	}
	models[0].ID = "caller mutation"
	models, modelErr = c.Models(context.Background())
	if modelErr != nil || models[0].ID != "fixture/one" {
		t.Fatalf("shared catalogue mutated: %+v %v", models, modelErr)
	}
	assertLaunches := func(want string, wantShells int32) {
		t.Helper()
		raw, err := os.ReadFile(log) //nolint:gosec // private fixture launch log
		if err != nil || string(raw) != want || shells.Load() != wantShells {
			t.Fatalf("probe launches = %q, %d shells, %v; want %q and %d shells", raw, shells.Load(), err, want, wantShells)
		}
	}
	assertLaunches("catalogue\n", 1)
	c.InvalidateModelAuth("fixture/one")
	if ready := c.Readiness(t.Context()); ready.State != harness.Ready {
		t.Fatalf("refreshed auth readiness = %+v", ready)
	}
	assertLaunches("catalogue\ncatalogue\n", 1)
	settings := harness.NewCatalogue(map[string]harness.Harness{"pi": c})
	if _, err := settings.Catalogue(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Catalogue(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	assertLaunches("catalogue\ncatalogue\ncatalogue\n", 2)
	if _, err := c.CheckModel(t.Context(), "fixture/gone"); !errors.Is(err, harness.ErrModelNotOffered) {
		t.Fatalf("missing model: %v", err)
	}
	assertLaunches("catalogue\ncatalogue\ncatalogue\ncatalogue\n", 3)
	if ready := c.Readiness(t.Context()); ready.State != harness.Ready {
		t.Fatalf("readiness before launch = %+v", ready)
	}
	turn, err := c.Run(t.Context(), harness.TurnSpec{ConversationID: "failed-launch"})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if _, err := turn.Wait(t.Context()); err == nil {
		t.Fatal("fixture did not fail before the first prompt")
	}
	if ready := c.Readiness(t.Context()); ready.State != harness.Ready {
		t.Fatalf("readiness after launch failure = %+v", ready)
	}
	// A failed launch retires the snapshot, so the next readiness read is one
	// more catalogue run — and still no auth run.
	assertLaunches("catalogue\ncatalogue\ncatalogue\ncatalogue\ncatalogue\n", 4)
}

func TestCatalogueRejectsCancelledCaller(t *testing.T) {
	c := newTestConnector(t, t.TempDir(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := c.catalog(ctx); err != context.Canceled {
		t.Fatalf("catalog = %v", err)
	}
}

func TestCatalogueRejectsFailedAndIncompleteRPC(t *testing.T) {
	// The fixture consumes every request before it exits, because queryCatalog
	// writes both of its commands before it reads a reply. A fixture that stops
	// after the first command lets the second write race the closing pipe, and
	// the resulting EPIPE then replaces the refusal under assertion. The
	// get_state arm returns without answering, which is what ends the catalogue
	// early in the incomplete case instead of stalling the scan until the
	// readiness deadline.
	const fixture = `while IFS= read -r request; do
case "$request" in
*get_available_models*) printf '%s\n' '<answer>' ;;
*get_state*) exit 0 ;;
esac
done
`
	for _, tc := range []struct{ name, answer, want string }{
		{"failure", `{"type":"response","command":"get_available_models","success":false,"error":"provider unavailable"}`, "provider unavailable"},
		{"incomplete", `{"type":"response","command":"get_available_models","success":true,"data":{"models":[]}}`, "incomplete catalogue"},
		{"malformed", `not json`, "invalid character"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := strings.Replace(fixture, "<answer>", tc.answer, 1)
			if err := os.WriteFile(filepath.Join(dir, "pi"), []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
				t.Fatal(err)
			}
			c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir})
			if _, err := c.Models(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Models error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCatalogueCancellationStopsPi(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
read -r request
printf '%s' "$$" > "$OBSERVATIONS/agent.pid"
while IFS= read -r request; do :; done
`
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "OBSERVATIONS=" + dir})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := c.Models(ctx)
		result <- err
	}()

	pid := piPID(t, dir)
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("Models = %v, want context canceled", err)
	}
	waittest.WaitFor(t, "cancelled catalogue process exits", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}

func TestEmptyCatalogueCanRecoverWithoutRefresh(t *testing.T) {
	for _, first := range []string{"models", "warm"} {
		t.Run(first, func(t *testing.T) {
			dir := t.TempDir()
			configured := filepath.Join(dir, "configured")
			script := `#!/bin/sh
models='[]'
if [ -f "$CONFIGURED" ]; then models='[{"provider":"fixture","id":"one"}]'; fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '{"type":"response","command":"get_available_models","success":true,"data":{"models":%s}}\n' "$models" ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{}}' ;;
 esac
done
`
			if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
				t.Fatal(err)
			}
			c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "CONFIGURED=" + configured})
			if first == "warm" {
				c.Warm("fixture/one")
				c.probes.Wait()
			} else {
				models, err := c.Models(t.Context())
				if err != nil || len(models) != 0 {
					t.Fatalf("initial Models = %v, %v; want empty catalogue", models, err)
				}
			}
			if err := os.WriteFile(configured, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			models, err := c.Models(t.Context())
			if err != nil || len(models) != 1 || models[0].ID != "fixture/one" {
				t.Fatalf("Models after setup = %v, %v; want fixture/one", models, err)
			}
		})
	}
}
