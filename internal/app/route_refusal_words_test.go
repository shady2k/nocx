//go:build nocx_local_ssh

package app

// A REFUSED HOP'S CREDENTIAL IS NAMED AS THE HOP'S (ALX-3630 review).
//
// WHAT A USER CAN DO THAT THEY COULD NOT BEFORE: read which machine of their
// route would not take the credential nocx offered — the bastion, named by its
// position in the route — instead of being sent to check the destination's
// profile, which the server never refused.
//
// # The defect this pins
//
// The probe an open runs first dials the whole route (resolveRoute), so the
// credential a far side refuses can belong to a jump hop. The refusal's
// sentence, though, was built from the DESTINATION's own config: a bastion that
// refused its stored password produced "the server rejected the sign-in for
// dev@<destination> — the password stored in the Vault was not accepted", which
// names the wrong machine and the wrong secret. The helper now reports which
// step refused (proto.AuthRejectionStep), the coordinator rebuilds its typed
// error with that step, and the sentence names it.
//
// # What is real here and what is scripted
//
// Real: this machine's helper, the ssh service on it, the coordinator's client
// and resolver, the ssh SERVER that stands as the bastion (pwSSHServer proxies
// direct-tcpip, which is a bastion's whole job), and the open seam itself.
// Scripted, and only: both far sides' answers, and the material the Vault
// holds.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/ssh"
)

// storedRoute puts destination behind bastion, with every credential on the
// route STORED — nobody has to be asked — which is the state in which a probe's
// refusal is the open's answer (nocx-1ebrs.18).
func storedRoute(t *testing.T, bastion *pwSSHServer, destination *ssh.ConnectConfig, secrets credential.Resolver, bastionSecret credential.SecretID) {
	t.Helper()
	destination.JumpHost = "127.0.0.1"
	destination.JumpUser = "jumper"
	destination.JumpAuthMode = "password"
	// The route's authorization travels on the DESTINATION's flat fields,
	// which is where resolveRoute reads it for every hop
	// (JumpAuthorizedEndpoint), exactly as the connection resolver writes it.
	destination.JumpAuthorizedEndpoint = bastion.addr
	destination.JumpConfig = &ssh.ConnectConfig{
		User:               "jumper",
		Port:               bastion.port(t),
		AuthMode:           "password",
		ConnectionName:     "The bastion",
		Secrets:            secrets,
		SecretID:           bastionSecret,
		AuthorizedEndpoint: bastion.addr,
	}
}

func TestARefusedBastionPasswordNamesTheHopNotTheDestination(t *testing.T) {
	bastion := startPasswordSSHServer(t)
	target := startPasswordSSHServer(t)
	// The destination's own password is the one the destination takes; the
	// bastion's is not the one the bastion takes.
	secrets := &fakeSecrets{material: map[credential.SecretID][]byte{
		filesFixtureSecret:  []byte(openPasswordFixturePassword),
		"sec:bastion:wrong": []byte("not-the-bastions-password"),
	}}
	stand := startFilesStand(t, target, secrets, bastion)
	seam := openSeamOver(t, stand)

	cfg := paneConfig(target, secrets, "pane-refused-hop")
	storedRoute(t, bastion, cfg.Remote, secrets, "sec:bastion:wrong")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, selected, err := seam.hosted.OpenHosted(ctx, cfg, "claim-refused-hop")
	if !selected {
		t.Fatal("the open path declined a remote destination: this machine's helper owns every ssh pane")
	}
	if err == nil {
		t.Fatal("a pane opened through a bastion that refused its password")
	}
	if !definitiveAuthRejection(err) {
		t.Fatalf("the open failed with %v, and nothing in it says the server refused a credential", err)
	}

	// THE SENTENCE NAMES THE MACHINE TO GO AND LOOK AT. The bastion's own
	// account and position are what a person needs; the destination's are what
	// sent them to the wrong profile before.
	want := []string{
		"the server rejected the sign-in for jumper@",
		", the first jump host of this route",
		"the password stored in the Vault was not accepted",
		"Open with plain ssh",
	}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("the refusal does not say %q: %v", part, err)
		}
	}
	if wrong := "sign-in for " + filesFixtureUser + "@"; strings.Contains(err.Error(), wrong) {
		t.Fatalf("the refusal names the destination's account (%q) although the bastion is what refused: %v", wrong, err)
	}
	t.Logf("MEASURED the refusal a person reads: %v", err)
}

// The paired case: a route whose every step holds its credential still costs
// the far side ONE handshake when the DESTINATION refuses, and the sentence
// still names the destination. Naming the refused step must never turn a
// definitive refusal back into a second dial.
func TestADestinationRefusalOnARouteStillCostsOneHandshake(t *testing.T) {
	bastion := startPasswordSSHServer(t)
	target := startPasswordSSHServer(t)
	// The bastion takes what the Vault holds for it; the destination does not
	// take what the Vault holds for IT.
	secrets := &fakeSecrets{material: map[credential.SecretID][]byte{
		filesFixtureSecret:     []byte("not-the-destinations-password"),
		"sec:bastion:password": []byte(openPasswordFixturePassword),
	}}
	stand := startFilesStand(t, target, secrets, bastion)
	seam := openSeamOver(t, stand)

	cfg := paneConfig(target, secrets, "pane-destination-refused")
	storedRoute(t, bastion, cfg.Remote, secrets, "sec:bastion:password")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A ROUTED DESTINATION IS ITS OWN STORAGE IDENTITY, so its key is recorded
	// once exactly as the accept act records it — the identity and the key come
	// from the refusal's own evidence, never from the address.
	_, _, err := seam.hosted.OpenHosted(ctx, cfg, "claim-route-first-contact")
	var unknown *ssh.ErrUnknownHostKey
	if !errors.As(err, &unknown) {
		t.Fatalf("the first open of a routed destination = %v, want *ssh.ErrUnknownHostKey", err)
	}
	appendHostKey(t, stand.khPath, unknown.KnownHostsAddr, mustParseKey(t, unknown.Key))

	before := bastion.connCount()
	_, _, err = seam.hosted.OpenHosted(ctx, cfg, "claim-destination-refused")
	if err == nil {
		t.Fatal("a pane opened with a destination password the far host refused")
	}
	if !definitiveAuthRejection(err) {
		t.Fatalf("the open failed with %v, and nothing in it says the server refused a credential", err)
	}
	// The bastion authenticated the probe once for THIS open, and the
	// destination's refusal ended it: the bastion was not asked again.
	if got := bastion.connCount() - before; got != 1 {
		t.Fatalf("the bastion authenticated %d connection(s) for one refused open, want exactly 1 — a definitive refusal must not be dialed again (nocx-1ebrs.18)", got)
	}
	if !strings.Contains(err.Error(), "sign-in for "+filesFixtureUser+"@") {
		t.Fatalf("the refusal does not name the destination's account: %v", err)
	}
	if strings.Contains(err.Error(), "jump host of this route") {
		t.Fatalf("the refusal blames the bastion although the destination refused: %v", err)
	}
}

// A BASTION THAT ENDS BY ASKING STILL OPENS THE PANE (ALX-3630 review).
//
// The route's answer to "can this open continue without a person" is no, so no
// probe refusal on the way may end it: the pane's own dial is where the bastion's
// password is asked for, and the person's answer is what completes the route.
// The count is the ASKER's — "did anybody ask" is not a fact the probe could
// report about itself, and a run that opens the pane without asking would mean
// the question was answered by something other than the person.
func TestABastionThatEndsByAskingStillOpensThePane(t *testing.T) {
	bastion := startPasswordSSHServer(t)
	target := startPasswordSSHServer(t)
	secrets := &fakeSecrets{material: map[credential.SecretID][]byte{
		filesFixtureSecret: []byte(openPasswordFixturePassword),
	}}
	stand := startFilesStand(t, target, secrets, bastion)
	seam := openSeamOver(t, stand)
	asker := newDirectHostAsker(openPasswordFixturePassword)
	stand.prompts.set(asker)

	cfg := paneConfig(target, secrets, "pane-asking-hop")
	cfg.Remote.JumpHost = "127.0.0.1"
	cfg.Remote.JumpUser = "jumper"
	cfg.Remote.JumpAuthMode = "password"
	cfg.Remote.JumpAuthorizedEndpoint = bastion.addr
	cfg.Remote.JumpConfig = &ssh.ConnectConfig{
		User:               "jumper",
		Port:               bastion.port(t),
		AuthMode:           "password",
		ConnectionName:     "The bastion",
		AuthorizedEndpoint: bastion.addr,
		// NOTHING STORED AND SOMEBODY TO ASK: the prompt rung, which a probe
		// can never answer and the pane's own dial can.
		PasswordRequester: asker,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A routed destination's key is its own storage identity: accept it once,
	// as the accept act does.
	_, _, err := seam.hosted.OpenHosted(ctx, cfg, "claim-asking-hop-first-contact")
	var unknown *ssh.ErrUnknownHostKey
	if !errors.As(err, &unknown) {
		t.Fatalf("the first open of a routed destination = %v, want *ssh.ErrUnknownHostKey", err)
	}
	appendHostKey(t, stand.khPath, unknown.KnownHostsAddr, mustParseKey(t, unknown.Key))

	openPanes(t, ctx, seam, cfg, "claim-asking-hop")
	if got := asker.count(); got == 0 {
		t.Fatal("the pane opened without ever asking for the bastion's password: the route's need for a person was answered by something other than the person")
	}
	asker.awaitAsk(t, 1)
	if got := bastion.connCount(); got == 0 {
		t.Fatal("the bastion was never dialed")
	}
}
