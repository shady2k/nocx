//go:build nocx_local_ssh

package app

// The coordinator's half of the helper's ssh connection, tested against the
// things it delegates to rather than against a description of them: material
// comes from a stanced resolver, host keys from a real known_hosts file, and
// signatures from the same signer construction the dial path uses.
//
// What is NOT here is the ssh server: a coordinator does not dial in these
// handlers, it answers questions about material and trust, so the fixture this
// file needs is a key and a file. The end-to-end path — a real server, a real
// helper, a real probe — is internal/helper/sshsvc's.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/vault"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// fakeSecrets is the stanced resolver this file hands the handlers: one method,
// scripted. The real resolver's stance machinery has its own tests in
// internal/credential; what these tests are about is what a handler DOES with
// the answer, including the answer "the vault will not open".
type fakeSecrets struct {
	mu       sync.Mutex
	material map[credential.SecretID][]byte
	err      error
	asked    []credential.SecretID
}

func (f *fakeSecrets) Resolve(_ context.Context, id credential.SecretID, _ credential.Stance) (credential.Secret, error) {
	f.mu.Lock()
	f.asked = append(f.asked, id)
	err := f.err
	material, ok := f.material[id]
	f.mu.Unlock()
	if err != nil {
		return credential.Secret{}, err
	}
	if !ok {
		return credential.Secret{}, vault.ErrSecretNotFound
	}
	return credential.NewSecretBytes(material), nil
}

func (f *fakeSecrets) resolvedIDs() []credential.SecretID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]credential.SecretID(nil), f.asked...)
}

// reverseFixture is one coordinator's answers.
type reverseFixture struct {
	handlers *helperReverse
	secrets  *fakeSecrets
	client   *ssh.RealClient
	host     string
}

func newReverseFixture(t *testing.T, material map[credential.SecretID][]byte) *reverseFixture {
	t.Helper()
	storagetest.SetHome(t, t.TempDir())
	client, err := ssh.NewReal(log.NewSlogAdapter(nil))
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	secrets := &fakeSecrets{material: material}
	return &reverseFixture{
		handlers: &helperReverse{client: client, secrets: secrets, log: logtest.Slog(t)},
		secrets:  secrets,
		client:   client,
		host:     "example.test:22",
	}
}

func testKeyMaterial(t *testing.T, passphrase string) (pemBytes []byte, signer gossh.Signer) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer, err = gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = gossh.MarshalPrivateKey(priv, "nocx-test")
	} else {
		block, err = gossh.MarshalPrivateKeyWithPassphrase(priv, "nocx-test", []byte(passphrase))
	}
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	return pem.EncodeToMemory(block), signer
}

// testRSAKeyMaterial is the same pair for an RSA key, which is the type whose
// own type string is NOT the algorithm a modern server accepts
// (nocx-1ebrs.17).
func testRSAKeyMaterial(t *testing.T, passphrase string) (pemBytes []byte, signer gossh.Signer) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	signer, err = gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = gossh.MarshalPrivateKey(priv, "nocx-test-rsa")
	} else {
		block, err = gossh.MarshalPrivateKeyWithPassphrase(priv, "nocx-test-rsa", []byte(passphrase))
	}
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	return pem.EncodeToMemory(block), signer
}

func params(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return raw
}

func reverseRefusalCode(t *testing.T, err error) string {
	t.Helper()
	var refusal *proto.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("error %v is not a helper refusal, so the caller cannot act on it", err)
	}
	return refusal.Code
}

// ── secret ─────────────────────────────────────────────────────────────

func TestTheSecretHandlerReadsTheMaterialTheReferenceNames(t *testing.T) {
	f := newReverseFixture(t, map[credential.SecretID][]byte{"cred-1": []byte("hunter2")})

	result, err := f.handlers.secret(context.Background(), params(t, proto.SecretParams{
		Credential: proto.SSHCredential{Ref: ssh.VaultRef("cred-1").String()},
		Purpose:    proto.PurposePassword,
	}))
	if err != nil {
		t.Fatalf("secret: %v", err)
	}
	got, ok := result.(proto.SecretResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.SecretResult", result)
	}
	if string(got.Secret) != "hunter2" {
		t.Fatalf("secret = %q, want the stored material", got.Secret)
	}
	if ids := f.secrets.resolvedIDs(); len(ids) != 1 || ids[0] != "cred-1" {
		t.Fatalf("resolved %v, want exactly the reference the helper asked for", ids)
	}
}

// TestTheSecretHandlerRefusesASealedVaultByItsOwnName is the pair that matters
// most in this file: a vault that will not open is not "wrong password", and
// the code that says so is the one the coordinator's own caller turns into the
// unlock sheet it already owns.
func TestTheSecretHandlerRefusesASealedVaultByItsOwnName(t *testing.T) {
	f := newReverseFixture(t, map[credential.SecretID][]byte{"cred-1": []byte("hunter2")})
	f.secrets.err = vault.ErrVaultSealed

	_, err := f.handlers.secret(context.Background(), params(t, proto.SecretParams{
		Credential: proto.SSHCredential{Ref: ssh.VaultRef("cred-1").String()},
		Purpose:    proto.PurposePassword,
	}))
	if code := reverseRefusalCode(t, err); code != proto.ErrCodeVaultSealed {
		t.Fatalf("code = %q, want %q", code, proto.ErrCodeVaultSealed)
	}
}

func TestTheSecretHandlerRefusesWhatItCannotResolve(t *testing.T) {
	f := newReverseFixture(t, map[credential.SecretID][]byte{
		"cred-1": []byte("pw"),
		"empty":  {},
	})
	cases := []struct {
		name   string
		params proto.SecretParams
		code   string
	}{
		{
			"a purpose this coordinator does not know",
			proto.SecretParams{Credential: proto.SSHCredential{Ref: ssh.VaultRef("cred-1").String()}, Purpose: "otp"},
			proto.ErrCodeBadParams,
		},
		{
			"a passphrase asked for by a credential that has none",
			proto.SecretParams{Credential: proto.SSHCredential{Ref: ssh.VaultRef("cred-1").String()}, Purpose: proto.PurposePassphrase},
			proto.ErrCodeBadParams,
		},
		{
			"a credential reference with nothing behind it",
			proto.SecretParams{Credential: proto.SSHCredential{Ref: ssh.VaultRef("no-such-id").String()}, Purpose: proto.PurposePassword},
			"",
		},
		{
			"stored material that is empty",
			proto.SecretParams{Credential: proto.SSHCredential{Ref: ssh.VaultRef("empty").String()}, Purpose: proto.PurposePassword},
			"",
		},
	}
	for _, tc := range cases {
		_, err := f.handlers.secret(context.Background(), params(t, tc.params))
		if err == nil {
			t.Errorf("%s was answered", tc.name)
			continue
		}
		if tc.code == "" {
			// An unrecognised failure stays `internal`, which is the honest
			// answer: a caller can do nothing with a code invented for it.
			var refusal *proto.Refusal
			if errors.As(err, &refusal) {
				t.Errorf("%s produced the code %q, want an unclassified failure", tc.name, refusal.Code)
			}
			continue
		}
		if code := reverseRefusalCode(t, err); code != tc.code {
			t.Errorf("%s: code = %q, want %q", tc.name, code, tc.code)
		}
	}
}

// ── sign ───────────────────────────────────────────────────────────────

func TestTheSignHandlerSignsWithTheStoredKey(t *testing.T) {
	keyPEM, signer := testKeyMaterial(t, "")
	f := newReverseFixture(t, map[credential.SecretID][]byte{"key-1": keyPEM})

	challenge := []byte("the handshake's challenge")
	result, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String()},
		Challenge:  challenge,
		Algorithm:  signer.PublicKey().Type(),
	}))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	got, ok := result.(proto.SignResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.SignResult", result)
	}
	var sig gossh.Signature
	if err := gossh.Unmarshal(got.Signature, &sig); err != nil {
		t.Fatalf("the signature is not an ssh signature: %v", err)
	}
	if err := signer.PublicKey().Verify(challenge, &sig); err != nil {
		t.Fatalf("the signature does not verify against the key: %v", err)
	}
	// The key's bytes are not in the answer — the signature is, and a signature
	// is what a signature is for.
	if bytesContainsAny(got.Signature, keyPEM) {
		t.Fatal("the key's own bytes came back in the signature")
	}
}

// TestTheSignHandlerSignsWithTheAlgorithmTheRequestNames is nocx-1ebrs.17's
// coordinator half: the helper negotiated `rsa-sha2-512` with the server, and
// the signature that comes back is made with THAT algorithm rather than with
// the key's own type.
//
// The failure this is the refusal-of is the one the server's journal recorded:
// a signature made with `ssh-rsa` (SHA-1) for an RSA key whose credential was
// correct, refused by a host that has excluded it since OpenSSH 8.8. The
// algorithm is asserted on the signature BLOB's own format field, because that
// is what the server reads — an assertion on the request would only repeat what
// the test asked for.
func TestTheSignHandlerSignsWithTheAlgorithmTheRequestNames(t *testing.T) {
	keyPEM, signer := testRSAKeyMaterial(t, "")
	f := newReverseFixture(t, map[credential.SecretID][]byte{"key-1": keyPEM})

	challenge := []byte("the handshake's challenge")
	for _, algorithm := range []string{gossh.KeyAlgoRSASHA512, gossh.KeyAlgoRSASHA256} {
		result, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
			Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String()},
			Challenge:  challenge,
			Algorithm:  algorithm,
		}))
		if err != nil {
			t.Fatalf("sign as %s: %v", algorithm, err)
		}
		got, ok := result.(proto.SignResult)
		if !ok {
			t.Fatalf("result type = %T, want proto.SignResult", got)
		}
		var sig gossh.Signature
		if err := gossh.Unmarshal(got.Signature, &sig); err != nil {
			t.Fatalf("the signature is not an ssh signature: %v", err)
		}
		if sig.Format != algorithm {
			t.Fatalf("the signature's own format is %q, want %q — %q is SHA-1 and the host refused it "+
				"with `signature algorithm ssh-rsa not in PubkeyAcceptedAlgorithms`",
				sig.Format, algorithm, gossh.KeyAlgoRSA)
		}
		if err := signer.PublicKey().Verify(challenge, &sig); err != nil {
			t.Fatalf("the %s signature does not verify against the key: %v", algorithm, err)
		}
	}
}

// TestTheSignHandlerRefusesAnAlgorithmItsKeyCannotProduce is the paired refusal,
// and it is about the ALGORITHM rather than about the key: an ed25519 key asked
// to sign as `ssh-rsa` is a request this coordinator cannot honour, and saying
// so is what stops it signing with something else and letting the server answer
// "no supported methods remain".
func TestTheSignHandlerRefusesAnAlgorithmItsKeyCannotProduce(t *testing.T) {
	keyPEM, signer := testKeyMaterial(t, "")
	f := newReverseFixture(t, map[credential.SecretID][]byte{"key-1": keyPEM})

	_, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String()},
		Challenge:  []byte("a challenge"),
		Algorithm:  gossh.KeyAlgoRSA,
	}))
	if code := reverseRefusalCode(t, err); code != proto.ErrCodeBadParams {
		t.Fatalf("code = %q (err %v), want %q: a %s key cannot sign as %s, and that is a bad request "+
			"rather than a vault that would not open", code, err, proto.ErrCodeBadParams,
			signer.PublicKey().Type(), gossh.KeyAlgoRSA)
	}
}

// TestTheSignHandlerUnlocksAnEncryptedKeyWithItsPassphrase is the half of the
// credential shape that only exists for this: `passphraseRef` is a reference,
// the coordinator resolves it, and the helper never sees either half.
func TestTheSignHandlerUnlocksAnEncryptedKeyWithItsPassphrase(t *testing.T) {
	const passphrase = "correct horse"
	keyPEM, signer := testKeyMaterial(t, passphrase)
	f := newReverseFixture(t, map[credential.SecretID][]byte{
		"key-1":      keyPEM,
		"key-1-pass": []byte(passphrase),
	})

	challenge := []byte("another challenge")
	result, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String(), PassphraseRef: ssh.VaultRef("key-1-pass").String()},
		Challenge:  challenge,
		Algorithm:  signer.PublicKey().Type(),
	}))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	got, ok := result.(proto.SignResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.SignResult", result)
	}
	var sig gossh.Signature
	if err := gossh.Unmarshal(got.Signature, &sig); err != nil {
		t.Fatalf("the signature is not an ssh signature: %v", err)
	}
	if err := signer.PublicKey().Verify(challenge, &sig); err != nil {
		t.Fatalf("the signature does not verify: %v", err)
	}
}

// TestTheSignHandlerReportsALockedKeyAsNeedsInteractive is that case's refusal
// half: the key is fine, it is locked, and the answer is the one the probe
// vocabulary already has for "a person has to be asked".
func TestTheSignHandlerReportsALockedKeyAsNeedsInteractive(t *testing.T) {
	keyPEM, signer := testKeyMaterial(t, "the passphrase nobody stored")
	f := newReverseFixture(t, map[credential.SecretID][]byte{"key-1": keyPEM})

	_, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String()},
		Challenge:  []byte("challenge"),
		Algorithm:  signer.PublicKey().Type(),
	}))
	if code := reverseRefusalCode(t, err); code != proto.ErrCodeNeedsInteractive {
		t.Fatalf("code = %q, want %q", code, proto.ErrCodeNeedsInteractive)
	}
}

// ── the passphrase of a config-named encrypted key (ADR-zb1e12cx) ───────

// encryptedKeyFile writes an encrypted private key and its `.pub` beside it,
// the way the configuration names one, and answers the path.
func encryptedKeyFile(t *testing.T, passphrase string) (path string, signer gossh.Signer) {
	t.Helper()
	keyPEM, signer := testKeyMaterial(t, passphrase)
	dir := t.TempDir()
	path = filepath.Join(dir, "id_rsa")
	if err := os.WriteFile(path, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.WriteFile(path+".pub", gossh.MarshalAuthorizedKey(signer.PublicKey()), 0o600); err != nil {
		t.Fatalf("write public half: %v", err)
	}
	return path, signer
}

// passphraseAttempt is the context a helper sends for a dial a person started.
func passphraseAttempt(id string, interactive bool) *proto.SignAttempt {
	return &proto.SignAttempt{
		ID: id, Connection: "macmini", ProfileID: "profile-1",
		Host: "example.test", Port: 22, User: "deploy",
		Interactive: interactive,
	}
}

// beginFileAttempt records the dial a sign below belongs to, exactly as a pane
// open does, and answers the fixture with the asker and registry wired.
func beginFileAttempt(t *testing.T, f *reverseFixture, path string, public gossh.PublicKey, asker ssh.ConnectionPasswordRequester) (string, func()) {
	t.Helper()
	reg := &attemptRegistry{}
	f.handlers.prompts = &helperPrompt{asker: asker, attempts: reg, log: logtest.Slog(t)}
	return reg.begin(t.Context(), ssh.DialTarget{
		DialEndpoint: ssh.DialEndpoint{
			Host: "example.test", Port: 22, User: "deploy",
			Auth:           ssh.DialAuthKey,
			Keys:           []ssh.DialKey{{Credential: ssh.FileRef(path), PublicKey: public.Marshal()}},
			ConnectionName: "macmini",
			ProfileID:      "profile-1",
		},
	})
}

// TestTheSignHandlerAsksForAConfigKeysPassphraseOnceAndSigns is the card's
// unit-level acceptance: an encrypted key the configuration names gets its
// passphrase asked for through the shipped seam, once, and the challenge is
// signed with it. Nothing about the answer is stored.
func TestTheSignHandlerAsksForAConfigKeysPassphraseOnceAndSigns(t *testing.T) {
	const passphrase = "the passphrase that opens this key"
	path, signer := encryptedKeyFile(t, passphrase)
	f := newReverseFixture(t, nil)
	asker := &promptAsker{answer: passphrase}
	id, end := beginFileAttempt(t, f, path, signer.PublicKey(), asker)
	defer end()

	challenge := []byte("the challenge the server asked to be signed")
	result, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.FileRef(path).String()},
		Challenge:  challenge,
		Algorithm:  signer.PublicKey().Type(),
		Attempt:    passphraseAttempt(id, true),
	}))
	if err != nil {
		t.Fatalf("sign with an answered passphrase: %v", err)
	}
	got, ok := result.(proto.SignResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.SignResult", result)
	}
	var sig gossh.Signature
	if err := gossh.Unmarshal(got.Signature, &sig); err != nil {
		t.Fatalf("the signature is not an ssh signature: %v", err)
	}
	if err := signer.PublicKey().Verify(challenge, &sig); err != nil {
		t.Fatalf("the signature does not verify: %v", err)
	}

	asked := asker.questions()
	if len(asked) != 1 {
		t.Fatalf("the person was asked %d time(s), want exactly one", len(asked))
	}
	if asked[0].Kind != ssh.AskPassphrase {
		t.Fatalf("the ask's kind = %q, want %q", asked[0].Kind, ssh.AskPassphrase)
	}
	if asked[0].Key != path {
		t.Fatalf("the ask names key %q, want %q", asked[0].Key, path)
	}
	if asked[0].KeyFingerprint != gossh.FingerprintSHA256(signer.PublicKey()) {
		t.Fatalf("the ask's fingerprint = %q, want %q", asked[0].KeyFingerprint, gossh.FingerprintSHA256(signer.PublicKey()))
	}
	if asked[0].Host != "example.test" || asked[0].User != "deploy" || asked[0].Connection != "macmini" {
		t.Fatalf("the ask does not name the connection it belongs to: %+v", asked[0])
	}
}

// TestTheSignHandlerAsksAboutNoKeyItJustAnswered is the one-ask bound: a wrong
// passphrase is ONE typed refusal, and the handler does not ask again.
func TestTheSignHandlerAsksAboutNoKeyItJustAnswered(t *testing.T) {
	path, signer := encryptedKeyFile(t, "the right passphrase")
	f := newReverseFixture(t, nil)
	asker := &promptAsker{answer: "the wrong passphrase"}
	id, end := beginFileAttempt(t, f, path, signer.PublicKey(), asker)
	defer end()

	request := params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.FileRef(path).String()},
		Challenge:  []byte("challenge"),
		Algorithm:  signer.PublicKey().Type(),
		Attempt:    passphraseAttempt(id, true),
	})
	for range 2 {
		_, err := f.handlers.sign(t.Context(), request)
		if code := reverseRefusalCode(t, err); code != proto.ErrCodeNeedsInteractive {
			t.Fatalf("code = %q, want %q after a wrong passphrase", code, proto.ErrCodeNeedsInteractive)
		}
	}
	if got := len(asker.questions()); got != 1 {
		t.Fatalf("the person was asked %d time(s), want one — a wrong answer is not retried", got)
	}
}

// TestTheSignHandlerDoesNotAskWhenTheAttemptIsNotInFlight is the binding's
// negative half: the helper's `interactive` flag alone raises nothing. This is
// what a background reconnect looks like — the helper dials on its own, the
// coordinator has no attempt open, and the pane waits for a person instead of a
// dialog appearing out of nowhere.
func TestTheSignHandlerDoesNotAskWhenTheAttemptIsNotInFlight(t *testing.T) {
	path, signer := encryptedKeyFile(t, "the passphrase")
	f := newReverseFixture(t, nil)
	asker := &promptAsker{answer: "the passphrase"}
	// The registry is wired, but this dial was never begun.
	f.handlers.prompts = &helperPrompt{asker: asker, attempts: &attemptRegistry{}, log: logtest.Slog(t)}

	_, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.FileRef(path).String()},
		Challenge:  []byte("challenge"),
		Algorithm:  signer.PublicKey().Type(),
		Attempt:    passphraseAttempt("unregistered", true),
	}))
	if code := reverseRefusalCode(t, err); code != proto.ErrCodeNeedsInteractive {
		t.Fatalf("code = %q, want %q", code, proto.ErrCodeNeedsInteractive)
	}
	if got := len(asker.questions()); got != 0 {
		t.Fatalf("a sign for an attempt that is not in flight asked %d question(s), want none", got)
	}
}

// TestTheSignHandlerDoesNotAskOnAProbeOrAReconnect is the other half of the
// binding: a probe or reconnect cannot borrow the permission of
// an identical pane open that happens to be in flight.
func TestTheSignHandlerDoesNotAskOnAProbeOrAReconnect(t *testing.T) {
	for _, tc := range []struct {
		name        string
		allowAsk    bool
		interactive bool
	}{
		{name: "a probe never asks", allowAsk: false, interactive: true},
		{name: "a helper that claims interactive still needs the coordinator's leave", allowAsk: true, interactive: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, signer := encryptedKeyFile(t, "the passphrase")
			f := newReverseFixture(t, nil)
			asker := &promptAsker{answer: "the passphrase"}
			id, end := beginFileAttempt(t, f, path, signer.PublicKey(), asker)
			defer end()
			if !tc.allowAsk {
				id = ""
			}

			_, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
				Credential: proto.SSHCredential{Ref: ssh.FileRef(path).String()},
				Challenge:  []byte("challenge"),
				Algorithm:  signer.PublicKey().Type(),
				Attempt:    passphraseAttempt(id, tc.interactive),
			}))
			if code := reverseRefusalCode(t, err); code != proto.ErrCodeNeedsInteractive {
				t.Fatalf("code = %q, want %q", code, proto.ErrCodeNeedsInteractive)
			}
			if got := len(asker.questions()); got != 0 {
				t.Fatalf("the person was asked %d time(s), want none", got)
			}
		})
	}
}

func TestTheSignHandlerDoesNotAskForMismatchedAttempt(t *testing.T) {
	path, signer := encryptedKeyFile(t, "passphrase")
	f := newReverseFixture(t, nil)
	asker := &promptAsker{answer: "passphrase"}
	id, end := beginFileAttempt(t, f, path, signer.PublicKey(), asker)
	defer end()
	otherKey := path + ".other"
	keyData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherKey, keyData, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		change func(*proto.SignParams)
	}{
		{"another attempt", func(p *proto.SignParams) { p.Attempt.ID = "another-attempt" }},
		{"another host", func(p *proto.SignParams) { p.Attempt.Host = "other.test" }},
		{"another port", func(p *proto.SignParams) { p.Attempt.Port++ }},
		{"another user", func(p *proto.SignParams) { p.Attempt.User = "other" }},
		{"another connection", func(p *proto.SignParams) { p.Attempt.Connection = "other" }},
		{"another profile", func(p *proto.SignParams) { p.Attempt.ProfileID = "other" }},
		{"omitted profile", func(p *proto.SignParams) { p.Attempt.ProfileID = "" }},
		{"a key outside the attempt", func(p *proto.SignParams) { p.Credential.Ref = ssh.FileRef(otherKey).String() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := proto.SignParams{
				Credential: proto.SSHCredential{Ref: ssh.FileRef(path).String()},
				Challenge:  []byte("challenge"),
				Algorithm:  signer.PublicKey().Type(),
				Attempt:    passphraseAttempt(id, true),
			}
			tc.change(&request)
			_, err := f.handlers.sign(t.Context(), params(t, request))
			if code := reverseRefusalCode(t, err); code != proto.ErrCodeNeedsInteractive {
				t.Fatalf("code = %q, want needs-interactive", code)
			}
			if got := len(asker.questions()); got != 0 {
				t.Fatalf("the request raised %d questions, want none", got)
			}
		})
	}
}

// TestTheSignHandlerEndsACancelledAskAsItsOwnAnswer: a dismissal is the
// person's answer, not a credential failure and not a second question.
func TestTheSignHandlerEndsACancelledAskAsItsOwnAnswer(t *testing.T) {
	path, signer := encryptedKeyFile(t, "the passphrase")
	f := newReverseFixture(t, nil)
	asker := &promptAsker{err: transport.ErrPasswordPromptCancelled}
	id, end := beginFileAttempt(t, f, path, signer.PublicKey(), asker)
	defer end()

	_, err := f.handlers.sign(context.Background(), params(t, proto.SignParams{
		Credential: proto.SSHCredential{Ref: ssh.FileRef(path).String()},
		Challenge:  []byte("challenge"),
		Algorithm:  signer.PublicKey().Type(),
		Attempt:    passphraseAttempt(id, true),
	}))
	if code := reverseRefusalCode(t, err); code != proto.ErrCodePromptCancelled {
		t.Fatalf("code = %q, want %q", code, proto.ErrCodePromptCancelled)
	}
	if got := len(asker.questions()); got != 1 {
		t.Fatalf("the person was asked %d time(s), want one", got)
	}
}

func TestTheSignHandlerRefusesWhatItMustNotSign(t *testing.T) {
	keyPEM, signer := testKeyMaterial(t, "")
	f := newReverseFixture(t, map[credential.SecretID][]byte{"key-1": keyPEM})

	cases := []struct {
		name   string
		params proto.SignParams
	}{
		{
			"no challenge — signing nothing is not a discovery question",
			proto.SignParams{Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String()}, Algorithm: signer.PublicKey().Type()},
		},
		{
			"no credential",
			proto.SignParams{Challenge: []byte("c"), Algorithm: signer.PublicKey().Type()},
		},
		{
			"no algorithm",
			proto.SignParams{Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String()}, Challenge: []byte("c")},
		},
		{
			"an algorithm the key is not",
			proto.SignParams{Credential: proto.SSHCredential{Ref: ssh.VaultRef("key-1").String()}, Challenge: []byte("c"), Algorithm: "ssh-rsa"},
		},
	}
	for _, tc := range cases {
		_, err := f.handlers.sign(context.Background(), params(t, tc.params))
		if err == nil {
			t.Errorf("%s was signed", tc.name)
			continue
		}
		if code := reverseRefusalCode(t, err); code != proto.ErrCodeBadParams {
			t.Errorf("%s: code = %q, want %q", tc.name, code, proto.ErrCodeBadParams)
		}
	}
}

// ── host keys ──────────────────────────────────────────────────────────

// TestTheHostKeyHandlersAnswerTheThreeVerdicts walks one host through the whole
// trust story against a real known_hosts file: nothing recorded, recorded, and
// recorded-but-different. The three are different answers and the middle one
// must never be reported as either of its neighbours.
func TestTheHostKeyHandlersAnswerTheThreeVerdicts(t *testing.T) {
	f := newReverseFixture(t, nil)
	ctx := context.Background()
	first := newTestHostKey(t)
	second := newTestHostKey(t)

	// Nothing is recorded for this host.
	result, err := f.handlers.verifyHostKey(ctx, params(t, proto.VerifyHostKeyParams{
		Host: f.host, Algorithm: first.Type(), Key: first.Marshal(),
	}))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	unknown, ok := result.(proto.VerifyHostKeyResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.VerifyHostKeyResult", result)
	}
	if unknown.Verdict != proto.HostKeyUnknown {
		t.Fatalf("verdict = %q, want unknown", unknown.Verdict)
	}
	if unknown.Fingerprint != gossh.FingerprintSHA256(first) {
		t.Fatalf("fingerprint = %q, want the offered key's", unknown.Fingerprint)
	}
	if unknown.Expected != "" {
		t.Fatalf("expected = %q on an unknown key, want empty", unknown.Expected)
	}

	// The accept path records it — the one write path this repository has.
	trusted, err := f.handlers.trustHostKey(ctx, params(t, proto.TrustHostKeyParams{
		Host: f.host, Algorithm: first.Type(), Key: first.Marshal(),
	}))
	if err != nil {
		t.Fatalf("trust: %v", err)
	}
	recorded, ok := trusted.(proto.TrustHostKeyResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.TrustHostKeyResult", trusted)
	}
	if recorded.Fingerprint != gossh.FingerprintSHA256(first) {
		t.Fatalf("recorded fingerprint = %q, want the offered key's", recorded.Fingerprint)
	}

	// The same key now verifies.
	result, err = f.handlers.verifyHostKey(ctx, params(t, proto.VerifyHostKeyParams{
		Host: f.host, Algorithm: first.Type(), Key: first.Marshal(),
	}))
	if err != nil {
		t.Fatalf("verify after trust: %v", err)
	}
	verified, ok := result.(proto.VerifyHostKeyResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.VerifyHostKeyResult", result)
	}
	if verified.Verdict != proto.HostKeyTrusted {
		t.Fatalf("verdict after trust = %q, want trusted", verified.Verdict)
	}

	// A DIFFERENT key for the same host is `changed`, and it carries the
	// recorded fingerprint so nobody is asked to accept a key they cannot
	// compare against anything.
	result, err = f.handlers.verifyHostKey(ctx, params(t, proto.VerifyHostKeyParams{
		Host: f.host, Algorithm: second.Type(), Key: second.Marshal(),
	}))
	if err != nil {
		t.Fatalf("verify a second key: %v", err)
	}
	changed, ok := result.(proto.VerifyHostKeyResult)
	if !ok {
		t.Fatalf("result type = %T, want proto.VerifyHostKeyResult", result)
	}
	if changed.Verdict != proto.HostKeyChanged {
		t.Fatalf("verdict = %q, want changed", changed.Verdict)
	}
	if changed.Expected != gossh.FingerprintSHA256(first) {
		t.Fatalf("expected = %q, want the recorded key's fingerprint", changed.Expected)
	}
	if changed.Fingerprint != gossh.FingerprintSHA256(second) {
		t.Fatalf("fingerprint = %q, want the offered key's", changed.Fingerprint)
	}
}

func TestTheHostKeyHandlersRefuseWhatTheyCannotJudge(t *testing.T) {
	f := newReverseFixture(t, nil)
	key := newTestHostKey(t)

	cases := []struct {
		name   string
		params proto.VerifyHostKeyParams
	}{
		{"no host", proto.VerifyHostKeyParams{Algorithm: key.Type(), Key: key.Marshal()}},
		{"no key", proto.VerifyHostKeyParams{Host: f.host, Algorithm: key.Type()}},
		{
			"an algorithm the key is not",
			proto.VerifyHostKeyParams{Host: f.host, Algorithm: "ssh-rsa", Key: key.Marshal()},
		},
		{
			"key bytes that are not a public key",
			proto.VerifyHostKeyParams{Host: f.host, Algorithm: key.Type(), Key: []byte("not a key")},
		},
		{
			// The regression this case exists for: a storage identity the trust
			// store cannot split used to reach knownhosts, whose check splits
			// the PEER address first — with a nil one the coordinator did not
			// refuse, it panicked. A refusal is what a caller can act on.
			"a host that is not host:port",
			proto.VerifyHostKeyParams{Host: "example.test", Algorithm: key.Type(), Key: key.Marshal()},
		},
	}
	for _, tc := range cases {
		_, err := f.handlers.verifyHostKey(context.Background(), params(t, tc.params))
		if err == nil {
			t.Errorf("%s was answered", tc.name)
			continue
		}
		if code := reverseRefusalCode(t, err); code != proto.ErrCodeBadParams {
			t.Errorf("%s: code = %q, want %q", tc.name, code, proto.ErrCodeBadParams)
		}
	}
}

func TestTheHostKeyHandlerRefusesAStoreThatDoesNotParse(t *testing.T) {
	f := newReverseFixture(t, nil)
	key := newTestHostKey(t)

	// A RECORDED, VALID KEY FOR THIS HOST AND A MALFORMED LINE ELSEWHERE. The
	// record means the old read path answered `unknown` for a key it could
	// not compare — first contact for a host that had contact — and the
	// malformed line means nobody can say what the file records.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("home: %v", err)
	}
	store := filepath.Join(home, ".ssh", "known_hosts")
	if mkdirErr := os.MkdirAll(filepath.Dir(store), 0o700); mkdirErr != nil {
		t.Fatalf("prepare store dir: %v", mkdirErr)
	}
	if writeErr := os.WriteFile(store, []byte(
		knownhosts.Line([]string{f.host}, key)+"\n"+
			"db.example.com ssh-ed25519 not-base64!!\n"), 0o600); writeErr != nil {
		t.Fatalf("write %s: %v", store, writeErr)
	}

	_, err = f.handlers.verifyHostKey(context.Background(), params(t, proto.VerifyHostKeyParams{
		Host: f.host, Algorithm: key.Type(), Key: key.Marshal(),
	}))
	if err == nil {
		t.Fatal("an unreadable store produced a host-key verdict")
	}
	if code := reverseRefusalCode(t, err); code != proto.ErrCodeKnownHostsInvalid {
		t.Fatalf("code = %q, want %q", code, proto.ErrCodeKnownHostsInvalid)
	}
	var refusal *proto.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("not a refusal: %v", err)
	}
	var details proto.KnownHostsFailure
	if decodeErr := json.Unmarshal(refusal.Details, &details); decodeErr != nil {
		t.Fatalf("details: %v", decodeErr)
	}
	if details.Path != store {
		t.Errorf("details name %q, want %q", details.Path, store)
	}
	if details.Line != 2 {
		t.Errorf("details name line %d, want 2 (the malformed line)", details.Line)
	}
	// The sentence is what a person reads when nothing else is shown, so it
	// has to name the file and the line too.
	if !strings.Contains(refusal.Message, store) || !strings.Contains(refusal.Message, ":2") {
		t.Errorf("refusal message %q does not name %s:2", refusal.Message, store)
	}
}

func newTestHostKey(t *testing.T) gossh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	key, err := gossh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	return key
}

func bytesContainsAny(haystack, needle []byte) bool {
	if len(needle) == 0 {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if string(haystack[i:i+len(needle)]) == string(needle) {
			return true
		}
	}
	return false
}

// ── prompt ─────────────────────────────────────────────────────────────

// promptAsker is the renderer-facing seam a helper's keyboard-interactive
// question is answered through. It records what was asked and answers with a
// scripted value, or with the transport's own refusal for a person who said no.
type promptAsker struct {
	answer string
	err    error
	mu     sync.Mutex
	asked  []ssh.PasswordRequest
}

func (p *promptAsker) RequestConnectionPassword(_ context.Context, req ssh.PasswordRequest) (ssh.PasswordAnswer, error) {
	p.mu.Lock()
	p.asked = append(p.asked, req)
	err := p.err
	p.mu.Unlock()
	if err != nil {
		return ssh.PasswordAnswer{}, err
	}
	return ssh.PasswordAnswer{Password: p.answer}, nil
}

func (p *promptAsker) questions() []ssh.PasswordRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ssh.PasswordRequest(nil), p.asked...)
}

// TestThePromptHandlerAsksThePersonTheServersOwnQuestion is the coordinator's
// half of the keyboard-interactive rung, and the assertion is about the QUESTION
// rather than the answer: the server's text and its echo flag are what the
// person sees, and a handler that substituted a sentence of its own would leave
// them answering something nobody asked.
func TestThePromptHandlerAsksThePersonTheServersOwnQuestion(t *testing.T) {
	f := newReverseFixture(t, nil)
	asker := &promptAsker{answer: "hunter2"}
	f.handlers.prompts = &helperPrompt{asker: asker, log: logtest.Slog(t)}

	raw, err := f.handlers.prompt(context.Background(), params(t, proto.PromptParams{
		Host: "prod.example.com", Port: 22, User: "deploy",
		Prompts: []proto.Prompt{{Prompt: "Password: ", Echo: false}},
	}))
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	result, ok := raw.(proto.PromptResult)
	if !ok {
		t.Fatalf("prompt answered %T, want a PromptResult", raw)
	}
	if len(result.Answers) != 1 || result.Answers[0] != "hunter2" {
		t.Fatalf("answers = %v, want the person's answer", result.Answers)
	}
	asked := asker.questions()
	if len(asked) != 1 {
		t.Fatalf("the person was asked %d question(s), want 1", len(asked))
	}
	if asked[0].Reason != "Password: " {
		t.Fatalf("the ask's reason is %q, want the server's own question verbatim", asked[0].Reason)
	}
	if asked[0].Host != "prod.example.com" || asked[0].User != "deploy" {
		t.Fatalf("the ask does not name the connection it belongs to: %+v", asked[0])
	}
}

// TestThePromptHandlerAsksOncePerQuestion is the multi-question case: a server
// that asks for a password AND a code gets two asks, in order.
//
// Repeating one answer across both prompts would be the defect this test exists
// for: the seam collects one value per ask, so a handler that copied the first
// answer into the second slot would send a password into a verification-code
// field.
func TestThePromptHandlerAsksOncePerQuestion(t *testing.T) {
	f := newReverseFixture(t, nil)
	asker := &promptAsker{answer: "answer"}
	f.handlers.prompts = &helperPrompt{asker: asker, log: logtest.Slog(t)}

	raw, err := f.handlers.prompt(context.Background(), params(t, proto.PromptParams{
		Host: "prod.example.com", Port: 22, User: "deploy",
		Prompts: []proto.Prompt{
			{Prompt: "Password: ", Echo: false},
			{Prompt: "Verification code: ", Echo: true},
		},
	}))
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	result, ok := raw.(proto.PromptResult)
	if !ok {
		t.Fatalf("prompt answered %T, want a PromptResult", raw)
	}
	if len(result.Answers) != 2 {
		t.Fatalf("answers = %v, want one per question", result.Answers)
	}
	asked := asker.questions()
	if len(asked) != 2 || asked[0].Reason != "Password: " || asked[1].Reason != "Verification code: " {
		t.Fatalf("the person was asked %+v, want both questions in the server's order", asked)
	}
}

// TestThePromptHandlerRefusesWhatItCannotAnswerItself covers the three states a
// helper must be able to tell apart: a person who dismissed the question, a
// coordinator with no renderer to ask, and a request that is not a question at
// all. Each is a NAMED refusal, because the alternative — an empty answer — is a
// password attempt nobody made.
func TestThePromptHandlerRefusesWhatItCannotAnswerItself(t *testing.T) {
	t.Run("the person dismissed it", func(t *testing.T) {
		f := newReverseFixture(t, nil)
		f.handlers.prompts = &helperPrompt{
			asker: &promptAsker{err: transport.ErrPasswordPromptCancelled},
			log:   logtest.Slog(t),
		}
		_, err := f.handlers.prompt(context.Background(), params(t, promptRequest()))
		if got := reverseRefusalCode(t, err); got != proto.ErrCodePromptCancelled {
			t.Fatalf("code = %q, want %q", got, proto.ErrCodePromptCancelled)
		}
	})

	t.Run("no renderer is attached", func(t *testing.T) {
		f := newReverseFixture(t, nil)
		f.handlers.prompts = &helperPrompt{
			asker: &promptAsker{err: transport.ErrPasswordNoClientConnected},
			log:   logtest.Slog(t),
		}
		_, err := f.handlers.prompt(context.Background(), params(t, promptRequest()))
		if got := reverseRefusalCode(t, err); got != proto.ErrCodeNoAuthChannel {
			t.Fatalf("code = %q, want %q", got, proto.ErrCodeNoAuthChannel)
		}
	})

	t.Run("this coordinator has no prompt seam wired", func(t *testing.T) {
		f := newReverseFixture(t, nil)
		f.handlers.prompts = &helperPrompt{log: logtest.Slog(t)}
		_, err := f.handlers.prompt(context.Background(), params(t, promptRequest()))
		if got := reverseRefusalCode(t, err); got != proto.ErrCodeNoAuthChannel {
			t.Fatalf("code = %q, want %q", got, proto.ErrCodeNoAuthChannel)
		}
	})

	t.Run("a challenge with no questions", func(t *testing.T) {
		f := newReverseFixture(t, nil)
		f.handlers.prompts = &helperPrompt{asker: &promptAsker{answer: "x"}, log: logtest.Slog(t)}
		_, err := f.handlers.prompt(context.Background(), params(t, proto.PromptParams{
			Host: "prod.example.com", Port: 22, User: "deploy",
		}))
		if got := reverseRefusalCode(t, err); got != proto.ErrCodeBadParams {
			t.Fatalf("code = %q, want %q", got, proto.ErrCodeBadParams)
		}
	})

	// A request that is not an ENDPOINT is refused before it reaches the ask:
	// the question's host, account and port are what the dialog names the
	// connection by, and a renderer shown "someone@:0" has been handed a fact
	// nobody resolved.
	malformed := []struct {
		name string
		p    proto.PromptParams
	}{
		{"no host", proto.PromptParams{Port: 22, User: "deploy", Prompts: []proto.Prompt{{Prompt: "Password: "}}}},
		{"no account", proto.PromptParams{Host: "prod.example.com", Port: 22, Prompts: []proto.Prompt{{Prompt: "Password: "}}}},
		{"no port", proto.PromptParams{Host: "prod.example.com", User: "deploy", Prompts: []proto.Prompt{{Prompt: "Password: "}}}},
		{"an impossible port", proto.PromptParams{Host: "prod.example.com", Port: 70000, User: "deploy", Prompts: []proto.Prompt{{Prompt: "Password: "}}}},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			f := newReverseFixture(t, nil)
			asker := &promptAsker{answer: "x"}
			f.handlers.prompts = &helperPrompt{asker: asker, log: logtest.Slog(t)}

			_, err := f.handlers.prompt(context.Background(), params(t, tc.p))
			if got := reverseRefusalCode(t, err); got != proto.ErrCodeBadParams {
				t.Fatalf("code = %q, want %q", got, proto.ErrCodeBadParams)
			}
			if asked := asker.questions(); len(asked) != 0 {
				t.Fatalf("a person was asked %+v by a request that names no endpoint", asked)
			}
		})
	}
}

// promptRequest is one ordinary keyboard-interactive challenge.
func promptRequest() proto.PromptParams {
	return proto.PromptParams{
		Host: "prod.example.com", Port: 22, User: "deploy",
		Prompts: []proto.Prompt{{Prompt: "Password: ", Echo: false}},
	}
}

// ── references ─────────────────────────────────────────────────────────

// TestASecretIsNeverReadOutOfAFileOrAnAgent is the grammar's own guard: the
// material a helper PRESENTS is always stored material, so a file or agent
// reference asked for as a password is refused rather than answered with a
// private key read off disk.
func TestASecretIsNeverReadOutOfAFileOrAnAgent(t *testing.T) {
	f := newReverseFixture(t, map[credential.SecretID][]byte{"cred-1": []byte("pw")})

	for _, ref := range []ssh.CredentialRef{
		ssh.FileRef("/home/u/.ssh/id_ed25519"),
		ssh.AgentRef("SHA256:whatever"),
	} {
		_, err := f.handlers.secret(context.Background(), params(t, proto.SecretParams{
			Credential: proto.SSHCredential{Ref: ref.String()},
			Purpose:    proto.PurposePassword,
		}))
		if got := reverseRefusalCode(t, err); got != proto.ErrCodeBadParams {
			t.Fatalf("a %s reference asked for as a password answered %q, want %q", ref.Kind(), got, proto.ErrCodeBadParams)
		}
	}
	if ids := f.secrets.resolvedIDs(); len(ids) != 0 {
		t.Fatalf("the store was read for %v, want nothing: neither reference names stored material", ids)
	}
}
