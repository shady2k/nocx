//go:build nocx_local_ssh

package sshsvc_test

// A SAVED CONNECTION WITH ITS OWN VAULT SECRET REACHES THE HOST, ON A MACHINE
// WHOSE ssh_config SAYS `IdentityAgent none` AND NAMES A SECURITY KEY
// (ALX-2777).
//
// The stand here is the shipped path end to end: real `ssh -G` over a real
// config file, the real connection resolver answering for a saved profile, the
// real coordinator-side target resolution that chooses the credential, the real
// wire, the real helper's ssh service, and a real ssh server on the other side
// that accepts nothing but the stored password.
//
// Two facts are asserted together because either one alone has passed over a
// broken product before. The connection is AUTHENTICATED with the Vault secret —
// the server saw exactly it — and the ssh agent was never opened, even though
// SSH_AUTH_SOCK names a live socket. The second is what makes the first
// meaningful: a dial that quietly fell back to the agent would also connect.

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shady2k/nocx/internal/connection"
	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/ssh"
)

// TestSavedVaultConnectionAuthenticatesWithoutTouchingTheAgent is the
// acceptance criterion: the saved connection opens, the stored password is what
// the server authenticated, and the agent socket was never dialed.
func TestSavedVaultConnectionAuthenticatesWithoutTouchingTheAgent(t *testing.T) {
	const password = "the password this connection stored"
	f := newFixture(t, password, newSigner(t))
	coord := &coordinator{password: password, verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint()}
	stand := newStand(t, coord)

	host, port := f.hostPort(t)
	sshBin, lookupErr := exec.LookPath("ssh")
	if lookupErr != nil {
		t.Skip("OpenSSH is unavailable")
	}

	// The machine's own configuration: the block the owner's Mac carries, on
	// the same host the saved connection names.
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, ".ssh", "id_ed25519_sk")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "config")
	body := "Host vault-fixture\n" +
		"  HostName " + host + "\n" +
		"  Port " + strconv.Itoa(port) + "\n" +
		"  User test\n" +
		"Host *\n" +
		"  IdentityAgent none\n" +
		"  IdentityFile ~/.ssh/id_ed25519_sk\n"
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// A live agent socket, refused by the configuration. Every accept is a
	// connection the dial must not make, so the count is the assertion.
	agentSocket := filepath.Join(home, "agent.sock")
	listener, err := net.Listen("unix", agentSocket)
	if err != nil {
		t.Fatalf("listen on the agent socket: %v", err)
	}
	var agentDials atomic.Int64
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			agentDials.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("SSH_AUTH_SOCK", agentSocket)

	store := &vaultStore{profiles: []profile.SSHProfile{{
		Base: profile.Base{ID: "saved", Name: "Saved"},
		Options: profile.StoredSSHProfileOptions{
			Host: "vault-fixture", PasswordSecret: "vault-password",
		},
	}}}
	resolver := connection.NewResolver(store, store, vaultSecrets{password: password},
		connection.WithConfigResolver(ssh.NewSSHConfigResolver(log.NewSlogAdapter(discardLogger()), config, sshBin)))

	answer, err := resolver.ResolveConnection(t.Context(), connection.Request{ProfileID: "saved"})
	if err != nil {
		t.Fatalf("a saved Vault connection was refused: %v", err)
	}
	if answer.Carrier != connection.CarrierOurs || answer.Config == nil {
		t.Fatalf("carrier = %q reason = %q, want ours", answer.Carrier, answer.Reason)
	}

	// The parameters that reach the dial: the real coordinator-side resolution
	// picks the credential, and it picks the stored password.
	rc, err := ssh.NewReal(log.NewSlogAdapter(discardLogger()))
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	t.Cleanup(func() { _ = rc.Close() })
	answer.Config.AuthorizedEndpoint = net.JoinHostPort(host, strconv.Itoa(port))
	target, err := rc.ResolveTargetFromConfig(context.Background(), "vault-fixture", answer.Config, answer.HostConfig)
	if err != nil {
		t.Fatalf("resolve the helper target: %v", err)
	}
	if target.Auth != ssh.DialAuthPassword {
		t.Fatalf("auth = %q with %d key(s), want the stored password", target.Auth, len(target.Keys))
	}
	if target.Credential != ssh.VaultRef(answer.Config.SecretID) {
		t.Fatalf("credential = %q, want the profile's stored secret %q", target.Credential, answer.Config.SecretID)
	}

	result, err := stand.probe(t, proto.ProbeParams{Destination: ssh.WireDestination(target)})
	if err != nil {
		t.Fatalf("probe through the helper: %v", err)
	}
	if result.Outcome != proto.ProbeAccepted {
		t.Fatalf("outcome = %q (%s), want accepted", result.Outcome, result.Detail)
	}
	passwords, _ := f.authAttempts()
	if len(passwords) != 1 || passwords[0] != password {
		t.Fatalf("the server saw %q, want exactly the stored password", passwords)
	}
	if got := agentDials.Load(); got != 0 {
		t.Fatalf("the agent socket was dialed %d time(s); IdentityAgent none forbids it", got)
	}
}

// vaultSecrets is the coordinator-side credential resolver a saved connection
// carries: the material is read from the Vault by reference, at the moment the
// helper asks for it, and never travels with the answer.
type vaultSecrets struct{ password string }

func (v vaultSecrets) Resolve(_ context.Context, _ credential.SecretID, _ credential.Stance) (credential.Secret, error) {
	return credential.NewSecret(v.password), nil
}

// vaultStore is the profile store with no groups: what the resolver reads when
// a pane opens a saved connection.
type vaultStore struct {
	profiles []profile.SSHProfile
}

func (s *vaultStore) LoadProfiles() ([]profile.SSHProfile, error) { return s.profiles, nil }

func (s *vaultStore) CreateProfile(p profile.SSHProfile) error {
	s.profiles = append(s.profiles, p)
	return nil
}

func (s *vaultStore) UpdateProfile(p profile.SSHProfile) error {
	for i := range s.profiles {
		if s.profiles[i].ID == p.ID {
			s.profiles[i] = p
			return nil
		}
	}
	return errors.New("this store holds no such profile")
}

func (s *vaultStore) DeleteProfile(id string) error {
	kept := s.profiles[:0]
	for _, p := range s.profiles {
		if p.ID != id {
			kept = append(kept, p)
		}
	}
	s.profiles = kept
	return nil
}

func (s *vaultStore) LoadGroups() ([]profile.ProfileGroup, error) { return nil, nil }

func (s *vaultStore) CreateGroup(g profile.ProfileGroup) error { return nil }

func (s *vaultStore) UpdateGroup(g profile.ProfileGroup) error { return nil }

func (s *vaultStore) DeleteGroup(id string) error { return nil }

// savedVaultStand prepares the machine's own OpenSSH configuration — the block
// the owner's Mac carries, `IdentityAgent none` and an existing security key —
// and a live agent socket the configuration switches off. Every accept on that
// socket is a connection a dial must not make, so the count is the assertion.
type savedVaultStand struct {
	fixture    *fixture
	resolver   *connection.Resolver
	store      *vaultStore
	config     string
	agentDials *atomic.Int64
}

func newSavedVaultStand(t *testing.T, profiles []profile.SSHProfile) *savedVaultStand {
	t.Helper()
	f := newFixture(t, "unused", newSigner(t))
	host, port := f.hostPort(t)
	sshBin, lookupErr := exec.LookPath("ssh")
	if lookupErr != nil {
		t.Skip("OpenSSH is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, ".ssh", "id_ed25519_sk")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "config")
	body := "Host vault-fixture\n" +
		"  HostName " + host + "\n" +
		"  Port " + strconv.Itoa(port) + "\n" +
		"  User test\n" +
		"Host bastion\n" +
		"  HostName " + host + "\n" +
		"  Port " + strconv.Itoa(port) + "\n" +
		"  User test\n" +
		"Host *\n" +
		"  IdentityAgent none\n" +
		"  IdentityFile ~/.ssh/id_ed25519_sk\n"
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	agentSocket := filepath.Join(home, "agent.sock")
	listener, err := net.Listen("unix", agentSocket)
	if err != nil {
		t.Fatalf("listen on the agent socket: %v", err)
	}
	var agentDials atomic.Int64
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			agentDials.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("SSH_AUTH_SOCK", agentSocket)

	store := &vaultStore{profiles: profiles}
	return &savedVaultStand{
		fixture:    f,
		config:     config,
		store:      store,
		agentDials: &agentDials,
		resolver: connection.NewResolver(store, store, vaultSecrets{password: "vault-password"},
			connection.WithConfigResolver(ssh.NewSSHConfigResolver(log.NewSlogAdapter(discardLogger()), config, sshBin))),
	}
}

// TestSavedVaultProfileWithOnlyAPassphraseNeverOpensTheAgent is ALX-2780's first
// regression end to end: the Vault holds a key passphrase and names no key, so
// the dial's ladder reaches key discovery. On PR #954's head the destination
// still resolved to our own transport, and the discovery arm dialed the agent
// this machine's configuration switched off.
//
// THE CARRIER IS THE SYSTEM'S SSH, NOT A REFUSAL (ALX-3630). The refusal table
// keeps the IdentityAgent row for this profile — a passphrase is not a
// credential the ladder uses — and the answer is the system's ssh, which
// honours that configuration. It used to fail instead, with "system SSH cannot
// use the connection's vault credential", because the Vault held ANY secret:
// the same wrong predicate the escape hatch was fixed for. What this test
// guards is unchanged and is the line below it: the agent socket is never
// dialed by this process.
func TestSavedVaultProfileWithOnlyAPassphraseNeverOpensTheAgent(t *testing.T) {
	stand := newSavedVaultStand(t, []profile.SSHProfile{{
		Base: profile.Base{ID: "saved", Name: "Saved"},
		Options: profile.StoredSSHProfileOptions{
			Host: "vault-fixture", KeyPassphraseSecret: "vault-passphrase",
		},
	}})
	answer, err := stand.resolver.ResolveConnection(t.Context(), connection.Request{ProfileID: "saved"})

	// The dial is asked of the same answer the product would dial, so a wrong
	// answer is measured where the socket is opened rather than argued about.
	var resolveErr error
	if err == nil && answer.Carrier == connection.CarrierOurs && answer.Config != nil {
		rc, rcErr := ssh.NewReal(log.NewSlogAdapter(discardLogger()))
		if rcErr != nil {
			t.Fatalf("ssh.NewReal: %v", rcErr)
		}
		t.Cleanup(func() { _ = rc.Close() })
		host, port := stand.fixture.hostPort(t)
		answer.Config.AuthorizedEndpoint = net.JoinHostPort(host, strconv.Itoa(port))
		_, resolveErr = rc.ResolveTargetFromConfig(context.Background(), "vault-fixture", answer.Config, answer.HostConfig)
	}
	if got := stand.agentDials.Load(); got != 0 {
		t.Fatalf("the agent socket was dialed %d time(s) while resolving an open that never names it (resolve error: %v); IdentityAgent none forbids it", got, resolveErr)
	}
	if err != nil {
		t.Fatalf("a connection the system's ssh can open was refused: %v", err)
	}
	if answer.Carrier != connection.CarrierPlain || answer.Reason != connection.PlainReasonIdentityAgent || answer.Plain == nil {
		t.Fatalf("carrier = %q reason = %q plain = %+v, want the system's ssh because of IdentityAgent",
			answer.Carrier, answer.Reason, answer.Plain)
	}
}

// TestSavedVaultJumpWithAnAgentMethodNeverOpensTheAgent is ALX-2780's second
// regression end to end: the destination authenticates with a Vault password and
// the saved JUMP is set to the AGENT method, under the same `IdentityAgent none`.
// On PR #954's head the destination resolved to our transport and the agent was
// opened while the jump was prepared.
func TestSavedVaultJumpWithAnAgentMethodNeverOpensTheAgent(t *testing.T) {
	const hop = "p_hop"
	stand := newSavedVaultStand(t, []profile.SSHProfile{
		{
			Base:    profile.Base{ID: hop, Name: "Bastion by agent"},
			Options: profile.StoredSSHProfileOptions{Host: "bastion", Auth: authMode(profile.AuthAgent)},
		},
		{
			Base: profile.Base{ID: "saved", Name: "Saved"},
			Options: profile.StoredSSHProfileOptions{
				Host: "vault-fixture", PasswordSecret: "vault-password", JumpHost: jump(hop),
			},
		},
	})
	answer, err := stand.resolver.ResolveConnection(t.Context(), connection.Request{ProfileID: "saved"})

	var resolveErr error
	if err == nil && answer.Carrier == connection.CarrierOurs && answer.Config != nil {
		rc, rcErr := ssh.NewReal(log.NewSlogAdapter(discardLogger()))
		if rcErr != nil {
			t.Fatalf("ssh.NewReal: %v", rcErr)
		}
		t.Cleanup(func() { _ = rc.Close() })
		host, port := stand.fixture.hostPort(t)
		answer.Config.AuthorizedEndpoint = net.JoinHostPort(host, strconv.Itoa(port))
		_, resolveErr = rc.ResolveTargetFromConfig(context.Background(), "vault-fixture", answer.Config, answer.HostConfig)
	}
	if got := stand.agentDials.Load(); got != 0 {
		t.Fatalf("the agent socket was dialed %d time(s) while preparing a jump whose configuration forbids it (resolve error: %v)", got, resolveErr)
	}
	if err == nil {
		t.Fatalf("answer = carrier %q, want a refusal: the jump's agent is forbidden and its secret cannot go to the system's ssh", answer.Carrier)
	}
	if !strings.Contains(err.Error(), "IdentityAgent") {
		t.Fatalf("error does not name the directive that decided it: %v", err)
	}
	if !strings.Contains(err.Error(), "Bastion by agent") {
		t.Fatalf("error does not name the jump connection the row belongs to: %v", err)
	}
}

func authMode(m profile.AuthMode) *profile.AuthMode { return &m }

func jump(id string) *string { return &id }
