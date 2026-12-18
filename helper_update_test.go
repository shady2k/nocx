//go:build linux || darwin

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/update"
	"github.com/shady2k/nocx/internal/version"
)

func TestWindowHelperRollbackWithoutPreviouslySelectedOwner(t *testing.T) {
	helperRollbackHome(t)

	ctx := t.Context()
	old := version.BuildIdentity{Commit: "aaaa", BuiltAt: "2026-12-17T00:00:00Z"}
	next := version.BuildIdentity{Commit: "cccc", BuiltAt: "2026-12-18T00:00:00Z"}
	coordinator := windowHelperRollback{}
	snapshot, snapshotErr := coordinator.Snapshot(ctx, old)
	if snapshotErr != nil || snapshot != (update.RollbackHelper{Build: old}) {
		t.Fatalf("snapshot without a selected owner = %+v, %v", snapshot, snapshotErr)
	}
	admission, _, admissionErr := rollbackAdmission()
	if admissionErr != nil {
		t.Fatal(admissionErr)
	}
	bind := func() error { return nil }
	candidate := endpoint.GenerationSelection{Generation: proto.GenerationID(strings.Repeat("c", 64)), Release: next, SSH: true}
	if err := admission.Activate(ctx, candidate, bind); err != nil {
		t.Fatal(err)
	}

	plan, planErr := coordinator.Plan(ctx, next, snapshot)
	if planErr != nil || plan.Expected.Generation != string(candidate.Generation) || plan.Restored != snapshot {
		t.Fatalf("plan to restore an account without a selected owner = %+v, %v", plan, planErr)
	}
	for range 2 {
		if err := coordinator.Confirm(ctx, "verified-update", plan); err != nil {
			t.Fatalf("confirm or replay rollback: %v", err)
		}
	}
	if _, err := admission.Current(ctx); !errors.Is(err, endpoint.ErrNoEndpoint) {
		t.Fatalf("unselected account after rollback: %v", err)
	}
	if release, err := admission.Reserve(ctx, candidate.Generation); release != nil || err != nil {
		t.Fatalf("failed release can still admit new sessions: %v", err)
	}
	if err := admission.Activate(ctx, candidate, bind); !errors.Is(err, endpoint.ErrSupersededGeneration) {
		t.Fatalf("failed release could reactivate: %v", err)
	}

	restored := candidate
	restored.Release = old
	selected, resolveErr := admission.ResolveSpawn(ctx, restored)
	if resolveErr != nil || selected != restored {
		t.Fatalf("restored bundle cannot reuse identical helper bytes: %+v, %v", selected, resolveErr)
	}
	if err := admission.RefreshRelease(ctx, restored.Generation, restored.Release); err != nil {
		t.Fatalf("restored bundle cannot reuse the serving endpoint: %v", err)
	}
	if selected, err := admission.Current(ctx); err != nil || selected != restored {
		t.Fatalf("selection after opening from the restored bundle: %+v, %v", selected, err)
	}
	if err := admission.RefreshRelease(ctx, candidate.Generation, candidate.Release); err != nil {
		t.Fatal(err)
	}
	if selected, err := admission.Current(ctx); err != nil || selected != restored {
		t.Fatalf("reusing the endpoint refreshed it to the failed release: %+v, %v", selected, err)
	}
	if err := coordinator.Confirm(ctx, "verified-update", plan); err != nil {
		t.Fatalf("replay after the restored release activated its helper: %v", err)
	}
	if err := coordinator.Confirm(ctx, "other-update", plan); !errors.Is(err, endpoint.ErrGenerationChanged) {
		t.Fatalf("accepted replay with a different transaction: %v", err)
	}
}

func TestWindowHelperRollbackConfirmsAndReplaysWithServingHelper(t *testing.T) {
	firstBytes := buildRollbackHelper(t, "rollback-first")
	nextBytes := buildRollbackHelper(t, "rollback-next")
	for _, tc := range []struct {
		name       string
		next       []byte
		unlabelled bool
	}{
		{name: "distinct helper bytes", next: nextBytes},
		{name: "identical helper bytes", next: firstBytes},
		{name: "prior bridge without release metadata", next: nextBytes, unlabelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := helperRollbackHome(t)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			old := version.BuildIdentity{Commit: "aaaa", BuiltAt: "2026-12-17T00:00:00+00:00"}
			next := version.BuildIdentity{Commit: "cccc", BuiltAt: "2026-12-18T00:00:00+00:00"}
			priorRelease := old
			if tc.unlabelled {
				priorRelease = version.BuildIdentity{}
			}
			first := startRollbackHelper(t, ctx, home, firstBytes, priorRelease)
			coordinator := windowHelperRollback{}
			snapshot, err := coordinator.Snapshot(ctx, old)
			if err != nil || snapshot.Generation != string(first) {
				t.Fatalf("snapshot = %+v, %v, want the original helper %s", snapshot, err, first)
			}
			last := startRollbackHelper(t, ctx, home, tc.next, next)
			plan, planErr := coordinator.Plan(ctx, next, snapshot)
			if planErr != nil || plan.Expected.Generation != string(last) || plan.Restored != snapshot {
				t.Fatalf("plan = %+v, %v, want %s → %s", plan, planErr, last, first)
			}
			for range 2 {
				if confirmErr := coordinator.Confirm(ctx, "verified-update", plan); confirmErr != nil {
					t.Fatalf("confirm or replay rollback: %v", confirmErr)
				}
			}
			admission, _, err := rollbackAdmission()
			if err != nil {
				t.Fatal(err)
			}
			owner, err := admission.Current(ctx)
			if err != nil || owner.Generation != first || !owner.Release.Equal(priorRelease) {
				t.Fatalf("restored helper = %+v, %v", owner, err)
			}
		})
	}
}

func TestWindowHelperRollbackRetriesOnlyAMissingEndpoint(t *testing.T) {
	missing := fmt.Errorf("readiness check: %w", endpoint.ErrNoEndpoint)
	for _, tc := range []struct {
		name       string
		generation proto.GenerationID
		first      error
		second     error
		want       error
		attempts   int
	}{
		{name: "retired endpoint", generation: "old", first: missing, attempts: 2},
		{name: "still missing", generation: "old", first: missing, second: missing, want: missing, attempts: 2},
		{name: "changed owner", generation: "old", first: endpoint.ErrGenerationChanged, want: endpoint.ErrGenerationChanged, attempts: 1},
		{name: "no recorded owner", first: missing, want: missing, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			err := retryMissingRollbackHelper(tc.generation, func() error {
				attempts++
				if attempts == 1 {
					return tc.first
				}
				return tc.second
			})
			if !errors.Is(err, tc.want) || attempts != tc.attempts {
				t.Fatalf("confirmation returned %v after %d attempts, want %v after %d", err, attempts, tc.want, tc.attempts)
			}
		})
	}
}

func helperRollbackHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("", "nr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	return home
}

func buildRollbackHelper(t *testing.T, buildID string) []byte {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "nocx-helper")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-buildid="+buildID, "-o", binary, "./cmd/nocx-helper")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, output)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func startRollbackHelper(t *testing.T, ctx context.Context, home string, data []byte, release version.BuildIdentity) proto.GenerationID {
	t.Helper()
	generation := proto.GenerationID(fmt.Sprintf("%x", sha256.Sum256(data)))
	binary := deploy.InstalledPath(home, helperlocal.Platform(), string(generation))
	dir := endpoint.Dir(home)
	if _, statErr := os.Stat(binary); errors.Is(statErr, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(binary, data, 0o700); err != nil { //nolint:gosec // The private fixture must be executable to start the helper.
			t.Fatal(err)
		}
	} else if statErr != nil {
		t.Fatal(statErr)
	}
	peer, err := helperlocal.Open(ctx, helperlocal.Config{Dir: dir, Binary: binary, Generation: generation, Release: release})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = peer.StopDaemon(cleanup)
		_ = peer.Close()
	})
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := admission.RefreshRelease(ctx, generation, release); err != nil {
		t.Fatal(err)
	}
	return generation
}
