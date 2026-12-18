//go:build linux || darwin

package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	helperproto "github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/version"
)

// TestLocalOpenerResolvesSelectedEndpointAfterVerifiedRollback exercises the ALX-4522
// client-boundary contract: after a verified rollback C -> A changes the host's
// selected generation in GenerationLockDir to A (before ReportHealthy), ordinary
// new tab opens and Duplicate through app.Transport must resolve the selected
// owner A from GenerationAdmission rather than the app's own installed hash C.
func TestLocalOpenerResolvesSelectedEndpointAfterVerifiedRollback(t *testing.T) {
	oldBinary := filepath.Join(t.TempDir(), "nocx-helper")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-buildid=alx4522-rollback-A", "-o", oldBinary, "../../cmd/nocx-helper")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build previous helper A: %v\n%s", err, out)
	}
	oldBytes, err := os.ReadFile(oldBinary)
	if err != nil {
		t.Fatal(err)
	}
	oldArtifact, err := packArtifacts(oldBytes)
	if err != nil {
		t.Fatal(err)
	}

	app := newLocalPaneApp(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := endpoint.Dir(home)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// 1. Install and start A with a live shell.
	a, err := helperlocal.Install(ctx, oldArtifact, home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { endTheDaemon(t, a.Binary) })
	aPeer, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir: dir, Generation: a.Generation, Binary: a.Binary,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = aPeer.Close() })
	sourceDir := filepath.Join(home, "dup-source")
	if mkdirErr := os.Mkdir(sourceDir, 0o700); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	aSession, err := aPeer.Spawn(ctx, helperproto.SpawnParams{Cwd: sourceDir, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Open a pane through app (installed generation C) so C becomes active and owns a live shell.
	cGen := app.localHelper.installed.Generation
	cOpen, err := app.Transport.OpenSession(ctx, transport.OpenSpec{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open initial session on C: %v", err)
	}
	t.Cleanup(func() { _ = cOpen.Session.Close() })
	if cOpen.Hosted == nil || cOpen.Hosted.Generation != string(cGen) {
		t.Fatalf("initial open generation = %+v, want C %s", cOpen.Hosted, cGen)
	}

	// 3. Verified rollback C -> A in GenerationLockDir while both A and C have live shells.
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	tx := endpoint.GenerationRollback{Transaction: "alx4522-verified-rollback", Expected: cGen, Restored: a.Generation}
	verifyReady := func(checkCtx context.Context, owner endpoint.GenerationSelection) error {
		peer, openErr := helperlocal.Open(checkCtx, helperlocal.Config{Dir: dir, Generation: owner.Generation})
		if openErr != nil {
			return openErr
		}
		return peer.Close()
	}
	if err := admission.RestoreBuilds(ctx, tx, version.BuildIdentity{}, version.BuildIdentity{}, verifyReady); err != nil {
		t.Fatalf("verified rollback C -> A: %v", err)
	}

	// 4. Both a fresh open and a Duplicate must resolve the currently selected owner A
	// from GenerationAdmission, not the stale app.localHelper.installed.Generation (C).
	for _, tc := range []struct {
		name string
		spec transport.OpenSpec
	}{
		{"fresh-open", transport.OpenSpec{Cols: 80, Rows: 24}},
		{"duplicate", transport.OpenSpec{Cols: 80, Rows: 24, Cwd: sourceDir}},
	} {
		opened, openErr := app.Transport.OpenSession(ctx, tc.spec)
		if openErr != nil {
			t.Fatalf("ALX-4522 boundary: %s after verified rollback C -> A failed instead of resolving selected owner A: %v", tc.name, openErr)
		}
		t.Cleanup(func() { _ = opened.Session.Close() })
		if opened.Hosted == nil || opened.Hosted.Generation != string(a.Generation) {
			t.Fatalf("ALX-4522 boundary: %s opened on %+v, want restored owner A %s", tc.name, opened.Hosted, a.Generation)
		}
	}

	if err := aPeer.CloseSession(ctx, aSession.HostSessionID); err != nil {
		t.Fatal(err)
	}
}
