package connection

// A SAVED CONNECTION'S VAULT CREDENTIAL IS NOT A REFUSAL REASON (ALX-2777).
//
// The owner's Mac has a `Host *` block that says `IdentityAgent none` and names
// `~/.ssh/id_ed25519_sk`; on `mac-mini` that file exists. Both directives are
// about how the machine's OpenSSH would SIGN, and a saved connection with its
// own secret in the Vault does not sign that way: the stored password or the
// stored key is the one credential, resolved before any discovery arm, so the
// agent is never opened and no identity file is offered. Nevertheless the
// refusal table asked them and answered `identity-agent`, the pane was handed to
// the system's ssh, and that carrier cannot be given a Vault secret — so the tab
// died with `system SSH cannot use the connection's vault credential` while the
// same host worked from a typed `ssh` line.
//
// These tests are written against REAL `ssh -G` output (`ssh -G` is the one owner
// of what the configuration means, ADR-0015) over a config file that states the
// two directives together, plus the transport directives that DO decide the
// carrier — because the two families differ, and a fix that stopped refusing at
// all would be a different defect.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/ssh"
)

// vaultAuthFixture is one saved-Vault-profile open against a real ssh -G: a
// temporary HOME holding the `Host *` block a person's machine has, the config
// file, and the one oracle and resolver over them.
type vaultAuthFixture struct {
	resolver *Resolver
	profile  string
	config   string
	home     string
	store    *stubProfileStore
	sshBin   string
}

// ownerBackgroundBlock is the `Host *` block the owner's Mac carries: an agent
// switched off and a security key named, in the same answer as everything else
// the configuration says.
const ownerBackgroundBlock = "Host *\n  IdentityAgent none\n  IdentityFile ~/.ssh/id_ed25519_sk\n"

// newVaultAuthFixture prepares the home and the config over the owner's own
// background block; options is appended to the fixture host's own block, so a
// test states the directives it is about without repeating the scaffolding.
func newVaultAuthFixture(t *testing.T, opts profile.StoredSSHProfileOptions, options string) vaultAuthFixture {
	t.Helper()
	return newVaultAuthFixtureOver(t, opts, ownerBackgroundBlock, options)
}

// newVaultAuthFixtureOver is the same fixture over another `Host *` block, for a
// test whose question is which directives share one oracle answer.
func newVaultAuthFixtureOver(t *testing.T, opts profile.StoredSSHProfileOptions, background, options string) vaultAuthFixture {
	t.Helper()
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	// THE SECURITY KEY FILE MUST EXIST. ssh -G names a `*_sk` file whether or
	// not it is on disk, and the refusal reads the disk; a regression that only
	// wrote the config line would pass for the wrong reason. One byte is enough:
	// nothing parses it, the question is whether the machine has such a key.
	key := filepath.Join(home, ".ssh", "id_ed25519_sk")
	if mkErr := os.MkdirAll(filepath.Dir(key), 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if writeErr := os.WriteFile(key, []byte("not a key\n"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	config := filepath.Join(home, "config")
	body := "Host fixture\n  HostName 127.0.0.1\n  User fixture-user\n  Port 2222\n" +
		// The background block the test is about, in the same output as
		// whatever the test adds — the simultaneity is the defect.
		background + options
	if writeErr := os.WriteFile(config, []byte(body), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	store := newStubProfileStore()
	opts.Host = "fixture"
	id := savedProfile(t, store, profile.SSHProfile{
		Base:    profile.Base{ID: "saved", Name: "Saved"},
		Options: opts,
	})
	return vaultAuthFixture{
		resolver: NewResolver(store, store, newStubSecretStore(),
			WithConfigResolver(ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), config, sshBin))),
		profile: id,
		config:  config,
		home:    home,
		store:   store,
		sshBin:  sshBin,
	}
}

// resolverOverSSH is the same fixture over another ssh binary, which the typed
// door needs: it asks `ssh -G` with exactly the options the line carries, so
// OpenSSH would read the machine's own configuration unless the binary pins one
// with `-F` (the seam TestDefaultOpenSSHSecurityKeyDoesNotForcePlainSSH uses).
func (f vaultAuthFixture) resolverOverSSH(binary string) *Resolver {
	return NewResolver(f.store, f.store, newStubSecretStore(),
		WithConfigResolver(ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), f.config, binary)))
}

func (f vaultAuthFixture) oracleConfig(t *testing.T) *ssh.HostConfig {
	t.Helper()
	hc, err := ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), f.config, "").ResolveConfig(t.Context(), "fixture")
	if err != nil {
		t.Fatalf("ssh -G fixture: %v", err)
	}
	return hc
}

// TestSavedVaultProfileOpensNativelyDespiteBackgroundAuthenticationDirectives
// is the red regression: `identityagent none` and an existing
// `identityfile ~/.ssh/id_ed25519_sk` are in the SAME `ssh -G` answer, and the
// saved connection still opens on our own transport with the credential the
// profile holds.
func TestSavedVaultProfileOpensNativelyDespiteBackgroundAuthenticationDirectives(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts profile.StoredSSHProfileOptions
	}{
		{name: "password", opts: profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"}},
		{name: "key", opts: profile.StoredSSHProfileOptions{KeySecret: "vault-key"}},
		{name: "key passphrase", opts: profile.StoredSSHProfileOptions{KeySecret: "vault-key", KeyPassphraseSecret: "vault-passphrase"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVaultAuthFixture(t, tc.opts, "")
			// The two directives this test is about must really be in the
			// answer, or the regression would be measuring a config it did not
			// write.
			hc := f.oracleConfig(t)
			if hc.IdentityAgent != "none" {
				t.Fatalf("ssh -G identityagent = %q, want none", hc.IdentityAgent)
			}
			if !securityKeyIdentity(hc.IdentityFiles) {
				t.Fatalf("ssh -G identityfiles = %v, want the configured security key", hc.IdentityFiles)
			}

			answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: f.profile})
			if err != nil {
				t.Fatalf("a saved Vault connection was refused: %v", err)
			}
			if answer.Carrier != CarrierOurs || answer.Config == nil {
				t.Fatalf("carrier = %q reason = %q, want ours", answer.Carrier, answer.Reason)
			}
			if answer.Reason != "" {
				t.Fatalf("reason = %q, want none for a native answer", answer.Reason)
			}
			cfg := answer.Config
			if string(cfg.SecretID) != tc.opts.PasswordSecret ||
				string(cfg.KeySecretID) != tc.opts.KeySecret ||
				string(cfg.PassphraseSecretID) != tc.opts.KeyPassphraseSecret {
				t.Fatalf("vault bindings lost: %q %q %q", cfg.SecretID, cfg.KeySecretID, cfg.PassphraseSecretID)
			}
			// The profile names no key of its own, so the dial must not be
			// handed the security key from the machine's configuration: it is
			// not the credential this connection signs with.
			if cfg.KeyFile != "" {
				t.Fatalf("KeyFile = %q, want empty for a saved Vault connection", cfg.KeyFile)
			}
		})
	}
}

// TestSavedVaultProfileKeepsItsOwnKeyOverTheConfigurationsSecurityKey is the
// other half of "не подменяется": a profile that names a key of its own keeps
// exactly that key, whatever the machine's `Host *` block says.
func TestSavedVaultProfileKeepsItsOwnKeyOverTheConfigurationsSecurityKey(t *testing.T) {
	home := t.TempDir()
	own := filepath.Join(home, "own_ed25519")
	if err := os.WriteFile(own, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{
		KeyPath: str(own), KeyPassphraseSecret: "vault-passphrase",
	}, "")
	answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: f.profile})
	if err != nil {
		t.Fatalf("a saved Vault connection with its own key was refused: %v", err)
	}
	if answer.Carrier != CarrierOurs || answer.Config == nil || answer.Config.KeyFile != own {
		t.Fatalf("carrier = %q keyfile = %q, want ours with %q", answer.Carrier, answer.Config.KeyFile, own)
	}
}

// TestSavedVaultProfileNamesTheDirectiveBehindSystemSSH pins the sentence a
// person reads when the system's ssh really is the only carrier. The reason has
// to name the OpenSSH directive that decided it, while the background
// authentication directives are in the SAME answer — and it must name the
// directive without publishing its value.
func TestSavedVaultProfileNamesTheDirectiveBehindSystemSSH(t *testing.T) {
	for _, tc := range []struct {
		name      string
		options   string
		directive string
		// value is what the directive was given, and what the error may not
		// repeat: a socket path, a program and its arguments, a file path.
		value string
	}{
		{name: "proxy command", options: "  ProxyCommand /usr/local/bin/nc-helper --jump %h %p\n", directive: "ProxyCommand", value: "nc-helper"},
		{name: "certificate file", options: "  CertificateFile ~/.ssh/fixture-cert.pub\n", directive: "CertificateFile", value: "fixture-cert.pub"},
		{name: "pkcs11 provider", options: "  PKCS11Provider /usr/lib/libtoken.so\n", directive: "PKCS11Provider", value: "libtoken.so"},
		{name: "local forward", options: "  LocalForward 8443 internals.example:443\n", directive: "LocalForward", value: "internals.example:443"},
		{name: "remote forward", options: "  RemoteForward 9000 localhost:22\n", directive: "RemoteForward", value: "localhost:22"},
		{name: "dynamic forward", options: "  DynamicForward 1080\n", directive: "DynamicForward", value: "1080"},
		{name: "x11", options: "  ForwardX11 yes\n", directive: "ForwardX11", value: "yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{KeySecret: "vault-key"}, tc.options)
			answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: f.profile})
			if err == nil {
				t.Fatalf("answer = %+v, want the vault/plain conflict", answer)
			}
			if !strings.Contains(err.Error(), "system SSH cannot use the connection's vault credential") {
				t.Fatalf("error lost its subject: %v", err)
			}
			if !strings.Contains(err.Error(), tc.directive) {
				t.Fatalf("error does not name %s: %v", tc.directive, err)
			}
			if strings.Contains(err.Error(), tc.value) {
				t.Fatalf("error publishes the directive's value %q: %v", tc.value, err)
			}
		})
	}
}

// TestSavedVaultProfileOpenedOnPlainLaunchesTheSystemsSSH is the person's own
// choice, and the escape hatch's whole claim: Open with plain ssh asks for the
// system's ssh ITSELF, so it is the one open that never refuses over a Vault
// secret. OpenSSH signs with its own keys, its agent, or asks in the terminal,
// and the secret stays unread — which is what makes the action able to reach a
// host our own transport could not (ALX-3630).
func TestSavedVaultProfileOpenedOnPlainLaunchesTheSystemsSSH(t *testing.T) {
	own := filepath.Join(t.TempDir(), "own_ed25519")
	for _, tc := range []struct {
		name     string
		opts     profile.StoredSSHProfileOptions
		identity string
	}{
		{
			name: "a stored password",
			opts: profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"},
		},
		{
			name: "a stored key",
			opts: profile.StoredSSHProfileOptions{KeySecret: "vault-key"},
		},
		{
			// The passphrase stays in the Vault and the FILE is the profile's:
			// the system's ssh is handed the file and asks in the terminal, which
			// is still a sign-in a person can complete.
			name:     "a key file whose passphrase is stored",
			opts:     profile.StoredSSHProfileOptions{KeyPath: str(own), KeyPassphraseSecret: "vault-passphrase"},
			identity: own,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVaultAuthFixture(t, tc.opts, "")
			answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: f.profile, OpenPlain: true})
			if err != nil {
				t.Fatalf("Open with plain ssh was refused over a Vault secret: %v", err)
			}
			if answer.Carrier != CarrierPlain || answer.Reason != PlainReasonUserRequested {
				t.Fatalf("carrier = %q reason = %q, want the system's ssh by the person's request", answer.Carrier, answer.Reason)
			}
			if answer.Config != nil {
				t.Fatalf("config = %+v, want no dial config on a plain launch", answer.Config)
			}
			if answer.Plain == nil || answer.Plain.Alias != "fixture" {
				t.Fatalf("plain launch = %+v, want the opened destination", answer.Plain)
			}
			if answer.Plain.IdentityFile != tc.identity {
				t.Fatalf("identity file = %q, want %q", answer.Plain.IdentityFile, tc.identity)
			}
		})
	}
}

// TestOpenPlainCarriesTheRouteButNoHopCredential is the same action over a
// saved jump whose own credential lives in the Vault: `-J` carries a
// destination and nothing else, and the system's ssh answers for the hop from
// its own configuration exactly as it does for the destination. Refusing here
// would take the escape hatch away from every profile that has a bastion.
func TestOpenPlainCarriesTheRouteButNoHopCredential(t *testing.T) {
	f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"}, "")
	hop := savedProfile(t, f.store, profile.SSHProfile{
		Base: profile.Base{ID: "hop", Name: "Bastion"},
		Options: profile.StoredSSHProfileOptions{
			Host: "bastion", User: str("pilot"), Port: port(2222), PasswordSecret: "hop-password",
		},
	})
	savedProfile(t, f.store, profile.SSHProfile{
		Base: profile.Base{ID: "saved", Name: "Saved"},
		Options: profile.StoredSSHProfileOptions{
			Host: "fixture", PasswordSecret: "vault-password", JumpHost: &hop,
		},
	})

	answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: "saved", OpenPlain: true})
	if err != nil {
		t.Fatalf("Open with plain ssh was refused over the hop's Vault secret: %v", err)
	}
	if answer.Plain == nil || len(answer.Plain.Jumps) != 1 {
		t.Fatalf("plain launch = %+v, want one saved jump", answer.Plain)
	}
	if jump := answer.Plain.Jumps[0]; jump.Host != "bastion" || jump.User != "pilot" || jump.Port != 2222 {
		t.Fatalf("jump = %+v, want the saved hop's destination", jump)
	}
}

// TestQuickConnectToASavedVaultProfileUsesItOverBackgroundDirectives covers the
// same rule on the other door: a quick connect that resolves to exactly one
// saved Vault connection must open with that connection's credential instead of
// being sent to the system's ssh by the machine's configuration.
func TestQuickConnectToASavedVaultProfileUsesItOverBackgroundDirectives(t *testing.T) {
	f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"}, "")
	answer, err := f.resolver.ResolveConnection(t.Context(), Request{
		Destination: &Destination{Host: "fixture"},
	})
	if err != nil {
		t.Fatalf("quick connect to a saved Vault host was refused: %v", err)
	}
	if answer.Carrier != CarrierOurs || answer.Config == nil || string(answer.Config.SecretID) != "vault-password" {
		t.Fatalf("answer = %+v, want ours with the profile's secret", answer)
	}
}

// TestATypedLineKeepsItsOwnAuthenticationDirectives is the other edge of the
// same rule. A typed line is the person's own command: when it names an agent
// with `-o IdentityAgent`, or the configuration it runs under names a security
// key, THAT is how this line signs. A saved connection that happens to match
// the destination supplies a credential for a line with no authentication of
// its own; it does not take the line over and authenticate it a way the person
// did not ask for. The baseline is the refusal table read without any profile:
// both directives keep the original line on the system's ssh, which runs it
// exactly as typed.
func TestATypedLineKeepsItsOwnAuthenticationDirectives(t *testing.T) {
	for _, tc := range []struct {
		name       string
		background string
		options    []string
		reason     PlainReason
		// agent is the value the typed line named, and what the oracle was
		// therefore asked about: a `ssh -G` without the option answers `none`.
		agent string
	}{
		{
			name:       "an agent named with -o over the machine's Host * block",
			background: ownerBackgroundBlock,
			options:    []string{"-oIdentityAgent=/run/user/1000/agent.sock"},
			reason:     PlainReasonIdentityAgent,
			agent:      "/run/user/1000/agent.sock",
		},
		{
			name:       "a security key the configuration names explicitly",
			background: "Host *\n  IdentityFile ~/.ssh/id_ed25519_sk\n",
			reason:     PlainReasonSecurityKey,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVaultAuthFixtureOver(t, profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"}, tc.background, "")
			answer, err := f.resolverOverSSH(pinnedConfigSSH(t, f)).ResolveConnection(t.Context(), Request{Typed: &TypedPlan{
				Destination: Destination{Host: "fixture"},
				Options:     tc.options,
			}})
			if err != nil {
				t.Fatalf("a typed line was refused: %v", err)
			}
			if answer.Carrier != CarrierPlain || answer.Reason != tc.reason || answer.Config != nil {
				t.Fatalf("carrier = %q reason = %q config = %+v, want the original line on the system's ssh with %q",
					answer.Carrier, answer.Reason, answer.Config, tc.reason)
			}
			if answer.HostConfig == nil {
				t.Fatal("no oracle answer for the typed line")
			}
			if tc.agent != "" && answer.HostConfig.IdentityAgent != tc.agent {
				t.Fatalf("identityagent = %q, want the agent the typed line named %q", answer.HostConfig.IdentityAgent, tc.agent)
			}
			if tc.reason == PlainReasonSecurityKey && !securityKeyIdentity(answer.HostConfig.IdentityFiles) {
				t.Fatalf("identityfiles = %v, want the security key the configuration names", answer.HostConfig.IdentityFiles)
			}
			// The saved connection's secret must not be bound to a line that runs
			// on the system's ssh: that carrier cannot be handed one.
			if answer.Plain == nil || answer.Plain.Alias != "fixture" {
				t.Fatalf("plain launch = %+v, want the typed destination", answer.Plain)
			}
			if answer.Plain.IdentityFile != "" {
				t.Fatalf("identityfile = %q, want none substituted", answer.Plain.IdentityFile)
			}
		})
	}
}

// pinnedConfigSSH writes an ssh that runs the fixture's own OpenSSH with -F on
// the fixture's file. The typed door deliberately asks `ssh -G` with no -F, and
// OpenSSH resolves its user configuration from the passwd home rather than
// $HOME, so this is the only way the question the product really asks is asked
// about a configuration the test wrote.
func pinnedConfigSSH(t *testing.T, f vaultAuthFixture) string {
	t.Helper()
	binary := filepath.Join(f.home, "ssh-pinned-config")
	//nolint:gosec // The wrapper is executable only by the test user.
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec "+f.sshBin+" -F "+f.config+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return binary
}

// TestAgentMethodStillRefusesAnIdentityAgent is the boundary of the same rule:
// a profile that asks for the AGENT is a connection whose dial opens the agent,
// so a configuration that refuses or relocates one still decides the carrier.
// The stored secret such a profile may also carry is the ladder's later rung,
// not the credential this dial presents — so the carrier is the system's ssh,
// which HONOURS that configuration, and not the Vault refusal the secret used
// to raise over it (ALX-3630).
func TestAgentMethodStillRefusesAnIdentityAgent(t *testing.T) {
	f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{
		PasswordSecret: "vault-password",
		Auth:           auth(profile.AuthAgent),
	}, "")
	answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: f.profile})
	if err != nil {
		t.Fatalf("a connection the system's ssh can open was refused: %v", err)
	}
	if answer.Carrier != CarrierPlain || answer.Reason != PlainReasonIdentityAgent {
		t.Fatalf("carrier = %q reason = %q, want the system's ssh because of IdentityAgent", answer.Carrier, answer.Reason)
	}
	if answer.Plain == nil || answer.Plain.IdentityFile != "" {
		t.Fatalf("plain launch = %+v, want no identity substituted", answer.Plain)
	}
}

// TestDestinationWithoutAVaultProfileStillRefusesAnIdentityAgent is the
// counterweight: the row is dropped for a connection that OWNS its credential,
// never for one that has to discover it. A host with no saved connection behind
// it still goes to the system's ssh, because our discovery would open the agent
// this configuration refuses.
func TestDestinationWithoutAVaultProfileStillRefusesAnIdentityAgent(t *testing.T) {
	f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{}, "")
	store := newStubProfileStore()
	other := NewResolver(store, store, newStubSecretStore(),
		WithConfigResolver(ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), f.config, "")))
	answer, err := other.ResolveConnection(t.Context(), Request{Destination: &Destination{Host: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Carrier != CarrierPlain || answer.Reason != PlainReasonIdentityAgent {
		t.Fatalf("carrier = %q reason = %q, want plain with %q", answer.Carrier, answer.Reason, PlainReasonIdentityAgent)
	}
}

// TestOnlyACredentialTheLadderUsesKeepsTheIdentityAgentRowOff is the edge the
// first fix got wrong (ALX-2780, round 2): a Vault REFERENCE is not a
// credential. A profile whose only binding is a key passphrase has no key to
// unlock, so the dial falls to OpenSSH's own key discovery — the one arm that
// opens the agent `IdentityAgent none` refuses. The exception has to be read
// from the arm the dial takes, which is what ssh.DialCredential owns.
//
// The carrier follows the same arm (ALX-3630): a secret the ladder never
// reaches is not one the system's ssh has to carry, so a row that stays OFF
// means the system's ssh opens the host, not a Vault refusal.
func TestOnlyACredentialTheLadderUsesKeepsTheIdentityAgentRowOff(t *testing.T) {
	own := filepath.Join(t.TempDir(), "own_ed25519")
	for _, tc := range []struct {
		name   string
		opts   profile.StoredSSHProfileOptions
		native bool
	}{
		{
			name: "a passphrase with no key to unlock",
			opts: profile.StoredSSHProfileOptions{KeyPassphraseSecret: "vault-passphrase"},
		},
		{
			name: "a password left behind on a publicKey profile",
			opts: profile.StoredSSHProfileOptions{
				PasswordSecret: "vault-password", Auth: auth(profile.AuthPublicKey),
			},
		},
		{
			name: "a passphrase left behind on a publicKey profile",
			opts: profile.StoredSSHProfileOptions{
				KeyPassphraseSecret: "vault-passphrase", Auth: auth(profile.AuthPublicKey),
			},
		},
		{
			name:   "a stored key",
			opts:   profile.StoredSSHProfileOptions{KeySecret: "vault-key"},
			native: true,
		},
		{
			name:   "a key file with a stored passphrase",
			opts:   profile.StoredSSHProfileOptions{KeyPath: str(own), KeyPassphraseSecret: "vault-passphrase"},
			native: true,
		},
		{
			name:   "a stored password",
			opts:   profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"},
			native: true,
		},
		{
			name:   "the method that asks the person",
			opts:   profile.StoredSSHProfileOptions{KeyPassphraseSecret: "vault-passphrase", Auth: auth(profile.AuthKeyboardInteractive)},
			native: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVaultAuthFixture(t, tc.opts, "")
			answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: f.profile})
			if tc.native {
				if err != nil {
					t.Fatalf("a saved Vault connection the dial can authenticate was refused: %v", err)
				}
				if answer.Carrier != CarrierOurs {
					t.Fatalf("carrier = %q reason = %q, want ours", answer.Carrier, answer.Reason)
				}
				return
			}
			// The ladder reaches key discovery, so the agent this configuration
			// switched off WOULD be consulted: the destination is the system's
			// ssh, which honours that configuration. The Vault reference is not a
			// refusal reason, because the dial never reaches it.
			if err != nil {
				t.Fatalf("a connection the system's ssh can open was refused: %v", err)
			}
			if answer.Carrier != CarrierPlain || answer.Reason != PlainReasonIdentityAgent {
				t.Fatalf("carrier = %q reason = %q, want the system's ssh with %q",
					answer.Carrier, answer.Reason, PlainReasonIdentityAgent)
			}
		})
	}
}

// TestASavedJumpThatMustBeTheSystemsSSHIsRefusedBeforeTheAgentIsOpened is the
// second regression ALX-2780 reproduced (internal/connection/resolver.go): a
// saved destination with a Vault password whose saved JUMP is set to the AGENT
// method. The destination's own row is dropped by its own credential, the route
// was built without asking the hop's carrier question, and the jump's agent was
// opened on the way — while the hop's own configuration says `IdentityAgent
// none`, which is exactly the carrier it refuses. One open has one carrier, so
// the route is the system's ssh, and the system's ssh cannot be handed the
// destination's Vault secret.
func TestASavedJumpThatMustBeTheSystemsSSHIsRefusedBeforeTheAgentIsOpened(t *testing.T) {
	f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"}, "")
	hop := savedProfile(t, f.store, profile.SSHProfile{
		Base: profile.Base{ID: "hop", Name: "Bastion by agent"},
		Options: profile.StoredSSHProfileOptions{
			Host: "bastion", Auth: auth(profile.AuthAgent),
		},
	})
	savedProfile(t, f.store, profile.SSHProfile{
		Base: profile.Base{ID: "saved", Name: "Saved"},
		Options: profile.StoredSSHProfileOptions{
			Host: "fixture", PasswordSecret: "vault-password", JumpHost: &hop,
		},
	})

	answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: "saved"})
	if err == nil {
		t.Fatalf("answer = carrier %q, want a refusal: the jump's agent is forbidden and its secret cannot go to the system's ssh", answer.Carrier)
	}
	if !strings.Contains(err.Error(), "IdentityAgent") {
		t.Fatalf("error does not name the directive that decided it: %v", err)
	}
	if !strings.Contains(err.Error(), "Bastion by agent") {
		t.Fatalf("error does not name the jump connection the row belongs to: %v", err)
	}
	if strings.Contains(err.Error(), "none") {
		t.Fatalf("error publishes the directive's value: %v", err)
	}
}

// TestASavedJumpWithoutARefusalKeepsTheRouteIsTheCounterweight: the hop's
// carrier question must not turn a supported saved route into the system's ssh.
// The hop here owns its credential, which is the state in which the agent row
// describes a policy our dial never consults.
func TestASavedJumpWithoutARefusalKeepsTheRouteIsTheCounterweight(t *testing.T) {
	f := newVaultAuthFixture(t, profile.StoredSSHProfileOptions{PasswordSecret: "vault-password"}, "")
	hop := savedProfile(t, f.store, profile.SSHProfile{
		Base:    profile.Base{ID: "hop", Name: "Bastion"},
		Options: profile.StoredSSHProfileOptions{Host: "bastion", PasswordSecret: "hop-password"},
	})
	savedProfile(t, f.store, profile.SSHProfile{
		Base: profile.Base{ID: "saved", Name: "Saved"},
		Options: profile.StoredSSHProfileOptions{
			Host: "fixture", PasswordSecret: "vault-password", JumpHost: &hop,
		},
	})

	answer, err := f.resolver.ResolveConnection(t.Context(), Request{ProfileID: "saved"})
	if err != nil {
		t.Fatalf("a supported saved jump route was refused: %v", err)
	}
	if answer.Carrier != CarrierOurs || answer.Config == nil || answer.Config.JumpConfig == nil {
		t.Fatalf("answer = %+v, want ours through the saved bastion", answer)
	}
}
