package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperhost "github.com/shady2k/nocx/internal/helper/host"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
)

// blockingFarSpawner is the far helper's LOCAL spawner: it parks the spawn
// after the helper has minted the session id and before it answers. Its answer
// is a lifecycle-capable process, so the order's channel 1 can still prove
// itself once the test releases it.
type blockingFarSpawner struct {
	entered   chan struct{}
	release   chan struct{}
	lateShell chan *farLifecycleProcess
	once      sync.Once

	mu      sync.Mutex
	spawned int
	sid     string
}

func (s *blockingFarSpawner) Spawn(req helpersession.SpawnRequest) (helpersession.Process, error) {
	s.mu.Lock()
	s.spawned++
	s.sid = req.SessionID
	pid := 7000 + s.spawned
	s.mu.Unlock()
	s.once.Do(func() { close(s.entered) })
	<-s.release
	helperEnd, shellEnd := net.Pipe()
	done := make(chan struct{})
	proc := &farLifecycleProcess{
		idleProcess: &idleProcess{done: done, pid: pid, id: req.SessionID},
		carrier:     helperEnd, shell: shellEnd, launch: *req.Lifecycle,
	}
	s.lateShell <- proc
	return proc, nil
}

func (s *blockingFarSpawner) farSpawned() (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sid, s.spawned
}

type farLifecycleProcess struct {
	*idleProcess
	carrier net.Conn
	shell   net.Conn
	launch  proto.LifecycleLaunch
}

func (p *farLifecycleProcess) Close() error {
	_ = p.shell.Close()
	_ = p.carrier.Close()
	return p.idleProcess.Close()
}

func (p *farLifecycleProcess) Lifecycle() io.ReadWriteCloser { return p.carrier }

// farOrderConnectionService is this machine's ssh service naming the ONE
// connection the far helper is serving. The id is the far registry's own key,
// which is what makes the dispatcher find a serving helper for this open.
type farOrderConnectionService struct{}

func (*farOrderConnectionService) Name() string  { return proto.ServiceSSH }
func (*farOrderConnectionService) Ops() []string { return []string{proto.OpConnection} }
func (*farOrderConnectionService) ParamsSchema(op string) *helperhost.Schema {
	if op == proto.OpConnection {
		return helperhost.SchemaFor(proto.ConnectionParams{})
	}
	return nil
}

func (*farOrderConnectionService) Call(context.Context, string, json.RawMessage) (any, error) {
	return proto.ConnectionResult{ConnectionID: "conn"}, nil
}

// farOnlyPeer serves the session service on the far host and nothing else:
// the order's channel 1 is a shell on that helper.
func farOnlyPeer(t testing.TB, spawner helpersession.Spawner) func(in io.Reader, out io.Writer) int {
	t.Helper()
	logger := discardLogger(t)
	daemon := helpersession.New(helpersession.Options{
		Generation: proto.GenerationID(syntheticArtifactHash),
		Spawner:    spawner,
		Log:        logger,
	})
	t.Cleanup(daemon.Close)
	return func(in io.Reader, out io.Writer) int {
		h := helperhost.New(in, out, syntheticArtifactHash, "instance-1", logger)
		h.Register(daemon)
		release := daemon.Bind(h)
		defer release()
		if err := h.Serve(context.Background()); err != nil {
			return 1
		}
		return 0
	}
}

// farOrderStand is the product's open over a serving far helper and this
// machine's helper at once.
type farOrderStand struct {
	local    *localHelperOpener
	spawner  *orderRecordingSpawner
	remote   *helperRegistry
	registry *session.Reg
	driver   *panedriver.Driver
	clock    *hostconntest.Clock
	db       content.ContentDB
	path     string
	key      []byte
}

func startFarOrderStand(t *testing.T, spawner helpersession.Spawner) *farOrderStand {
	t.Helper()
	home := storagetest.IsolateWithHome(t)
	localGen := fakeArtifacts{payload: syntheticPayload}.hash()
	localSpawner := &orderRecordingSpawner{scriptedSpawner: &scriptedSpawner{}, writes: make(chan string, 8)}
	startLocalEndpointWith(t, endpoint.Dir(home), localGen, localSpawner, localSpawner.scriptedSpawner, &farOrderConnectionService{})

	provider := &fakeLaneProvider{owner: t.Name(), peer: farOnlyPeer(t, spawner), fingerprint: "SHA256:test-host"}
	c := newCoordinator(t, provider)

	productLog := log.NewSlogAdapter(discardLogger(t))
	rc, err := ssh.NewReal(productLog)
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	kernel := lifecyclepub.New(lifecycle.New(lifecycle.Options{}))
	driver := panedriver.New("far-order-stand", productLog)

	dbPath := t.TempDir()
	key := make([]byte, 32)
	db, err := content.Open(context.Background(), content.Config{
		Path: dbPath + "/content.db", Key: key,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(discardLogger(t)),
	})
	if err != nil {
		t.Fatalf("content.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	clock := hostconntest.New()
	local := &localHelperOpener{
		log:      discardLogger(t),
		registry: c.sess,
		dir:      endpoint.Dir(home),
		installed: helperlocal.Installed{
			Binary: "/nonexistent/nocx-helper", Generation: proto.GenerationID(localGen),
		},
		sshTargets:       rc,
		kernel:           kernel,
		paneConns:        driver,
		orderClock:       clock,
		orderPause:       panedriver.DefaultOpenPause,
		lifecycleCursors: db.Ledger(),
		binder:           db.Ledger(),
	}
	c.reg.bindings = db.Ledger()
	c.reg.lifecycle = kernel
	c.reg.lifecycleCursors = db.Ledger()
	return &farOrderStand{
		local: local, spawner: localSpawner, remote: c.reg, registry: c.sess, driver: driver, clock: clock,
		db: db, path: dbPath + "/content.db", key: key,
	}
}

func farOrderConfig(pane string) session.Config {
	return session.Config{
		Kind: session.KindRemote, Host: "host.example", PaneID: pane, Cols: 80, Rows: 24,
		Remote: &ssh.ConnectConfig{
			User: "test", Port: 22, AuthMode: "password",
			Secrets:            rememberedPassword{value: openPasswordFixturePassword},
			SecretID:           "sec:far-order:1",
			AuthorizedEndpoint: "host.example:22",
			IntegrationMode:    "helper",
		},
	}
}

type farShellInputSpawner struct {
	scriptedSpawner
	requests chan helpersession.SpawnRequest
}

func (s *farShellInputSpawner) Spawn(req helpersession.SpawnRequest) (helpersession.Process, error) {
	s.requests <- req
	return s.scriptedSpawner.Spawn(req)
}

func TestFarHelperShellCompletionOpensOneConventionalShell(t *testing.T) {
	far := &farShellInputSpawner{requests: make(chan helpersession.SpawnRequest, 1)}
	stand := startFarOrderStand(t, far)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cfg := farOrderConfig("pane-far-shell-completion")
	cfg.ShellInput = true
	opener := &hostedOpeners{local: stand.local, remote: stand.remote}
	opened, selected, err := opener.OpenHosted(ctx, cfg, "claim-far-shell-completion")
	if err != nil || !selected || opened.Session == nil {
		t.Fatalf("opening a shell on the far helper: selected=%v, err=%v", selected, err)
	}
	t.Cleanup(func() { _ = opened.Session.Close() })
	select {
	case req := <-far.requests:
		if req.Lifecycle != nil || req.SessionID != string(opened.Session.ID()) {
			t.Fatal("the open must return the far helper's own shell, launched without lifecycle")
		}
	default:
		t.Fatal("no shell was spawned on the serving far helper")
	}
	if len(stand.spawner.sshSpawns()) != 0 || !opened.ConventionalInput {
		t.Fatal("the far shell should open as conventional input without racing a local SSH channel")
	}
}

func TestSlowFarSpawnFollowsThePaneLifetime(t *testing.T) {
	t.Run("open request ends", func(t *testing.T) { slowFarSpawn(t, false) })
	t.Run("pane closes", func(t *testing.T) { slowFarSpawn(t, true) })
}

func slowFarSpawn(t *testing.T, closePane bool) {
	t.Helper()
	const pane = "pane-far-claims"
	stand, spawner, ws, release := startSlowFarSpawn(t, pane)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	type answer struct {
		opened transport.OpenedSession
		err    error
	}
	answered := make(chan answer, 1)
	requestCtx, endRequest := context.WithCancel(ctx)
	defer endRequest()
	go func() {
		openCtx := withOpenSSHTarget(requestCtx, "host.example", ssh.DialTarget{DialEndpoint: ssh.DialEndpoint{
			Host: "resolved.example", User: "ssh-config-user", Port: 22,
			Auth: ssh.DialAuthPassword, Credential: ssh.VaultRef("sec:far-order:1"),
		}})
		opened, err := ws.OpenSession(openCtx, transport.OpenSpec{
			Kind: "ssh", ProfileID: "far-order", PaneID: pane, Cols: 80, Rows: 24,
		})
		answered <- answer{opened: opened, err: err}
	}()
	select {
	case <-spawner.entered:
	case got := <-answered:
		t.Fatalf("open answered before the far spawn entered: %v", got.err)
	case <-ctx.Done():
		t.Fatal("the far spawn was never entered")
	}
	pending := reopenedPending(t, stand.path, stand.key)
	if len(pending) != 1 || pending[0].ClaimGeneration != syntheticArtifactHash ||
		pending[0].HelperCommand == "" || pending[0].Route == nil || pending[0].Generation != "" {
		t.Fatalf("a suspended spawn must leave a claim naming its far helper: %+v", pending)
	}

	stand.clock.Advance(panedriver.DefaultOpenPause)
	var got answer
	select {
	case got = <-answered:
	case <-ctx.Done():
		t.Fatal("open did not answer while the far spawn was still blocked")
	}
	if got.err != nil || got.opened.Session == nil || got.opened.Hosted == nil {
		t.Fatalf("opening the ordinary shell: %v", got.err)
	}
	defer func() { _ = got.opened.Session.Close() }()
	heldID := got.opened.Session.ID()
	stand.local.mu.Lock()
	owner := stand.local.held[heldID]
	stand.local.mu.Unlock()
	if owner == "" || string(owner) != got.opened.Hosted.Generation {
		t.Fatalf("fallback owner generation = %q, want %q", owner, got.opened.Hosted.Generation)
	}
	if !stand.local.holds(heldID) || got.opened.Hosted.Host != "resolved.example" || got.opened.Hosted.Account != "ssh-config-user" {
		t.Fatalf("fallback owner or resolved SSH identity missing: held=%t, %s@%s",
			stand.local.holds(heldID), got.opened.Hosted.Account, got.opened.Hosted.Host)
	}
	sid, spawns := spawner.farSpawned()
	if string(got.opened.Session.ID()) == sid || spawns != 1 || len(stand.spawner.sshSpawns()) != 1 {
		t.Fatalf("open returned session %q, far spawn %q (%d), local spawns %d",
			got.opened.Session.ID(), sid, spawns, len(stand.spawner.sshSpawns()))
	}
	if paneShell, current := stand.driver.CurrentSession(pane, "conn", got.opened.Hosted.BindingGeneration); !current || paneShell != string(heldID) {
		t.Fatalf("the ordinary shell was not bound to its pane: %q", paneShell)
	}
	endRequest()
	if closePane {
		stand.driver.PaneClosed(pane)
		if err := stand.registry.EndSession(heldID); err != nil {
			t.Fatalf("closing the ordinary shell: %v", err)
		}
	}
	release()
	select {
	case process := <-spawner.lateShell:
		if closePane {
			select {
			case <-process.Done():
			case <-ctx.Done():
				t.Fatal("the far process outlived its closed pane")
			}
			return
		}
		shell := &shellSide{conn: process.shell, launch: process.launch}
		defer func() { _ = shell.conn.Close() }()
		shell.drain()
		shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
		shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})
	case <-ctx.Done():
		t.Fatal("the far spawn did not return after its delay was released")
	}
	waittest.WaitFor(t, "the late far shell to replace the ordinary one", func() bool {
		current, ok := stand.driver.CurrentSession(pane, "conn", got.opened.Hosted.BindingGeneration)
		return ok && current == sid
	})
	waittest.WaitFor(t, "the local opener to release the ordinary shell", func() bool { return !stand.local.holds(heldID) })
	if err := stand.registry.EndSession(session.ID(sid)); err != nil {
		t.Fatalf("ending the far shell: %v", err)
	}
}

func startSlowFarSpawn(t *testing.T, pane string) (*farOrderStand, *blockingFarSpawner, *transport.WSServer, func()) {
	t.Helper()
	spawner := &blockingFarSpawner{
		entered: make(chan struct{}), release: make(chan struct{}), lateShell: make(chan *farLifecycleProcess, 1),
	}
	stand := startFarOrderStand(t, spawner)
	var release sync.Once
	ctx := t.Context()

	if _, err := stand.db.Layout().CreateWorkspace(
		ctx,
		content.Workspace{ID: content.DefaultWorkspaceID, Name: "default"},
		content.Tab{ID: "tab-claims", WorkspaceID: content.DefaultWorkspaceID, Layout: content.LayoutRow},
		content.Pane{ID: pane, TabID: "tab-claims", Cwd: "/", Kind: content.PaneLocal, SizeShare: 1},
	); err != nil {
		t.Fatalf("create the pane: %v", err)
	}
	opener := &hostedOpeners{local: stand.local, remote: stand.remote}
	ws := newSSHTestWSServer(
		log.NewSlogAdapter(discardLogger(t)), stand.registry, farOrderResolver{},
		transport.WithContentDB(stand.db),
		transport.WithHelperSessionOpener(opener),
		transport.WithPaneConnectionPolicy(paneConnectionOwner{Driver: stand.driver, opener: stand.local}),
	)
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("start the server: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })
	unblock := func() { release.Do(func() { close(spawner.release) }) }
	t.Cleanup(unblock)
	return stand, spawner, ws, unblock
}

func TestSlowFarSpawnSwitchesTheTypedPaneOverTheWire(t *testing.T) {
	pane := uuid.Must(uuid.NewV7()).String()
	stand, spawner, ws, release := startSlowFarSpawn(t, pane)
	stand.local.adoptSwappedShell = ws.AdoptSwappedShell
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn := dialTraceWSServer(t, ws)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}

	ready := make(chan panedriver.Snapshot, 1)
	stand.driver.SetPublisher(func(s panedriver.Snapshot) {
		ws.PublishPaneConnection(paneConnectionWire(s))
		if s.PaneID == pane && s.Attempt.Candidate == panedriver.CandidateReady && s.Reconnect != nil {
			select {
			case ready <- s:
			default:
			}
		}
	})
	go func() {
		select {
		case <-spawner.entered:
			stand.clock.Advance(panedriver.DefaultOpenPause)
		case <-ctx.Done():
		}
	}()
	response := callAppWS(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "far-order", "paneId": pane, "cols": 80, "rows": 24,
	}, 1)
	if response.Error != nil {
		t.Fatalf("opening the ordinary pane over the wire: %+v", response.Error)
	}
	var opened struct {
		SessionID session.ID `json:"sessionId"`
	}
	if err := json.Unmarshal(response.Result, &opened); err != nil {
		t.Fatal(err)
	}
	plain, err := stand.registry.Get(opened.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	client, _, err := stand.local.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stand.driver.ApplyFrom(client.InstanceID(), proto.ConnectionStateEvent{
		ConnectionID: "conn", Seq: 1, State: proto.ConnectionConnected, PlainShells: 1,
	})
	if _, writeErr := plain.Write([]byte("x")); writeErr != nil {
		t.Fatalf("typing in the ordinary pane: %v", writeErr)
	}
	select {
	case input := <-stand.spawner.writes:
		if input != "x" {
			t.Fatalf("ordinary shell received %q, want x", input)
		}
	case <-ctx.Done():
		t.Fatal("the ordinary shell did not receive input")
	}

	release()
	select {
	case process := <-spawner.lateShell:
		shell := &shellSide{conn: process.shell, launch: process.launch}
		defer func() { _ = shell.conn.Close() }()
		shell.drain()
		shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
		shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})
	case <-ctx.Done():
		t.Fatal("the far shell did not start")
	}

	select {
	case offer := <-ready:
		if offer.SessionID != string(opened.SessionID) {
			t.Fatalf("ready offer changed the typed shell to %q", offer.SessionID)
		}
		press := callAppWS(t, conn, "pane.reconnect", map[string]any{
			"paneId": pane, "connectionEpoch": offer.ConnectionEpoch,
		}, 2)
		if press.Error != nil {
			t.Fatalf("pressing Switch to blocks: %+v", press.Error)
		}
	case <-ctx.Done():
		t.Fatal("the typed pane never offered Switch to blocks")
	}

	sid, _ := spawner.farSpawned()
	waittest.WaitFor(t, "the ordinary shell to be released after switching", func() bool {
		return !stand.local.holds(opened.SessionID)
	})
	outcome, err := ws.AwaitIntegration(ctx, session.ID(sid))
	if err != nil || !outcome.Registered || outcome.Status != transport.IntegrationIntegrated {
		t.Fatalf("the adopted far shell's transport integration = %+v, err = %v", outcome, err)
	}
	if err := stand.registry.EndSession(session.ID(sid)); err != nil {
		t.Fatalf("ending the far shell: %v", err)
	}
}

func TestHelperLessModeUsesLocalShellEvenWithServingFarHelper(t *testing.T) {
	for _, mode := range []hostmode.Mode{hostmode.Raw, hostmode.Script} {
		t.Run(string(mode), func(t *testing.T) {
			far := &farShellInputSpawner{requests: make(chan helpersession.SpawnRequest, 1)}
			stand := startFarOrderStand(t, far)
			mustRecordHostMode(t, stand.remote.modes, "SHA256:test-host", mode)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cfg := farOrderConfig("pane-local-owner")
			cfg.ShellInput = true
			opener := &hostedOpeners{local: stand.local, remote: stand.remote}
			opened, _, err := opener.OpenHosted(ctx, cfg, "claim-local-owner")
			if err != nil || opened.Session == nil {
				t.Fatalf("opening the local shell: %v", err)
			}
			defer func() { _ = opened.Session.Close() }()
			if got := len(stand.spawner.sshSpawns()); got != 1 {
				t.Fatalf("local helper spawned %d shells, want one", got)
			}
			if len(far.requests) != 0 {
				t.Fatal("the far helper spawned a shell in helper-less mode")
			}
		})
	}
}

// farOrderResolver is the saved connection the transport's resolveRemote reads.
type farOrderResolver struct{}

func (farOrderResolver) Resolve(string) (string, *ssh.ConnectConfig, error) {
	return "host.example", &ssh.ConnectConfig{
		Port: 22, AuthMode: "password",
		Secrets:            rememberedPassword{value: openPasswordFixturePassword},
		SecretID:           "sec:far-order:1",
		AuthorizedEndpoint: "host.example:22",
		IntegrationMode:    "helper",
	}, nil
}

// reopenedPending reads the carried-over set the way a LATER coordinator does:
// a second store over the same file.
func reopenedPending(t *testing.T, path string, key []byte) []content.PendingSession {
	t.Helper()
	db, err := content.Open(context.Background(), content.Config{
		Path: path, Key: key,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(discardLogger(t)),
	})
	if err != nil {
		t.Fatalf("reopen content: %v", err)
	}
	defer func() { _ = db.Close() }()
	pending, err := db.Reconcile().Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	return pending
}

func TestFarOrderReturnsTheProvedIntegrationWithTheFirstShell(t *testing.T) {
	spawner := &lifecycleSpawner{}
	stand := startFarOrderStand(t, spawner)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cfg := farOrderConfig("pane-far-ready")
	opener := &hostedOpeners{local: stand.local, remote: stand.remote}

	type answer struct {
		opened transport.HostedSessionOpen
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		opened, _, err := opener.OpenHosted(ctx, cfg, "claim-far-ready")
		answered <- answer{opened, err}
	}()
	waittest.WaitFor(t, "the far shell to launch", func() bool {
		spawner.mu.Lock()
		defer spawner.mu.Unlock()
		return len(spawner.procs) == 1
	})
	shell, _ := spawner.theShell(t)
	defer func() { _ = shell.conn.Close() }()
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})
	got := <-answered
	if got.err != nil || got.opened.Session == nil {
		t.Fatalf("open the proved far shell: %v", got.err)
	}
	defer func() { _ = got.opened.Session.Close() }()
	if got.opened.IntegrationStatus != transport.IntegrationIntegrated || got.opened.IntegrationShell != "/bin/scripted" {
		t.Fatalf("proved far shell returned %q (%q)", got.opened.IntegrationStatus, got.opened.IntegrationShell)
	}
	if len(stand.spawner.sshSpawns()) != 0 {
		t.Fatal("a proved far shell also opened an ordinary SSH channel")
	}
}

func TestFarOrderClosesBothLegsEvenWhenEndSessionFails(t *testing.T) {
	stand := startFarOrderStand(t, &scriptedSpawner{})
	cfg := farOrderConfig("pane-far-close")
	cfg.ShellInput = true
	opener := &hostedOpeners{local: stand.local, remote: stand.remote}
	opened, _, err := opener.OpenHosted(t.Context(), cfg, "claim-far-close")
	if err != nil || opened.Session == nil || opened.AbortCarrier == nil {
		t.Fatalf("open a far candidate: %v", err)
	}
	defer opened.AbortCarrier()
	shell := newOrderedShell()
	shell.res.Session = opened.Session
	shell.hosted = &opened

	// Another closer has already removed the session from the registry.
	if err := stand.registry.EndSession(opened.Session.ID()); err != nil {
		t.Fatalf("end the candidate concurrently: %v", err)
	}
	lifecycleClosed := false
	opened.AbortLifecycle = func() { lifecycleClosed = true }
	carrier := &paneOrderCarrier{opener: stand.local, binder: stand.db.Ledger(), ctx: t.Context()}
	if err := carrier.Close(t.Context(), shell); err == nil {
		t.Fatal("closing an already-removed candidate should report the registry error")
	}
	stand.remote.mu.Lock()
	_, carrierHeld := stand.remote.hosts[opened.Session.ID()]
	stand.remote.mu.Unlock()
	if !lifecycleClosed || carrierHeld {
		t.Fatalf("failed EndSession left cleanup incomplete: lifecycle closed=%t, carrier held=%t", lifecycleClosed, carrierHeld)
	}
}

type countingFarDiscovery struct {
	fakeLaneProvider
	probe *countingFarProbe
}

func (p *countingFarDiscovery) DiscoveryConn(context.Context, string, ...ssh.ConnectOption) (ssh.DiscoveryConn, error) {
	return p.probe, nil
}

type countingFarProbe struct {
	fakeProbeConn
	calls int
}

func (p *countingFarProbe) Exec(context.Context, string) (*ssh.ExecResult, error) {
	p.calls++
	return nil, errors.New("no capability probe expected")
}

func TestDeniedAutoKeepsItsModeWithoutProbingTheHelperArtifact(t *testing.T) {
	const fingerprint = "SHA256:test-host"
	store := seedAnswersDocument(t, t.TempDir(), map[string]consent.Answer{fingerprint: consent.Denied})
	probe := &countingFarProbe{fakeProbeConn: fakeProbeConn{fingerprint: fingerprint}}
	reg := newTestRegistry(t, &fakeLaneProvider{owner: t.Name()}, store)
	reg.install = &countingFarDiscovery{probe: probe}
	cfg := farOrderConfig("pane-denied-auto")
	_, hold, selected, err := reg.openHoldingLease(t.Context(), cfg, "")
	if hold != nil {
		defer func() { _ = hold.lease.Close() }()
	}
	if err != nil || selected || cfg.Remote.IntegrationMode != string(hostmode.Auto) || probe.calls != 0 {
		t.Fatalf("denied auto: selected=%t, mode=%q, probe calls=%d, err=%v", selected, cfg.Remote.IntegrationMode, probe.calls, err)
	}
}
