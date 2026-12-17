//go:build nocx_local_ssh

package app

// AN ALIAS OPEN RESOLVES ONCE, AND ABOUT THE ALIAS (nocx-u0yy1).
//
// `internal/transport`'s half of this bead asserts what the helper is HANDED:
// the name the person used and the port they chose. This file asserts what the
// helper DOES with it — the dial target it builds, and how many times it asks
// ~/.ssh/config what that name means.
//
// The defect: `resolveRemote` asked ssh -G for the alias, then wrote the
// resolved HostName back onto the session's config. Everything downstream —
// the shell-integration publish, the helper-platform probe, and the spawn's own
// `ssh.RealClient.ResolveTarget` — therefore asked ssh -G about the ADDRESS,
// which is a name no `Host` block in ~/.ssh/config matches. An alias's Port,
// IdentityFile and IdentitiesOnly exist only under the alias, so the pane
// dialed 22 with whatever keys the machine happened to have (ALX-999,
// ALX-1005: the probe authenticated on the port the person typed and the shell
// went to 22).
//
// The config resolver here is a stub that RECORDS every question, because
// "once, about the alias" is a claim about questions and not about answers.

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/remoteprobe"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/ssh"
	gossh "golang.org/x/crypto/ssh"
)

// askingResolver answers ~/.ssh/config questions from a fixture and keeps the
// exact host it was asked about, in order.
type askingResolver struct {
	mu      sync.Mutex
	entries map[string]ssh.HostConfig
	asks    []string
}

func newAskingResolver(entries map[string]ssh.HostConfig) *askingResolver {
	return &askingResolver{entries: entries}
}

func (r *askingResolver) record(host string) {
	r.mu.Lock()
	r.asks = append(r.asks, host)
	r.mu.Unlock()
}

// asked is every host this resolver was asked about, in order.
func (r *askingResolver) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asks...)
}

func (r *askingResolver) ResolveHost(_ context.Context, host string) (string, error) {
	r.record(host)
	if e, ok := r.entries[host]; ok && e.HostName != "" {
		return e.HostName, nil
	}
	return host, nil
}

func (r *askingResolver) ResolveConfig(_ context.Context, host string) (*ssh.HostConfig, error) {
	r.record(host)
	if e, ok := r.entries[host]; ok {
		return &e, nil
	}
	// No `Host` block matches this name, so the answer is ssh's own defaults:
	// port 22, and the name itself as the HostName.
	return &ssh.HostConfig{HostName: host, Port: 22}, nil
}

func (r *askingResolver) ResolveArgv(ctx context.Context, argv []string) (*ssh.HostConfig, error) {
	if len(argv) == 0 {
		return &ssh.HostConfig{Port: 22}, nil
	}
	return r.ResolveConfig(ctx, argv[len(argv)-1])
}

// identityFile writes one real ed25519 private key and answers its path — the
// alias's IdentityFile, so the key assertion is about a key that exists.
func identityFile(t *testing.T) string {
	t.Helper()
	pemBytes, _ := testKeyMaterial(t, "")
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatalf("write the identity file: %v", err)
	}
	return path
}

// openRemoteThroughHelper opens one ssh pane through this machine's helper and
// answers the single spawn request it produced.
func openRemoteThroughHelper(t *testing.T, resolver ssh.ConfigResolver, cfg session.Config) []helpersession.SSHSpawnRequest {
	t.Helper()
	stand := startPaneStand(t, ssh.WithConfigResolver(resolver))
	opened, selected, err := stand.opener.OpenHosted(context.Background(), cfg, "")
	if !selected {
		t.Fatalf("this machine's opener declined an ssh pane (selected=false), which ADR-0057 forbids")
	}
	if err != nil {
		t.Fatalf("opening an ssh pane through this machine's helper: %v", err)
	}
	t.Cleanup(func() { _ = opened.Session.Close() })
	return stand.daemon.spawner.sshSpawns()
}

// TestAnAliasOpenResolvesOnceThroughTheHelper is nocx-u0yy1's DONE WHEN #2: an
// alias whose ~/.ssh/config block names a non-default Port and an IdentityFile
// dials THAT port with THAT identity, and ssh -G is asked ONCE, about the alias.
func TestAnAliasOpenResolvesOnceThroughTheHelper(t *testing.T) {
	keyPath := identityFile(t)
	resolver := newAskingResolver(map[string]ssh.HostConfig{
		"workbox": {
			HostName:       "10.1.2.3",
			User:           "deploy",
			Port:           2222,
			IdentityFiles:  []string{keyPath},
			IdentitiesOnly: true,
		},
	})

	spawns := openRemoteThroughHelper(t, resolver, session.Config{
		Kind: session.KindRemote,
		// The alias, exactly as the transport hands it over now: the name the
		// person typed, with no port and no account chosen.
		Host:   "workbox",
		Remote: &ssh.ConnectConfig{IntegrationMode: string(hostmode.Raw)},
	})
	if len(spawns) != 1 {
		t.Fatalf("this machine's helper was asked to spawn %d ssh panes, want 1", len(spawns))
	}
	dest := spawns[0].Destination
	if dest.Host != "10.1.2.3" {
		t.Fatalf("the helper dials %q, want the alias's HostName %q", dest.Host, "10.1.2.3")
	}
	if dest.Port != 2222 {
		t.Fatalf("the helper dials port %d, want the alias's Port 2222 — a shell that goes to a "+
			"different port than the one authentication succeeded on is ALX-999/ALX-1005", dest.Port)
	}
	if dest.User != "deploy" {
		t.Fatalf("the helper dials as %q, want the alias's User %q", dest.User, "deploy")
	}
	if len(dest.Identity.Keys) != 1 {
		t.Fatalf("the helper was offered %d keys, want the alias's single IdentityFile",
			len(dest.Identity.Keys))
	}
	if ref := dest.Identity.Keys[0].Credential.Ref; ref != "file:"+keyPath {
		t.Fatalf("the helper was offered key %q, want the alias's IdentityFile %q", ref, "file:"+keyPath)
	}

	asks := resolver.asked()
	if len(asks) != 1 || asks[0] != "workbox" {
		t.Fatalf("~/.ssh/config was asked about %v, want exactly [workbox]: an alias must be "+
			"resolved ONCE, and about itself — a second question about the resolved address is "+
			"how its Port and its keys were lost", asks)
	}
}

// TestAChosenPortBeatsTheDestinationsOwn is the paired case for a host the
// person named a port for: what they chose wins over the destination's Port
// directive, exactly as `ssh -p 2222 host` does.
func TestAChosenPortBeatsTheDestinationsOwn(t *testing.T) {
	resolver := newAskingResolver(map[string]ssh.HostConfig{
		"srv-01": {HostName: "srv-01", User: "pi", Port: 2200, IdentityFiles: []string{identityFile(t)}},
	})

	spawns := openRemoteThroughHelper(t, resolver, session.Config{
		Kind:   session.KindRemote,
		Host:   "srv-01",
		Remote: &ssh.ConnectConfig{Port: 2222, IntegrationMode: string(hostmode.Raw)},
	})
	if len(spawns) != 1 {
		t.Fatalf("this machine's helper was asked to spawn %d ssh panes, want 1", len(spawns))
	}
	if got := spawns[0].Destination.Port; got != 2222 {
		t.Fatalf("the helper dials port %d, want the chosen 2222 (the destination's own 2200 is "+
			"outranked by an explicit choice, as ssh's -p outranks a Port directive)", got)
	}
}

// TestAHostWithNothingConfiguredDialsTwentyTwo is DONE WHEN #3: the ordinary
// case must not become a casualty of the port fix. Nothing chosen, nothing
// configured means ssh's own 22 — and an account, because a dial names one.
func TestAHostWithNothingConfiguredDialsTwentyTwo(t *testing.T) {
	resolver := newAskingResolver(map[string]ssh.HostConfig{
		"bare.example": {HostName: "bare.example", Port: 22, IdentityFiles: []string{identityFile(t)}},
	})

	spawns := openRemoteThroughHelper(t, resolver, session.Config{
		Kind:   session.KindRemote,
		Host:   "bare.example",
		Remote: &ssh.ConnectConfig{IntegrationMode: string(hostmode.Raw)},
	})
	if len(spawns) != 1 {
		t.Fatalf("this machine's helper was asked to spawn %d ssh panes, want 1", len(spawns))
	}
	if got := spawns[0].Destination.Port; got != 22 {
		t.Fatalf("the helper dials port %d, want ssh's default 22", got)
	}
	if got := spawns[0].Destination.User; got == "" {
		t.Fatalf("the helper dials with no account: an unconfigured host still names the user " +
			"ssh would run as")
	}
}

// ── one open, one destination ──────────────────────────────────────────────
//
// THE INTERVAL, BOTH ENDS NAMED (nocx-u0yy1). An ssh open that runs the far
// host's platform probe, the script publish and this machine's spawn is ONE
// attempt, and every leg of it dials the destination the attempt resolved. The
// two failure modes this catches are the same shape: a leg that asks
// ~/.ssh/config again and lands on an authority the person's open never named.
//
// The fixture's resolver can be switched AT THE PROBE — after the probe
// authenticated, before it answered — which is an edited config with no sleep
// in it. Everything after that point is only correct if it never resolves
// again.

// aliasDestinationResolver is ~/.ssh/config for one alias, switchable between
// two answers. EVERY ResolveConfig question is recorded, because "resolved
// once, about the alias" is a claim about questions and not about answers.
type aliasDestinationResolver struct {
	mu        sync.Mutex
	current   ssh.HostConfig
	configs   []string
	hostCalls []string
}

func newAliasDestinationResolver(config ssh.HostConfig) *aliasDestinationResolver {
	return &aliasDestinationResolver{current: config}
}

// use changes the answer a later question would receive.
func (r *aliasDestinationResolver) use(config ssh.HostConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.current = cloneHostConfig(config)
}

func cloneHostConfig(config ssh.HostConfig) ssh.HostConfig {
	config.IdentityFiles = append([]string(nil), config.IdentityFiles...)
	return config
}

// asked is every host ResolveConfig was asked about, in order.
func (r *aliasDestinationResolver) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.configs...)
}

// hostAsked is every host ResolveHost was asked about — the second way a name
// can be looked up, and the one a resolved HostName would travel through.
func (r *aliasDestinationResolver) hostAsked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.hostCalls...)
}

func (r *aliasDestinationResolver) ResolveHost(_ context.Context, host string) (string, error) {
	r.mu.Lock()
	r.hostCalls = append(r.hostCalls, host)
	r.mu.Unlock()
	return host, nil
}

func (r *aliasDestinationResolver) ResolveConfig(_ context.Context, host string) (*ssh.HostConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.configs = append(r.configs, host)
	config := cloneHostConfig(r.current)
	return &config, nil
}

func (r *aliasDestinationResolver) ResolveArgv(ctx context.Context, argv []string) (*ssh.HostConfig, error) {
	if len(argv) == 0 {
		return &ssh.HostConfig{Port: 22}, nil
	}
	return r.ResolveConfig(ctx, argv[len(argv)-1])
}

// aliasKeyFixture writes one real ed25519 private key and answers its path and
// public signer — the alias's IdentityFile and the key the fixture accepts.
func aliasKeyFixture(t *testing.T) (string, gossh.Signer) {
	t.Helper()
	pemBytes, signer := testKeyMaterial(t, "")
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatalf("write the identity file: %v", err)
	}
	return path, signer
}

// fixturePort is the TCP port a fixture listens on.
func fixturePort(t *testing.T, srv *pwSSHServer) int {
	t.Helper()
	_, portText, err := net.SplitHostPort(srv.addr)
	if err != nil {
		t.Fatalf("split the fixture address %q: %v", srv.addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("parse the fixture port %q: %v", portText, err)
	}
	return port
}

// TestOneOpenResolvesTheAliasOnceAndEveryLegDialsIt is the regression the plan
// names: through the REAL dispatcher (hostedOpeners.OpenHosted), a direct-host
// alias runs the platform probe, the script publish and the shell, while the
// fixture's ~/.ssh/config answer is replaced under the open. Exactly one
// ResolveConfig question may be asked, it must be about the alias, and every
// leg must have dialed fixture A.
func TestOneOpenResolvesTheAliasOnceAndEveryLegDialsIt(t *testing.T) {
	keyA, signerA := aliasKeyFixture(t)
	keyB, signerB := aliasKeyFixture(t)

	srvA, _, homeA := newBundleFixture(t)
	srvA.acceptedKey = signerA.PublicKey()
	srvA.acceptLaunchExec = true
	srvB, _, _ := newBundleFixture(t)
	srvB.acceptedKey = signerB.PublicKey()
	srvB.acceptLaunchExec = true

	resolver := newAliasDestinationResolver(ssh.HostConfig{
		HostName: "127.0.0.1", Port: fixturePort(t, srvA), User: filesFixtureUser,
		IdentityFiles: []string{keyA}, IdentitiesOnly: true,
	})
	// WHAT A LATER LOOKUP WOULD FIND. Different port, different key: either one
	// alone makes a second dial land on a machine the open never named.
	next := ssh.HostConfig{
		HostName: "127.0.0.1", Port: fixturePort(t, srvB), User: filesFixtureUser,
		IdentityFiles: []string{keyB}, IdentitiesOnly: true,
	}
	switchOnce := sync.Once{}
	srvA.onUname = func() { switchOnce.Do(func() { resolver.use(next) }) }

	stand := startFilesStandWithClient(t, srvA, nil, nil,
		[]ssh.RealClientOption{ssh.WithConfigResolver(resolver)}, srvB)
	stand.opener.modes = stand.modes
	stand.opener.paneConns = panedriver.New("one-open-one-destination", nil)
	recordFixtureMode(t, stand, srvA, hostmode.Script)
	recordFixtureMode(t, stand, srvB, hostmode.Script)
	seam := openSeamOver(t, stand)

	// The PRODUCT's publish carrier, on this stand's helper: a recorder would
	// make the publish's own destination unobservable, and the publish is one
	// of the legs that must dial A. The carrier rides the stand's own lease
	// route, so a route of any other type would make the publish's destination
	// something this test is not measuring.
	channels, ok := stand.routes.viaLocal.(*sshOverHelper)
	if !ok {
		t.Fatalf("the stand's lease route is %T, want *sshOverHelper", stand.routes.viaLocal)
	}
	impl := shellintegration.New(log.NewSlogAdapter(discardLogger(t)))
	carrier := &remoteInstallerAdapter{
		inner: impl,
		bundle: &helperBundlePublisher{
			probes:   stand.routes.probes,
			channels: channels,
			publish:  impl,
			log:      discardLogger(t),
		},
	}

	const pane = "0198f2b0-0000-7000-8000-0000000000c9"
	cfg := session.Config{
		Kind:   session.KindRemote,
		Host:   "workbox",
		PaneID: pane,
		Cols:   80, Rows: 24,
		Remote: &ssh.ConnectConfig{
			// NOTHING ABOUT THE DESTINATION: no user, no port, no key. The
			// alias's own block is the only answer, which is what makes a
			// second resolution observable.
			RemoteInstaller: carrier,
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	openPanes(t, ctx, seam, cfg, "claim-one-alias-open")

	if got := srvA.connCount(); got != 1 {
		t.Fatalf("fixture A authenticated %d connection(s), want exactly 1 — one open is one login", got)
	}
	if offers := srvA.keyOffers(); !slices.Contains(offers, gossh.FingerprintSHA256(signerA.PublicKey())) {
		t.Fatalf("fixture A was offered keys %v, want the alias's IdentityFile %s",
			offers, gossh.FingerprintSHA256(signerA.PublicKey()))
	}
	if got := srvB.acceptCount(); got != 0 {
		t.Fatalf("fixture B accepted %d connection(s), want 0: no leg of this open may resolve after the probe",
			got)
	}

	// A'S OWN ACCOUNT OF THE OPEN: the probe's question, the home the publish
	// writes into, the sftp channel it writes over, then the launch the shell
	// was started with — in that order, on that host.
	events := srvA.eventLog()
	want := []string{
		"exec:" + remoteprobe.UnameCommand,
		"exec:" + remoteprobe.HomeCommand,
		"subsystem:sftp",
	}
	if len(events) < len(want)+1 || !slices.Equal(events[:len(want)], want) ||
		!strings.HasPrefix(events[len(want)], "launch:") {
		t.Fatalf("fixture A was asked to do %v, want %v then a launch — the probe, the publish and the shell are one open", events, want)
	}
	if _, err := os.Stat(bundleManifest(homeA)); err != nil {
		t.Fatalf("the bundle is not under fixture A's session home (%s): %v", homeA, err)
	}

	// ONE QUESTION, ABOUT THE ALIAS. A question about the resolved HostName is
	// how the alias's Port and IdentityFile were lost (ALX-999/ALX-1005).
	if asked := resolver.asked(); !slices.Equal(asked, []string{"workbox"}) {
		t.Fatalf("~/.ssh/config was asked %v, want exactly [workbox]", asked)
	}
	if asked := resolver.hostAsked(); len(asked) != 0 {
		t.Fatalf("ResolveHost was asked %v, want no question at all — a resolved HostName is the second spelling that loses an alias's own directives", asked)
	}

	// A NEW OPEN IS A NEW QUESTION, and after the switch it lands on B: the
	// snapshot covers this attempt and this attempt only.
	second := cfg
	// The transport builds a fresh config for each open, with no pin from
	// the SSH connection a previous open authenticated.
	secondRemote := *cfg.Remote
	secondRemote.HostKeyFingerprint = ""
	second.Remote = &secondRemote
	second.PaneID = "0198f2b0-0000-7000-8000-0000000000ca"
	openPanes(t, ctx, seam, second, "claim-second-alias-open")
	if got := srvB.connCount(); got != 1 {
		t.Fatalf("fixture B authenticated %d connection(s) on a separate open, want exactly 1 — a new open asks again", got)
	}
	if offers := srvB.keyOffers(); !slices.Contains(offers, gossh.FingerprintSHA256(signerB.PublicKey())) {
		t.Fatalf("fixture B was offered keys %v, want the switched IdentityFile %s", offers, gossh.FingerprintSHA256(signerB.PublicKey()))
	}
	if asked := resolver.asked(); !slices.Equal(asked, []string{"workbox", "workbox"}) {
		t.Fatalf("~/.ssh/config was asked %v after two opens, want [workbox workbox]", asked)
	}
}

// probeTargetResolverFunc records whether a snapshot was consulted or the
// resolver was asked.
type probeTargetResolverFunc func(context.Context, string, ...ssh.ConnectOption) (ssh.DialTarget, error)

func (f probeTargetResolverFunc) ResolveTarget(ctx context.Context, host string, opts ...ssh.ConnectOption) (ssh.DialTarget, error) {
	return f(ctx, host, opts...)
}

// neverProbeSource fails the test by being reached: a probe that refuses the
// destination before leasing must not wake this machine's helper at all.
type neverProbeSource struct{ calls int }

func (s *neverProbeSource) probeHelper(context.Context) (probeHelper, error) {
	s.calls++
	return nil, errors.New("the helper must not be reached")
}

// TestThePlatformProbeRefusesAnInteractiveOnlyTargetBeforeLeasing is the
// boundary the snapshot must not blur (nocx-u0yy1): the open's target may carry
// the interactive rung — the pane is allowed to ask a person — but the platform
// probe running inside that same open is not. It declines by name, from the
// snapshot, before any lease is taken.
func TestThePlatformProbeRefusesAnInteractiveOnlyTargetBeforeLeasing(t *testing.T) {
	target := ssh.DialTarget{DialEndpoint: ssh.DialEndpoint{
		Host: "prod.example.com", Port: 22, User: "deploy", Auth: ssh.DialAuthInteractive,
	}}
	resolved := 0
	helper := &neverProbeSource{}
	probes := &helperProbes{
		local: helper,
		resolve: probeTargetResolverFunc(func(context.Context, string, ...ssh.ConnectOption) (ssh.DialTarget, error) {
			resolved++
			return target, nil
		}),
	}

	ctx := withOpenSSHTarget(context.Background(), "prod.example.com", target)
	_, err := probes.acquirePlatformProbe(ctx, "prod.example.com")
	var noMethod *ssh.ErrNoAuthMethod
	if !errors.As(err, &noMethod) {
		t.Fatalf("the platform probe of an interactive-only target = %v, want *ssh.ErrNoAuthMethod", err)
	}
	if helper.calls != 0 {
		t.Fatalf("the platform probe woke this machine's helper %d time(s) for a target it had to refuse", helper.calls)
	}
	if resolved != 0 {
		t.Fatalf("the platform probe asked the resolver %d time(s): the open's snapshot is the one resolution", resolved)
	}
}
