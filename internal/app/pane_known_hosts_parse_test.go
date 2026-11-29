//go:build nocx_local_ssh

package app

// END-TO-END ACCEPTANCE FOR AN UNREADABLE OR MALFORMED known_hosts STORE
// (nocx-oalo1.7.1, ALX-2109).
//
// Proves both halves of the review through the real stack (in-process sshd,
// real helper sshsvc + sshconn + hostconn.Supervisor, real hostedOpeners +
// helperRegistry.openHoldingLease + localHelperOpener, real panedriver.Driver,
// real WSServer over a real WebSocket):
//
//  1. One Connect triggers AT MOST ONE SSH handshake (zero fallback re-dials
//     into holdConnection/publishForPane/spawn-ssh), ZERO auth attempts, and
//     ZERO host-key trust dialogs.
//  2. The real pane.connection notification delivered over the WebSocket
//     carries transport.state == "failed", cause == "known-hosts-invalid", and
//     transport.knownHosts naming the exact file path and (for a parse error)
//     the 1-based offending line, or omitting line (0) when the whole file
//     cannot be read.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestConnectWithInvalidKnownHostsFailsOnOneHandshakeAndPublishesFileAndLine(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(t *testing.T, khPath string, srv *pwSSHServer)
		wantLine int
	}{
		{
			name: "malformed line reports exact path and line 2",
			setup: func(t *testing.T, khPath string, srv *pwSSHServer) {
				t.Helper()
				valid := knownhosts.Line([]string{srv.addr}, srv.hostSigner.PublicKey())
				body := valid + "\ndb.example.com ssh-ed25519 not-base64!!\n"
				if writeErr := os.WriteFile(khPath, []byte(body), 0o600); writeErr != nil {
					t.Fatalf("write malformed known_hosts: %v", writeErr)
				}
			},
			wantLine: 2,
		},
		{
			name: "unreadable path reports exact path with no line",
			setup: func(t *testing.T, khPath string, _ *pwSSHServer) {
				t.Helper()
				// Replacing the file with a directory makes knownhosts.New fail
				// to read even when tests run as root inside a container.
				if rmErr := os.RemoveAll(khPath); rmErr != nil {
					t.Fatalf("remove known_hosts: %v", rmErr)
				}
				if mkdirErr := os.Mkdir(khPath, 0o700); mkdirErr != nil {
					t.Fatalf("mkdir known_hosts: %v", mkdirErr)
				}
			},
			wantLine: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const pane = "0190d3a0-1c2b-7def-8abc-012345678902"
			srv := startPasswordSFTPSSHServer(t, t.TempDir())
			secrets := &askRecorder{value: openPasswordFixturePassword}
			driver := panedriver.New("kh-invalid", log.NewSlogAdapter(discardLogger(t)))
			stand := startFilesStandWith(t, srv, secrets, func(source string, ev proto.ConnectionStateEvent) {
				driver.ApplyFrom(source, ev)
			})
			tc.setup(t, stand.khPath, srv)
			recordFixtureMode(t, stand, srv, hostmode.Auto)
			stand.opener.paneConns = driver
			stand.opener.reconnectPolicy = func() string { return "ask" }

			consentStore, _ := testConsentStoresFor(t, "SHA256:some-other-machine")
			remote := newHostedShellRegistry(stand.routes, stubArtifacts(t), consentStore, discardLogger(t))
			remote.registry = stand.registry
			remote.modes = stand.modes
			hosted := &hostedOpeners{local: stand.opener, remote: remote}

			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			ws := transport.NewWSServer(log.NewSlogAdapter(discardLogger(t)), stand.registry,
				transport.WithHelperSessionOpener(hosted),
				transport.WithProfileResolver(liveHostedCwdResolver{host: srv.addr, config: &ssh.ConnectConfig{
					User: filesFixtureUser, AuthMode: "password", Secrets: secrets, SecretID: filesFixtureSecret,
					AuthorizedEndpoint: srv.addr, IntegrationMode: string(hostmode.Auto), Shell: "bash",
				}}),
				transport.WithPaneConnectionPolicy(paneConnectionOwner{Driver: driver, opener: stand.opener}))
			driver.SetPublisher(func(s panedriver.Snapshot) {
				ws.PublishPaneConnection(paneConnectionWire(s))
			})
			if err := ws.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ws.Stop(context.Background()) }()

			conn := dialTraceWSServer(t, ws)
			openResp, failedObs := openCollectingFailedPaneConnection(t, conn, map[string]any{
				"kind": "ssh", "profileId": "kh-host", "paneId": pane, "cols": 80, "rows": 24,
			}, pane, 1)

			// 1. Open failed cleanly without any host-key trust dialog.
			if openResp.Error == nil {
				t.Fatal("open succeeded despite unusable known_hosts")
			}
			if len(openResp.Error.Data) != 0 && string(openResp.Error.Data) != "null" {
				t.Fatalf("open attached unexpected dialog data %s (must never raise trust/consent dialog)", openResp.Error.Data)
			}
			if !strings.Contains(openResp.Error.Message, stand.khPath) {
				t.Fatalf("open error message %q does not name known_hosts path %q", openResp.Error.Message, stand.khPath)
			}

			// 2. Single Connect = exactly ONE SSH handshake and ZERO auth attempts.
			if got := srv.acceptCount(); got != 1 {
				t.Fatalf("SSH server accepted %d handshake(s) for one Connect, want 1", got)
			}
			srv.mu.Lock()
			pwCount := len(srv.passwords)
			keyCount := len(srv.keyFingerprints)
			srv.mu.Unlock()
			if pwCount != 0 || keyCount != 0 {
				t.Fatalf("SSH server saw auth attempts (passwords=%d, keys=%d), want 0", pwCount, keyCount)
			}

			// 3. Real pane.connection notification over the WebSocket carries path & line.
			if failedObs.Transport.State != "failed" || failedObs.Transport.Cause != "known-hosts-invalid" {
				t.Fatalf("pane.connection transport = %+v, want failed(known-hosts-invalid)", failedObs.Transport)
			}
			if failedObs.Transport.KnownHosts == nil {
				t.Fatalf("pane.connection transport.knownHosts is nil, want path %q", stand.khPath)
			}
			if failedObs.Transport.KnownHosts.Path != stand.khPath {
				t.Fatalf("pane.connection knownHosts.path = %q, want %q", failedObs.Transport.KnownHosts.Path, stand.khPath)
			}
			if failedObs.Transport.KnownHosts.Line != tc.wantLine {
				t.Fatalf("pane.connection knownHosts.line = %d, want %d", failedObs.Transport.KnownHosts.Line, tc.wantLine)
			}
		})
	}
}

func TestLocalHelperOpenerStopsOnHoldConnectionKnownHostsError(t *testing.T) {
	srv := startPasswordSFTPSSHServer(t, t.TempDir())
	secrets := &askRecorder{value: openPasswordFixturePassword}
	stand := startFilesStandWith(t, srv, secrets, nil)
	valid := knownhosts.Line([]string{srv.addr}, srv.hostSigner.PublicKey())
	if writeErr := os.WriteFile(stand.khPath, []byte(valid+"\nbad.example ssh-ed25519 not-base64!!\n"), 0o600); writeErr != nil {
		t.Fatalf("write malformed known_hosts: %v", writeErr)
	}
	recordFixtureMode(t, stand, srv, hostmode.Script)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _, err := stand.opener.OpenHosted(ctx, session.Config{
		Kind: session.KindRemote,
		Host: srv.addr,
		Cols: 80,
		Rows: 24,
		Remote: &ssh.ConnectConfig{
			User:               filesFixtureUser,
			AuthMode:           "password",
			Secrets:            secrets,
			SecretID:           filesFixtureSecret,
			AuthorizedEndpoint: srv.addr,
			IntegrationMode:    string(hostmode.Script),
			Shell:              "bash",
		},
	}, "claim-kh-local")
	var khErr *ssh.ErrKnownHostsParse
	if !errors.As(err, &khErr) {
		t.Fatalf("local OpenHosted err = %v (%T), want *ssh.ErrKnownHostsParse", err, err)
	}
	if khErr.Path != stand.khPath || khErr.Line != 2 {
		t.Fatalf("ErrKnownHostsParse = %q:%d, want %q:2", khErr.Path, khErr.Line, stand.khPath)
	}
	if got := srv.acceptCount(); got != 1 {
		t.Fatalf("local OpenHosted accepted %d handshake(s), want 1 (must stop at holdConnection without publish/spawn)", got)
	}
}

func openCollectingFailedPaneConnection(
	t *testing.T, conn *websocket.Conn, params map[string]any, pane string, id int,
) (wsRPCResult, transport.PaneConnection) {
	t.Helper()
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "open", "params": params,
	})
	if err != nil {
		t.Fatalf("marshal open: %v", err)
	}
	if writeErr := conn.WriteMessage(websocket.TextMessage, req); writeErr != nil {
		t.Fatalf("write open: %v", writeErr)
	}
	var (
		mu       sync.Mutex
		response *wsRPCResult
		failed   *transport.PaneConnection
	)
	deadline := time.Now().Add(30 * time.Second)
	for response == nil || failed == nil {
		_ = conn.SetReadDeadline(deadline)
		messageType, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			t.Fatalf("reading open response and failed pane.connection (response=%v failed=%v): %v", response != nil, failed != nil, readErr)
		}
		if messageType != websocket.TextMessage {
			continue
		}
		var envelope struct {
			ID     int                      `json:"id"`
			Method string                   `json:"method"`
			Params transport.PaneConnection `json:"params"`
		}
		if json.Unmarshal(raw, &envelope) != nil {
			continue
		}
		mu.Lock()
		switch {
		case envelope.ID == id && envelope.Method == "":
			var result wsRPCResult
			if decErr := json.Unmarshal(raw, &result); decErr != nil {
				mu.Unlock()
				t.Fatalf("decode open response: %v (raw %s)", decErr, raw)
			}
			response = &result
		case envelope.Method == "pane.connection" && envelope.Params.PaneID == pane && envelope.Params.Transport.State == "failed":
			obs := envelope.Params
			failed = &obs
		}
		mu.Unlock()
	}
	return *response, *failed
}
