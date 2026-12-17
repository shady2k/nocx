package app

// THE SERVING FAR HELPER IS RACED, NOT WAITED FOR (ALX-2174, design §5.2).
//
// A far helper that is already installed and serving used to answer one shell
// synchronously: the open waited for its spawn, its attach and its adoption
// before the person saw anything. The order gives the pane the same three
// seconds every other destination gets — channel 1 is the far shell, channel 2
// is THIS machine's helper's raw shell on the same connection — and the far
// helper's slow spawn becomes a candidate behind a working prompt instead of a
// blank pane.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperhost "github.com/shady2k/nocx/internal/helper/host"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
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
	entered chan struct{}
	release chan struct{}
	once    sync.Once

	mu      sync.Mutex
	spawned int
	sid     string
	shell   *shellSide
}

func (s *blockingFarSpawner) Spawn(req helpersession.SpawnRequest) (helpersession.Process, error) {
	s.mu.Lock()
	s.spawned++
	s.sid = req.SessionID
	s.mu.Unlock()
	s.once.Do(func() { close(s.entered) })
	<-s.release
	helperEnd, shellEnd := net.Pipe()
	proc := &farLifecycleProcess{idleProcess: &idleProcess{done: make(chan struct{}), pid: 7000 + s.spawned, id: req.SessionID}, carrier: helperEnd}
	s.mu.Lock()
	s.shell = &shellSide{conn: shellEnd, launch: *req.Lifecycle}
	s.mu.Unlock()
	return proc, nil
}

func (s *blockingFarSpawner) farSpawned() (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sid, s.spawned
}

func (s *blockingFarSpawner) shellSide() *shellSide {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shell
}

// farSnapshotSink records the driver's observations for the assertion that the
// pane moved to the proved shell.
type farSnapshotSink struct {
	mu   sync.Mutex
	list []panedriver.Snapshot
}

func (s *farSnapshotSink) add(snap panedriver.Snapshot) {
	s.mu.Lock()
	s.list = append(s.list, snap)
	s.mu.Unlock()
}

func (s *farSnapshotSink) all() []panedriver.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]panedriver.Snapshot(nil), s.list...)
}

type farLifecycleProcess struct {
	*idleProcess
	carrier net.Conn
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
	local           *localHelperOpener
	spawner         *orderRecordingSpawner
	remote          *helperRegistry
	registry        *session.Reg
	driver          *panedriver.Driver
	clock           *hostconntest.Clock
	sink            *farSnapshotSink
	db              content.ContentDB
	path            string
	key             []byte
	localGeneration string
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
	sink := &farSnapshotSink{}
	driver.SetPublisher(sink.add)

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
		local: local, spawner: localSpawner, remote: c.reg, registry: c.sess, driver: driver, clock: clock, sink: sink,
		db: db, path: dbPath + "/content.db", key: key, localGeneration: localGen,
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

// openServingFar opens the pane through the shipped dispatcher, on a serving
// far helper, and answers the plain winner plus the far shell's own id.
func (s *farOrderStand) openServingFar(t *testing.T, spawner *blockingFarSpawner, pane string) (transport.HostedSessionOpen, sshPaneBinding) {
	t.Helper()
	ctx := context.Background()
	generation := s.driver.Bind(pane, "conn")
	client, helperGeneration, err := s.local.connect(ctx)
	if err != nil {
		t.Fatalf("connect this machine's helper: %v", err)
	}
	binding := sshPaneBinding{client: client, connectionID: "conn", generation: generation, helperGeneration: helperGeneration}
	ctx = context.WithValue(ctx, sshPaneBindingKey{}, binding)
	ops := &hostedOpeners{local: s.local, remote: s.remote}
	cfg := farOrderConfig(pane)
	type answer struct {
		opened transport.HostedSessionOpen
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		opened, selected, oerr := ops.OpenHosted(ctx, cfg, "spawn-far-order")
		if !selected {
			oerr = errors.New("the dispatcher declined its own destination")
		}
		answered <- answer{opened: opened, err: oerr}
	}()
	select {
	case <-spawner.entered:
	case got := <-answered:
		t.Fatalf("the open answered before the far spawn entered: opened=%v err=%v", got.opened.Session, got.err)
	case <-time.After(30 * time.Second):
		t.Fatal("the far spawn was never entered")
	}
	s.clock.Advance(panedriver.DefaultOpenPause)
	var got answer
	select {
	case got = <-answered:
	case <-time.After(30 * time.Second):
		t.Fatal("the open never answered after the pause")
	}
	if got.err != nil {
		t.Fatalf("opening the pane: %v", got.err)
	}
	return got.opened, binding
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

func TestServingFarSpawnTimeoutShowsLocalPlain(t *testing.T) {
	spawner := &blockingFarSpawner{entered: make(chan struct{}), release: make(chan struct{})}
	stand := startFarOrderStand(t, spawner)
	const pane = "pane-far-order"
	plain, binding := stand.openServingFar(t, spawner, pane)

	farSID, farSpawns := spawner.farSpawned()
	if farSpawns != 1 {
		t.Fatalf("the far helper was asked for %d shells, want one", farSpawns)
	}
	if plain.Session == nil || string(plain.Session.ID()) == farSID {
		t.Fatalf("the pane was shown %v, want this machine's plain shell, not the far candidate %q", plain.Session, farSID)
	}
	// ONE FAR SPAWN, ONE RAW SPAWN: the fallback does not open a second far
	// helper, and it does not dial the coordinator's own route.
	if got := len(stand.spawner.sshSpawns()); got != 1 {
		t.Fatalf("this machine's helper spawned %d ssh shells, want the one plain channel", got)
	}
	// THE TRANSPORT'S ACCEPTANCE, as openInto runs it after its commit.
	if plain.AcceptFirst == nil {
		t.Fatal("the plain winner carries no acceptance")
	}
	if err := plain.AcceptFirst(); err != nil {
		t.Fatalf("accepting the first shown shell: %v", err)
	}
	if pub, ok := plain.Session.(interface{ Published() bool }); ok && !pub.Published() {
		t.Fatal("the accepted plain shell is hidden")
	}
	// The plain row carries the pane, as recordHostedBinding writes it.
	zero := uint64(0)
	if err := stand.local.binder.BindSpawnedSession(context.Background(), content.Session{
		ID: string(plain.Session.ID()), WorkspaceID: content.DefaultWorkspaceID, PaneID: pane, LifecycleApplied: &zero,
	}, "spawn-far-order-plain"); err != nil {
		t.Fatalf("record the plain binding: %v", err)
	}

	// THE LATE PROOF: no input reached the plain shell, so the far shell takes
	// the pane once it proves itself.
	close(spawner.release)
	waittest.WaitFor(t, "the far candidate to be adopted hidden", func() bool {
		_, err := stand.registry.Get(session.ID(farSID))
		return err == nil
	})
	if cand, err := stand.registry.Get(session.ID(farSID)); err == nil {
		if pub, ok := cand.(interface{ Published() bool }); ok && pub.Published() {
			t.Fatal("the far candidate was published before it proved itself")
		}
	}
	shell := spawner.shellSide()
	if shell == nil {
		t.Fatal("the far spawn produced no shell side")
	}
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})
	waittest.WaitFor(t, "the far shell to take the pane", func() bool {
		for _, snap := range stand.sink.all() {
			if snap.PaneID == pane && snap.SessionID == farSID &&
				snap.Attempt == (panedriver.Attempt{Shown: panedriver.ShownIntegrated, Candidate: panedriver.CandidateNone}) {
				return true
			}
		}
		return false
	})
	if cand, err := stand.registry.Get(session.ID(farSID)); err != nil {
		t.Fatalf("the proved far shell is not held: %v", err)
	} else if pub, ok := cand.(interface{ Published() bool }); ok && !pub.Published() {
		t.Fatal("the proved far shell was not published")
	}
	_ = binding

	t.Run("typed plain keeps the pane", func(t *testing.T) {
		spawner := &blockingFarSpawner{entered: make(chan struct{}), release: make(chan struct{})}
		stand := startFarOrderStand(t, spawner)
		const pane = "pane-far-order-typed"
		plain, _ := stand.openServingFar(t, spawner, pane)
		if err := plain.AcceptFirst(); err != nil {
			t.Fatalf("accepting the plain shell: %v", err)
		}
		zero := uint64(0)
		if err := stand.local.binder.BindSpawnedSession(context.Background(), content.Session{
			ID: string(plain.Session.ID()), WorkspaceID: content.DefaultWorkspaceID, PaneID: pane, LifecycleApplied: &zero,
		}, "spawn-far-order-plain"); err != nil {
			t.Fatalf("record the plain binding: %v", err)
		}
		// THE PERSON TYPED: the proved far shell is announced, never swapped
		// in. The byte must have REACHED the shell before the proof, so the
		// write is waited for at the far end of the helper's own wire rather
		// than assumed to have run (ALX-2176).
		if _, err := plain.Session.Write([]byte("x")); err != nil {
			t.Fatalf("typing into the plain shell: %v", err)
		}
		select {
		case got := <-stand.spawner.writes:
			if got != "x" {
				t.Fatalf("the plain shell received %q, want %q", got, "x")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the plain shell never received the keystroke")
		}
		close(spawner.release)
		waittest.WaitFor(t, "the far shell side", func() bool { return spawner.shellSide() != nil })
		shell := spawner.shellSide()
		shell.drain()
		shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
		shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})
		waittest.WaitFor(t, "the proved shell to be announced behind the typed one", func() bool {
			for _, snap := range stand.sink.all() {
				if snap.PaneID == pane && snap.SessionID == string(plain.Session.ID()) &&
					snap.Attempt == (panedriver.Attempt{Shown: panedriver.ShownPlain, Candidate: panedriver.CandidateReady}) {
					return true
				}
			}
			return false
		})
		_ = plain.Session.Close()
		stand.driver.PaneClosed(pane)
	})

	t.Run("cancel closes the candidate and keeps the serving lease", func(t *testing.T) {
		spawner := &blockingFarSpawner{entered: make(chan struct{}), release: make(chan struct{})}
		stand := startFarOrderStand(t, spawner)
		const pane = "pane-far-order-cancel"
		plain, _ := stand.openServingFar(t, spawner, pane)
		if err := plain.AcceptFirst(); err != nil {
			t.Fatalf("accepting the plain shell: %v", err)
		}
		farSID, _ := spawner.farSpawned()
		// THE PANE LEFT. The hidden far candidate is this order's to close;
		// the connection the serving lease shares is not.
		stand.driver.PaneClosed(pane)
		close(spawner.release)
		waittest.WaitFor(t, "the hidden far candidate to be closed", func() bool {
			_, err := stand.registry.Get(session.ID(farSID))
			return err != nil
		})
		if _, ok := stand.remote.far.Serving("conn"); !ok {
			t.Fatal("closing the hidden candidate closed the serving lease every pane shares")
		}
		_ = plain.Session.Close()
	})
}

// TestDispatchClaimsSurvivePlainWinAndSettleOnTheirOwnHelper is piece 10's
// claim half (ALX-2174): the two attempts of one open are two requests on two
// machines, and the plain win must leave the far helper's claim for THAT helper
// to settle.
func TestDispatchClaimsSurvivePlainWinAndSettleOnTheirOwnHelper(t *testing.T) {
	spawner := &blockingFarSpawner{entered: make(chan struct{}), release: make(chan struct{})}
	stand := startFarOrderStand(t, spawner)
	const pane = "pane-far-claims"
	ctx := context.Background()
	if _, err := stand.db.Layout().CreateWorkspace(ctx,
		content.Workspace{ID: content.DefaultWorkspaceID, Name: "default"},
		content.Tab{ID: "tab-claims", WorkspaceID: content.DefaultWorkspaceID, Layout: content.LayoutRow},
		content.Pane{ID: pane, TabID: "tab-claims", Cwd: "/", Kind: content.PaneLocal, SizeShare: 1},
	); err != nil {
		t.Fatalf("create the pane: %v", err)
	}

	ops := &hostedOpeners{local: stand.local, remote: stand.remote}
	ws := newSSHTestWSServer(log.NewSlogAdapter(discardLogger(t)), stand.registry, farOrderResolver{},
		transport.WithContentDB(stand.db),
		transport.WithHelperSessionOpener(ops),
		transport.WithPaneConnectionPolicy(paneConnectionOwner{Driver: stand.driver, opener: stand.local}),
	)
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("start the server: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })

	type answer struct {
		opened transport.OpenedSession
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		opened, err := ws.OpenSession(ctx, transport.OpenSpec{
			Kind: "ssh", ProfileID: "far-order", PaneID: pane, Cols: 80, Rows: 24,
		})
		answered <- answer{opened: opened, err: err}
	}()
	select {
	case <-spawner.entered:
	case got := <-answered:
		t.Fatalf("the open answered before the far spawn entered: %v", got.err)
	case <-time.After(30 * time.Second):
		t.Fatal("the far spawn was never entered")
	}
	stand.clock.Advance(panedriver.DefaultOpenPause)
	var got answer
	select {
	case got = <-answered:
	case <-time.After(30 * time.Second):
		t.Fatal("the open never answered after the pause")
	}
	if got.err != nil {
		t.Fatalf("opening the pane: %v", got.err)
	}
	plainSID := string(got.opened.Session.ID())
	farSID, _ := spawner.farSpawned()
	if plainSID == farSID {
		t.Fatal("the pane was shown the far candidate")
	}

	// A LOCAL CLAIM, as this machine's helper would leave one: no session id
	// space, the LOCAL generation, and no installed command.
	const localClaim = "spawn-local-claim"
	if err := stand.db.Ledger().CreateSession(ctx, content.Session{
		ID: localClaim, WorkspaceID: content.DefaultWorkspaceID, PaneID: pane,
		ClaimGeneration: stand.localGeneration,
	}); err != nil {
		t.Fatalf("write the local claim: %v", err)
	}

	pending := reopenedPending(t, stand.path, stand.key)
	var farClaim, localRow *content.PendingSession
	for i := range pending {
		p := &pending[i]
		if p.ClaimGeneration != "" && p.HelperCommand != "" && p.Generation == "" {
			farClaim = p
		}
		if p.SessionID == localClaim {
			localRow = p
		}
	}
	if farClaim == nil {
		t.Fatalf("the far claim did not survive the plain win: %+v", pending)
	}
	// IT NAMES THE FAR MACHINE AND ITS OWN GENERATION, and it is not a
	// binding: a claim has no session id space.
	if farClaim.HelperCommand == "" || farClaim.Route == nil || farClaim.Host == "" {
		t.Fatalf("the far claim carries no route back: %+v", farClaim)
	}
	if farClaim.ClaimGeneration != syntheticArtifactHash {
		t.Fatalf("the far claim records generation %q, want the serving helper's", farClaim.ClaimGeneration)
	}
	if farClaim.Generation != "" {
		t.Fatalf("the far claim looks like a binding: %+v", farClaim)
	}
	if localRow == nil {
		t.Fatalf("the local claim was not read back: %+v", pending)
	}
	// AND THE PLAIN WINNER'S ROW IS A BINDING, not a claim.
	foundPlain := false
	for _, p := range pending {
		if p.SessionID == plainSID && p.PaneID == pane && p.Generation != "" {
			foundPlain = true
		}
	}
	if !foundPlain {
		t.Fatalf("the plain shell has no binding under its own key: %+v", pending)
	}

	// RECONCILIATION, BY THE MACHINE EACH ROW NAMES.
	closer := &claimCloser{}
	dropper := &claimDropper{SessionReconciler: stand.db.Reconcile()}
	reconcileSpawnClaims(ctx, dropper, closer, pending)
	if len(closer.seen) != 2 {
		t.Fatalf("reconciliation asked about %d claims, want the far one and the local one", len(closer.seen))
	}
	if got := dropper.dropped; len(got) != 1 || got[0] != farClaim.SessionID {
		t.Fatalf("reconciliation dropped %v, want only the far key %q", got, farClaim.SessionID)
	}
	// THE UNKNOWN LOCAL ANSWER LEAVES ITS ROW: nothing confirmed that request
	// over, so the next start asks again.
	for _, id := range dropper.dropped {
		if id == localClaim {
			t.Fatal("an unconfirmed local claim was removed")
		}
	}

	close(spawner.release)
	stand.driver.PaneClosed(pane)
	_ = got.opened.Session.Close()
}

// farOrderResolver is the saved connection the transport's resolveRemote reads.
type farOrderResolver struct{}

func (farOrderResolver) Resolve(string) (string, *ssh.ConnectConfig, error) {
	return "host.example", &ssh.ConnectConfig{
		User: "test", Port: 22, AuthMode: "password",
		Secrets:            rememberedPassword{value: openPasswordFixturePassword},
		SecretID:           "sec:far-order:1",
		AuthorizedEndpoint: "host.example:22",
		IntegrationMode:    "helper",
	}, nil
}

// claimCloser answers the way the machine each row names would: the far
// helper confirmed the request, this machine could not (its generation is a
// different id space from the one the far row recorded).
type claimCloser struct{ seen []content.PendingSession }

func (c *claimCloser) CloseClaimedSession(_ context.Context, p content.PendingSession) (helperclient.ClaimOutcome, error) {
	c.seen = append(c.seen, p)
	if p.ClaimGeneration != "" && p.HelperCommand != "" {
		return helperclient.ClaimClosed, nil
	}
	return helperclient.ClaimUnknown, nil
}

type claimDropper struct {
	content.SessionReconciler
	dropped []string
}

func (d *claimDropper) DropSpawnClaim(ctx context.Context, id string) error {
	d.dropped = append(d.dropped, id)
	return d.SessionReconciler.DropSpawnClaim(ctx, id)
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
