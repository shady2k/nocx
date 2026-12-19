//go:build nocx_local_ssh

package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pkg/sftp"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/host"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/helper/sshconn"
	"github.com/shady2k/nocx/internal/helper/sshdial"
	"github.com/shady2k/nocx/internal/helper/sshsvc"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

type liveHostedCwdResolver struct {
	host   string
	config *ssh.ConnectConfig
}

func withLiveSessionHome(path string) liveSshdOption {
	return func(c *liveSshdConfig) { c.sessionHome = path }
}

func (r liveHostedCwdResolver) Resolve(_ string) (string, *ssh.ConnectConfig, error) {
	return r.host, r.config, nil
}

func TestLiveSSHDSFTPStartsInTheFixtureHome(t *testing.T) {
	fx := startLiveSshd(t, true)
	conn, err := gossh.Dial("tcp", fx.addr, &gossh.ClientConfig{
		User:            fx.user,
		Auth:            []gossh.AuthMethod{gossh.PublicKeys(fx.signer)},
		HostKeyCallback: gossh.FixedHostKey(fx.hostKey),
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial live sshd: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	sftpClient, err := sftp.NewClient(conn)
	if err != nil {
		t.Fatalf("start SFTP: %v", err)
	}
	t.Cleanup(func() { _ = sftpClient.Close() })

	home, err := sftpClient.RealPath(".")
	if err != nil {
		t.Fatalf("resolve the SFTP install home: %v", err)
	}
	want, err := filepath.EvalSymlinks(fx.home)
	if err != nil {
		t.Fatalf("resolve the fixture home: %v", err)
	}
	if home != want {
		t.Fatalf("SFTP resolved the install home to %q, want %q", home, want)
	}
}

func TestARealRemoteCDReachesTheAttachedRendererAsCwdMetadata(t *testing.T) {
	shortRoot, err := os.MkdirTemp("/tmp", "nx")
	if err != nil {
		t.Fatalf("short fixture root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortRoot) })
	home := filepath.Join(shortRoot, "h")
	source := realHelperArtifacts(t)
	platform := deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	installedPath := deploy.InstalledPath(home, platform, source.hash())
	// Stop the SSH stand and its in-flight work before looking up the daemon.
	t.Cleanup(func() { endTheDaemon(t, installedPath) })
	fx := startLiveSshd(t, true, withLiveSessionHome(home))
	// This journey starts with the Helper already deployed. Cold deployment
	// waits for a working SSH shell and is covered by the slow-preparation test.
	if _, _, installErr := deploy.Ensure(t.Context(), helperlocal.FS{}, source, home, platform, nil); installErr != nil {
		t.Fatalf("seed the installed far helper: %v", installErr)
	}
	logger := logtest.Slog(t)
	sshLog := log.NewSlogAdapter(logger)
	signerBlock, err := gossh.MarshalPrivateKey(fx.clientRaw, "")
	if err != nil {
		t.Fatalf("marshal fixture key: %v", err)
	}
	key := liveFixtureKeyResolver{pem: pem.EncodeToMemory(signerBlock)}
	// The fixture's host key goes where the client looks for it: this test's
	// own $HOME, written by the fixture itself.
	fx.knownHostsPath(t)
	rc, err := ssh.NewReal(sshLog)
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	t.Cleanup(func() { _ = rc.Close() })

	// This is the real local helper protocol and SSH spawner. The only fake
	// endpoint is absent: its SSH service dials the real live-sshd above.
	helperEnd, coordEnd := net.Pipe()
	dialer, err := sshdial.New(logger)
	if err != nil {
		t.Fatalf("sshdial.New: %v", err)
	}
	sshService := sshsvc.New(sshconn.New(dialer, log.NewSlogAdapter(logger)), logger)
	sessions := helpersession.New(helpersession.Options{
		Generation: filesFixtureGenera,
		Spawner:    &scriptedSpawner{},
		SSHSpawner: helpersession.NewSSHSpawner(sshService, logger),
		Log:        logger,
	})
	// The daemon ends with the test, so the sessions it holds do too
	// (nocx-1ebrs.66.1.29).
	t.Cleanup(sessions.Close)
	engine := host.New(helperEnd, helperEnd, filesFixtureGenera, "cwd-wire-helper", logger)
	engine.Register(sshService)
	engine.Register(sessions)
	unbind := sessions.Bind(engine)
	t.Cleanup(unbind)
	helperCtx, stopHelper := context.WithCancel(context.Background())
	helperDone := make(chan struct{})
	go func() { defer close(helperDone); _ = engine.Serve(helperCtx) }()
	t.Cleanup(func() {
		stopHelper()
		select {
		case <-helperDone:
		case <-time.After(5 * time.Second):
			t.Error("helper did not stop")
		}
	})
	driver := panedriver.New("cwd-wire-instance", sshLog)
	observations := make(chan panedriver.Snapshot, 128)
	const firstPaneID = "first-helper-pane"
	const paneID = "far-helper-pane"
	driver.SetPublisher(func(s panedriver.Snapshot) {
		if s.PaneID == paneID {
			observations <- s
		}
	})
	farConns := newFarHelperConnections()
	peer, err := helperclient.Dial(helperCtx, helperclient.Config{
		OnConnectionEvent: helperConnectionEvents(driver, farConns),
		Exec:              helperclient.NewSocketConn(coordEnd), ExpectHash: filesFixtureGenera,
		SentinelTTL: 5 * time.Second,
		Reverse:     helperReverseHandlers(rc, key, &helperPrompt{log: logger}, nil, logger),
		Log:         logger,
	})
	if err != nil {
		t.Fatalf("helperclient.Dial: %v", err)
	}
	t.Cleanup(func() { _ = peer.Close() })

	registry := session.New(sshLog, nil)
	fingerprint := gossh.FingerprintSHA256(fx.hostKey)
	modes := newTestHostModes(t)
	mustRecordHostMode(t, modes, fingerprint, hostmode.Helper)
	opener := &localHelperOpener{
		paneConns: driver, farConnections: farConns, modes: modes,
		log: logger, registry: registry, client: peer, sshTargets: rc,
		dir: t.TempDir(), installed: helperInstalledStub(),
		// The CWD journey requires the real prompt_ready event. A fake clock
		// keeps CI scheduling from selecting Plain before that event arrives.
		orderClock: hostconntest.New(),
	}
	lifePub := lifecyclepub.New(lifecycle.New(lifecycle.Options{}))
	opener.kernel = lifePub
	overHelper := &sshOverHelper{local: opener, resolve: rc, log: logger}
	probes := &helperProbes{local: opener, resolve: rc}
	leases := installLeaseRoutes{viaLocal: overHelper, probes: probes}
	consents, installs := testConsentStoresFor(t, fingerprint)
	far := farhelper.New(farhelper.Config{
		Connections: farConns, Modes: modes, Consents: consents,
		Probe:   &farHelperProbe{local: opener, source: source},
		Install: &farHelperInstall{local: opener, over: overHelper, source: source, installs: installs},
		Dial:    &farHelperDial{over: overHelper, log: logger}, Log: sshLog,
	})
	t.Cleanup(far.Close)
	helperReg := newHostedShellRegistry(leases, source, consents, logger)
	helperReg.far = far
	helperReg.modes = modes
	helperReg.registry = registry
	helperReg.lifecycle = lifePub
	db := openLayoutStore(t)
	// The lifecycle cursor persists against the session binding created by
	// the open. Put both panes in the same layout store the transport uses.
	const tabID = "live-sshd-cwd-tab"
	if _, createErr := db.Layout().CreateWorkspace(t.Context(),
		content.Workspace{ID: content.DefaultWorkspaceID, Name: "default"},
		content.Tab{ID: tabID, WorkspaceID: content.DefaultWorkspaceID, Layout: content.LayoutRow},
		content.Pane{ID: firstPaneID, TabID: tabID, Cwd: "/", Kind: content.PaneSSH, SizeShare: 1},
	); createErr != nil {
		t.Fatalf("create initial SSH pane: %v", createErr)
	}
	if _, createErr := db.Layout().CreatePane(t.Context(), content.Pane{
		ID: paneID, TabID: tabID, Cwd: "/", Kind: content.PaneSSH, SizeShare: 1,
	}); createErr != nil {
		t.Fatalf("create cwd pane: %v", createErr)
	}
	helperReg.lifecycleCursors = db.Ledger()
	helperReg.bindings = db.Ledger()
	hosted := &hostedOpeners{local: opener, remote: helperReg}
	shint := shellintegration.New(sshLog)
	installer := &remoteInstallerAdapter{inner: shint, bundle: &helperBundlePublisher{
		probes: probes, channels: overHelper, publish: shint, log: logger,
	}}
	resolverConfig := &ssh.ConnectConfig{
		User: fx.user, AuthMode: "publicKey", Secrets: key,
		KeySecretID: liveFixtureKeyRef, AuthorizedEndpoint: fx.addr,
		Shell: ssh.ShellBash, RemoteInstaller: installer,
	}
	resolver := liveHostedCwdResolver{host: fx.addr, config: resolverConfig}
	ws := newSSHTestWSServer(sshLog, registry, resolver,
		transport.WithContentDB(db),
		transport.WithHelperSessionOpener(hosted),
		transport.WithRemoteHelperPruner(helperPruner{far: far, reg: helperReg, over: overHelper, probes: probes, installs: installs}),
		// The removal's own two seams: the closer that ends this coordinator's
		// sessions, and the capability that takes the generation hold.
		transport.WithHelperChannelCloser(farHelperCloser{far: far, reg: helperReg, installs: installs, probe: overHelper.probeUninstallGeneration}),
		transport.WithRemoteHelperUninstaller(helperPruner{far: far, reg: helperReg, over: overHelper, probes: probes, installs: installs}),
		transport.WithHelperInstallStore(installs),
		transport.WithLifecyclePublisher(lifePub),
		transport.WithRemoteLauncher(&remoteLauncherAdapter{inner: shellintegration.NewRemoteLauncher(), logger: sshLog}),
	)
	helperReg.publishScreen = ws.PublishScreenFrame
	lifePub.SetEmitter(ws)
	if startErr := ws.Start(context.Background()); startErr != nil {
		t.Fatalf("start WSServer: %v", startErr)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })

	// In helper mode the first pane is already owned by the installed helper.
	firstCtx, cancelFirst := context.WithTimeout(t.Context(), time.Minute)
	first, err := ws.OpenSession(firstCtx, transport.OpenSpec{
		Kind: "ssh", ProfileID: "live-sshd-cwd", PaneID: firstPaneID, Cols: 100, Rows: 30,
	})
	cancelFirst()
	if err != nil {
		t.Fatalf("open initial SSH pane: %v", err)
	}
	firstSID := first.Session.ID()
	t.Cleanup(func() {
		_ = registry.EndSession(firstSID)
		helperReg.SessionEnded(firstSID)
	})
	connectionID, bound := driver.SessionConnectionID(firstPaneID, string(firstSID))
	if !bound || first.Hosted == nil || first.Hosted.HelperCommand != installedPath || first.Hosted.Fingerprint != fingerprint {
		t.Fatalf("initial SSH pane did not open through the installed far helper: bound=%t, hosted=%+v", bound, first.Hosted)
	}
	if first.Hosted.IntegrationStatus != transport.IntegrationIntegrated {
		t.Fatalf("initial helper shell did not prove readiness: %q", first.Hosted.IntegrationStatus)
	}
	firstLease, serving := far.Serving(connectionID)
	if !serving {
		status, _ := far.Axis(connectionID)
		t.Fatalf("the initial pane's helper is not serving: %+v", status)
	}
	if _, statErr := os.Stat(installedPath); statErr != nil {
		t.Fatalf("far helper was not installed under the SSH fixture home: %v", statErr)
	}
	if pids := helperDaemonPIDs(t, installedPath); len(pids) != 1 {
		t.Fatalf("running far helper under the SSH fixture home: got PIDs %v, want one daemon", pids)
	}
	firstHostID := helperclient.HostSessionID{Generation: source.hash(), Session: string(firstSID)}
	inventory, err := firstLease.Client().Sessions(t.Context())
	if err != nil {
		t.Fatalf("read the serving far helper's inventory: %v", err)
	}
	if !slices.ContainsFunc(inventory, func(entry helperclient.SessionEntry) bool {
		return entry.HostSessionID == firstHostID && entry.Launch != nil && entry.Launch.Pid > 0 && entry.Exit == nil
	}) {
		t.Fatalf("the installed far helper does not own a live shell for the initial pane %v", firstHostID)
	}
	t.Run("panel operations reach the installed SSH helper", func(t *testing.T) {
		lease, acquireErr := far.Acquire(t.Context(), connectionID)
		if acquireErr != nil {
			t.Fatal(acquireErr)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var result proto.PanelExecResult
		execErr := lease.Client().CallCancellableRead(ctx, proto.ServicePanel, proto.OpPanelExec,
			proto.PanelExecParams{Line: "printf helper && exit 7"}, &result)
		if execErr != nil || string(result.Stdout) != "helper" || result.Exit != 7 {
			t.Fatalf("far helper exec = %+v, %v", result, execErr)
		}
		if runtime.GOOS != "linux" {
			return
		}
		var snapshot strings.Builder
		_, streamErr := lease.Client().OpenPanelStream(ctx, proto.PanelStreamParams{Kind: "monitor.sample"}, func(p []byte) bool {
			snapshot.Write(p)
			return !strings.Contains(snapshot.String(), "@@end\n")
		})
		if !errors.Is(streamErr, context.Canceled) || !strings.Contains(snapshot.String(), "@@stat\ncpu") {
			t.Fatalf("far helper monitor did not deliver a complete Linux snapshot: %v", streamErr)
		}
	})

	// A consent-required attempt settles the provisional binding before the
	// renderer retries the same pane after the person answers.
	generation := driver.Bind(paneID, "pending:"+paneID)
	driver.FailOpening(paneID, generation, nil)
	for len(observations) > 0 {
		<-observations
	}
	// An open retried after local-helper replacement must not reuse the
	// retiring client's binding, even when the destination has not changed.
	retryCtx, cancelRetry := context.WithTimeout(t.Context(), time.Minute)
	defer cancelRetry()
	openCtx := context.WithValue(retryCtx, sshPaneBindingKey{}, sshPaneBinding{
		client: &helperclient.Client{}, connectionID: "retired-connection", generation: generation,
	})
	opened, err := ws.OpenSession(openCtx, transport.OpenSpec{
		Kind: "ssh", ProfileID: "live-sshd-cwd", PaneID: paneID, Cols: 100, Rows: 30,
	})
	if err != nil {
		t.Fatalf("open helper-hosted SSH session: %v", err)
	}
	sid := opened.Session.ID()
	t.Cleanup(func() {
		_ = registry.EndSession(sid)
		helperReg.SessionEnded(sid)
	})
	if opened.Hosted == nil || opened.Hosted.HelperCommand != installedPath || opened.Hosted.Fingerprint != fingerprint {
		t.Fatalf("SSH pane did not open through the serving far helper: %+v", opened.Hosted)
	}
	// Leave the cwd pane as the last session so closing it in the uninstall
	// case can drain the daemon.
	if closeErr := firstLease.Client().CloseSession(t.Context(), firstHostID); closeErr != nil {
		t.Fatalf("close the initial SSH pane on the serving helper: %v", closeErr)
	}
	var adopted panedriver.Snapshot
	for len(observations) > 0 {
		adopted = <-observations
	}
	if adopted.Transport.State != "connected" || adopted.SessionID != string(sid) || adopted.Generation <= generation {
		t.Fatalf("far helper pane observation = %+v, want connected with session %s", adopted, sid)
	}
	conn := dialTestWSServer(t, ws)
	attachAndAckRenderer(t, conn, string(sid))
	readyCtx, readyCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer readyCancel()
	ready, err := ws.AwaitIntegration(readyCtx, sid)
	if err != nil {
		t.Fatalf("wait for the real shell's integration readiness: %v", err)
	}
	if !ready.Registered || ready.Status != transport.IntegrationIntegrated {
		t.Fatalf("integration readiness = %+v, want an integrated shell", ready)
	}

	target := filepath.Join(t.TempDir(), "remote-cwd")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("mkdir cwd: %v", err)
	}
	const marker = "NOCX_REAL_REMOTE_CWD_PROBE"
	command := "cd '" + target + "' && printf '" + marker + ":%s\\n' \"$PWD\"\n"
	if _, err := opened.Session.Write([]byte(command)); err != nil {
		t.Fatalf("write real cd and proof command: %v", err)
	}

	sidBytes, decodeErr := hex.DecodeString(string(sid))
	if decodeErr != nil || len(sidBytes) != 16 {
		t.Fatalf("invalid session id %q: %v", sid, decodeErr)
	}
	var expectedSID [16]byte
	copy(expectedSID[:], sidBytes)
	var output strings.Builder
	var streamOffset uint64
	deadline := time.Now().Add(40 * time.Second)
	if err := conn.SetReadDeadline(deadline); err != nil {
		t.Fatalf("set public websocket read deadline: %v", err)
	}
	for time.Now().Before(deadline) {
		messageType, payload, err := conn.ReadMessage()
		if err != nil {
			if netErr, ok := err.(interface{ Timeout() bool }); ok && netErr.Timeout() {
				break
			}
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) || strings.Contains(err.Error(), "unexpected EOF") {
				break
			}
			t.Fatalf("read active session public wire: %v", err)
		}
		if messageType != websocket.BinaryMessage {
			continue
		}
		frame, err := transport.DecodeFrame(payload)
		if err != nil {
			t.Fatalf("decode active session public frame: %v", err)
		}
		if frame.SessionID != expectedSID {
			continue
		}
		if frame.MsgType == transport.MsgTypeData {
			output.Write(frame.Payload)
			streamOffset += uint64(len(frame.Payload))
			sendPublicAck(t, conn, string(sid), streamOffset)
			continue
		}
		if frame.MsgType != transport.MsgTypeMetadata {
			continue
		}
		var doc struct {
			Revision uint64 `json:"revision"`
			State    struct {
				Cwd *struct {
					Path string `json:"path"`
				} `json:"cwd"`
			} `json:"state"`
		}
		if err := json.Unmarshal(frame.Payload, &doc); err != nil {
			t.Fatalf("decode metadata frame: %v\n%s", err, frame.Payload)
		}
		if doc.State.Cwd != nil && strings.TrimSuffix(doc.State.Cwd.Path, "/") == strings.TrimSuffix(target, "/") {
			assertLiveHelperPrune(t, ws, installs, helperReg, sid, fingerprint, installedPath, fx.user+"@"+fx.addr)
			assertLiveHelperUninstall(t, uninstallCase{
				ws: ws, logger: logger, resolver: resolver, host: fx.addr, profileID: "live-sshd-cwd",
				cfg: resolverConfig, fingerprint: fingerprint, installed: installedPath,
				installs: installs, reg: helperReg, sid: sid,
				pruner: helperPruner{far: far, reg: helperReg, over: overHelper, probes: probes, installs: installs},
			})
			return
		}
	}
	if !strings.Contains(output.String(), marker+":"+target) {
		t.Fatalf("remote shell did not prove `cd` on its public type-1 stream; output=%q", output.String())
	}
	t.Fatalf("real remote shell emitted the cd proof on type-1, but no public type-2 frame carried cwd %q for active session %s", target, sid)
}

func assertLiveHelperPrune(t *testing.T, ws *transport.WSServer, installs *consent.InstallStore, reg *helperRegistry, sid session.ID, fingerprint, installed, identity string) {
	t.Helper()
	active := filepath.Dir(installed)
	root := filepath.Dir(active)
	record := func(dir string, observedAt time.Time) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		// The recorded ROUTE is what an uninstall re-proves before it closes
		// the generation's sessions, so the fixture states it: a record with
		// no identity is one the closer cannot check, and it refuses rather
		// than dialling a route it cannot confirm.
		// The generation is the name's content hash — the same expression the
		// installer builds the directory with — because a record without one
		// names no binary for the closer to dial.
		name := filepath.Base(dir)
		if err := installs.Record(consent.Install{
			Fingerprint: fingerprint, Identity: identity, Path: dir,
			Hash: name[len(name)-64:], InstalledAt: observedAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		record(filepath.Join(root, fmt.Sprintf("47-linux-amd64-%064x", i)), time.Unix(1, 0))
	}
	lockAware := filepath.Join(root, fmt.Sprintf("%s-linux-amd64-%064x", proto.Version, 11))
	record(lockAware, time.Unix(1, 0))
	binary, readErr := os.ReadFile(installed)
	if readErr != nil {
		t.Fatal(readErr)
	}
	//nolint:gosec // A separate copy of the real helper exercises the SSH exec and host lock.
	if writeErr := os.WriteFile(deploy.InstalledBinary(lockAware), binary, 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}
	conn := dialTestWSServer(t, ws)
	call := func(keep string, removed, busy int) {
		t.Helper()
		request := map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "shell.footprint.helperPrune",
			"params": map[string]string{"profileId": "live-sshd-cwd", "fingerprint": fingerprint, "path": keep},
		}
		if err := conn.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteJSON(request); err != nil {
			t.Fatal(err)
		}
		for {
			var response struct {
				ID     int             `json:"id"`
				Error  json.RawMessage `json:"error"`
				Result struct {
					Removed int `json:"removed"`
					Busy    int `json:"busy"`
				} `json:"result"`
			}
			if err := conn.ReadJSON(&response); err != nil {
				t.Fatal(err)
			}
			if response.ID != 2 {
				continue
			}
			if response.Error != nil || response.Result.Removed != removed || response.Result.Busy != busy {
				t.Fatalf("cleanup = %+v, error %s, want removed=%d busy=%d", response.Result, response.Error, removed, busy)
			}
			return
		}
	}

	call(active, 11, 0)
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(active) {
		t.Fatalf("remote directories after cleanup = %v, %v", entries, err)
	}
	if rows := installs.All(); len(rows) != 1 || rows[0].Path != active {
		t.Fatalf("recorded installs after cleanup = %+v", rows)
	}

	// Publish a newer observation while the open shell still uses the old
	// generation. Its recorded directory must survive the cleanup and a
	// subsequent loss of its bridge.
	newer := filepath.Join(root, fmt.Sprintf("%s-linux-amd64-%064x", proto.Version, 42))
	record(newer, time.Now().Add(time.Minute))
	call(newer, 0, 1)
	reg.mu.Lock()
	carrier := reg.hosts[sid]
	reg.mu.Unlock()
	if carrier == nil {
		t.Fatal("prune lost the hosted shell's carrier")
	}
	carrier.mu.Lock()
	oldClient := carrier.client
	carrier.mu.Unlock()
	if oldClient == nil {
		t.Fatal("hosted shell has no bridge to disconnect")
	}
	if closeErr := oldClient.Close(); closeErr != nil && !errors.Is(closeErr, helperclient.ErrLost) {
		t.Fatal(closeErr)
	}
	reconnected, handle, err := carrier.screenClient(t.Context(), string(sid))
	if err != nil || reconnected == oldClient {
		t.Fatalf("reconnect the same hosted shell: %v", err)
	}
	entriesOnHelper, err := reconnected.Sessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entriesOnHelper {
		if entry.HostSessionID == handle {
			return
		}
	}
	t.Fatalf("reconnected helper lost the previously open shell %v", handle)
}

// uninstallCase is everything the removal's end-to-end case needs, carried as
// one value because the two scenarios diverge only in which coordinator asks.
type uninstallCase struct {
	ws          *transport.WSServer
	logger      *slog.Logger
	resolver    transport.ProfileResolver
	host        string
	profileID   string
	cfg         *ssh.ConnectConfig
	fingerprint string
	installed   string
	installs    *consent.InstallStore
	reg         *helperRegistry
	sid         session.ID
	pruner      helperPruner
}

// assertLiveHelperUninstall is the removal end to end, with the real helper
// binary and the real kernel hold — the case the fix for ALX-3585's blocker
// exists for, and the one no stub can answer.
//
// The two scenarios are the two things the removal must tell apart, and each
// one is arranged so that ONLY the mechanism under test can produce its answer:
//
//   - a coordinator that knows NOTHING about this machine — an empty registry
//     and an empty install store, so `retirement.Held` cannot answer for it —
//     asks to remove a generation a daemon is executing a session from. The
//     refusal must be the daemon's own (`sessions_active`, read as "still
//     holds sessions"); a removal that never asked would take the directory,
//     and a removal that only asked the kernel lock would report "busy"
//     without the session sentence. The directory stays.
//   - a daemon that NEVER spawned anything: a fresh process started from the
//     installed generation after the live session ended, answering an empty
//     inventory and holding the generation's lock. This is the state the idle
//     bound exists for, and the whole tree must still go — without waiting two
//     minutes, and without the lock refusing a host with nothing on it.
func assertLiveHelperUninstall(t *testing.T, c uninstallCase) {
	t.Helper()
	active := filepath.Dir(c.installed)
	root := filepath.Dir(active)
	opts := []ssh.ConnectOption{
		func(dst *ssh.ConnectConfig) { *dst = *c.cfg },
		ssh.WithHostKeyPin(c.fingerprint),
	}

	// The prune case above records generations it invents, and those are
	// records with no binary behind them: the closer dials every recorded
	// generation of the machine, so a removal starting from that state would
	// refuse for a reason that has nothing to do with this case. What is on
	// the host is what this case is about, so the store is brought back to
	// the generations that are actually installed.
	for _, row := range c.installs.All() {
		if _, statErr := os.Stat(deploy.InstalledBinary(row.Path)); statErr != nil {
			_ = c.installs.Remove(row.Fingerprint, row.Path)
		}
	}

	// (a) A coordinator with no record of this machine at all.
	foreign := helperPruner{
		reg:      &helperRegistry{},
		over:     c.pruner.over,
		probes:   c.pruner.probes,
		installs: consent.NewInstallStore(log.NewSlogAdapter(c.logger), storage.NewDocumentStore(t.TempDir()), "foreign-installs.json"),
	}
	removed, err := foreign.UninstallHelper(t.Context(), c.host, opts...)
	if removed || !errors.Is(err, transport.ErrHelperRunning) {
		t.Fatalf("removal asked by a coordinator with no record of the machine = removed:%t, %v; want the typed refusal", removed, err)
	}
	if !strings.Contains(err.Error(), "still holds sessions") {
		t.Fatalf("refusal = %v; want the daemon's own sessions_active, not the kernel lock answering", err)
	}
	if _, statErr := os.Stat(active); statErr != nil {
		t.Fatalf("the refused removal took the generation a daemon executes from: %v", statErr)
	}

	// (b) The daemon that owned the live session ends, and a fresh one that
	// has never spawned takes the generation's lock in its place.
	c.reg.mu.Lock()
	carrier := c.reg.hosts[c.sid]
	c.reg.mu.Unlock()
	if carrier == nil {
		t.Fatal("the hosted shell lost its carrier before the removal case")
	}
	screen, handle, err := carrier.screenClient(t.Context(), string(c.sid))
	if err != nil {
		t.Fatalf("reach the hosted shell's session: %v", err)
	}
	if err = screen.CloseSession(t.Context(), handle); err != nil {
		t.Fatalf("close the live session: %v", err)
	}
	waittest.WaitForTimeoutDetail(t, "the daemon that owned the session to exit", 30*time.Second,
		func() string { return fmt.Sprintf("daemons: %v", helperDaemonPIDs(t, c.installed)) },
		func() bool { return len(helperDaemonPIDs(t, c.installed)) == 0 })

	idle := dialInstalledGeneration(t, c)
	inventory, err := idle.Sessions(t.Context())
	if err != nil {
		t.Fatalf("ask the idle daemon for its inventory: %v", err)
	}
	if len(inventory) != 0 {
		t.Fatalf("the daemon started for the no-session case holds %d sessions", len(inventory))
	}
	if err := idle.Close(); err != nil && !errors.Is(err, helperclient.ErrLost) {
		t.Fatalf("release the idle daemon's client: %v", err)
	}
	waittest.WaitForTimeoutDetail(t, "the idle daemon to keep serving the generation", 15*time.Second,
		func() string { return fmt.Sprintf("daemons: %v", helperDaemonPIDs(t, c.installed)) },
		func() bool { return len(helperDaemonPIDs(t, c.installed)) == 1 })

	// (b) This coordinator removes the tree while that idle daemon holds the
	// generation's lock. Asking it to end is the only reason the lock can be
	// taken, and the removal answers through the surface the person uses.
	conn := dialTestWSServer(t, c.ws)
	removed, message := callHelperUninstall(t, conn, 12, c)
	if message != "" {
		t.Fatalf("removal of a host whose only daemon never spawned = %q", message)
	}
	if !removed {
		t.Fatal("removal of a host whose only daemon never spawned reported nothing removed")
	}
	if _, statErr := os.Stat(root); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("~/.nocx/helper survived the removal: %v", statErr)
	}
}

// dialInstalledGeneration reaches the installed generation, starting its daemon
// when nothing is serving — a bridge to a generation executes that generation's
// own binary, so what comes up has served no session.
func dialInstalledGeneration(t *testing.T, c uninstallCase) *helperclient.Client {
	t.Helper()
	generation, err := deploy.GenerationOf(filepath.Dir(c.installed))
	if err != nil {
		t.Fatal(err)
	}
	target, err := sshTargetFor(t.Context(), c.pruner.over.resolve.ResolveTarget, c.host,
		func(dst *ssh.ConnectConfig) { *dst = *c.cfg })
	if err != nil {
		t.Fatalf("resolve %s: %v", c.host, err)
	}
	peer, err := (&farHelperDial{over: c.pruner.over, log: c.logger}).Dial(t.Context(),
		farhelper.Target{HostKeyFingerprint: c.fingerprint, Destination: ssh.WireDestination(target)},
		farhelper.Installed{Dir: filepath.Dir(c.installed), Generation: generation})
	if err != nil {
		t.Fatalf("reach generation %s: %v", generation, err)
	}
	return peer
}

// callHelperUninstall asks the surface's own method over the socket, so the
// success case is proven through what the person's click reaches.
func callHelperUninstall(t *testing.T, conn *websocket.Conn, id int, c uninstallCase) (removed bool, message string) {
	t.Helper()
	request := map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "shell.footprint.helperUninstall",
		"params": map[string]string{"profileId": c.profileID, "fingerprint": c.fingerprint, "path": c.installed},
	}
	if err := conn.SetReadDeadline(time.Now().Add(120 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(request); err != nil {
		t.Fatal(err)
	}
	for {
		var response struct {
			ID    int `json:"id"`
			Error *struct {
				Code    int
				Message string
			} `json:"error"`
			Result struct {
				Removed bool `json:"removed"`
			} `json:"result"`
		}
		if err := conn.ReadJSON(&response); err != nil {
			t.Fatal(err)
		}
		if response.ID != id {
			continue
		}
		if response.Error != nil {
			return false, response.Error.Message
		}
		return response.Result.Removed, ""
	}
}

func attachAndAckRenderer(t *testing.T, conn *websocket.Conn, sid string) {
	t.Helper()
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "attach", "params": map[string]any{"sessionId": sid, "offset": 0}})
	if err != nil {
		t.Fatalf("marshal attach: %v", err)
	}
	if writeErr := conn.WriteMessage(websocket.TextMessage, request); writeErr != nil {
		t.Fatalf("send attach: %v", writeErr)
	}
	sidBytes, err := hex.DecodeString(sid)
	if err != nil {
		t.Fatalf("decode session id: %v", err)
	}
	var expected [16]byte
	copy(expected[:], sidBytes)
	var offset uint64
	for {
		messageType, payload, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read while attaching: %v", err)
		}
		if messageType == websocket.BinaryMessage {
			frame, err := transport.DecodeFrame(payload)
			if err != nil {
				t.Fatalf("decode replay frame: %v", err)
			}
			if frame.SessionID == expected && frame.MsgType == transport.MsgTypeData {
				offset += uint64(len(frame.Payload))
				sendPublicAck(t, conn, sid, offset)
			}
			continue
		}
		var envelope struct {
			ID uint64 `json:"id"`
		}
		if json.Unmarshal(payload, &envelope) == nil && envelope.ID == 1 {
			return
		}
	}
}

func sendPublicAck(t *testing.T, conn *websocket.Conn, sid string, offset uint64) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "ack", "params": map[string]any{"sessionId": sid, "offset": offset}})
	if err != nil {
		t.Fatalf("marshal ack: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
		t.Fatalf("ack public output: %v", err)
	}
}

func dialTestWSServer(t *testing.T, ws *transport.WSServer) *websocket.Conn {
	t.Helper()
	u := url.URL{Scheme: "ws", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(ws.Port())), Path: "/session"}
	d := websocket.Dialer{Subprotocols: []string{"nocx.token." + ws.Token()}}
	conn, _, err := d.Dial(u.String(), nil)
	if err != nil {
		t.Fatalf("dial test WSServer: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
