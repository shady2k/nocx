package ssh

// THE ROUTE IS EVERY STEP, NOT JUST THE DESTINATION (ALX-3630 review).
//
// The probe an open runs first dials every hop of a route, and it has nobody to
// ask. A refusal it collects from a step that CAN ask is therefore not the
// pane's answer: the pane's own dial is allowed to raise the question. These
// tests pin the walk that answer is read from, in both shapes a jump route
// arrives in, and they are the reason the open path cannot ask that question
// of the destination alone.
//
// AND THE NUMBER A PERSON READS IS THE DIAL'S (second review round): the route
// is built from the destination outward while the dial connects its far end
// first, so a hop's position has to be the dial's, not the slice's.

import "testing"

func TestTheRouteCarriesEveryHopAndNumbersItInDialOrder(t *testing.T) {
	cfg := &ConnectConfig{
		User:     "dev",
		JumpHost: "bastion-one",
		JumpConfig: &ConnectConfig{
			User:     "jumper",
			Port:     2201,
			AuthMode: "password",
			SecretID: "sec:jump:password",
			JumpHost: "bastion-two",
			JumpConfig: &ConnectConfig{
				User:        "inner",
				Port:        2202,
				AuthMode:    "publicKey",
				KeySecretID: "sec:jump:key",
			},
		},
	}

	steps := cfg.JumpRouteSteps()
	if len(steps) != 2 {
		t.Fatalf("the route has %d hop(s), want 2 — the walk is the chain resolveRoute dials", len(steps))
	}
	// THE WALK READS THE CHAIN FROM THE DESTINATION OUTWARD AND THAT IS THE DIAL
	// ORDER — measured, not assumed: dialRouteOnce and acquireHop recurse into
	// the prefix before dialing the endpoint they were asked for, so the
	// destination's own JumpHost is the handshake this machine makes first (a
	// two-bastion fixture confirmed it: the index-0 hop refused first and its key
	// was checked before any other).
	if steps[0].Host != "bastion-one" || steps[0].Jump != 1 || steps[0].User != "jumper" || steps[0].Port != 2201 {
		t.Errorf("first walked hop = %+v, want bastion-one as jumper:2201 at DIAL position 1 (the destination's own jump, connected first)", steps[0])
	}
	if steps[1].Host != "bastion-two" || steps[1].Jump != 2 || steps[1].User != "inner" {
		t.Errorf("second walked hop = %+v, want bastion-two as inner at DIAL position 2 (reached through the first)", steps[1])
	}
	if !steps[0].Credential.UsesVaultSecret() {
		t.Errorf("the first hop's stored password did not reach its RouteStep: %+v", steps[0].Credential)
	}

	step, ok := cfg.JumpStep(1)
	if !ok || step.Host != "bastion-one" {
		t.Fatalf("JumpStep(1) = %+v, %v; want the hop connected first (bastion-one)", step, ok)
	}
	step, ok = cfg.JumpStep(2)
	if !ok || step.Host != "bastion-two" {
		t.Fatalf("JumpStep(2) = %+v, %v; want the hop reached through it (bastion-two)", step, ok)
	}
	if _, ok := cfg.JumpStep(3); ok {
		t.Fatal("JumpStep named a hop the route does not have")
	}
	if direct := (&ConnectConfig{User: "dev"}).JumpRouteSteps(); len(direct) != 0 {
		t.Fatalf("a direct connection reported %d hop(s), want none", len(direct))
	}
}

func TestARouteNeedsSomebodyWhenAnyStepDoesAndAStoredRouteDoesNot(t *testing.T) {
	// THE DEFECT THIS EXISTS FOR: a destination whose own credential is fully
	// stored, behind a hop that ends by asking. Asking the destination alone
	// answered "nobody is needed" and the probe's refusal ended the open.
	askingHop := &ConnectConfig{
		User:        "dev",
		AuthMode:    "publicKey",
		KeySecretID: "sec:key:destination",
		JumpHost:    "bastion",
		JumpConfig: &ConnectConfig{
			User: "jumper",
			// Password mode with nothing stored is the prompt rung, which a
			// probe can never answer.
			AuthMode: "password",
		},
	}
	if askingHop.DialCredential().NeedsPerson() {
		t.Fatal("the fixture's destination was meant to need nobody of its own")
	}
	if !askingHop.NeedsPersonOnTheRoute() {
		t.Fatal("a route whose bastion ends by asking reported that it needs nobody: the pane's own dial could have asked, and its question must not be answered by a probe")
	}

	storingHop := &ConnectConfig{
		User:        "dev",
		AuthMode:    "publicKey",
		KeySecretID: "sec:key:destination",
		JumpHost:    "bastion",
		JumpConfig: &ConnectConfig{
			User: "jumper", AuthMode: "password", SecretID: "sec:jump:password",
		},
	}
	if storingHop.NeedsPersonOnTheRoute() {
		t.Fatal("a route whose every step holds its credential reported that somebody has to answer it: a definitive refusal there IS the answer (nocx-1ebrs.18)")
	}

	// The same question on the flat shape a single-hop profile and a jump
	// CONFIG both arrive in: jumpConnectConfig reads them one way, so the walk
	// cannot disagree with the dial about which credential the hop uses.
	storedFlat := &ConnectConfig{
		User: "dev", AuthMode: "publicKey", KeySecretID: "sec:key:destination",
		JumpHost: "bastion", JumpUser: "jumper", JumpAuthMode: "password",
		JumpSecretID: "sec:jump:password",
	}
	if storedFlat.NeedsPersonOnTheRoute() {
		t.Fatal("a flat one-hop route with a stored password reported that somebody has to answer it")
	}
	askingFlat := &ConnectConfig{
		User: "dev", AuthMode: "publicKey", KeySecretID: "sec:key:destination",
		JumpHost: "bastion", JumpUser: "jumper", JumpAuthMode: "password",
	}
	if !askingFlat.NeedsPersonOnTheRoute() {
		t.Fatal("a flat one-hop route whose hop names no credential reported that it needs nobody: that hop's ladder ends by asking")
	}
}

func TestANilConfigNeedsSomebodyRatherThanNobody(t *testing.T) {
	// A config nobody built is not a route whose every step holds a
	// credential: the safe answer is the one that lets the dial speak.
	var cfg *ConnectConfig
	if !cfg.NeedsPersonOnTheRoute() {
		t.Fatal("a nil config reported that nobody has to answer it")
	}
}
