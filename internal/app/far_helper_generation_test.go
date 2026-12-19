//go:build linux && nocx_local_ssh

package app

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/remoteprobe"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/version"
	gossh "golang.org/x/crypto/ssh"
)

type installedGenerationFixture struct{ installed farhelper.Installed }

func (f installedGenerationFixture) Probe(context.Context, farhelper.Target) (farhelper.Platform, error) {
	p := helperlocal.Platform()
	return farhelper.Platform{GOOS: p.GOOS, GOARCH: p.GOARCH}, nil
}

func (f installedGenerationFixture) Find(context.Context, farhelper.Target, farhelper.Platform) (farhelper.Installed, bool, error) {
	return f.installed, true, nil
}

func (f installedGenerationFixture) Install(context.Context, farhelper.Target, farhelper.Platform, farhelper.InstallProgress) (farhelper.Installed, error) {
	return farhelper.Installed{}, errors.New("the fixture's helper is already installed")
}

func TestFarShellOpensAndDuplicatesOnTheCurrentGeneration(t *testing.T) {
	testFarShellGenerations(t, false)
}

func TestFarServingLeasePreservesTheSelectedHelpersRelease(t *testing.T) {
	testFarShellGenerations(t, true)
}

func testFarShellGenerations(t *testing.T, mixedRelease bool) {
	t.Helper()
	r1 := version.BuildIdentity{Commit: "r1", BuiltAt: "2026-12-17T00:00:00Z"}
	r2 := version.BuildIdentity{Commit: "r2", BuiltAt: "2026-12-18T00:00:00Z"}
	if mixedRelease {
		oldCommit, oldDate := version.Commit, version.Date
		version.Commit, version.Date = r2.Commit, r2.BuiltAt
		t.Cleanup(func() { version.Commit, version.Date = oldCommit, oldDate })
	}
	home, homeErr := os.MkdirTemp("", "nocx-far-")
	if homeErr != nil {
		t.Fatal(homeErr)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	var installed []farhelper.Installed
	commands := make(map[string][]string)
	source := realHelperArtifacts(t)
	for _, name := range []string{"far-a", "far-b", "far-c"} {
		binary := filepath.Join(t.TempDir(), "nocx-helper")
		args := []string{"build", "-ldflags=-buildid=" + name, "-o", binary}
		if mixedRelease && name != "far-b" {
			args = append(args, "-tags=nocx_local_ssh")
		}
		build := exec.CommandContext(ctx, "go", append(args, "../../cmd/nocx-helper")...)
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
		raw, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		artifact, err := packArtifacts(raw)
		if err != nil {
			t.Fatal(err)
		}
		helper, err := helperlocal.Install(ctx, artifact, home)
		if err != nil {
			t.Fatal(err)
		}
		installedArtifact := farHelperArtifact(helper.Binary, string(helper.Generation))
		if mixedRelease && name == "far-a" {
			installedArtifact.Release = r1
		}
		installed = append(installed, installedArtifact)
		if mixedRelease && name == "far-a" {
			previousHome := os.Getenv("HOME")
			t.Setenv("HOME", home)
			peer, openErr := helperlocal.Open(ctx, helperlocal.Config{
				Dir: endpoint.Dir(home), Binary: helper.Binary, Generation: helper.Generation, Release: r1,
			})
			t.Setenv("HOME", previousHome)
			if openErr != nil {
				t.Fatal(openErr)
			}
			t.Cleanup(func() { _ = peer.Close() })
		}
		installedBin := helper.Binary
		bridgeAlias := deploy.InstalledBridge(filepath.Dir(installedBin))
		gen := string(helper.Generation)
		qBridge := remoteprobe.ShellQuote(bridgeAlias)
		qBinary := remoteprobe.ShellQuote(installedBin)
		qGen := remoteprobe.ShellQuote(gen)
		laneSelector := "/bin/sh -c 'if [ ! -L \"$1\" ] && [ \"$1\" -ef \"$2\" ]; then exec \"$1\" \"$3\"; fi; exec \"$2\" " + endpoint.BridgeCommand + " \"$3\"' _ " + qBridge + " " + qBinary + " " + qGen
		commands[laneSelector] = []string{installedBin, endpoint.BridgeCommand, gen}
		commands[qBinary+" "+endpoint.ResolveSpawnCommand] = []string{installedBin, endpoint.ResolveSpawnCommand}
		t.Cleanup(func() {
			endTheDaemon(t, helper.Binary)
		})
	}

	srv := startPasswordSSHServer(t)
	srv.mu.Lock()
	srv.onHelperExec = func(command string, channel gossh.Channel, request *gossh.Request) bool {
		argv, ok := commands[command]
		if !ok {
			return false
		}
		process := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // commands contains only fixture-owned helper paths and arguments
		process.Env = append(os.Environ(), "HOME="+home)
		process.Stdout, process.Stderr = channel, channel.Stderr()
		stdin, err := process.StdinPipe()
		if err != nil || process.Start() != nil {
			_ = request.Reply(false, nil)
			return true
		}
		_ = request.Reply(true, nil)
		go func() {
			_, _ = io.Copy(stdin, channel)
			_ = stdin.Close()
		}()
		status := uint32(0)
		if err := process.Wait(); err != nil {
			status = 1
		}
		_, _ = channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{status}))
		_ = channel.Close()
		return true
	}
	srv.mu.Unlock()

	secrets := &askRecorder{value: openPasswordFixturePassword}
	stand := startFilesStandWith(t, srv, secrets, nil)
	driver := panedriver.New("generation-test", log.NewSlogAdapter(stand.opener.log))
	stand.opener.paneConns = driver
	stand.opener.orderClock = hostconntest.New()
	if mixedRelease {
		transportAdmission, admissionErr := endpoint.OpenGenerationAdmission(stand.opener.dir)
		if admissionErr != nil {
			t.Fatal(admissionErr)
		}
		if activateErr := transportAdmission.Activate(ctx, endpoint.GenerationSelection{
			Generation: stand.opener.installed.Generation, Release: r2, SSH: true,
		}, func() error { return nil }); activateErr != nil {
			t.Fatal(activateErr)
		}
	}
	over, ok := stand.routes.viaLocal.(*sshOverHelper)
	if !ok {
		t.Fatal("SSH stand is missing the helper's authenticated channel provider")
	}
	dial := &farHelperDial{over: over, log: stand.opener.log}
	cfg := paneConfig(srv, secrets, "old-pane")
	cfg.ShellInput = true
	target, err := stand.opener.resolveTarget(ctx, cfg.Host, session.SSHOptionsFromConfig(cfg.Remote)...)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := gossh.FingerprintSHA256(srv.hostSigner.PublicKey())
	mustRecordHostMode(t, stand.modes, fingerprint, hostmode.Helper)
	consent, _ := testConsentStoresFor(t, fingerprint)
	connections := newFarHelperConnections()
	remote := farhelper.Target{ConnectionID: "generation-test", Destination: ssh.WireDestination(target), HostKeyFingerprint: fingerprint}
	fixture := installedGenerationFixture{installed: installed[0]}
	if mixedRelease {
		fixture.installed = installed[1]
		if selected, resolveErr := dial.ResolveSpawn(ctx, remote, installed[1]); resolveErr != nil || selected.Generation != installed[0].Generation {
			t.Fatalf("deployable R2 must yield to A: %+v, %v", selected, resolveErr)
		}
	}
	registryConfig := farhelper.Config{
		Connections: connections, Modes: stand.modes, Consents: consent,
		Probe: fixture, Install: fixture, Dial: dial, Spawn: dial, Log: log.NewSlogAdapter(stand.opener.log),
	}
	registry := farhelper.New(registryConfig)
	t.Cleanup(registry.Close)
	connections.Observe(farhelper.Connection{
		ID: remote.ConnectionID, Destination: remote.Destination, State: hostconn.Connected, HostKeyFingerprint: fingerprint,
	})
	shells := newHostedShellRegistry(stand.routes, source, consent, stand.opener.log)
	shells.registry, shells.far, shells.modes = stand.registry, registry, stand.modes
	if mixedRelease {
		if _, acquireErr := registry.Acquire(ctx, remote.ConnectionID); acquireErr != nil {
			t.Fatal(acquireErr)
		}
	}
	open := func(cfg session.Config, name string, expected farhelper.Installed) session.ID {
		t.Helper()
		cfg.PaneID = name
		generation := driver.Bind(name, remote.ConnectionID)
		openCtx := context.WithValue(ctx, sshPaneBindingKey{}, sshPaneBinding{
			local: stand.opener, connectionID: remote.ConnectionID, generation: generation,
		})
		opened, hold, selected, openErr := shells.openHoldingLease(openCtx, cfg, name)
		defer hold.release()
		if openErr != nil || !selected || opened.Session == nil || opened.Generation != expected.Generation {
			t.Fatalf("%s: selected=%v generation=%s want=%s err=%v", name, selected, opened.Generation, expected.Generation, openErr)
		}
		if opened.AcceptFirst == nil {
			t.Fatal("the shell bypassed the fixed pane order")
		}
		if acceptErr := opened.AcceptFirst(); acceptErr != nil {
			t.Fatalf("accept %s: %v", name, acceptErr)
		}
		t.Cleanup(func() { _ = opened.Session.Close() })
		return opened.Session.ID()
	}

	dir := filepath.Join(home, "inherited")
	if mkdirErr := os.Mkdir(dir, 0o700); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	cfg.Cwd = dir
	old := open(cfg, "old-shell", installed[0])
	oldPeer, err := dial.Dial(ctx, remote, installed[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oldPeer.Close() }()
	original, err := oldPeer.Sessions(ctx)
	if err != nil || len(original) != 1 || original[0].Launch == nil {
		t.Fatalf("originating shell: %+v, %v", original, err)
	}
	if mixedRelease {
		lease, acquireErr := registry.Acquire(ctx, remote.ConnectionID)
		if acquireErr != nil || lease.Installed != installed[0] {
			t.Fatalf("deployable R2 must yield to A: %+v, %v", lease, acquireErr)
		}
		if selected, lookupErr := registry.ResolveShell(ctx, lease); lookupErr != nil || selected != installed[0] {
			t.Fatalf("lookup through A: %+v, %v", selected, lookupErr)
		}
		admission, admissionErr := endpoint.OpenGenerationAdmission(endpoint.Dir(home))
		if admissionErr != nil {
			t.Fatal(admissionErr)
		}
		if owner, ownerErr := admission.Current(ctx); ownerErr != nil || owner.Release != r1 {
			t.Errorf("lookup through A changed its release: %+v, %v", owner, ownerErr)
		}
		if selected, resolveErr := dial.ResolveSpawn(ctx, remote, installed[2]); resolveErr != nil || selected != installed[2] {
			t.Fatalf("SSH-capable R2 was refused: selected=%+v want=%s err=%v", selected, installed[2].Generation, resolveErr)
		}
		cfg.PaneID, cfg.Cwd = "new-pane", home
		open(cfg, "new-shell", installed[2])
		cfg.PaneID, cfg.Cwd = "duplicate-pane", dir
		duplicate := open(cfg, "duplicate-shell", installed[2])
		newPeer, dialErr := dial.Dial(ctx, remote, installed[2])
		if dialErr != nil {
			t.Fatal(dialErr)
		}
		defer func() { _ = newPeer.Close() }()
		current, currentErr := newPeer.Sessions(ctx)
		if currentErr != nil || len(current) != 2 {
			t.Fatalf("R2 must own exactly the new shell and duplicate: %+v, %v", current, currentErr)
		}
		if !slices.ContainsFunc(current, func(shell helperclient.SessionEntry) bool {
			return shell.HostSessionID.Session == string(duplicate) && shell.Launch != nil && shell.Launch.Cwd == dir
		}) {
			t.Fatalf("duplicate did not inherit the old shell's directory: %+v", current)
		}
		if sessions, listErr := oldPeer.Sessions(ctx); listErr != nil || len(sessions) != 1 ||
			sessions[0].HostSessionID.Session != string(old) || sessions[0].Launch == nil || sessions[0].Launch.Pid != original[0].Launch.Pid {
			t.Fatalf("A did not retain its original shell and PID: %+v, %v", sessions, listErr)
		}
		t.Logf("A (R1) %s retained PID %d; R2 %s opened the new shell and duplicate", installed[0].Generation, original[0].Launch.Pid, installed[2].Generation)
		return
	}
	if _, resolveErr := dial.ResolveSpawn(ctx, remote, installed[1]); resolveErr != nil {
		t.Fatal(resolveErr)
	}
	open(cfg, "middle-shell", installed[1])
	middlePeer, err := dial.Dial(ctx, remote, installed[1])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = middlePeer.Close() }()
	if _, resolveErr := dial.ResolveSpawn(ctx, remote, installed[2]); resolveErr != nil {
		t.Fatal(resolveErr)
	}
	cfg.PaneID = "new-pane"
	cfg.Cwd = home
	open(cfg, "new-shell", installed[2])
	cfg.PaneID = "duplicate-pane"
	cfg.Cwd = dir
	open(cfg, "duplicate-shell", installed[2])

	for _, retired := range []*helperclient.Client{oldPeer, middlePeer} {
		if _, spawnErr := retired.Spawn(ctx, proto.SpawnParams{Cols: 80, Rows: 24}); !helperDraining(spawnErr) {
			t.Fatalf("retired SSH carrier %s accepted a new shell: %v", retired.BuildHash(), spawnErr)
		}
		if sessions, listErr := retired.Sessions(ctx); listErr != nil || len(sessions) != 1 {
			t.Fatalf("retired SSH carrier %s has %d shells, want the original one: %v", retired.BuildHash(), len(sessions), listErr)
		}
	}
	currentPeer, err := dial.Dial(ctx, remote, installed[2])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = currentPeer.Close() }()
	current, err := currentPeer.Sessions(ctx)
	if err != nil || len(current) != 2 || current[0].Launch == nil || current[1].Launch == nil {
		t.Fatalf("current helper sessions: %+v, %v", current, err)
	}
	if current[0].Launch.Cwd != dir && current[1].Launch.Cwd != dir {
		t.Fatal("the duplicate did not inherit the original shell's directory")
	}
	oldCarrier, ok := shells.hostFor(old)
	if !ok {
		t.Fatal("old shell lost its owner binding")
	}
	if oldCarrier.f.install.generation != installed[0].Generation {
		t.Fatal("old shell's binding moved to a new generation")
	}
	oldCarrier.mu.Lock()
	disconnected := oldCarrier.client
	oldCarrier.mu.Unlock()
	oldCarrier.invalidate(disconnected)
	oldCarrier.mu.Lock()
	recovered, outcome, err := oldCarrier.connectLocked(ctx)
	oldCarrier.mu.Unlock()
	if err != nil || outcome.State != "" {
		t.Fatalf("recover the old tab's lane: %+v, %v", outcome, err)
	}
	attachment, err := recovered.Attach(ctx, proto.AttachParams{
		Subscriber: "0123456789abcdef0123456789abcdef",
		Session:    proto.HostSessionID{Generation: proto.GenerationID(installed[0].Generation), Session: string(old)},
	})
	if err != nil {
		t.Fatalf("attach on the original owner: %v", err)
	}
	defer func() { _ = attachment.Close() }()
	if sessions, listErr := recovered.Sessions(ctx); listErr != nil || len(sessions) != 1 ||
		sessions[0].HostSessionID != (helperclient.HostSessionID{Generation: installed[0].Generation, Session: string(old)}) ||
		sessions[0].Launch == nil || sessions[0].Launch.Cwd != dir || sessions[0].Launch.Pid != original[0].Launch.Pid {
		t.Fatalf("original shell after A → B → C: %+v, %v", sessions, listErr)
	}

	// A new coordinator still supplies A, but its initial dial resolves to C.
	// Once A's artifact is gone its serving lease must resolve through C.
	restarted := farhelper.New(registryConfig)
	t.Cleanup(restarted.Close)
	lease, err := restarted.Acquire(ctx, remote.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(installed[0].Dir, filepath.Join(home, "displaced-artifact")); err != nil {
		t.Fatal(err)
	}
	if current, err := restarted.ResolveShell(ctx, lease); err != nil || current != installed[2] {
		t.Fatalf("resolve through the serving generation after removing A: %+v, %v", current, err)
	}
}
