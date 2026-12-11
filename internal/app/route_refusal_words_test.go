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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/session"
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

// acceptRouteHostKeys accepts the host keys a route reports as unknown, one
// retry each, exactly as the accept act does: a hop reached through another is
// stored under its own route identity, and a two-hop chain has one per hop.
// It returns when an attempt ends at something other than an unknown key, which
// is the state the test's own open starts from.
func acceptRouteHostKeys(t *testing.T, seam openSeam, stand *filesStand, cfg session.Config, claim string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for i := 0; i < 6; i++ {
		_, _, err := seam.hosted.OpenHosted(ctx, cfg, fmt.Sprintf("%s-%d", claim, i))
		var unknown *ssh.ErrUnknownHostKey
		if errors.As(err, &unknown) {
			appendHostKey(t, stand.khPath, unknown.KnownHostsAddr, mustParseKey(t, unknown.Key))
			continue
		}
		return
	}
	t.Fatal("accepting a route's host keys: still unknown after six attempts")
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

// twoHopRoute puts destination behind `first` behind `second`, in the shape the
// connection resolver writes: the destination's flat fields name the hop
// adjacent to it (dialed first), and that hop's own fields name the one reached
// through it. The dial connects `first` before `second` — dialRouteOnce and
// acquireHop recurse into the prefix before dialing the endpoint they were
// asked for — so `first` is the hop that answers first.
func twoHopRoute(t *testing.T, second, first *pwSSHServer, destination *ssh.ConnectConfig, secrets credential.Resolver, firstSecret, secondSecret credential.SecretID) {
	t.Helper()
	destination.JumpHost = "127.0.0.1"
	destination.JumpUser = "inner"
	destination.JumpAuthMode = "password"
	destination.JumpAuthorizedEndpoint = first.addr
	destination.JumpConfig = &ssh.ConnectConfig{
		User: "inner", Port: first.port(t), AuthMode: "password",
		ConnectionName: "The first bastion",
		Secrets:        secrets, SecretID: firstSecret,
		JumpHost: "127.0.0.1", JumpUser: "outer", JumpAuthMode: "password",
		JumpAuthorizedEndpoint: second.addr,
		JumpConfig: &ssh.ConnectConfig{
			User: "outer", Port: second.port(t), AuthMode: "password",
			ConnectionName:     "The second bastion",
			Secrets:            secrets,
			SecretID:           secondSecret,
			AuthorizedEndpoint: second.addr,
		},
	}
}

// WHICH STEP IS "FIRST" IS THE DIAL'S ANSWER, AND IT WAS MEASURED (second
// review round).
//
// The review read `acquireHop`'s `route[len(route)-1]` as "the last element is
// connected first". It is not: both dial loops recurse into `route[:len-1]`
// before dialing the endpoint they were asked for, so the destination's own
// JumpHost — route index 0 — is the handshake this machine makes first, and the
// far end is reached through it. This test holds the code to the order it
// actually dials: the FIRST hop is the one that answers first, and a person
// reads "the first jump host" for it.
func TestTheHopThatConnectsFirstIsTheFirstJumpHost(t *testing.T) {
	first := startPasswordSSHServer(t)
	second := startPasswordSSHServer(t)
	target := startPasswordSSHServer(t)
	secrets := &fakeSecrets{material: map[credential.SecretID][]byte{
		filesFixtureSecret: []byte(openPasswordFixturePassword),
		// The FIRST hop (the destination's own JumpHost) is the one that
		// refuses; the hop behind it would have been fine.
		"sec:first:wrong": []byte("not-the-first-hops-password"),
		"sec:second:ok":   []byte(openPasswordFixturePassword),
	}}
	stand := startFilesStand(t, target, secrets, first, second)
	seam := openSeamOver(t, stand)

	cfg := paneConfig(target, secrets, "pane-first-refused")
	twoHopRoute(t, second, first, cfg.Remote, secrets, "sec:first:wrong", "sec:second:ok")
	acceptRouteHostKeys(t, seam, stand, cfg, "claim-first-refused")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, selected, err := seam.hosted.OpenHosted(ctx, cfg, "claim-first-refused-open")
	if !selected {
		t.Fatal("the open path declined a remote destination: this machine's helper owns every ssh pane")
	}
	if err == nil {
		t.Fatal("a pane opened through a bastion that refused its password")
	}
	if !definitiveAuthRejection(err) {
		t.Fatalf("the open failed with %v, and nothing in it says the server refused a credential", err)
	}
	want := []string{
		"sign-in for inner@",
		", the first jump host of this route",
		"the password stored in the Vault was not accepted",
	}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("the refusal does not say %q: %v", part, err)
		}
	}
	if wrong := "sign-in for outer@"; strings.Contains(err.Error(), wrong) {
		t.Fatalf("the refusal names the hop behind the one that refused: %v", err)
	}
	// THE HOP BEHIND IT WAS NEVER TOUCHED, which is what makes "the first jump
	// host" a statement about the dial rather than about the sentence: the
	// refusal happened one step before the second hop was reached at all.
	if got := second.acceptCount(); got != 0 {
		t.Fatalf("the hop behind the first answered %d handshake(s), want none: the first refused before it was reached", got)
	}
	t.Logf("MEASURED the two-bastion refusal a person reads: %v", err)
}

// A SECOND HOP THAT LOOKS LIKE THE FIRST IS STILL THE SECOND (second review
// round, and the defect worth a regression test).
//
// The first round recovered the refused step by matching the refused address
// against the route, and the port never took part: two hops on one host and one
// account were indistinguishable, so the SECOND hop's refusal was reported as
// "the first jump host". Here the two hops differ ONLY in port, and the hop
// dialed second refuses.
func TestASecondHopSharingTheFirstsAddressAndAccountIsStillTheSecond(t *testing.T) {
	first := startPasswordSSHServer(t)
	second := startPasswordSSHServer(t)
	target := startPasswordSSHServer(t)
	secrets := &fakeSecrets{material: map[credential.SecretID][]byte{
		filesFixtureSecret: []byte(openPasswordFixturePassword),
		// Same account on both hops; the FIRST takes its password, the SECOND
		// does not. Only the port and the step tell them apart.
		"sec:first:ok":     []byte(openPasswordFixturePassword),
		"sec:second:wrong": []byte("not-the-second-hops-password"),
	}}
	stand := startFilesStand(t, target, secrets, first, second)
	seam := openSeamOver(t, stand)

	cfg := paneConfig(target, secrets, "pane-second-refused")
	twoHopRoute(t, second, first, cfg.Remote, secrets, "sec:first:ok", "sec:second:wrong")
	// ONE ACCOUNT FOR BOTH HOPS, which is the collision the address match could
	// not resolve.
	cfg.Remote.JumpUser = "jumper"
	cfg.Remote.JumpConfig.User = "jumper"
	cfg.Remote.JumpConfig.JumpConfig.User = "jumper"
	acceptRouteHostKeys(t, seam, stand, cfg, "claim-second-refused")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, _, err := seam.hosted.OpenHosted(ctx, cfg, "claim-second-refused-open")
	if err == nil {
		t.Fatal("a pane opened through a hop that refused its password")
	}
	if !definitiveAuthRejection(err) {
		t.Fatalf("the open failed with %v, and nothing in it says the server refused a credential", err)
	}
	if !strings.Contains(err.Error(), ", the second jump host of this route") {
		t.Fatalf("the refusal does not name the second hop: the step came from an address match rather than from the dial: %v", err)
	}
	if strings.Contains(err.Error(), "the first jump host") {
		t.Fatalf("the refusal blames the first hop although the second refused: %v", err)
	}
	// The first hop authenticated once and was never asked to authenticate a
	// second time (the pool carries its connection); the second never
	// authenticated at all, because its answer was no.
	if got := first.connCount(); got != 1 {
		t.Fatalf("the first hop authenticated %d connection(s), want 1", got)
	}
	if got := second.connCount(); got != 0 {
		t.Fatalf("the second hop authenticated %d connection(s), want none: it refused the credential", got)
	}
}

// THE STEP IS THE ONE THAT REFUSED, NOT THE ONE WHOSE ADDRESS LOOKS LIKE IT
// (second review round).
//
// The first round recovered the step by matching the refused address against
// the route, dropping the port — so a destination and a bastion on one host and
// one account were indistinguishable, and the destination's refusal was reported
// as "the first jump host" with the bastion's name implied. Here the two steps
// differ ONLY in port, and the destination is what refuses.
func TestADestinationSharingTheHopsAddressIsStillTheDestination(t *testing.T) {
	bastion := startPasswordSSHServer(t)
	target := startPasswordSSHServer(t)
	secrets := &fakeSecrets{material: map[credential.SecretID][]byte{
		// The bastion takes its password; the destination does not take its own.
		"sec:bastion:ok":   []byte(openPasswordFixturePassword),
		filesFixtureSecret: []byte("not-the-destinations-password"),
	}}
	stand := startFilesStand(t, target, secrets, bastion)
	seam := openSeamOver(t, stand)

	cfg := paneConfig(target, secrets, "pane-same-address")
	// SAME HOST (both are loopback in this stand), SAME ACCOUNT, different port:
	// only the port tells these two steps apart, and no port travelled in the
	// refusal's identity.
	cfg.Remote.User = filesFixtureUser
	cfg.Remote.JumpHost = "127.0.0.1"
	cfg.Remote.JumpUser = filesFixtureUser
	cfg.Remote.JumpAuthMode = "password"
	cfg.Remote.JumpAuthorizedEndpoint = bastion.addr
	cfg.Remote.JumpConfig = &ssh.ConnectConfig{
		User:               filesFixtureUser,
		Port:               bastion.port(t),
		AuthMode:           "password",
		ConnectionName:     "The bastion",
		Secrets:            secrets,
		SecretID:           "sec:bastion:ok",
		AuthorizedEndpoint: bastion.addr,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A routed destination's key is its own storage identity: accept it once,
	// as the accept act does.
	_, _, err := seam.hosted.OpenHosted(ctx, cfg, "claim-same-address-first-contact")
	var unknown *ssh.ErrUnknownHostKey
	if !errors.As(err, &unknown) {
		t.Fatalf("the first open of a routed destination = %v, want *ssh.ErrUnknownHostKey", err)
	}
	appendHostKey(t, stand.khPath, unknown.KnownHostsAddr, mustParseKey(t, unknown.Key))

	_, _, err = seam.hosted.OpenHosted(ctx, cfg, "claim-same-address")
	if err == nil {
		t.Fatal("a pane opened with a destination password the far host refused")
	}
	if !definitiveAuthRejection(err) {
		t.Fatalf("the open failed with %v, and nothing in it says the server refused a credential", err)
	}
	if !strings.Contains(err.Error(), "sign-in for "+filesFixtureUser+"@") {
		t.Fatalf("the refusal does not name the destination's account: %v", err)
	}
	if strings.Contains(err.Error(), "jump host of this route") {
		t.Fatalf("the refusal blames a hop although the destination refused: the step came from an address match rather than from the dial: %v", err)
	}
	t.Logf("MEASURED the same-address refusal a person reads: %v", err)
}
