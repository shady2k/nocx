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
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/content"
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

// bindingReattacher wraps the shipped paneShellReattacher and performs the
// same post-reattach pane-connection bind that localHelperOpener performs in
// production so WSServer.openInto records the restored binding generation and
// publishes pane.opened with NewShell=false.
type bindingReattacher struct {
	inner   *paneShellReattacher
	driver  *panedriver.Driver
	binding sshPaneBinding
}

func (b *bindingReattacher) ReattachPaneShell(ctx context.Context, spec transport.OpenSpec, cfg session.Config) (transport.PaneShellReattach, bool, error) {
	ctx = context.WithValue(ctx, sshPaneBindingKey{}, b.binding)
	taken, took, err := b.inner.ReattachPaneShell(ctx, spec, cfg)
	if err != nil || !took {
		return taken, took, err
	}
	gen := b.driver.Bind(cfg.PaneID, b.binding.connectionID)
	transport.BindPaneConnection(ctx, gen)
	b.driver.AdoptSession(cfg.PaneID, b.binding.connectionID, string(taken.Session.ID()), "instance-1", gen)
	return taken, true, nil
}

// faultProfileResolver returns a fixed SSH target for the test profile so
// WSServer's open and ReconnectPane resolve the same destination.
type faultProfileResolver struct {
	host string
}

func (r faultProfileResolver) Resolve(string) (string, *ssh.ConnectConfig, error) {
	return r.host, &ssh.ConnectConfig{User: "u"}, nil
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
	coord      *coordinator
	svc        *helpersession.Service
	proxy      *sshtest.FaultProxy
	spawner    *scriptedSpawner
	driver     *panedriver.Driver
	ws         *transport.WSServer
	conn       *websocket.Conn
	reattacher *paneShellReattacher
	paneID     string
	connID     string
	binding    string
	pending    content.PendingSession

	snapMu    sync.Mutex
	snapshots []panedriver.Snapshot

	openedCh chan paneOpenedWire
}

func newFaultWSStand(t *testing.T, connID string, reattachTimeout time.Duration) *faultWSStand {
	t.Helper()
	spawner := &scriptedSpawner{}
	svc := helpersession.New(helpersession.Options{
		Generation: proto.GenerationID(syntheticArtifactHash),
		Spawner:    spawner,
		Log:        discardLogger(t),
	})
	t.Cleanup(svc.Close)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for helper end: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	proxy := sshtest.NewFaultProxy(t, ln.Addr().String())

	provider := &fakeLaneProvider{owner: t.Name(), peer: relayedHelperPeer(t, svc, ln, proxy.Addr())}
	first := newCoordinatorWithoutFar(t, provider)
	binding := serveFarShellConnection(t, first.reg, provider, proto.SSHDestination{Host: "host.example", Port: 22, User: "u"}, connID)
	driver := panedriver.New("fault-harness", log.NewSlogAdapter(discardLogger(t)))
	opener := &faultHostedOpener{
		reg:     first.reg,
		driver:  driver,
		binding: binding,
		cwd:     t.TempDir(),
	}

	ws := transport.NewWSServer(log.NewSlogAdapter(discardLogger(t)), first.sess,
		transport.WithHelperSessionOpener(opener),
		transport.WithProfileResolver(faultProfileResolver{host: "host.example"}),
		transport.WithPaneConnectionPolicy(driver),
	)
	reattacher := &paneShellReattacher{
		registry: first.reg,
		pass:     &readoptPass{registry: first.reg, adopter: ws},
		timeout:  reattachTimeout,
	}
	ws.SetPaneShellReattacher(&bindingReattacher{
		inner:   reattacher,
		driver:  driver,
		binding: binding,
	})

	stand := &faultWSStand{
		coord:      first,
		svc:        svc,
		proxy:      proxy,
		spawner:    spawner,
		driver:     driver,
		ws:         ws,
		reattacher: reattacher,
		paneID:     "0190d3a0-1c2b-7def-8abc-012345678902",
		connID:     connID,
		openedCh:   make(chan paneOpenedWire, 16),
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
	driver.ApplyFrom("helper", proto.ConnectionStateEvent{
		ConnectionID: connID,
		Seq:          1,
		Generation:   1,
		State:        proto.ConnectionConnected,
	})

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
		}
	}()

	return stand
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
func relayedHelperPeer(t *testing.T, svc *helpersession.Service, ln net.Listener, relayAddr string) func(in io.Reader, out io.Writer) int {
	t.Helper()
	return func(in io.Reader, out io.Writer) int {
		down, err := net.Dial("tcp", relayAddr)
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
		h := host.New(upstream, upstream, syntheticArtifactHash, "instance-1", discardLogger(t))
		h.Register(svc)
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
	stand.driver.ApplyFrom("helper", proto.ConnectionStateEvent{
		ConnectionID: stand.connID,
		Seq:          2,
		Generation:   2,
		State:        proto.ConnectionReconnecting,
		Cause:        "lost-link",
		Attempt:      1,
	})
	stand.driver.ApplyFrom("helper", proto.ConnectionStateEvent{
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

func newTestEd25519Signer(t *testing.T) gossh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	return signer
}

// TestDeadFlowRebootAutoRecoversSameLiveShellWithin60sOnInjectedClock proves Q5
// + C7 on the shipped supervisor + panedriver + WSServer.ReconnectPane path
// using an injected clock (hostconntest.New(), zero sleeps):
//   - A live SSH connection goes through SilenceEstablished (confirmed
//     HeldChunks() > 0) -> Reboot behind the dead flow while the far helper
//     keeps the shell alive.
//   - Advancing the injected clock makes the real hostconn.Supervisor detect
//     the dead flow, reconnect automatically within <= 60 s of simulated time,
//     and drive panedriver -> WSServer.ReconnectPane unaided.
//   - The pane reattaches the exact same session ID and live shell PID with
//     newShell=false and zero extra spawned processes.
func TestDeadFlowRebootAutoRecoversSameLiveShellWithin60sOnInjectedClock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hostSigner := newTestEd25519Signer(t)
	userSigner := newTestEd25519Signer(t)

	// In-process sshd answering global keepalive requests cleanly so the real
	// sshconn.Carrier + hostconn.Supervisor runs live liveness probes on clock.
	sshdLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen sshd: %v", err)
	}
	t.Cleanup(func() { _ = sshdLn.Close() })
	go func() {
		for {
			conn, aerr := sshdLn.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				cfg := &gossh.ServerConfig{
					PublicKeyCallback: func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
						if string(key.Marshal()) == string(userSigner.PublicKey().Marshal()) {
							return nil, nil
						}
						return nil, errors.New("unknown key")
					},
				}
				cfg.AddHostKey(hostSigner)
				sc, chans, reqs, serr := gossh.NewServerConn(c, cfg)
				if serr != nil {
					return
				}
				defer func() { _ = sc.Close() }()
				go func() {
					for req := range reqs {
						if req.WantReply {
							_ = req.Reply(true, nil)
						}
					}
				}()
				for ch := range chans {
					_ = ch.Reject(gossh.UnknownChannelType, "test")
				}
			}(conn)
		}
	}()

	sshProxy := sshtest.NewFaultProxy(t, sshdLn.Addr().String())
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

	spec := ssh.PooledSpec{
		Host:     hostAddr,
		Port:     port,
		User:     "u",
		Identity: "q5-key",
		Prepare: func(context.Context) (*gossh.ClientConfig, []ssh.PooledHop, error) {
			return &gossh.ClientConfig{
				User:            "u",
				Auth:            []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
				HostKeyCallback: gossh.FixedHostKey(hostSigner.PublicKey()),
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
		stand.driver.ApplyFrom("helper", factsToProtoEvent(facts))
	})
	defer unwatch()

	// 1. Confirm the established SSH flow is genuinely silenced and holding
	// keepalive/liveness probe bytes before staging the reboot reset.
	sshProxy.SilenceEstablished()
	waittest.WaitForTimeout(t, "silenced SSH flow buffers a liveness probe chunk", 15*time.Second, func() bool {
		if sshProxy.HeldChunks() > 0 {
			return true
		}
		clock.Advance(2 * time.Second)
		return false
	})

	// 2. Stage the dead-flow reboot on the injected clock and advance simulated
	// time until the supervisor reconnects and panedriver + WSServer.ReconnectPane
	// reattach the live shell UNAIDED (zero manual ReattachPaneShell calls).
	rebootAt := clock.Now()
	sshProxy.Reboot()

	var opened paneOpenedWire
	var gotOpened bool
	waittest.WaitForTimeout(t, "automatic supervisor recovery + pane.opened after dead-flow reboot", 20*time.Second, func() bool {
		select {
		case opened = <-stand.openedCh:
			gotOpened = true
			return true
		default:
			clock.Advance(2 * time.Second)
			return false
		}
	})
	if !gotOpened {
		t.Fatal("supervisor did not recover the pane after dead-flow reboot")
	}

	elapsed := time.Duration(clock.Now() - rebootAt)
	if elapsed > 60*time.Second {
		t.Fatalf("simulated recovery took %v on injected clock, want <= 60s (Q5)", elapsed)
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
	stand.driver.ApplyFrom("helper", proto.ConnectionStateEvent{
		ConnectionID: stand.connID,
		Seq:          2,
		Generation:   2,
		State:        proto.ConnectionReconnecting,
		Cause:        "lost-link",
		Attempt:      1,
	})
	stand.driver.ApplyFrom("helper", proto.ConnectionStateEvent{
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
