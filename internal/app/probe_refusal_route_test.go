package app

// A PROBE'S REFUSAL ENDS THE OPEN ONLY WHEN NO STEP OF THE ROUTE COULD ASK
// (ALX-3630 review).
//
// The selection probe has nobody to ask, and a credential the far side refused
// is the answer rather than a reason to dial again (nocx-1ebrs.18). But the
// probe dials the WHOLE route, so a refusal collected from a hop that could
// have asked is the probe's limitation, not the connection's answer: the
// pane's own dial may raise that question. Asking the destination's own arm
// answered the wrong question — a destination holding its key behind a bastion
// that ends by asking passed as "nobody is needed", and the open ended on the
// probe's refusal with the person's prompt never raised.

import (
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/ssh"
)

func TestAProbeRefusalEndsTheOpenOnlyWhenNoStepOfTheRouteCouldAsk(t *testing.T) {
	refused := &ssh.ErrAuthRejected{Host: "web.example", Reason: "the server rejected the sign-in"}
	notARefusal := errors.New("ssh: handshake failed: connection reset")

	destinationHoldsIt := &ssh.ConnectConfig{
		User: "dev", AuthMode: "publicKey", KeySecretID: "sec:key:destination",
	}
	askingBastion := &ssh.ConnectConfig{
		User:        "dev",
		AuthMode:    "publicKey",
		KeySecretID: "sec:key:destination",
		JumpHost:    "bastion",
		JumpConfig: &ssh.ConnectConfig{
			User: "jumper",
			// A bastion whose ladder ends in the person: the pane's own dial
			// can ask for its password, and a probe cannot.
			AuthMode: "password",
		},
	}

	if !probeRefusalIsTheAnswer(destinationHoldsIt, refused) {
		t.Fatal("a definitive refusal of a destination that holds its credential was not taken as the answer: one click would cost the far host a second handshake (nocx-1ebrs.18)")
	}
	if probeRefusalIsTheAnswer(askingBastion, refused) {
		t.Fatal("a definitive refusal was taken as the answer although the route's bastion ends by asking: the pane's own dial could have asked, and the person's prompt was never raised")
	}
	if probeRefusalIsTheAnswer(destinationHoldsIt, notARefusal) {
		t.Fatal("a failure that is not a refusal ended the open: a host that did not answer may still be reached")
	}
}
