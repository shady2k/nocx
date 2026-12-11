package connection

// The unified resolver's own answers (design §5.7, C14): which carrier a
// destination resolves to, which saved connection supplies the credential, and
// the closed table of reasons the system's ssh runs instead.
//
// The oracle is a fake here and that is deliberate: the count of `ssh -G`
// invocations is part of the answer (nocx-u0yy1), and a test over the real
// binary could not assert it — the real resolver's cache would hide a second
// question, and the defect was a second question.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/plainssh"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/ssh"
)

// oracleStub is a ConfigResolver that answers fixtures and remembers what it
// was asked.
type oracleStub struct {
	answers    map[string]*ssh.HostConfig
	argvAnswer *ssh.HostConfig
	err        error

	hostsAsked []string
	argvsAsked [][]string
}

func newOracleStub(answers map[string]*ssh.HostConfig) *oracleStub {
	return &oracleStub{answers: answers}
}

func (o *oracleStub) ResolveHost(ctx context.Context, host string) (string, error) {
	hc, err := o.ResolveConfig(ctx, host)
	if err != nil {
		return host, err
	}
	return hc.HostName, nil
}

func (o *oracleStub) ResolveConfig(_ context.Context, host string) (*ssh.HostConfig, error) {
	o.hostsAsked = append(o.hostsAsked, host)
	if o.err != nil {
		return nil, o.err
	}
	if hc, ok := o.answers[host]; ok {
		return hc, nil
	}
	return &ssh.HostConfig{HostName: host, User: "dev", Port: 22}, nil
}

func (o *oracleStub) ResolveArgv(_ context.Context, argv []string) (*ssh.HostConfig, error) {
	o.argvsAsked = append(o.argvsAsked, argv)
	if o.err != nil {
		return nil, o.err
	}
	if o.argvAnswer != nil {
		return o.argvAnswer, nil
	}
	host := argv[len(argv)-1]
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		host = host[at+1:]
	}
	if hc := o.answers[host]; hc != nil {
		return hc, nil
	}
	return &ssh.HostConfig{HostName: host, User: "dev", Port: 22}, nil
}

// savedProfile stores one profile in the stub store and answers its id.
func savedProfile(t *testing.T, ps *stubProfileStore, p profile.SSHProfile) string {
	t.Helper()
	if err := ps.SaveProfile(p); err != nil {
		t.Fatalf("SaveProfile(%s): %v", p.ID, err)
	}
	return p.ID
}

func port(n int) *int                           { return &n }
func str(s string) *string                      { return &s }
func auth(a profile.AuthMode) *profile.AuthMode { return &a }

// fixtureOracle is the answer a plain, healthy destination gets: an alias whose
// own Port and IdentityFile differ from ssh's defaults, which is exactly the
// case nocx-u0yy1 lost.
func fixtureOracle() *oracleStub {
	return newOracleStub(map[string]*ssh.HostConfig{
		"prod": {
			HostName:      "prod.internal.example",
			User:          "deploy",
			Port:          2222,
			IdentityFiles: []string{"/home/dev/.ssh/prod_ed25519"},
		},
	})
}

// TestAnAliasResolvesWithOneOracleCallAndItsOwnPort is nocx-u0yy1's rule at the
// resolver: one `ssh -G`, asked about the name the person gave, and the port and
// identity that name resolves to are what the answer carries.
func TestAnAliasResolvesWithOneOracleCallAndItsOwnPort(t *testing.T) {
	oracle := fixtureOracle()
	r := NewResolver(newStubProfileStore(), newStubProfileStore(), newStubSecretStore(),
		WithConfigResolver(oracle))

	answer, err := r.ResolveConnection(context.Background(), Request{
		Destination: &Destination{Host: "prod"},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}

	if got, want := oracle.hostsAsked, []string{"prod"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ssh -G was asked about %v, want exactly %v — once, and about the alias", got, want)
	}
	if answer.Carrier != CarrierOurs {
		t.Fatalf("Carrier = %q, want %q (reason %q)", answer.Carrier, CarrierOurs, answer.Reason)
	}
	if answer.Host != "prod" {
		t.Errorf("Host = %q, want the alias the person named", answer.Host)
	}
	if answer.Config == nil {
		t.Fatal("Config is nil for an ours answer")
	}
	if answer.Config.Port != 2222 {
		t.Errorf("Port = %d, want 2222 from the alias's own configuration", answer.Config.Port)
	}
	if answer.Config.User != "deploy" {
		t.Errorf("User = %q, want deploy from the alias", answer.Config.User)
	}
	if got, want := answer.Identities, []string{"/home/dev/.ssh/prod_ed25519"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Identities = %v, want the alias's own key list %v", got, want)
	}
	// The list is reported, not copied: a discovered default turned into a
	// named credential would be offered alone.
	if answer.Config.KeyFile != "" {
		t.Errorf("KeyFile = %q, want empty — the oracle's list is not a named credential", answer.Config.KeyFile)
	}
	if answer.ProfileID != "" || len(answer.Ambiguous) != 0 {
		t.Errorf("ProfileID = %q, Ambiguous = %v, want no saved connection for an ad-hoc alias", answer.ProfileID, answer.Ambiguous)
	}
}

// TestASavedConnectionResolvesThroughItsProfile: a saved connection's credential
// and route come from the profile door, and the oracle is asked once about the
// profile's own host.
func TestASavedConnectionResolvesThroughItsProfile(t *testing.T) {
	ps := newStubProfileStore()
	ss := newStubSecretStore()
	id := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_prod", Name: "prod"},
		Options: profile.StoredSSHProfileOptions{
			Host:    "prod",
			Port:    port(2222),
			User:    str("deploy"),
			Auth:    auth(profile.AuthMode("publicKey")),
			KeyPath: str("/home/dev/.ssh/prod_ed25519"),
		},
	})
	oracle := fixtureOracle()
	r := NewResolver(ps, ps, ss, WithConfigResolver(oracle))

	answer, err := r.ResolveConnection(context.Background(), Request{ProfileID: id})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if got, want := oracle.hostsAsked, []string{"prod"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ssh -G was asked about %v, want exactly %v", got, want)
	}
	if answer.Carrier != CarrierOurs || answer.ProfileID != id {
		t.Fatalf("answer = %+v, want ours through %q", answer, id)
	}
	if answer.Config.KeyFile != "/home/dev/.ssh/prod_ed25519" {
		t.Errorf("KeyFile = %q, want the profile's own key", answer.Config.KeyFile)
	}
	if answer.Config.AuthorizedEndpoint != "prod.internal.example:2222" {
		t.Errorf("AuthorizedEndpoint = %q, want the oracle's canonical endpoint", answer.Config.AuthorizedEndpoint)
	}
}

// TestExactlyOneSavedConnectionTakesTheCredential is design §5.7's matching
// rule: one saved connection matching host, account and port supplies the
// credential, and the answer names it.
func TestExactlyOneSavedConnectionTakesTheCredential(t *testing.T) {
	ps := newStubProfileStore()
	id := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_keeper", Name: "keeper"},
		Options: profile.StoredSSHProfileOptions{
			Host:    "127.0.0.1",
			Port:    port(2222),
			User:    str("dev"),
			KeyPath: str("/home/dev/.ssh/keeper"),
		},
	})
	oracle := newOracleStub(map[string]*ssh.HostConfig{
		"127.0.0.1": {HostName: "127.0.0.1", User: "dev", Port: 2222, IdentityFiles: []string{"/home/dev/.ssh/id_ed25519"}},
	})
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))

	answer, err := r.ResolveConnection(context.Background(), Request{
		Destination: &Destination{Host: "127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if answer.ProfileID != "" || answer.Config == nil || answer.Config.ProfileID != id {
		t.Fatalf("the address must own the pane while the matching profile supplies the credential: %+v", answer)
	}
	if len(answer.Ambiguous) != 0 {
		t.Errorf("Ambiguous = %v, want none for a single match", answer.Ambiguous)
	}
	if answer.Config.KeyFile != "/home/dev/.ssh/keeper" {
		t.Errorf("KeyFile = %q, want the matched profile's credential", answer.Config.KeyFile)
	}
	// The profile's host IS the destination, so the one oracle call this
	// resolution is allowed has already answered it.
	if got, want := oracle.hostsAsked, []string{"127.0.0.1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ssh -G was asked about %v, want exactly %v", got, want)
	}
}

// TestAMatchedConnectionIsNeverASecondOracleQuestion: the destination the
// person named is the one thing ssh -G is asked about, even when the saved
// connection spells the same host another way (nocx-u0yy1).
func TestAMatchedConnectionIsNeverASecondOracleQuestion(t *testing.T) {
	ps := newStubProfileStore()
	id := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_alias", Name: "alias"},
		Options: profile.StoredSSHProfileOptions{
			Host: "alias-in-config", Port: port(2222), User: str("dev"),
			KeyPath: str("/home/dev/.ssh/alias"),
		},
	})
	oracle := newOracleStub(map[string]*ssh.HostConfig{
		"prod.example.com": {HostName: "alias-in-config", User: "dev", Port: 2222},
	})
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))

	answer, err := r.ResolveConnection(context.Background(), Request{
		Destination: &Destination{Host: "prod.example.com"},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if got, want := oracle.hostsAsked, []string{"prod.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ssh -G was asked about %v, want exactly %v — the saved connection is not a second question", got, want)
	}
	if answer.ProfileID != "" || answer.Config == nil || answer.Config.ProfileID != id {
		t.Fatalf("the alias must own the pane while the canonical match supplies the credential: %+v", answer)
	}
	if answer.Config.KeyFile != "/home/dev/.ssh/alias" {
		t.Errorf("KeyFile = %q, want the matched profile's credential", answer.Config.KeyFile)
	}
}

// TestSeveralSavedConnectionsApplyNoCredential is the other half: an ambiguous
// destination applies NONE, says so, and lets the oracle's own answer stand.
func TestSeveralSavedConnectionsApplyNoCredential(t *testing.T) {
	ps := newStubProfileStore()
	first := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_a", Name: "a"},
		Options: profile.StoredSSHProfileOptions{
			Host: "127.0.0.1", Port: port(2222), User: str("dev"),
			KeyPath: str("/home/dev/.ssh/a"),
		},
	})
	second := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_b", Name: "b"},
		Options: profile.StoredSSHProfileOptions{
			Host: "127.0.0.1", Port: port(2222), User: str("dev"),
			KeyPath: str("/home/dev/.ssh/b"),
		},
	})
	oracle := newOracleStub(map[string]*ssh.HostConfig{
		"127.0.0.1": {HostName: "127.0.0.1", User: "dev", Port: 2222, IdentityFiles: []string{"/home/dev/.ssh/id_ed25519"}},
	})
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))

	answer, err := r.ResolveConnection(context.Background(), Request{
		Destination: &Destination{Host: "127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if answer.Carrier != CarrierOurs {
		t.Fatalf("Carrier = %q, want ours with no credential applied", answer.Carrier)
	}
	if answer.ProfileID != "" {
		t.Errorf("ProfileID = %q, want none when several saved connections match", answer.ProfileID)
	}
	if got, want := answer.Ambiguous, []string{first, second}; !reflect.DeepEqual(got, want) {
		t.Errorf("Ambiguous = %v, want %v", got, want)
	}
	if answer.Config.KeyFile != "" || answer.Config.Secrets != nil {
		t.Errorf("answer applied a credential (%q, Secrets %v) where the destination was ambiguous",
			answer.Config.KeyFile, answer.Config.Secrets != nil)
	}
}

// TestAnExplicitTypedIdentityWinsAndYieldsNoProfile: the person said which key,
// so no saved connection's credential is chosen behind their back.
func TestAnExplicitTypedIdentityWinsAndYieldsNoProfile(t *testing.T) {
	ps := newStubProfileStore()
	savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_typed", Name: "typed"},
		Options: profile.StoredSSHProfileOptions{
			Host: "typed.example.com", Port: port(2222), User: str("dev"),
			KeyPath: str("/home/dev/.ssh/profile_key"),
		},
	})
	oracle := newOracleStub(map[string]*ssh.HostConfig{
		"typed.example.com": {HostName: "typed.example.com", User: "dev", Port: 2222},
	})
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))

	argv := []string{"ssh", "-G", "-i", "/home/dev/.ssh/typed_key", "-p", "2222", "--", "dev@typed.example.com"}
	answer, err := r.ResolveConnection(context.Background(), Request{
		Typed: &TypedPlan{
			Destination: Destination{Host: "typed.example.com", User: "dev", Port: 2222},
			Options:     []string{"-i/home/dev/.ssh/typed_key"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if got, want := oracle.argvsAsked, [][]string{argv}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ssh -G was asked %v, want exactly the typed argv %v", got, want)
	}
	if oracle.hostsAsked != nil {
		t.Errorf("ssh -G was asked about hosts %v as well, want one question per resolution", oracle.hostsAsked)
	}
	if answer.ProfileID != "" {
		t.Errorf("ProfileID = %q, want none when the line named its own identity", answer.ProfileID)
	}
	if answer.Config.KeyFile != "/home/dev/.ssh/typed_key" {
		t.Errorf("KeyFile = %q, want the identity the person named", answer.Config.KeyFile)
	}
	if answer.Config.Port != 2222 {
		t.Errorf("Port = %d, want the typed port", answer.Config.Port)
	}
}

// TestATypedLineMatchesOneSavedConnectionWithoutAnIdentity: with no typed
// identity, the same matching rule applies as for any destination.
func TestATypedLineMatchesOneSavedConnectionWithoutAnIdentity(t *testing.T) {
	ps := newStubProfileStore()
	id := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_match", Name: "match"},
		Options: profile.StoredSSHProfileOptions{
			Host: "typed.example.com", Port: port(2222), User: str("dev"),
			KeyPath: str("/home/dev/.ssh/profile_key"),
		},
	})
	oracle := newOracleStub(map[string]*ssh.HostConfig{
		"typed.example.com": {HostName: "typed.example.com", User: "dev", Port: 2222},
	})
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))

	answer, err := r.ResolveConnection(context.Background(), Request{
		Typed: &TypedPlan{
			Destination: Destination{Host: "typed.example.com"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if answer.ProfileID != "" || answer.Config == nil || answer.Config.ProfileID != id {
		t.Fatalf("the typed destination must own the pane while the matching profile supplies the credential: %+v", answer)
	}
	if answer.Config.KeyFile != "/home/dev/.ssh/profile_key" {
		t.Errorf("KeyFile = %q, want the matched profile's key", answer.Config.KeyFile)
	}
}

// TestTheRefusalTable is design §5.7's closed set, one row per reason. Every row
// is paired with the SAME fixture minus the offending directive: a refusal table
// that refuses everything would pass the first column alone, and one that
// refuses nothing would pass the second.
func TestTheRefusalTable(t *testing.T) {
	skKey := filepath.Join(t.TempDir(), "id_ed25519_sk")
	if err := os.WriteFile(skKey, []byte("sk-key"), 0o600); err != nil {
		t.Fatalf("write fixture sk key: %v", err)
	}

	cases := []struct {
		name      string
		offending ssh.HostConfig
		reason    PlainReason
	}{
		{
			name:      "proxy command",
			offending: ssh.HostConfig{ProxyCommand: "nc %h %p"},
			reason:    PlainReasonProxyCommand,
		},
		{
			name:      "certificate file",
			offending: ssh.HostConfig{CertificateFile: "/home/dev/.ssh/id_ed25519-cert.pub"},
			reason:    PlainReasonCertificateFile,
		},
		{
			name:      "pkcs11 provider",
			offending: ssh.HostConfig{PKCS11Provider: "/usr/lib/opensc-pkcs11.so"},
			reason:    PlainReasonPKCS11Provider,
		},
		{
			name:      "identity agent socket",
			offending: ssh.HostConfig{IdentityAgent: "/run/user/1000/agent.sock"},
			reason:    PlainReasonIdentityAgent,
		},
		{
			name:      "identity agent disabled",
			offending: ssh.HostConfig{IdentityAgent: "none"},
			reason:    PlainReasonIdentityAgent,
		},
		{
			name:      "security key on disk",
			offending: ssh.HostConfig{IdentityFiles: []string{skKey}},
			reason:    PlainReasonSecurityKey,
		},
		{
			name:      "local forward",
			offending: ssh.HostConfig{LocalForwards: []string{"8080 [db]:5432"}},
			reason:    PlainReasonTypedOption,
		},
		{
			name:      "remote forward",
			offending: ssh.HostConfig{RemoteForwards: []string{"9000 [db]:90"}},
			reason:    PlainReasonTypedOption,
		},
		{
			name:      "dynamic forward",
			offending: ssh.HostConfig{DynamicForwards: []string{"1080"}},
			reason:    PlainReasonTypedOption,
		},
		{
			name:      "x11 forwarding",
			offending: ssh.HostConfig{ForwardX11: true},
			reason:    PlainReasonTypedOption,
		},
	}

	healthy := ssh.HostConfig{
		HostName: "plain.example.com",
		User:     "dev",
		Port:     22,
		// ssh -G always names its default keys, and the defaults include
		// security-key paths on every modern OpenSSH. A file that does not
		// exist is not a key this connection has.
		IdentityFiles: []string{"~/.ssh/id_ed25519", "~/.ssh/id_ed25519_sk"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			offending := healthy
			offending.ProxyCommand = tc.offending.ProxyCommand
			offending.CertificateFile = tc.offending.CertificateFile
			offending.PKCS11Provider = tc.offending.PKCS11Provider
			offending.IdentityAgent = tc.offending.IdentityAgent
			offending.ForwardX11 = tc.offending.ForwardX11
			offending.LocalForwards = tc.offending.LocalForwards
			offending.RemoteForwards = tc.offending.RemoteForwards
			offending.DynamicForwards = tc.offending.DynamicForwards
			if tc.offending.IdentityFiles != nil {
				offending.IdentityFiles = tc.offending.IdentityFiles
			}

			r := NewResolver(newStubProfileStore(), newStubProfileStore(), newStubSecretStore(),
				WithConfigResolver(newOracleStub(map[string]*ssh.HostConfig{
					"host": &offending,
				})))

			plain, err := r.ResolveConnection(context.Background(), Request{Destination: &Destination{Host: "host"}})
			if err != nil {
				t.Fatalf("ResolveConnection: %v", err)
			}
			if plain.Carrier != CarrierPlain || plain.Reason != tc.reason {
				t.Fatalf("answer = carrier %q reason %q, want plain with %q", plain.Carrier, plain.Reason, tc.reason)
			}
			if plain.Config != nil {
				t.Error("a plain answer carries a configuration, want none: nothing in this carrier dials it")
			}

			// The paired accepted case: the same destination with the
			// directive absent must be ours, or the row proves nothing.
			r = NewResolver(newStubProfileStore(), newStubProfileStore(), newStubSecretStore(),
				WithConfigResolver(newOracleStub(map[string]*ssh.HostConfig{
					"host": &healthy,
				})))
			accepted, err := r.ResolveConnection(context.Background(), Request{Destination: &Destination{Host: "host"}})
			if err != nil {
				t.Fatalf("ResolveConnection (healthy fixture): %v", err)
			}
			if accepted.Carrier != CarrierOurs {
				t.Fatalf("healthy destination = carrier %q reason %q, want ours", accepted.Carrier, accepted.Reason)
			}
		})
	}
}

// TestAProxyJumpThatResolvesToASavedConnectionIsOurs is the accepted pair for
// the one refusal the resolver can turn into a route.
func TestAProxyJumpThatResolvesToASavedConnectionIsOurs(t *testing.T) {
	ps := newStubProfileStore()
	bastion := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_bastion", Name: "bastion"},
		Options: profile.StoredSSHProfileOptions{
			Host: "bastion.example.com", Port: port(22), User: str("pilot"),
		},
	})
	hc := &ssh.HostConfig{
		HostName:  "inner.example.com",
		User:      "dev",
		Port:      22,
		ProxyJump: "pilot@bastion.example.com:22",
	}
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(newOracleStub(map[string]*ssh.HostConfig{
		"inner.example.com":   hc,
		"bastion.example.com": {HostName: "bastion.example.com", User: "pilot", Port: 22},
	})))

	answer, err := r.ResolveConnection(context.Background(), Request{
		Destination: &Destination{Host: "inner.example.com"},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if answer.Carrier != CarrierOurs {
		t.Fatalf("Carrier = %q reason %q, want ours through the saved bastion", answer.Carrier, answer.Reason)
	}
	if answer.Config.JumpHost != "bastion.example.com" || answer.Config.JumpUser != "pilot" {
		t.Errorf("jump = %q@%q, want the saved bastion", answer.Config.JumpUser, answer.Config.JumpHost)
	}
	if answer.Config.JumpConfig == nil {
		t.Error("JumpConfig is nil, want the hop's own resolved config")
	}
	_ = bastion
}

// TestAProxyJumpThatNamesNoSavedConnectionIsPlain is the refused half of the
// same rule, in both of its shapes: an unknown hop, and a chain a profile route
// cannot express.
func TestAProxyJumpThatNamesNoSavedConnectionIsPlain(t *testing.T) {
	for _, chain := range []string{"pilot@unknown.example.com:22", "a.example.com,b.example.com"} {
		r := NewResolver(newStubProfileStore(), newStubProfileStore(), newStubSecretStore(),
			WithConfigResolver(newOracleStub(map[string]*ssh.HostConfig{
				"inner.example.com": {HostName: "inner.example.com", User: "dev", Port: 22, ProxyJump: chain},
			})))
		answer, err := r.ResolveConnection(context.Background(), Request{
			Destination: &Destination{Host: "inner.example.com"},
		})
		if err != nil {
			t.Fatalf("ResolveConnection: %v", err)
		}
		if answer.Carrier != CarrierPlain || answer.Reason != PlainReasonProxyJump {
			t.Errorf("chain %q = carrier %q reason %q, want plain with %q",
				chain, answer.Carrier, answer.Reason, PlainReasonProxyJump)
		}
	}
}

// TestASavedConnectionIsRefusedByItsConfigurationsOwnDirectives: the refusal
// table applies to the saved connection's resolution too, and the answer still
// names the connection it was about.
func TestASavedConnectionIsRefusedByItsConfigurationsOwnDirectives(t *testing.T) {
	ps := newStubProfileStore()
	id := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "p_proxied", Name: "proxied"},
		Options: profile.StoredSSHProfileOptions{
			Host: "proxied.example.com", Port: port(22), User: str("dev"),
		},
	})
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(newOracleStub(map[string]*ssh.HostConfig{
		"proxied.example.com": {
			HostName: "proxied.example.com", User: "dev", Port: 22,
			ProxyCommand: "cloudflared access ssh --hostname %h",
		},
	})))

	answer, err := r.ResolveConnection(context.Background(), Request{ProfileID: id})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if answer.Carrier != CarrierPlain || answer.Reason != PlainReasonProxyCommand {
		t.Fatalf("answer = carrier %q reason %q, want plain with %q", answer.Carrier, answer.Reason, PlainReasonProxyCommand)
	}
	if answer.ProfileID != id {
		t.Errorf("ProfileID = %q, want %q — the refusal is about this connection", answer.ProfileID, id)
	}
}

// TestAResolutionNamesExactlyOneDestination keeps the request honest.
func TestAResolutionNamesExactlyOneDestination(t *testing.T) {
	r := NewResolver(newStubProfileStore(), newStubProfileStore(), newStubSecretStore())
	for _, req := range []Request{
		{},
		{ProfileID: "p", Destination: &Destination{Host: "h"}},
		{Destination: &Destination{Host: ""}},
		{Destination: &Destination{Host: "-oProxyCommand=evil"}},
	} {
		if _, err := r.ResolveConnection(context.Background(), req); err == nil {
			t.Errorf("ResolveConnection(%+v) = no error, want a refusal", req)
		}
	}
}

// TestAnUnknownSavedConnectionIsAnError: an id the store does not hold is not a
// destination, and resolving it must not turn into an ad-hoc open.
func TestAnUnknownSavedConnectionIsAnError(t *testing.T) {
	r := NewResolver(newStubProfileStore(), newStubProfileStore(), newStubSecretStore())
	_, err := r.ResolveConnection(context.Background(), Request{ProfileID: "p_missing"})
	if !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("err = %v, want ErrProfileNotFound", err)
	}
}

// TestADegradedOracleStillAnswers keeps the promise that a host opens somehow:
// the refusal table needs an answer it does not have, so it says nothing.
func TestADegradedOracleStillAnswers(t *testing.T) {
	oracle := &oracleStub{answers: map[string]*ssh.HostConfig{}, err: errors.New("ssh -G timed out")}
	r := NewResolver(newStubProfileStore(), newStubProfileStore(), newStubSecretStore(),
		WithConfigResolver(oracle))

	answer, err := r.ResolveConnection(context.Background(), Request{
		Destination: &Destination{Host: "somewhere", Port: 2200},
	})
	if err != nil {
		t.Fatalf("ResolveConnection: %v", err)
	}
	if answer.Carrier != CarrierOurs {
		t.Fatalf("Carrier = %q, want ours when the oracle cannot answer", answer.Carrier)
	}
	if answer.Config.Port != 2200 {
		t.Errorf("Port = %d, want the requested 2200", answer.Config.Port)
	}
	if strings.Contains(answer.Config.AuthorizedEndpoint, ":0") {
		t.Errorf("AuthorizedEndpoint = %q, want a port", answer.Config.AuthorizedEndpoint)
	}
}

func TestPlainResolutionKeepsTheChosenRoute(t *testing.T) {
	oracle := fixtureOracle()
	oracle.answers["prod"].IdentityAgent = "none"
	store := newStubProfileStore()
	r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
	answer, err := r.ResolveConnection(context.Background(), Request{
		Destination: &Destination{Host: "prod", User: "chosen", Port: 3333},
	})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Reason != PlainReasonIdentityAgent || answer.Plain == nil ||
		answer.Plain.Alias != "prod" || answer.Plain.User != "chosen" || answer.Plain.Port != 3333 {
		t.Fatalf("unexpected system SSH answer: %+v", answer)
	}
	if !reflect.DeepEqual(oracle.hostsAsked, []string{"prod"}) {
		t.Fatalf("oracle calls: %v", oracle.hostsAsked)
	}
}

func TestDeletedProfileUsesTheStoredRouteWithoutMatchingAnotherProfile(t *testing.T) {
	oracle := fixtureOracle()
	store := newStubProfileStore()
	savedProfile(t, store, profile.SSHProfile{
		Base:    profile.Base{ID: "another", Name: "Another profile"},
		Options: profile.StoredSSHProfileOptions{Host: "prod", User: str("deploy"), Port: port(3333)},
	})
	r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
	answer, err := r.ResolveConnection(context.Background(), Request{
		ProfileID:   "deleted",
		StoredRoute: &StoredRoute{Destination: Destination{Host: "prod", User: "deploy", Port: 3333}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if answer.ProfileID != "" || answer.Config == nil || answer.Config.Port != 3333 {
		t.Fatalf("unexpected fallback: %+v", answer)
	}
}

func TestSystemSSHRefusesAVaultOnlyProfileWithoutReadingTheSecret(t *testing.T) {
	oracle := fixtureOracle()
	oracle.answers["prod"].CertificateFile = "/config/identity-cert.pub"
	store := newStubProfileStore()
	id := savedProfile(t, store, profile.SSHProfile{
		Base: profile.Base{ID: "vault-only", Name: "Vault only"},
		Options: profile.StoredSSHProfileOptions{
			Host: "prod", User: str("deploy"), Port: port(2222),
			Auth: auth(profile.AuthPassword), PasswordSecret: "vault:private",
		},
	})
	r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
	_, err := r.ResolveConnection(t.Context(), Request{ProfileID: id})
	if err == nil || !strings.Contains(err.Error(), "configure its identity in OpenSSH") ||
		strings.Contains(err.Error(), "vault:private") {
		t.Fatalf("unexpected refusal: %v", err)
	}
}

func TestProfileWithoutUserOrPortKeepsAliasConfiguration(t *testing.T) {
	for _, system := range []bool{false, true} {
		store := newStubProfileStore()
		id := savedProfile(t, store, profile.SSHProfile{
			Base:    profile.Base{ID: "alias-profile", Name: "Alias profile"},
			Options: profile.StoredSSHProfileOptions{Host: "work-alias"},
		})
		hc := &ssh.HostConfig{HostName: "work.example", User: "remote", Port: 4022}
		if system {
			hc.IdentityAgent = "none"
		}
		oracle := newOracleStub(map[string]*ssh.HostConfig{"work-alias": hc})
		r := NewResolver(store, store, nil, WithConfigResolver(oracle))
		answer, err := r.ResolveConnection(t.Context(), Request{ProfileID: id})
		if err != nil {
			t.Fatal(err)
		}
		if system {
			if answer.Plain == nil || answer.Plain.User != "" || answer.Plain.Port != 0 {
				t.Fatalf("plain launch supplied a user or port the profile did not choose: %+v", answer.Plain)
			}
		} else if answer.Config == nil || answer.Config.User != "remote" || answer.Config.Port != 4022 ||
			answer.Config.AuthorizedEndpoint != "work.example:4022" {
			t.Fatalf("profile lost the alias configuration: %+v", answer.Config)
		}
	}
}

func TestPlainSSHUsesTheConfirmedAliasOfASavedAddress(t *testing.T) {
	binary, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	config := filepath.Join(home, ".ssh", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(
		"Host vm-agents\n  HostName 192.0.2.25\n  IdentityFile ~/alias-key\n"+
			"Host other\n  HostName 192.0.2.26\n"+
			"Host other-account\n  HostName 192.0.2.25\n  User other\n"+
			"Host other-route\n  HostName 192.0.2.25\n  ProxyCommand /bin/false\n"+
			"Host *\n  User dev\n  IdentityAgent none\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newStubProfileStore()
	_, logger := logtest.New(t)
	r := NewResolver(store, store, nil, WithConfigResolver(ssh.NewSSHConfigResolver(logger, config, binary)))
	const address = "192.0.2.25"
	bastion := savedProfile(t, store, profile.SSHProfile{
		Base:    profile.Base{ID: "bastion", Name: "Bastion"},
		Options: profile.StoredSSHProfileOptions{Host: "jump.example"},
	})
	for _, tc := range []struct {
		name string
		jump *string
		want string
	}{
		{"vm-agents", nil, "vm-agents"},
		{"vm-agents", &bastion, "vm-agents"},
		{"other", nil, address},
		{"other-account", nil, address},
		{"other-route", nil, address},
		{"", nil, address},
	} {
		testName := tc.name
		if tc.jump != nil {
			testName += "-via-saved-jump"
		}
		t.Run(testName, func(t *testing.T) {
			req := Request{Destination: &Destination{Host: address}}
			if tc.name != "" {
				id := savedProfile(t, store, profile.SSHProfile{
					Base:    profile.Base{ID: tc.name, Name: tc.name},
					Options: profile.StoredSSHProfileOptions{Host: address, JumpHost: tc.jump},
				})
				req = Request{ProfileID: id}
			}
			answer, err := r.ResolveConnection(t.Context(), req)
			if err != nil || answer.Plain == nil || answer.Reason != PlainReasonIdentityAgent {
				t.Fatalf("resolve = %+v, %v, want Plain SSH because of IdentityAgent", answer, err)
			}
			args, err := plainssh.LaunchArgs(*answer.Plain)
			if err != nil {
				t.Fatal(err)
			}
			if got := args[len(args)-1]; got != tc.want {
				t.Errorf("system ssh destination = %q, want %q", got, tc.want)
			}
			out, err := exec.CommandContext(t.Context(), binary, append([]string{"-G"}, args...)...).Output()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(out), "identityfile ~/alias-key\n"); got != (tc.want == "vm-agents") {
				t.Errorf("system ssh used the alias identity = %t for destination %q", got, tc.want)
			}
			if tc.jump != nil && !strings.Contains(string(out), "proxyjump jump.example\n") {
				t.Errorf("system ssh did not keep the profile's ProxyJump: %v", args)
			}
		})
	}
}

func TestSavedProfileMatchingUsesOnlyProvenOpenSSHDefaults(t *testing.T) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, []byte(
		"Match originalhost match-alias user fixture-deploy\n  Port 3333\n"+
			"Host work-alias match-alias\n  HostName work.example\n  User fixture-deploy\n  Port 2222\n"+
			"Host other-alias\n  HostName other.example\n  User "+account.Username+"\n  Port 22\n"+
			"Host other.example\n  User other-deploy\n  Port 3333\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newStubProfileStore()
	for _, host := range []string{"work-alias", "other.example"} {
		savedProfile(t, store, profile.SSHProfile{
			Base:    profile.Base{ID: host, Name: host},
			Options: profile.StoredSSHProfileOptions{Host: host, Auth: auth(profile.AuthPublicKey), KeySecret: "vault-key"},
		})
	}
	savedProfile(t, store, profile.SSHProfile{
		Base: profile.Base{ID: "match-alias", Name: "Match user profile"},
		Options: profile.StoredSSHProfileOptions{
			Host: "match-alias", User: str("fixture-deploy"), Auth: auth(profile.AuthPublicKey), KeySecret: "vault-key",
		},
	})
	for _, tc := range []struct {
		name                  string
		req                   Request
		wantProfile, wantUser string
		wantPort              int
	}{
		{"saved open", Request{ProfileID: "work-alias"}, "work-alias", "fixture-deploy", 2222},
		{"same alias", Request{Destination: &Destination{Host: "work-alias"}}, "work-alias", "fixture-deploy", 2222},
		{"same explicit endpoint", Request{Destination: &Destination{Host: "work-alias", User: "fixture-deploy", Port: 2222}}, "work-alias", "fixture-deploy", 2222},
		{"Match user saved open", Request{ProfileID: "match-alias"}, "match-alias", "fixture-deploy", 3333},
		{"Match user ad hoc open", Request{Destination: &Destination{Host: "match-alias"}}, "", "fixture-deploy", 2222},
		{"Match user equivalent arguments", Request{Destination: &Destination{Host: "match-alias", User: "fixture-deploy"}}, "match-alias", "fixture-deploy", 3333},
		{"overridden user", Request{Destination: &Destination{Host: "work-alias", User: account.Username}}, "", account.Username, 2222},
		{"overridden port", Request{Destination: &Destination{Host: "work-alias", Port: 22}}, "", "fixture-deploy", 22},
		{"overridden endpoint", Request{Destination: &Destination{Host: "work-alias", User: account.Username, Port: 22}}, "", account.Username, 22},
		{"different alias", Request{Destination: &Destination{Host: "other-alias"}}, "", account.Username, 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oracle := ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), config, sshBin)
			r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
			answer, err := r.ResolveConnection(t.Context(), tc.req)
			cfg := answer.Config
			if err != nil || cfg == nil || cfg.User != tc.wantUser || cfg.Port != tc.wantPort ||
				cfg.ProfileID != tc.wantProfile || (cfg.KeySecretID == "vault-key") != (tc.wantProfile != "") {
				t.Fatalf("resolved route/credential = %+v, err = %v; want %s:%d with credential profile %q",
					cfg, err, tc.wantUser, tc.wantPort, tc.wantProfile)
			}
		})
	}
}

type countingMatchStore struct {
	*stubProfileStore
	profiles, groups int
}

func (s *countingMatchStore) LoadProfiles() ([]profile.SSHProfile, error) {
	s.profiles++
	return s.stubProfileStore.LoadProfiles()
}

func (s *countingMatchStore) LoadGroups() ([]profile.ProfileGroup, error) {
	s.groups++
	return s.stubProfileStore.LoadGroups()
}

type countingMatchOracle struct {
	*oracleStub
	launches int
}

func (o *countingMatchOracle) ResolveLaunchConfig(ctx context.Context, _ []string, host string) (*ssh.HostConfig, error) {
	o.launches++
	return o.oracleStub.ResolveConfig(ctx, host)
}

func TestExplicitAliasChecksDefaultsOnceAcrossMatchingProfiles(t *testing.T) {
	store := &countingMatchStore{stubProfileStore: newStubProfileStore()}
	for _, id := range []string{"first", "second"} {
		savedProfile(t, store.stubProfileStore, profile.SSHProfile{
			Base:    profile.Base{ID: id, Name: id},
			Options: profile.StoredSSHProfileOptions{Host: "prod", KeySecret: "vault-key"},
		})
	}
	oracle := &countingMatchOracle{oracleStub: fixtureOracle()}
	r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
	answer, err := r.ResolveConnection(t.Context(), Request{
		Destination: &Destination{Host: "prod", User: "deploy", Port: 2222},
	})
	if err != nil || !reflect.DeepEqual(answer.Ambiguous, []string{"first", "second"}) ||
		answer.Config == nil || answer.Config.KeySecretID != "" {
		t.Fatalf("ambiguous alias applied a credential or lost a match: %+v, %v", answer, err)
	}
	if oracle.launches != 1 || !reflect.DeepEqual(oracle.hostsAsked, []string{"prod", "prod"}) {
		t.Errorf("ssh -G asked about %v (%d exact launches); want one launch and one base question", oracle.hostsAsked, oracle.launches)
	}
	if store.profiles != 1 || store.groups != 1 {
		t.Errorf("loaded profiles %d times and groups %d times; want one read of each", store.profiles, store.groups)
	}
}

func TestProxyJumpMatchesAProfileWithAnOpenSSHPort(t *testing.T) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	store := newStubProfileStore()
	savedProfile(t, store, profile.SSHProfile{
		Base: profile.Base{ID: "bastion", Name: "Bastion"},
		Options: profile.StoredSSHProfileOptions{
			Host: "bastion", User: str("pilot"), Auth: auth(profile.AuthPublicKey), KeySecret: "jump-key",
		},
	})
	for _, tc := range []struct {
		name, config string
		wantCarrier  string
	}{
		{"default port", "", CarrierOurs},
		{"conflicting port", "Host bastion\n  Port 2222\n", CarrierPlain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(config, []byte("Host target\n  ProxyJump pilot@bastion:22\n"+tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			oracle := ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), config, sshBin)
			r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
			answer, err := r.ResolveConnection(t.Context(), Request{Destination: &Destination{Host: "target"}})
			if err != nil || answer.Carrier != tc.wantCarrier {
				t.Fatalf("ProxyJump carrier = %q, reason = %q, err = %v; want %q", answer.Carrier, answer.Reason, err, tc.wantCarrier)
			}
			if answer.Carrier == CarrierPlain {
				if answer.Reason != PlainReasonProxyJump {
					t.Fatalf("plain reason = %q, want %q", answer.Reason, PlainReasonProxyJump)
				}
				return
			}
			jump := answer.Config.JumpConfig
			if jump == nil || jump.KeySecretID != "jump-key" || jump.User != "pilot" || jump.Port != 22 {
				t.Fatalf("wrong ProxyJump endpoint or credential: %+v", jump)
			}
		})
	}
}

func TestProxyJumpDoesNotMatchAProfileWhoseHostNamePointsElsewhere(t *testing.T) {
	sshBin, lookupErr := exec.LookPath("ssh")
	if lookupErr != nil {
		t.Skip("OpenSSH is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, []byte(`Host target
  ProxyJump pilot@jump-alias:22
Host jump-alias
  HostName hop.example
Host hop.example
  HostName other.example
`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newStubProfileStore()
	savedProfile(t, store, profile.SSHProfile{
		Base: profile.Base{ID: "hop", Name: "Hop"},
		Options: profile.StoredSSHProfileOptions{
			Host: "hop.example", User: str("pilot"), Port: port(22),
			Auth: auth(profile.AuthPublicKey), KeySecret: "jump-key",
		},
	})
	oracle := ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), config, sshBin)
	r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
	answer, err := r.ResolveConnection(t.Context(), Request{Destination: &Destination{Host: "target"}})
	if err != nil || answer.Carrier != CarrierPlain || answer.Reason != PlainReasonProxyJump ||
		answer.Config != nil || answer.Plain == nil || answer.Plain.Alias != "target" || len(answer.Plain.Jumps) != 0 {
		t.Fatalf("OpenSSH must own the original ProxyJump route: %+v, %v", answer, err)
	}
}

func TestSavedProfileMatchingRefusesDefaultsFromAFailedOracle(t *testing.T) {
	store := newStubProfileStore()
	savedProfile(t, store, profile.SSHProfile{
		Base: profile.Base{ID: "work", Name: "Work"},
		Options: profile.StoredSSHProfileOptions{
			Host: "work-alias", Port: port(22), Auth: auth(profile.AuthPublicKey), KeySecret: "vault-key",
		},
	})
	// A failed ssh -G can report the local account with an unset port.
	oracle := newOracleStub(map[string]*ssh.HostConfig{
		"work-alias": {HostName: "work-alias", User: "local-user"},
	})
	r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
	answer, err := r.ResolveConnection(t.Context(), Request{Destination: &Destination{Host: "work-alias"}})
	if err != nil || answer.Config == nil || answer.Config.ProfileID != "" || answer.Config.KeySecretID != "" {
		t.Fatalf("a degraded config selected saved credentials: %+v, %v", answer.Config, err)
	}
}

func TestProfileInheritsExplicitUserAndPortOverAliasConfiguration(t *testing.T) {
	store := newStubProfileStore()
	group := profile.ProfileGroup{
		ID: "ops", Name: "Operations",
		Defaults: &profile.ProfileDefaults{SparseSSHOptions: profile.SparseSSHOptions{
			User: str("group-user"), Port: port(5555),
		}},
	}
	if err := store.CreateGroup(group); err != nil {
		t.Fatal(err)
	}
	id := savedProfile(t, store, profile.SSHProfile{
		Base:    profile.Base{ID: "group-profile", Name: "Grouped profile", Group: group.ID},
		Options: profile.StoredSSHProfileOptions{Host: "work-alias"},
	})
	hc := &ssh.HostConfig{HostName: "work.example", User: "ssh-user", Port: 4022}
	r := NewResolver(store, store, nil, WithConfigResolver(newOracleStub(map[string]*ssh.HostConfig{"work-alias": hc})))
	ours, err := r.ResolveConnection(t.Context(), Request{ProfileID: id})
	if err != nil || ours.Config == nil || ours.Config.User != "group-user" || ours.Config.Port != 5555 {
		t.Fatalf("integrated SSH lost explicit group settings: %+v, %v", ours, err)
	}
	plain, err := r.ResolveConnection(t.Context(), Request{ProfileID: id, OpenPlain: true})
	if err != nil || plain.Plain == nil || plain.Plain.User != "group-user" || plain.Plain.Port != 5555 {
		t.Fatalf("system SSH lost explicit group settings: %+v, %v", plain, err)
	}
}

func TestResolveConnectionChecksTheRefusalTableWithOpenSSH(t *testing.T) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	dir := t.TempDir()
	sk := filepath.Join(dir, "external_sk")
	if err := os.WriteFile(sk, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		option string
		reason PlainReason
	}{
		{"ProxyCommand /bin/false", PlainReasonProxyCommand},
		{"ProxyJump jump.example", PlainReasonProxyJump},
		{"CertificateFile " + filepath.Join(dir, "user-cert.pub"), PlainReasonCertificateFile},
		{"PKCS11Provider " + filepath.Join(dir, "provider.so"), PlainReasonPKCS11Provider},
		{"IdentityAgent none", PlainReasonIdentityAgent},
		{"IdentityFile " + sk, PlainReasonSecurityKey},
		{"LocalForward 4444 localhost:80", PlainReasonTypedOption},
		{"", ""},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			config := filepath.Join(t.TempDir(), "config")
			if err := os.WriteFile(config, []byte("Host work-alias\n  HostName work.example\n  "+tc.option+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			store := newStubProfileStore()
			oracle := ssh.NewSSHConfigResolver(log.NewSlogAdapter(nil), config, sshBin)
			r := NewResolver(store, store, nil, WithConfigResolver(oracle))
			answer, err := r.ResolveConnection(t.Context(), Request{Destination: &Destination{Host: "work-alias"}})
			if err != nil || answer.Reason != tc.reason || (answer.Plain == nil) != (tc.reason == "") ||
				answer.HostConfig == nil || answer.HostConfig.HostName != "work.example" {
				t.Fatalf("OpenSSH resolution with %q = %+v, %v", tc.option, answer, err)
			}
		})
	}
}

func TestVaultProfileWithOpenSSHSecurityKey(t *testing.T) {
	sshBin, lookupErr := exec.LookPath("ssh")
	if lookupErr != nil {
		t.Skip("OpenSSH is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, ".ssh", "id_ed25519_sk")
	if err := os.Mkdir(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(home, "own_ed25519")
	if err := os.WriteFile(own, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	logger := log.NewSlogAdapter(nil)
	config := filepath.Join(home, "config")
	writeConfig := func(options string) {
		t.Helper()
		if err := os.WriteFile(config, []byte("Host fixture\n  IdentitiesOnly yes\n"+options), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("")
	defaults, err := ssh.NewSSHConfigResolver(logger, config, sshBin).ResolveConfig(t.Context(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !securityKeyIdentity(defaults.IdentityFiles) {
		t.Skip("this OpenSSH does not list the default security key")
	}
	// OpenSSH prints the same IdentityFile list when the user explicitly
	// configures every default path. Include and Host scope must still apply.
	var explicit strings.Builder
	for _, file := range defaults.IdentityFiles {
		relative, err := filepath.Rel(home, file)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&explicit, "  IdentityFile ~/%s\n", relative)
	}
	include := filepath.Join(home, "identities")
	if err := os.WriteFile(include, []byte(explicit.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	probeFailure := filepath.Join(home, "ssh-probe-failure")
	t.Setenv("NOCX_TEST_OPENSSH", sshBin)
	//nolint:gosec // The probe must be executable by the test user in its private directory.
	if err := os.WriteFile(probeFailure, []byte(`#!/bin/sh
if [ "$1" = "-o" ] && [ "$2" = "IdentityFile=none" ]; then
  exit 255
fi
exec "$NOCX_TEST_OPENSSH" "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("reopen and reload", func(t *testing.T) {
		writeConfig("")
		counter := filepath.Join(home, "ssh-calls")
		binary := filepath.Join(home, "ssh-counted")
		t.Setenv("NOCX_TEST_SSH_CALLS", counter)
		//nolint:gosec // The wrapper is executable only by the test user.
		if writeErr := os.WriteFile(binary, []byte(`#!/bin/sh
printf 'call\n' >> "$NOCX_TEST_SSH_CALLS"
exec "$NOCX_TEST_OPENSSH" "$@"
`), 0o700); writeErr != nil {
			t.Fatal(writeErr)
		}
		ps := newStubProfileStore()
		id := savedProfile(t, ps, profile.SSHProfile{
			Base:    profile.Base{ID: "saved", Name: "Saved"},
			Options: profile.StoredSSHProfileOptions{Host: "fixture", KeySecret: "vault-key"},
		})
		r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(ssh.NewSSHConfigResolver(logger, config, binary)))
		req := Request{ProfileID: id}
		checkCalls := func(want int) {
			t.Helper()
			// #nosec G304 -- counter is created by the wrapper inside the test directory.
			data, readErr := os.ReadFile(counter)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if got := strings.Count(string(data), "\n"); got != want {
				t.Errorf("ssh -G invocations = %d, want %d", got, want)
			}
		}
		for range 2 {
			answer, resolveErr := r.ResolveConnection(t.Context(), req)
			if resolveErr != nil || answer.Carrier != CarrierOurs {
				t.Fatalf("opening the Vault profile: carrier=%s, error=%v", answer.Carrier, resolveErr)
			}
			// ONE lookup per open: the refusal table is asked of the answer the
			// open already has, so the second `ssh -G` this used to spend on
			// "which identity files did the configuration name" is gone with the
			// question that needed it (ALX-2777).
			checkCalls(1)
		}

		info, statErr := os.Stat(config)
		if statErr != nil {
			t.Fatal(statErr)
		}
		writeConfig("  IdentityFile ~/.ssh/id_ed25519_sk\n")
		changed := info.ModTime().Add(time.Second)
		if timeErr := os.Chtimes(config, changed, changed); timeErr != nil {
			t.Fatal(timeErr)
		}
		// A security key the machine's configuration names is how OpenSSH would
		// sign, and this connection signs with its stored key instead: the
		// directive cannot take the destination away from our transport.
		answer, resolveErr := r.ResolveConnection(t.Context(), req)
		if resolveErr != nil || answer.Carrier != CarrierOurs {
			t.Fatalf("opening after explicitly configuring the key: carrier=%s, error=%v", answer.Carrier, resolveErr)
		}
		checkCalls(2)

		if removeErr := os.Remove(config); removeErr != nil {
			t.Fatal(removeErr)
		}
		answer, resolveErr = r.ResolveConnection(t.Context(), req)
		if resolveErr != nil || answer.Carrier != CarrierOurs {
			t.Fatalf("opening after removing the config: carrier=%s, error=%v", answer.Carrier, resolveErr)
		}
		checkCalls(3)
	})

	for _, tc := range []struct {
		name, password, key, passphrase, config string
		keyPath                                 string
		forcePlain, quick                       bool
		wantPlain                               PlainReason
		// wantIdentity is the key file the plain launch carries; empty means
		// the system's ssh is left to its own configuration and question.
		wantIdentity string
		wantConflict bool
		probeFails   bool
		// explicitList says this config names the file list that applies to the
		// fixture host, so the identities reported are the configured ones
		// rather than OpenSSH's built-in defaults.
		explicitList bool
	}{
		{name: "password", password: "vault-password"},
		{name: "key", key: "vault-key"},
		{name: "passphrase", passphrase: "vault-passphrase"},
		{name: "quick connect", key: "vault-key", quick: true},
		{name: "no vault credentials", wantPlain: PlainReasonSecurityKey},
		// The Vault's own credential outranks what the machine's configuration
		// would sign with, whether OpenSSH only supplied its defaults or the
		// person configured the same paths explicitly (ALX-2777).
		{name: "explicit default list through include", key: "vault-key", config: "  Include " + include + "\n", explicitList: true},
		{name: "explicit default key", key: "vault-key", config: "  IdentityFile ~/.ssh/id_ed25519_sk\n", explicitList: true},
		{name: "identity under another host", key: "vault-key", config: "Host other\n  IdentityFile ~/.ssh/id_ed25519_sk\n"},
		{name: "forward", key: "vault-key", config: "  ForwardX11 yes\n", wantConflict: true},
		{name: "quick connect forward", key: "vault-key", config: "  ForwardX11 yes\n", quick: true, wantPlain: PlainReasonTypedOption},
		// OPEN WITH PLAIN SSH IS THE ESCAPE HATCH (ALX-3630). The person has
		// asked for the system's ssh BY NAME, and that carrier answers for a
		// credential with its own keys, its agent, or a question in the
		// terminal. Refusing because the Vault also holds a secret removed the
		// one action that exists to reach a host when ours cannot.
		{name: "forced plain", key: "vault-key", forcePlain: true, wantPlain: PlainReasonUserRequested},
		{name: "forced plain with a password", password: "vault-password", forcePlain: true, wantPlain: PlainReasonUserRequested},
		{
			name: "forced plain with a key file and its vault passphrase", keyPath: own, passphrase: "vault-passphrase", forcePlain: true,
			wantPlain: PlainReasonUserRequested, wantIdentity: own,
		},
		// The extra lookup that told a configured key from a default one is no
		// longer asked for a Vault connection, so an ssh that refuses to answer
		// it changes nothing here.
		{name: "the identity-file probe is not needed", key: "vault-key", probeFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeConfig(tc.config)
			ps := newStubProfileStore()
			id := savedProfile(t, ps, profile.SSHProfile{
				Base: profile.Base{ID: "saved", Name: "Saved"},
				Options: profile.StoredSSHProfileOptions{
					Host: "fixture", PasswordSecret: tc.password,
					KeySecret: tc.key, KeyPassphraseSecret: tc.passphrase, KeyPath: str(tc.keyPath),
				},
			})
			binary := sshBin
			if tc.probeFails {
				binary = probeFailure
			}
			r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(ssh.NewSSHConfigResolver(logger, config, binary)))
			req := Request{ProfileID: id, OpenPlain: tc.forcePlain}
			if tc.quick {
				req = Request{Destination: &Destination{Host: "fixture"}}
			}
			answer, err := r.ResolveConnection(t.Context(), req)
			if tc.wantConflict {
				if err == nil || !strings.Contains(err.Error(), "system SSH cannot use the connection's vault credential") {
					t.Fatalf("ResolveConnection = %+v, %v; want Plain SSH credential conflict", answer, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantPlain != "" {
				if answer.Carrier != CarrierPlain || answer.Reason != tc.wantPlain {
					t.Fatalf("ResolveConnection = %+v; want Plain SSH reason %q", answer, tc.wantPlain)
				}
				if answer.Plain == nil || answer.Config != nil {
					t.Fatalf("ResolveConnection = %+v; want a plain launch and no dial config", answer)
				}
				if tc.wantIdentity != "" && answer.Plain.IdentityFile != tc.wantIdentity {
					t.Fatalf("plain launch identity file = %q, want %q", answer.Plain.IdentityFile, tc.wantIdentity)
				}
				return
			}
			cfg := answer.Config
			// The identities reported are the oracle's own list for THIS config,
			// not the default list the fixture measured before the case wrote its
			// own: the two cases that configure the security key explicitly list
			// one file, and the profile's own credential must not be substituted
			// for either answer (ALX-2777).
			wantIdentities := defaults.IdentityFiles
			if configured, resolveErr := answer.HostConfig.ConfiguredIdentityFiles(t.Context()); resolveErr == nil && tc.explicitList {
				wantIdentities = configured
			}
			if answer.Carrier != CarrierOurs || cfg == nil ||
				string(cfg.SecretID) != tc.password || string(cfg.KeySecretID) != tc.key ||
				string(cfg.PassphraseSecretID) != tc.passphrase || !answer.HostConfig.IdentitiesOnly ||
				!reflect.DeepEqual(answer.Identities, wantIdentities) || cfg.KeyFile != "" {
				t.Fatalf("ResolveConnection = %+v, config = %+v, identities = %v (want %v); want native SSH with Vault and OpenSSH options", answer, cfg, answer.Identities, wantIdentities)
			}
		})
	}
}

// A profile that has moved to Password can still carry the key path of the
// method it had before. That path is not a credential the dial presents, so it
// must not decide the carrier either: handed to `ssh -G` it made the refusal
// table name a security key, the profile resolved to system SSH, and system SSH
// refuses a profile whose credential is in the vault — so opening it from
// Connections failed while the same profile's Test, which never asks the
// refusal table, passed.
func TestAPasswordProfileDoesNotPresentItsLeftoverSecurityKey(t *testing.T) {
	sshBin, lookupErr := exec.LookPath("ssh")
	if lookupErr != nil {
		t.Skip("OpenSSH is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, ".ssh", "id_ed25519_sk")
	if err := os.Mkdir(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	logger := log.NewSlogAdapter(nil)
	config := filepath.Join(home, "config")
	if err := os.WriteFile(config, []byte("Host fixture\n  IdentitiesOnly yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaults, err := ssh.NewSSHConfigResolver(logger, config, sshBin).ResolveConfig(t.Context(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !securityKeyIdentity(defaults.IdentityFiles) {
		t.Skip("this OpenSSH does not list the default security key")
	}

	method := profile.AuthPassword
	ps := newStubProfileStore()
	id := savedProfile(t, ps, profile.SSHProfile{
		Base: profile.Base{ID: "saved", Name: "Saved"},
		Options: profile.StoredSSHProfileOptions{
			Host: "fixture", PasswordSecret: "vault-password",
			Auth: &method, KeyPath: &key,
		},
	})
	r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(ssh.NewSSHConfigResolver(logger, config, sshBin)))
	answer, err := r.ResolveConnection(t.Context(), Request{ProfileID: id})
	if err != nil {
		t.Fatalf("opening the Password profile: %v", err)
	}
	if answer.Carrier != CarrierOurs || answer.Config == nil ||
		string(answer.Config.SecretID) != "vault-password" {
		t.Fatalf("ResolveConnection = %+v, config = %+v; want our carrier with the saved password", answer, answer.Config)
	}
}

func TestTypedSSHWithoutExplicitIdentityFallsBackForZeroOrSeveralProfiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		profiles int
		reason   string
	}{
		{"no saved connection", 0, "no-saved-profile"},
		{"several saved connections", 2, "ambiguous-profiles"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ps := newStubProfileStore()
			for i := 0; i < tc.profiles; i++ {
				savedProfile(t, ps, profile.SSHProfile{
					Base:    profile.Base{ID: fmt.Sprintf("p_%d", i), Name: fmt.Sprintf("profile %d", i)},
					Options: profile.StoredSSHProfileOptions{Host: "fixture", User: str("dev"), Port: port(22)},
				})
			}
			oracle := newOracleStub(map[string]*ssh.HostConfig{
				"fixture": {HostName: "fixture", User: "dev", Port: 22},
			})
			r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))
			got, err := r.ResolveConnection(t.Context(), Request{Typed: &TypedPlan{
				Destination: Destination{Host: "fixture"},
			}})
			if err != nil || got.Carrier != CarrierPlain || string(got.Reason) != tc.reason || got.Config != nil {
				t.Fatalf("typed verdict = %+v, %v; want plain %s", got, err, tc.reason)
			}
		})
	}
}

func TestTypedSSHUnsupportedOptionsLeaveTheOriginalLineToOpenSSH(t *testing.T) {
	for _, tc := range []struct {
		option      string
		reason      PlainReason
		oracleCalls int
	}{
		{"-F/another/config", PlainReasonTypedOption, 0},
		{"-oProxyCommand=false", PlainReasonProxyCommand, 1},
	} {
		t.Run(tc.option, func(t *testing.T) {
			ps := newStubProfileStore()
			oracle := newOracleStub(nil)
			oracle.argvAnswer = &ssh.HostConfig{HostName: "fixture", User: "dev", Port: 22, ProxyCommand: "false"}
			r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))
			got, err := r.ResolveConnection(t.Context(), Request{Typed: &TypedPlan{
				Destination: Destination{Host: "fixture"},
				Options:     []string{tc.option},
			}})
			if err != nil || got.Carrier != CarrierPlain || got.Config != nil || got.Reason != tc.reason {
				t.Fatalf("typed verdict = %+v, %v; want plain %s", got, err, tc.reason)
			}
			if got := len(oracle.argvsAsked); got != tc.oracleCalls {
				t.Fatalf("oracle got %d calls, want %d", got, tc.oracleCalls)
			}
		})
	}
}

func TestTypedSSHMatchesAProfileWithAProvenOpenSSHDefault(t *testing.T) {
	store := newStubProfileStore()
	id := savedProfile(t, store, profile.SSHProfile{
		Base: profile.Base{ID: "work", Name: "Work"},
		Options: profile.StoredSSHProfileOptions{
			Host: "work-alias", User: str("pilot"), KeyPath: str("/home/dev/.ssh/profile_key"),
		},
	})
	oracle := &countingMatchOracle{oracleStub: newOracleStub(map[string]*ssh.HostConfig{
		"work-alias": {HostName: "work.example", User: "pilot", Port: 22},
	})}
	r := NewResolver(store, store, newStubSecretStore(), WithConfigResolver(oracle))
	answer, err := r.ResolveConnection(t.Context(), Request{Typed: &TypedPlan{
		Destination: Destination{Host: "work-alias"}, Options: []string{"-lpilot"},
	}})
	if err != nil || answer.Config == nil || answer.Config.ProfileID != id || answer.Config.Port != 22 {
		t.Fatalf("typed SSH lost the matching profile with a proven default port: %+v, %v", answer, err)
	}
	if oracle.launches != 1 {
		t.Fatalf("profile defaults were queried with %d exact launches, want one", oracle.launches)
	}
}

func TestTypedSSHExplicitJumpOverridesMatchedProfileRoute(t *testing.T) {
	for _, tc := range []struct {
		jump    string
		route   string
		queries int
		exact   int
	}{
		{jump: "bastion-b", route: "bastion-b", queries: 2, exact: 1},
		{jump: "pilot@bastion-b:22", route: "bastion-b", queries: 1, exact: 1},
		{jump: "none"},
		{jump: "jump-alias"},
		{jump: "unknown-bastion"},
	} {
		t.Run(tc.jump, func(t *testing.T) {
			ps := newStubProfileStore()
			for _, name := range []string{"bastion-a", "bastion-b"} {
				savedProfile(t, ps, profile.SSHProfile{
					Base:    profile.Base{ID: name, Name: name},
					Options: profile.StoredSSHProfileOptions{Host: name, User: str("pilot"), Port: port(22)},
				})
			}
			id := savedProfile(t, ps, profile.SSHProfile{
				Base: profile.Base{ID: "destination", Name: "destination"},
				Options: profile.StoredSSHProfileOptions{
					Host: "target", User: str("dev"), Port: port(22),
					JumpHost: str("bastion-a"), KeyPath: str("/home/dev/.ssh/profile_key"),
				},
			})
			oracle := &countingMatchOracle{oracleStub: newOracleStub(map[string]*ssh.HostConfig{
				"bastion-b":  {HostName: "bastion-b", User: "pilot", Port: 22},
				"jump-alias": {HostName: "bastion-b", User: "pilot", Port: 22},
			})}
			oracle.argvAnswer = &ssh.HostConfig{HostName: "target", User: "dev", Port: 22}
			if tc.jump != "none" {
				oracle.argvAnswer.ProxyJump = tc.jump
			}
			r := NewResolver(ps, ps, newStubSecretStore(), WithConfigResolver(oracle))
			got, err := r.ResolveConnection(t.Context(), Request{Typed: &TypedPlan{
				Destination: Destination{Host: "target"}, Options: []string{"-J" + tc.jump},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.jump == "unknown-bastion" || tc.jump == "jump-alias" {
				if got.Carrier != CarrierPlain || got.Reason != PlainReasonProxyJump {
					t.Fatalf("unresolved explicit jump: %+v", got)
				}
				return
			}
			if got.Carrier != CarrierOurs || got.ProfileID != "" || got.Config == nil || got.Config.ProfileID != id ||
				got.Config.JumpHost != tc.route || got.Config.KeyFile != "/home/dev/.ssh/profile_key" {
				t.Fatalf("answer = %+v, config = %+v; want jump %q and the matched profile's key", got, got.Config, tc.route)
			}
			if len(oracle.hostsAsked) != tc.queries || oracle.launches != tc.exact {
				t.Fatalf("hop config lookups = %v (%d exact), want %d (%d exact)",
					oracle.hostsAsked, oracle.launches, tc.queries, tc.exact)
			}
		})
	}
}

func TestDefaultOpenSSHSecurityKeyDoesNotForcePlainSSH(t *testing.T) {
	sshBin, lookupErr := exec.LookPath("ssh")
	if lookupErr != nil {
		t.Skip("OpenSSH is unavailable")
	}
	logger := log.NewSlogAdapter(nil)

	// Confirm the local OpenSSH binary actually emits a default *_sk identity
	// file when no IdentityFile directive applies.
	probeHome := t.TempDir()
	t.Setenv("HOME", probeHome)
	probeDir := filepath.Join(probeHome, ".ssh")
	if err := os.Mkdir(probeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probeDir, "id_ed25519_sk"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	probeConfig := filepath.Join(probeDir, "config")
	if err := os.WriteFile(probeConfig, []byte("Host fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaults, err := ssh.NewSSHConfigResolver(logger, probeConfig, sshBin).ResolveConfig(t.Context(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !securityKeyIdentity(defaults.IdentityFiles) {
		t.Skip("this OpenSSH does not list the default security key")
	}

	probeFailure := filepath.Join(probeHome, "ssh-probe-failure")
	t.Setenv("NOCX_TEST_OPENSSH", sshBin)
	//nolint:gosec // The probe must be executable by the test user in its private directory.
	if err := os.WriteFile(probeFailure, []byte(`#!/bin/sh
if [ "$1" = "-o" ] && [ "$2" = "IdentityFile=none" ]; then
  exit 255
fi
exec "$NOCX_TEST_OPENSSH" "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}

	type requestMode int
	const (
		reqSaved requestMode = iota
		reqQuickConnect
		reqAdHoc
		reqTyped
	)

	authPtr := func(m profile.AuthMode) *profile.AuthMode { return &m }

	for _, tc := range []struct {
		name           string
		mode           requestMode
		host           string
		regularKey     bool
		regularKeyDir  bool
		customKey      bool
		customSK       bool
		missingCustom  bool
		profileKeyPath string // "custom" | "custom_sk" | "missing"
		profileAuth    *profile.AuthMode
		typedOptions   []string
		config         string
		probeFails     bool
		wantPlain      PlainReason
	}{
		{
			name:       "saved profile without vault keeps native ssh when id_ed25519 exists alongside id_ed25519_sk",
			mode:       reqSaved,
			regularKey: true,
		},
		{
			name:       "ad-hoc quick connect keeps native ssh when id_ed25519 exists alongside id_ed25519_sk",
			mode:       reqAdHoc,
			regularKey: true,
		},
		{
			name:       "quick connect matching saved profile keeps native ssh when id_ed25519 exists",
			mode:       reqQuickConnect,
			regularKey: true,
		},
		{
			name:       "typed ssh matching saved profile keeps native ssh when id_ed25519 exists",
			mode:       reqTyped,
			regularKey: true,
		},
		{
			name:           "saved profile with custom key path keeps native ssh when only default sk exists",
			mode:           reqSaved,
			customKey:      true,
			profileKeyPath: "custom",
		},
		{
			name:           "quick connect matching profile with custom key path keeps native ssh when only default sk exists",
			mode:           reqQuickConnect,
			customKey:      true,
			profileKeyPath: "custom",
		},
		{
			name:           "saved profile with missing non-sk key path keeps native ssh when only default sk exists",
			mode:           reqSaved,
			missingCustom:  true,
			profileKeyPath: "missing",
		},
		{
			name:        "saved profile with password auth keeps native ssh when only default sk exists",
			mode:        reqSaved,
			profileAuth: authPtr(profile.AuthPassword),
		},
		{
			name:        "quick connect matching profile with password auth keeps native ssh when only default sk exists",
			mode:        reqQuickConnect,
			profileAuth: authPtr(profile.AuthPassword),
		},
		{
			name:        "saved profile with agent auth keeps native ssh when only default sk exists",
			mode:        reqSaved,
			profileAuth: authPtr(profile.AuthAgent),
		},
		{
			name:        "saved profile with keyboard-interactive auth keeps native ssh when only default sk exists",
			mode:        reqSaved,
			profileAuth: authPtr(profile.AuthKeyboardInteractive),
		},
		{
			name:      "explicit regular IdentityFile in ssh config keeps native ssh when only default sk exists",
			mode:      reqSaved,
			customKey: true,
			config:    "  IdentityFile ~/.ssh/custom_ed25519\n",
		},
		{
			name:       "explicit sk IdentityFile under another host does not affect this host",
			mode:       reqSaved,
			regularKey: true,
			config:     "Host other\n  IdentityFile ~/.ssh/id_ed25519_sk\n",
		},
		{
			name:       "forward directive still forces plain ssh with typed-option instead of sk-identity-file",
			mode:       reqSaved,
			regularKey: true,
			config:     "  ForwardX11 yes\n",
			wantPlain:  PlainReasonTypedOption,
		},
		{
			name:      "only default sk key on disk with no profile auth still falls back to plain ssh",
			mode:      reqSaved,
			wantPlain: PlainReasonSecurityKey,
		},
		{
			name:        "only default sk key on disk with publicKey auth and no keyPath still falls back to plain ssh",
			mode:        reqSaved,
			profileAuth: authPtr(profile.AuthPublicKey),
			wantPlain:   PlainReasonSecurityKey,
		},
		{
			name:      "ad-hoc quick connect with only default sk key on disk still falls back to plain ssh",
			mode:      reqAdHoc,
			wantPlain: PlainReasonSecurityKey,
		},
		{
			name:          "directory at id_ed25519 does not count as a regular key",
			mode:          reqSaved,
			regularKeyDir: true,
			wantPlain:     PlainReasonSecurityKey,
		},
		{
			name:       "explicit sk IdentityFile in host config still forces plain ssh even with id_ed25519 on disk",
			mode:       reqSaved,
			regularKey: true,
			config:     "  IdentityFile ~/.ssh/id_ed25519_sk\n",
			wantPlain:  PlainReasonSecurityKey,
		},
		{
			name:        "explicit sk IdentityFile in host config still forces plain ssh even with agent auth",
			mode:        reqSaved,
			profileAuth: authPtr(profile.AuthAgent),
			config:      "  IdentityFile ~/.ssh/id_ed25519_sk\n",
			wantPlain:   PlainReasonSecurityKey,
		},
		{
			name:           "saved profile with sk key path still forces plain ssh even with id_ed25519 on disk",
			mode:           reqSaved,
			regularKey:     true,
			customSK:       true,
			profileKeyPath: "custom_sk",
			wantPlain:      PlainReasonSecurityKey,
		},
		{
			name:         "typed ssh with explicit sk -i still forces plain ssh even with id_ed25519 on disk",
			mode:         reqTyped,
			regularKey:   true,
			customSK:     true,
			typedOptions: []string{"-i{{custom_sk}}"},
			wantPlain:    PlainReasonSecurityKey,
		},
		{
			name:       "probe failure falls back safely to plain ssh",
			mode:       reqSaved,
			regularKey: true,
			probeFails: true,
			wantPlain:  PlainReasonSecurityKey,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			sshDir := filepath.Join(home, ".ssh")
			if err := os.Mkdir(sshDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519_sk"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.regularKey {
				if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.regularKeyDir {
				if err := os.Mkdir(filepath.Join(sshDir, "id_ed25519"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			customPath := filepath.Join(sshDir, "custom_ed25519")
			if tc.customKey {
				if err := os.WriteFile(customPath, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			customSKPath := filepath.Join(sshDir, "custom_ed25519_sk")
			if tc.customSK {
				if err := os.WriteFile(customSKPath, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			configPath := filepath.Join(sshDir, "config")
			configBody := "Host fixture\n  HostName fixture.example\n" + tc.config
			if err := os.WriteFile(configPath, []byte(configBody), 0o600); err != nil {
				t.Fatal(err)
			}

			host := tc.host
			if host == "" {
				host = "fixture"
			}
			ps := newStubProfileStore()
			var profID string
			if tc.mode != reqAdHoc {
				opts := profile.StoredSSHProfileOptions{
					Host: host,
					Auth: tc.profileAuth,
				}
				switch tc.profileKeyPath {
				case "custom":
					opts.KeyPath = str(customPath)
				case "custom_sk":
					opts.KeyPath = str(customSKPath)
				case "missing":
					opts.KeyPath = str(filepath.Join(sshDir, "missing_ed25519"))
				}
				profID = savedProfile(t, ps, profile.SSHProfile{
					Base:    profile.Base{ID: "saved", Name: "Saved"},
					Options: opts,
				})
			}

			binary := sshBin
			if tc.mode == reqTyped {
				// Typed ResolveArgv invokes ssh without -F, which would read
				// the host's /etc/ssh/ssh_config and pw_dir/.ssh/config. Pin
				// -F to the test's isolated config so OpenSSH defaults stay
				// hermetic across environments.
				isolatedSSH := filepath.Join(home, "ssh-isolated")
				t.Setenv("NOCX_TEST_SSH_CONFIG", configPath)
				//nolint:gosec // The wrapper is executable only by the test user.
				if writeErr := os.WriteFile(isolatedSSH, []byte(`#!/bin/sh
exec "$NOCX_TEST_OPENSSH" -F "$NOCX_TEST_SSH_CONFIG" "$@"
`), 0o700); writeErr != nil {
					t.Fatal(writeErr)
				}
				binary = isolatedSSH
			}
			if tc.probeFails {
				binary = probeFailure
			}
			r := NewResolver(ps, ps, newStubSecretStore(),
				WithConfigResolver(ssh.NewSSHConfigResolver(logger, configPath, binary)))

			var req Request
			switch tc.mode {
			case reqSaved:
				req = Request{ProfileID: profID}
			case reqQuickConnect, reqAdHoc:
				req = Request{Destination: &Destination{Host: host}}
			case reqTyped:
				opts := make([]string, len(tc.typedOptions))
				for i, opt := range tc.typedOptions {
					opts[i] = strings.ReplaceAll(opt, "{{custom_sk}}", customSKPath)
				}
				req = Request{Typed: &TypedPlan{
					Destination: Destination{Host: host},
					Options:     opts,
				}}
			}

			answer, err := r.ResolveConnection(t.Context(), req)
			if err != nil {
				t.Fatalf("ResolveConnection: %v", err)
			}
			if tc.wantPlain != "" {
				if answer.Carrier != CarrierPlain || answer.Reason != tc.wantPlain || answer.Config != nil {
					t.Fatalf("ResolveConnection = %+v; want Plain SSH reason %q", answer, tc.wantPlain)
				}
				return
			}
			if answer.Carrier != CarrierOurs || answer.Reason != "" || answer.Plain != nil || answer.Config == nil {
				t.Fatalf("ResolveConnection = %+v; want native SSH (CarrierOurs)", answer)
			}
		})
	}
}
