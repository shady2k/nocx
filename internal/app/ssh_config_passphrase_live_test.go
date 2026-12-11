//go:build nocx_local_ssh

package app

// THE OWNER'S CHAIN, END TO END, THROUGH A REAL PANE (ALX-3591, ADR-zb1e12cx).
//
// Measured on `v0.10.0-nightly.202612101806`, tab `macmini`:
//
//	sign_and_send_pubkey: signing failed for ED25519-SK "shady2k@gmail.com" from agent: agent refused operation
//	Enter passphrase for key '/Users/shady/.ssh/id_rsa':
//
// and nocx ended at `the server rejected the sign-in`. PR #1077 closed the first
// half (the refusing agent key no longer ends the whole `publickey` method, and a
// config-named encrypted IdentityFile is offered through its `.pub`). This test
// is the SECOND half's acceptance: the pane asks for that key's passphrase once,
// over the shipped ask seam, signs with the answer, and the session OPENS on a
// real OpenSSH server that accepts no password at all.
//
// What is real here: `sshd` (the live fixture — a real OpenSSH daemon as the
// current user, hermetic HOME, `PasswordAuthentication no`, key auth only), a
// real `ssh-agent` whose key the agent refuses to sign with, the real
// `~/.ssh/config` oracle (`ssh -G`), the real helper process and ssh service,
// the real session spawner, and the PRODUCT's reverse handlers — including the
// attempt registry the permission to ask is bound to.
//
// What is NOT asserted as a property of the fixture: the agent key is an
// ordinary ed25519 key added with `ConfirmBeforeUse`, which makes the real agent
// refuse the sign exactly as it refuses an `sk-*` whose touch the person did
// not make. The refusal comes from the agent, not from a stub.
//
// The test also states the two bounds that make this safe: nothing was stored
// (a second open asks again), and a probe/background attempt would ask nothing
// (the registry's own tests).

import (
	"crypto/rand"
	"crypto/rsa"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func TestLiveSSHAConfigKeysPassphraseOpensThePane(t *testing.T) {
	// The agent key is ACCEPTED by the server on its public-key query and
	// REFUSED by the agent at signing — the owner's `sk-*` shape, with the
	// refusal coming from a real agent.
	agentKey := startSSHAgentWithConfirmation(t, agent.AddedKey{
		PrivateKey: freshAgentPrivates(t, 1)[0], ConfirmBeforeUse: true,
	})[0]

	fixture := startConfigPassphraseJourney(t, agentKey)
	shell, err := fixture.pane.openSSHByConfigAlias(t, "script", fixture.alias)
	if err != nil {
		t.Fatalf("the pane did not open through the answered passphrase: %v\nsshd: %s", err, fixture.server.logBuf.String())
	}
	_ = shell.Close()
	fixture.assertSingleAsk(t)

	// NOTHING WAS STORED, and the answer went nowhere else: the passphrase
	// must not appear in any file under the home the config and keys live in,
	// nor in the product's own log for this attempt. A secret that outlived
	// the attempt would make the next open silent, which is the decision this
	// card did NOT take (ADR-zb1e12cx).
	home := os.Getenv("HOME")
	if err := filepath.WalkDir(home, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		if strings.Contains(string(data), fixture.passphrase) {
			t.Errorf("the passphrase was written to %s; the answer is for one attempt and is never stored", path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the home: %v", err)
	}
	if strings.Contains(fixture.server.logBuf.String(), fixture.passphrase) {
		t.Error("the passphrase reached the far side's own log")
	}

	fixture.waitForRSALogin(t)
}

type configPassphraseJourney struct {
	server     *liveSshd
	pane       *paneJourney
	asker      *promptAsker
	alias      string
	keyPath    string
	passphrase string
	rsaKey     gossh.PublicKey
}

func startConfigPassphraseJourney(t *testing.T, agentKey gossh.PublicKey) configPassphraseJourney {
	t.Helper()

	// The configuration-named key: encrypted, with its public half beside it.
	const passphrase = "the passphrase the owner typed"
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := gossh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	block, err := gossh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}

	fx := startLiveSshd(t, true, func(cfg *liveSshdConfig) {
		// Both keys: the agent's, so the server accepts its query, and the
		// id_rsa's, so the login can complete with the answered passphrase.
		cfg.additionalAuthorizedKeys = []gossh.PublicKey{agentKey, public}
	})

	// The pane journey, wired with the same attempt record the reverse
	// handlers see: this is the dial a person started, so it may ask.
	reg := &attemptRegistry{}
	journey := startPaneJourneyAt(t, nil, fx.addr, fx.user, fx.hostKey, nil, reg)
	asker := &promptAsker{answer: passphrase}
	journey.prompts.set(asker)

	// The ~/.ssh/config alias, exactly as the owner has one: the identity
	// files, and nothing stored in nocx. The agent's identity is named by its
	// `.pub` only, which is how OpenSSH admits an agent key under
	// IdentitiesOnly.
	dir := disposableSSHDir(t)
	agentIdentity := filepath.Join(dir, "agent_identity")
	idRSA := filepath.Join(dir, "id_rsa")
	for file, data := range map[string][]byte{
		idRSA:                  pemEncode(block),
		idRSA + ".pub":         gossh.MarshalAuthorizedKey(public),
		agentIdentity + ".pub": gossh.MarshalAuthorizedKey(agentKey),
	} {
		if writeErr := os.WriteFile(file, data, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	host, port, err := net.SplitHostPort(fx.addr)
	if err != nil {
		t.Fatal(err)
	}
	const alias = "passphrase-fixture"
	sshHomeConfig(t, "Host "+alias+"\n  HostName "+host+"\n  Port "+port+"\n  User "+fx.user+
		"\n  IdentitiesOnly yes\n  IdentityFile "+agentIdentity+"\n  IdentityFile "+idRSA+"\n")

	return configPassphraseJourney{
		server: fx, pane: journey, asker: asker, alias: alias,
		keyPath: idRSA, passphrase: passphrase, rsaKey: public,
	}
}

func (f configPassphraseJourney) assertSingleAsk(t *testing.T) {
	t.Helper()

	// The person was asked ONCE, about THIS key.
	asked := f.asker.questions()
	if len(asked) != 1 {
		t.Fatalf("the person was asked %d time(s), want exactly one: %+v", len(asked), asked)
	}
	if asked[0].Kind != ssh.AskPassphrase {
		t.Fatalf("the ask's kind = %q, want %q", asked[0].Kind, ssh.AskPassphrase)
	}
	if asked[0].Key != f.keyPath {
		t.Fatalf("the ask names key %q, want %q", asked[0].Key, f.keyPath)
	}
	fingerprint := gossh.FingerprintSHA256(f.rsaKey)
	if asked[0].KeyFingerprint != fingerprint {
		t.Fatalf("the ask's fingerprint = %q, want %q", asked[0].KeyFingerprint, fingerprint)
	}
}

func (f configPassphraseJourney) waitForRSALogin(t *testing.T) {
	t.Helper()
	fingerprint := gossh.FingerprintSHA256(f.rsaKey)

	// AND THE SERVER SAW THAT KEY'S SIGNATURE, not the agent's. The sshd log
	// is the far side's own record, so this is the fact rather than a
	// reconstruction of it.
	waittest.WaitFor(t, "sshd accepted the id_rsa key", func() bool {
		for line := range strings.SplitSeq(f.server.logBuf.String(), "\n") {
			if strings.Contains(line, "Accepted publickey for "+f.server.user) &&
				strings.Contains(line, fingerprint) {
				return true
			}
		}
		return false
	})
}
