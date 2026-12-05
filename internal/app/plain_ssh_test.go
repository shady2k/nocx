//go:build nocx_local_ssh

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/connection"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestPlainSSHRefusalReasonsCarryTerminalIO(t *testing.T) {
	fx := startLiveSshd(t, false, func(cfg *liveSshdConfig) { cfg.clientKeyFile = true })
	jump := startLiveSshd(t, true, func(cfg *liveSshdConfig) { cfg.clientKeyFile = true })
	host, port, err := net.SplitHostPort(fx.addr)
	if err != nil {
		t.Fatal(err)
	}
	jumpHost, jumpPort, err := net.SplitHostPort(jump.addr)
	if err != nil {
		t.Fatal(err)
	}
	const alias = "c14-target"
	for _, reason := range []connection.PlainReason{
		connection.PlainReasonProxyCommand, connection.PlainReasonProxyJump,
		connection.PlainReasonCertificateFile, connection.PlainReasonPKCS11Provider,
		connection.PlainReasonIdentityAgent, connection.PlainReasonSecurityKey, connection.PlainReasonTypedOption,
	} {
		t.Run(string(reason), func(t *testing.T) {
			home := storagetest.IsolateWithHome(t)
			dir := filepath.Join(home, ".ssh")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			hosts := filepath.Join(dir, "known_hosts")
			keys := knownhosts.Line([]string{fx.addr}, fx.hostKey) + "\n" + knownhosts.Line([]string{jump.addr}, jump.hostKey) + "\n"
			if err := os.WriteFile(hosts, []byte(keys), 0o600); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(dir, "config")
			config := fmt.Sprintf("Host %s\n  HostName %s\n  User %s\n  Port %s\n  IdentityFile %q\n  IdentitiesOnly yes\n",
				alias, host, fx.user, port, fx.clientKey)
			jumpConfig := fmt.Sprintf("Host c14-jump\n  HostName %s\n  User %s\n  Port %s\n  IdentityFile %q\n  IdentitiesOnly yes\n",
				jumpHost, jump.user, jumpPort, jump.clientKey)
			jumpRequested := reason == connection.PlainReasonProxyCommand || reason == connection.PlainReasonProxyJump
			var jumpSignIns int
			if jumpRequested {
				jumpSignIns = strings.Count(jump.logBuf.String(), "Accepted publickey")
			}
			switch reason {
			case connection.PlainReasonProxyCommand:
				config += fmt.Sprintf("  ProxyCommand ssh -F %q -W %%h:%%p c14-jump\n", configPath) + jumpConfig
			case connection.PlainReasonProxyJump:
				config += "  ProxyJump c14-jump\n" + jumpConfig
			case connection.PlainReasonCertificateFile:
				config += fmt.Sprintf("  CertificateFile %q\n", plainTestCertificate(t, dir, fx.clientKey, fx.user))
			case connection.PlainReasonPKCS11Provider:
				config += fmt.Sprintf("  PKCS11Provider %q\n", filepath.Join(dir, "unavailable-provider.so"))
			case connection.PlainReasonIdentityAgent:
				config += "  IdentityAgent none\n"
			case connection.PlainReasonSecurityKey:
				sk := filepath.Join(dir, "fixture_ed25519_sk")
				if err := os.WriteFile(sk, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				config += fmt.Sprintf("  IdentityFile %q\n", sk)
			case connection.PlainReasonTypedOption:
				socket := filepath.Join(dir, "forward.sock")
				config += fmt.Sprintf("  ControlMaster auto\n  ControlPath %q\nMatch originalhost %s user %s\n  LocalForward %q %s\n  ExitOnForwardFailure yes\n",
					filepath.Join(dir, "master.sock"), alias, fx.user, socket, fx.addr)
			}
			config += fmt.Sprintf("Host *\n  UserKnownHostsFile %q\n  GlobalKnownHostsFile none\n  StrictHostKeyChecking yes\n  BatchMode yes\n", hosts)
			if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			store := profile.NewJSONStore(filepath.Join(home, "profiles.json"))
			resolver := connection.NewResolver(store, store, nil,
				connection.WithConfigResolver(ssh.NewSSHConfigResolver(fx.log(), configPath, "")))
			prepare := prepareSSHOpen(resolver)
			plan, err := prepare(t.Context(), transport.OpenSpec{Kind: "ssh", Host: alias})
			if err != nil || plan.Plain == nil || plan.PlainReason != string(reason) {
				t.Fatalf("expected %s to choose system SSH: %+v, %v", reason, plan, err)
			}
			spawner := helpersession.NewLocalSpawner(logtest.Slog(t), helpersession.Shell{}, "")
			proc, err := spawner.Spawn(helpersession.SpawnRequest{PlainSSH: plan.Plain, Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = proc.Close() })
			var output lockedBuffer
			go func() { _, _ = io.Copy(&output, proc) }()
			if _, err := io.WriteString(proc, "printf '%s%s\\n' NOCX C14-ROUND-TRIP\n"); err != nil {
				t.Fatal(err)
			}
			waittest.WaitForTimeoutDetail(t, "OpenSSH terminal round trip", 8*time.Second,
				func() string { return output.String() + "\n" + fx.logBuf.String() + "\n" + jump.logBuf.String() },
				func() bool { return strings.Contains(output.String(), "NOCXC14-ROUND-TRIP") })
			if jumpRequested && strings.Count(jump.logBuf.String(), "Accepted publickey") != jumpSignIns+1 {
				t.Fatal("system SSH did not sign in to the jump host")
			}
			if _, err := io.WriteString(proc, "exit 0\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-proc.Done():
				if err, _ := proc.WaitErr(); err != nil {
					t.Fatalf("OpenSSH did not exit cleanly: %v", err)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("OpenSSH did not exit")
			}
		})
	}
}

func plainTestCertificate(t *testing.T, dir, key, user string) string {
	t.Helper()
	ca := filepath.Join(dir, "ca")
	pub := filepath.Join(dir, "user.pub")
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "ssh-keygen", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh-keygen %v: %v: %s", args, err, out)
		}
		return out
	}
	run("-q", "-t", "ed25519", "-N", "", "-f", ca)
	if err := os.WriteFile(pub, run("-y", "-f", key), 0o600); err != nil {
		t.Fatal(err)
	}
	run("-q", "-s", ca, "-I", "c14", "-n", user, pub)
	return filepath.Join(dir, "user-cert.pub")
}

func TestPlainSSHUsesTheSameHostKeyEntryAndCarriesTerminalIO(t *testing.T) {
	fx := startLiveSshd(t, false, func(cfg *liveSshdConfig) { cfg.clientKeyFile = true })
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	hosts := filepath.Join(dir, "known_hosts")
	host, rawPort, splitErr := net.SplitHostPort(fx.addr)
	if splitErr != nil {
		t.Fatal(splitErr)
	}
	port, portErr := strconv.Atoi(rawPort)
	if portErr != nil {
		t.Fatal(portErr)
	}
	const alias = "plain-box"
	config := fmt.Sprintf("Host %s\n  HostName %s\n  UserKnownHostsFile %s\n  StrictHostKeyChecking yes\n  GlobalKnownHostsFile none\n  IdentityAgent none\n  IdentityFile %s\n", alias, host, hosts, fx.clientKey)
	configPath := filepath.Join(dir, "config")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	_, other := genSigner(t)
	writeHostKey := func(line string) {
		t.Helper()
		if err := os.WriteFile(hosts, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeHostKey(knownhosts.Line([]string{fx.addr}, other.PublicKey()))
	_, logger := logtest.New(t)
	real, sshErr := ssh.NewReal(logger)
	if sshErr != nil {
		t.Fatal(sshErr)
	}
	t.Cleanup(func() { _ = real.Close() })
	var changed *ssh.ErrHostKeyMismatch
	if err := real.CheckHostKey(fx.addr, fx.hostKey.Marshal()); !errors.As(err, &changed) {
		t.Fatalf("nocx accepted a changed key: %v", err)
	}

	profiles := profile.NewJSONStore(filepath.Join(home, "profiles.json"))
	resolver := connection.NewResolver(profiles, profiles, nil,
		connection.WithConfigResolver(ssh.NewSSHConfigResolver(logger, configPath, "")))
	spec := transport.OpenSpec{
		Kind: "ssh", Host: alias, User: fx.user, Port: port, OpenPlain: true, FailedCause: "host-key-changed",
		PreviousTarget: &ssh.DialTarget{DialEndpoint: ssh.DialEndpoint{KnownHostsAddr: fx.addr, User: fx.user}},
	}
	prepare := prepareSSHOpen(resolver)
	plan, err := prepare(t.Context(), spec)
	if err != nil || plan.Plain == nil || plan.PlainReason != "user-requested" {
		t.Fatalf("explicit action did not preserve the trust path: %+v, %v", plan, err)
	}
	spec.PreviousTarget.KnownHostsAddr = net.JoinHostPort(host, strconv.Itoa(port+1))
	if _, err := prepare(t.Context(), spec); err == nil {
		t.Fatal("an explicit retry accepted a different trust entry")
	}

	// This stanza matches only if the oracle sees the launch's explicit -l.
	// It must be refused even with a trust file containing the replacement key.
	alternate := filepath.Join(dir, "alternate_known_hosts")
	if err := os.WriteFile(alternate, []byte(knownhosts.Line([]string{fx.addr}, fx.hostKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	unsafe := fmt.Sprintf("Host %s\n  User oracle-default\nMatch user %s\n  StrictHostKeyChecking no\n  UserKnownHostsFile %s\n", alias, fx.user, alternate)
	if err := os.WriteFile(configPath, []byte(unsafe+config), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.PreviousTarget.KnownHostsAddr = fx.addr
	if _, err := prepare(t.Context(), spec); err == nil {
		t.Fatal("the oracle approved a Match user trust policy that differed from the original")
	}

	spawner := helpersession.NewLocalSpawner(logtest.Slog(t), helpersession.Shell{}, "")
	launch := plan.Plain
	start := func() (helpersession.Process, *lockedBuffer) {
		t.Helper()
		proc, err := spawner.Spawn(helpersession.SpawnRequest{
			PlainSSH: launch, Cols: 80, Rows: 24,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = proc.Close() })
		var output lockedBuffer
		go func() { _, _ = io.Copy(&output, proc) }()
		return proc, &output
	}
	awaitExit := func(proc helpersession.Process) error {
		t.Helper()
		select {
		case <-proc.Done():
			err, _ := proc.WaitErr()
			return err
		case <-time.After(8 * time.Second):
			t.Fatal("system SSH did not exit")
			return nil
		}
	}
	refused, refusedOutput := start()
	var status interface{ ExitCode() int }
	if err := awaitExit(refused); !errors.As(err, &status) || status.ExitCode() != 255 {
		t.Fatalf("changed key: wanted SSH process exit 255, got %v", err)
	}
	waittest.WaitForTimeout(t, "changed key reported by OpenSSH", 5*time.Second,
		func() bool { return strings.Contains(refusedOutput.String(), "Host key verification failed") })
	if strings.Contains(fx.logBuf.String(), "Accepted publickey") {
		t.Fatal("sign-in succeeded with the changed key")
	}

	writeHostKey(knownhosts.Line([]string{fx.addr}, fx.hostKey))
	proc, output := start()
	if err := proc.Resize(t.Context(), 103, 41, 0, 0); err != nil {
		t.Fatal(err)
	}
	const sizeProbe = `printf 'NOCX-PTY-SIZE=%s\n' "$(stty size)"`
	if _, err := io.WriteString(proc, sizeProbe+"\n"); err != nil {
		t.Fatal(err)
	}
	waittest.WaitForTimeoutDetail(t, "resized remote terminal", 8*time.Second,
		func() string { return output.String() + "\n" + fx.logBuf.String() },
		func() bool { return strings.Contains(output.String(), "NOCX-PTY-SIZE=41 103\r\n") })
	if _, err := io.WriteString(proc, "exit\n"); err != nil {
		t.Fatal(err)
	}
	if err := awaitExit(proc); err != nil {
		t.Fatalf("working SSH session failed: %v", err)
	}
}

func TestPlainSSHOpenUsesTheLocalHelperAndPublishesTheProcessBinding(t *testing.T) {
	stand := newHelperOpenStand(t, hostOnThisMachine, true, hostmode.Raw)
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		t.Fatal(homeErr)
	}
	dir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := []byte("Host far.example\n  HostName 192.0.2.42\n  Port 3333\n  IdentityAgent none\n")
	if err := os.WriteFile(filepath.Join(dir, "config"), config, 0o600); err != nil {
		t.Fatal(err)
	}

	conn, paneID := seedPane(t, stand.app)
	spec := stand.openSpec(paneID)
	writeOpenOverWS(t, conn, spec, 40)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var sid string
	var first, attached, opened bool
	for !attached || !opened {
		mt, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if mt != websocket.TextMessage {
			continue
		}
		var frame struct {
			ID     int                      `json:"id"`
			Method string                   `json:"method"`
			Params transport.PaneConnection `json:"params"`
			Error  *transport.RPCError      `json:"error"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.ID == 40 {
			if frame.Error != nil {
				t.Fatalf("open: %+v", frame.Error)
			}
			opened = true
		}
		if frame.Method != "pane.connection" || frame.Params.Transport.State != "plain" {
			continue
		}
		if frame.Params.Transport.Reason != "identity-agent" || frame.Params.Helper.Reason != "plain-ssh" {
			t.Fatalf("unexpected process snapshot: %+v", frame.Params)
		}
		if frame.Params.SessionID == "" {
			first = true
		} else {
			attached = true
			sid = frame.Params.SessionID
		}
	}
	if !first {
		t.Fatal("system SSH had no process snapshot before adoption")
	}
	if len(stand.localSpawner.sshSpawns()) != 0 || len(stand.farSpawner.spawnedSessionIDs()) != 0 {
		t.Fatal("system SSH ran on the built-in SSH route")
	}
	stand.assertLive(sid, "after renderer accepted the process")
	sess, err := stand.app.Session.Get(session.ID(sid))
	if err != nil || sess.Kind() != session.KindRemote {
		t.Fatalf("adopted session = %v, error = %v", sess, err)
	}
	stand.localSpawner.exitWith(t, 255)
	raw := stand.waitForExitNotification(conn, sid)
	var exit struct {
		Cause    string `json:"cause"`
		Status   int    `json:"status"`
		PlainSSH bool   `json:"plainSSH"`
	}
	if err := json.Unmarshal(raw, &exit); err != nil || exit.Cause != "exited" || exit.Status != 255 || !exit.PlainSSH {
		t.Fatalf("OpenSSH exit notification = %s, %v", raw, err)
	}
}

func TestReadoptPlainSSHRetainsExitStatusAndRestoresTheRecordedRoute(t *testing.T) {
	testReadoptPlainSSHAndRestore(t, false)
}

func TestPlainSSHRestoresDeletedProfileThroughItsAliasProxyCommand(t *testing.T) {
	testReadoptPlainSSHAndRestore(t, true)
}

func testReadoptPlainSSHAndRestore(t *testing.T, proxyOnly bool) {
	ctx := t.Context()
	fx := startLiveSshd(t, false, func(cfg *liveSshdConfig) { cfg.clientKeyFile = true })
	host, rawPort, splitErr := net.SplitHostPort(fx.addr)
	if splitErr != nil {
		t.Fatal(splitErr)
	}
	port, portErr := strconv.Atoi(rawPort)
	if portErr != nil {
		t.Fatal(portErr)
	}
	home := storagetest.IsolateWithHome(t)
	src := fakeArtifacts{payload: syntheticPayload}
	spawner := helpersession.NewLocalSpawner(logtest.Slog(t), helpersession.Shell{}, "")
	startLocalEndpointWith(t, endpoint.Dir(home), src.hash(), spawner, &scriptedSpawner{})
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hosts := filepath.Join(sshDir, "known_hosts")
	configPath := filepath.Join(sshDir, "config")
	const alias, profileID = "work-alias", "ssh:custom:plain-profile:0001"
	targetHost, targetAddress := host, fx.addr
	var proxyConfig, jumpConfig, jumpKnownHost string
	if proxyOnly {
		jump := startLiveSshd(t, true, func(cfg *liveSshdConfig) { cfg.clientKeyFile = true })
		jumpHost, jumpPort, err := net.SplitHostPort(jump.addr)
		if err != nil {
			t.Fatal(err)
		}
		// The target sshd listens on 127.0.0.1. Only the alias's proxy
		// reaches it when OpenSSH is connecting to 127.0.0.2.
		targetHost = "127.0.0.2"
		targetAddress = net.JoinHostPort(targetHost, rawPort)
		proxyConfig = fmt.Sprintf("  ProxyCommand ssh -F %q -W %s work-jump\n", configPath, fx.addr)
		jumpConfig = fmt.Sprintf("Host work-jump\n  HostName %s\n  User %s\n  Port %s\n  IdentityFile %q\n",
			jumpHost, jump.user, jumpPort, jump.clientKey)
		jumpKnownHost = knownhosts.Line([]string{jump.addr}, jump.hostKey) + "\n"
	}
	keys := knownhosts.Line([]string{targetAddress}, fx.hostKey) + "\n" + jumpKnownHost
	if err := os.WriteFile(hosts, []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}
	writeConfig := func(hostName, user string, port int) {
		t.Helper()
		config := fmt.Sprintf("Host %s\n  HostName %s\n  User %s\n  Port %d\n%sHost %s %s\n  IdentityAgent none\n  IdentityFile %q\n%sHost *\n  UserKnownHostsFile %q\n  StrictHostKeyChecking yes\n  BatchMode yes\n",
			alias, hostName, user, port, proxyConfig, alias, targetHost, fx.clientKey, jumpConfig, hosts)
		if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(targetHost, fx.user, port)

	first := bootLocalAppOn(t, src)
	conn := dialAppWS(t, first)
	defer func() { _ = conn.Close() }()
	prof := callAppWS(t, conn, "profiles.create", map[string]any{
		"id": profileID, "name": "Plain profile", "type": "ssh", "options": map[string]any{"host": alias},
	}, 1)
	if prof.Error != nil {
		t.Fatalf("create SSH profile: %+v", prof.Error)
	}
	const paneID = "0198f2b0-0000-7000-8000-0000000000b2"
	created := callAppWS(t, conn, "workspaces.create", map[string]any{
		"id": "0198f2b0-0000-7000-8000-0000000000c1", "name": "Plain SSH", "position": 0,
		"firstTab": map[string]any{"id": "0198f2b0-0000-7000-8000-0000000000b1", "position": 0, "layout": "row"},
		"firstPane": map[string]any{
			"id": paneID, "cwd": "/", "kind": "ssh", "sizeShare": 1, "profileId": profileID, "sshHost": alias, "endpoint": alias + ":22",
		},
	}, 1)
	if created.Error != nil {
		t.Fatalf("create SSH pane: %+v", created.Error)
	}
	spec := transport.OpenSpec{Kind: "ssh", PaneID: paneID, ProfileID: profileID, Cols: 80, Rows: 24}
	opened, openErr := first.Transport.OpenSession(ctx, spec)
	if openErr != nil {
		t.Fatal(openErr)
	}
	if launch := opened.Config.PlainSSH; launch == nil || launch.User != "" || launch.Port != 0 {
		t.Fatalf("initial launch must defer user and port to OpenSSH: %+v", launch)
	}
	sid := opened.Session.ID()
	firstPID, pidKnown := first.Session.OwnedProcessPID(sid)
	if !pidKnown || firstPID <= 0 {
		t.Fatalf("OpenSSH process ID = %d, known = %v", firstPID, pidKnown)
	}
	waitFor(t, "the OpenSSH process to sign in", func() bool {
		return strings.Count(fx.logBuf.String(), "Accepted publickey") == 1
	})
	first.Shutdown(ctx)

	second := bootLocalAppOn(t, src)
	second.SetAttentionHost(notify.UnavailableHost{})
	adopted, adoptErr := second.Session.Get(sid)
	if adoptErr != nil || adopted.Kind() != session.KindRemote || adopted.Host() != alias || adopted.ProfileID() != profileID {
		t.Fatalf("restart did not adopt the same SSH session: session=%v error=%v", adopted, adoptErr)
	}
	if pid, known := second.Session.OwnedProcessPID(sid); !known || pid != firstPID {
		t.Fatalf("restart attached to process %d (known=%t), want %d", pid, known, firstPID)
	}
	reconnected := dialAppWS(t, second)
	defer func() { _ = reconnected.Close() }()
	attached := callAppWS(t, reconnected, "attach", map[string]any{"sessionId": string(sid)}, 2)
	if attached.Error != nil {
		t.Fatalf("attach after readopt: %+v", attached.Error)
	}
	// THE PANE'S CONNECTION FACT SURVIVES THE COORDINATOR (nocx-btsii). The
	// shell is the person's own ssh process, which the daemon kept and this
	// coordinator re-adopted — so the pane above it has ONE observation to
	// draw, and the reason it says is the one the durable route recorded. A
	// coordinator that publishes nothing here leaves the head claiming a dial
	// over a shell that is signed in and drawing.
	replayed := waitForNotification(t, reconnected, "pane.connection")
	var observation struct {
		PaneID       string `json:"paneId"`
		SessionID    string `json:"sessionId"`
		ConnectionID string `json:"connectionId"`
		Transport    struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"transport"`
		Helper struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"helper"`
	}
	if err := json.Unmarshal(replayed, &observation); err != nil {
		t.Fatalf("replayed pane.connection = %s, %v", replayed, err)
	}
	if observation.PaneID != paneID || observation.SessionID != string(sid) || observation.ConnectionID == "" {
		t.Fatalf("replayed pane.connection = %+v, want pane %q session %q", observation, paneID, sid)
	}
	if observation.Transport.State != "plain" || observation.Transport.Reason != opened.Config.PlainSSHReason {
		t.Fatalf("replayed transport = %+v, want the recorded plain reason %q", observation.Transport, opened.Config.PlainSSHReason)
	}
	if observation.Helper.State != "unavailable" || observation.Helper.Reason != "plain-ssh" {
		t.Fatalf("replayed helper axis = %+v, want plain-ssh unavailable", observation.Helper)
	}
	if _, err := adopted.Write([]byte("exit 255\n")); err != nil {
		t.Fatal(err)
	}
	raw := waitForNotification(t, reconnected, "exit")
	var exit struct {
		SessionID string `json:"sessionId"`
		Cause     string `json:"cause"`
		Status    int    `json:"status"`
		PlainSSH  bool   `json:"plainSSH"`
	}
	if err := json.Unmarshal(raw, &exit); err != nil || exit.SessionID != string(sid) || exit.Cause != "exited" || exit.Status != 255 || !exit.PlainSSH {
		t.Errorf("readopted OpenSSH exit notification = %s, %v", raw, err)
	}

	deleted := callAppWS(t, reconnected, "profiles.delete", map[string]any{"id": profileID}, 3)
	if deleted.Error != nil {
		t.Fatalf("delete SSH profile: %+v", deleted.Error)
	}
	wantRestoreAlias := alias
	if !proxyOnly {
		writeConfig("127.0.0.2", "changed", 22)
		wantRestoreAlias = targetHost
	}
	// A renderer restoring this pane no longer has the deleted profile.
	spec.Restore, spec.ProfileID = true, ""
	spec.Host, spec.User, spec.Port = targetHost, fx.user, port
	restored, err := second.Transport.OpenSession(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if launch := restored.Config.PlainSSH; launch == nil || launch.Alias != wantRestoreAlias || launch.User != fx.user || launch.Port != port {
		t.Fatalf("restored pane did not launch on the recorded route: %+v", launch)
	}
	waitFor(t, "a second OpenSSH sign-in on the saved route", func() bool {
		return strings.Count(fx.logBuf.String(), "Accepted publickey") == 2
	})
}

func TestDefaultSecurityKeyBesideRegularKeyStaysOnNativeSSH(t *testing.T) {
	fx := startLiveSshd(t, false, func(cfg *liveSshdConfig) { cfg.clientKeyFile = true })
	host, rawPort, splitErr := net.SplitHostPort(fx.addr)
	if splitErr != nil {
		t.Fatal(splitErr)
	}
	port, portErr := strconv.Atoi(rawPort)
	if portErr != nil {
		t.Fatal(portErr)
	}
	clientKeyBytes, readErr := os.ReadFile(fx.clientKey)
	if readErr != nil {
		t.Fatal(readErr)
	}

	home := storagetest.IsolateWithHome(t)
	t.Setenv("SSH_AUTH_SOCK", "")
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hosts := filepath.Join(sshDir, "known_hosts")
	if err := os.WriteFile(hosts, []byte(knownhosts.Line([]string{fx.addr}, fx.hostKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaultKey := filepath.Join(sshDir, "id_ed25519")
	defaultSK := filepath.Join(sshDir, "id_ed25519_sk")
	if err := os.WriteFile(defaultKey, clientKeyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(defaultSK, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	const regularAlias = "macmini"
	const explicitSKAlias = "yubihost"
	configPath := filepath.Join(sshDir, "config")
	config := fmt.Sprintf(
		"Host %s\n  HostName %s\n  User %s\n  Port %d\nHost %s\n  HostName %s\n  User %s\n  Port %d\n  IdentityFile %q\nHost *\n  UserKnownHostsFile %q\n  GlobalKnownHostsFile none\n  StrictHostKeyChecking yes\n",
		regularAlias, host, fx.user, port,
		explicitSKAlias, host, fx.user, port, defaultSK,
		hosts,
	)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	store := profile.NewJSONStore(filepath.Join(home, "profiles.json"))
	const profileID = "ssh:custom:macmini:0001"
	if err := store.CreateProfile(profile.SSHProfile{
		Base:    profile.Base{ID: profileID, Name: "macmini", Type: "ssh"},
		Options: profile.StoredSSHProfileOptions{Host: regularAlias},
	}); err != nil {
		t.Fatal(err)
	}

	resolver := connection.NewResolver(store, store, nil,
		connection.WithConfigResolver(ssh.NewSSHConfigResolver(fx.log(), configPath, "")))
	prepare := prepareSSHOpen(resolver)

	// 1. Saved profile without vault credentials or KeyPath stays on native SSH
	// when ~/.ssh/id_ed25519 exists alongside an unrelated ~/.ssh/id_ed25519_sk,
	// and the native client resolves the regular key and connects to sshd.
	plan, err := prepare(t.Context(), transport.OpenSpec{Kind: "ssh", ProfileID: profileID})
	if err != nil || plan.Plain != nil || plan.PlainReason != "" || plan.Config == nil {
		t.Fatalf("saved profile with id_ed25519 + id_ed25519_sk should stay on native SSH: %+v, %v", plan, err)
	}
	realClient, err := ssh.NewReal(fx.log(), ssh.WithConfigResolver(ssh.NewSSHConfigResolver(fx.log(), configPath, "")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = realClient.Close() })
	target, err := realClient.ResolveTarget(t.Context(), plan.Host,
		ssh.WithUser(plan.Config.User),
		ssh.WithPort(plan.Config.Port),
	)
	if err != nil {
		t.Fatalf("native client could not resolve credentials beside id_ed25519_sk: %v", err)
	}
	if target.Auth != ssh.DialAuthKey || len(target.Keys) != 1 || target.Keys[0].Credential != ssh.FileRef(defaultKey) {
		t.Fatalf("expected native key auth with %s, got auth=%s keys=%+v", defaultKey, target.Auth, target.Keys)
	}

	// 2. Ad-hoc Quick Connect to the same alias also stays on native SSH.
	quickPlan, err := prepare(t.Context(), transport.OpenSpec{Kind: "ssh", Host: regularAlias})
	if err != nil || quickPlan.Plain != nil || quickPlan.PlainReason != "" || quickPlan.Config == nil {
		t.Fatalf("quick connect with id_ed25519 + id_ed25519_sk should stay on native SSH: %+v, %v", quickPlan, err)
	}

	// 3. Explicit IdentityFile pointing to a security key still forces Plain SSH,
	// even while id_ed25519 exists on disk.
	explicitPlan, err := prepare(t.Context(), transport.OpenSpec{Kind: "ssh", Host: explicitSKAlias})
	if err != nil || explicitPlan.Plain == nil || explicitPlan.PlainReason != string(connection.PlainReasonSecurityKey) {
		t.Fatalf("explicit sk IdentityFile should choose Plain SSH: %+v, %v", explicitPlan, err)
	}

	// 4. Removing id_ed25519 leaves only id_ed25519_sk on disk: a profile without
	// its own credentials falls back to Plain SSH, while a profile with an
	// explicit non-sk KeyPath or auth mode stays on native SSH.
	err = os.Remove(defaultKey)
	if err != nil {
		t.Fatal(err)
	}
	onlySKPlan, err := prepare(t.Context(), transport.OpenSpec{Kind: "ssh", ProfileID: profileID})
	if err != nil || onlySKPlan.Plain == nil || onlySKPlan.PlainReason != string(connection.PlainReasonSecurityKey) {
		t.Fatalf("only default sk key on disk with no profile auth should choose Plain SSH: %+v, %v", onlySKPlan, err)
	}

	const keyProfileID = "ssh:custom:macmini-key:0002"
	keyPath := fx.clientKey
	err = store.CreateProfile(profile.SSHProfile{
		Base:    profile.Base{ID: keyProfileID, Name: "macmini key", Type: "ssh"},
		Options: profile.StoredSSHProfileOptions{Host: regularAlias, KeyPath: &keyPath},
	})
	if err != nil {
		t.Fatal(err)
	}
	keyPlan, err := prepare(t.Context(), transport.OpenSpec{Kind: "ssh", ProfileID: keyProfileID})
	if err != nil || keyPlan.Plain != nil || keyPlan.PlainReason != "" || keyPlan.Config == nil || keyPlan.Config.KeyFile != keyPath {
		t.Fatalf("profile with explicit non-sk KeyPath should stay on native SSH: %+v, %v", keyPlan, err)
	}

	const authModeProfileID = "ssh:custom:macmini-auth:0003"
	authMode := profile.AuthPassword
	err = store.CreateProfile(profile.SSHProfile{
		Base:    profile.Base{ID: authModeProfileID, Name: "macmini password", Type: "ssh"},
		Options: profile.StoredSSHProfileOptions{Host: regularAlias, Auth: &authMode},
	})
	if err != nil {
		t.Fatal(err)
	}
	authModePlan, err := prepare(t.Context(), transport.OpenSpec{Kind: "ssh", ProfileID: authModeProfileID})
	if err != nil || authModePlan.Plain != nil || authModePlan.PlainReason != "" || authModePlan.Config == nil || authModePlan.Config.AuthMode != string(profile.AuthPassword) {
		t.Fatalf("profile with password auth should stay on native SSH: %+v, %v", authModePlan, err)
	}
}
