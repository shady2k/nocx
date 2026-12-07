package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/filesystem"
	fshost "github.com/shady2k/nocx/internal/filesystem/hostsvc"
	fslocal "github.com/shady2k/nocx/internal/filesystem/local"
	"github.com/shady2k/nocx/internal/git"
	githost "github.com/shady2k/nocx/internal/git/hostsvc"
	gitlocal "github.com/shady2k/nocx/internal/git/local"
	gitregistry "github.com/shady2k/nocx/internal/git/registry"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperhost "github.com/shady2k/nocx/internal/helper/host"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/panedriver"
	portshost "github.com/shady2k/nocx/internal/portsprobe/hostsvc"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
)

// The helper's connection op owns the identity. A replacing coordinator must
// ask it again, not recover an id from a host, fingerprint or session id.
type readoptConnectionService struct {
	tableReads atomic.Int32
	subscriber atomic.Pointer[helperhost.Host]
	refuse     func() bool
	wantHost   string
}

func (*readoptConnectionService) Name() string { return proto.ServiceSSH }
func (*readoptConnectionService) Ops() []string {
	return []string{proto.OpConnection, proto.OpConnections}
}

func (*readoptConnectionService) ParamsSchema(op string) *helperhost.Schema {
	if op == proto.OpConnection {
		return helperhost.SchemaFor(proto.ConnectionParams{})
	}
	return helperhost.SchemaFor(proto.ConnectionsParams{})
}

func (s *readoptConnectionService) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	summary := farHelperSummary("surviving-connection", 7, 3, proto.ConnectionConnected, 1, "host.example", "u", "SHA256:test-host")
	if op == proto.OpConnections {
		s.tableReads.Add(1)
		if peer, _ := helperhost.ConnectionFrom(ctx).(*helperhost.Host); peer != nil {
			s.subscriber.Store(peer)
		}
		return proto.ConnectionsResult{Connections: []proto.ConnectionSummary{summary}}, nil
	}
	if s.refuse != nil && s.refuse() {
		return nil, errors.New("connection binding refused")
	}
	var p proto.ConnectionParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.PaneID != "pane-restored" {
		return nil, errors.New("wrong restored pane")
	}
	if s.wantHost != "" && p.Destination.Host != s.wantHost {
		return nil, fmt.Errorf("bound host %q, want the session's host %q", p.Destination.Host, s.wantHost)
	}
	return proto.ConnectionResult{ConnectionID: summary.Connection.ConnectionID}, nil
}

type canceledReadoptConnectionService struct {
	readoptConnectionService
	bound    chan string
	released chan string
}

func (*canceledReadoptConnectionService) Ops() []string {
	return []string{proto.OpConnection, proto.OpReleaseConnection}
}

func (s *canceledReadoptConnectionService) ParamsSchema(op string) *helperhost.Schema {
	if op == proto.OpReleaseConnection {
		return helperhost.SchemaFor(proto.ReleaseConnectionParams{})
	}
	return s.readoptConnectionService.ParamsSchema(op)
}

func (s *canceledReadoptConnectionService) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	if op == proto.OpReleaseConnection {
		var p proto.ReleaseConnectionParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		s.released <- p.PaneID
		return proto.ReleaseConnectionResult{Released: true}, nil
	}
	var p proto.ConnectionParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	select {
	case s.bound <- p.PaneID:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestCanceledReadoptBindReleasesTheHelperHold(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	const paneID = "pane-restored"
	service := &canceledReadoptConnectionService{bound: make(chan string), released: make(chan string, 1)}
	client := dialInProcessHelper(t, discardLogger(t), service)
	driver := panedriver.New("instance-1", farHelperTestLogger(t))
	opener := &localHelperOpener{paneConns: driver}
	cfg := session.Config{PaneID: paneID}
	target := ssh.DialTarget{DialEndpoint: ssh.DialEndpoint{Host: "host.example", User: "u", Port: 22, Auth: ssh.DialAuthInteractive}}
	bindCtx, cancelBind := context.WithCancel(withReadoptFence(ctx, readoptFence{
		sessionID: "session-a", lifetime: driver.PaneLifetime(paneID), requireFact: true,
	}))
	defer cancelBind()
	bindResult := make(chan error, 1)
	go func() {
		_, err := opener.bindSSHConnection(bindCtx, cfg, client, target)
		bindResult <- err
	}()
	select {
	case got := <-service.bound:
		if got != paneID {
			t.Fatalf("bound pane = %q, want %q", got, paneID)
		}
	case <-ctx.Done():
		t.Fatal("readopt bind never reached the helper")
	}

	// A queued bind must respect its own deadline while the first RPC still
	// holds the pane. It may not send a Release for an RPC it never started.
	queuedCtx, cancelQueued := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelQueued()
	queuedResult := make(chan error, 1)
	go func() {
		_, err := opener.bindSSHConnection(queuedCtx, cfg, client, target)
		queuedResult <- err
	}()
	select {
	case err := <-queuedResult:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued bind = %v, want deadline exceeded", err)
		}
	case <-ctx.Done():
		t.Fatal("queued bind waited for the first RPC to release the pane")
	}

	cancelBind()
	select {
	case err := <-bindResult:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("readopt bind = %v, want canceled", err)
		}
	case <-ctx.Done():
		t.Fatal("canceled bind did not return")
	}
	select {
	case got := <-service.released:
		if got != paneID {
			t.Fatalf("released pane = %q, want %q", got, paneID)
		}
	default:
		t.Fatal("the canceled bind did not release its provisional hold")
	}
}

func TestReadoptRestoresThePaneConnectionForEveryCarrier(t *testing.T) {
	for _, route := range []string{"remote", "staged-remote", "local-daemon"} {
		for _, fail := range []bool{false, true} {
			name := route
			if fail {
				name += "-binding-fails"
			}
			t.Run(name, func(t *testing.T) {
				home := storagetest.IsolateWithHome(t)
				ctx := t.Context()
				spawner := &lifecycleSpawner{}
				svc := helperWithIntegratedShells(t, spawner)
				provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}
				first := newIntegratedCoordinator(t, provider)
				binding := openHostedFixture(t, first.coordinator, "pane-restored")
				shell, _ := spawner.theShell(t)
				shell.drain()
				shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
				waittest.WaitFor(t, "initial shell integration", func() bool { return len(first.emitter.any()) > 0 })
				first.quit()
				second := newIntegratedCoordinator(t, provider)
				adopter := &stubAdopter{}
				pass := readoptFixture(t, second.coordinator, routesFor(binding), adopter)
				// THE DRIVER NAMES THE BACKEND THAT OWNS IT, exactly as the
				// composition root builds it (app.go: `sess.InstanceID()`), so
				// the identity a re-adoption carries is the one this coordinator
				// minted (AD-7; the instance fence of nocx-btsii).
				driver := panedriver.New(string(second.sess.InstanceID()), farHelperTestLogger(t))
				snapshots := &helperAxisSnapshots{}
				driver.SetPublisher(snapshots.add)
				connectionSvc := &readoptConnectionService{refuse: func() bool { return fail }}
				source := newFarHelperConnections()
				seams := &gitFarSeams{t: t, peer: helperPeerWithoutSession(t)}
				far := farhelper.New(farhelper.Config{
					Connections: source, Modes: &reviewModeStore{mode: hostmode.Helper}, Consents: &reviewConsentStore{},
					Probe: seams, Install: seams, Dial: seams, Log: farHelperTestLogger(t),
				})
				defer far.Close()
				driver.SetHelperSource(paneHelperAxis{reg: far})
				opener := &localHelperOpener{
					log: discardLogger(t), registry: second.sess, dir: endpoint.Dir(home),
					installed:  helperlocal.Installed{Binary: "/nonexistent/nocx-helper", Generation: "generation-under-test"},
					sshTargets: &recordingResolver{}, paneConns: driver, farConnections: source,
				}
				defer opener.close()
				pass.local = opener
				if route == "local-daemon" {
					// Exercise the installed daemon's normal far-helper axis
					// when it also holds the shell. The upgrade regression below
					// gives the holding daemon a different generation.
					src := fakeArtifacts{payload: syntheticPayload}
					ep := startFakeLocalEndpointWith(t, endpoint.Dir(home), src.hash(), connectionSvc)
					seed, err := helperlocal.Open(ctx, helperlocal.Config{Dir: ep.dir, Generation: proto.GenerationID(src.hash()), Log: discardLogger(t)})
					if err != nil {
						t.Fatal(err)
					}
					entry, err := seed.Spawn(ctx, proto.SpawnParams{Cols: 80, Rows: 24})
					if err != nil {
						t.Fatal(err)
					}
					if err := seed.Close(); err != nil {
						t.Fatal(err)
					}
					binding.SessionID = entry.HostSessionID.Session
					binding.Generation = src.hash()
					binding.HelperCommand = ""
					opener.installed.Generation = proto.GenerationID(src.hash())
				} else {
					opener.client = dialInProcessHelper(t, discardLogger(t), connectionSvc)
				}
				if route == "staged-remote" {
					if err := pass.stageReadopt(ctx, binding); err != nil {
						t.Fatal(err)
					}
				}
				inv, err := pass.Readopt(ctx, binding)
				if err != nil || inv == nil {
					t.Fatalf("readopt: inventory=%v err=%v", inv, err)
				}
				sess, err := second.sess.Get(session.ID(binding.SessionID))
				if err != nil {
					t.Fatalf("binding must not prevent shell adoption: %v", err)
				}
				selectGit := helperGitFactory(far, func() *panedriver.Driver { return driver })
				if fail {
					// The shell remains available while the pane driver retries
					// the unconfirmed transport. The assertion is on the
					// recovery snapshot the wait found, not on the last one a
					// retry may already have replaced.
					var recovering panedriver.Snapshot
					waittest.WaitFor(t, "the connection recovery to be published", func() bool {
						for _, snap := range snapshots.any() {
							if snap.Transport.State == proto.ConnectionReconnecting &&
								snap.Helper.Reason == "transport-unverified" {
								recovering = snap
								return true
							}
						}
						return false
					})
					id, ok := driver.ConnectionID(binding.PaneID)
					if !ok || id != "unverified:"+binding.SessionID {
						t.Fatalf("failed binding published %q, known=%v", id, ok)
					}
					if recovering.SessionID != binding.SessionID ||
						recovering.Helper.State != panedriver.HelperUnavailable ||
						recovering.Reconnect != nil || recovering.Quality != nil || recovering.ShellFailure != nil {
						t.Fatalf("connection recovery = %+v", recovering)
					}
					selected := selectGit(sess)
					if selected.Factory != nil || selected.Refusal == nil || !strings.Contains(selected.Refusal.Message, "connection") {
						t.Fatalf("Git after failed binding = %+v", selected)
					}
				} else {
					id, ok := driver.ConnectionID(binding.PaneID)
					if !ok || id != "surviving-connection" {
						t.Fatalf("restored pane connection = %q, known=%v", id, ok)
					}
					waittest.WaitFor(t, "restored pane to publish current connection and serving helper", func() bool {
						got := snapshots.last()
						return got.SessionID == binding.SessionID && got.Transport.State == "connected" && got.Helper.State == panedriver.HelperServing
					})
					got := snapshots.last()
					if got.InstanceID != string(second.sess.InstanceID()) {
						t.Fatalf("instance = %q, want the replacement coordinator %q",
							got.InstanceID, second.sess.InstanceID())
					}
					selected := selectGit(sess)
					if selected.Factory == nil {
						t.Fatalf("Git selection = %+v", selected)
					}
					repo, outcome, err := selected.Factory.Open(ctx, fixtureRepo(t))
					if err != nil || outcome.State != git.OpenOK {
						t.Fatalf("Git open = %+v, %v", outcome, err)
					}
					if _, statusErr := repo.Status(ctx); statusErr != nil {
						t.Fatal(statusErr)
					}
					if closeErr := repo.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
					repo, outcome, err = selected.Factory.Open(ctx, t.TempDir())
					if repo != nil || err != nil || outcome.State != git.OpenNotARepository {
						t.Fatalf("not-repo = %+v, %v", outcome, err)
					}
				}
				if route != "local-daemon" {
					// Git's not-repository answer (or a connection-bind refusal)
					// must not close the separately adopted lifecycle carrier.
					attempt := lifecycle.AttemptID("after-git")
					shell.send(t, lifecycle.Event{Kind: lifecycle.KindStart, Start: &lifecycle.Start{AttemptID: &attempt, Command: "echo after-git"}})
					code := 0
					shell.send(t, lifecycle.Event{Kind: lifecycle.KindComplete, Complete: &lifecycle.Complete{ExitCode: &code, Fence: lifecycle.FenceNonce{3}}})
					waittest.WaitFor(t, "command after Git refusal to produce a completed block", func() bool { return len(second.emitter.completed()) > 0 })
					completed := second.emitter.completed()
					last := completed[len(completed)-1]
					if last.Attempt.Command != "echo after-git" || last.Attempt.ExitCode == nil || *last.Attempt.ExitCode != 0 {
						t.Fatalf("block after Git refusal = %+v", last.Attempt)
					}
				}
				if _, err := sess.Write([]byte("still usable\n")); err != nil {
					t.Fatalf("Git/binding refusal damaged shell input: %v", err)
				}
				select {
				case <-sess.Done():
					t.Fatal("Git/binding refusal ended adopted shell")
				default:
				}
			})
		}
	}
}

// TestReadoptReplaysPaneConnectionAndEnablesPanelsOverTheWire reproduces the
// full ALX-2541 scenario over the real WSServer + panedriver + farhelper +
// discovery scheduler chain:
//  1. A replacement coordinator readopts a live remote-helper session BEFORE
//     any WebSocket frontend connects.
//  2. panedriver publishes connected + helper: serving while no socket exists.
//  3. A fresh frontend connects over WebSocket, discovers the session via
//     sessions.live, and calls attach.
//  4. Over the real socket, the frontend receives pane.connection with
//     transport.state="connected" and helper.state="serving" (conforming to
//     pane.connection.schema.json), and Files, Ports and Git reach the helper.
func TestReadoptReplaysPaneConnectionAndEnablesPanelsOverTheWire(t *testing.T) {
	testReadoptConnectionOverTheWire(t, false)
}

func TestReadoptReconnectRecoversTheRegisteredShellOverTheWire(t *testing.T) {
	testReadoptConnectionOverTheWire(t, true)
}

func testReadoptConnectionOverTheWire(t *testing.T, requirePress bool) {
	t.Helper()
	home := storagetest.IsolateWithHome(t)
	ctx := t.Context()
	spawner := &lifecycleSpawner{}
	svc := helperWithIntegratedShells(t, spawner)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

	first := newIntegratedCoordinator(t, provider)
	binding := openHostedFixture(t, first.coordinator, "pane-restored")
	shell, _ := spawner.theShell(t)
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	waittest.WaitFor(t, "initial shell integration", func() bool { return len(first.emitter.any()) > 0 })
	first.quit()

	second := newIntegratedCoordinator(t, provider)
	logger := farHelperTestLogger(t)
	driver := panedriver.New(string(second.sess.InstanceID()), logger)
	driver.SetRetryBackoff(func(int) time.Duration { return 0 })
	var attempts atomic.Int32
	var allowBind atomic.Bool
	connectionSvc := &readoptConnectionService{refuse: func() bool {
		attempt := attempts.Add(1)
		return attempt == 1 || (requirePress && !allowBind.Load())
	}}
	readoptCtx := ctx
	if requirePress {
		connectionSvc.wantHost = "original-route.example"
		readoptCtx = withOpenSSHTarget(ctx, binding.Host, ssh.DialTarget{
			DialEndpoint: ssh.DialEndpoint{Host: connectionSvc.wantHost, User: "u", Port: 22},
		})
	}
	var connectionClient *helperclient.Client
	const installedGeneration = "generation-under-test"
	if requirePress {
		previous := fakeArtifacts{payload: []byte("helper that owns the recovering shell")}.hash()
		ep := startFakeLocalEndpointWith(t, endpoint.Dir(home), previous, connectionSvc)
		seed, err := helperlocal.Open(ctx, helperlocal.Config{
			Dir: ep.dir, Generation: proto.GenerationID(previous), Log: discardLogger(t),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = seed.Close() }()
		entry, err := seed.Spawn(ctx, proto.SpawnParams{Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		binding.SessionID = entry.HostSessionID.Session
		binding.Generation = previous
		binding.HelperCommand = ""
		connectionClient = dialInProcessHelper(t, discardLogger(t), &freshHelperConnectionService{})
	} else {
		connectionClient = dialInProcessHelper(t, discardLogger(t), connectionSvc)
	}
	source := newFarHelperConnections()
	files, filesErr := fshost.New(fslocal.New(), fshost.JournalConfig{
		Root: t.TempDir(), Hostname: "fixture", InstanceID: string(second.sess.InstanceID()),
	})
	if filesErr != nil {
		t.Fatal(filesErr)
	}
	t.Cleanup(func() { _ = files.Close() })
	seams := &gitFarSeams{t: t, peer: func(in io.Reader, out io.Writer) int {
		h := helperhost.New(in, out, syntheticArtifactHash, "readopt-panels", discardLogger(t))
		h.Register(files)
		h.Register(githost.New(gitlocal.NewFactory()))
		h.Register(portshost.New(&portsHostTools{}))
		if err := h.Serve(context.Background()); err != nil {
			return 1
		}
		return 0
	}}
	far := farhelper.New(farhelper.Config{
		Connections: source, Modes: &reviewModeStore{mode: hostmode.Helper}, Consents: &reviewConsentStore{},
		Probe: seams, Install: seams, Dial: seams, Log: logger,
	})
	defer far.Close()
	driver.SetHelperSource(paneHelperAxis{reg: far})
	opener := &localHelperOpener{
		log: discardLogger(t), registry: second.sess, dir: endpoint.Dir(home),
		installed: helperlocal.Installed{Binary: "/nonexistent/nocx-helper", Generation: installedGeneration},
		client:    connectionClient, sshTargets: &recordingResolver{}, paneConns: driver, farConnections: source,
	}
	defer opener.close()

	sched := discovery.NewScheduler(far, logger, nil)
	t.Cleanup(func() { _ = sched.Close() })

	ws := newSSHTestWSServer(logger, second.sess, nil,
		transport.WithDiscoveryScheduler(sched),
		transport.WithPaneConnectionPolicy(paneConnectionOwner{Driver: driver, opener: opener}),
		transport.WithGitRegistry(gitregistry.New()),
		transport.WithGitRepoFactory(gitlocal.NewFactory()),
		transport.WithGitHelperFactory(helperGitFactory(far, func() *panedriver.Driver { return driver })),
		transport.WithFilesystemRegistry(filesystem.New()),
		transport.WithFilesystemProviderFactory(filesystemProviderFactory(far, driver.SessionConnectionID)),
	)
	var snapshots helperAxisSnapshots
	driver.SetPublisher(func(s panedriver.Snapshot) {
		ws.PublishPaneConnection(paneConnectionWire(s))
		snapshots.add(s)
	})

	// Run readopt BEFORE ws.Start — the exact cold-start order of App.Start.
	pass := &readoptPass{
		registry: second.coordinator.reg,
		routes:   routesFor(binding),
		adopter:  ws,
		local:    opener,
	}
	inv, err := pass.Readopt(readoptCtx, binding)
	if err != nil || inv == nil {
		t.Fatalf("readopt: inventory=%v err=%v", inv, err)
	}
	waittest.WaitForDetail(t, "the surviving pane to recover or offer Reconnect", func() string {
		return fmt.Sprintf("%d bind attempts, last observation %+v", attempts.Load(), snapshots.last())
	}, func() bool {
		got := snapshots.last()
		if requirePress {
			return got.SessionID == binding.SessionID && got.Transport.Cause == panedriver.CauseReadoptBind && got.Reconnect != nil
		}
		return got.SessionID == binding.SessionID && got.Transport.State == "connected" && got.Helper.State == panedriver.HelperServing
	})

	if err := ws.Start(ctx); err != nil {
		t.Fatalf("ws.Start: %v", err)
	}
	defer func() { _ = ws.Stop(context.Background()) }()

	conn := dialTraceWSServer(t, ws)
	liveResp := callAppWS(t, conn, "sessions.live", map[string]any{}, 1)
	if liveResp.Error != nil {
		t.Fatalf("sessions.live: %+v", liveResp.Error)
	}
	var live struct {
		Sessions []struct {
			SessionID    string  `json:"sessionId"`
			InstanceID   string  `json:"instanceId"`
			SessionEpoch uint64  `json:"sessionEpoch"`
			PaneID       *string `json:"paneId"`
			ReplayFrom   uint64  `json:"replayFrom"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(liveResp.Result, &live); err != nil {
		t.Fatalf("unmarshal sessions.live: %v", err)
	}
	if len(live.Sessions) != 1 || live.Sessions[0].SessionID != binding.SessionID ||
		live.Sessions[0].PaneID == nil || *live.Sessions[0].PaneID != "pane-restored" {
		t.Fatalf("sessions.live = %+v, want readopted session on pane-restored", live.Sessions)
	}

	entry := live.Sessions[0]
	attachReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "attach",
		"params": map[string]any{
			"sessionId":    entry.SessionID,
			"instanceId":   entry.InstanceID,
			"sessionEpoch": entry.SessionEpoch,
			"offset":       entry.ReplayFrom,
		},
	})
	if err := conn.WriteMessage(websocket.TextMessage, attachReq); err != nil {
		t.Fatalf("send attach: %v", err)
	}

	schema := loadAppContractSchema(t, "pane.connection.schema.json")
	var attachAnswered bool
	var replayed *transport.PaneConnection
	deadline := time.Now().Add(5 * time.Second)
	for !attachAnswered || replayed == nil {
		_ = conn.SetReadDeadline(deadline)
		mt, data, readErr := conn.ReadMessage()
		if readErr != nil {
			t.Fatalf("reading attach response and replayed pane.connection (attach=%v replayed=%v): %v", attachAnswered, replayed != nil, readErr)
		}
		if mt != websocket.TextMessage {
			continue
		}
		var env struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.ID != nil && *env.ID == 2 {
			if env.Error != nil {
				t.Fatalf("attach refused: %+v", env.Error)
			}
			attachAnswered = true
		}
		if env.Method == "pane.connection" {
			if !attachAnswered {
				t.Fatal("pane.connection arrived before the attach response")
			}
			validateAppContract(t, schema, env.Params, "replayed readopt pane.connection")
			var obs transport.PaneConnection
			if err := json.Unmarshal(env.Params, &obs); err != nil {
				t.Fatalf("unmarshal pane.connection: %v", err)
			}
			if obs.PaneID == "pane-restored" {
				replayed = &obs
			}
		}
	}
	if requirePress {
		if replayed.Transport.State != "failed" || replayed.Transport.Cause != "readopt-bind" ||
			replayed.Reconnect == nil || replayed.Reconnect.EndsShells != 0 ||
			replayed.SessionID != binding.SessionID {
			t.Fatalf("replayed failed binding = %+v", *replayed)
		}
		survivor, err := second.sess.Get(session.ID(binding.SessionID))
		if err != nil {
			t.Fatal(err)
		}
		before := attempts.Load()
		if before != 5 {
			t.Fatalf("binds = %d, want one startup bind and four automatic retries", before)
		}
		press := callAppWS(t, conn, "pane.reconnect", map[string]any{
			"paneId": "pane-restored", "connectionEpoch": replayed.ConnectionEpoch,
		}, 7)
		if press.Error != nil {
			t.Fatalf("pane.reconnect: %+v", press.Error)
		}
		waittest.WaitFor(t, "a failed Reconnect to restore the offer", func() bool {
			got := snapshots.last()
			return got.ConnectionEpoch > replayed.ConnectionEpoch && got.Transport.Cause == panedriver.CauseReadoptBind && got.Reconnect != nil
		})
		stale := callAppWS(t, conn, "pane.reconnect", map[string]any{
			"paneId": "pane-restored", "connectionEpoch": replayed.ConnectionEpoch,
		}, 8)
		if stale.Error == nil {
			t.Fatal("an older Reconnect offer was accepted twice")
		}
		allowBind.Store(true)
		press = callAppWS(t, conn, "pane.reconnect", map[string]any{
			"paneId": "pane-restored", "connectionEpoch": snapshots.last().ConnectionEpoch,
		}, 9)
		if press.Error != nil {
			t.Fatalf("second pane.reconnect: %+v", press.Error)
		}
		waittest.WaitFor(t, "Reconnect to restore the binding on the same session", func() bool {
			got := snapshots.last()
			return got.SessionID == binding.SessionID && got.ConnectionID == "surviving-connection" &&
				got.Transport.State == "connected" && got.Helper.State == panedriver.HelperUnavailable
		})
		after, err := second.sess.Get(session.ID(binding.SessionID))
		if err != nil || after != survivor || attempts.Load() != before+2 {
			t.Fatalf("Reconnect changed the session or made extra bindings: %v, %d attempts", err, attempts.Load())
		}
		return
	}
	if replayed.Transport.State != "connected" || replayed.Helper.State != "serving" ||
		replayed.ConnectionID != "surviving-connection" || replayed.SessionID != binding.SessionID {
		t.Fatalf("replayed pane.connection = %+v, want connected/serving on surviving-connection", *replayed)
	}

	// Ports RPC must recognize the restored pane record and its connection id.
	portsResp := callAppWS(t, conn, "ports.sample", map[string]any{"paneId": "pane-restored"}, 3)
	if portsResp.Error != nil {
		t.Fatalf("ports.sample on readopted pane failed: %+v", portsResp.Error)
	}
	var ports portsStatusWire
	if err := json.Unmarshal(portsResp.Result, &ports); err != nil {
		t.Fatalf("unmarshal ports.sample: %v", err)
	}
	if ports.PaneID != "pane-restored" || len(ports.Discovery.Listeners) != 1 ||
		ports.Discovery.Listeners[0].Port != 6768 {
		t.Fatalf("recovered pane did not sample its helper's listener: %+v", ports)
	}

	root := fixtureRepo(t)
	gitResp := callAppWS(t, conn, "git.open", map[string]any{"sessionId": entry.SessionID, "cwd": root}, 4)
	var openedGit struct{ State string }
	if err := json.Unmarshal(gitResp.Result, &openedGit); gitResp.Error != nil || err != nil || openedGit.State != "ok" {
		t.Fatalf("git.open on readopted pane: %s, %+v, %v", gitResp.Result, gitResp.Error, err)
	}
	filesResp := callAppWS(t, conn, "files.open", map[string]any{"sessionId": entry.SessionID, "rootPath": root}, 5)
	var openedFiles struct{ BindingID string }
	if err := json.Unmarshal(filesResp.Result, &openedFiles); filesResp.Error != nil || err != nil || openedFiles.BindingID == "" {
		t.Fatalf("files.open on readopted pane: %s, %+v, %v", filesResp.Result, filesResp.Error, err)
	}
	list := callAppWS(t, conn, "files.list", map[string]any{"bindingId": openedFiles.BindingID, "path": root, "limit": 100}, 6)
	if list.Error != nil || !strings.Contains(string(list.Result), `"name":"f.txt"`) {
		t.Fatalf("files.list on readopted pane: %s, %+v", list.Result, list.Error)
	}
}

var _ helperhost.Service = (*readoptConnectionService)(nil)

// freshHelperConnectionService is the daemon this build installed, met right
// after an update: it can name the hold a destination's shell will ride, and
// it has never dialled that destination, so the table it reports is empty.
//
// That is the whole of what an update changes for a live pane. The shell and
// the ssh connection carrying it stay in the PREVIOUS generation's daemon,
// which is still serving its own socket; the installed one answers every
// question about the connection except the one that matters.
type freshHelperConnectionService struct{}

func (*freshHelperConnectionService) Name() string { return proto.ServiceSSH }

func (*freshHelperConnectionService) Ops() []string {
	return []string{proto.OpConnection, proto.OpConnections}
}

func (*freshHelperConnectionService) ParamsSchema(op string) *helperhost.Schema {
	if op == proto.OpConnection {
		return helperhost.SchemaFor(proto.ConnectionParams{})
	}
	return helperhost.SchemaFor(proto.ConnectionsParams{})
}

func (s *freshHelperConnectionService) Call(_ context.Context, op string, raw json.RawMessage) (any, error) {
	switch op {
	case proto.OpConnections:
		return proto.ConnectionsResult{}, nil
	case proto.OpConnection:
		var p proto.ConnectionParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		// The hold is named; nothing has been dialled, so no observation exists.
		return proto.ConnectionResult{ConnectionID: "surviving-connection"}, nil
	}
	return nil, fmt.Errorf("fresh helper: unsupported op %q", op)
}

var _ helperhost.Service = (*freshHelperConnectionService)(nil)

// TestAPaneReadoptedFromThePreviousHelperGenerationIsConfirmedByItsOwnDaemon is
// the update scenario of nocx-j5e11, end to end through the readopt pass.
//
// A person updates nocx with a live SSH tab. The new build installs a new
// helper generation and starts it; the previous generation is still serving
// the socket named after it, still holding the shell AND the ssh connection
// that carries it. The replacement coordinator re-adopts the shell from that
// generation — and then has to restore the pane's connection fact.
//
// Asking the INSTALLED generation is what produced the owner's screen: it names
// a connection it never dialled, `RebindReadopt`'s requireFact refuses, five
// attempts in a row fail, and a red `Failed · could not restore the SSH
// connection` lands over a terminal that is still drawing htop. The fact
// exists — in the daemon that holds the shell — so that is who is asked, and
// the pane comes back confirmed.
func TestAPaneReadoptedFromThePreviousHelperGenerationIsConfirmedByItsOwnDaemon(t *testing.T) {
	home := storagetest.IsolateWithHome(t)
	ctx := t.Context()
	spawner := &lifecycleSpawner{}
	svc := helperWithIntegratedShells(t, spawner)
	provider := &fakeLaneProvider{owner: t.Name(), peer: sharedHelperPeer(t, svc)}

	first := newIntegratedCoordinator(t, provider)
	binding := openHostedFixture(t, first.coordinator, "pane-restored")
	shell, _ := spawner.theShell(t)
	shell.drain()
	shell.send(t, lifecycle.Event{Kind: lifecycle.KindHello, Hello: &lifecycle.Hello{Shell: "bash"}})
	waittest.WaitFor(t, "initial shell integration", func() bool { return len(first.emitter.any()) > 0 })
	first.quit()

	second := newIntegratedCoordinator(t, provider)
	logger := farHelperTestLogger(t)
	driver := panedriver.New(string(second.sess.InstanceID()), logger)
	var snapshots helperAxisSnapshots
	driver.SetPublisher(snapshots.add)
	source := newFarHelperConnections()

	// The generation that holds the shell and its connection: a real local
	// daemon with a session and the ssh table that pane rides.
	previous := fakeArtifacts{payload: []byte("helper generation that holds the shell")}.hash()
	held := &readoptConnectionService{}
	previousEnd := startFakeLocalEndpointWith(t, endpoint.Dir(home), previous, held)
	seed, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir: previousEnd.dir, Generation: proto.GenerationID(previous), Log: discardLogger(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := seed.Spawn(ctx, proto.SpawnParams{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := seed.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	// The generation this build installed: serving, and knowing nothing.
	installed := fakeArtifacts{payload: []byte("helper generation this build installed")}.hash()
	fresh := &freshHelperConnectionService{}
	startFakeLocalEndpointWith(t, endpoint.Dir(home), installed, fresh)

	binding.SessionID = entry.HostSessionID.Session
	binding.Generation = previous
	binding.HelperCommand = ""

	adopter := &stubAdopter{}
	pass := readoptFixture(t, second.coordinator, routesFor(binding), adopter)
	opener := &localHelperOpener{
		log: discardLogger(t), registry: second.sess, dir: endpoint.Dir(home),
		installed:  helperlocal.Installed{Binary: "/nonexistent/nocx-helper", Generation: proto.GenerationID(installed)},
		sshTargets: &recordingResolver{}, paneConns: driver, farConnections: source,
	}
	defer opener.close()
	pass.local = opener

	inv, err := pass.Readopt(ctx, binding)
	if err != nil || inv == nil {
		t.Fatalf("readopt: inventory=%v err=%v", inv, err)
	}
	if adopted := adopter.adoptedIDs(); len(adopted) != 1 {
		t.Fatalf("the shell was not taken back: %v", adopter.failure())
	}

	waittest.WaitFor(t, "the restored pane to be confirmed by the daemon that holds it", func() bool {
		got := snapshots.last()
		return got.SessionID == binding.SessionID && got.Transport.State == proto.ConnectionConnected &&
			got.ConnectionID == "surviving-connection" && got.Helper.State == panedriver.HelperUnavailable
	})
	oldClient, err := opener.readoptTransportClient(ctx, previous)
	if err != nil {
		t.Fatal(err)
	}
	newClient, _, err := opener.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if oldClient.InstanceID() == newClient.InstanceID() {
		t.Fatal("the two generations announced the same instance")
	}
	if got := held.tableReads.Load(); got != 1 {
		t.Fatalf("the old helper's table was read %d times, want one", got)
	}
	driver.BindFrom(newClient.InstanceID(), "new-pane", "surviving-connection")
	if _, _, ok := driver.HelperConnection(binding.PaneID); ok {
		t.Fatal("retained pane can acquire the installed helper's route")
	}
	if _, _, ok := driver.HelperConnection("new-pane"); !ok {
		t.Fatal("new pane lost the installed helper's route")
	}
	if _, ok := driver.SessionConnectionID(binding.PaneID, binding.SessionID); ok {
		t.Fatal("retained pane can acquire the installed helper's Files route")
	}
	driver.ApplyFrom(newClient.InstanceID(), proto.ConnectionStateEvent{
		ConnectionID: "surviving-connection", Seq: 1, State: proto.ConnectionFailed, Cause: "auth-rejected",
	})
	peer := held.subscriber.Load()
	if peer == nil {
		t.Fatal("the old helper has no subscriber")
	}
	if err := peer.SendNotification(proto.Notification{
		Service: proto.ServiceSSH, Event: proto.EventConnectionState,
		Params: farHelperSummary("surviving-connection", 8, 3, proto.ConnectionConnected, 1, "host.example", "u", "SHA256:test-host").Connection,
	}); err != nil {
		t.Fatal(err)
	}
	waittest.WaitFor(t, "new observations from the old daemon reach the original pane", func() bool {
		got := snapshots.last()
		return got.SessionID == binding.SessionID && got.ConnectionSequence == 8 &&
			got.Transport.State == proto.ConnectionConnected
	})

	for _, snap := range snapshots.any() {
		if snap.SessionID == binding.SessionID && snap.Transport.State == proto.ConnectionFailed {
			t.Fatalf("a live shell was reported as failed: %+v", snap)
		}
	}
	if id, known := driver.ConnectionID(binding.PaneID); !known || id != "surviving-connection" {
		t.Fatalf("restored pane connection = %q, known=%v", id, known)
	}
}

type recordingReconnectService struct {
	readoptConnectionService
	requested atomic.Uint64
}

func (*recordingReconnectService) Ops() []string {
	return []string{proto.OpConnections, proto.OpReconnect}
}

func (s *recordingReconnectService) ParamsSchema(op string) *helperhost.Schema {
	if op == proto.OpReconnect {
		return helperhost.SchemaFor(proto.ReconnectParams{})
	}
	return s.readoptConnectionService.ParamsSchema(op)
}

func (s *recordingReconnectService) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	if op != proto.OpReconnect {
		return s.readoptConnectionService.Call(ctx, op, raw)
	}
	var p proto.ReconnectParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	s.requested.Store(p.ExpectedSeq)
	return proto.ReconnectResult{Registered: true}, nil
}

func TestReconnectReopensTheOlderTransportCarrierWithoutChangingDaemon(t *testing.T) {
	for _, sameDaemon := range []bool{true, false} {
		name := "same instance"
		if !sameDaemon {
			name = "replacement instance"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			dir := endpoint.Dir(storagetest.IsolateWithHome(t))
			generation := fakeArtifacts{payload: []byte("retained helper transport")}.hash()
			service := &recordingReconnectService{}
			startFakeLocalEndpointWith(t, dir, generation, service)

			instance := generation
			if !sameDaemon {
				instance = "a previous process at this endpoint"
			}
			serverConn, clientConn := net.Pipe()
			t.Cleanup(func() { _ = serverConn.Close() })
			peer := helperhost.New(serverConn, serverConn, generation, instance, discardLogger(t))
			go func() { _ = peer.Serve(ctx) }()
			carrier, err := helperclient.Dial(ctx, helperclient.Config{
				Exec: helperclient.NewSocketConn(clientConn), ExpectHash: generation, Log: discardLogger(t),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = carrier.Close() })
			driver := panedriver.New("coordinator", farHelperTestLogger(t))
			driver.BindFrom(instance, "pane-restored", "surviving-connection")
			opener := &localHelperOpener{
				log: discardLogger(t), dir: dir, paneConns: driver,
				olderTransport: map[proto.GenerationID]*helperclient.Client{proto.GenerationID(generation): carrier},
			}
			defer opener.close()
			if err = serverConn.Close(); err != nil {
				t.Fatal(err)
			}
			waittest.WaitFor(t, "the old subscription carrier to report loss", func() bool {
				select {
				case <-carrier.Done():
					return true
				default:
					return false
				}
			})

			const offeredSeq = uint64(17)
			err = opener.registerTargetReconnect(ctx, "pane-restored", ssh.DialTarget{
				DialEndpoint: ssh.DialEndpoint{Host: "host.example", User: "u", Port: 22},
			}, offeredSeq)
			if sameDaemon {
				if err != nil || service.requested.Load() != offeredSeq || service.tableReads.Load() != 1 {
					t.Fatalf("same helper reconnect = %v, seq %d, table reads %d", err, service.requested.Load(), service.tableReads.Load())
				}
			} else if !errors.Is(err, helperclient.ErrLost) || service.requested.Load() != 0 {
				t.Fatalf("replacement helper reconnect = %v, seq %d", err, service.requested.Load())
			}
		})
	}
}
