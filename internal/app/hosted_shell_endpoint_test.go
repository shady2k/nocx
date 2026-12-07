package app

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

// A saved sudo password is bound to the address the helper actually dialed,
// never to the name the shell was opened by. A profile alias and the server it
// resolves to are different facts: the alias can be repointed tomorrow, and a
// row saved for it would then be offered to another machine
// (ADR-z4dej96g, review ALX-3136 blocker 1).
func TestAHostedShellRecordsTheEndpointItsLaneDialed(t *testing.T) {
	dialed := ssh.DialTarget{DialEndpoint: ssh.DialEndpoint{Host: "10.1.2.3", Port: 2222}}
	provider := &fakeLaneProvider{
		owner: t.Name(), peer: realHelperPeerWithSpawner(t), target: dialed,
	}
	// fakeProbeConn.HostKeyFingerprint is the fixed "SHA256:fake".
	store := seedGrantedDocument(t, t.TempDir(), "SHA256:fake")
	reg := newHostedShellRegistry(provider, stubArtifacts(t), store, discardLogger(t))
	endStandOnCleanup(t, provider, reg)
	reg.registry = session.New(log.NewSlogAdapter(discardLogger(t)), &reachPTYFactory{stub: pty.NewStub(log.NewSlogAdapter(discardLogger(t)))})
	binding := serveFarShellFixture(t, reg, provider, proto.SSHDestination{Host: "workbox", Port: 22, User: "test"})
	ctx := context.WithValue(t.Context(), sshPaneBindingKey{}, binding)

	opened, hold, selected, err := reg.openHoldingLease(ctx, remoteConfigFor(), "claim-1")
	defer hold.release()
	if err != nil || !selected || opened.Session == nil {
		t.Fatalf("open host: selected=%v session=%v err=%v", selected, opened.Session, err)
	}
	carrier, ok := reg.hostFor(opened.Session.ID())
	if !ok {
		t.Fatal("the opened shell registered no carrier")
	}
	host := carrier.f.host
	endpoint := carrier.endpoint.Load()
	if endpoint == nil {
		t.Fatal("the opened lane recorded no endpoint")
	}
	endpointHost, endpointPort := endpoint.Host, endpoint.Port
	if host == "" {
		t.Fatal("the binding lost the name it was opened by")
	}
	if endpointHost != dialed.Host || endpointPort != dialed.Port {
		t.Fatalf("endpoint = %s:%d, want the dialed %s:%d — a saved sudo password is matched to the address, not the alias",
			endpointHost, endpointPort, dialed.Host, dialed.Port)
	}
	if endpointHost == host {
		t.Fatal("the endpoint is the alias the shell was opened by; the lane's destination never reached the binding")
	}
}
