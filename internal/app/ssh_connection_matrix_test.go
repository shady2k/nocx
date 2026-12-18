//go:build nocx_local_ssh

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/connection"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helpsession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/helper/sshconn"
	"github.com/shady2k/nocx/internal/helper/sshsvc"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

// Exercise the saved profile from Connections against sshd before and after
// the real, file-backed Vault seals, using the renderer's unlock exchange.
func TestLiveSSHConnectionMatrixSavedVaultKey(t *testing.T) {
	sshd := startLiveSshd(t, false)
	home := storagetest.IsolateWithHome(t)
	t.Setenv("SSH_AUTH_SOCK", "")
	recordHostKey(t, knownHostsIn(t, home), sshd.addr, sshd.hostKey)

	_, logger := logtest.New(t)
	client, err := ssh.NewReal(logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	src := fakeArtifacts{payload: syntheticPayload}
	service := sshsvc.New(sshconn.New(client, logger), logtest.Slog(t))
	startFakeLocalEndpointWith(t, endpoint.Dir(home), src.hash(), service)
	app := bootLocalAppOn(t, src)
	conn := dialAppWS(t, app)
	t.Cleanup(func() { _ = conn.Close() })
	if deadlineErr := conn.SetReadDeadline(time.Now().Add(30 * time.Second)); deadlineErr != nil {
		t.Fatal(deadlineErr)
	}

	const passphrase = "test vault passphrase"
	if resp := callAppWS(t, conn, "vault.setup", map[string]any{"passphrase": passphrase}, 1); resp.Error != nil {
		t.Fatalf("vault setup: %+v", resp.Error)
	}
	block, err := gossh.MarshalPrivateKey(sshd.clientRaw, "")
	if err != nil {
		t.Fatal(err)
	}
	saved := callAppWS(t, conn, "secrets.saveKeyMaterial", map[string]any{"keyText": string(pemEncode(block))}, 2)
	var key struct {
		Row string `json:"row"`
	}
	if saved.Error != nil || json.Unmarshal(saved.Result, &key) != nil || key.Row == "" {
		t.Fatalf("save SSH key: %s, %+v", saved.Result, saved.Error)
	}
	host, portText, err := net.SplitHostPort(sshd.addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	const profileID = "ssh:custom:live-vault:0001"
	created := callAppWS(t, conn, "profiles.create", map[string]any{
		"id": profileID, "name": "Vault key", "type": "ssh",
		"options": map[string]any{"host": host, "port": port, "user": sshd.user, "auth": "publicKey", "keySecret": key.Row},
	}, 3)
	if created.Error != nil {
		t.Fatalf("save SSH profile: %+v", created.Error)
	}

	assertAccepted := func(resp *wsRPCResult, signIns int) {
		t.Helper()
		var result struct {
			Outcome string `json:"outcome"`
		}
		if resp.Error != nil || json.Unmarshal(resp.Result, &result) != nil || result.Outcome != "accepted" {
			t.Fatalf("test saved SSH connection: %s, %+v\nsshd: %s", resp.Result, resp.Error, sshd.logBuf.String())
		}
		waittest.WaitFor(t, "sshd accepted the saved Vault key", func() bool {
			return strings.Count(sshd.logBuf.String(), "Accepted publickey") == signIns
		})
	}
	probe := map[string]any{"profileId": profileID}
	assertAccepted(callAppWS(t, conn, "connections.test", probe, 4), 1)
	if resp := callAppWS(t, conn, "vault.seal", nil, 5); resp.Error != nil {
		t.Fatalf("seal Vault: %+v", resp.Error)
	}

	if err := conn.WriteJSON(map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "connections.test", "params": probe,
	}); err != nil {
		t.Fatal(err)
	}
	var ask struct {
		RequestID string `json:"requestId"`
	}
	raw := waitForNotification(t, conn, "vault.unlockRequest")
	if err := json.Unmarshal(raw, &ask); err != nil || ask.RequestID == "" {
		t.Fatalf("Vault unlock request: %s (%v)", raw, err)
	}
	if got := strings.Count(sshd.logBuf.String(), "Accepted publickey"); got != 1 {
		t.Fatalf("sshd authenticated while Vault awaited unlock: %s", sshd.logBuf.String())
	}

	answer := dialAppWS(t, app)
	t.Cleanup(func() { _ = answer.Close() })
	if err := answer.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if resp := callAppWS(t, answer, "vault.unseal", map[string]any{
		"means": "passphrase", "secret": passphrase,
	}, 1); resp.Error != nil {
		t.Fatalf("unlock Vault: %+v", resp.Error)
	}
	if resp := callAppWS(t, answer, "vault.unlockResolved", map[string]any{
		"requestId": ask.RequestID, "outcome": "unsealed",
	}, 2); resp.Error != nil {
		t.Fatalf("answer unlock request: %+v", resp.Error)
	}
	for {
		var resp wsRPCResult
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("read probe response after Vault unlock: %v", err)
		}
		if resp.ID == 6 {
			assertAccepted(&resp, 2)
			break
		}
	}
}

// The IP profile inherits its unambiguous alias. The alias's selected agent
// has an unnamed key first, and its file list has a non-agent key first.
// OpenSSH filters out the unnamed identity and tries the named agent key
// before falling back to files. All three would be accepted by the server.
func TestLiveSSHConnectionMatrixSavedAddressUsesAliasAgent(t *testing.T) {
	home := storagetest.IsolateWithHome(t)
	agentKeys := startAgentHolding(t, freshAgentPrivates(t, 2)...)
	socket := os.Getenv("SSH_AUTH_SOCK")
	t.Setenv("SSH_AUTH_SOCK", "")
	sshd := startLiveSshd(t, false, func(cfg *liveSshdConfig) {
		cfg.clientKeyFile = true
		cfg.additionalAuthorizedKeys = agentKeys
		// This probe reads the PTY directly. Fish can consume the command
		// while waiting for terminal replies that io.Copy cannot send.
		// Keep the command on stdin and let the fixture run it through sh.
		cfg.extraConfig = "ForceCommand /bin/sh -s"
	})
	knownHosts := knownHostsIn(t, home)
	recordHostKey(t, knownHosts, sshd.addr, sshd.hostKey)
	dir := disposableSSHDir(t)
	namedAgentKey := filepath.Join(dir, "work_ed25519.pub")
	if err := os.WriteFile(namedAgentKey, gossh.MarshalAuthorizedKey(agentKeys[1]), 0o600); err != nil {
		t.Fatal(err)
	}
	host, portText, err := net.SplitHostPort(sshd.addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	const alias = "work-host"
	sshHomeConfig(t, fmt.Sprintf(`Host %s
  HostName %s
  Port %d
  User %s
  IdentityAgent %q
  IdentityFile %q
  IdentityFile %q
  IdentitiesOnly yes
  UserKnownHostsFile %q
  GlobalKnownHostsFile none
  StrictHostKeyChecking yes
  BatchMode yes
Host *
  IdentityAgent none
`, alias, host, port, sshd.user, socket, sshd.clientKey, namedAgentKey, knownHosts))

	store := profile.NewJSONStore(filepath.Join(home, "profiles.json"))
	const profileID = "ssh:custom:live-alias:0001"
	if createErr := store.CreateProfile(profile.SSHProfile{
		Base:    profile.Base{ID: profileID, Name: alias, Type: "ssh"},
		Options: profile.StoredSSHProfileOptions{Host: host, Port: &port, User: &sshd.user},
	}); createErr != nil {
		t.Fatal(createErr)
	}
	resolver := connection.NewResolver(store, store, nil,
		connection.WithConfigResolver(ssh.NewSSHConfigResolver(sshd.log(), filepath.Join(dir, "config"), "")))
	plan, err := prepareSSHOpen(resolver)(t.Context(), transport.OpenSpec{Kind: "ssh", ProfileID: profileID})
	if err != nil || plan.Plain == nil || plan.Plain.Alias != alias || plan.PlainReason != string(connection.PlainReasonIdentityAgent) {
		t.Fatalf("open saved IP through alias %q and its agent: %+v, %v", alias, plan, err)
	}

	spawner := helpsession.NewLocalSpawner(logtest.Slog(t), helpsession.Shell{}, "")
	proc, err := spawner.Spawn(helpsession.SpawnRequest{PlainSSH: plan.Plain, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Close() })
	var output lockedBuffer
	go func() { _, _ = io.Copy(&output, proc) }()
	if _, err := io.WriteString(proc, "printf '%s%s\\n' NOCX ALIAS-ROUND-TRIP; exit 0\n"); err != nil {
		t.Fatal(err)
	}
	want := gossh.FingerprintSHA256(agentKeys[1])
	waittest.WaitForTimeoutDetail(t, "remote command through the saved alias and its named agent key", 8*time.Second,
		func() string { return output.String() + "\n" + sshd.logBuf.String() },
		func() bool {
			if !strings.Contains(output.String(), "NOCXALIAS-ROUND-TRIP") {
				return false
			}
			for line := range strings.SplitSeq(sshd.logBuf.String(), "\n") {
				if strings.Contains(line, "Accepted publickey") && strings.Contains(line, want) {
					return true
				}
			}
			return false
		})
}
