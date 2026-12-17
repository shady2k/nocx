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
)

func TestLocalOpenerUsesTheInstalledGenerationForNewAndDuplicateTabs(t *testing.T) {
	oldBinary := filepath.Join(t.TempDir(), "nocx-helper")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-buildid=previous-generation", "-o", oldBinary, "../../cmd/nocx-helper")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build previous helper: %v\n%s", err, out)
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
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	old, err := helperlocal.Install(ctx, oldArtifact, home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { endTheDaemon(t, old.Binary) })
	oldPeer, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir: endpoint.Dir(home), Generation: old.Generation, Binary: old.Binary,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = oldPeer.Close() })
	sourceDir := filepath.Join(home, "source")
	if mkdirErr := os.Mkdir(sourceDir, 0o700); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	source, err := oldPeer.Spawn(ctx, helperproto.SpawnParams{Cwd: sourceDir, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}

	current := app.localHelper.installed.Generation
	for i, spec := range []transport.OpenSpec{
		{Cols: 80, Rows: 24},
		// The local Duplicate action carries the source tab's verified cwd
		// through this same opener. It sends no old-generation binding.
		{Cols: 80, Rows: 24, Cwd: sourceDir},
	} {
		result, openErr := app.Transport.OpenSession(ctx, spec)
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() { _ = result.Session.Close() })
		if result.Hosted == nil || result.Hosted.Generation != string(current) {
			t.Fatalf("opening a new pane with cwd %q did not choose current generation %s", spec.Cwd, current)
		}
		if i == 0 {
			// Lose the coordinator's current helper carrier before Duplicate.
			// The source remains on its original daemon with its original id.
			carrier, _, connectErr := app.localHelper.connect(ctx)
			if connectErr != nil {
				t.Fatal(connectErr)
			}
			if closeErr := carrier.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
		}
	}
	oldSessions, err := oldPeer.Sessions(ctx)
	if err != nil || len(oldSessions) != 1 || oldSessions[0].HostSessionID != source.HostSessionID {
		t.Fatalf("old helper inventory after both opens = %+v, %v", oldSessions, err)
	}
	currentPeer, err := helperlocal.Open(ctx, helperlocal.Config{Dir: endpoint.Dir(home), Generation: current})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = currentPeer.Close() }()
	currentSessions, err := currentPeer.Sessions(ctx)
	if err != nil || len(currentSessions) != 2 {
		t.Fatalf("current helper sessions = %d, %v, want one fresh and one duplicate", len(currentSessions), err)
	}
	first, second := currentSessions[0].Launch, currentSessions[1].Launch
	if (first == nil || first.Cwd != sourceDir) && (second == nil || second.Cwd != sourceDir) {
		t.Fatalf("no shell on the current helper inherited the source directory %q", sourceDir)
	}
	if err := oldPeer.CloseSession(ctx, source.HostSessionID); err != nil {
		t.Fatal(err)
	}
}
