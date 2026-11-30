//go:build nocx_local_ssh

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/connection"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestPlainSSHUsesTheSameHostKeyEntryAndCarriesTerminalIO(t *testing.T) {
	fx := startLiveSshd(t, false, func(cfg *liveSshdConfig) { cfg.clientKeyFile = true })
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	hosts := filepath.Join(dir, "known_hosts")
	host, rawPort, err := net.SplitHostPort(fx.addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		t.Fatal(err)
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
	real, err := ssh.NewReal(logger)
	if err != nil {
		t.Fatal(err)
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
	if _, err := io.WriteString(proc, "stty size\n"); err != nil {
		t.Fatal(err)
	}
	waittest.WaitForTimeoutDetail(t, "resized remote terminal", 8*time.Second,
		func() string { return output.String() + "\n" + fx.logBuf.String() },
		func() bool { return strings.Contains(output.String(), "\r41 103\r\n") })
	if _, err := io.WriteString(proc, "exit\n"); err != nil {
		t.Fatal(err)
	}
	if err := awaitExit(proc); err != nil {
		t.Fatalf("working SSH session failed: %v", err)
	}
}

func TestPlainSSHOpenUsesTheLocalHelperAndPublishesTheProcessBinding(t *testing.T) {
	stand := newHelperOpenStand(t, hostOnThisMachine, true, hostmode.Raw)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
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
