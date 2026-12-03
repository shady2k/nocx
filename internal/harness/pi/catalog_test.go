package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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

// TestCataloguePassAsksPiOnce is the ALX-2623 rule: one Settings or popover
// open is ONE run of `pi --mode rpc`, and the row it produces carries both the
// verdict and the models that run answered. Readiness and Models used to be two
// questions about one state, so the second launched pi again — and on a launch
// failure its error took the whole pass down with it, removing the agent list
// the readiness check had already answered.
func TestCataloguePassAsksPiOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		state   harness.ReadinessState
		message string
		models  []string
	}{
		{
			name: "empty catalogue",
			body: `*get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{}}' ;;`,
			state:   harness.NotConfigured,
			message: "Configure a provider in pi, then check again.",
		},
		{
			name: "default model not offered",
			body: `*get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"one"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"gone"}}}' ;;`,
			state:   harness.NotConfigured,
			message: "The selected model is not in pi's catalogue: fixture/gone",
			models:  []string{"fixture/one"},
		},
		{
			name:    "launch failure",
			body:    `*) exit 1 ;;`,
			state:   harness.NotConfigured,
			message: "pi's models could not be checked",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "launches")
			script := "#!/bin/sh\nprintf 'launch\\n' >> \"$LAUNCH_LOG\"\nwhile IFS= read -r request; do\n case \"$request\" in\n" + tc.body + "\n esac\ndone\n"
			if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
				t.Fatal(err)
			}
			c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "LAUNCH_LOG=" + log})
			rows, err := harness.NewCatalogue(map[string]harness.Harness{"pi": c}).Catalogue(t.Context(), false)
			if err != nil {
				t.Fatalf("catalogue pass failed: %v", err)
			}
			if len(rows) != 1 {
				t.Fatalf("rows = %#v, want the one agent", rows)
			}
			if rows[0].Readiness.State != tc.state || !strings.Contains(rows[0].Readiness.Message, tc.message) {
				t.Fatalf("readiness = %+v, want %s %q", rows[0].Readiness, tc.state, tc.message)
			}
			ids := make([]string, 0, len(rows[0].Models))
			for _, model := range rows[0].Models {
				ids = append(ids, model.ID)
			}
			if !slices.Equal(ids, tc.models) {
				t.Fatalf("models = %v, want %v", ids, tc.models)
			}
			raw, err := os.ReadFile(log) //nolint:gosec // private fixture launch log
			if err != nil {
				t.Fatal(err)
			}
			if launches := strings.Count(string(raw), "launch\n"); launches != 1 {
				t.Fatalf("pi launched %d times in one catalogue pass, want once", launches)
			}
		})
	}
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
