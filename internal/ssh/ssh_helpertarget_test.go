//go:build nocx_local_ssh

package ssh

// The destination a helper dials, resolved by the coordinator (nocx-50w7p.3,
// extended by nocx-50w7p.11).
//
// This is the seam that keeps the owner's invariant honest in both directions:
// the helper is handed an address and a REFERENCE, and the coordinator's own
// rules — alias resolution, the authorization of a linked credential against
// the endpoint its profile names — still run. A test that only proved the happy
// path would leave the refusals as sentences nobody has ever seen produced, so
// every case below that can fail is paired with the one that succeeds: an agent
// that is there beside one that is not, a key file that opens beside one that
// cannot, a prompt that somebody can answer beside one nobody can.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// targetTestClient is a RealClient with a stub resolver and no network: the
// resolution path is what is under test, and it never dials.
func targetTestClient(t *testing.T) *RealClient {
	t.Helper()
	rc, err := NewReal(log.NewSlogAdapter(nil), WithConfigResolver(NewStubConfigResolver()))
	if err != nil {
		t.Fatalf("NewReal: %v", err)
	}
	t.Cleanup(func() { _ = rc.Close() })
	return rc
}

// TestResolveTargetAnswersTheResolvedAddressAndTheReference: the helper gets
// what it dials and what to ask for, and it gets no material.
func TestResolveTargetAnswersTheResolvedAddressAndTheReference(t *testing.T) {
	rc := targetTestClient(t)

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com:2222",
		WithUser("deploy"),
		WithCredentials(nil, credential.SecretID("secret-7")),
	)
	if err != nil {
		t.Fatalf("ResolveTarget: %v", err)
	}
	if target.Host != "prod.example.com" || target.Port != 2222 || target.User != "deploy" {
		t.Fatalf("resolved %s@%s:%d, want deploy@prod.example.com:2222", target.User, target.Host, target.Port)
	}
	if target.Auth != DialAuthPassword {
		t.Fatalf("auth = %q, want %q", target.Auth, DialAuthPassword)
	}
	if got, want := target.Credential.String(), "vault:secret-7"; got != want {
		t.Fatalf("credential = %q, want %q", got, want)
	}
	if len(target.Keys) != 0 {
		t.Fatalf("a password target offers %d key(s); its material is the credential", len(target.Keys))
	}
	if len(target.Route) != 0 {
		t.Fatalf("a direct destination resolved %d hops", len(target.Route))
	}
	if target.KnownHostsAddr != "prod.example.com:2222" {
		t.Fatalf("known-hosts identity = %q, want the dial address for a direct route", target.KnownHostsAddr)
	}
}

// TestResolveTargetResolvesARouteIntoOrderedHops is the jump-route half: the
// destination a helper dials carries the hops it passes through, in dial order,
// each with its own account and its own credential reference.
//
// It replaces a test that asserted the OPPOSITE — that a routed destination was
// REFUSED, by a sentinel this change deleted — and the shape of the replacement
// is the point: a route is no longer a refusal, it is a list of endpoints, and
// what a helper must be able to see is which account and which credential
// belongs to each one.
func TestResolveTargetResolvesARouteIntoOrderedHops(t *testing.T) {
	rc := targetTestClient(t)

	bastionKey := writeTestKeyFile(t)

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithCredentials(nil, credential.SecretID("secret-7")),
		WithJumpHost("bastion.example.com", 2222, "jump", "publicKey"),
		WithJumpConfig(&ConnectConfig{User: "jump", Port: 2222, AuthMode: "publicKey", KeyFile: bastionKey}),
	)
	if err != nil {
		t.Fatalf("ResolveTarget through a jump host: %v", err)
	}
	if len(target.Route) != 1 {
		t.Fatalf("route has %d hops, want 1", len(target.Route))
	}
	hop := target.Route[0]
	if hop.Host != "bastion.example.com" || hop.Port != 2222 || hop.User != "jump" {
		t.Fatalf("hop = %s@%s:%d, want jump@bastion.example.com:2222", hop.User, hop.Host, hop.Port)
	}
	if hop.KnownHostsAddr != "bastion.example.com:2222" {
		t.Fatalf("hop storage identity = %q, want its own dial address", hop.KnownHostsAddr)
	}
	// The destination's storage identity is NOT its dial address once there is
	// a route: a key accepted through a bastion must never vouch for the same
	// host dialed directly (the coordinator's route record).
	if target.KnownHostsAddr == net.JoinHostPort(target.Host, "22") {
		t.Fatalf("routed destination stored under its dial address %q", target.KnownHostsAddr)
	}
	if target.KnownHostsAddr == "" {
		t.Fatal("routed destination carries no storage identity, so the helper would look up a line nobody wrote")
	}
}

// TestResolveTargetWalksAMultiHopChainInDialOrder: a chain of two bastions
// resolves to two hops in the order they are dialed, and the second hop's
// storage identity is route-derived for the same reason the destination's is.
func TestResolveTargetWalksAMultiHopChainInDialOrder(t *testing.T) {
	rc := targetTestClient(t)

	inner := &ConnectConfig{
		User:     "inner",
		JumpHost: "outer.example.com", JumpPort: 22, JumpUser: "outer",
		AuthMode: "publicKey", KeyFile: writeTestKeyFile(t),
	}
	outer := &ConnectConfig{User: "outer", AuthMode: "publicKey", KeyFile: writeTestKeyFile(t)}
	inner.JumpConfig = outer

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithCredentials(nil, credential.SecretID("secret-7")),
		WithJumpHost("bastion.example.com", 22, "jump", "publicKey"),
		WithJumpConfig(inner),
	)
	if err != nil {
		t.Fatalf("ResolveTarget through two jumps: %v", err)
	}
	if len(target.Route) != 2 {
		t.Fatalf("route has %d hops, want 2", len(target.Route))
	}
	if got := target.Route[0].Host; got != "bastion.example.com" {
		t.Fatalf("first hop = %q, want the nearest bastion", got)
	}
	if got := target.Route[1].Host; got != "outer.example.com" {
		t.Fatalf("second hop = %q, want the far bastion", got)
	}
	if got := target.Route[1].User; got != "outer" {
		t.Fatalf("second hop user = %q, want the account its own profile names", got)
	}
	if target.Route[0].KnownHostsAddr == "" || target.Route[1].KnownHostsAddr == "" {
		t.Fatal("a hop carries no storage identity")
	}
}

// TestResolveTargetRefusesAHopThatNamesNoHost: a chain whose parent names no
// host is malformed, and resolving it against some other field would dial an
// address nobody chose.
func TestResolveTargetRefusesAHopThatNamesNoHost(t *testing.T) {
	rc := targetTestClient(t)

	_, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithCredentials(nil, credential.SecretID("secret-7")),
		WithJumpConfig(&ConnectConfig{User: "jump"}),
	)
	if err == nil {
		t.Fatal("a jump config with no host resolved a route")
	}
}

// TestResolveTargetHandsOverAKeyFileWithoutItsBytes: an inline key file is read
// and parsed HERE, and what crosses is a reference and the public half — the
// private bytes never leave this process, which is the whole reason a key can be
// offered at all now that the dial is one process away.
func TestResolveTargetHandsOverAKeyFileWithoutItsBytes(t *testing.T) {
	rc := targetTestClient(t)
	keyPEM, signer := generateTestKey(t)
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com", WithUser("deploy"), WithKeyFile(path))
	if err != nil {
		t.Fatalf("ResolveTarget with an inline key file: %v", err)
	}
	if target.Auth != DialAuthKey {
		t.Fatalf("auth = %q, want %q", target.Auth, DialAuthKey)
	}
	if len(target.Keys) != 1 {
		t.Fatalf("a named key file offers %d key(s), want exactly the one the profile named", len(target.Keys))
	}
	if got, want := target.Keys[0].Credential.String(), "file:"+path; got != want {
		t.Fatalf("credential = %q, want %q", got, want)
	}
	if string(target.Keys[0].PublicKey) != string(signer.PublicKey().Marshal()) {
		t.Fatalf("public half = %x, want the key's own wire blob", target.Keys[0].PublicKey)
	}
	if string(target.Keys[0].PublicKey) == string(keyPEM) {
		t.Fatal("the PRIVATE key was handed over as the public half")
	}
}

// TestResolveTargetRefusesAKeyFileItCannotUnlock is the paired refusal for the
// case above: an encrypted key with no passphrase to read is ErrEncryptedKey,
// which the probe reports as `needs-interactive` rather than as a bad
// credential — the key is fine, it is only locked.
func TestResolveTargetRefusesAKeyFileItCannotUnlock(t *testing.T) {
	rc := targetTestClient(t)
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, encryptedTestKey(t), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	_, err := rc.ResolveTarget(context.Background(), "prod.example.com", WithUser("deploy"), WithKeyFile(path))
	var locked *ErrEncryptedKey
	if !errors.As(err, &locked) {
		t.Fatalf("ResolveTarget with a locked key = %v, want *ErrEncryptedKey", err)
	}
}

// agentSocket starts a real ssh-agent holding one real key on a unix socket,
// points SSH_AUTH_SOCK at it, and answers that key's public half — so the
// resolution under test enumerates a real agent rather than a stub of one.
func agentSocket(t *testing.T) gossh.PublicKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate agent key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("agent signer: %v", err)
	}
	keyring := agent.NewKeyring()
	if addErr := keyring.Add(agent.AddedKey{PrivateKey: priv, Comment: "nocx-test"}); addErr != nil {
		t.Fatalf("add key to the agent: %v", addErr)
	}

	dir := storagetest.SocketDir(t)
	sock := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = agent.ServeAgent(keyring, conn)
			}()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sock)
	return signer.PublicKey()
}

// TestResolveTargetOffersTheAgentKeyTheAgentHolds: a connection whose mode is
// the agent resolves to a KEY identity carrying the agent key's public half and
// a reference the coordinator can sign with — the agent socket itself never
// crosses, because what crosses is a fingerprint.
func TestResolveTargetOffersTheAgentKeyTheAgentHolds(t *testing.T) {
	held := agentSocket(t)

	rc := targetTestClient(t)
	target, err := rc.ResolveTarget(context.Background(), "prod.example.com", WithUser("deploy"), WithAuthMode("agent"))
	if err != nil {
		t.Fatalf("ResolveTarget with an agent: %v", err)
	}
	if target.Auth != DialAuthKey {
		t.Fatalf("auth = %q, want %q", target.Auth, DialAuthKey)
	}
	if len(target.Keys) != 1 {
		t.Fatalf("an agent holding one key offers %d key(s)", len(target.Keys))
	}
	offer := target.Keys[0]
	if got := offer.Credential.Kind(); got != CredentialAgent {
		t.Fatalf("credential kind = %q, want %q", got, CredentialAgent)
	}
	if len(offer.PublicKey) == 0 {
		t.Fatal("an agent identity carries no public half, so the helper could not declare which key it offers")
	}
	if want := gossh.FingerprintSHA256(held); offer.Credential.ID() != want {
		t.Fatalf("agent reference = %q, want the fingerprint of the key the agent holds (%q)", offer.Credential.ID(), want)
	}
	if string(offer.PublicKey) != string(held.Marshal()) {
		t.Fatalf("public half = %x, want the agent key's own wire blob", offer.PublicKey)
	}
}

// TestResolveTargetRefusesAnAgentThatIsNotThere is the paired refusal, and it
// is named: ErrNoAuthMethod with Mode "agent" is the type the coordinator's own
// ladder has always answered with, and the sentence says what is wrong (a
// desktop session) rather than sending a person to look at the host.
func TestResolveTargetRefusesAnAgentThatIsNotThere(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	rc := targetTestClient(t)
	_, err := rc.ResolveTarget(context.Background(), "prod.example.com", WithUser("deploy"), WithAuthMode("agent"))
	var noMethod *ErrNoAuthMethod
	if !errors.As(err, &noMethod) {
		t.Fatalf("ResolveTarget with no agent = %v, want *ErrNoAuthMethod", err)
	}
	if noMethod.Mode != "agent" {
		t.Fatalf("refused mode = %q, want agent", noMethod.Mode)
	}
}

// TestResolveTargetAsksForAPersonOnlyWhenSomebodyCanAnswer is the prompt rung:
// a connection that can raise a dialog resolves to the interactive kind, and the
// same connection with no requester wired — a PROBE's options — declines by name
// instead of raising an ask nobody asked for.
func TestResolveTargetAsksForAPersonOnlyWhenSomebodyCanAnswer(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	rc := targetTestClient(t)

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithAuthMode("keyboardInteractive"), WithPasswordRequester(&countingAsker{}))
	if err != nil {
		t.Fatalf("ResolveTarget with a requester: %v", err)
	}
	if target.Auth != DialAuthInteractive {
		t.Fatalf("auth = %q, want %q", target.Auth, DialAuthInteractive)
	}
	if !target.Credential.IsZero() || len(target.Keys) != 0 {
		t.Fatal("the interactive rung carries material; the person IS the credential")
	}

	_, err = rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithAuthMode("keyboardInteractive"), WithoutPasswordPrompt())
	var noMethod *ErrNoAuthMethod
	if !errors.As(err, &noMethod) {
		t.Fatalf("ResolveTarget with the prompt rung un-wired = %v, want *ErrNoAuthMethod", err)
	}
}

// TestWithoutInteractiveDialTargetStripsOnlyThePrompt is the probe's boundary
// applied to an ALREADY resolved target (nocx-u0yy1): one open resolves
// ~/.ssh/config once, so the probe inside it inherits the person's target. What
// it may not inherit is the right to stop and ask somebody, and what it must
// keep is everything that decides where and as whom the connection is.
func TestWithoutInteractiveDialTargetStripsOnlyThePrompt(t *testing.T) {
	key := DialKey{Credential: FileRef("/tmp/id_ed25519"), PublicKey: []byte("public-half")}
	original := DialTarget{
		DialEndpoint: DialEndpoint{
			Host:            "prod.example.com",
			Port:            2222,
			User:            "deploy",
			Auth:            DialAuthKey,
			Keys:            []DialKey{key},
			PromptAfterKeys: true,
			KnownHostsAddr:  "prod.example.com:2222",
		},
		Route: []DialEndpoint{{
			Host: "bastion.example.com", Port: 22, User: "jump", Auth: DialAuthKey,
			Keys: []DialKey{key}, PromptAfterKeys: true,
		}},
	}

	stripped, err := WithoutInteractiveDialTarget(original)
	if err != nil {
		t.Fatalf("WithoutInteractiveDialTarget = %v, want a stripped target", err)
	}
	if stripped.PromptAfterKeys || stripped.Route[0].PromptAfterKeys {
		t.Fatalf("the prompt after the keys survived the strip: destination %t, hop %t",
			stripped.PromptAfterKeys, stripped.Route[0].PromptAfterKeys)
	}
	if stripped.Host != original.Host || stripped.Port != original.Port || stripped.User != original.User {
		t.Fatalf("the destination changed: %+v, want %+v", stripped.DialEndpoint, original.DialEndpoint)
	}
	if len(stripped.Keys) != 1 || stripped.Keys[0].Credential != key.Credential {
		t.Fatalf("the key queue changed: %+v", stripped.Keys)
	}
	if len(stripped.Route) != 1 || stripped.Route[0].Host != "bastion.example.com" {
		t.Fatalf("the route changed: %+v", stripped.Route)
	}
	// The original is the pane's own destination and keeps the rung its open
	// resolved; stripping is a copy, never an edit.
	if !original.PromptAfterKeys || !original.Route[0].PromptAfterKeys {
		t.Fatal("WithoutInteractiveDialTarget edited the caller's target")
	}

	// The interactive rung IS the person, so there is nothing left to strip
	// down to: the probe declines by name, exactly as resolution does with the
	// requester un-wired, and before any lease is taken.
	_, err = WithoutInteractiveDialTarget(DialTarget{DialEndpoint: DialEndpoint{
		Host: "prod.example.com", Port: 22, User: "deploy", Auth: DialAuthInteractive,
	}})
	var noMethod *ErrNoAuthMethod
	if !errors.As(err, &noMethod) {
		t.Fatalf("WithoutInteractiveDialTarget(interactive-only) = %v, want *ErrNoAuthMethod", err)
	}
}

// TestResolveTargetRefusesAModeWithNothingBehindIt: a profile that filters to
// one method and holds no material for it is a configuration answer, not a
// server one — and it must not silently fall through to another rung.
func TestResolveTargetRefusesAModeWithNothingBehindIt(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	rc := targetTestClient(t)

	_, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithAuthMode("publicKey"),
		WithCredentials(nil, credential.SecretID("stored-password")),
	)
	var noMethod *ErrNoAuthMethod
	if !errors.As(err, &noMethod) {
		t.Fatalf("ResolveTarget = %v, want *ErrNoAuthMethod", err)
	}
}

// countingAsker is the prompt seam a connection carries when a person can be
// asked, and it counts the asks. It answers nothing — resolution never asks, and
// a test that did would be asserting on a dialog rather than on a destination —
// which is why the count is the observable: "a locked default key did not ask
// for a passphrase" is a claim about a question that was never put to anybody.
type countingAsker struct{ asks int }

func (a *countingAsker) RequestConnectionPassword(context.Context, PasswordRequest) (PasswordAnswer, error) {
	a.asks++
	return PasswordAnswer{}, errors.New("no answer in this test")
}

// encryptedTestKey is one private key with a passphrase nobody here has: what
// matters is that parsing it without one fails, which is the state a locked key
// is in.
func encryptedTestKey(t *testing.T) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := gossh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("a passphrase"))
	if err != nil {
		t.Fatalf("marshal encrypted key: %v", err)
	}
	return pem.EncodeToMemory(block)
}

// writeTestKeyFile writes one fresh private key to a temp file and answers the
// path: a hop's credential has to be something the resolution can actually
// read, because a hop is resolved exactly as the destination is.
func writeTestKeyFile(t *testing.T) string {
	t.Helper()
	keyPEM, _ := generateTestKey(t)
	path := filepath.Join(t.TempDir(), "hop_key")
	if err := os.WriteFile(path, keyPEM, 0o600); err != nil {
		t.Fatalf("write hop key: %v", err)
	}
	return path
}

// storedKeyFixture is a real credential store holding one real private key: the
// point of the test below is that the PUBLIC half comes back and the private
// one does not, and a fake that answered a canned blob could not tell those
// apart.
type storedKeyFixture struct {
	store      credential.Resolver
	secretID   credential.SecretID
	publicBlob []byte
	privatePEM []byte
}

func newStoredKeyFixture(t *testing.T) storedKeyFixture {
	t.Helper()
	store := newTestStore()
	keyPEM, signer := generateTestKey(t)
	id, err := store.Create(context.Background(), credential.NewSecretBytes(keyPEM))
	if err != nil {
		t.Fatalf("store the key: %v", err)
	}
	return storedKeyFixture{
		store:      store,
		secretID:   id,
		publicBlob: signer.PublicKey().Marshal(),
		privatePEM: keyPEM,
	}
}

// TestResolveTargetReadsThePublicHalfOfAStoredKey: key auth is the case the
// wire can actually carry, and the public half is what makes it possible — the
// helper must be able to say which key it is offering before it is asked to
// sign, and it must never hold the private half.
func TestResolveTargetReadsThePublicHalfOfAStoredKey(t *testing.T) {
	rc := targetTestClient(t)
	key := newStoredKeyFixture(t)

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com:22",
		WithUser("deploy"),
		WithKeySecretID(key.secretID),
		WithCredentials(key.store, key.secretID),
		// The profile's endpoint binding, which is the whole reason this
		// resolution is the coordinator's and not the helper's: a key linked
		// to one host may not be spent on another.
		WithAuthorizedEndpoint("prod.example.com"),
	)
	if err != nil {
		t.Fatalf("ResolveTarget: %v", err)
	}
	if target.Auth != DialAuthKey {
		t.Fatalf("auth = %q, want %q", target.Auth, DialAuthKey)
	}
	if len(target.Keys) != 1 || target.Keys[0].Credential.Kind() != CredentialVault ||
		target.Keys[0].Credential.ID() != string(key.secretID) {
		t.Fatalf("credential = %q, want the key's vault reference", target.Keys)
	}
	if len(target.Keys[0].PublicKey) == 0 {
		t.Fatal("a key target carries no public half, so the helper could not declare which key it offers")
	}
	if string(target.Keys[0].PublicKey) == string(key.privatePEM) {
		t.Fatal("the PRIVATE key was handed over as the public half")
	}
	if string(target.Keys[0].PublicKey) != string(key.publicBlob) {
		t.Fatalf("public half = %x, want the key's own wire blob %x", target.Keys[0].PublicKey, key.publicBlob)
	}
}

// ── default key discovery and an agent's several keys (nocx-50w7p.19) ──────
//
// Two ordinary setups were refusals through the helper before these cases. A
// profile that names NO credential is "connect to this host with my keys", and
// OpenSSH answers it by offering what it finds: the agent's keys and the
// identity files its configuration lists — ssh's own default list when the
// configuration lists none. An agent holding SEVERAL keys is the same shape
// underneath, because only one of them is the key a given host accepts, and not
// necessarily the first.
//
// Both are asserted on the resolved destination, because that is the seam where
// this process decides what a helper may offer and in what order. Everything
// below is about the QUEUE, its order, and the refusals that pair with it.

// resolvingHostFor answers a client whose resolver knows exactly ONE host: the
// identity files ssh's configuration would list for it, in that order.
//
// The list is the resolver's answer rather than a field of the client, which is
// the point of the fixture — discovery reads the same oracle every other
// directive comes from, so what a test hands in here is what ssh -G answered.
func resolvingHostFor(t *testing.T, host string, files ...string) *RealClient {
	t.Helper()
	resolver := NewStubConfigResolver()
	resolver.AddEntry(host, HostConfig{
		HostName: host, User: "deploy", Port: 22, IdentityFiles: files,
	})
	rc, err := NewReal(log.NewSlogAdapter(nil), WithConfigResolver(resolver))
	if err != nil {
		t.Fatalf("NewReal: %v", err)
	}
	t.Cleanup(func() { _ = rc.Close() })
	return rc
}

// identityFileKey writes one real private key into a file with the given name —
// the name ssh itself looks for — and answers its path and signer.
func identityFileKey(t *testing.T, name string) (string, gossh.Signer) {
	t.Helper()
	keyPEM, signer := generateTestKey(t)
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, keyPEM, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path, signer
}

// lockedKey is an encrypted private key file WITH the `.pub` ssh-keygen would
// write beside it: the state a default key is in when it can be OFFERED and
// cannot be signed with here, because `ssh-add` loaded it into an agent once and
// the file on disk stayed locked.
//
// The private half is kept because the fixtures below need to put exactly this
// key into an agent, and the public half because that is what the coordinator
// must still be able to declare.
type lockedKey struct {
	path    string
	public  gossh.PublicKey
	private ed25519.PrivateKey
}

func lockedIdentityFile(t *testing.T, name string) lockedKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	block, err := gossh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("a passphrase"))
	if err != nil {
		t.Fatalf("marshal encrypted key: %v", err)
	}
	path := filepath.Join(t.TempDir(), name)
	if wErr := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); wErr != nil {
		t.Fatalf("write %s: %v", name, wErr)
	}
	if wErr := os.WriteFile(path+".pub", gossh.MarshalAuthorizedKey(signer.PublicKey()), 0o600); wErr != nil {
		t.Fatalf("write %s.pub: %v", name, wErr)
	}
	return lockedKey{path: path, public: signer.PublicKey(), private: priv}
}

// freshAgentKeys generates n private keys in the order they will be added to an
// agent, which is the order the agent will list them in.
func freshAgentKeys(t *testing.T, n int) []any {
	t.Helper()
	keys := make([]any, 0, n)
	for i := range n {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate key %d: %v", i, err)
		}
		keys = append(keys, priv)
	}
	return keys
}

// keyringAgent starts a real ssh-agent holding the given keys, in that order,
// and points SSH_AUTH_SOCK at it — so what is enumerated below is a real agent's
// own listing rather than a slice this test built.
func keyringAgent(t *testing.T, keys ...any) []gossh.PublicKey {
	t.Helper()
	keyring := agent.NewKeyring()
	public := make([]gossh.PublicKey, 0, len(keys))
	for i, key := range keys {
		signer, err := gossh.NewSignerFromKey(key)
		if err != nil {
			t.Fatalf("signer %d: %v", i, err)
		}
		if addErr := keyring.Add(agent.AddedKey{PrivateKey: key, Comment: "nocx-test"}); addErr != nil {
			t.Fatalf("add key %d to the agent: %v", i, addErr)
		}
		public = append(public, signer.PublicKey())
	}
	sock := filepath.Join(storagetest.SocketDir(t), "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = agent.ServeAgent(keyring, conn)
			}()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sock)
	return public
}

// assertOffered compares a destination's key queue against the expected
// description, entry for entry.
//
// The comparison is by ORDER and not by set: a queue in the wrong order is a
// connection that offers the host's key after offering others, which is not the
// same connection. Each entry is decoded into a public key on the way in, so a
// value that is not a public half cannot pass this check at all — which is how
// "the private bytes never cross" is asserted here rather than by a substring
// search.
func assertOffered(t *testing.T, what string, target DialTarget, want []string) {
	t.Helper()
	got := make([]string, 0, len(target.Keys))
	for i, key := range target.Keys {
		pub, err := gossh.ParsePublicKey(key.PublicKey)
		if err != nil {
			t.Fatalf("%s: key %d carries a public half that does not parse: %v", what, i, err)
		}
		got = append(got, string(key.Credential.Kind())+":"+key.Credential.ID()+"="+gossh.FingerprintSHA256(pub))
	}
	if len(got) != len(want) {
		t.Fatalf("%s offers %d key(s) %v, want %d %v", what, len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s offers %v, want %v (first difference at %d)", what, got, want, i)
		}
	}
}

// agentOffer is the description of one agent key: the reference and the public
// half are the same fingerprint, because that IS the reference for an agent key.
func agentOffer(pub gossh.PublicKey) string {
	fp := gossh.FingerprintSHA256(pub)
	return "agent:" + fp + "=" + fp
}

// fileOffer is the same for an identity file.
func fileOffer(path string, pub gossh.PublicKey) string {
	return "file:" + path + "=" + gossh.FingerprintSHA256(pub)
}

// TestResolveTargetDiscoversTheDefaultKeysInTheResolversOrder is the first half
// of the criterion: a profile that names no credential resolves to the identity
// files ssh's own configuration lists, in that order, each carrying a reference
// this process signs through and the public half the helper must declare.
//
// The MISSING file in the middle is the other half of the same rule: ssh offers
// the next key rather than failing, and a home directory holding one default key
// and not the others is the ordinary case rather than a broken one.
func TestResolveTargetDiscoversTheDefaultKeysInTheResolversOrder(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	rsaPath, rsaSigner := identityFileKey(t, "id_rsa")
	absent := filepath.Join(t.TempDir(), "id_ecdsa")
	edPath, edSigner := identityFileKey(t, "id_ed25519")

	rc := resolvingHostFor(t, "prod.example.com", rsaPath, absent, edPath)
	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithoutPasswordPrompt())
	if err != nil {
		t.Fatalf("ResolveTarget with no credential named: %v", err)
	}
	if target.Auth != DialAuthKey {
		t.Fatalf("auth = %q, want %q: a profile naming nothing offers the keys this machine has", target.Auth, DialAuthKey)
	}
	assertOffered(t, "the discovered destination", target, []string{
		fileOffer(rsaPath, rsaSigner.PublicKey()),
		fileOffer(edPath, edSigner.PublicKey()),
	})
}

// A locked identity keeps its place in the queue when its public key
// is available. Resolution never asks for a passphrase.
func TestResolveTargetOffersALockedIdentityWithoutPromptingDuringDiscovery(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	locked := lockedIdentityFile(t, "id_rsa")
	openPath, openSigner := identityFileKey(t, "id_ed25519")

	rc := resolvingHostFor(t, "prod.example.com", locked.path, openPath)
	asker := &countingAsker{}
	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithPasswordRequester(asker))
	if err != nil {
		t.Fatalf("ResolveTarget with a locked first key: %v", err)
	}
	assertOffered(t, "a destination with a locked identity", target, []string{
		fileOffer(locked.path, locked.public),
		fileOffer(openPath, openSigner.PublicKey()),
	})
	if asker.asks != 0 {
		t.Fatalf("discovery raised %d prompt(s), want none before a server accepts the key", asker.asks)
	}
}

func TestResolveTargetOffersASoleLockedIdentityInAProbe(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	locked := lockedIdentityFile(t, "id_ed25519")
	rc := resolvingHostFor(t, "prod.example.com", locked.path)

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithoutPasswordPrompt())
	if err != nil {
		t.Fatalf("ResolveTarget for a probe with a locked key: %v", err)
	}
	assertOffered(t, "a probe with a locked identity", target, []string{
		fileOffer(locked.path, locked.public),
	})
	if target.Auth != DialAuthKey || target.PromptAfterKeys {
		t.Fatalf("auth = %q, promptAfterKeys = %v, want the key without a prompt", target.Auth, target.PromptAfterKeys)
	}
}

// TestResolveTargetDoesNotOfferALockedKeyWithNoPublicHalf pins the LIMITATION
// the passphrase ask inherits (ADR-zb1e12cx): a configuration-named encrypted
// key with no `.pub` beside it has no public half to declare, so it is not
// offered at all. No later change may report a success it did not observe —
// such a key is a connection that needs OpenSSH, not one nocx can sign for.
func TestResolveTargetDoesNotOfferALockedKeyWithNoPublicHalf(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, encryptedTestKey(t), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	// And one open key beside it, so "nothing offered" is not just an empty
	// discovery: the open key is what a working setup still gets.
	openPath, openSigner := identityFileKey(t, "id_ed25519_other")
	rc := resolvingHostFor(t, "prod.example.com", path, openPath)

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"))
	if err != nil {
		t.Fatalf("ResolveTarget with a locked key that has no .pub: %v", err)
	}
	assertOffered(t, "a locked identity with no public half", target, []string{
		fileOffer(openPath, openSigner.PublicKey()),
	})
}

// TestResolveTargetOffersEveryKeyTheAgentHolds is the multi-key half of the
// criterion at the resolution seam: an agent holding three keys resolves to three
// offered keys, in the agent's own order, each naming its own fingerprint.
//
// The end-to-end half — that a host accepting only a LATER key authenticates — is
// the helper's own test against a real ssh server. This one proves the queue
// leaves here whole and in order, which is the half that has to be true first.
func TestResolveTargetOffersEveryKeyTheAgentHolds(t *testing.T) {
	held := keyringAgent(t, freshAgentKeys(t, 3)...)
	if len(held) != 3 {
		t.Fatalf("the fixture's agent holds %d key(s), want 3", len(held))
	}

	rc := targetTestClient(t)
	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithAuthMode("agent"))
	if err != nil {
		t.Fatalf("ResolveTarget with an agent holding several keys: %v", err)
	}
	assertOffered(t, "an agent with three keys", target, []string{
		agentOffer(held[0]), agentOffer(held[1]), agentOffer(held[2]),
	})
}

// TestResolveTargetOffersTheAgentsKeysBeforeTheFiles is OpenSSH's own queue,
// collapsed to the two arms this package has: a key the agent holds is offered
// through the agent, and the identity files the configuration lists follow it.
func TestResolveTargetOffersTheAgentsKeysBeforeTheFiles(t *testing.T) {
	held := keyringAgent(t, freshAgentKeys(t, 1)...)
	filePath, fileSigner := identityFileKey(t, "id_ed25519")

	rc := resolvingHostFor(t, "prod.example.com", filePath)
	target, err := rc.ResolveTarget(context.Background(), "prod.example.com", WithUser("deploy"))
	if err != nil {
		t.Fatalf("ResolveTarget with an agent and a default key file: %v", err)
	}
	assertOffered(t, "an agent key beside an identity file", target, []string{
		agentOffer(held[0]),
		fileOffer(filePath, fileSigner.PublicKey()),
	})
}

// TestResolveTargetHonoursIdentitiesOnly is the directive's own case, and it is
// the one that must not be implemented by switching the agent off.
//
// The setup is why the directive exists: an agent holding two keys, of which the
// configuration names one — and that one is ENCRYPTED on disk, so the only party
// that can sign for it is the agent. Dropping the agent's keys wholesale would
// refuse this connection; the answer is the agent's copy of the key the
// configuration names, and nothing else.
func TestResolveTargetHonoursIdentitiesOnly(t *testing.T) {
	named := lockedIdentityFile(t, "id_ed25519")
	unnamed, err := gossh.NewSignerFromKey(freshAgentKeys(t, 1)[0])
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	held := keyringAgent(t, named.private, freshAgentKeys(t, 1)[0])
	if gossh.FingerprintSHA256(held[0]) != gossh.FingerprintSHA256(named.public) {
		t.Fatalf("the agent's first key is not the one the locked file names")
	}

	resolver := NewStubConfigResolver()
	resolver.AddEntry("prod.example.com", HostConfig{
		HostName: "prod.example.com", User: "deploy", Port: 22,
		IdentityFiles: []string{named.path}, IdentitiesOnly: true,
	})
	strict, err := NewReal(log.NewSlogAdapter(nil), WithConfigResolver(resolver))
	if err != nil {
		t.Fatalf("NewReal: %v", err)
	}
	t.Cleanup(func() { _ = strict.Close() })

	target, err := strict.ResolveTarget(context.Background(), "prod.example.com", WithUser("deploy"))
	if err != nil {
		t.Fatalf("ResolveTarget under IdentitiesOnly: %v", err)
	}
	assertOffered(t, "IdentitiesOnly with one named key", target, []string{
		agentOffer(held[0]),
	})
	if gossh.FingerprintSHA256(unnamed.PublicKey()) == gossh.FingerprintSHA256(held[1]) {
		t.Fatal("the fixture built one key twice; the suppression below would prove nothing")
	}

	// The same destination WITHOUT the directive offers the agent's other key
	// too, which is exactly what the directive exists to suppress.
	loose := resolvingHostFor(t, "prod.example.com", named.path)
	target, err = loose.ResolveTarget(context.Background(), "prod.example.com", WithUser("deploy"))
	if err != nil {
		t.Fatalf("ResolveTarget without IdentitiesOnly: %v", err)
	}
	assertOffered(t, "the same destination without IdentitiesOnly", target, []string{
		agentOffer(held[0]), agentOffer(held[1]),
	})
}

// TestResolveTargetRefusesWhenNoDefaultKeyIsPresent is the paired refusal: a home
// directory with no key ssh would offer, and no agent, is ErrNoAuthMethod with no
// mode — nothing was named and nothing was found — and it is NOT a dial with no
// method. The same connection with a person who can be asked still reaches the
// prompt rung, which is the ladder's last resort rather than a second attempt at
// the key.
func TestResolveTargetRefusesWhenNoDefaultKeyIsPresent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	rc := resolvingHostFor(t, "prod.example.com",
		filepath.Join(t.TempDir(), "id_rsa"),
		filepath.Join(t.TempDir(), "id_ed25519"),
	)

	_, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithoutPasswordPrompt())
	var noMethod *ErrNoAuthMethod
	if !errors.As(err, &noMethod) {
		t.Fatalf("a destination with nothing to offer = %v (%T), want *ErrNoAuthMethod", err, err)
	}

	asked, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithPasswordRequester(&countingAsker{}))
	if err != nil {
		t.Fatalf("a destination with nothing to offer but a person to ask: %v", err)
	}
	if asked.Auth != DialAuthInteractive {
		t.Fatalf("auth = %q, want %q: the prompt rung is the ladder's last resort", asked.Auth, DialAuthInteractive)
	}
}

// TestResolveTargetDoesNotRekeyAProfileThatBindsAPassword guards the discovery
// arm's boundary: a connection whose profile binds a stored password resolves to
// that PASSWORD even with a default key on disk and a key in the agent.
//
// "Nothing was declared" is what the discovery arm means, and this is what
// "nothing" has to keep meaning. Those default key paths come before the password
// rung in the ladder, so a discovery that ran one arm earlier would silently
// re-key every profile that binds a password to whichever key happens to sit in
// the person's home.
func TestResolveTargetDoesNotRekeyAProfileThatBindsAPassword(t *testing.T) {
	keyringAgent(t, freshAgentKeys(t, 1)...)
	filePath, _ := identityFileKey(t, "id_ed25519")

	rc := resolvingHostFor(t, "prod.example.com", filePath)
	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithCredentials(nil, credential.SecretID("written-down-password")),
	)
	if err != nil {
		t.Fatalf("ResolveTarget with a stored password: %v", err)
	}
	if target.Auth != DialAuthPassword {
		t.Fatalf("auth = %q, want %q: a stored password is what the profile declared", target.Auth, DialAuthPassword)
	}
	if len(target.Keys) != 0 {
		t.Fatalf("the destination offers %v; a profile that binds a password is not dialed with a key", target.Keys)
	}
	if got, want := target.Credential.String(), "vault:written-down-password"; got != want {
		t.Fatalf("credential = %q, want %q", got, want)
	}
}

// TestResolveTargetHonoursTheChosenMethodOverAStaleKeyBinding is the same
// boundary for a profile that still NAMES a key after the person switched its
// method to Password (nocx-rlb9u): a form that changes "how" does not always
// clear "what", so the explicit method — not the leftover binding — decides
// which credential is presented. Without the filter the previous profile's key
// was tried first, and a password destination answered "no supported methods
// remain" about a key the person had already abandoned.
//
// The pair is the point. The SAME key file is honoured under publicKey and
// ignored under password, because "the stale key was filtered" and "keys stopped
// working here" are different claims, and only the second would be left standing
// by a filter that deleted the key cases instead of gating them.
func TestResolveTargetHonoursTheChosenMethodOverAStaleKeyBinding(t *testing.T) {
	keyPath := writeTestKeyFile(t)

	// The method the person chose, and a key binding the form left behind.
	passwordTarget, err := targetTestClient(t).ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithAuthMode("password"),
		WithKeyFile(keyPath),
		WithCredentials(nil, credential.SecretID("stored-password")),
	)
	if err != nil {
		t.Fatalf("ResolveTarget for a password profile with a stale key binding: %v", err)
	}
	if passwordTarget.Auth != DialAuthPassword {
		t.Fatalf("auth = %q, want %q: the chosen method outranks a key the profile no longer means",
			passwordTarget.Auth, DialAuthPassword)
	}
	if len(passwordTarget.Keys) != 0 {
		t.Fatalf("the destination offers %v; a password profile is not dialed with the key it left behind",
			passwordTarget.Keys)
	}

	// The same key, under the method that means it.
	keyTarget, err := targetTestClient(t).ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithAuthMode("publicKey"),
		WithKeyFile(keyPath),
	)
	if err != nil {
		t.Fatalf("ResolveTarget for a publicKey profile: %v", err)
	}
	if keyTarget.Auth != DialAuthKey || len(keyTarget.Keys) != 1 {
		t.Fatalf("auth = %q with %d key(s), want %q with the one key the profile named",
			keyTarget.Auth, len(keyTarget.Keys), DialAuthKey)
	}
}

// TestResolveTargetRefusesAModeOutsideTheVocabulary: the methods are a CLOSED
// set — "", password, publicKey, agent, keyboardInteractive, the same five
// internal/profile declares and the frontend's union offers — and a value outside
// it is a profile that says nothing this process can honour. It is REFUSED by
// name rather than read as the near-miss it resembles: `key` and `publickey` are
// the spellings of internal kinds and of nothing a profile can hold, and an
// alias for them would be a second answer to "which method is this" that no
// surface in the product writes.
//
// A stored value wins no exception: the profile store refuses this spelling on
// the way in, but a document written before it did — or edited by hand — still
// reaches the dial, so this is the shape it has to answer for. The refusal names
// the mode because the fix is a profile edit and not a host to go and look at.
func TestResolveTargetRefusesAModeOutsideTheVocabulary(t *testing.T) {
	_, err := targetTestClient(t).ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"),
		WithAuthMode("key"),
		WithKeyFile(writeTestKeyFile(t)),
	)
	var noMethod *ErrNoAuthMethod
	if !errors.As(err, &noMethod) {
		t.Fatalf("ResolveTarget with mode %q = %v, want *ErrNoAuthMethod", "key", err)
	}
	if noMethod.Mode != "key" {
		t.Fatalf("the refusal names mode %q, want the value the profile holds", noMethod.Mode)
	}
}

// ── the rung that follows discovered keys (nocx-1ebrs.44) ─────────────────
//
// A connection that names NO credential and NO mode is the ordinary "connect
// with my keys" — and on a host that wants a password, ssh itself prompts
// after the keys fail. The helper wire carried ONE auth kind per dial, so the
// same host from the connect UI ended in "no supported methods remain" with
// no way to ask. The destination now carries the prompt rung beside its keys.

// TestResolveTargetFollowsDiscoveredKeysWithThePromptRung: auto mode, keys
// discovered, a person available — the destination offers the key queue AND
// the rung after it.
func TestResolveTargetFollowsDiscoveredKeysWithThePromptRung(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	keyPath, signer := identityFileKey(t, "id_ed25519")
	rc := resolvingHostFor(t, "prod.example.com", keyPath)
	asker := &countingAsker{}

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithPasswordRequester(asker))
	if err != nil {
		t.Fatalf("ResolveTarget: %v", err)
	}
	if target.Auth != DialAuthKey {
		t.Fatalf("auth = %q, want %q: the keys are still what is offered first", target.Auth, DialAuthKey)
	}
	if !target.PromptAfterKeys {
		t.Fatal("the destination carries no rung after its keys: a host that rejects them ends in 'no supported methods remain' with no way to ask (nocx-1ebrs.44)")
	}
	// Resolution ASKS nobody: the rung is an offer the helper makes when the
	// server challenges, not a dialog raised before the dial.
	if asker.asks != 0 {
		t.Fatalf("resolution raised %d ask(s); the prompt belongs to the handshake, not to ResolveTarget", asker.asks)
	}
	_ = signer
}

// TestResolveTargetFollowsDiscoveredKeysWithNoRungWhenNobodyCanAnswer is the
// probe's half of the same arm: the requester taken off, the keys offered
// alone. A probe answers a question the product asked itself and may not stop
// to ask a person.
func TestResolveTargetFollowsDiscoveredKeysWithNoRungWhenNobodyCanAnswer(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	keyPath, _ := identityFileKey(t, "id_ed25519")
	rc := resolvingHostFor(t, "prod.example.com", keyPath)

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithoutPasswordPrompt())
	if err != nil {
		t.Fatalf("ResolveTarget: %v", err)
	}
	if target.Auth != DialAuthKey {
		t.Fatalf("auth = %q, want %q", target.Auth, DialAuthKey)
	}
	if target.PromptAfterKeys {
		t.Fatal("a probe's destination offers the prompt rung after its keys; a probe may not raise a dialog")
	}
}

// TestResolveTargetExplicitPublicKeyModeOffersNoRungAfterTheKeys: a
// connection set to publicKey means keys — the person chose a method, and a
// password prompt after it would be the connection overriding its own mode.
func TestResolveTargetExplicitPublicKeyModeOffersNoRungAfterTheKeys(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")

	keyPath, _ := identityFileKey(t, "id_ed25519")
	rc := resolvingHostFor(t, "prod.example.com", keyPath)
	asker := &countingAsker{}

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithAuthMode("publicKey"), WithPasswordRequester(asker))
	if err != nil {
		t.Fatalf("ResolveTarget: %v", err)
	}
	if target.Auth != DialAuthKey || target.PromptAfterKeys {
		t.Fatalf("auth = %q promptAfterKeys = %v, want keys with no rung after them: the connection named publicKey",
			target.Auth, target.PromptAfterKeys)
	}
}

// TestResolveTargetInteractiveCarriesNoRungAfterKeys covers the wire's other
// direction: the interactive identity and the password identity name no keys,
// so the fallback flag has nothing to follow and must not travel.
func TestResolveTargetInteractiveCarriesNoRungAfterKeys(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	rc := targetTestClient(t)
	asker := &countingAsker{}

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithPasswordRequester(asker))
	if err != nil {
		var noMethod *ErrNoAuthMethod
		if errors.As(err, &noMethod) {
			return // no keys on this machine and none configured: the refusal is the answer
		}
		t.Fatalf("ResolveTarget: %v", err)
	}
	if target.Auth == DialAuthKey {
		t.Skip("this machine discovered keys; the interactive arm is not the case under test here")
	}
	if target.PromptAfterKeys {
		t.Fatalf("auth %q carries the after-keys flag; there are no keys for it to follow", target.Auth)
	}
}

// TestWireDestinationCarriesTheRungBesideItsKeys: the flag crosses the wire
// conversion ONCE, on a key identity, and is absent from the kinds that name
// no keys.
func TestWireDestinationCarriesTheRungBesideItsKeys(t *testing.T) {
	keyPath, _ := identityFileKey(t, "id_ed25519")
	rc := resolvingHostFor(t, "prod.example.com", keyPath)
	asker := &countingAsker{}

	target, err := rc.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithPasswordRequester(asker))
	if err != nil {
		t.Fatalf("ResolveTarget: %v", err)
	}
	d := WireDestination(target)
	if !d.Identity.PromptAfterKeys {
		t.Fatal("the wire identity carries no promptAfterKeys: the helper would offer the keys alone and stop")
	}

	// And the interactive kind, resolved where nothing else exists, carries
	// no flag — the schema forbids it there, and so does the conversion.
	t.Setenv("SSH_AUTH_SOCK", "")
	locked := lockedIdentityFile(t, "id_ed25519")
	if removeErr := os.Remove(locked.path + ".pub"); removeErr != nil {
		t.Fatal(removeErr)
	}
	rc2 := resolvingHostFor(t, "prod.example.com", locked.path)
	target2, err := rc2.ResolveTarget(context.Background(), "prod.example.com",
		WithUser("deploy"), WithPasswordRequester(asker))
	if err != nil {
		t.Fatalf("ResolveTarget (locked key): %v", err)
	}
	if target2.Auth != DialAuthInteractive {
		t.Fatalf("auth = %q, want %q: discovery has no public half to offer", target2.Auth, DialAuthInteractive)
	}
	d2 := WireDestination(target2)
	if d2.Identity.PromptAfterKeys {
		t.Fatal("the interactive identity carries promptAfterKeys; the schema refuses it there and so should the conversion")
	}
}

// TestDialCredentialSaysWhichArmsUseAVaultSecret pins the questions the
// carrier decision and the refused sign-in's sentence ask, arm by arm. They are asked about the SAME four facts
// the dial is built from, so a row here is the statement "this is what the
// ladder would sign with" — and the system's ssh can be handed a key FILE and
// a question, but nothing the Vault holds (ALX-3630).
func TestDialCredentialSaysWhichArmsUseAVaultSecret(t *testing.T) {
	for _, tc := range []struct {
		name  string
		d     DialCredential
		owns  bool
		vault bool
		words string
	}{
		{
			name: "a stored key", d: DialCredential{KeySecretID: "vault-key"}, owns: true, vault: true,
			words: "the key stored in the Vault",
		},
		{
			name: "a stored password", d: DialCredential{PasswordSecretID: "vault-password"}, owns: true, vault: true,
			words: "the password stored in the Vault",
		},
		{
			name: "a key file", d: DialCredential{KeyFile: "/home/person/.ssh/id_ed25519"}, owns: true,
			words: "the key file this connection names",
		},
		{
			name: "the agent the profile asks for", d: DialCredential{Mode: "agent", PasswordSecretID: "vault-password"},
			words: "the key in your SSH agent",
		},
		{
			name:  "discovery, with a password left behind on a publicKey profile",
			d:     DialCredential{Mode: "publicKey", PasswordSecretID: "unused"},
			words: "the keys OpenSSH finds on this machine, and the password nocx asks for",
		},
		{
			name: "the person's own answer", d: DialCredential{Mode: "keyboardInteractive"}, owns: true,
			words: "the answers to the server's sign-in questions",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.d.OwnsIdentity(); got != tc.owns {
				t.Errorf("OwnsIdentity = %v, want %v", got, tc.owns)
			}
			if got := tc.d.UsesVaultSecret(); got != tc.vault {
				t.Errorf("UsesVaultSecret = %v, want %v", got, tc.vault)
			}
			if got, _ := tc.d.Describe(); got != tc.words {
				t.Errorf("Describe = %q, want %q", got, tc.words)
			}
			if _, check := tc.d.Describe(); check == "" {
				t.Error("Describe returned no check for a person to make")
			}
		})
	}
}
