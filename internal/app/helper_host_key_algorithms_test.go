//go:build nocx_local_ssh

package app

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/ssh"
	gossh "golang.org/x/crypto/ssh"
)

// Exercise the production lease against OpenSSH with just Ed25519 in
// known_hosts, even though ECDSA comes first in the SSH library's defaults.
func TestLeaseUsesTrustedAlgorithmAgainstMultiKeyOpenSSH(t *testing.T) {
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := gossh.MarshalPrivateKey(ecdsaKey, "")
	if err != nil {
		t.Fatal(err)
	}
	hostKeyPath := filepath.Join(t.TempDir(), "host_ecdsa")
	if err := os.WriteFile(hostKeyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	server := startLiveSshd(t, false, func(cfg *liveSshdConfig) {
		cfg.clientKeyFile = true
		cfg.extraConfig = "HostKey " + hostKeyPath
	})
	opts := []ssh.ConnectOption{
		ssh.WithUser(server.user),
		ssh.WithKeyFile(server.clientKey),
	}

	t.Run("trusted Ed25519", func(t *testing.T) {
		stand := startBundleStandForKey(t, server.addr, server.hostKey, &askRecorder{}, logtest.Slog(t))
		lease, err := stand.probes.acquire(t.Context(), server.addr, opts...)
		if err != nil {
			t.Fatalf("lease with trusted Ed25519: %v", err)
		}
		if err := lease.Close(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("changed Ed25519", func(t *testing.T) {
		_, expected := genSigner(t)
		logger := logtest.Slog(t)
		stand := startBundleStandForKey(t, server.addr, expected.PublicKey(), &askRecorder{value: openPasswordFixturePassword}, logger)
		_, err := stand.probes.acquire(t.Context(), server.addr, opts...)
		var mismatch *ssh.ErrHostKeyMismatch
		if !errors.As(err, &mismatch) {
			t.Fatalf("lease error = %v, want host-key mismatch", err)
		}
		if mismatch.Expected != gossh.FingerprintSHA256(expected.PublicKey()) ||
			mismatch.Fingerprint != gossh.FingerprintSHA256(server.hostKey) {
			t.Fatalf("mismatch fingerprints = %+v", mismatch)
		}
		key, err := os.ReadFile(server.clientKey)
		if err != nil {
			t.Fatal(err)
		}
		encodedKey := strings.Split(string(key), "\n")[1]
		if strings.Contains(logtest.TextSlog(logger), encodedKey) {
			t.Fatal("private key in product logs")
		}
	})
}
