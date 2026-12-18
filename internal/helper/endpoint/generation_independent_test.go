//go:build linux || darwin

package endpoint_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/version"
)

type rawSelectionRecord struct {
	Current  endpoint.GenerationSelection   `json:"current"`
	Previous []endpoint.GenerationSelection `json:"previous"`
	Rollback *endpoint.GenerationRollback   `json:"rollback"`
}

func readSelectionRecord(t *testing.T, dir string) (string, rawSelectionRecord) {
	t.Helper()
	lockDir, err := deploy.GenerationLockDir(dir)
	if err != nil {
		t.Fatalf("resolve generation lock dir: %v", err)
	}
	entries, err := os.ReadDir(lockDir)
	if err != nil {
		t.Fatalf("read generation lock dir: %v", err)
	}
	var docFiles []string
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		docFiles = append(docFiles, entry.Name())
	}
	if len(docFiles) != 1 {
		t.Fatalf("selection documents in %s = %v, want exactly 1 document per host/account scope", lockDir, docFiles)
	}
	docPath := filepath.Join(lockDir, docFiles[0])
	data, err := os.ReadFile(docPath) //nolint:gosec // test-owned lock directory
	if err != nil {
		t.Fatalf("read selection document %s: %v", docPath, err)
	}
	var rec rawSelectionRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decode selection document %s: %v", docPath, err)
	}
	return docPath, rec
}

func testGenID(fill string) proto.GenerationID {
	return proto.GenerationID(strings.Repeat(fill, 64))
}

func TestGenerationSelectionRecordContractInLockDir(t *testing.T) {
	ctx := t.Context()
	dir := endpoint.Dir(helperHome(t))
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}

	r1 := version.BuildIdentity{Commit: strings.Repeat("1", 40), BuiltAt: "2026-12-17T10:00:00Z"}
	r2 := version.BuildIdentity{Commit: strings.Repeat("2", 40), BuiltAt: "2026-12-17T11:00:00Z"}
	r3 := version.BuildIdentity{Commit: strings.Repeat("3", 40), BuiltAt: "2026-12-17T12:00:00Z"}
	r4 := version.BuildIdentity{Commit: strings.Repeat("4", 40), BuiltAt: "2026-12-17T13:00:00Z"}

	a := endpoint.GenerationSelection{Generation: testGenID("a"), Release: r1, SSH: true}
	aDeployable := endpoint.GenerationSelection{Generation: testGenID("1"), Release: r1, SSH: false}
	b := endpoint.GenerationSelection{Generation: testGenID("b"), Release: r2, SSH: true}
	bDeployable := endpoint.GenerationSelection{Generation: testGenID("2"), Release: r2, SSH: false}
	c := endpoint.GenerationSelection{Generation: testGenID("c"), Release: r3, SSH: true}
	d := endpoint.GenerationSelection{Generation: testGenID("d"), Release: r4, SSH: true}

	okBind := func() error { return nil }
	bindErr := errors.New("simulated bind failure")

	if err = admission.Activate(ctx, a, okBind); err != nil {
		t.Fatalf("activate A: %v", err)
	}

	// Rejected candidates must never enter previous or alter current.
	if err = admission.Activate(ctx, aDeployable, okBind); !errors.Is(err, endpoint.ErrPreferredGeneration) {
		t.Fatalf("same-release deployable after local = %v, want ErrPreferredGeneration", err)
	}
	if err = admission.Activate(ctx, bDeployable, okBind); !errors.Is(err, endpoint.ErrSSHGenerationRequired) {
		t.Fatalf("later-release deployable after SSH owner = %v, want ErrSSHGenerationRequired", err)
	}
	if err = admission.Activate(ctx, b, func() error { return bindErr }); !errors.Is(err, bindErr) {
		t.Fatalf("failed bind for B = %v, want bindErr", err)
	}

	_, rec := readSelectionRecord(t, dir)
	if rec.Current != a || len(rec.Previous) != 0 || rec.Rollback != nil {
		t.Fatalf("record after rejected candidates = %+v, want current=A, previous=[], rollback=nil", rec)
	}

	if err = admission.Activate(ctx, b, okBind); err != nil {
		t.Fatalf("activate B: %v", err)
	}
	// Ordinary restart of superseded A must fail without duplicating A in previous.
	if err = admission.Activate(ctx, a, okBind); !errors.Is(err, endpoint.ErrSupersededGeneration) {
		t.Fatalf("ordinary restart of A = %v, want ErrSupersededGeneration", err)
	}
	if err = admission.Activate(ctx, c, okBind); err != nil {
		t.Fatalf("activate C: %v", err)
	}

	_, rec = readSelectionRecord(t, dir)
	if rec.Current != c {
		t.Fatalf("current = %+v, want C %+v", rec.Current, c)
	}
	if len(rec.Previous) != 2 || rec.Previous[0] != a || rec.Previous[1] != b {
		t.Fatalf("previous = %+v, want exact unique superseded owners [A, B]", rec.Previous)
	}
	if rec.Rollback != nil {
		t.Fatalf("rollback before any restore = %+v, want nil", rec.Rollback)
	}

	// Confirmed rollback C -> A swaps current and restored in place and records the exact triple.
	tx1 := endpoint.GenerationRollback{Transaction: "tx-rollback-1", Expected: c.Generation, Restored: a.Generation}
	readyOK := func(context.Context, endpoint.GenerationSelection) error { return nil }
	if err = admission.RestoreBuilds(ctx, tx1, c.Release, a.Release, readyOK); err != nil {
		t.Fatalf("restore C -> A: %v", err)
	}
	_, rec = readSelectionRecord(t, dir)
	if rec.Current != a {
		t.Fatalf("current after restore = %+v, want A %+v", rec.Current, a)
	}
	if rec.Rollback == nil || *rec.Rollback != tx1 {
		t.Fatalf("rollback record = %+v, want %+v", rec.Rollback, tx1)
	}
	if len(rec.Previous) != 2 || rec.Previous[0] != c || rec.Previous[1] != b {
		t.Fatalf("previous after restore = %+v, want C swapped into A's slot [C, B]", rec.Previous)
	}

	// Replay succeeds only when the full triple matches and current is restored.
	if err = admission.RestoreBuilds(ctx, tx1, c.Release, a.Release, readyOK); err != nil {
		t.Fatalf("exact triple replay = %v, want nil", err)
	}
	for _, mismatch := range []struct {
		name string
		tx   endpoint.GenerationRollback
	}{
		{"different-txid", endpoint.GenerationRollback{Transaction: "tx-other", Expected: c.Generation, Restored: a.Generation}},
		{"different-expected", endpoint.GenerationRollback{Transaction: tx1.Transaction, Expected: b.Generation, Restored: a.Generation}},
		{"different-restored", endpoint.GenerationRollback{Transaction: tx1.Transaction, Expected: c.Generation, Restored: b.Generation}},
	} {
		if err = admission.RestoreBuilds(ctx, mismatch.tx, version.BuildIdentity{}, version.BuildIdentity{}, readyOK); !errors.Is(err, endpoint.ErrGenerationChanged) {
			t.Fatalf("replay with %s = %v, want ErrGenerationChanged", mismatch.name, err)
		}
	}

	// Once a third owner D activates, stale rollback transactions must be rejected without calling verifyReady.
	if err = admission.Activate(ctx, d, okBind); err != nil {
		t.Fatalf("activate D: %v", err)
	}
	verifyCalled := false
	err = admission.RestoreBuilds(ctx, tx1, c.Release, a.Release, func(context.Context, endpoint.GenerationSelection) error {
		verifyCalled = true
		return nil
	})
	if !errors.Is(err, endpoint.ErrGenerationChanged) {
		t.Fatalf("stale rollback after D activated = %v, want ErrGenerationChanged", err)
	}
	if verifyCalled {
		t.Fatal("stale rollback called verifyReady even though current owner already changed to D")
	}
	current, err := admission.Current(ctx)
	if err != nil || current != d {
		t.Fatalf("current after stale rollback = %+v, %v; want D intact", current, err)
	}
}

func TestRestoreReplayStillVerifiesReadinessAfterInterruption(t *testing.T) {
	ctx := t.Context()
	dir := endpoint.Dir(helperHome(t))
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}

	r1 := version.BuildIdentity{Commit: strings.Repeat("1", 40), BuiltAt: "2026-12-17T10:00:00Z"}
	r2 := version.BuildIdentity{Commit: strings.Repeat("2", 40), BuiltAt: "2026-12-17T11:00:00Z"}
	a := endpoint.GenerationSelection{Generation: testGenID("a"), Release: r1, SSH: true}
	c := endpoint.GenerationSelection{Generation: testGenID("c"), Release: r2, SSH: true}
	okBind := func() error { return nil }

	if err := admission.Activate(ctx, a, okBind); err != nil {
		t.Fatal(err)
	}
	if err := admission.Activate(ctx, c, okBind); err != nil {
		t.Fatal(err)
	}

	tx := endpoint.GenerationRollback{Transaction: "tx-interrupted-after-publish", Expected: c.Generation, Restored: a.Generation}
	if err := admission.RestoreBuilds(ctx, tx, c.Release, a.Release, func(context.Context, endpoint.GenerationSelection) error { return nil }); err != nil {
		t.Fatalf("initial restore: %v", err)
	}

	// Simulate process interruption after selection publication and before journal cleanup:
	// the replay MUST re-verify readiness of the restored endpoint before succeeding.
	errNotReady := errors.New("restored endpoint is not ready on replay")
	verifyCalls := 0
	replayErr := admission.RestoreBuilds(ctx, tx, c.Release, a.Release, func(_ context.Context, owner endpoint.GenerationSelection) error {
		verifyCalls++
		if owner.Generation != a.Generation {
			t.Errorf("verifyReady owner = %s, want %s", owner.Generation, a.Generation)
		}
		return errNotReady
	})
	if verifyCalls == 0 {
		t.Fatalf("replay of already-published Restore skipped verifyReady and returned %v; ADR 8dj14q1a requires verifying readiness before journal deletion", replayErr)
	}
	if !errors.Is(replayErr, errNotReady) {
		t.Fatalf("replay with failing readiness = %v, want %v", replayErr, errNotReady)
	}
}

func TestSameHelperBytesAcrossReleasesUpdatesReleaseIdentityWithoutProcessSwap(t *testing.T) {
	t.Run("admission-store", func(t *testing.T) {
		ctx := t.Context()
		dir := endpoint.Dir(helperHome(t))
		admission, err := endpoint.OpenGenerationAdmission(dir)
		if err != nil {
			t.Fatal(err)
		}

		sameHash := testGenID("e")
		r1 := version.BuildIdentity{Commit: strings.Repeat("1", 40), BuiltAt: "2026-12-17T10:00:00Z"}
		r2 := version.BuildIdentity{Commit: strings.Repeat("2", 40), BuiltAt: "2026-12-17T11:00:00Z"}

		first := endpoint.GenerationSelection{Generation: sameHash, Release: r1, SSH: true}
		second := endpoint.GenerationSelection{Generation: sameHash, Release: r2, SSH: true}

		if err = admission.Activate(ctx, first, func() error { return nil }); err != nil {
			t.Fatalf("activate R1: %v", err)
		}
		if err = admission.Activate(ctx, second, func() error { return nil }); err != nil {
			t.Fatalf("activate R2 with identical helper bytes: %v", err)
		}

		// Restore must never be invoked with equal hashes; confirm the contract rejects it.
		equalTx := endpoint.GenerationRollback{Transaction: "tx-equal-hash", Expected: sameHash, Restored: sameHash}
		if err = admission.RestoreBuilds(ctx, equalTx, r2, r1, func(context.Context, endpoint.GenerationSelection) error { return nil }); err == nil {
			t.Fatal("RestoreBuilds accepted equal expected/restored hashes, want rejection")
		}

		current, err := admission.Current(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if current.Release != r2 {
			t.Fatalf("current release after activating R2 with identical helper bytes = %+v, want %+v (early bind kept stale R1)", current.Release, r2)
		}
		_, rec := readSelectionRecord(t, dir)
		if len(rec.Previous) != 0 {
			t.Fatalf("previous = %+v, want empty when same helper bytes serve R2", rec.Previous)
		}
	})

	t.Run("live-helper-process", func(t *testing.T) {
		source := buildReleaseVariant(t, "-ldflags=-buildid=reused-bytes")
		home := helperHome(t)
		dir := endpoint.Dir(home)
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()

		installed := installGenerationBuild(t, home, source)
		params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}
		r1Args := []string{"-release-commit", strings.Repeat("1", 40), "-release-built-at", "2026-12-17T10:00:00Z"}
		r2Args := []string{"-release-commit", strings.Repeat("2", 40), "-release-built-at", "2026-12-17T11:00:00Z"}

		startGenerationProcess(t, ctx, home, installed, r1Args...)
		peer := openGenerationPeer(t, ctx, dir, installed)
		original := spawnInGeneration(t, ctx, peer, params, installed.Generation)

		// Starting the next release with identical helper bytes must keep the live process
		// and its shell intact while updating the published BuildIdentity to R2.
		r2Start := startGenerationProcess(t, ctx, home, installed, r2Args...)
		if err := waitGenerationExit(t, ctx, r2Start); err != nil {
			t.Fatalf("second release start with same helper bytes exited with %v, want clean reuse (exit 0)", err)
		}

		assertOriginalGenerationSession(t, ctx, "same-bytes-R2", peer, original)
		assertGenerationPTY(t, ctx, "same-bytes-R2", peer, original)

		selected := currentFromHelper(t, ctx, home, installed.Binary)
		if selected.Generation != installed.Generation {
			t.Fatalf("current generation = %s, want %s", selected.Generation, installed.Generation)
		}
		if selected.Release.Commit != r2Args[1] || selected.Release.BuiltAt != r2Args[3] {
			t.Fatalf("current release after R2 reused identical helper bytes = %+v, want R2 (%s, %s)", selected.Release, r2Args[1], r2Args[3])
		}
	})
}

func TestVerifiedRollbackWhenPreviousHelperAlreadyExited(t *testing.T) {
	aSource := buildReleaseVariant(t, "-ldflags=-buildid=coord-rollback-A")
	cSource := buildReleaseVariant(t, "-ldflags=-buildid=coord-rollback-C")
	home := helperHome(t)
	t.Setenv("HOME", home)
	dir := endpoint.Dir(home)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	a := installGenerationBuild(t, home, aSource)
	c := installGenerationBuild(t, home, cSource)
	params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}

	aProc := startGenerationProcess(t, ctx, home, a)
	aPeer := openGenerationPeer(t, ctx, dir, a)
	aSession := spawnInGeneration(t, ctx, aPeer, params, a.Generation)
	assertGenerationPTY(t, ctx, "A-initial", aPeer, aSession)

	startGenerationProcess(t, ctx, home, c)
	cPeer := openGenerationPeer(t, ctx, dir, c)
	cSession := spawnInGeneration(t, ctx, cPeer, params, c.Generation)
	assertGenerationPTY(t, ctx, "C-initial", cPeer, cSession)

	// Close A's last session and wait for A to exit cleanly.
	if err := aPeer.CloseSession(ctx, aSession.HostSessionID); err != nil {
		t.Fatalf("close A's last session: %v", err)
	}
	if err := waitGenerationExit(t, ctx, aProc); err != nil {
		t.Fatalf("A did not exit cleanly after its last session closed: %v", err)
	}

	// Ordinary restart of exited A must fail with exit 1 and must not return admission.
	unconfirmed := startGenerationProcess(t, ctx, home, a)
	var exitErr *exec.ExitError
	if err := waitGenerationExit(t, ctx, unconfirmed); !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("ordinary restart of exited superseded A = %v, want exit 1", err)
	}
	if sel := currentFromHelper(t, ctx, home, c.Binary); sel.Generation != c.Generation {
		t.Fatalf("current after unconfirmed restart of A = %s, want C %s", sel.Generation, c.Generation)
	}

	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Calling ordinary Activate (via local.Open with Binary) under Restore's exclusive lock
	// must never succeed or silently restore admission.
	deadlockCtx, deadlockCancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer deadlockCancel()
	badCheck := func(checkCtx context.Context, owner endpoint.GenerationSelection) error {
		peer, openErr := local.Open(checkCtx, local.Config{Dir: dir, Generation: owner.Generation, Binary: a.Binary})
		if openErr != nil {
			return openErr
		}
		return peer.Close()
	}
	badTx := endpoint.GenerationRollback{Transaction: "tx-bad-activate-under-lock", Expected: c.Generation, Restored: a.Generation}
	if restoreErr := admission.RestoreBuilds(deadlockCtx, badTx, version.BuildIdentity{}, version.BuildIdentity{}, badCheck); restoreErr == nil {
		t.Fatal("RestoreBuilds succeeded when verifyReady invoked ordinary local.Open(Binary)/Activate under the exclusive lock")
	}
	if sel := currentFromHelper(t, ctx, home, c.Binary); sel.Generation != c.Generation {
		t.Fatalf("current after failed lock-reentrant restore = %s, want C %s", sel.Generation, c.Generation)
	}
	assertGenerationPTY(t, ctx, "C-after-failed-restore", cPeer, cSession)

	// Verified rollback C -> A when A has already exited must prepare/verify A without
	// admitting new sessions before publication, then publish A while keeping C's PTY alive.
	standbyPeer, err := local.PrepareRollback(ctx, local.Config{Dir: dir, Generation: a.Generation, Binary: a.Binary})
	if err != nil {
		t.Fatalf("prepare standby A for rollback: %v", err)
	}
	defer func() { _ = standbyPeer.Close() }()
	_, err = standbyPeer.Spawn(ctx, params)
	assertDraining(t, "standby A Spawn before RestoreBuilds publication", err)
	if sel := currentFromHelper(t, ctx, home, c.Binary); sel.Generation != c.Generation {
		t.Fatalf("current after standby preparation before publication = %s, want C %s", sel.Generation, c.Generation)
	}

	tx := endpoint.GenerationRollback{Transaction: "tx-rollback-exited-A", Expected: c.Generation, Restored: a.Generation}
	checkReady := func(checkCtx context.Context, owner endpoint.GenerationSelection) error {
		peer, openErr := local.Open(checkCtx, local.Config{Dir: dir, Generation: owner.Generation})
		if openErr != nil {
			return openErr
		}
		return peer.Close()
	}
	if restoreErr := admission.RestoreBuilds(ctx, tx, version.BuildIdentity{}, version.BuildIdentity{}, checkReady); restoreErr != nil {
		// Verify C's PTY is still alive even when RestoreBuilds fails.
		assertGenerationPTY(t, ctx, "C-still-alive-on-restore-error", cPeer, cSession)
		t.Fatalf("verified rollback C -> A after A exited cleanly failed: %v (expected standby preparation and verified restore of A)", restoreErr)
	}

	if sel := currentFromHelper(t, ctx, home, a.Binary); sel.Generation != a.Generation {
		t.Fatalf("current after verified rollback = %s, want A %s", sel.Generation, a.Generation)
	}
	_, err = cPeer.Spawn(ctx, params)
	assertDraining(t, "C Spawn after rollback to exited A", err)
	assertOriginalGenerationSession(t, ctx, "C-after-rollback", cPeer, cSession)
	assertGenerationPTY(t, ctx, "C-after-rollback", cPeer, cSession)

	restoredPeer := openGenerationPeer(t, ctx, dir, a)
	spawnInGeneration(t, ctx, restoredPeer, params, a.Generation)
}

func TestBaselineRegressionAdmissionAndMixedHost(t *testing.T) {
	t.Run("ABC-open-channels-refuse-spawn-and-spawn-ssh", func(t *testing.T) {
		aSrc := buildReleaseVariant(t, "-ldflags=-buildid=reg-A")
		bSrc := buildReleaseVariant(t, "-ldflags=-buildid=reg-B")
		cSrc := buildReleaseVariant(t, "-ldflags=-buildid=reg-C")

		home := helperHome(t)
		dir := endpoint.Dir(home)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}

		a := installGenerationBuild(t, home, aSrc)
		b := installGenerationBuild(t, home, bSrc)
		c := installGenerationBuild(t, home, cSrc)

		aProc := startGenerationProcess(t, ctx, home, a)
		aPeer := openGenerationPeer(t, ctx, dir, a)
		aSess := spawnInGeneration(t, ctx, aPeer, params, a.Generation)

		bProc := startGenerationProcess(t, ctx, home, b)
		bBridge := openGenerationBridge(t, ctx, home, b.Binary, b.Generation)
		bSess := spawnInGeneration(t, ctx, bBridge, params, b.Generation)

		startGenerationProcess(t, ctx, home, c)
		cPeer := openGenerationPeer(t, ctx, dir, c)
		cSess := spawnInGeneration(t, ctx, cPeer, params, c.Generation)

		sshParams := proto.SSHSpawnParams{Destination: proto.SSHDestination{Host: "unused.invalid", Port: 22, User: "test"}}
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"A Spawn", func() error { _, e := aPeer.Spawn(ctx, params); return e }()},
			{"A SpawnSSH", func() error { _, e := aPeer.SpawnSSH(ctx, sshParams); return e }()},
			{"B bridge Spawn", func() error { _, e := bBridge.Spawn(ctx, params); return e }()},
			{"B bridge SpawnSSH", func() error { _, e := bBridge.SpawnSSH(ctx, sshParams); return e }()},
		} {
			assertDraining(t, tc.name, tc.err)
		}

		assertOriginalGenerationSession(t, ctx, "A", aPeer, aSess)
		assertOriginalGenerationSession(t, ctx, "B", bBridge, bSess)
		assertGenerationPTY(t, ctx, "A-reg", aPeer, aSess)
		assertGenerationPTY(t, ctx, "B-reg", bBridge, bSess)
		assertGenerationPTY(t, ctx, "C-reg", cPeer, cSess)

		// C accepts new sessions; closing A and B retires them cleanly.
		spawnInGeneration(t, ctx, cPeer, params, c.Generation)
		if err := aPeer.CloseSession(ctx, aSess.HostSessionID); err != nil {
			t.Fatal(err)
		}
		if err := waitGenerationExit(t, ctx, aProc); err != nil {
			t.Fatalf("A exit: %v", err)
		}
		if err := bBridge.CloseSession(ctx, bSess.HostSessionID); err != nil {
			t.Fatal(err)
		}
		if err := waitGenerationExit(t, ctx, bProc); err != nil {
			t.Fatalf("B exit: %v", err)
		}
	})

	t.Run("mixed-host-same-release-prefers-ssh-capable", func(t *testing.T) {
		localSrc := buildReleaseVariant(t, "-tags=nocx_local_ssh")
		deploySrc := buildReleaseVariant(t)

		for _, localFirst := range []bool{true, false} {
			orderName := "deployable-then-local"
			if localFirst {
				orderName = "local-then-deployable"
			}
			t.Run(orderName, func(t *testing.T) {
				home := helperHome(t)
				dir := endpoint.Dir(home)
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				defer cancel()
				params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}

				loc := installGenerationBuild(t, home, localSrc)
				dep := installGenerationBuild(t, home, deploySrc)
				relArgs := []string{"-release-commit", strings.Repeat("9", 40), "-release-built-at", "2026-12-17T15:00:00Z"}

				first, second := dep, loc
				if localFirst {
					first, second = loc, dep
				}
				startGenerationProcess(t, ctx, home, first, relArgs...)
				firstPeer := openGenerationPeer(t, ctx, dir, first)
				firstSess := spawnInGeneration(t, ctx, firstPeer, params, first.Generation)

				secondProc := startGenerationProcess(t, ctx, home, second, relArgs...)
				if localFirst {
					var exitErr *exec.ExitError
					if err := waitGenerationExit(t, ctx, secondProc); !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
						t.Fatalf("deployable variant did not yield to local SSH-capable variant: %v", err)
					}
				} else {
					openGenerationPeer(t, ctx, dir, second)
					_, err := firstPeer.Spawn(ctx, params)
					assertDraining(t, "displaced deployable variant", err)
				}

				selected := currentFromHelper(t, ctx, home, dep.Binary)
				if selected.Generation != loc.Generation || !selected.SSH || selected.Release.Commit != relArgs[1] {
					t.Fatalf("selected = %+v, want SSH-capable local build %s", selected, loc.Generation)
				}
				assertOriginalGenerationSession(t, ctx, orderName, firstPeer, firstSess)
				assertGenerationPTY(t, ctx, orderName, firstPeer, firstSess)

				locPeer := openGenerationPeer(t, ctx, dir, loc)
				spawnInGeneration(t, ctx, locPeer, params, loc.Generation)
			})
		}
	})
}
