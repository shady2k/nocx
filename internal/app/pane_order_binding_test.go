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
}

func (s *orderLifecycleSSHSpawner) SpawnSSH(ctx context.Context, req helpersession.SSHSpawnRequest) (helpersession.Process, error) {
	proc, err := s.scriptedSpawner.SpawnSSH(ctx, req)
	if err != nil || req.Lifecycle == nil {
		return proc, err
	}
	helperEnd, shellEnd := net.Pipe()
	s.mu.Lock()
	s.shells = append(s.shells, &shellSide{conn: shellEnd, launch: *req.Lifecycle})
	s.mu.Unlock()
	return &orderLifecycleProcess{Process: proc, carrier: helperEnd}, nil
}

func (s *orderLifecycleSSHSpawner) theShell(t *testing.T, index int) *shellSide {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.shells) <= index {
		t.Fatalf("%d lifecycle shells were spawned, want one at index %d", len(s.shells), index)
	}
	return s.shells[index]
}

type orderLifecycleProcess struct {
	helpersession.Process
	carrier net.Conn
}

func (p *orderLifecycleProcess) Lifecycle() io.ReadWriteCloser { return p.carrier }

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

	waittest.WaitFor(t, "the integrated attempt to be spawned", func() bool {
		return len(spawner.sshSpawns()) == 1
	})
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
