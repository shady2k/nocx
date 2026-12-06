package ssh_test

// The connection identity a forwarding record carries (nocx-oalo1.21) must be
// the identity the far side keys that connection by, and it must be derived
// from the connection and nothing else. These are the two properties the Ports
// panel depends on: a read is answered for one LIVE connection, so two tabs of
// one profile after an address change are two identities — and the identity a
// coordinator computes from its resolved target is the one the helper computes
// from the destination on the wire.

import (
	"testing"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
)

// passwordDestination is a destination whose credential is a coordinator
// reference, the ordinary case: one principal, no key queue.
func passwordDestination(host string, port int) proto.SSHDestination {
	return proto.SSHDestination{
		Host: host,
		Port: port,
		User: "alice",
		Identity: proto.SSHIdentity{
			Auth:       proto.SSHAuthPassword,
			Credential: &proto.SSHCredential{Ref: "vault:cred-1"},
		},
	}
}

func TestConnectionKeyChangesWhenTheConnectionDoes(t *testing.T) {
	base := ssh.ConnectionKey(passwordDestination("a.example", 22)).ID()
	if got := ssh.ConnectionKey(passwordDestination("a.example", 22)).ID(); got != base {
		t.Fatalf("the same destination answered two identities: %s and %s", base, got)
	}

	for name, other := range map[string]proto.SSHDestination{
		// The review's case: one profile, its address edited, a second tab.
		"host": passwordDestination("b.example", 22),
		"port": passwordDestination("a.example", 2222),
	} {
		if got := ssh.ConnectionKey(other).ID(); got == base {
			t.Fatalf("%s differs but the identity did not: %s", name, got)
		}
	}

	withRoute := passwordDestination("a.example", 22)
	withRoute.Jumps = []proto.SSHHop{{
		Host: "bastion.example", Port: 22, User: "alice", Identity: withRoute.Identity,
	}}
	if got := ssh.ConnectionKey(withRoute).ID(); got == base {
		t.Fatalf("a routed connection shares the direct one's identity: %s", got)
	}
}

// A destination carries more than its identity — the address its host key is
// stored under, the saved connection it was resolved from. None of those name
// the connection, and if they did, two tabs of one connection would get two
// identities and neither would recognise the other's forwards.
func TestConnectionKeyIgnoresWhatDoesNotNameTheConnection(t *testing.T) {
	plain := passwordDestination("a.example", 22)
	annotated := plain
	annotated.KnownHostsAddr = "sha256:route-digest"
	annotated.ProfileID = "ssh:p1:1"
	annotated.ConnectionName = "database"

	if ssh.ConnectionKey(plain).ID() != ssh.ConnectionKey(annotated).ID() {
		t.Fatalf("a display/storage annotation changed the connection identity: %s vs %s",
			ssh.ConnectionKey(plain).ID(), ssh.ConnectionKey(annotated).ID())
	}
}

// A target's own key is the same derivation over the destination it converts
// to: the coordinator calls one, the helper the other, and they must agree.
func TestDialTargetConnectionKeyMatchesTheWireDestination(t *testing.T) {
	target := ssh.DialTarget{
		DialEndpoint: ssh.DialEndpoint{
			Host:       "a.example",
			Port:       22,
			User:       "alice",
			Auth:       ssh.DialAuthPassword,
			Credential: ssh.VaultRef(credential.SecretID("cred-1")),
		},
	}
	if got, want := target.ConnectionKey().ID(), ssh.ConnectionKey(ssh.WireDestination(target)).ID(); got != want {
		t.Fatalf("the resolved target and its wire destination name two connections: %s vs %s", got, want)
	}
	// The reviewed defect in one line: two targets that differ only in address
	// are two connections, and a profile id cannot tell them apart.
	other := target
	other.Host = "b.example"
	if target.ConnectionKey().ID() == other.ConnectionKey().ID() {
		t.Fatal("two addresses of one profile share a connection identity")
	}
	if id := target.ConnectionKey().ID(); len(id) != 32 {
		t.Fatalf("connection id %q is not the 32-hex shape the wire declares", id)
	}
}
