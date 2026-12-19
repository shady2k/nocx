//go:build nocx_local_ssh

package app

// THE RECONNECTION'S FAULT HARNESS (nocx-oalo1.7.4, ALX-2115, ALX-2116).
//
// WHAT A PERSON CAN DO THAT THEY COULD NOT BEFORE, and what these tests watch:
//   1. C16 through the shipped ReconnectPane + panedriver path: when the far
//      helper's inventory cannot be reached (blackholed link), the pane is told
//      ShellFailed(..., retryable=true), panedriver schedules an automatic retry,
//      zero duplicate shells are spawned, and once the link returns the automatic
//      retry reattaches the original session ID with newShell=false.
//   2. Q5 + C7 under an injected clock (hostconntest.New(), zero sleeps): a live
//      SSH transport managed by the real sshconn.Carrier + hostconn.Supervisor
//      goes through SilenceEstablished (confirmed HeldChunks() > 0) -> Reboot,
//      auto-reconnects within <= 60 s of simulated time, triggers panedriver ->
//      WSServer.ReconnectPane unaided, and returns the exact same live helper
//      shell (same ID, same PID, same startedAt, newShell=false, 0 duplicates).
//   3. C7 confirmed absence through ReconnectPane: when the helper genuinely
//      ended the shell, ReconnectPane opens a replacement with a new session ID
//      and newShell=true (drawing the new-shell divider).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/helper/sshconn"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/sshtest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

// faultHostedOpener bridges WSServer's HelperSessionOpener to the test's
// hostedShellRegistry and panedriver.Driver so `open` and `ReconnectPane` run
// through the exact production admission + binding + adopt seam.
type faultHostedOpener struct {
	reg     *helperRegistry
	driver  *panedriver.Driver
	binding sshPaneBinding
	cwd     string
}

func (o *faultHostedOpener) OpenHosted(ctx context.Context, cfg session.Config, _ string) (transport.HostedSessionOpen, bool, error) {
	if cfg.Cwd == "" {
		cfg.Cwd = o.cwd
	}
	if cfg.Remote == nil {
		cfg.Remote = helperConnection("u")
	}
	generation := o.driver.Bind(cfg.PaneID, o.binding.connectionID)
	transport.BindPaneConnection(ctx, generation)
	ctx = context.WithValue(ctx, sshPaneBindingKey{}, o.binding)
	opened, selected, err := o.reg.OpenHosted(ctx, cfg, "")
	if err != nil || !selected {
		return opened, selected, err
	}
	o.driver.AdoptSession(cfg.PaneID, o.binding.connectionID, string(opened.Session.ID()), "instance-1", generation)
	return opened, true, nil
}

// bindingReattacher wraps the shipped paneShellReattacher and uses the same
// driver fence as the production bind, without asking a second helper to
// name the fixture's SSH connection.
type bindingReattacher struct {
	inner        *paneShellReattacher
	driver       *panedriver.Driver
	binding      sshPaneBinding
	afterReset   func(context.Context) error
	afterReadopt func(context.Context, session.Session) error
}

func (b *bindingReattacher) ReattachPaneShell(ctx context.Context, spec transport.OpenSpec, cfg session.Config) (transport.PaneShellReattach, bool, error) {
	lifetime := b.driver.PaneLifetime(cfg.PaneID)
	ctx = context.WithValue(ctx, sshPaneBindingKey{}, b.binding)
	if reset := spec.ResetRemoteBridge; reset != nil && b.afterReset != nil {
		spec.ResetRemoteBridge = func(ctx context.Context, drop func()) error {
			if err := reset(ctx, drop); err != nil {
				return err
			}
			return b.afterReset(ctx)
		}
	}
	taken, took, err := b.inner.ReattachPaneShell(ctx, spec, cfg)
	if err != nil || !took {
		return taken, took, err
	}
	if b.afterReadopt != nil {
		if err := b.afterReadopt(ctx, taken.Session); err != nil {
			return taken, took, err
		}
	}
	select {
	case <-taken.Session.Done():
		return taken, true, nil
	default:
	}
	gen, bindErr := b.driver.RebindReadopt("", cfg.PaneID, b.binding.connectionID, string(taken.Session.ID()), lifetime, false)
	if bindErr != nil {
		// Production leaves the readopt alive even when its binding is refused.
		return taken, true, nil
	}
	transport.BindPaneConnection(ctx, gen)
	b.driver.AdoptSession(cfg.PaneID, b.binding.connectionID, string(taken.Session.ID()), "instance-1", gen)
	return taken, true, nil
}

func (b *bindingReattacher) CapturePaneShellEnd(ref transport.PaneShellRef) transport.PaneShellEnd {
	return b.inner.CapturePaneShellEnd(ref)
}

// faultProfileResolver returns a fixed SSH target for the test profile so
// WSServer's open and ReconnectPane resolve the same destination.
type faultProfileResolver struct {
	moved atomic.Bool
}

func (r *faultProfileResolver) Resolve(string) (string, *ssh.ConnectConfig, error) {
	if r.moved.Load() {
		return "moved.example", &ssh.ConnectConfig{User: "u"}, nil
	}
	return "host.example", &ssh.ConnectConfig{User: "u"}, nil
}

type paneOpenedWire struct {
	PaneID     string `json:"paneId"`
	Generation uint64 `json:"generation"`
	NewShell   bool   `json:"newShell"`
	Open       struct {
		SessionID string `json:"sessionId"`
	} `json:"open"`
}

// faultWSStand holds one coordinator, one helper daemon behind a FaultProxy,
// a real panedriver.Driver, a real transport.WSServer wired with ReconnectPane
// and paneShellReattacher, and a live WebSocket client watching pane.opened.
type faultWSStand struct {
	coord         *coordinator
	svc           *helpersession.Service
	proxy         *sshtest.FaultProxy
	spawner       *scriptedSpawner
	driver        *panedriver.Driver
	ws            *transport.WSServer
	conn          *websocket.Conn
	reattacher    *paneShellReattacher
	wired         *bindingReattacher
	paneID        string
	connID        string
	binding       string
	pending       content.PendingSession
	resolver      *faultProfileResolver
	raised        *recordedRaises
	otherInstance *atomic.Bool

	snapMu    sync.Mutex
	snapshots []panedriver.Snapshot

	openedCh     chan paneOpenedWire
	replies      chan wsRPCResult
	closeReplies chan wsRPCResult
	exits        atomic.Int32
}

func newFaultWSStand(t *testing.T, connID string, reattachTimeout time.Duration) *faultWSStand {
	t.Helper()
	return newFaultWSStandWithReset(t, connID, reattachTimeout, nil, nil, false)
}

func newFaultWSStandWithReset(t *testing.T, connID string, reattachTimeout time.Duration, afterReset func(context.Context) error, helperSpawner helpersession.Spawner, cutFirstReadopt bool, wrap ...func(*helpersession.Service) host.Service) *faultWSStand {
	t.Helper()
	spawner := &scriptedSpawner{}
	if helperSpawner == nil {
		helperSpawner = spawner
	}
	svc := helpersession.New(helpersession.Options{
		Generation: proto.GenerationID(syntheticArtifactHash),
		Spawner:    helperSpawner,
		Log:        discardLogger(t),
	})
	t.Cleanup(svc.Close)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for helper end: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	proxy := sshtest.NewFaultProxy(t, ln.Addr().String())

	var otherInstance atomic.Bool
	empty := helpersession.New(helpersession.Options{
		Generation: proto.GenerationID(syntheticArtifactHash),
		Spawner:    helperSpawner,
		Log:        discardLogger(t),
	})
	t.Cleanup(empty.Close)
	provider := &fakeLaneProvider{owner: t.Name(), peer: relayedHelperPeer(t, ln, proxy.Addr(), func() (*helpersession.Service, string) {
		if otherInstance.Load() {
			return empty, "instance-2"
		}
		return svc, "instance-1"
	}, wrap...)}
	first := newCoordinatorWithoutFar(t, provider)
	binding := serveFarShellConnection(t, first.reg, provider, proto.SSHDestination{Host: "host.example", Port: 22, User: "u"}, connID)
	driver := panedriver.New("fault-harness", log.NewSlogAdapter(discardLogger(t)))
	opener := &faultHostedOpener{
		reg:     first.reg,
		driver:  driver,
		binding: binding,
		cwd:     t.TempDir(),
	}

	db, err := content.Open(context.Background(), content.Config{
		Path: filepath.Join(t.TempDir(), "layout.db"), Key: make([]byte, 32),
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(discardLogger(t)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	resolver := &faultProfileResolver{}
	raised := &recordedRaises{}
	ws := newSSHTestWSServer(log.NewSlogAdapter(discardLogger(t)), first.sess, resolver,
		transport.WithContentDB(db),
		transport.WithPaneAdmissions(&agentApprovalService{farToolSockets: first.reg}),
		transport.WithHelperSessionOpener(opener),
		transport.WithNotifyRaiser(raised),
		transport.WithPaneConnectionPolicy(driver),
	)
	reattacher := &paneShellReattacher{
		registry: first.reg,
		pass: &readoptPass{
			registry: first.reg, adopter: ws, publishScreen: ws.PublishScreenFrame,
		},
		timeout: reattachTimeout,
	}
	wiredReattacher := &bindingReattacher{inner: reattacher, driver: driver, binding: binding, afterReset: afterReset}
	if cutFirstReadopt {
		var cut atomic.Bool
		wiredReattacher.afterReadopt = func(ctx context.Context, sess session.Session) error {
			if cut.CompareAndSwap(false, true) {
				proxy.Cut()
				select {
				case <-sess.Done():
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
	}
	ws.SetPaneShellReattacher(wiredReattacher)

	stand := &faultWSStand{
		coord:         first,
		svc:           svc,
		proxy:         proxy,
		spawner:       spawner,
		driver:        driver,
		ws:            ws,
		reattacher:    reattacher,
		wired:         wiredReattacher,
		resolver:      resolver,
		raised:        raised,
		paneID:        "0190d3a0-1c2b-7def-8abc-012345678902",
		connID:        connID,
		otherInstance: &otherInstance,
		openedCh:      make(chan paneOpenedWire, 16),
		replies:       make(chan wsRPCResult, 4),
		closeReplies:  make(chan wsRPCResult, 4),
	}

	driver.SetPublisher(func(s panedriver.Snapshot) {
		stand.snapMu.Lock()
		stand.snapshots = append(stand.snapshots, s)
		stand.snapMu.Unlock()
		ws.PublishPaneConnection(paneConnectionWire(s))
	})
	driver.SetAction(func(ctx context.Context, paneID string, binding uint64) error {
		err := ws.ReconnectPane(ctx, paneID, binding)
		if err != nil {
			t.Logf("ReconnectPane(%s, gen=%d) -> %v", paneID, binding, err)
		}
		return err
	})

	if err := ws.Start(context.Background()); err != nil {
		t.Fatalf("start transport: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })

	conn := dialTraceWSServer(t, ws)
	stand.conn = conn

	// Seed an initial connected transport observation so AdoptSession binds
	// cleanly on the driver before the pane opens.
	driver.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: connID,
		Seq:          1,
		Generation:   1,
		State:        proto.ConnectionConnected,
	})

	seed := callAppWS(t, conn, "workspaces.create", map[string]any{
		"id": "0198f2b0-0000-7000-8000-000000000001", "name": "test", "position": 0,
		"firstTab":  map[string]any{"id": "0198f2b0-0000-7000-8000-000000000011", "position": 0, "layout": "row"},
		"firstPane": map[string]any{"id": stand.paneID, "cwd": "/", "kind": "local", "sizeShare": 1},
	}, 9)
	if seed.Error != nil {
		t.Fatalf("create layout: %+v", seed.Error)
	}

	// Open the helper-hosted shell through the real WebSocket `open` RPC so
	// WSServer records the pane's reconnectShell reference and bindingGeneration.
	resp := callAppWS(t, conn, "open", map[string]any{
		"kind": "ssh", "profileId": "profile-1", "paneId": stand.paneID, "cols": 80, "rows": 24,
	}, 1)
	if resp.Error != nil {
		t.Fatalf("initial WS open failed: %+v", resp.Error)
	}
	var openRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(resp.Result, &openRes); err != nil || openRes.SessionID == "" {
		t.Fatalf("decode open result %s: %v", resp.Result, err)
	}
	stand.binding = openRes.SessionID
	stand.pending = content.PendingSession{
		SessionID:  openRes.SessionID,
		Host:       "host.example",
		Account:    "u",
		Generation: syntheticArtifactHash,
		PaneID:     stand.paneID,
		ProfileID:  "profile-1",
	}

	// Drain WebSocket notifications in the background and forward pane.opened.
	go func() {
		for {
			msgType, raw, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			if msgType != websocket.TextMessage {
				continue
			}
			var env struct {
				Method string         `json:"method"`
				Params paneOpenedWire `json:"params"`
			}
			if json.Unmarshal(raw, &env) == nil && env.Method == "pane.opened" && env.Params.PaneID == stand.paneID {
				stand.openedCh <- env.Params
			}
			if env.Method == "exit" {
				stand.exits.Add(1)
			}
			var reply wsRPCResult
			if json.Unmarshal(raw, &reply) == nil {
				switch reply.ID {
				case 2:
					stand.replies <- reply
				case 12:
					stand.closeReplies <- reply
				}
			}
		}
	}()

	return stand
}

type heldCloseAnswer struct {
	*helpersession.Service
	entered chan struct{}
	release chan struct{}
	calls   *atomic.Int32
}

func (s *heldCloseAnswer) Call(ctx context.Context, op string, params json.RawMessage) (any, error) {
	result, err := s.Service.Call(ctx, op, params)
	if op == proto.OpCloseSession && s.calls.Add(1) == 1 && s.entered != nil {
		close(s.entered)
		<-s.release
	}
	return result, err
}

func TestClosePaneDoesNotBreakInFlightCloseAnswer(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		layoutFirst bool
		lost        bool
	}{
		{name: "session close first"},
		{name: "layout close first", layoutFirst: true},
		{name: "disconnect before the answer", lost: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			allowAnswer := func() { releaseOnce.Do(func() { close(release) }) }
			defer allowAnswer()
			var calls atomic.Int32
			stand := newFaultWSStandWithReset(t, "close-answer", 10*time.Second, nil,
				helpersession.NewLocalSpawner(discardLogger(t), helpersession.Shell{Path: "/bin/sh", Args: []string{"-i"}}, ""),
				false, func(svc *helpersession.Service) host.Service {
					return &heldCloseAnswer{Service: svc, entered: entered, release: release, calls: &calls}
				})
			control := dialTraceWSServer(t, stand.ws)
			defer func() { _ = control.Close() }()
			lifetime := stand.driver.PaneLifetime(stand.paneID)
			if scenario.layoutFirst {
				stand.closeLayoutPane(t, control)
			} else {
				stand.requestClose(t)
			}
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("helper never reached the held answer")
			}
			if scenario.layoutFirst {
				stand.requestClose(t)
			} else {
				stand.closeLayoutPane(t, control)
			}
			waittest.WaitFor(t, "layout close unbinds the pane", func() bool {
				return stand.driver.PaneLifetime(stand.paneID) != lifetime
			})
			// The helper already ended the shell while its response is held.
			if _, exists := shellOnHost(t, stand.svc, stand.binding); exists {
				t.Fatal("helper kept the closed shell")
			}
			carrier := stand.reattacher.carrierFor(session.ID(stand.binding))
			if carrier == nil {
				t.Fatal("layout close released the carrier before the helper answered")
			}
			if scenario.lost {
				stand.proxy.Cut()
			}
			allowAnswer()
			select {
			case reply := <-stand.closeReplies:
				if scenario.lost {
					if reply.Error == nil || reply.Error.Code != -32603 {
						t.Fatalf("lost answer was not reported as unconfirmed: %+v", reply)
					}
				} else if reply.Error != nil {
					t.Fatalf("close failed after helper ended the shell: %+v", reply.Error)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no result for close")
			}
			if calls.Load() != 1 {
				t.Fatalf("close requests: got %d, want 1", calls.Load())
			}
			waittest.WaitFor(t, "close releases the carrier", func() bool {
				return stand.reattacher.carrierFor(session.ID(stand.binding)) == nil
			})
		})
	}
}

func (s *faultWSStand) requestClose(t *testing.T) {
	t.Helper()
	if err := s.conn.WriteJSON(map[string]any{
		"jsonrpc": "2.0", "id": 12, "method": "close",
		"params": map[string]any{"sessionId": s.binding},
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *faultWSStand) closeLayoutPane(t *testing.T, control *websocket.Conn) {
	t.Helper()
	reply := callAppWS(t, control, "panes.close", map[string]any{"id": s.paneID, "replacement": map[string]any{
		"tabId": "0198f2b0-0000-7000-8000-000000000013", "paneId": "0198f2b0-0000-7000-8000-000000000023", "cwd": "/",
	}}, 11)
	if reply.Error != nil {
		t.Fatalf("close pane: %+v", reply.Error)
	}
}

func TestClosePaneDuringSoftReconnectEndsRemoteCommand(t *testing.T) {
	closeDuringSoftReconnect(t, (*faultWSStand).closeLayoutPane)
}

func TestCloseTabDuringSoftReconnectEndsRemoteCommand(t *testing.T) {
	closeDuringSoftReconnect(t, func(s *faultWSStand, t *testing.T, control *websocket.Conn) {
		if reply := callAppWS(t, control, "tabs.close", faultTabCloseParams(), 11); reply.Error != nil {
			t.Fatalf("close tab: %+v", reply.Error)
		}
	})
}

func closeDuringSoftReconnect(t *testing.T, closeLayout func(*faultWSStand, *testing.T, *websocket.Conn)) {
	t.Helper()
	gate := make(chan struct{})
	var calls atomic.Int32
	stand := newFaultWSStandWithReset(t, "close-during-reset", 10*time.Second, func(ctx context.Context) error {
		close(gate)
		<-ctx.Done()
		return ctx.Err()
	}, helpersession.NewLocalSpawner(discardLogger(t), helpersession.Shell{Path: "/bin/sh", Args: []string{"-i"}}, ""), false,
		func(svc *helpersession.Service) host.Service {
			return &heldCloseAnswer{Service: svc, calls: &calls}
		})
	control := dialTraceWSServer(t, stand.ws)
	defer func() { _ = control.Close() }()
	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok || before.pid <= 0 {
		t.Fatalf("remote shell missing or invalid pid: %+v", before)
	}
	sess, err := stand.coord.sess.Get(session.ID(stand.binding))
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "command.pid")
	if _, writeErr := sess.Write([]byte("echo $$ > " + pidFile + "; exec sleep 300\n")); writeErr != nil {
		t.Fatal(writeErr)
	}
	var commandPID int
	waittest.WaitFor(t, "foreground command starts", func() bool {
		b, readErr := os.ReadFile(pidFile)
		if readErr != nil {
			return false
		}
		var parseErr error
		commandPID, parseErr = strconv.Atoi(strings.TrimSpace(string(b)))
		return parseErr == nil && commandPID > 0 && syscall.Kill(commandPID, 0) == nil
	})
	params, err := json.Marshal(proto.SpawnParams{Cwd: t.TempDir(), Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := stand.svc.Call(context.Background(), proto.OpSpawn, params)
	if err != nil {
		t.Fatal(err)
	}
	spawned, ok := raw.(proto.SpawnResult)
	if !ok {
		t.Fatalf("unexpected spawn result: %T", raw)
	}
	neighbor := spawned.Entry.Session.Session
	stand.requestSoftReconnect(t)
	select {
	case <-gate:
	case <-time.After(10 * time.Second):
		t.Fatal("reset did not start")
	}
	closeLayout(stand, t, control)
	waittest.WaitFor(t, "remote session and command end", func() bool {
		_, exists := shellOnHost(t, stand.svc, stand.binding)
		return !exists && errors.Is(syscall.Kill(before.pid, 0), syscall.ESRCH) && errors.Is(syscall.Kill(commandPID, 0), syscall.ESRCH)
	})
	if _, exists := shellOnHost(t, stand.svc, neighbor); !exists {
		t.Fatal("neighboring session ended")
	}
	stand.requestClose(t)
	select {
	case reply := <-stand.closeReplies:
		if reply.Error != nil {
			t.Fatalf("the original session close did not find its layout close receipt: %+v", reply.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no result for close")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("helper received %d close requests, want 1", got)
	}
	select {
	case opened := <-stand.openedCh:
		t.Fatalf("closed pane reopened: %+v", opened)
	default:
	}
}

func faultTabCloseParams() map[string]any {
	return map[string]any{
		"id": "0198f2b0-0000-7000-8000-000000000011",
		"replacement": map[string]any{
			"tabId":  "0198f2b0-0000-7000-8000-000000000013",
			"paneId": "0198f2b0-0000-7000-8000-000000000023", "cwd": "/",
		},
	}
}

func TestCloseTabWhileOriginalHelperIsUnreachable(t *testing.T) {
	reset := make(chan struct{})
	resume := make(chan struct{})
	stand := newFaultWSStandWithReset(t, "close-tab-offline", 10*time.Second, func(ctx context.Context) error {
		close(reset)
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, helpersession.NewLocalSpawner(discardLogger(t), helpersession.Shell{Path: "/bin/sh", Args: []string{"-i"}}, ""), false)
	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok || before.pid <= 0 {
		t.Fatalf("original helper has no live PTY: %+v", before)
	}
	carrier := stand.reattacher.carrierFor(session.ID(stand.binding))
	if carrier == nil || carrier.closeControl == nil {
		t.Fatal("original helper serving channel is missing")
	}
	stand.requestSoftReconnect(t)
	select {
	case <-reset:
	case <-time.After(10 * time.Second):
		t.Fatal("soft reconnect did not detach")
	}
	stand.proxy.Refuse()
	stand.proxy.Cut()
	select {
	case <-carrier.closeControl.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("original helper serving channel is still open")
	}

	control := dialTraceWSServer(t, stand.ws)
	defer func() { _ = control.Close() }()
	params := faultTabCloseParams()
	reply := callAppWS(t, control, "tabs.close", params, 11)
	after, exists := shellOnHost(t, stand.svc, stand.binding)
	pidErr := syscall.Kill(before.pid, 0)
	if reply.Error == nil {
		t.Fatalf("tabs.close confirmed without ending the original PTY: reply=%s original=%+v inventory=%+v pid=%v", reply.Result, before, after, pidErr)
	}
	if reply.Error.Code != -32603 || !exists || after.pid != before.pid || pidErr != nil {
		t.Fatalf("offline close must leave the original PTY recoverable: reply=%+v inventory=%+v pid=%v", reply.Error, after, pidErr)
	}

	stand.proxy.Pass()
	close(resume)
	select {
	case recovered := <-stand.replies:
		if recovered.Error != nil {
			t.Fatalf("original shell could not reconnect: %+v", recovered.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no reconnect reply after restoring the network")
	}
	after, exists = shellOnHost(t, stand.svc, stand.binding)
	if !exists || after.pid != before.pid {
		t.Fatalf("reconnect replaced the original PTY: before=%+v after=%+v", before, after)
	}
	if retry := callAppWS(t, control, "tabs.close", params, 12); retry.Error != nil {
		t.Fatalf("closing the recovered tab failed: %+v", retry.Error)
	}
	waittest.WaitFor(t, "original PTY process exits after tab close", func() bool {
		_, exists := shellOnHost(t, stand.svc, stand.binding)
		return !exists && errors.Is(syscall.Kill(before.pid, 0), syscall.ESRCH)
	})
}

func TestCloseTabDuringSoftReconnectKeepsTabAddressableWhenServingLaneDrops(t *testing.T) {
	resetEntered := make(chan struct{})
	var resetCount atomic.Int32
	var stand *faultWSStand
	var carrier *hostedShellCarrier
	stand = newFaultWSStandWithReset(t, "close-tab-lane-drop-after-admit", 10*time.Second, func(ctx context.Context) error {
		if resetCount.Add(1) > 1 {
			return nil
		}
		close(resetEntered)
		<-ctx.Done()
		// Deterministically drop the serving lane after tabs.close passed
		// admission and cancelled the readopt attempt, before End runs.
		stand.proxy.Refuse()
		stand.proxy.Cut()
		select {
		case <-carrier.closeControl.Done():
		case <-time.After(10 * time.Second):
			return errors.New("serving channel did not close")
		}
		return ctx.Err()
	}, helpersession.NewLocalSpawner(discardLogger(t), helpersession.Shell{Path: "/bin/sh", Args: []string{"-i"}}, ""), false)

	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok || before.pid <= 0 {
		t.Fatalf("original helper has no live PTY: %+v", before)
	}
	carrier = stand.reattacher.carrierFor(session.ID(stand.binding))
	if carrier == nil || carrier.closeControl == nil {
		t.Fatal("original helper serving channel is missing")
	}

	stand.requestSoftReconnect(t)
	select {
	case <-resetEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("soft reconnect did not start")
	}

	control := dialTraceWSServer(t, stand.ws)
	defer func() { _ = control.Close() }()
	params := faultTabCloseParams()
	reply := callAppWS(t, control, "tabs.close", params, 11)
	if reply.Error == nil {
		t.Fatalf("tabs.close succeeded after serving lane dropped: reply=%s", reply.Result)
	}
	after, exists := shellOnHost(t, stand.svc, stand.binding)
	if !exists || after.pid != before.pid || syscall.Kill(before.pid, 0) != nil {
		t.Fatalf("failed close must leave original PTY alive: before=%+v after=%+v exists=%v", before, after, exists)
	}
	layoutReply := callAppWS(t, control, "layout.read", map[string]any{}, 12)
	if layoutReply.Error != nil {
		t.Fatalf("layout.read failed: %+v", layoutReply.Error)
	}
	var layout struct {
		Tabs []struct {
			ID string `json:"id"`
		} `json:"tabs"`
	}
	if err := json.Unmarshal(layoutReply.Result, &layout); err != nil {
		t.Fatalf("decode layout.read: %v", err)
	}
	tabStillPresent := false
	for _, tab := range layout.Tabs {
		if tab.ID == params["id"] {
			tabStillPresent = true
			break
		}
	}
	if !tabStillPresent {
		t.Fatalf("tab %v was removed from layout despite failed close: %+v", params["id"], layout.Tabs)
	}

	// Drain the cancelled first reconnect reply before restoring the link.
	select {
	case <-stand.replies:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled soft reconnect did not finish")
	}

	stand.proxy.Pass()
	stand.requestSoftReconnect(t)
	select {
	case recovered := <-stand.replies:
		if recovered.Error != nil {
			t.Fatalf("original shell could not reconnect after link return: %+v", recovered.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no reconnect reply after restoring the network")
	}
	after, exists = shellOnHost(t, stand.svc, stand.binding)
	if !exists || after.pid != before.pid {
		t.Fatalf("reconnect replaced the original PTY: before=%+v after=%+v", before, after)
	}

	if retry := callAppWS(t, control, "tabs.close", params, 13); retry.Error != nil {
		t.Fatalf("retry tabs.close after recovery failed: %+v", retry.Error)
	}
	waittest.WaitFor(t, "original PTY process exits after retried tab close", func() bool {
		_, exists := shellOnHost(t, stand.svc, stand.binding)
		return !exists && errors.Is(syscall.Kill(before.pid, 0), syscall.ESRCH)
	})
}

func TestCloseLastTabWithoutReplacementDuringSoftReconnectLeavesPTYAlive(t *testing.T) {
	resetEntered := make(chan struct{})
	var calls atomic.Int32
	stand := newFaultWSStandWithReset(t, "close-last-tab-no-replacement", 10*time.Second, func(ctx context.Context) error {
		close(resetEntered)
		<-ctx.Done()
		return ctx.Err()
	}, helpersession.NewLocalSpawner(discardLogger(t), helpersession.Shell{Path: "/bin/sh", Args: []string{"-i"}}, ""), false,
		func(svc *helpersession.Service) host.Service {
			return &heldCloseAnswer{Service: svc, calls: &calls}
		})

	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok || before.pid <= 0 {
		t.Fatalf("original helper has no live PTY: %+v", before)
	}

	stand.requestSoftReconnect(t)
	select {
	case <-resetEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("soft reconnect did not start")
	}

	control := dialTraceWSServer(t, stand.ws)
	defer func() { _ = control.Close() }()

	// Refusing to close the last tab without a replacement must not touch the live PTY.
	badReply := callAppWS(t, control, "tabs.close", map[string]any{
		"id": "0198f2b0-0000-7000-8000-000000000011",
	}, 11)
	if badReply.Error == nil {
		t.Fatalf("tabs.close without replacement succeeded on last tab: reply=%s", badReply.Result)
	}
	if badReply.Error.Code != -32602 {
		t.Fatalf("tabs.close without replacement error code = %d, want -32602 (%+v)", badReply.Error.Code, badReply.Error)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("helper received %d close requests after refused tabs.close, want 0", got)
	}
	after, exists := shellOnHost(t, stand.svc, stand.binding)
	if !exists || after.pid != before.pid || syscall.Kill(before.pid, 0) != nil {
		t.Fatalf("refused tabs.close killed original PTY: before=%+v after=%+v exists=%v", before, after, exists)
	}

	// Retrying with a valid replacement closes the original PTY exactly once.
	goodReply := callAppWS(t, control, "tabs.close", faultTabCloseParams(), 12)
	if goodReply.Error != nil {
		t.Fatalf("retry tabs.close with replacement failed: %+v", goodReply.Error)
	}
	waittest.WaitFor(t, "original PTY exits after valid tabs.close", func() bool {
		_, exists := shellOnHost(t, stand.svc, stand.binding)
		return !exists && errors.Is(syscall.Kill(before.pid, 0), syscall.ESRCH)
	})
	select {
	case <-stand.replies:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled soft reconnect did not finish")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("helper received %d close requests, want 1", got)
	}
}

func TestCloseTabDuringSoftReconnectSkipsPaneMovedBeforeEnd(t *testing.T) {
	resetEntered := make(chan struct{})
	var calls atomic.Int32
	var stand *faultWSStand
	var mover *websocket.Conn
	tab1ID := "0198f2b0-0000-7000-8000-000000000011"
	tab2ID := "0198f2b0-0000-7000-8000-000000000014"
	pane2ID := "0198f2b0-0000-7000-8000-000000000024"
	pane3ID := "0198f2b0-0000-7000-8000-000000000025"

	stand = newFaultWSStandWithReset(t, "close-tab-pane-moved", 10*time.Second, func(ctx context.Context) error {
		close(resetEntered)
		<-ctx.Done()
		// Deterministically move the soft-recovering pane to tab2 after tabs.close
		// admitted the close and cancelled the readopt attempt, before End runs.
		moveReply := callAppWS(t, mover, "panes.move", map[string]any{
			"id":    stand.paneID,
			"tabId": tab2ID,
		}, 21)
		if moveReply.Error != nil {
			return errors.New("panes.move failed: " + moveReply.Error.Message)
		}
		return ctx.Err()
	}, helpersession.NewLocalSpawner(discardLogger(t), helpersession.Shell{Path: "/bin/sh", Args: []string{"-i"}}, ""), false,
		func(svc *helpersession.Service) host.Service {
			return &heldCloseAnswer{Service: svc, calls: &calls}
		})

	control := dialTraceWSServer(t, stand.ws)
	defer func() { _ = control.Close() }()
	mover = dialTraceWSServer(t, stand.ws)
	defer func() { _ = mover.Close() }()

	// Add a second pane to tab1 (so tab1 stays open when stand.paneID moves out)
	// and a second tab (destination for panes.move).
	if reply := callAppWS(t, control, "panes.create", map[string]any{
		"id": pane2ID, "tabId": tab1ID, "cwd": "/", "kind": "local", "sizeShare": 1,
	}, 15); reply.Error != nil {
		t.Fatalf("panes.create: %+v", reply.Error)
	}
	if reply := callAppWS(t, control, "tabs.create", map[string]any{
		"id":          tab2ID,
		"workspaceId": "0198f2b0-0000-7000-8000-000000000001",
		"position":    1,
		"layout":      "row",
		"firstPane":   map[string]any{"id": pane3ID, "cwd": "/", "kind": "local", "sizeShare": 1},
	}, 16); reply.Error != nil {
		t.Fatalf("tabs.create: %+v", reply.Error)
	}

	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok || before.pid <= 0 {
		t.Fatalf("original helper has no live PTY: %+v", before)
	}

	stand.requestSoftReconnect(t)
	select {
	case <-resetEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("soft reconnect did not start")
	}

	reply := callAppWS(t, control, "tabs.close", map[string]any{"id": tab1ID}, 17)
	if reply.Error != nil {
		t.Fatalf("tabs.close(tab1) failed: %+v", reply.Error)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("helper received %d close requests for moved pane, want 0", got)
	}
	after, exists := shellOnHost(t, stand.svc, stand.binding)
	if !exists || after.pid != before.pid || syscall.Kill(before.pid, 0) != nil {
		t.Fatalf("moved pane's PTY was killed by old tab close: before=%+v after=%+v exists=%v", before, after, exists)
	}
	layoutReply := callAppWS(t, control, "layout.read", map[string]any{}, 18)
	if layoutReply.Error != nil {
		t.Fatalf("layout.read failed: %+v", layoutReply.Error)
	}
	var layout struct {
		Panes []struct {
			ID    string `json:"id"`
			TabID string `json:"tabId"`
		} `json:"panes"`
	}
	if err := json.Unmarshal(layoutReply.Result, &layout); err != nil {
		t.Fatalf("decode layout.read: %v", err)
	}
	movedToTab2 := false
	for _, p := range layout.Panes {
		if p.ID == stand.paneID && p.TabID == tab2ID {
			movedToTab2 = true
		}
	}
	if !movedToTab2 {
		t.Fatalf("pane %s not found in tab %s after close: %+v", stand.paneID, tab2ID, layout.Panes)
	}

	// Drain the cancelled soft-reconnect reply before closing the pane's new tab.
	select {
	case <-stand.replies:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled soft reconnect did not finish")
	}

	// Closing the destination tab now closes the moved pane's PTY once.
	closeTab2 := callAppWS(t, control, "tabs.close", map[string]any{
		"id": tab2ID,
		"replacement": map[string]any{
			"tabId":  "0198f2b0-0000-7000-8000-000000000015",
			"paneId": "0198f2b0-0000-7000-8000-000000000026",
			"cwd":    "/",
		},
	}, 19)
	if closeTab2.Error != nil {
		t.Fatalf("tabs.close(tab2) failed: %+v", closeTab2.Error)
	}
	waittest.WaitFor(t, "moved pane's PTY exits after closing tab2", func() bool {
		_, exists := shellOnHost(t, stand.svc, stand.binding)
		return !exists && errors.Is(syscall.Kill(before.pid, 0), syscall.ESRCH)
	})
	if got := calls.Load(); got != 1 {
		t.Fatalf("helper received %d close requests after closing tab2, want 1", got)
	}
}

func TestCloseDuringSoftReconnectDoesNotDialWhenOriginalHelperIsUnreachable(t *testing.T) {
	reset := make(chan struct{})
	stand := newFaultWSStandWithReset(t, "close-without-original-lane", 10*time.Second, func(ctx context.Context) error {
		close(reset)
		<-ctx.Done()
		return ctx.Err()
	}, nil, false)
	carrier := stand.reattacher.carrierFor(session.ID(stand.binding))
	if carrier == nil || carrier.closeControl == nil {
		t.Fatal("the fixture did not record the helper's serving lane")
	}
	stand.requestSoftReconnect(t)
	select {
	case <-reset:
	case <-time.After(10 * time.Second):
		t.Fatal("reset did not start")
	}
	// Cut existing bridges only. A new lane would still be able to reach
	// this running helper, which makes an accidental redial observable.
	stand.proxy.Cut()
	select {
	case <-carrier.closeControl.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the existing serving lane is still open")
	}
	stand.requestClose(t)
	select {
	case reply := <-stand.closeReplies:
		if reply.Error == nil || reply.Error.Code != -32603 {
			t.Fatalf("close claimed a result without a connection to the original helper: %+v", reply.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no result for the unconfirmed close")
	}
	if _, ok := shellOnHost(t, stand.svc, stand.binding); !ok {
		t.Fatal("close reached the shell through a new lane")
	}
	if stand.reattacher.carrierFor(session.ID(stand.binding)) != nil {
		t.Fatal("unconfirmed close left its carrier registered")
	}
}

func TestClosePaneAfterReadoptDuringSoftReconnectEndsOriginal(t *testing.T) {
	stand := newFaultWSStand(t, "close-after-readopt", 10*time.Second)
	ready := make(chan struct{})
	stand.wired.afterReadopt = func(ctx context.Context, _ session.Session) error {
		close(ready)
		<-ctx.Done()
		// Return the adopted session so openInto records this exact
		// incarnation before declining publication on the cancelled pane.
		return nil
	}
	control := dialTraceWSServer(t, stand.ws)
	defer func() { _ = control.Close() }()
	stand.requestSoftReconnect(t)
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("readoption did not start")
	}
	stand.closeLayoutPane(t, control)
	waittest.WaitFor(t, "original helper session ends", func() bool {
		_, exists := shellOnHost(t, stand.svc, stand.binding)
		return !exists
	})
}

func TestProcessesSoftReconnectKeepsTheRemoteShell(t *testing.T) {
	for _, fault := range []struct {
		name          string
		inject        func(*sshtest.FaultProxy)
		cutReadopt    bool
		otherInstance bool
	}{
		{name: "responding"},
		{name: "blackholed", inject: (*sshtest.FaultProxy).Blackhole},
		{name: "unavailable socket", inject: (*sshtest.FaultProxy).Refuse},
		{name: "same build on a different helper instance", otherInstance: true},
		{name: "bridge lost before reconnect answers", cutReadopt: true},
	} {
		t.Run(fault.name, func(t *testing.T) {
			stand := newFaultWSStandWithReset(t, "conn-soft", time.Second, nil, nil, fault.cutReadopt)
			before, ok := shellOnHost(t, stand.svc, stand.binding)
			if !ok {
				t.Fatal("remote shell missing before reconnect")
			}
			spawned := stand.spawned()
			retry := make(chan struct{})
			stand.driver.SetRetryBackoff(func(int) time.Duration { return 0 })
			stand.driver.SetAction(func(ctx context.Context, paneID string, generation uint64) error {
				select {
				case <-retry:
					return stand.ws.ReconnectPane(ctx, paneID, generation)
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			if fault.inject != nil {
				fault.inject(stand.proxy)
				defer stand.proxy.Pass()
			}
			stand.otherInstance.Store(fault.otherInstance)
			failed := fault.inject != nil || fault.cutReadopt || fault.otherInstance
			reply := stand.softReconnect(t)
			if (reply.Error != nil) != failed {
				t.Fatalf("reconnect reply = %+v", reply.Error)
			}
			if failed {
				if !stand.sawRetryableFailure() {
					t.Fatal("the pane did not show a retryable failure")
				}
				snapshot, _ := stand.lastSnapshot()
				if snapshot.SessionID != stand.binding {
					t.Fatalf("retry lost the original session from the pane observation: %+v", snapshot)
				}
				reader := dialTraceWSServer(t, stand.ws)
				live := callAppWS(t, reader, "sessions.live", map[string]any{}, 3)
				var inventory struct {
					Sessions []struct {
						SessionID string `json:"sessionId"`
						PaneID    string `json:"paneId"`
						Attached  bool   `json:"attached"`
					} `json:"sessions"`
				}
				if err := json.Unmarshal(live.Result, &inventory); err != nil || len(inventory.Sessions) != 1 ||
					inventory.Sessions[0].SessionID != stand.binding ||
					inventory.Sessions[0].PaneID != stand.paneID || inventory.Sessions[0].Attached {
					t.Fatalf("live inventory lost the disconnected pane's binding: %s", live.Result)
				}
				stand.otherInstance.Store(false)
				stand.proxy.Pass()
				close(retry)
			}
			select {
			case opened := <-stand.openedCh:
				if opened.NewShell || opened.Open.SessionID != stand.binding {
					t.Fatalf("soft reconnect replaced the shell: %+v", opened)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("soft reconnect did not restore the pane")
			}
			if stand.exits.Load() != 0 || len(stand.raised.sessionEnded(stand.binding)) != 0 {
				t.Fatal("replacing the bridge reported a terminal exit")
			}
			after, ok := shellOnHost(t, stand.svc, stand.binding)
			if !ok || before != after || stand.spawned() != spawned {
				t.Fatalf("remote process changed: before %+v, after %+v, spawns %d -> %d", before, after, spawned, stand.spawned())
			}
		})
	}
}

func TestProcessesSoftReconnectRetriesAfterAnAttachRefusal(t *testing.T) {
	stand := newFaultWSStand(t, "conn-refused-attach", time.Second)
	original, err := stand.coord.sess.Get(session.ID(stand.binding))
	if err != nil {
		t.Fatal(err)
	}
	retry := make(chan struct{})
	stand.driver.SetRetryBackoff(func(int) time.Duration { return 0 })
	stand.driver.SetAction(func(ctx context.Context, paneID string, generation uint64) error {
		select {
		case <-retry:
			return stand.ws.ReconnectPane(ctx, paneID, generation)
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	stand.proxy.Refuse()
	defer stand.proxy.Pass()
	if reply := stand.softReconnect(t); reply.Error == nil {
		t.Fatal("soft reconnect succeeded while the helper socket was unavailable")
	}

	next := dialTraceWSServer(t, stand.ws)
	if err := next.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	claim := map[string]any{
		"sessionId": stand.binding, "instanceId": original.Identity().InstanceID,
		"sessionEpoch": original.Identity().Epoch, "offset": 0,
	}
	if reply := callAppWS(t, next, "attach", claim, 3); reply.Error == nil || reply.Error.Code != -32000 {
		t.Fatalf("attach refused without the retryable bridge error: %+v", reply.Error)
	}

	stand.proxy.Pass()
	close(retry)
	for {
		kind, raw, err := next.ReadMessage()
		if err != nil {
			t.Fatalf("the automatic retry did not restore the pane on its new socket: %v", err)
		}
		if kind != websocket.TextMessage {
			continue
		}
		var notice struct {
			Method string         `json:"method"`
			Params paneOpenedWire `json:"params"`
		}
		if err := json.Unmarshal(raw, &notice); err != nil || notice.Method != "pane.opened" {
			continue
		}
		if notice.Params.PaneID != stand.paneID || notice.Params.Open.SessionID != stand.binding || notice.Params.NewShell {
			t.Fatalf("the retry did not restore the original shell: %+v", notice.Params)
		}
		break
	}

	reader := dialTraceWSServer(t, stand.ws)
	waittest.WaitFor(t, "the restored shell subscribes the renderer", func() bool {
		reply := callAppWS(t, reader, "sessions.live", map[string]any{}, 4)
		var inventory struct {
			Sessions []struct {
				SessionID string `json:"sessionId"`
				Attached  bool   `json:"attached"`
			} `json:"sessions"`
		}
		return json.Unmarshal(reply.Result, &inventory) == nil && len(inventory.Sessions) == 1 &&
			inventory.Sessions[0].SessionID == stand.binding && inventory.Sessions[0].Attached
	})
}

func TestProcessesSoftReconnectRefusesWhenTheOriginalHelperConfirmsAbsence(t *testing.T) {
	stand := newFaultWSStand(t, "conn-soft-absent", time.Second)
	stand.driver.SetAction(nil)
	spawned := stand.spawned()
	stand.proxy.Refuse()
	defer stand.proxy.Pass()
	if reply := stand.softReconnect(t); reply.Error == nil {
		t.Fatal("soft reconnect succeeded while the helper socket was unavailable")
	}
	closeHelperSession(t, stand.svc, stand.pending)

	stand.proxy.Pass()
	reply := stand.softReconnect(t)
	if reply.Error == nil || reply.Error.Message != "Could not reattach to the existing remote session" {
		t.Fatalf("soft reconnect did not report confirmed absence: %+v", reply.Error)
	}
	reader := dialTraceWSServer(t, stand.ws)
	live := callAppWS(t, reader, "sessions.live", map[string]any{}, 3)
	var inventory struct {
		Sessions []json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(live.Result, &inventory); err != nil || len(inventory.Sessions) != 0 {
		t.Fatalf("live inventory retained the ended shell or its replacement: %s", live.Result)
	}
	if got := stand.spawned(); got != spawned {
		t.Fatalf("soft reconnect spawned another shell: %d -> %d", spawned, got)
	}
}

type countingFaultSpawner struct {
	helpersession.Spawner
	count atomic.Int32
}

func (s *countingFaultSpawner) Spawn(req helpersession.SpawnRequest) (helpersession.Process, error) {
	s.count.Add(1)
	return s.Spawner.Spawn(req)
}

func TestProcessesSoftReconnectSurvivesSocketLossAfterReset(t *testing.T) {
	gateDir := t.TempDir()
	spawner := &countingFaultSpawner{Spawner: helpersession.NewLocalSpawner(discardLogger(t), helpersession.Shell{
		Path: "/bin/sh",
		Args: []string{"-c", `
printf 'command-before-bridge-reset\n'
touch "$1/started"
while [ ! -f "$1/resume" ]; do sleep 0.01; done
printf 'command-during-socket-loss\n'
touch "$1/continued"
read -r confirmation
printf 'command-after-reattach-%s\n' "$confirmation"
read -r finish
`, "recovery-proof", gateDir},
	}, "")}
	dropped, canceled := make(chan struct{}), make(chan struct{})
	stand := newFaultWSStandWithReset(t, "conn-soft-socket-loss", 10*time.Second, func(ctx context.Context) error {
		close(dropped)
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	}, spawner, false)
	waitForCommandStage := func(stage string) {
		t.Helper()
		waittest.WaitFor(t, "the running command reaches "+stage, func() bool {
			_, err := os.Stat(filepath.Join(gateDir, stage))
			return err == nil
		})
	}
	waitForCommandStage("started")
	sid := session.ID(stand.binding)
	original, lookupErr := stand.coord.sess.Get(sid)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok || before.pid <= 0 {
		t.Fatal("remote process missing before reconnect")
	}
	spawned := spawner.count.Load()
	stand.requestSoftReconnect(t)
	select {
	case <-dropped:
	case <-time.After(5 * time.Second):
		t.Fatal("the bridge was not detached")
	}
	if err := stand.conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the abandoned RPC did not stop")
	}
	if err := os.WriteFile(filepath.Join(gateDir, "resume"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitForCommandStage("continued")
	next := dialTraceWSServer(t, stand.ws)
	if err := next.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	claim := map[string]any{
		"sessionId": stand.binding, "instanceId": original.Identity().InstanceID,
		"sessionEpoch": original.Identity().Epoch, "offset": 0,
	}
	// The renderer first tries the known incarnation. It then uses sessions.live
	// after a foreign-incarnation verdict, just as WSClient does.
	reply := callAppWS(t, next, "attach", claim, 3)
	var refusal struct {
		Reason string `json:"reason"`
	}
	if reply.Error == nil || json.Unmarshal(reply.Error.Data, &refusal) != nil || refusal.Reason != "foreign-incarnation" {
		t.Fatalf("the original shell was not readopted for the new socket: %+v", reply.Error)
	}
	live := callAppWS(t, next, "sessions.live", map[string]any{}, 4)
	var inventory struct {
		Sessions []struct {
			SessionID    string `json:"sessionId"`
			SessionEpoch uint64 `json:"sessionEpoch"`
			ReplayFrom   uint64 `json:"replayFrom"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(live.Result, &inventory); err != nil || len(inventory.Sessions) != 1 ||
		inventory.Sessions[0].SessionID != stand.binding {
		t.Fatalf("the original shell was not in the live inventory: %s", live.Result)
	}
	claim["sessionEpoch"] = inventory.Sessions[0].SessionEpoch
	claim["offset"] = inventory.Sessions[0].ReplayFrom
	if reply := callAppWS(t, next, "attach", claim, 5); reply.Error != nil {
		t.Fatalf("the new socket could not attach to the recovered shell: %+v", reply.Error)
	}
	recovered, lookupErr := stand.coord.sess.Get(sid)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	if _, err := recovered.Write([]byte("confirmed\n")); err != nil {
		t.Fatal(err)
	}
	for {
		text := screenText(t, nextScreenFrame(t, next).Payload)
		if strings.Contains(text, "command-after-reattach-confirmed") {
			if !strings.Contains(text, "command-during-socket-loss") {
				t.Fatalf("the command's output during the disconnect was lost: %q", text)
			}
			break
		}
	}
	after, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok || before != after || spawner.count.Load() != spawned {
		t.Fatalf("remote process changed: before %+v, after %+v, spawns %d -> %d", before, after, spawned, spawner.count.Load())
	}
}

func TestProcessesSoftReconnectKeepsTheBridgeWhenTheProfileMoved(t *testing.T) {
	stand := newFaultWSStand(t, "conn-moved", time.Second)
	sid := session.ID(stand.binding)
	before, err := stand.coord.sess.Get(sid)
	if err != nil {
		t.Fatal(err)
	}
	stand.resolver.moved.Store(true)
	if reply := stand.softReconnect(t); reply.Error == nil {
		t.Fatal("soft reconnect accepted the changed route")
	}
	after, err := stand.coord.sess.Get(sid)
	if err != nil || after.Identity() != before.Identity() {
		t.Fatalf("refusing the route disturbed the running session: %v", err)
	}
}

func (s *faultWSStand) requestSoftReconnect(t *testing.T) {
	t.Helper()
	snapshot, ok := s.lastSnapshot()
	if !ok {
		t.Fatal("pane has no connection observation")
	}
	if err := s.conn.WriteJSON(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "pane.reconnect",
		"params": map[string]any{"paneId": s.paneID, "connectionEpoch": snapshot.ConnectionEpoch, "action": "soft"},
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *faultWSStand) softReconnect(t *testing.T) wsRPCResult {
	t.Helper()
	s.requestSoftReconnect(t)
	select {
	case reply := <-s.replies:
		return reply
	case <-time.After(10 * time.Second):
		t.Fatal("no result for soft reconnect")
		return wsRPCResult{}
	}
}

func (s *faultWSStand) lose(t *testing.T) {
	t.Helper()
	if err := s.coord.sess.Close(session.ID(s.binding)); err != nil {
		t.Fatalf("close dropped session: %v", err)
	}
	if _, err := s.coord.sess.Get(session.ID(s.binding)); err == nil {
		t.Fatal("dropped session remained in registry")
	}
}

func (s *faultWSStand) spawned() int {
	s.spawner.mu.Lock()
	defer s.spawner.mu.Unlock()
	return s.spawner.spawned
}

func (s *faultWSStand) hostShells(t *testing.T) []proto.SessionEntry {
	t.Helper()
	return helperSessionsOnHost(t, s.svc)
}

func (s *faultWSStand) lastSnapshot() (panedriver.Snapshot, bool) {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	if len(s.snapshots) == 0 {
		return panedriver.Snapshot{}, false
	}
	return s.snapshots[len(s.snapshots)-1], true
}

func (s *faultWSStand) sawRetryableFailure() bool {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	for _, snap := range s.snapshots {
		if snap.ShellFailure != nil && snap.ShellFailure.Retryable {
			return true
		}
	}
	return false
}

// relayedHelperPeer serves the helper daemon over the FaultProxy so the link
// between coordinator and helper can be blackholed or reset on cue while the
// helper daemon keeps its shell alive (D1).
func relayedHelperPeer(t *testing.T, ln net.Listener, relayAddr string, peer func() (*helpersession.Service, string), wrap ...func(*helpersession.Service) host.Service) func(in io.Reader, out io.Writer) int {
	t.Helper()
	return func(in io.Reader, out io.Writer) int {
		down, err := net.Dial("tcp", relayAddr)
		if errors.Is(err, syscall.ECONNREFUSED) {
			return endpoint.ExitNoEndpoint
		}
		if err != nil {
			t.Errorf("dial the relay: %v", err)
			return 1
		}
		defer func() { _ = down.Close() }()
		upstream, err := ln.Accept()
		if err != nil {
			t.Errorf("accept the helper's end: %v", err)
			return 1
		}
		defer func() { _ = upstream.Close() }()
		go func() {
			_, _ = io.Copy(down, in)
			_ = down.Close()
		}()
		go func() { _, _ = io.Copy(out, down) }()
		svc, instance := peer()
		h := host.New(upstream, upstream, syntheticArtifactHash, instance, discardLogger(t))
		var service host.Service = svc
		if len(wrap) != 0 {
			service = wrap[0](svc)
		}
		h.Register(service)
		release := svc.Bind(h)
		defer release()
		if err := h.Serve(context.Background()); err != nil {
			return 1
		}
		return 0
	}
}

// TestABlackholedHelperLinkWaitsAsRetryableThroughReconnectPaneThenReattachesSameShell
// proves C16 end to end through panedriver.Driver -> WSServer.ReconnectPane ->
// paneShellReattacher -> ShellFailed(retryable=true) -> automatic retry:
//   - While the helper link is blackholed, ReconnectPane reports a retryable
//     ShellFailure, panedriver schedules an automatic retry, and zero duplicate
//     shells are spawned on the host.
//   - Once the blackhole lifts, panedriver's automatic retry reattaches the
//     EXACT same session ID and process with newShell=false and zero extra spawns.
func TestABlackholedHelperLinkWaitsAsRetryableThroughReconnectPaneThenReattachesSameShell(t *testing.T) {
	stand := newFaultWSStand(t, "conn-c16", 1500*time.Millisecond)
	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok {
		t.Fatalf("shell %q is not on host", stand.binding)
	}
	spawnedBefore := stand.spawned()
	heldBefore := len(stand.hostShells(t))

	// Gate the automatic retry backoff so we deterministically verify the
	// retryable failure state and zero-spawn invariant BEFORE lifting blackhole.
	retryScheduled := make(chan int, 4)
	releaseRetry := make(chan struct{})
	stand.driver.SetRetryBackoff(func(attempt int) time.Duration {
		retryScheduled <- attempt
		<-releaseRetry
		return 0
	})

	stand.lose(t)
	stand.proxy.Blackhole()

	// Drive the shipped Reconnecting -> Connected transition on panedriver so
	// panedriver invokes WSServer.ReconnectPane automatically.
	stand.driver.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: stand.connID,
		Seq:          2,
		Generation:   2,
		State:        proto.ConnectionReconnecting,
		Cause:        "lost-link",
		Attempt:      1,
	})
	stand.driver.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: stand.connID,
		Seq:          3,
		Generation:   3,
		State:        proto.ConnectionConnected,
	})

	// 1. Wait for panedriver to receive ShellFailed(..., retryable=true) from
	// WSServer.ReconnectPane and schedule automatic retry attempt 0.
	select {
	case attempt := <-retryScheduled:
		if attempt != 0 {
			t.Fatalf("first scheduled retry attempt = %d, want 0", attempt)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("panedriver did not schedule an automatic retry after inventory wait (C16)")
	}
	if !stand.sawRetryableFailure() {
		t.Fatal("WSServer.ReconnectPane did not publish ShellFailure{Retryable: true} on inventory wait")
	}
	if got := stand.spawned(); got != spawnedBefore {
		t.Fatalf("inventory wait spawned %d process(es), want %d (C16)", got, spawnedBefore)
	}
	if got := len(stand.hostShells(t)); got != heldBefore {
		t.Fatalf("inventory wait changed host shell count to %d, want %d (C16)", got, heldBefore)
	}

	// 2. Lift the blackhole and release the automatic retry: panedriver invokes
	// WSServer.ReconnectPane again, which must reattach the exact same shell.
	stand.proxy.Pass()
	close(releaseRetry)

	var opened paneOpenedWire
	select {
	case opened = <-stand.openedCh:
	case <-time.After(15 * time.Second):
		t.Fatal("automatic retry did not produce pane.opened after link recovery")
	}
	if opened.Open.SessionID != stand.binding {
		t.Fatalf("reattached sessionId = %q, want original %q", opened.Open.SessionID, stand.binding)
	}
	if opened.NewShell {
		t.Fatal("helper reattach emitted newShell=true, want false (no new-shell divider)")
	}
	after, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok {
		t.Fatalf("shell %q missing from host after reattach", stand.binding)
	}
	if after.pid != before.pid || after.startedAt != before.startedAt {
		t.Fatalf("reattach returned a different process: before=%+v after=%+v", before, after)
	}
	if got := stand.spawned(); got != spawnedBefore {
		t.Fatalf("reattach spawned %d process(es), want %d", got, spawnedBefore)
	}
	if got := len(stand.hostShells(t)); got != heldBefore {
		t.Fatalf("host shell count = %d after reattach, want %d", got, heldBefore)
	}
	waittest.WaitForTimeout(t, "ShellFailure cleared after recovery", 5*time.Second, func() bool {
		snap, has := stand.lastSnapshot()
		return has && snap.ShellFailure == nil
	})
}

func factsToProtoEvent(f hostconn.Facts) proto.ConnectionStateEvent {
	ev := proto.ConnectionStateEvent{
		ConnectionID: f.Key.ID(),
		Seq:          f.Seq,
		Generation:   f.Generation,
		State:        f.State.Kind.String(),
		StateMs:      f.StateFor.Milliseconds(),
		PlainShells:  f.PlainShells,
	}
	switch f.State.Kind {
	case hostconn.Opening:
		ev.Stage = string(f.State.Stage)
	case hostconn.WaitingPerson:
		ev.Person = string(f.State.Wait)
	case hostconn.Failed, hostconn.Ended:
		ev.Cause = string(f.State.Cause)
	case hostconn.Reconnecting:
		ev.Cause = string(f.State.Cause)
		ev.Attempt = f.State.Attempt
	}
	return ev
}

// TestDeadFlowRebootAutoRecoversSameLiveShellWithin60sOnInjectedClock proves Q5
// + C7 on the shipped supervisor + panedriver + WSServer.ReconnectPane path
// using an injected clock (hostconntest.New(), zero sleeps):
//   - A connection to OpenSSH goes through SilenceEstablished (confirmed
//     HeldChunks() > 0) -> Reboot behind the dead flow while the far helper
//     keeps the shell alive.
//   - Advancing the injected clock makes the real hostconn.Supervisor detect
//     the dead flow, reconnect automatically within <= 60 s of simulated time,
//     and drive panedriver -> WSServer.ReconnectPane unaided.
//   - The pane reattaches the exact same session ID and live shell PID with
//     newShell=false and zero extra spawned processes.
func TestDeadFlowRebootAutoRecoversSameLiveShellWithin60sOnInjectedClock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sshd := startLiveSshd(t, false)
	sshProxy := sshtest.NewFaultProxy(t, sshd.addr)
	hostAddr, portStr, err := net.SplitHostPort(sshProxy.Addr())
	if err != nil {
		t.Fatalf("split proxy addr: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}

	clock := hostconntest.New()
	realClient, err := ssh.NewReal(log.NewSlogAdapter(discardLogger(t)))
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	t.Cleanup(func() { _ = realClient.Close() })
	carrier := sshconn.NewWithOptions(realClient, log.NewSlogAdapter(discardLogger(t)), sshconn.Options{
		Clock: clock,
	})

	var dialAttempts atomic.Int32
	spec := ssh.PooledSpec{
		Host:     hostAddr,
		Port:     port,
		User:     sshd.user,
		Identity: "q5-key",
		Prepare: func(context.Context) (*gossh.ClientConfig, []ssh.PooledHop, error) {
			dialAttempts.Add(1)
			return &gossh.ClientConfig{
				User:            sshd.user,
				Auth:            []gossh.AuthMethod{gossh.PublicKeys(sshd.signer)},
				HostKeyCallback: gossh.FixedHostKey(sshd.hostKey),
				Timeout:         5 * time.Second,
			}, nil, nil
		},
	}

	releaseRetain := carrier.RetainConnection(spec.Key(), "auto")
	defer releaseRetain()

	lease, err := carrier.Acquire(context.Background(), spec)
	if err != nil {
		t.Fatalf("initial carrier.Acquire: %v", err)
	}
	defer lease.Release()

	stand := newFaultWSStand(t, spec.Key().ID(), 5*time.Second)
	before, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok {
		t.Fatalf("shell %q is not on host", stand.binding)
	}
	spawnedBefore := stand.spawned()
	heldBefore := len(stand.hostShells(t))

	// Bridge every real supervisor observation straight into panedriver.Driver.
	// When the SSH transport enters Reconnecting, drop the local session channel
	// once (modeling the lost SSH channel carrying the helper lane while the far
	// helper daemon keeps the shell alive).
	var lostOnce atomic.Bool
	unwatch := carrier.WatchConnection(spec.Key(), func(facts hostconn.Facts) {
		if facts.State.Kind == hostconn.Reconnecting && lostOnce.CompareAndSwap(false, true) {
			_ = stand.coord.sess.Close(session.ID(stand.binding))
		}
		stand.driver.ApplyFrom("", factsToProtoEvent(facts))
	})
	defer unwatch()

	// Send one keepalive and let the proxy confirm it is parked before
	// moving the clock anywhere near its deadline.
	sshProxy.SilenceEstablished()
	clock.Advance(hostconn.ProbeInterval)
	waittest.WaitForTimeout(t, "silenced SSH flow buffers a liveness probe chunk", 15*time.Second, func() bool {
		return sshProxy.HeldChunks() > 0
	})

	// The missed deadline starts a look. Its answer nudges the original
	// flow, and the proxy returns a reset. Freeze the clock while those
	// exchanges run, then advance only once the supervisor has seen loss.
	rebootAt := clock.Now()
	sshProxy.Reboot()
	clock.Advance(hostconn.ProbeDeadline)
	waittest.WaitFor(t, "the supervisor detects loss after the post-look nudge", func() bool {
		return lease.Current().Kind == hostconn.Reconnecting
	})

	// Reconnecting is published before the retry goroutine arms its timer.
	// Wait for that timer so registering it cannot race the clock advance.
	// The first retry is due sooner than any timer left by the old guard.
	var backoff time.Duration
	waittest.WaitFor(t, "the supervisor schedules its first reconnect", func() bool {
		deadline, armed := clock.NextDeadline()
		backoff = time.Duration(deadline - clock.Now())
		return armed && backoff > 0 && backoff < hostconn.ProbeInterval
	})
	clock.Advance(backoff)

	// Freeze virtual time while the replacement SSH handshake and the pane
	// reattach complete. Polling for pane.opened cannot spend the Q5 budget.
	var opened paneOpenedWire
	waittest.WaitForTimeout(t, "automatic supervisor recovery + pane.opened after dead-flow reboot", 20*time.Second, func() bool {
		select {
		case opened = <-stand.openedCh:
			return true
		default:
			return false
		}
	})

	elapsed := time.Duration(clock.Now() - rebootAt)
	if elapsed > 60*time.Second {
		t.Fatalf("simulated recovery took %v on injected clock, want <= 60s (Q5)", elapsed)
	}
	if got := dialAttempts.Load(); got != 2 {
		t.Fatalf("authenticated dial attempts = %d, want one initial dial and one recovery", got)
	}
	for _, state := range lease.States() {
		if state.Kind == hostconn.Failed || state.Cause == hostconn.CauseAuthRejected {
			t.Fatalf("recoverable transport loss published %s", state)
		}
	}
	if !lostOnce.Load() {
		t.Fatal("supervisor never transitioned through Reconnecting after dead-flow reboot")
	}
	if opened.Open.SessionID != stand.binding {
		t.Fatalf("reattached sessionId = %q, want original %q", opened.Open.SessionID, stand.binding)
	}
	if opened.NewShell {
		t.Fatal("live helper reattach after dead-flow reboot emitted newShell=true, want false (C7)")
	}
	after, ok := shellOnHost(t, stand.svc, stand.binding)
	if !ok {
		t.Fatalf("shell %q left host inventory during dead-flow reboot recovery", stand.binding)
	}
	if after.pid != before.pid || after.startedAt != before.startedAt {
		t.Fatalf("dead-flow reboot recovery returned a different process: before=%+v after=%+v", before, after)
	}
	if got := stand.spawned(); got != spawnedBefore {
		t.Fatalf("dead-flow reboot recovery spawned %d process(es), want %d", got, spawnedBefore)
	}
	if got := len(stand.hostShells(t)); got != heldBefore {
		t.Fatalf("host shell count = %d after recovery, want %d", got, heldBefore)
	}
}

// TestAShellTheHelperReallyEndedIsConfirmedAbsenceAndOpensReplacementWithDivider
// proves C7's replacement half through the real WSServer.ReconnectPane path:
// when the helper genuinely ended the shell, ReconnectPane opens a fresh shell
// with a new session ID and newShell=true (so the renderer draws the divider).
func TestAShellTheHelperReallyEndedIsConfirmedAbsenceAndOpensReplacementWithDivider(t *testing.T) {
	stand := newFaultWSStand(t, "conn-c7", 5*time.Second)
	spawnedBefore := stand.spawned()
	stand.lose(t)

	closeHelperSession(t, stand.svc, stand.pending)

	// Drive Reconnecting -> Connected so panedriver invokes WSServer.ReconnectPane.
	stand.driver.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: stand.connID,
		Seq:          2,
		Generation:   2,
		State:        proto.ConnectionReconnecting,
		Cause:        "lost-link",
		Attempt:      1,
	})
	stand.driver.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: stand.connID,
		Seq:          3,
		Generation:   3,
		State:        proto.ConnectionConnected,
	})

	var opened paneOpenedWire
	select {
	case opened = <-stand.openedCh:
	case <-time.After(15 * time.Second):
		t.Fatal("confirmed-absence reconnect did not emit pane.opened")
	}
	if opened.Open.SessionID == "" || opened.Open.SessionID == stand.binding {
		t.Fatalf("replacement sessionId = %q, want a new ID distinct from %q", opened.Open.SessionID, stand.binding)
	}
	if !opened.NewShell {
		t.Fatal("confirmed-absence replacement emitted newShell=false, want true (divider required by C7)")
	}
	if got := stand.spawned(); got != spawnedBefore+1 {
		t.Fatalf("confirmed-absence replacement spawned %d total process(es), want %d", got, spawnedBefore+1)
	}
}
