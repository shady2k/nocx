//go:build nocx_local_ssh

package app

import (
	"context"
	"crypto/ed25519"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

func TestLiveSSHConnectionMatrixRefusedSecurityKeyReachesPassword(t *testing.T) {
	key, refused := startRefusingSecurityKeyAgent(t)
	server := startLiveSshd(t, false, func(cfg *liveSshdConfig) {
		cfg.additionalAuthorizedKeys = []gossh.PublicKey{key}
		cfg.allowPassword = true
	})
	journey := startPaneJourneyForHost(t, server.addr, server.hostKey, nil)
	ask := &cancelPasswordRequest{requests: make(chan ssh.PasswordRequest, 1)}
	journey.prompts.set(ask)
	opened, selected, err := journey.opener.OpenHosted(t.Context(), session.Config{
		Kind: session.KindRemote,
		Host: server.addr,
		Remote: &ssh.ConnectConfig{
			User:               server.user,
			PasswordRequester:  ask,
			AuthorizedEndpoint: server.addr,
			ConnectionName:     "Security key fallback",
			IntegrationMode:    "script",
			Shell:              "bash",
		},
	}, "")
	if err == nil {
		t.Cleanup(func() { _ = opened.Session.Close() })
		t.Fatal("the deliberately cancelled password prompt opened a shell")
	}
	if !selected {
		t.Fatal("the local helper did not handle the SSH pane")
	}
	select {
	case request := <-ask.requests:
		if request.User != server.user || request.Host == "" {
			t.Fatalf("password prompt names the wrong connection: %+v", request)
		}
	default:
		t.Fatalf("the real server never reached the connection password prompt: %v\nsshd: %s", err, server.logBuf.String())
	}
	if _, statErr := os.Stat(refused); statErr != nil {
		t.Fatalf("password prompt arrived without a signature refusal from ssh-agent: %v", statErr)
	}
	fingerprint := gossh.FingerprintSHA256(key)
	waittest.WaitFor(t, "sshd accepted the security key on query", func() bool {
		return strings.Contains(server.logBuf.String(), "Accepted key ED25519-SK "+fingerprint)
	})
}

type cancelPasswordRequest struct {
	requests chan ssh.PasswordRequest
}

func (a *cancelPasswordRequest) RequestConnectionPassword(ctx context.Context, req ssh.PasswordRequest) (ssh.PasswordAnswer, error) {
	select {
	case a.requests <- req:
	case <-ctx.Done():
		return ssh.PasswordAnswer{}, ctx.Err()
	}
	return ssh.PasswordAnswer{}, transport.ErrPasswordPromptCancelled
}

// OpenSSH stores only an opaque authenticator handle in an sk-* private key
// file. The fixture needs no authenticator: ssh-add -c makes the real agent
// deny confirmation before it ever tries to use that handle.
func startRefusingSecurityKeyAgent(t *testing.T) (gossh.PublicKey, string) {
	t.Helper()
	dir := t.TempDir()
	askpass := filepath.Join(dir, "deny-confirmation")
	refused := filepath.Join(dir, "refused")
	t.Setenv("NOCX_TEST_AGENT_REFUSAL", refused)
	// #nosec G306 — ssh-agent must execute this fixture in its private directory.
	if err := os.WriteFile(askpass, []byte("#!/bin/sh\n: > \"$NOCX_TEST_AGENT_REFUSAL\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	client := startSSHAgent(t, askpass)
	_, signer := genSigner(t)
	public, ok := signer.PublicKey().(gossh.CryptoPublicKey)
	if !ok {
		t.Fatal("fixture signer has no crypto public key")
	}
	const application = "ssh:nocx-matrix"
	keyType := gossh.KeyAlgoSKED25519
	ed25519Public, ok := public.CryptoPublicKey().(ed25519.PublicKey)
	if !ok {
		t.Fatal("fixture signer is not Ed25519")
	}
	publicBlob := gossh.Marshal(struct {
		Type        string
		Public      []byte
		Application string
	}{keyType, ed25519Public, application})
	privateBlob := gossh.Marshal(struct {
		Check1, Check2   uint32
		Type             string
		Public           []byte
		Application      string
		Flags            uint8
		Handle, Reserved []byte
		Comment          string
	}{0, 0, keyType, ed25519Public, application, 1, []byte{1}, nil, "nocx fixture"})
	for pad := byte(1); len(privateBlob)%8 != 0; pad++ {
		privateBlob = append(privateBlob, pad)
	}
	envelope := gossh.Marshal(struct {
		Cipher, KDF, KDFOptions string
		Keys                    uint32
		Public, Private         []byte
	}{"none", "none", "", 1, publicBlob, privateBlob})
	block := pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: append([]byte("openssh-key-v1\x00"), envelope...)}
	path := filepath.Join(dir, "id_ed25519_sk")
	if err := os.WriteFile(path, pem.EncodeToMemory(&block), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "ssh-add", "-c", path).CombinedOutput(); err != nil {
		t.Fatalf("add fixture security key: %v: %s", err, out)
	}
	keys, err := client.List()
	if err != nil || len(keys) != 1 || keys[0].Format != keyType {
		t.Fatalf("agent keys = %v, want one %s: %v", keys, keyType, err)
	}
	key, err := gossh.ParsePublicKey(keys[0].Blob)
	if err != nil {
		t.Fatal(err)
	}
	return key, refused
}
