package transport

import (
	"context"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/settings"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage"
)

func completionSettings(t *testing.T, mode string) *settings.Registry {
	t.Helper()
	reg := settings.New(storage.NewDocumentStore(t.TempDir()), &fakeSecretStore{})
	if err := reg.SetSelect(settings.TerminalCompletionMode, mode); err != nil {
		t.Fatal(err)
	}
	return reg
}

// A Plain SSH session is a system `ssh` process nocx did not author, so no
// transport will ever prove its shell: there is no hello, no lifecycle lane and
// no launch-time answer the helper can report. "Conventional by design" is
// therefore the axis's own answer from the first frame, and the transport must
// say so by NOT registering the session at all — See
// registerOpenedIntegration's own comment.
//
// The defect this test was written for (nocx-sd82y, nightly 202612100456): the
// session reached the remote branch because `cfg.Remote == nil` while
// Kind() == KindRemote, integrationModeForAck(nil) answered `auto`, and the
// open registered it `starting` with a 10 s startup bound. The renderer held
// the grid behind "Checking this shell…" over a live Password: prompt until
// expireIntegrationStartup degraded it to handshake-timeout. On macOS
// (mac-mini, 2026-12-10 09:28) that was exactly ten seconds per open.
func TestOpenPlainSSHNeverEntersTheIntegrationAxis(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	helperID := session.ID("0123456789abcdef0123456789abcf0")
	opener := &helperOpenTestOpener{reg: reg, id: helperID, onOpen: func(cfg session.Config) {
		if cfg.ShellInput {
			t.Error("Plain SSH was routed through the completion preference")
		}
	}}
	ws := newSSHTestServer(logger, reg,
		WithProfileResolver(&fakeResolver{
			resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
				t.Error("a plain route asked the enhanced resolver")
				return "", nil, nil
			},
		}),
		WithHelperSessionOpener(opener),
		WithSettingsRegistry(completionSettings(t, "shell")),
	)
	// The shape internal/connection/resolve.go hands the open for a destination
	// that needs system ssh: no enhanced route at all, a system-ssh launch and
	// its reason. internal/app deliberately reports no integration status for
	// that carrier, which is what the opener below returns.
	ws.SetSSHOpenPreparer(func(_ context.Context, spec OpenSpec) (SSHOpenPlan, error) {
		return SSHOpenPlan{
			Host: spec.ProfileID, ProfileID: spec.ProfileID,
			Plain:       &proto.PlainSSHLaunch{Alias: spec.ProfileID, User: "dev", Port: 22},
			PlainReason: "identity-agent",
		}, nil
	})
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "vm-agents", "cols": 80, "rows": 24, "paneId": helperOpenPane,
	})
	var opened struct {
		SessionID         string `json:"sessionId"`
		AwaitsIntegration bool   `json:"awaitsIntegration"`
	}
	decodeJSONRPCResult(t, resp, &opened)
	if opened.SessionID != string(helperID) {
		t.Fatalf("open sessionId = %q, want the helper-minted %q", opened.SessionID, helperID)
	}
	if opened.AwaitsIntegration {
		t.Fatal("awaitsIntegration = true, want false: a Plain SSH session can never be proven by a transport, so no fact is coming")
	}

	// The ack's promise, checked against the axis itself: nothing registered
	// means nothing will ever be emitted, and no 10 s bound is ticking.
	ws.integrationMu.Lock()
	entry, registered := ws.integrations[helperID]
	_, bounded := ws.integrationStartupBounds[helperID]
	ws.integrationMu.Unlock()
	if registered {
		t.Errorf("Plain SSH registered on the integration axis (status %q): the pane is held behind a start screen for a shell that already works", entry.status)
	}
	if bounded {
		t.Error("Plain SSH armed a startup bound: ten seconds later the panel learns nothing new, it only stops waiting")
	}

	// A bounded wait that finds nothing is how an absence is checked on a
	// socket that would otherwise wait forever for a frame nobody sends.
	deadline := time.Now().Add(200 * time.Millisecond)
	if msg, err := awaitFrame(conn, deadline, isNotification("session.integrationChanged")); err == nil {
		t.Errorf("received session.integrationChanged for a Plain SSH session that never entered the axis: %s", msg)
	}
}

func TestShellCompletionAppliesOnlyToInteractiveSSHOpen(t *testing.T) {
	for _, interactive := range []bool{true, false} {
		name := "worker"
		if interactive {
			name = "interactive"
		}
		t.Run(name, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			sessions := newRegWithStub(logger)
			id := session.ID("0123456789abcdef0123456789abcfee")
			ws := newSSHTestServer(logger, sessions,
				WithSettingsRegistry(completionSettings(t, "shell")),
				WithHelperSessionOpener(&helperOpenTestOpener{reg: sessions, id: id}),
				WithProfileResolver(&fakeResolver{
					resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
						return "remote.example", &ssh.ConnectConfig{User: "alice", IntegrationMode: "script"}, nil
					},
				}),
			)
			if err := ws.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ws.Stop(ctx) }()
			if interactive {
				conn := connectWS(t, ws)
				defer func() { _ = conn.Close() }()
				var opened openResult
				decodeJSONRPCResult(t, jsonrpcCall(t, conn, "open", map[string]any{
					"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": helperOpenPane,
				}), &opened)
				if opened.SessionID != string(id) || opened.AwaitsIntegration || opened.IntegrationMode != "script" {
					t.Fatalf("Shell mode must open the helper's terminal with its SSH policy intact: %+v", opened)
				}
				return
			}
			opened, err := ws.OpenSession(ctx, OpenSpec{Kind: "ssh", ProfileID: "p", Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			if opened.Session.ID() != id || !ws.sessionAwaitsIntegration(id) {
				t.Fatal("the worker's SSH shell must still wait for integration")
			}
		})
	}
}

// The pair the fix must not break: an enhanced remote ssh session whose opener
// reported nothing still enters the axis as `starting`, because a transport
// (the helper's hello, then the lifecycle lane) is going to answer for it. The
// cutoff is Plain SSH's own fact, not "the opener said nothing".
func TestOpenHostedSSHStillEntersTheIntegrationAxis(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	helperID := session.ID("0123456789abcdef0123456789abcf1")
	opener := &helperOpenTestOpener{reg: reg, id: helperID}
	ws := newSSHTestServer(logger, reg,
		WithProfileResolver(&fakeResolver{
			resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
				return "remote.example", &ssh.ConnectConfig{User: "alice"}, nil
			},
		}),
		WithHelperSessionOpener(opener),
	)
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()

	resp := jsonrpcCall(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "p", "cols": 80, "rows": 24, "paneId": helperOpenPane,
	})
	var opened struct {
		SessionID         string `json:"sessionId"`
		AwaitsIntegration bool   `json:"awaitsIntegration"`
	}
	decodeJSONRPCResult(t, resp, &opened)
	if opened.SessionID != string(helperID) {
		t.Fatalf("open sessionId = %q, want the helper-minted %q", opened.SessionID, helperID)
	}
	if !opened.AwaitsIntegration {
		t.Fatal("awaitsIntegration = false, want true: an enhanced remote session with no launch-time refusal is still starting")
	}
	ws.integrationMu.Lock()
	entry, registered := ws.integrations[helperID]
	_, bounded := ws.integrationStartupBounds[helperID]
	ws.integrationMu.Unlock()
	if !registered || entry.status != IntegrationStarting {
		t.Fatalf("enhanced remote session axis entry = %+v (registered %v), want status %q", entry, registered, IntegrationStarting)
	}
	if !bounded {
		t.Error("enhanced remote session has no startup bound: the honest starting interval would never end")
	}
}
