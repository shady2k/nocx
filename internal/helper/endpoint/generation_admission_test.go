//go:build linux || darwin

package endpoint_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestSupersededHelpersRefuseSpawnsOnOpenConnections(t *testing.T) {
	home := helperHome(t)
	t.Setenv("SHELL", "/bin/sh")
	params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}
	type runningGeneration struct {
		name    string
		peer    *client.Client
		session client.SessionEntry
	}
	var older []runningGeneration
	// All three builds come from the source under test. A running binary
	// from before the admission change cannot acquire the new behavior.
	for _, name := range []string{"A", "B", "C"} {
		installed := installHelperGeneration(t, home, name)
		runHelper(t, installed.Binary, home, installed.Generation)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		peer, err := local.Open(ctx, local.Config{Dir: endpoint.Dir(home), Generation: installed.Generation})
		if err != nil {
			t.Fatalf("open generation %s: %v", name, err)
		}
		t.Cleanup(func() { _ = peer.Close() })
		local.RetireStale(ctx, home, installed)
		session, err := peer.Spawn(ctx, params)
		if err != nil {
			t.Fatalf("spawn on ready generation %s: %v", name, err)
		}
		if session.Launch == nil || session.Launch.Pid <= 0 {
			t.Fatalf("generation %s did not report a shell PID: %+v", name, session.Launch)
		}
		if name != "C" {
			older = append(older, runningGeneration{name: name, peer: peer, session: session})
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, old := range older {
		created, err := old.peer.Spawn(ctx, params)
		var refused *client.RefusalError
		if !errors.As(err, &refused) || refused.Code != proto.ErrCodeDraining {
			t.Errorf("generation %s accepted or failed a new spawn after C became ready: launch %+v, error %v, want explicit draining refusal",
				old.name, created.Launch, err)
		}
		entries, err := old.peer.Sessions(ctx)
		if err != nil {
			t.Errorf("list generation %s sessions through the original connection: %v", old.name, err)
			continue
		}
		if len(entries) != 1 {
			t.Errorf("generation %s has %d sessions after the refused spawn, want the original session only", old.name, len(entries))
			continue
		}
		entry := entries[0]
		if entry.HostSessionID != old.session.HostSessionID || entry.Launch == nil || entry.Launch.Pid != old.session.Launch.Pid || entry.Exit != nil {
			t.Errorf("generation %s lost the original shell: %+v", old.name, entry)
		}
	}
}

func installHelperGeneration(t *testing.T, home, name string) local.Installed {
	t.Helper()
	binary := filepath.Join(home, "build-"+name)
	generation, err := buildHelperBinary(t, binary, "-tags=nocx_local_ssh", "-ldflags=-buildid="+name)
	if err != nil {
		t.Fatalf("build generation %s: %v", name, err)
	}
	installed := deploy.InstalledPath(home, local.Platform(), string(generation))
	if err := os.MkdirAll(filepath.Dir(installed), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(binary, installed); err != nil {
		t.Fatal(err)
	}
	return local.Installed{Binary: installed, Generation: generation}
}
