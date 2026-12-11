//go:build nocx_local_ssh

package sshsvc

// A REFUSED LEASE NAMES THE STEP OF THE ROUTE (ALX-3630 review).
//
// The coordinator builds the sentence a person reads, and it must name the
// machine that refused: a bastion's "no" reported as the destination's sends
// somebody to check a profile the server never saw. The route is this side of
// the wire — the lease dials every hop and the failed handshake names the
// endpoint — so the step is answered here, as a payload on the refusal the
// coordinator already switches on.

import (
	"encoding/json"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
)

func TestARejectedLeaseNamesTheRouteStepThatRefused(t *testing.T) {
	route := proto.SSHDestination{
		Host: "web.example", Port: 22, User: "dev",
		Jumps: []proto.SSHHop{
			{Host: "bastion-one", Port: 22, User: "jumper"},
			{Host: "bastion-two", Port: 2202, User: "inner"},
		},
	}

	for name, test := range map[string]struct {
		failed *ssh.ErrAuthFailed
		want   proto.AuthRejectionStep
	}{
		"a hop": {
			failed: &ssh.ErrAuthFailed{User: "inner", Host: "bastion-two"},
			want:   proto.AuthRejectionStep{Jump: 2, Host: "bastion-two", User: "inner"},
		},
		"the destination": {
			failed: &ssh.ErrAuthFailed{User: "dev", Host: "web.example"},
			want:   proto.AuthRejectionStep{Host: "web.example", User: "dev"},
		},
	} {
		refusal := &proto.Refusal{Code: string(proto.ProbeRejected), Message: "no"}
		nameRefusedStep(refusal, test.failed, route)

		var got proto.AuthRejectionStep
		if err := json.Unmarshal(refusal.Details, &got); err != nil {
			t.Fatalf("%s: the refusal carries no step: %v", name, err)
		}
		if got != test.want {
			t.Errorf("%s: step = %+v, want %+v", name, got, test.want)
		}
	}
}

func TestOnlyARejectedLeaseGainsAStep(t *testing.T) {
	failed := &ssh.ErrAuthFailed{User: "jumper", Host: "bastion", Err: nil}

	// A host-key refusal carries its own evidence, and a refusal that is not
	// about authentication must not gain a payload it does not describe.
	hostKey := &proto.Refusal{Code: string(proto.ProbeHostKeyUnknown), Message: "unknown key"}
	nameRefusedStep(hostKey, failed, proto.SSHDestination{Host: "web.example"})
	if len(hostKey.Details) != 0 {
		t.Fatalf("a host-key refusal gained authentication details: %s", hostKey.Details)
	}

	// A rejection no endpoint named — an unclassifiable failure classified as
	// one — stays a rejection with the helper's sentence and no step.
	unnamed := &proto.Refusal{Code: string(proto.ProbeRejected), Message: "no"}
	nameRefusedStep(unnamed, &ssh.ErrAuthFailed{}, proto.SSHDestination{Host: "web.example"})
	if len(unnamed.Details) != 0 {
		t.Fatalf("a rejection that named no endpoint gained one: %s", unnamed.Details)
	}
}
