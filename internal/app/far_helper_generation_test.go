//go:build linux && nocx_local_ssh

package app

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/remoteprobe"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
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
		build := exec.CommandContext(ctx, "go", "build", "-ldflags=-buildid="+name, "-o", binary, "../../cmd/nocx-helper")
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
		installed = append(installed, farhelper.Installed{Dir: path.Dir(helper.Binary), Generation: string(helper.Generation)})
		commands[helper.Binary+" "+endpoint.BridgeCommand+" "+string(helper.Generation)] = []string{helper.Binary, endpoint.BridgeCommand, string(helper.Generation)}
		commands[remoteprobe.ShellQuote(helper.Binary)+" "+endpoint.ResolveSpawnCommand] = []string{helper.Binary, endpoint.ResolveSpawnCommand}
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
	ctx = context.WithValue(ctx, sshPaneBindingKey{}, sshPaneBinding{connectionID: remote.ConnectionID})
	open := func(cfg session.Config, name string, expected farhelper.Installed) session.ID {
		t.Helper()
		opened, hold, selected, openErr := shells.openHoldingLease(ctx, cfg, name)
		defer hold.release()
		if openErr != nil || !selected || opened.Session == nil || opened.Generation != expected.Generation {
			t.Fatalf("%s: selected=%v generation=%s want=%s err=%v", name, selected, opened.Generation, expected.Generation, openErr)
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
