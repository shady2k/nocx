package ssh

// The directives the resolver's refusal table reads (design §5.7). They are
// parsed where every other directive is parsed — out of the oracle's own
// output — and the two spellings of "unset" are the whole difficulty: ssh -G
// omits a directive it has no value for, and older versions print OpenSSH's
// "none" sentinel instead. A caller asking "did the configuration ask for
// this" must get the same answer from both.

import (
	"reflect"
	"testing"
)

func TestParseSSHGOutput_RefusalDirectives(t *testing.T) {
	output := `hostname inner.example.com
user dev
port 22
proxycommand nc %h %p
proxyjump pilot@bastion.example.com:2222
certificatefile /home/dev/.ssh/id_ed25519-cert.pub
pkcs11provider /usr/lib/opensc-pkcs11.so
identityagent /run/user/1000/agent.sock
localforward 8080 [db]:5432
remoteforward 9000 [db]:90
dynamicforward 1080
forwardx11 yes
identityfile ~/.ssh/id_ed25519
`
	cfg, err := parseSSHGOutput(output, "inner")
	if err != nil {
		t.Fatalf("parseSSHGOutput: %v", err)
	}

	if cfg.ProxyCommand != "nc %h %p" {
		t.Errorf("ProxyCommand = %q", cfg.ProxyCommand)
	}
	if cfg.ProxyJump != "pilot@bastion.example.com:2222" {
		t.Errorf("ProxyJump = %q", cfg.ProxyJump)
	}
	if cfg.CertificateFile != "/home/dev/.ssh/id_ed25519-cert.pub" {
		t.Errorf("CertificateFile = %q", cfg.CertificateFile)
	}
	if cfg.PKCS11Provider != "/usr/lib/opensc-pkcs11.so" {
		t.Errorf("PKCS11Provider = %q", cfg.PKCS11Provider)
	}
	if cfg.IdentityAgent != "/run/user/1000/agent.sock" {
		t.Errorf("IdentityAgent = %q", cfg.IdentityAgent)
	}
	if got, want := cfg.LocalForwards, []string{"8080 [db]:5432"}; !reflect.DeepEqual(got, want) {
		t.Errorf("LocalForwards = %v, want %v", got, want)
	}
	if got, want := cfg.RemoteForwards, []string{"9000 [db]:90"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RemoteForwards = %v, want %v", got, want)
	}
	if got, want := cfg.DynamicForwards, []string{"1080"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DynamicForwards = %v, want %v", got, want)
	}
	if !cfg.ForwardX11 {
		t.Error("ForwardX11 = false, want true")
	}
}

// TestParseSSHGOutput_UnsetDirectivesAreEmpty is the other spelling: OpenSSH
// prints "none" for several of these when nothing sets them, and an omitted
// line means the same thing. Neither may read as "the configuration asked for
// something".
func TestParseSSHGOutput_UnsetDirectivesAreEmpty(t *testing.T) {
	output := `hostname plain.example.com
user dev
port 22
proxycommand none
proxyjump none
certificatefile none
pkcs11provider none
identityagent SSH_AUTH_SOCK
forwardx11 no
`
	cfg, err := parseSSHGOutput(output, "plain")
	if err != nil {
		t.Fatalf("parseSSHGOutput: %v", err)
	}
	for name, value := range map[string]string{
		"ProxyCommand":    cfg.ProxyCommand,
		"ProxyJump":       cfg.ProxyJump,
		"CertificateFile": cfg.CertificateFile,
		"PKCS11Provider":  cfg.PKCS11Provider,
		"IdentityAgent":   cfg.IdentityAgent,
	} {
		if value != "" {
			t.Errorf("%s = %q, want empty — ssh's \"none\" and the default agent are not requests", name, value)
		}
	}
	if cfg.ForwardX11 {
		t.Error("ForwardX11 = true, want false for \"no\"")
	}
	if len(cfg.LocalForwards)+len(cfg.RemoteForwards)+len(cfg.DynamicForwards) != 0 {
		t.Error("forwards are not empty for a configuration that names none")
	}
}

// TestParseSSHGOutput_IdentityAgentNoneIsPolicy: "none" is an explicit decision
// not to use an agent, and it is NOT the default's spelling — only the default
// collapses to empty.
func TestParseSSHGOutput_IdentityAgentNoneIsPolicy(t *testing.T) {
	cfg, err := parseSSHGOutput("identityagent none\n", "h")
	if err != nil {
		t.Fatalf("parseSSHGOutput: %v", err)
	}
	if cfg.IdentityAgent != "none" {
		t.Errorf("IdentityAgent = %q, want the explicit \"none\" kept", cfg.IdentityAgent)
	}
}

// TestParseSSHGOutput_OpenSSH10Booleans: ForwardX11 follows the same true/false
// spelling as every other boolean the parser normalizes.
func TestParseSSHGOutput_OpenSSH10Booleans(t *testing.T) {
	cfg, err := parseSSHGOutput("forwardx11 true\n", "h")
	if err != nil {
		t.Fatalf("parseSSHGOutput: %v", err)
	}
	if !cfg.ForwardX11 {
		t.Error("ForwardX11 = false for \"true\"")
	}
}
