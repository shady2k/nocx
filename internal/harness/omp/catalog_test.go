package omp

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

func TestReadinessAndModelsShareCatalogueWithoutNoExtensionsAndNoAuth(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "launches")
	script := `#!/bin/sh
if [ "$1" = "auth" ]; then
 printf 'auth\n' >> "$LAUNCH_LOG"
 exit 0
fi
for arg in "$@"; do
 if [ "$arg" = "--no-extensions" ]; then
  printf 'no-extensions\n' >> "$LAUNCH_LOG"
  exit 1
 fi
done
if [ "$PI_AUTO_QA" != "0" ]; then
 printf 'missing-auto-qa\n' >> "$LAUNCH_LOG"
 exit 1
fi
if [ "$3" != "--no-session" ]; then exit 1; fi
found_only_mcp=0
for arg in "$@"; do
 if [ "$arg" = "--only-mcp" ]; then found_only_mcp=1; fi
done
if [ "$found_only_mcp" != "1" ]; then
 printf 'missing-only-mcp\n' >> "$LAUNCH_LOG"
 exit 1
fi
printf 'ambient plugin warning: Cannot find package @earendil-works/pi-tui\n' >&2
printf 'catalogue\n' >> "$LAUNCH_LOG"
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"one"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"one"}}}' ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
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
	settings := harness.NewCatalogue(map[string]harness.Harness{"omp": c})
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
}

func TestCatalogueSnapshotUsesSingleLaunch(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "launches")
	script := `#!/bin/sh
printf 'launch\n' >> "$LAUNCH_LOG"
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '%s\n' '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"pkg","id":"one","name":"Pkg One"}]}}' ;;
 *get_state*) printf '%s\n' '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"pkg","id":"one"}}}' ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "LAUNCH_LOG=" + log})
	rows, err := harness.NewCatalogue(map[string]harness.Harness{"omp": c}).Catalogue(t.Context(), true)
	if err != nil || len(rows) != 1 {
		t.Fatalf("Catalogue = %+v, %v", rows, err)
	}
	if rows[0].Readiness.State != harness.Ready || !slices.Equal([]string{rows[0].Models[0].ID}, []string{"pkg/one"}) {
		t.Fatalf("row = %+v", rows[0])
	}
	raw, err := os.ReadFile(log) //nolint:gosec // private fixture launch log
	if err != nil || strings.Count(string(raw), "launch\n") != 1 {
		t.Fatalf("omp launches = %q, %v; want 1", raw, err)
	}
}

func TestCatalogueRejectsFailedAndIncompleteRPC(t *testing.T) {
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
			if err := os.WriteFile(filepath.Join(dir, "omp"), []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // executable fixture
				t.Fatal(err)
			}
			c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir})
			if _, err := c.Models(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Models error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCatalogueCancellationStopsOmp(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
read -r request
printf '%s' "$$" > "$OBSERVATIONS/agent.pid"
while IFS= read -r request; do :; done
`
	if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture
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
	pid := ompPID(t, dir)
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
			if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture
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

func TestInvalidateModelAuthDuringCatalogueProbeDoesNotPublishStaleResult(t *testing.T) {
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	script := `#!/bin/sh
if [ ! -f "$RELEASE" ]; then
 : > "$STARTED"
 while [ ! -f "$RELEASE" ]; do sleep 0.01; done
 id=one
else
 id=two
fi
while IFS= read -r request; do
 case "$request" in
 *get_available_models*) printf '{"type":"response","command":"get_available_models","success":true,"data":{"models":[{"provider":"fixture","id":"%s"}]}}\n' "$id" ;;
 *get_state*) printf '{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"fixture","id":"%s"}}}\n' "$id" ;;
 esac
done
`
	if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(script), 0o700); err != nil { //nolint:gosec // fixture executable
		t.Fatal(err)
	}
	c := newTestConnector(t, t.TempDir(), []string{"PATH=" + dir, "STARTED=" + started, "RELEASE=" + release})
	first := make(chan error, 1)
	go func() {
		models, err := c.Models(context.Background())
		if err == nil && (len(models) != 1 || models[0].ID != "fixture/one") {
			err = errors.New("first probe did not return fixture/one")
		}
		first <- err
	}()
	waittest.WaitFor(t, "first catalogue probe reaches fixture", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	// Saving a model retires the cached catalogue while this probe is mid-run.
	c.InvalidateModelAuth("fixture/one")
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	gen := c.currentGeneration()
	c.probes.Lock()
	cached := gen.catalogue.Cached()
	c.probes.Unlock()
	if cached != nil {
		t.Fatalf("retired probe published a cached catalogue: %+v", cached.models)
	}
	models, err := c.Models(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "fixture/two" {
		t.Fatalf("catalogue after saving a model = %+v, %v; want fresh fixture/two", models, err)
	}
}
