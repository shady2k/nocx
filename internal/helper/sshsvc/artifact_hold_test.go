//go:build nocx_local_ssh

package sshsvc_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
)

// TestLocalArtifactSSHSurvivesIdle exercises the actual local helper binary.
// NOCX_SSH_HOLD_ARTIFACT names the decompressed make helper-local artifact.
func TestLocalArtifactSSHSurvivesIdle(t *testing.T) {
	bin := os.Getenv("NOCX_SSH_HOLD_ARTIFACT")
	if bin == "" {
		t.Skip("set NOCX_SSH_HOLD_ARTIFACT to the local helper artifact")
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	generation := proto.GenerationID(hex.EncodeToString(hash[:]))
	home := helperAccount(t)
	localHelper := runHelperDaemon(t, bin, home, generation)
	raw, err := endpoint.Dial(t.Context(), endpoint.Dir(home), generation)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, "pw", newSigner(t))
	coord := &coordinator{password: "pw", verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint()}
	local, err := client.Dial(t.Context(), client.Config{Exec: client.NewSocketConn(raw), ExpectHash: string(generation), Reverse: coord.registry()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close() }()
	remoteBin, remoteGen := builtHelperBinary(t)
	remoteHome := helperAccount(t)
	runHelperDaemon(t, remoteBin, remoteHome, remoteGen)
	f.execRun = true
	f.execEnv = []string{"HOME=" + remoteHome}
	params := laneParams(t, f)
	params.Machine.Dir = filepath.Dir(remoteBin)
	params.Generation = remoteGen
	lane, err := local.OpenLane(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lane.Close() }()
	remote, err := client.Dial(t.Context(), client.Config{Exec: lane, ExpectHash: string(remoteGen)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remote.Close() }()
	_, err = remote.Spawn(t.Context(), proto.SpawnParams{Cwd: "/", Cols: 80, Rows: 24, IdempotencyKey: "remote-hold-pty"})
	if err != nil {
		t.Fatal(err)
	}
	switch os.Getenv("NOCX_SSH_HOLD_CASE") {
	case "release-exit":
		// A local pane has been owned, so the last SSH release drains the
		// helper once no other work remains.
		pty, spawnErr := local.Spawn(t.Context(), proto.SpawnParams{Cwd: "/", Cols: 80, Rows: 24, IdempotencyKey: "ssh-hold-pty"})
		if spawnErr != nil {
			t.Fatal(spawnErr)
		}
		if closeErr := local.CloseSession(t.Context(), pty.HostSessionID); closeErr != nil {
			t.Fatal(closeErr)
		}
		if stopErr := local.StopDaemon(t.Context()); stopErr == nil {
			t.Fatal("stop accepted while the SSH lane is live")
		}
		if closeErr := remote.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if closeErr := lane.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		waitHelperExit(t, localHelper, 30*time.Second)
		return
	case "release-exit-silent":
		// No local pane was ever owned: releasing the last SSH work resumes
		// ConnectedIdleGrace and the bound silent client does not pin the helper.
		if closeErr := remote.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if closeErr := lane.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		waitHelperExit(t, localHelper, 150*time.Second)
		return
	}
	if os.Getenv("NOCX_SSH_HOLD_CASE") == "stop" {
		if stopErr := local.StopDaemon(t.Context()); stopErr == nil {
			t.Fatal("stop accepted during live SSH lane")
		}
		return
	}
	if os.Getenv("NOCX_SSH_HOLD_CASE") != "last-pty" {
		select {
		case <-time.After(125 * time.Second):
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		if _, sessionErr := remote.Sessions(t.Context()); sessionErr != nil {
			t.Fatalf("SSH lane stopped after idle grace: %v", sessionErr)
		}
	}
	pty, err := local.Spawn(t.Context(), proto.SpawnParams{Cwd: "/", Cols: 80, Rows: 24, IdempotencyKey: "ssh-hold-pty"})
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := local.CloseSession(t.Context(), pty.HostSessionID); closeErr != nil {
		t.Fatal(closeErr)
	}
	if stopErr := local.StopDaemon(t.Context()); stopErr == nil {
		t.Fatal("stop accepted after closing last local PTY")
	}
	lane2, err := local.OpenLane(context.Background(), params)
	if err != nil {
		t.Fatalf("second lane after PTY close: %v", err)
	}
	if err := lane2.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Sessions(t.Context()); err != nil {
		t.Fatalf("original lane failed after PTY close: %v", err)
	}
	if err := remote.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitHelperExit(t *testing.T, helper *helperProcess, timeout time.Duration) {
	t.Helper()
	select {
	case <-helper.done:
		if helper.err != nil {
			t.Fatalf("the helper exited with an error: %v", helper.err)
		}
	case <-time.After(timeout):
		t.Fatal("the built helper did not exit after the last SSH release")
	}
}
