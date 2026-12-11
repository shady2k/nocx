//go:build nocx_local_ssh

package app

// ONE PANE COSTS THE FAR HOST ONE AUTHENTICATION (nocx-k6p18.35).
//
// WHAT A USER CAN DO THAT THEY COULD NOT BEFORE: open a pane on a host whose
// only credential is a password stored in the vault, and cost that host ONE
// login for it, including when the helper installer takes another channel
// to the same host.
//
// # The defect this pins
//
// The open path asks the far host's own helper first, and it begins by PROBING
// that host for its platform (does it have a helper we could install?). A probe
// is a DIAL: it authenticates to ask one question. Its lease was released as
// soon as the selection declined — which for a host that ships no helper is the
// ordinary answer — and that release was the pool's last reference, so the
// connection closed. The pane's own `spawn-ssh` a few milliseconds later dialed
// and authenticated again. The epic's e2e counted the consequence on a real
// host: two logins for one pane plus one Files panel (`cmd/e2e-sshd`,
// /tmp/e61-run5.log).
//
// The fix is an interval rather than a retry: the probe's pooled reference is
// held until the open that follows has taken a reference of its own — the
// pane's shell channel, which lives as long as the session — and released
// immediately after (probeHold, probeHelperPlatformHeld, and the deferred
// release in hostedOpeners.OpenHosted; each names both ends).
//
// # What is real here and what is scripted
//
// Real: this machine's helper (the host protocol over a socketpair, the ssh
// service, the session service and the real ssh spawner), the coordinator's
// client to it, the coordinator's own resolver, the leases beside the pane, and
// the open seam ITSELF — hostedOpeners, the value the composition root hands
// the transport.
//
// Scripted, and only: the far side's answers (pwSSHServer, an in-process sshd)
// and the coordinator's answers to the helper's questions
// (helperReverseHandlers, exactly as app.go builds them).
//
// The count is the SERVER's, and it is the server's because "how many times did
// somebody log in" is not a fact a client can report about itself: the fixture
// counts the connections that finished the auth exchange (pwSSHServer.connCount).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
)

// ── the app-level pieces ──────────────────────────────────────────────────

// openSeam is the open path as the composition root builds it: the helper
// registry (the far host's own helper) behind the dispatch that this machine's
// opener answers for everything else.
//
// It is assembled HERE rather than in the stand because it is this test's
// subject — the two halves are wired differently for every other test in this
// package — while the daemon underneath it is the stand's, shared with the
// Files acceptance so that one process assembles one helper.
type openSeam struct {
	hosted *hostedOpeners
	routes installLeaseRoutes
}

func openSeamOver(t *testing.T, stand *filesStand) openSeam {
	t.Helper()
	consentStore, _ := testConsentStores(t)
	remote := newHostedShellRegistry(stand.routes, refusingArtifactSource{}, consentStore, discardLogger(t))
	remote.registry = stand.registry
	remote.modes = stand.modes
	return openSeam{
		hosted: &hostedOpeners{local: stand.opener, remote: remote},
		routes: stand.routes,
	}
}

// paneDestination asks the far host for the password the vault holds.
//
// The fixture's credentials and destination are shared by the open and probe.
func paneDestination(srv *pwSSHServer, secrets credential.Resolver) *ssh.ConnectConfig {
	return &ssh.ConnectConfig{
		User:               filesFixtureUser,
		AuthMode:           "password",
		ConnectionName:     "One authentication",
		Secrets:            secrets,
		SecretID:           filesFixtureSecret,
		AuthorizedEndpoint: srv.addr,
	}
}

// paneConfig is the session a user's pane open carries: the destination, the
// size, and the workspace pane it belongs to.
func paneConfig(srv *pwSSHServer, secrets credential.Resolver, paneID string) session.Config {
	return session.Config{
		Kind:      session.KindRemote,
		Host:      srv.addr,
		ProfileID: "ssh:one-authentication",
		PaneID:    paneID,
		Cols:      80, Rows: 24,
		Remote: paneDestination(srv, secrets),
	}
}

// liveConns is how many connections the fixture holds that are still open. It
// is the leak's own observable: a pooled reference nobody released keeps the
// transport up, and the far side sees that as a connection that never ends.
func (s *pwSSHServer) liveConns() int {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	return len(s.live)
}

// openPanes opens one pane through the shipped seam and fails the test when the
// seam did not claim the destination — a declined remote open is a product
// regression of its own (this machine's helper hosts every ssh pane), and it
// would make every count below meaningless.
func openPanes(t *testing.T, ctx context.Context, seam openSeam, cfg session.Config, claim string) session.Session {
	t.Helper()
	opened, selected, err := seam.hosted.OpenHosted(ctx, cfg, claim)
	if err != nil {
		t.Fatalf("opening one ssh pane on this machine's helper: %v", err)
	}
	if !selected {
		t.Fatal("the open path declined a remote destination: this machine's helper owns every ssh pane")
	}
	if opened.Session == nil {
		t.Fatal("the open path selected the helper and answered no session")
	}
	t.Cleanup(func() { _ = opened.Session.Close() })
	return opened.Session
}

// ── the acceptance ────────────────────────────────────────────────────────

// TestOnePaneCostsTheFarHostOneAuthentication is the criterion: one pane open
// costs the far host one login, and an install lease shares the pane's connection.
func TestOnePaneCostsTheFarHostOneAuthentication(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello from the far side"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	srv := startPasswordSFTPSSHServer(t, root)
	secrets := &askRecorder{value: openPasswordFixturePassword}
	stand := startFilesStand(t, srv, secrets)
	seam := openSeamOver(t, stand)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 1. THE PANE. The selection probe authenticates here, and the pane's own
	//    `spawn-ssh` must ride that authentication rather than pay for a
	//    second one.
	openPanes(t, ctx, seam, paneConfig(srv, secrets, "pane-one"), "claim-one-pane")
	if got := srv.connCount(); got != 1 {
		t.Fatalf("the far host authenticated %d connection(s) for one pane, want exactly 1 — the platform probe and the pane's own spawn are one open and must ride one pooled connection", got)
	}

	// The install channel shares the pane's authenticated connection (AD-4).
	opts := session.SSHOptionsFromConfig(paneDestination(srv, secrets))
	install, err := seam.routes.HelperInstallConn(ctx, srv.addr, opts...)
	if err != nil {
		t.Fatalf("the helper install lease for the pane's endpoint: %v", err)
	}
	t.Cleanup(func() { _ = install.Close() })
	content, err := install.ReadFile(filepath.Join(root, "hello.txt"))
	if err != nil || string(content) != "hello from the far side" {
		t.Fatalf("ReadFile through the helper install lease: %q, %v", content, err)
	}

	if got := srv.connCount(); got != 1 {
		t.Errorf("the far host authenticated %d connection(s) for one pane and an install lease, want exactly 1", got)
	}
	if seen := srv.subsystemsSeen(); len(seen) != 1 || seen[0] != "sftp" {
		t.Errorf("the fixture was asked for subsystems %v, want exactly [sftp] for the install lease", seen)
	}
}

// A saved connection without a vault secret must retain the editor's raw
// choice even though the non-interactive probe cannot authenticate. The fixture
// accepts shell requests but rejects launch exec, so an accidental auto/script
// open cannot pass merely by authenticating successfully.
func TestOpenPath_SavedConnectionWithoutASecretKeepsRecordedRaw(t *testing.T) {
	srv := startPasswordSSHServer(t)
	stand := startFilesStand(t, srv, nil)
	recordFixtureMode(t, stand, srv, hostmode.Raw)
	seam := openSeamOver(t, stand)

	asker := newDirectHostAsker(openPasswordFixturePassword)
	stand.prompts.set(asker)
	cfg := session.Config{
		Kind:      session.KindRemote,
		Host:      srv.addr,
		ProfileID: "ssh:saved-without-secret",
		PaneID:    "pane-saved-without-secret",
		Cols:      80, Rows: 24,
		Remote: &ssh.ConnectConfig{
			User:               filesFixtureUser,
			AuthMode:           "password",
			ConnectionName:     "Saved without a password",
			AuthorizedEndpoint: srv.addr,
			PasswordRequester:  asker,
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	openPanes(t, ctx, seam, cfg, "claim-saved-without-secret")
	if got := cfg.Remote.IntegrationMode; got != string(hostmode.Raw) {
		t.Fatalf("open mode = %q, want the editor's recorded raw despite the password-only probe", got)
	}
	asker.awaitAsk(t, 1)
	if got := asker.count(); got != 1 {
		t.Fatalf("the person was asked %d time(s), want exactly 1", got)
	}
	if got := asker.asked()[0].Connection; got != cfg.Remote.ConnectionName {
		t.Errorf("password ask names connection %q, want %q", got, cfg.Remote.ConnectionName)
	}
	if attempts := srv.authAttempts(); len(attempts) != 1 || attempts[0] != openPasswordFixturePassword {
		t.Fatalf("server password attempts = %v, want only the interactive answer", attempts)
	}
}

// TestASecondPaneOnADifferentDestinationAuthenticatesSeparately is the paired
// case, and it is what keeps the criterion above from being satisfied by a
// mechanism that shares too much: a pooled connection is keyed by the
// DESTINATION, so a second host must pay for its own login — and the first
// pane's connection must be untouched by the second pane's open.
func TestASecondPaneOnADifferentDestinationAuthenticatesSeparately(t *testing.T) {
	first := startPasswordSFTPSSHServer(t, t.TempDir())
	second := startPasswordSFTPSSHServer(t, t.TempDir())
	secrets := &askRecorder{value: openPasswordFixturePassword}
	// Both destinations are recorded in one known_hosts, which is what a
	// coordinator holding two connections has.
	stand := startFilesStand(t, first, secrets, second)
	seam := openSeamOver(t, stand)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	openPanes(t, ctx, seam, paneConfig(first, secrets, "pane-first"), "claim-first")
	openPanes(t, ctx, seam, paneConfig(second, secrets, "pane-second"), "claim-second")

	if got := first.connCount(); got != 1 {
		t.Errorf("the first destination authenticated %d connection(s), want exactly 1 — its own pane", got)
	}
	if got := second.connCount(); got != 1 {
		t.Errorf("the second destination authenticated %d connection(s), want exactly 1 — a pooled connection is keyed by destination, so a second host cannot ride the first one's", got)
	}
	t.Logf("MEASURED %d + %d authentication(s) for two panes on two destinations",
		first.connCount(), second.connCount())
}

// TestARefusedSpawnReleasesTheProbesLease is the other end of the interval, and
// it is the arm the fix makes dangerous: the probe's reference is now held
// across the open, so an open that FAILS after the probe must give it back. A
// hold nobody releases is a connection that outlives the pane that never
// existed — the far side sees it as a login's transport that never closes.
//
// The fixture refuses the `shell` request: authentication succeeds (one login,
// as it should) and the session cannot be started, which is exactly the shape
// "the probe worked and the open did not".
func TestARefusedSpawnReleasesTheProbesLease(t *testing.T) {
	srv := startPasswordSSHServer(t)
	srv.refuseShell = true
	secrets := &askRecorder{value: openPasswordFixturePassword}
	stand := startFilesStand(t, srv, secrets)
	seam := openSeamOver(t, stand)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, selected, err := seam.hosted.OpenHosted(ctx, paneConfig(srv, secrets, "pane-refused"), "claim-refused")
	if !selected {
		t.Fatal("the open path declined a remote destination: this machine's helper owns every ssh pane")
	}
	if err == nil {
		t.Fatal("a host that refuses the shell request opened a pane")
	}
	// The dial happened and is the only one — the probe's, because the pane's
	// own acquisition rode it and was refused at the shell request.
	if got := srv.connCount(); got != 1 {
		t.Fatalf("the far host authenticated %d connection(s) for a refused open, want 1 — the probe dialed, and the spawn must not have dialed again", got)
	}

	// A refused shell leaves its layout pane open for retry. The logical pane
	// hold is released by the same PaneClosed route the transport calls when
	// that pane leaves the layout, not by the failed spawn's probe release.
	if got := srv.liveConns(); got != 1 {
		t.Fatalf("failed pane retained %d connections, want 1 until pane closes", got)
	}
	owner := paneConnectionOwner{Driver: panedriver.New("refused-pane", nil), opener: stand.opener}
	owner.PaneClosed("pane-refused")
	// Once the pane is closed, the probe and logical hold must both be gone.
	waittest.WaitForTimeout(t, "the far host's connection to close after the refused open", 30*time.Second,
		func() bool { return srv.liveConns() == 0 })
	t.Logf("MEASURED %d authentication(s) and %d connection(s) left open after a refused open",
		srv.connCount(), srv.liveConns())
}

// A consent refusal ends the probe-only open; no shell exists to own its
// connection. Retrying after the answer must start a fresh open, not retain
// the authentication of a pane that was never admitted.
func TestAConsentRefusalReleasesTheProvisionalConnection(t *testing.T) {
	srv := startPasswordSSHServer(t)
	secrets := &askRecorder{value: openPasswordFixturePassword}
	stand := startFilesStand(t, srv, secrets)
	stand.opener.paneConns = panedriver.New("consent-pane", nil)
	seam := openSeamOver(t, stand)
	seam.hosted.remote.source = stubArtifacts(t)
	recordFixtureMode(t, stand, srv, hostmode.Helper)
	cfg := paneConfig(srv, secrets, "pane-consent")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	opened, selected, err := seam.hosted.OpenHosted(ctx, cfg, "claim-consent")
	var ask *transport.ErrHelperConsentNeeded
	if !selected || opened.Session != nil || !errors.As(err, &ask) {
		t.Fatalf("consent open = selected %v session %v error %v, want consent refusal", selected, opened.Session, err)
	}
	waittest.WaitForTimeout(t, "the probe-only connection to close after consent refusal", 5*time.Second,
		func() bool { return srv.liveConns() == 0 })
	recordFixtureMode(t, stand, srv, hostmode.Raw)
	openPanes(t, ctx, seam, cfg, "claim-answered")
	if got := srv.connCount(); got != 2 {
		t.Fatalf("authenticated %d connections, want probe-only open plus answered open", got)
	}
}

// Cancel at the end of selection, after the probe has authenticated but before
// the consent refusal is returned. Cleanup must not inherit that cancellation.
type cancellingConsentArtifacts struct {
	deploy.ArtifactSource
	cancel context.CancelFunc
}

func (a cancellingConsentArtifacts) Artifact(p deploy.Platform) ([]byte, string, error) {
	data, hash, err := a.ArtifactSource.Artifact(p)
	a.cancel()
	return data, hash, err
}

func TestACancelledConsentOpenStillReleasesItsConnection(t *testing.T) {
	srv := startPasswordSSHServer(t)
	stand := startFilesStand(t, srv, &askRecorder{value: openPasswordFixturePassword})
	stand.opener.paneConns = panedriver.New("cancelled-consent-pane", nil)
	seam := openSeamOver(t, stand)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seam.hosted.remote.source = cancellingConsentArtifacts{ArtifactSource: stubArtifacts(t), cancel: cancel}
	recordFixtureMode(t, stand, srv, hostmode.Helper)
	cfg := paneConfig(srv, &askRecorder{value: openPasswordFixturePassword}, "pane-cancelled-consent")
	_, _, err := seam.hosted.OpenHosted(ctx, cfg, "claim-cancelled-consent")
	var ask *transport.ErrHelperConsentNeeded
	if !errors.As(err, &ask) || ctx.Err() == nil {
		t.Fatalf("open = %v, context = %v, want consent refusal after cancellation", err, ctx.Err())
	}
	waittest.WaitForTimeout(t, "cancelled consent open's connection to close", 5*time.Second,
		func() bool { return srv.liveConns() == 0 })
}

// TestARefusedCredentialCostsTheFarHostOneHandshake is the same count on the
// answer that is a NO (ALX-3630; nocx-1ebrs.18).
//
// The selection probe and the pane's own open are one click, and the probe
// normally SWALLOWS its failure so the local opener can produce the pane's real
// refusal a moment later — right for a platform probe that could not answer,
// wrong for a credential the host has already refused: the second dial presents
// the same credential and earns the same "no", which is one more failed
// authentication round in the far host's own journal (measured on the owner's
// `vm-agents`: two identical `ssh.lease` refusals 1 ms apart, per open).
//
// So the criterion is the far host's own count of handshakes, and the sentence
// the person reads names the credential that was refused. A generic "the
// password or key it was offered" is what left the owner unable to tell a
// wrong secret from a broken client.
func TestARefusedCredentialCostsTheFarHostOneHandshake(t *testing.T) {
	srv := startPasswordSSHServer(t)
	secrets := &fakeSecrets{material: map[credential.SecretID][]byte{
		filesFixtureSecret: []byte("not-the-password-this-host-takes"),
	}}
	stand := startFilesStand(t, srv, secrets)
	seam := openSeamOver(t, stand)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, _, err := seam.hosted.OpenHosted(ctx, paneConfig(srv, secrets, "pane-refused"), "claim-refused")
	if err == nil {
		t.Fatal("a pane opened with a password the far host refused")
	}
	if !definitiveAuthRejection(err) {
		t.Fatalf("the open failed with %v, and nothing in it says the server refused the credential", err)
	}
	// THE SENTENCE NAMES WHAT WAS TRIED, and the account it was tried for
	// (ALX-3630). "the password or key it was offered" is the same sentence for
	// every method, which is how a Vault secret holding the wrong account's key
	// looks exactly like a broken client.
	want := []string{
		"the server rejected the sign-in for " + filesFixtureUser + "@",
		"the password stored in the Vault was not accepted",
		"Open with plain ssh",
	}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("the refusal does not say %q: %v", part, err)
		}
	}
	// ONE CLICK, ONE HANDSHAKE: the far host was asked to authenticate this
	// credential once, which is the count that matters to MaxAuthTries,
	// fail2ban and pam_faillock.
	if got := srv.acceptCount(); got != 1 {
		t.Fatalf("the far host answered %d handshake(s) for one refused credential, want exactly 1 — "+
			"each further one is another failed authentication round (%v)", got, err)
	}
}
