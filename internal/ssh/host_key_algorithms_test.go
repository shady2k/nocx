package ssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"testing"

	gossh "golang.org/x/crypto/ssh"
)

func TestKnownHostKeyAlgorithmsPrefersTrustedEd25519WithoutExcludingChangedKey(t *testing.T) {
	path := sshHome(t)
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := gossh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	writeKnownHosts(t, path, key, "127.0.0.1:2222")
	client := knownHostsClient(t, NewStubConfigResolver())
	algorithms := client.knownHostKeyAlgorithms("127.0.0.1:2222")
	ed25519Index := slices.Index(algorithms, gossh.KeyAlgoED25519)
	ecdsaIndex := slices.Index(algorithms, gossh.KeyAlgoECDSA256)
	certIndex := slices.Index(algorithms, gossh.CertAlgoED25519v01)
	if certIndex < 0 || ed25519Index <= certIndex || ecdsaIndex <= ed25519Index {
		t.Fatalf("algorithms = %v, want certificates before trusted Ed25519 before ECDSA", algorithms)
	}
	if legacyIndex := slices.Index(algorithms, gossh.KeyAlgoRSA); legacyIndex <= ecdsaIndex {
		t.Fatalf("algorithms = %v, want legacy RSA available after secure algorithms", algorithms)
	}
	if unknown := client.knownHostKeyAlgorithms("127.0.0.1:2223"); len(unknown) != 0 {
		t.Fatalf("unknown host algorithms = %v; want defaults", unknown)
	}
}
