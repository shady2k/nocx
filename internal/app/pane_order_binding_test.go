package app

// THE HIDDEN CANDIDATE IS RECORDED BEFORE ITS LIFECYCLE STARTS (design §5.2,
// nocx-oalo1.8.3).
//
// THE DEFECT THESE PIN. The open order spawns its integrated attempt and starts
// that attempt's lifecycle leg before anything writes the session into the
// content store. The helper's first frame (hello) is applied against the
// binding, content answers ErrLifecycleCursorMissing, the lane halts, and the
// order falls back to a plain shell on every host — which is what
// e2e/ssh-legacy-integration.spec.ts measured, 2/2 red.
//
// The fix is an ordering, not a second writer: hostedSpawn.run records the row
// the spawn just produced, replacing the claim it was asked under, before the
// attach and before the leg is pumped. These tests watch the seam with the
// REAL store, the REAL lifecycle channel and a scripted helper, so what they
// assert is what production does.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
)

// orderLifecycleSSHSpawner is scriptedSpawner's ssh half for a session that
// asked for shell integration: the process it hands the helper satisfies
// LifecycleProcess, so the daemon allocates the lifecycle window and pumps the
// carrier. The far end is the test's, which is how a test plays the shell.
type orderLifecycleSSHSpawner struct {
	*scriptedSpawner
	mu     sync.Mutex
	shells []*shellSide
	// writes carries every byte a spawned PLAIN shell is sent, so a test can
	// wait for the person's keystroke to reach the far end before it decides
	// what the order must have read.
	writes chan string
}

func (s *orderLifecycleSSHSpawner) SpawnSSH(ctx context.Context, req helpersession.SSHSpawnRequest) (helpersession.Process, error) {
	proc, err := s.scriptedSpawner.SpawnSSH(ctx, req)
	if err != nil {
		return proc, err
	}
	if req.Lifecycle == nil {
		if s.writes == nil {
			return proc, nil
		}
		return &orderWriteRecordingProcess{Process: proc, writes: s.writes}, nil
	}
	helperEnd, shellEnd := net.Pipe()
	s.mu.Lock()
	s.shells = append(s.shells, &shellSide{conn: shellEnd, launch: *req.Lifecycle})
	s.mu.Unlock()
	return &orderLifecycleProcess{Process: proc, carrier: helperEnd}, nil
}

func (s *orderLifecycleSSHSpawner) theShell(t *testing.T, index int) *shellSide {
	t.Helper()
	// The scripted spawner records the request before this fixture publishes
	// the carrier. Wait for the carrier that will receive the lifecycle frame.
	var shell *shellSide
	waittest.WaitFor(t, "the lifecycle shell to publish its carrier", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.shells) <= index {
			return false
		}
		shell = s.shells[index]
		return true
	})
	return shell
}

type orderLifecycleProcess struct {
	helpersession.Process
	carrier net.Conn
}

func (p *orderLifecycleProcess) Lifecycle() io.ReadWriteCloser { return p.carrier }

type orderWriteRecordingProcess struct {
	helpersession.Process
	writes chan string
}

func (p *orderWriteRecordingProcess) Write(b []byte) (int, error) {
	select {
	case p.writes <- string(b):
	default:
	}
	return p.Process.Write(b)
}

// orderBindingStand is the product's opener over a real store: the lifecycle
// cursor lives in the same ledger as the binding it qualifies.
type orderBindingStand struct {
	opener *localHelperOpener
	db     content.ContentDB
	path   string
}

func startOrderBindingStand(t *testing.T, spawner *orderLifecycleSSHSpawner) *orderBindingStand {
	t.Helper()
	home := storagetest.IsolateWithHome(t)
	gen := fakeArtifacts{payload: syntheticPayload}.hash()
	startLocalEndpointWith(t, endpoint.Dir(home), gen, spawner, spawner.scriptedSpawner, &orderConnectionService{})

	path := filepath.Join(t.TempDir(), "content.db")
	db, err := content.Open(context.Background(), content.Config{
		Path:   path,
		Key:    make([]byte, 32),
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(nil),
	})
	if err != nil {
		t.Fatalf("content.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	productLog := log.NewSlogAdapter(discardLogger(t))
	reg := session.New(productLog, &reachPTYFactory{stub: pty.NewStub(productLog)})
	rc, err := ssh.NewReal(productLog)
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	driver := panedriver.New("test-instance", productLog)
	opener := &localHelperOpener{
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		registry: reg,
		dir:      endpoint.Dir(home),
		installed: helperlocal.Installed{
			Binary: "/nonexistent/nocx-helper", Generation: proto.GenerationID(gen),
		},
		sshTargets: rc,
		// THE PRODUCT'S COMPOSITION: a kernel for the attempt to prove itself
		// with, a clock the test moves, and the ledger for both the cursor and
		// the binding.
		kernel:           lifecyclepub.New(lifecycle.New(lifecycle.Options{})),
		paneConns:        driver,
		orderClock:       hostconntest.New(),
		orderPause:       panedriver.DefaultOpenPause,
		lifecycleCursors: db.Ledger(),
		binder:           db.Ledger(),
	}
	return &orderBindingStand{opener: opener, db: db, path: path}
}

func (s *orderBindingStand) sshConfig() session.Config {
	return session.Config{
		Kind: session.KindRemote,
		Host: "host.example",
		Remote: &ssh.ConnectConfig{
			User: "dev", Port: 22, AuthMode: "password",
			Secrets:            rememberedPassword{value: openPasswordFixturePassword},
			SecretID:           "sec:order-binding:1",
			AuthorizedEndpoint: "host.example:22",
			IntegrationMode:    "script",
			Shell:              "bash",
		},
	}
}

// claimTheOrder writes the two durable keys claimSpawn would have written for
// an open with this pane, before either channel is asked for (L7).
func (s *orderBindingStand) claimTheOrder(t *testing.T, claim, paneID string) {
	t.Helper()
	ctx := context.Background()
	for _, key := range []string{claim, claim + "-plain"} {
		if err := s.db.Ledger().CreateSession(ctx, content.Session{
			ID: key, WorkspaceID: content.DefaultWorkspaceID, PaneID: paneID,
		}); err != nil {
			t.Fatalf("claim %q: %v", key, err)
		}
	}
}

// TestAnOrderedCandidateIsBoundBeforeItsFirstFrameProvesIt is DONE WHEN item
// 1's first half: the integrated attempt proves itself, the order shows it
// with NO second spawn, and the row the frame was applied against carries the
// advanced cursor.
func TestAnOrderedCandidateIsBoundBeforeItsFirstFrameProvesIt(t *testing.T) {
	spawner := &orderLifecycleSSHSpawner{scriptedSpawner: &scriptedSpawner{}}
	stand := startOrderBindingStand(t, spawner)
	cfg := stand.sshConfig()
	cfg.PaneID = "pane-order-bind"
	claim := "spawn-order-bind"
	stand.claimTheOrder(t, claim, cfg.PaneID)

	type answer struct {
		opened transport.HostedSessionOpen
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		opened, selected, err := stand.opener.OpenHosted(context.Background(), cfg, claim)
		if !selected {
			answered <- answer{err: errors.New("this machine's opener declined its own destination")}
			return
		}
		answered <- answer{opened: opened, err: err}
	}()

	shell := spawner.theShell(t, 0)
	shell.drain()
	// THE FIRST FRAME IS THE ONE THE DEFECT DROPPED. It is applied against the
	// row the spawn wrote; without that row the lane halts here.
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	// THE PROOF IS THE SECOND. Only a prompt_ready whose frame was COMMITTED
	// may close the candidate's ready channel — that is the ordering the
	// cursor's signalReady enforces.
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})

	var got answer
	select {
	case got = <-answered:
	case <-time.After(30 * time.Second):
		t.Fatal("the open never answered after the integrated attempt spoke")
	}
	if got.err != nil {
		t.Fatalf("opening the pane: %v", got.err)
	}
	spawns := spawner.sshSpawns()
	if len(spawns) != 1 {
		t.Fatalf("%d spawns, want the integrated attempt alone — a second one means the order fell back after a frame it could not store: %+v",
			len(spawns), spawns)
	}
	if string(got.opened.Session.ID()) != spawns[0].SessionID {
		t.Fatalf("the pane was shown %q, want the integrated attempt %q",
			got.opened.Session.ID(), spawns[0].SessionID)
	}
	if got.opened.IntegrationStatus != transport.IntegrationIntegrated {
		t.Fatalf("integration status = %q, want integrated", got.opened.IntegrationStatus)
	}
	cursor, ok, err := stand.db.Ledger().LifecycleCursor(context.Background(), spawns[0].SessionID)
	if err != nil {
		t.Fatalf("LifecycleCursor: %v", err)
	}
	if !ok || cursor == 0 {
		t.Fatalf("the stored cursor is (%d, %v): the frame the order proved itself with was not committed", cursor, ok)
	}

	// The pane's own teardown ends what this test opened.
	if err := got.opened.Session.Close(); err != nil {
		t.Fatalf("closing the shown shell: %v", err)
	}
	stand.opener.paneConnections().PaneClosed(cfg.PaneID)
}

// rows reads the session table the way a later coordinator does — a second
// store over the same file — so a test never reads its own in-memory claim
// about what was written.
func (s *orderBindingStand) rows(t *testing.T) map[string]content.PendingSession {
	t.Helper()
	db, err := content.Open(context.Background(), content.Config{
		Path:   s.path,
		Key:    make([]byte, 32),
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
	})
	if err != nil {
		t.Fatalf("reopen content: %v", err)
	}
	defer func() { _ = db.Close() }()
	pending, err := db.Reconcile().Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	out := make(map[string]content.PendingSession, len(pending))
	for _, p := range pending {
		out[p.SessionID] = p
	}
	return out
}

// openOrder drives one open to its first answer, moving the injected clock
// past the pause. It answers the transport-level facts the test needs.
func openOrder(t *testing.T, stand *orderBindingStand, spawner *orderLifecycleSSHSpawner, cfg session.Config, claim string) transport.HostedSessionOpen {
	t.Helper()
	type answer struct {
		opened transport.HostedSessionOpen
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		opened, selected, err := stand.opener.OpenHosted(context.Background(), cfg, claim)
		if !selected {
			answered <- answer{err: errors.New("this machine's opener declined its own destination")}
			return
		}
		answered <- answer{opened: opened, err: err}
	}()
	waittest.WaitFor(t, "the integrated attempt to be spawned", func() bool {
		return len(spawner.sshSpawns()) == 1
	})
	clock, ok := stand.opener.orderClock.(*hostconntest.Clock)
	if !ok {
		t.Fatalf("the stand's order clock is %T", stand.opener.orderClock)
	}
	clock.Advance(panedriver.DefaultOpenPause)
	var got answer
	select {
	case got = <-answered:
	case <-time.After(30 * time.Second):
		t.Fatal("the open never answered after the pause")
	}
	if got.err != nil {
		t.Fatalf("opening the pane: %v", got.err)
	}
	// THE TRANSPORT'S ACCEPTANCE, exactly as openInto runs it: the answer is
	// committed and the shell's machinery exists, so the first-bind barrier is
	// opened and a later proof may swap. Without this call the order is still
	// waiting for a bind that only the transport can confirm.
	if got.opened.AcceptFirst != nil {
		if err := got.opened.AcceptFirst(); err != nil {
			t.Fatalf("accepting the first shown shell: %v", err)
		}
	}
	return got.opened
}

// TestAProvedIntegratedShellQuietlyTakesThePaneFromThePlainOne is DONE WHEN
// item 1's swap half: a plain shell shown after the pause is replaced by the
// integrated attempt that proved itself afterwards, with no second spawn, one
// transaction moving the pane, and the replaced row left for teardown.
func TestAProvedIntegratedShellQuietlyTakesThePaneFromThePlainOne(t *testing.T) {
	spawner := &orderLifecycleSSHSpawner{scriptedSpawner: &scriptedSpawner{}}
	stand := startOrderBindingStand(t, spawner)
	cfg := stand.sshConfig()
	cfg.PaneID = "pane-order-swap"
	claim := "spawn-order-swap"
	stand.claimTheOrder(t, claim, cfg.PaneID)

	driver := stand.opener.paneConnections()
	var snapMu sync.Mutex
	var snapshots []panedriver.Snapshot
	driver.SetPublisher(func(s panedriver.Snapshot) {
		snapMu.Lock()
		snapshots = append(snapshots, s)
		snapMu.Unlock()
	})

	plain := openOrder(t, stand, spawner, cfg, claim)
	spawns := spawner.sshSpawns()
	if len(spawns) != 2 {
		t.Fatalf("%d spawns, want the integrated attempt and the plain shell", len(spawns))
	}
	plainSID := string(plain.Session.ID())
	if plainSID != spawns[1].SessionID {
		t.Fatalf("the pane was shown %q, want the plain shell %q", plainSID, spawns[1].SessionID)
	}
	// THE TRANSPORT'S OWN RECORD STEP, exactly as recordHostedBinding runs it:
	// the shown shell's row carries the pane before a person can type.
	zero := uint64(0)
	if err := stand.db.Ledger().BindSpawnedSession(context.Background(), content.Session{
		ID: plainSID, WorkspaceID: content.DefaultWorkspaceID, PaneID: cfg.PaneID, LifecycleApplied: &zero,
	}, claim+"-plain"); err != nil {
		t.Fatalf("recording the plain binding: %v", err)
	}

	integratedSID := spawns[0].SessionID
	shell := spawner.theShell(t, 0)
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})

	waittest.WaitFor(t, "the pane to be told it moved to the proved shell", func() bool {
		snapMu.Lock()
		defer snapMu.Unlock()
		for _, s := range snapshots {
			if s.PaneID == cfg.PaneID && s.SessionID == integratedSID &&
				s.Attempt == (panedriver.Attempt{Shown: panedriver.ShownIntegrated, Candidate: panedriver.CandidateNone}) {
				return true
			}
		}
		return false
	})

	rows := stand.rows(t)
	if got := rows[integratedSID].PaneID; got != cfg.PaneID {
		t.Fatalf("the proved shell records pane %q, want %q", got, cfg.PaneID)
	}
	if got := rows[plainSID].PaneID; got != "" {
		t.Fatalf("the replaced plain shell still records pane %q", got)
	}
	// THE SWAP LEFT THE PLAIN SHELL AS A CLEANUP ROW, not as the pane's shell:
	// its teardown removes the row after confirming the far side ended it,
	// and the proved shell is the one this backend holds under the pane.
	waittest.WaitFor(t, "the replaced plain shell to be ended", func() bool {
		_, err := stand.opener.registry.Get(session.ID(plainSID))
		return err != nil
	})
	if _, err := stand.opener.registry.Get(session.ID(integratedSID)); err != nil {
		t.Fatalf("the proved shell this pane shows is not held: %v", err)
	}
	waittest.WaitFor(t, "the replaced plain shell's restore key to be removed", func() bool {
		_, ok := stand.rows(t)[plainSID]
		return !ok
	})

	_ = plain.Session.Close()
	if sess, err := stand.opener.registry.Get(session.ID(integratedSID)); err == nil {
		_ = sess.Close()
	}
	driver.PaneClosed(cfg.PaneID)
}

// The plain shell keeps the pane until the person presses Switch to blocks.
// The press binds the already-proved session and ends the shown plain shell.
func TestSwitchToBlocksKeepsTheProvedSessionAndMovesItsBinding(t *testing.T) {
	spawner := &orderLifecycleSSHSpawner{scriptedSpawner: &scriptedSpawner{}, writes: make(chan string, 4)}
	stand := startOrderBindingStand(t, spawner)
	cfg := stand.sshConfig()
	cfg.PaneID = "pane-order-typed"
	claim := "spawn-order-typed"
	stand.claimTheOrder(t, claim, cfg.PaneID)

	driver := stand.opener.paneConnections()
	var snapMu sync.Mutex
	var snapshots []panedriver.Snapshot
	driver.SetPublisher(func(s panedriver.Snapshot) {
		snapMu.Lock()
		snapshots = append(snapshots, s)
		snapMu.Unlock()
	})

	plain := openOrder(t, stand, spawner, cfg, claim)
	connectionID, bound := driver.ConnectionID(cfg.PaneID)
	if !bound {
		t.Fatal("the plain shell has no connection binding")
	}
	client, _, connectErr := stand.opener.connect(context.Background())
	if connectErr != nil {
		t.Fatalf("getting the helper that holds the plain shell: %v", connectErr)
	}
	driver.ApplyFrom(client.InstanceID(), proto.ConnectionStateEvent{
		ConnectionID: connectionID, Seq: 1, State: proto.ConnectionConnected, PlainShells: 1,
	})
	plainSID := string(plain.Session.ID())
	zero := uint64(0)
	if err := stand.db.Ledger().BindSpawnedSession(context.Background(), content.Session{
		ID: plainSID, WorkspaceID: content.DefaultWorkspaceID, PaneID: cfg.PaneID, LifecycleApplied: &zero,
	}, claim+"-plain"); err != nil {
		t.Fatalf("recording the plain binding: %v", err)
	}
	if _, err := plain.Session.Write([]byte("x")); err != nil {
		t.Fatalf("typing into the plain shell: %v", err)
	}
	select {
	case <-spawner.writes:
	case <-time.After(5 * time.Second):
		t.Fatal("the plain shell never received the keystroke")
	}

	shell := spawner.theShell(t, 0)
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})

	var ready panedriver.Snapshot
	waittest.WaitFor(t, "the head to say the proved candidate is ready behind the typed shell", func() bool {
		snapMu.Lock()
		defer snapMu.Unlock()
		for _, s := range snapshots {
			if s.PaneID == cfg.PaneID && s.SessionID == plainSID && s.Reconnect != nil &&
				s.Attempt == (panedriver.Attempt{Shown: panedriver.ShownPlain, Candidate: panedriver.CandidateReady}) {
				ready = s
				return true
			}
		}
		return false
	})
	rows := stand.rows(t)
	if got := rows[plainSID].PaneID; got != cfg.PaneID {
		t.Fatalf("the typed plain shell no longer records the pane: %q", got)
	}
	integratedSID := spawner.sshSpawns()[0].SessionID
	if got := rows[integratedSID].PaneID; got != "" {
		t.Fatalf("the proved candidate took pane %q although the person had typed", got)
	}

	if err := driver.RequestReopen(context.Background(), cfg.PaneID, ready.ConnectionEpoch); err != nil {
		t.Fatalf("pressing Switch to blocks: %v", err)
	}
	waittest.WaitFor(t, "the pane to move to the session that proved integration", func() bool {
		return stand.rows(t)[integratedSID].PaneID == cfg.PaneID
	})
	waittest.WaitFor(t, "the replaced plain shell to end", func() bool {
		_, err := stand.opener.registry.Get(session.ID(plainSID))
		return err != nil
	})
	if count := len(spawner.sshSpawns()); count != 2 {
		t.Fatalf("Switch to blocks spawned another shell: %d total spawns", count)
	}
	integrated, err := stand.opener.registry.Get(session.ID(integratedSID))
	if err != nil {
		t.Fatalf("the pane lost its proved shell: %v", err)
	}
	_ = integrated.Close()
	driver.PaneClosed(cfg.PaneID)
}

// TestACancelledOrderClosesItsHiddenCandidateAndRemovesTheRow is the teardown
// half of DONE WHEN item 1: an open cancelled while its integrated attempt is
// in flight leaves no hidden shell and no restore row behind.
func TestACancelledOrderClosesItsHiddenCandidateAndRemovesTheRow(t *testing.T) {
	spawner := &orderLifecycleSSHSpawner{scriptedSpawner: &scriptedSpawner{}}
	stand := startOrderBindingStand(t, spawner)
	cfg := stand.sshConfig()
	cfg.PaneID = "pane-order-cancel"
	claim := "spawn-order-cancel"
	stand.claimTheOrder(t, claim, cfg.PaneID)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := stand.opener.OpenHosted(ctx, cfg, claim)
		done <- err
	}()
	waittest.WaitFor(t, "the integrated attempt to be spawned", func() bool {
		return len(spawner.sshSpawns()) == 1
	})
	integratedSID := spawner.sshSpawns()[0].SessionID
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a cancelled open answered success")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the cancelled open never answered")
	}
	waittest.WaitFor(t, "the hidden candidate to be ended", func() bool {
		_, err := stand.opener.registry.Get(session.ID(integratedSID))
		return err != nil
	})
	waittest.WaitFor(t, "the hidden candidate's restore key to be removed", func() bool {
		_, ok := stand.rows(t)[integratedSID]
		return !ok
	})
}

// TestLateProofWaitsForPlainOpenCommit is the first-bind barrier (design §5.2;
// nocx-oalo1.8.8). A proof that lands while the plain shell the order answered
// with is still waiting for its open to be committed must not move the pane:
// the transport has not installed the proved shell's machinery yet, and the
// plain shell is the one the open is about to return.
func TestLateProofWaitsForPlainOpenCommit(t *testing.T) {
	spawner := &orderLifecycleSSHSpawner{scriptedSpawner: &scriptedSpawner{}}
	stand := startOrderBindingStand(t, spawner)
	cfg := stand.sshConfig()
	cfg.PaneID = "pane-order-late-proof"
	claim := "spawn-order-late-proof"
	stand.claimTheOrder(t, claim, cfg.PaneID)

	driver := stand.opener.paneConnections()
	var snapMu sync.Mutex
	var snapshots []panedriver.Snapshot
	driver.SetPublisher(func(s panedriver.Snapshot) {
		snapMu.Lock()
		snapshots = append(snapshots, s)
		snapMu.Unlock()
	})

	type answer struct {
		opened transport.HostedSessionOpen
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		opened, selected, err := stand.opener.OpenHosted(context.Background(), cfg, claim)
		if !selected {
			answered <- answer{err: errors.New("this machine's opener declined its own destination")}
			return
		}
		answered <- answer{opened: opened, err: err}
	}()
	waittest.WaitFor(t, "the integrated attempt to be spawned", func() bool {
		return len(spawner.sshSpawns()) == 1
	})
	clock, ok := stand.opener.orderClock.(*hostconntest.Clock)
	if !ok {
		t.Fatalf("the order's clock is %T", stand.opener.orderClock)
	}
	clock.Advance(panedriver.DefaultOpenPause)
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
	integratedSID := spawner.sshSpawns()[0].SessionID
	boundConn, boundGen, bound := lastBinding(snapshots, &snapMu, cfg.PaneID)
	if !bound {
		t.Fatal("the open bound no connection the driver observed")
	}
	// THE TRANSPORT'S OWN RECORD STEP, exactly as recordHostedBinding runs it:
	// the shown shell's row carries the pane before the order may move it.
	zero := uint64(0)
	if err := stand.db.Ledger().BindSpawnedSession(context.Background(), content.Session{
		ID: plainSID, WorkspaceID: content.DefaultWorkspaceID, PaneID: cfg.PaneID, LifecycleApplied: &zero,
	}, claim+"-plain"); err != nil {
		t.Fatalf("recording the plain binding: %v", err)
	}

	// THE FIRST WINNER IS HIDDEN UNTIL THE OPEN IS ACCEPTED. A client asking
	// what is alive cannot see it, and the driver still shows it because the
	// adoption is what the answer carries — the publication is the separate
	// act.
	if pub, ok := got.opened.Session.(interface{ Published() bool }); ok && pub.Published() {
		t.Fatal("the first shown shell was published before its open was accepted")
	}
	if current, ok := driver.CurrentSession(cfg.PaneID, boundConn, boundGen); ok && current != plainSID {
		t.Fatalf("the pane shows %q before the first bind is accepted, want the plain shell %q", current, plainSID)
	}

	// THE PROOF ARRIVES WHILE THE BIND IS STILL IN FLIGHT.
	shell := spawner.theShell(t, 0)
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})
	// Wait on the observable the proof produces: its frame committed. That is
	// the instant after which a barrier-less order would have swapped.
	waittest.WaitFor(t, "the proof to be committed", func() bool {
		cursor, ok, err := stand.db.Ledger().LifecycleCursor(context.Background(), integratedSID)
		return err == nil && ok && cursor > 0
	})
	if pub, ok := got.opened.Session.(interface{ Published() bool }); ok && pub.Published() {
		t.Fatal("the first shown shell was published by a proof that landed before its open was accepted")
	}
	snapMu.Lock()
	for _, s := range snapshots {
		if s.PaneID == cfg.PaneID && s.SessionID == integratedSID {
			snapMu.Unlock()
			t.Fatalf("the pane moved to the proved shell before the first bind was accepted: %+v", s.Attempt)
		}
	}
	snapMu.Unlock()

	// ACCEPTING THE OPEN RELEASES THE BARRIER, and only then does the quiet
	// swap happen.
	if got.opened.AcceptFirst == nil {
		t.Fatal("the first shown shell carries no acceptance: the transport can never open the barrier")
	}
	if err := got.opened.AcceptFirst(); err != nil {
		t.Fatalf("accepting the first shown shell: %v", err)
	}
	if pub, ok := got.opened.Session.(interface{ Published() bool }); ok && !pub.Published() {
		t.Fatal("the accepted first shell is still hidden from client-facing surfaces")
	}
	waittest.WaitFor(t, "the pane to be told it moved to the proved shell", func() bool {
		snapMu.Lock()
		defer snapMu.Unlock()
		for _, s := range snapshots {
			if s.PaneID == cfg.PaneID && s.SessionID == integratedSID &&
				s.Attempt == (panedriver.Attempt{Shown: panedriver.ShownIntegrated, Candidate: panedriver.CandidateNone}) {
				return true
			}
		}
		return false
	})
	if current, ok := driver.CurrentSession(cfg.PaneID, boundConn, boundGen); ok && current != integratedSID {
		t.Fatalf("the pane shows %q after the swap, want %q", current, integratedSID)
	}

	_ = got.opened.Session.Close()
	if sess, err := stand.opener.registry.Get(session.ID(integratedSID)); err == nil {
		_ = sess.Close()
	}
	driver.PaneClosed(cfg.PaneID)
}

// failingSwapBinder refuses only the quiet swap's transaction; every other
// ledger call is the real store.
type failingSwapBinder struct {
	content.LedgerRepository
}

func (failingSwapBinder) SwapSessionPane(context.Context, string, string, string) error {
	return errors.New("the store refused the pane move")
}

// TestQuietSwapBinderRefusalKeepsRecoverySID is the store's arm of the quiet
// swap's fence (design §5.2; nocx-oalo1.8.8): a transaction that refused leaves
// the pane on the shell it has, keeps that shell's recovery reference, and
// closes the proved candidate instead of publishing a shell the pane does not
// own.
func TestQuietSwapBinderRefusalKeepsRecoverySID(t *testing.T) {
	spawner := &orderLifecycleSSHSpawner{scriptedSpawner: &scriptedSpawner{}}
	stand := startOrderBindingStand(t, spawner)
	stand.opener.binder = failingSwapBinder{stand.db.Ledger()}
	cfg := stand.sshConfig()
	cfg.PaneID = "pane-order-refused-swap"
	claim := "spawn-order-refused-swap"
	stand.claimTheOrder(t, claim, cfg.PaneID)

	driver := stand.opener.paneConnections()
	var snapMu sync.Mutex
	var snapshots []panedriver.Snapshot
	driver.SetPublisher(func(s panedriver.Snapshot) {
		snapMu.Lock()
		snapshots = append(snapshots, s)
		snapMu.Unlock()
	})
	plain := openOrder(t, stand, spawner, cfg, claim)
	plainSID := string(plain.Session.ID())
	integratedSID := spawner.sshSpawns()[0].SessionID
	boundConn, boundGen, bound := lastBinding(snapshots, &snapMu, cfg.PaneID)
	if !bound {
		t.Fatal("the open bound no connection the driver observed")
	}
	zero := uint64(0)
	if err := stand.db.Ledger().BindSpawnedSession(context.Background(), content.Session{
		ID: plainSID, WorkspaceID: content.DefaultWorkspaceID, PaneID: cfg.PaneID, LifecycleApplied: &zero,
	}, claim+"-plain"); err != nil {
		t.Fatalf("recording the plain binding: %v", err)
	}

	shell := spawner.theShell(t, 0)
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindPromptReady, PromptReady: &lifecycle.PromptReady{}})

	// THE PROVED CANDIDATE IS CLOSED BY THE ORDER THAT COULD NOT PUBLISH IT.
	waittest.WaitFor(t, "the proved candidate to be closed after the refused move", func() bool {
		_, err := stand.opener.registry.Get(session.ID(integratedSID))
		return err != nil
	})
	// AND THE PANE STILL HAS THE SHELL IT SHOWED: one session, the plain one,
	// and the recovery reference still names it.
	if current, ok := driver.CurrentSession(cfg.PaneID, boundConn, boundGen); ok && current != plainSID {
		t.Fatalf("the pane moved to %q after a refused store transaction, want %q", current, plainSID)
	}
	// THE END AND THE ROW ARE TWO STEPS OF ONE CLOSE (ALX-2176): the registry
	// is asked to end the shell first, and its restore key is removed after
	// the far side confirms. A single read between them sees a row whose shell
	// is already gone.
	waittest.WaitFor(t, "the refused candidate's restore row to be removed", func() bool {
		_, ok := stand.rows(t)[integratedSID]
		return !ok
	})
	rows := stand.rows(t)
	if got := rows[plainSID].PaneID; got != cfg.PaneID {
		t.Fatalf("the plain shell no longer records the pane: %q", got)
	}

	_ = plain.Session.Close()
	driver.PaneClosed(cfg.PaneID)
}

// lastBinding reads the newest observation for a pane, which is where the
// binding an open made is named. The lock is the test's own recorder.
func lastBinding(snapshots []panedriver.Snapshot, mu *sync.Mutex, paneID string) (string, uint64, bool) {
	mu.Lock()
	defer mu.Unlock()
	for i := len(snapshots) - 1; i >= 0; i-- {
		s := snapshots[i]
		if s.PaneID == paneID && s.ConnectionID != "" && s.Generation != 0 {
			return s.ConnectionID, s.Generation, true
		}
	}
	return "", 0, false
}
