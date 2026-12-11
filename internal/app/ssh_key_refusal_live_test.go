//go:build nocx_local_ssh

package app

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

func TestLiveSSHAgentSignatureRefusalKeepsTryingKeys(t *testing.T) {
	for _, refuseFirst := range []bool{true, false} {
		name := "first key signs"
		if refuseFirst {
			name = "first key refuses"
		}
		t.Run(name, func(t *testing.T) {
			privates := freshAgentPrivates(t, 2)
			keys := startSSHAgentWithConfirmation(t,
				agent.AddedKey{PrivateKey: privates[0], ConfirmBeforeUse: refuseFirst},
				agent.AddedKey{PrivateKey: privates[1]},
			)
			fx := startLiveSshd(t, false, func(cfg *liveSshdConfig) {
				cfg.additionalAuthorizedKeys = keys
			})
			st := startProbeStack(t, nil)
			recordHostKey(t, st.khPath, fx.addr, fx.hostKey)
			_, err := st.helper.ProbeWithResult(t.Context(), fx.addr, &ssh.ConnectConfig{
				AuthMode: "agent", User: fx.user, AuthorizedEndpoint: fx.addr,
			})
			if err != nil {
				t.Fatalf("probe with both keys authorized: %v\nsshd: %s", err, fx.logBuf.String())
			}
			accepted := keys[0]
			if refuseFirst {
				accepted = keys[1]
			}
			waittest.WaitFor(t, "sshd accepted the expected key", func() bool {
				for line := range strings.SplitSeq(fx.logBuf.String(), "\n") {
					if strings.Contains(line, "Accepted publickey for "+fx.user) &&
						strings.Contains(line, gossh.FingerprintSHA256(accepted)) {
						return true
					}
				}
				return false
			})
		})
	}
}

func TestLiveSSHAliasOffersEncryptedIdentityOnlyWhenSSHDWantsIt(t *testing.T) {
	for _, name := range []string{"encrypted and authorized", "encrypted and unauthorized", "unencrypted and authorized"} {
		t.Run(name, func(t *testing.T) {
			// An agent key the server will query and the agent will refuse.
			agentKey := startSSHAgentWithConfirmation(t, agent.AddedKey{
				PrivateKey: freshAgentPrivates(t, 1)[0], ConfirmBeforeUse: true,
			})[0]
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			public, err := gossh.NewPublicKey(&key.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			fx := startLiveSshd(t, false, func(cfg *liveSshdConfig) {
				cfg.additionalAuthorizedKeys = []gossh.PublicKey{agentKey}
				if name != "encrypted and unauthorized" {
					cfg.additionalAuthorizedKeys = append(cfg.additionalAuthorizedKeys, public)
				}
			})
			const passphrase = "fixture passphrase"
			st := startProbeStackWithStore(t, nil, rememberedPassword{value: passphrase})
			recordHostKey(t, st.khPath, fx.addr, fx.hostKey)

			dir := disposableSSHDir(t)
			agentIdentity := filepath.Join(dir, "agent_key")
			path := filepath.Join(dir, "id_rsa")
			block, err := gossh.MarshalPrivateKey(key, "")
			if name != "unencrypted and authorized" {
				block, err = gossh.MarshalPrivateKeyWithPassphrase(key, "", []byte(passphrase))
			}
			if err != nil {
				t.Fatal(err)
			}
			for file, data := range map[string][]byte{
				path: pemEncode(block), path + ".pub": gossh.MarshalAuthorizedKey(public),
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
			sshHomeConfig(t, "Host refusing-agent-fixture\n  HostName "+host+"\n  Port "+port+"\n  User "+fx.user+
				"\n  IdentitiesOnly yes\n  IdentityFile "+agentIdentity+"\n  IdentityFile "+path+"\n")
			cfg := &ssh.ConnectConfig{AuthorizedEndpoint: fx.addr}
			_, err = st.helper.ProbeWithResult(t.Context(), "refusing-agent-fixture", cfg)
			if !strings.Contains(fx.logBuf.String(), gossh.FingerprintSHA256(agentKey)) {
				t.Fatalf("sshd never accepted the configured agent key on a query: %v\nsshd: %s", err, fx.logBuf.String())
			}
			switch name {
			case "encrypted and authorized":
				if outcome, _, _ := ssh.ClassifyProbeError(err); outcome != ssh.OutcomeNeedsInteractive {
					t.Fatalf("without a bound passphrase: %v (%q), want needs-interactive", err, outcome)
				}
				cfg.PassphraseSecretID = "sec:fixture:passphrase"
				cfg.Secrets = rememberedPassword{value: passphrase}
				if _, probeErr := st.helper.ProbeWithResult(t.Context(), "refusing-agent-fixture", cfg); probeErr != nil {
					t.Fatalf("with a bound passphrase: %v", probeErr)
				}
			case "encrypted and unauthorized":
				if outcome, _, _ := ssh.ClassifyProbeError(err); outcome == ssh.OutcomeNeedsInteractive || err == nil {
					t.Fatalf("ssh must fail without requesting a passphrase for an unauthorized key: %v", err)
				}
			case "unencrypted and authorized":
				if err != nil {
					t.Fatalf("unencrypted fallback should sign without a passphrase: %v", err)
				}
			}
		})
	}
}
