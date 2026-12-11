//go:build nocx_local_ssh

package sshsvc

// A REFUSED LEASE NAMES THE STEP OF THE ROUTE (ALX-3630 review, both rounds).
//
// The coordinator builds the sentence a person reads, and it must name the
// machine that refused: a bastion's "no" reported as the destination's sends
// somebody to check a profile the server never saw.
//
// THE POSITION COMES FROM THE DIAL. The first round recovered the step by
// matching the refused address against the route, and that is wrong wherever
// two steps can look alike: it dropped the port, so a destination and a bastion
// on one host with different ports were indistinguishable, and two bastions on
// one host and account could not be told apart either. The handshake now
// reports the position it was dialing, and these tests are about that number
// travelling — not about any comparison of addresses.

import (
	"encoding/json"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
)

func TestARejectedLeaseCarriesThePositionTheDialReported(t *testing.T) {
	for name, test := range map[string]struct {
		failed *ssh.ErrAuthFailed
		want   proto.AuthRejectionStep
	}{
		"the hop connected first": {
			failed: &ssh.ErrAuthFailed{User: "outer", Host: "bastion-two", Jump: 1},
			want:   proto.AuthRejectionStep{Jump: 1, Host: "bastion-two", User: "outer"},
		},
		"the hop dialed last": {
			failed: &ssh.ErrAuthFailed{User: "inner", Host: "bastion-one", Jump: 2},
			want:   proto.AuthRejectionStep{Jump: 2, Host: "bastion-one", User: "inner"},
		},
		"the destination": {
			failed: &ssh.ErrAuthFailed{User: "dev", Host: "web.example"},
			want:   proto.AuthRejectionStep{Host: "web.example", User: "dev"},
		},
	} {
		refusal := &proto.Refusal{Code: string(proto.ProbeRejected), Message: "no"}
		nameRefusedStep(refusal, test.failed)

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
	failed := &ssh.ErrAuthFailed{User: "jumper", Host: "bastion", Jump: 1}

	// A host-key refusal carries its own evidence, and a refusal that is not
	// about authentication must not gain a payload it does not describe.
	hostKey := &proto.Refusal{Code: string(proto.ProbeHostKeyUnknown), Message: "unknown key"}
	nameRefusedStep(hostKey, failed)
	if len(hostKey.Details) != 0 {
		t.Fatalf("a host-key refusal gained authentication details: %s", hostKey.Details)
	}

	// A rejection no endpoint named — an unclassifiable failure classified as
	// one — stays a rejection with the helper's sentence and no step.
	unnamed := &proto.Refusal{Code: string(proto.ProbeRejected), Message: "no"}
	nameRefusedStep(unnamed, &ssh.ErrAuthFailed{})
	if len(unnamed.Details) != 0 {
		t.Fatalf("a rejection that named no endpoint gained one: %s", unnamed.Details)
	}
}
