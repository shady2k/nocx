//go:build linux || darwin

package endpoint_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/version"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestBothHelperVariantsResolveOneCurrentEndpoint(t *testing.T) {
	hostLocal := buildReleaseVariant(t, "-tags=nocx_local_ssh")
	deployable := buildReleaseVariant(t)
	for _, localFirst := range []bool{true, false} {
		name := "deployable-first"
		if localFirst {
			name = "local-first"
		}
		t.Run(name, func(t *testing.T) {
			home := helperHome(t)
			dir := endpoint.Dir(home)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}
			localBuild := installGenerationBuild(t, home, hostLocal)
			remoteBuild := installGenerationBuild(t, home, deployable)
			args := []string{"-release-commit", "87d181ada210", "-release-built-at", "2026-12-17T19:00:00Z"}
			if localBuild.Generation == remoteBuild.Generation {
				t.Fatal("the build did not produce distinct helper variants")
			}
			first, second := remoteBuild, localBuild
			if localFirst {
				first, second = localBuild, remoteBuild
			}
			startGenerationProcess(t, ctx, home, first, args...)
			firstPeer := openGenerationPeer(t, ctx, dir, first)
			original := spawnInGeneration(t, ctx, firstPeer, params, first.Generation)

			challenger := startGenerationProcess(t, ctx, home, second, args...)
			if localFirst {
				var exit *exec.ExitError
				if err := waitGenerationExit(t, ctx, challenger); !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatalf("deployable candidate did not yield to the local variant: %v", err)
				}
			} else {
				openGenerationPeer(t, ctx, dir, second)
			}

			for _, binary := range []string{localBuild.Binary, remoteBuild.Binary} {
				entry := currentFromHelper(t, ctx, home, binary)
				if entry.Generation != localBuild.Generation || !entry.SSH || entry.Release.Commit != args[1] || entry.Release.BuiltAt != args[3] {
					t.Fatalf("current helper = %+v, want the selected local build %s from the requested release", entry, localBuild.Generation)
				}
			}
			assertOriginalGenerationSession(t, ctx, name, firstPeer, original)
			assertGenerationPTY(t, ctx, name, firstPeer, original)
			if !localFirst {
				_, err := firstPeer.Spawn(ctx, params)
				assertDraining(t, "previous deployable variant", err)
			}

			selected := openGenerationPeer(t, ctx, dir, localBuild)
			spawnInGeneration(t, ctx, selected, params, localBuild.Generation)
			bridged := openGenerationBridge(t, ctx, home, remoteBuild.Binary, localBuild.Generation)
			spawnInGeneration(t, ctx, bridged, params, localBuild.Generation)
			if !localFirst {
				assertOriginalGenerationSession(t, ctx, name, firstPeer, original)
			}
			if localFirst {
				newRelease := []string{"-release-commit", "862c22388ca2", "-release-built-at", "2026-12-18T19:00:00Z"}
				later := startGenerationProcess(t, ctx, home, remoteBuild, newRelease...)
				var exit *exec.ExitError
				if err := waitGenerationExit(t, ctx, later); !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatalf("deployable candidate of a later release displaced the SSH-capable variant: %v", err)
				}
				spawnInGeneration(t, ctx, selected, params, localBuild.Generation)
			}
		})
	}
}

func TestVerifiedRollbackReturnsAdmissionWithoutEndingTheCurrentShell(t *testing.T) {
	aSource := buildReleaseVariant(t, "-ldflags=-buildid=rollback-A")
	cSource := buildReleaseVariant(t, "-ldflags=-buildid=rollback-C")
	home := helperHome(t)
	dir := endpoint.Dir(home)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	a := installGenerationBuild(t, home, aSource)
	c := installGenerationBuild(t, home, cSource)
	params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}
	startGenerationProcess(t, ctx, home, a)
	old := openGenerationPeer(t, ctx, dir, a)
	aSession := spawnInGeneration(t, ctx, old, params, a.Generation)
	startGenerationProcess(t, ctx, home, c)
	current := openGenerationPeer(t, ctx, dir, c)
	cSession := spawnInGeneration(t, ctx, current, params, c.Generation)

	startedAgain := startGenerationProcess(t, ctx, home, a)
	if err := waitGenerationExit(t, ctx, startedAgain); err != nil {
		t.Fatalf("existing old daemon could not be reached: %v", err)
	}
	_, err := old.Spawn(ctx, params)
	assertDraining(t, "old helper before verified rollback", err)

	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context, owner endpoint.GenerationSelection) error {
		peer, openErr := local.Open(ctx, local.Config{Dir: dir, Generation: owner.Generation})
		if openErr != nil {
			return openErr
		}
		return peer.Close()
	}
	transition := endpoint.GenerationRollback{Transaction: "confirmed-swap-1", Expected: c.Generation, Restored: a.Generation}
	notReady := errors.New("restored endpoint is not ready")
	checkFailure := func(context.Context, endpoint.GenerationSelection) error { return notReady }
	if restoreErr := admission.RestoreBuilds(ctx, transition, version.BuildIdentity{}, version.BuildIdentity{}, checkFailure); !errors.Is(restoreErr, notReady) {
		t.Fatalf("rollback before readiness = %v, want readiness failure", restoreErr)
	}
	if selection := currentFromHelper(t, ctx, home, a.Binary); selection.Generation != c.Generation {
		t.Fatalf("owner after failed readiness = %s, want %s", selection.Generation, c.Generation)
	}
	for range 2 {
		if restoreErr := admission.RestoreBuilds(ctx, transition, version.BuildIdentity{}, version.BuildIdentity{}, check); restoreErr != nil {
			t.Fatalf("verified rollback: %v", restoreErr)
		}
	}
	stale := endpoint.GenerationRollback{Transaction: "obsolete-swap", Expected: c.Generation, Restored: a.Generation}
	if restoreErr := admission.RestoreBuilds(ctx, stale, version.BuildIdentity{}, version.BuildIdentity{}, check); !errors.Is(restoreErr, endpoint.ErrGenerationChanged) {
		t.Fatalf("obsolete rollback = %v, want changed selection", restoreErr)
	}
	if selection := currentFromHelper(t, ctx, home, a.Binary); selection.Generation != a.Generation {
		t.Fatalf("owner after verified rollback = %s, want %s", selection.Generation, a.Generation)
	}
	_, err = current.Spawn(ctx, params)
	assertDraining(t, "C after verified rollback", err)
	assertOriginalGenerationSession(t, ctx, "C after rollback", current, cSession)
	assertGenerationPTY(t, ctx, "C-after-rollback", current, cSession)
	assertGenerationPTY(t, ctx, "A-after-rollback", old, aSession)
	spawnInGeneration(t, ctx, old, params, a.Generation)
	sessions, err := old.Sessions(ctx)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("restored generation has %d sessions, want the original and one new shell: %v", len(sessions), err)
	}
}

func TestVerifiedRollbackRestartsAClosedGeneration(t *testing.T) {
	aSource := buildReleaseVariant(t, "-ldflags=-buildid=cold-rollback-A")
	cSource := buildReleaseVariant(t, "-ldflags=-buildid=cold-rollback-C")
	home := helperHome(t)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	dir := endpoint.Dir(home)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	a := installGenerationBuild(t, home, aSource)
	c := installGenerationBuild(t, home, cSource)
	params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}

	original := startGenerationProcess(t, ctx, home, a)
	old := openGenerationPeer(t, ctx, dir, a)
	aShell := spawnInGeneration(t, ctx, old, params, a.Generation)
	startGenerationProcess(t, ctx, home, c)
	current := openGenerationPeer(t, ctx, dir, c)
	cShell := spawnInGeneration(t, ctx, current, params, c.Generation)

	if err := old.CloseSession(ctx, aShell.HostSessionID); err != nil {
		t.Fatal(err)
	}
	if err := waitGenerationExit(t, ctx, original); err != nil {
		t.Fatalf("A did not retire cleanly: %v", err)
	}
	ordinary := startGenerationProcess(t, ctx, home, a)
	var exit *exec.ExitError
	if err := waitGenerationExit(t, ctx, ordinary); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("unconfirmed start of A = %v, want exit 1", err)
	}
	assertGenerationPTY(t, ctx, "C-before-cold-rollback", current, cShell)

	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	transition := endpoint.GenerationRollback{Transaction: "confirmed-cold-swap", Expected: c.Generation, Restored: a.Generation}
	cfg := local.Config{Dir: dir, Generation: a.Generation, Binary: a.Binary}
	restored, err := local.PrepareRollback(ctx, cfg)
	if err != nil {
		t.Fatalf("prepare the retired helper: %v", err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	if selected, currentErr := admission.Current(ctx); currentErr != nil || selected.Generation != c.Generation {
		t.Fatalf("preparation selected %s, want %s: %v", selected.Generation, c.Generation, currentErr)
	}
	_, err = restored.Spawn(ctx, params)
	assertDraining(t, "prepared A before publication", err)
	if sessions, listErr := restored.Sessions(ctx); listErr != nil || len(sessions) != 0 {
		t.Fatalf("prepared A has %d sessions, want zero: %v", len(sessions), listErr)
	}
	check := func(ctx context.Context, owner endpoint.GenerationSelection) error {
		peer, openErr := local.Open(ctx, local.Config{Dir: dir, Generation: owner.Generation})
		if openErr != nil {
			return openErr
		}
		return peer.Close()
	}
	if restoreErr := admission.RestoreBuilds(ctx, transition, version.BuildIdentity{}, version.BuildIdentity{}, check); restoreErr != nil {
		t.Fatalf("verified rollback to a retired helper: %v", restoreErr)
	}
	_, err = current.Spawn(ctx, params)
	assertDraining(t, "C after the cold rollback", err)
	assertOriginalGenerationSession(t, ctx, "C after the cold rollback", current, cShell)
	assertGenerationPTY(t, ctx, "C-after-cold-rollback", current, cShell)
	newShell := spawnInGeneration(t, ctx, restored, params, a.Generation)
	if err = restored.CloseSession(ctx, newShell.HostSessionID); err != nil {
		t.Fatal(err)
	}
	var absence error
	waittest.WaitForTimeoutDetail(t, "A retires again before journal reconciliation", 5*time.Second, func() string {
		return fmt.Sprint(absence)
	}, func() bool {
		conn, dialErr := endpoint.Dial(ctx, dir, a.Generation)
		if conn != nil {
			_ = conn.Close()
		}
		absence = dialErr
		return errors.Is(dialErr, endpoint.ErrNoEndpoint)
	})
	if replayErr := admission.RestoreBuilds(ctx, transition, version.BuildIdentity{}, version.BuildIdentity{}, check); !errors.Is(replayErr, endpoint.ErrNoEndpoint) {
		t.Fatalf("journal replay without a ready endpoint = %v, want no endpoint", replayErr)
	}
	resumed, err := local.PrepareRollback(ctx, cfg)
	if err != nil {
		t.Fatalf("prepare the endpoint again for journal replay: %v", err)
	}
	t.Cleanup(func() { _ = resumed.Close() })
	if replayErr := admission.RestoreBuilds(ctx, transition, version.BuildIdentity{}, version.BuildIdentity{}, check); replayErr != nil {
		t.Fatalf("journal replay after readiness: %v", replayErr)
	}
	reopened := spawnInGeneration(t, ctx, resumed, params, a.Generation)
	if err = resumed.CloseSession(ctx, reopened.HostSessionID); err != nil {
		t.Fatal(err)
	}
}

func buildReleaseVariant(t *testing.T, flags ...string) local.Installed {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "nocx-helper")
	hash, err := buildHelperBinary(t, binary, flags...)
	if err != nil {
		t.Fatal(err)
	}
	return local.Installed{Binary: binary, Generation: hash}
}

func currentFromHelper(t *testing.T, ctx context.Context, home, binary string) endpoint.GenerationSelection {
	t.Helper()
	cmd := exec.CommandContext(ctx, binary, endpoint.CurrentGenerationCommand) //nolint:gosec // The executable was built by the test.
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("resolve current generation on host: %v", err)
	}
	var entry endpoint.GenerationSelection
	if err := json.Unmarshal(out, &entry); err != nil {
		t.Fatal(err)
	}
	return entry
}
