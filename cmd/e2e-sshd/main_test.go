package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/pkg/sftp"
	gossh "golang.org/x/crypto/ssh"
)

// The fixture's user key has to be loadable by the OpenSSH CLIENT, which is
// what the nocxify journey actually runs — not merely by Go.
//
// It was not. writeUserKey wrote PKCS#8 ("PRIVATE KEY"), and OpenSSH reads
// ed25519 private keys only in the OpenSSH format. `ssh -i` answered
//
//	Load key "…/id_e2e": invalid format
//
// and, having no key to offer, never sent a publickey userauth request. Go's
// own ssh.ParsePrivateKey accepts BOTH encodings, so nothing on this side of
// the wire could notice — which is why this asserts the encoding rather than
// round-tripping through the library that is indifferent to it (nocx-z9s9.12).
func TestWriteUserKey_IsInTheFormatOpenSSHCanLoad(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	path, err := writeUserKey(priv)
	if err != nil {
		t.Fatalf("writeUserKey: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(path) })

	// The path is this test's own MkdirTemp output, not input.
	raw, err := os.ReadFile(path) //nolint:gosec // path is minted by writeUserKey above
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("the key file is not PEM at all")
	}
	if block.Type != "OPENSSH PRIVATE KEY" {
		t.Errorf("PEM block type = %q, want %q — OpenSSH cannot load an ed25519 key in any other encoding",
			block.Type, "OPENSSH PRIVATE KEY")
	}

	// And the paired assertion: it is still a key, not merely a correct label.
	if _, err := gossh.ParsePrivateKey(raw); err != nil {
		t.Errorf("ParsePrivateKey: %v", err)
	}
}

// CONN= must mean "a client reached me and tried to authenticate", for any
// client — not "a client offered a public key".
//
// It was wired only into PublicKeyCallback, so a client that cannot offer a key
// (because the key would not load, because it was told not to, because it has
// none) authenticated by password perfectly well while the fixture stayed
// silent. The journey waits 30 seconds for a line that will never come and then
// reports "saw 0/1 CONN= lines" — a timeout that names the signal and not the
// cause. Password-only is the case that has to work, so it is the case tested
// (nocx-z9s9.12).
func TestConnSignal_FiresForAClientThatOffersNoPublicKey(t *testing.T) {
	userSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	hostSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	fired := make(chan struct{}, 1)
	var once sync.Once
	config := buildConfig(connConfig{
		userSigner: userSigner,
		hostSigner: hostSigner,
		banner:     "banner",
		password:   "the-password",
		algorithms: modernPubkeyAlgorithms,
		onAuthAttempt: func() {
			once.Do(func() { fired <- struct{}{} })
		},
	})

	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		// Only the handshake matters here; the session that follows is
		// handleSession's subject, not this test's.
		_, _, _, _ = gossh.NewServerConn(conn, config)
	}()

	// A client with NO public key at all: password is the only method it can
	// offer, which is exactly the journey's hand-typed ssh once its -i key
	// fails to load.
	client, err := gossh.Dial("tcp", ln.Addr().String(), &gossh.ClientConfig{
		User: "e2e",
		Auth: []gossh.AuthMethod{gossh.Password("the-password")},
		// The host key is minted by this test a dozen lines up; there is no
		// trust decision here to get wrong.
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // fixture host key, minted in-process
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = client.Close() }()

	select {
	case <-fired:
	case <-time.After(10 * time.Second):
		t.Fatal("no CONN= signal for a client that authenticated by password")
	}
}

// AUTH= counts AUTHENTICATED connections, exactly once each, and does not
// count a client the fixture refused.
//
// The first criterion of e2e/ssh-helper-happy-path.spec.ts is that a pane and
// Files on one host share ONE connection — a claim about the helper's pool that
// only the far host can answer, and the answer has to be a counter rather than
// a reading of the fixture's own chatter (nocx-50w7p.6). The counting rule is
// therefore worth a test of its own: a counter moved on every ACCEPT, or on
// every userauth ATTEMPT, would report two connections for one client that
// probed twice, and the spec would fail for a reason that has nothing to do
// with the pool.
func TestAuthCount_CountsAuthenticatedConnectionsOnly(t *testing.T) {
	addr, hostKey, userSigner := startFixture(t)

	// The counter, read the way the printer reads it. Not through an accessor
	// on the fixture: a function only a test calls is dead code by
	// .githooks/check-deadcode.mjs, and this test is about the state that the
	// AUTH= line carries rather than about a second reading of it.
	count := func() int {
		authenticated.mu.Lock()
		defer authenticated.mu.Unlock()
		return authenticated.n
	}
	// waitFor polls until the counter reaches want. The counter moves in the
	// accept goroutine, so a client's Dial returning is not yet a completed
	// server-side handshake — the value is the observable, never a sleep.
	waitFor := func(want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if count() == want {
				return
			}
			if !time.Now().Before(deadline) {
				t.Fatalf("the fixture's counted authenticated connections = %d after 10s, want %d", count(), want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	before := count()

	// Refused first, and it must leave the counter alone: this is the half that
	// tells "authenticated" from "arrived". A stranger's key is a real refusal
	// — the fixture accepts exactly the key startFixture minted.
	stranger, _, _, err := signer()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	if _, err := gossh.Dial("tcp", addr, &gossh.ClientConfig{
		User:            "e2e",
		Auth:            []gossh.AuthMethod{gossh.PublicKeys(stranger)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // fixture host key, minted in-process
		Timeout:         10 * time.Second,
	}); err == nil {
		t.Fatal("the fixture authenticated a key it does not accept, so the refusal this test needs never happened")
	}
	if got := count(); got != before {
		t.Fatalf("the fixture counted %d authenticated connections after a refused client, want %d: a connection that never authenticated was counted", got, before)
	}

	// Accepted: one client, one increment.
	_ = dial(t, addr, hostKey, userSigner)
	waitFor(before + 1)

	// And a SECOND connection is a second increment — the count is a count of
	// connections, not a latch. Without this half, a counter that never moved
	// again would satisfy the spec that reads it while reporting a second
	// connection as a shared one.
	_ = dial(t, addr, hostKey, userSigner)
	waitFor(before + 2)
}

// A real sshd tells the session which login shell it is, and the nocx launcher
// carrier reads exactly that.
//
// The fixture did not. It handed the session `os.Environ()` plus TERM, so
// $SHELL was whatever had leaked in from whoever started e2e-sshd — and inside
// the e2e container nothing sets it at all. `~/.nocx/launch` selects its script
// with
//
//	case "${SHELL:-/bin/sh}" in */bash) … */zsh) … *) … posix
//
// so an absent $SHELL sent every installed connection down the POSIX fallback
// and the passport came back `tier=minimal` where the first, argv-borne
// connection had produced `tier=enhanced`. The journey saw a second ssh block
// that never entered an environment (nocx-z9s9.13).
//
// The fixture already decides the login shell — it execs bash. This asserts it
// publishes that decision rather than leaving the far side to guess.
func TestSessionEnv_NamesTheShellTheFixtureActuallyRuns(t *testing.T) {
	const bashPath = "/some/where/bin/bash"

	env := sessionEnv(bashPath)

	var shell string
	var seen int
	for _, kv := range env {
		if strings.HasPrefix(kv, "SHELL=") {
			shell = strings.TrimPrefix(kv, "SHELL=")
			seen++
		}
	}
	if seen == 0 {
		t.Fatal("the session environment carries no SHELL; a real sshd always sets one")
	}
	// Exactly one: appending a second SHELL= would leave the winner up to the
	// consumer, and `case "$SHELL"` reads whichever the shell resolved.
	if seen != 1 {
		t.Errorf("SHELL appears %d times, want exactly 1", seen)
	}
	if shell != bashPath {
		t.Errorf("SHELL = %q, want %q — the shell the fixture execs", shell, bashPath)
	}

	// And it still carries a terminal, which the integration scripts need.
	if !slices.Contains(env, "TERM=xterm-256color") {
		t.Error("the session environment lost TERM")
	}
}

// The far side must serve the SFTP subsystem, because that is the only way
// nocx delivers its integration bundle (ADR-0049).
//
// The fixture answered `subsystem` from handleSession's `default` arm — a
// flat refusal — so `sftp.NewClientPipe` got a closed channel instead of a
// version packet and every session to this host came up "Not integrated:
// nocx could not copy its shell integration to this host". Three e2e specs
// failed on it (shell-mode, ports-row-width, nocxify-journey) and none of
// them is about SFTP: they are about a connection coming up integrated,
// which is what a refused subsystem takes away.
//
// A round trip, not a handshake. A server that answers the version packet and
// then cannot write a file would satisfy the client's constructor and fail the
// publisher, so this writes bytes and reads them back.
func TestSubsystem_SFTPIsServedAndCanCarryAFile(t *testing.T) {
	client := dialFixture(t)

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() { _ = sess.Close() }()
	stdin, err := sess.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if subErr := sess.RequestSubsystem("sftp"); subErr != nil {
		t.Fatalf("RequestSubsystem(sftp): %v — the fixture refuses the subsystem nocx publishes over", subErr)
	}

	sc, err := sftp.NewClientPipe(stdout, stdin)
	if err != nil {
		t.Fatalf("NewClientPipe: %v", err)
	}
	defer func() { _ = sc.Close() }()

	// sftpFS.Rename refuses to replace an existing destination on a server
	// that does not advertise this, and there is deliberately no
	// remove-then-rename fallback in the publisher. Without the extension the
	// fixture would accept a first publish and refuse every upgrade after it.
	if _, ok := sc.HasExtension("posix-rename@openssh.com"); !ok {
		t.Error("the fixture's SFTP server does not advertise posix-rename@openssh.com; " +
			"the publisher cannot replace an existing manifest on such a server")
	}

	dir := t.TempDir()
	target := dir + "/bundle"
	fh, err := sc.Create(target)
	if err != nil {
		t.Fatalf("Create over sftp: %v", err)
	}
	const payload = "the bundle travels on the channel, not in the command"
	if _, wErr := fh.Write([]byte(payload)); wErr != nil {
		t.Fatalf("Write over sftp: %v", wErr)
	}
	if cErr := fh.Close(); cErr != nil {
		t.Fatalf("Close over sftp: %v", cErr)
	}

	// Read back through the server, not off the local disk: what is being
	// asserted is that the transfer completed, not that TempDir works.
	rh, err := sc.Open(target)
	if err != nil {
		t.Fatalf("Open over sftp: %v", err)
	}
	defer func() { _ = rh.Close() }()
	got, err := io.ReadAll(rh)
	if err != nil {
		t.Fatalf("ReadAll over sftp: %v", err)
	}
	if string(got) != payload {
		t.Errorf("read back %q, want %q", got, payload)
	}
}

// And the paired refusal: a subsystem the fixture does not implement is still
// refused, rather than the handler accepting anything and serving SFTP for it.
func TestSubsystem_AnUnknownNameIsStillRefused(t *testing.T) {
	client := dialFixture(t)

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() { _ = sess.Close() }()
	if err := sess.RequestSubsystem("netconf"); err == nil {
		t.Error("the fixture accepted a subsystem it does not implement")
	}
}

// dialFixture starts the fixture's real accept path — buildConfig, serveConn,
// handleSession — on an ephemeral port and returns a connected client.
func dialFixture(t *testing.T) *gossh.Client {
	t.Helper()
	userSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	hostSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	config := buildConfig(connConfig{userSigner: userSigner, hostSigner: hostSigner, algorithms: modernPubkeyAlgorithms, onAuthAttempt: func() {}})
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go serveConn(conn, config, serverFaults{})
		}
	}()

	client, err := gossh.Dial("tcp", ln.Addr().String(), &gossh.ClientConfig{
		User: "e2e",
		Auth: []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
		// The host key is minted by this test; there is no trust decision here.
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // fixture host key, minted in-process
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// An `exec` session must run to completion and report its own exit status,
// even though the client sends channel EOF the instant it starts.
//
// It did not. `startCommand`'s input goroutine closed the PTY master when the
// client half-closed its stdin — which gossh does immediately for every
// session with no Stdin, i.e. every `sess.Output(...)` — so the child took
// SIGHUP from its controlling terminal before it could write a byte. EVERY
// exec on this fixture answered "Process exited with status 255" with empty
// output.
//
// The one caller is shellintegration.GetRemoteHome, and while the integration
// bundle travelled in the ssh command line its failure was fail-open and cost
// nothing. Since ADR-0049 the bundle travels over SFTP into that home, so the
// same silent 255 turns into "nocx could not copy its shell integration to
// this host" on the user's screen, and three e2e specs with it.
func TestExec_RunsToCompletionWhenTheClientHalfClosesItsStdin(t *testing.T) {
	client := dialFixture(t)

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// The command GetRemoteHome actually runs, spelled exactly the same way.
	out, err := sess.Output("echo $HOME")
	if err != nil {
		t.Fatalf("Output(echo $HOME): %v — an exec that cannot finish makes every publish over SFTP impossible", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		t.Errorf("Output(echo $HOME) = %q, want the remote home", out)
	}
}

// And the case the test above cannot see, which is the one the product is in.
// `Output` gives the session an empty stdin, so the client sends EOF at once
// and the fixture's stdin copier finishes with it. nocx's mux client does the
// opposite: internal/ssh/mux hands the master a socketpair for stdin and holds
// its end open for the life of the session, because the session is a stream it
// may still write to. Every caller of an auxiliary channel is that shape.
//
// The fixture then never finishes. `cmd.Stdin = ch` is not an *os.File, so
// os/exec copies it on a goroutine, and its Wait "will not return until the
// goroutine copying to the process's stdin has completed" — a goroutine
// reading a channel the client is deliberately keeping open. So `echo $HOME`
// exits in microseconds and its exit-status and channel close never leave,
// which leaves the CLIENT reading stdout for an EOF that is waiting on it.
// Both sides wait for the other, and the deadlock breaks only when the whole
// connection dies: measured at 48.2 s in e2e/nocxify-journey.spec.ts, by which
// time the mux master is gone and the SFTP publish that should have followed
// finds no control socket at all (nocx-eoijp).
//
// A real sshd reaps the child and reports its status then and there; it does
// not hold the exit hostage to the client's stdin. The deadline below is a
// bound on a hang, not a measurement — the assertion is that EOF ARRIVES, and
// the timer only turns "never" into a failure instead of a hung test.
func TestExec_ReportsItsExitWhileTheClientHoldsStdinOpen(t *testing.T) {
	client := dialFixture(t)

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// Stdin that never ends and is never closed — the mux client's socketpair,
	// spelled with the cheapest thing that has the same behaviour.
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	sess.Stdin = pr

	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := sess.Start("echo $HOME"); err != nil {
		t.Fatalf("Start(echo $HOME): %v", err)
	}

	type read struct {
		out []byte
		err error
	}
	done := make(chan read, 1)
	go func() {
		b, rErr := io.ReadAll(stdout)
		done <- read{b, rErr}
	}()

	select {
	case r := <-done:
		if strings.TrimSpace(string(r.out)) == "" {
			t.Errorf("stdout = %q, want the remote home", r.out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stdout never reached EOF while the client held its stdin open: " +
			"the fixture is holding the command's exit until a stdin the client will not close, " +
			"which is the deadlock that leaves nocx's SFTP publish with a dead control socket")
	}
}

func TestExec_ClosesChannelWhenTheCommandCannotStart(t *testing.T) {
	dir := t.TempDir()
	// LookPath accepts an executable file whose contents the kernel cannot run.
	//nolint:gosec // this file is private to the test and needs the execute bit to reach Start.
	if err := os.WriteFile(filepath.Join(dir, "bash"), []byte("invalid executable\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	client := dialFixture(t)

	for _, lane := range []struct {
		name string
		pty  bool
	}{{"pipe", false}, {"pty", true}} {
		t.Run(lane.name, func(t *testing.T) {
			sess, err := client.NewSession()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sess.Close() })
			if lane.pty {
				if err := sess.RequestPty("xterm", 24, 80, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := sess.Start("true"); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() { done <- sess.Wait() }()
			select {
			case err := <-done:
				var missing *gossh.ExitMissingError
				if !errors.As(err, &missing) {
					t.Fatalf("Wait = %v, want channel closed without an exit status", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the SSH channel stayed open after the command failed to start")
			}
		})
	}
}

// And the paired failure: a command that exits non-zero reports THAT status,
// not the 255 a signalled child reports. Without this the test above passes
// against a fixture that answers 0 for everything.
func TestExec_ReportsTheCommandsOwnNonZeroStatus(t *testing.T) {
	client := dialFixture(t)

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	err = sess.Run("exit 3")
	var exitErr *gossh.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Run(exit 3) error = %v, want an *ssh.ExitError", err)
	}
	if exitErr.ExitStatus() != 3 {
		t.Errorf("exit status = %d, want 3", exitErr.ExitStatus())
	}
}

// A BARE `shell` REQUEST RUNS THE ACCOUNT'S LOGIN SHELL (nocx-oalo1.8.8).
//
// RFC 4254 §6.5 says that request runs the account's login shell, and a real
// sshd takes it from passwd. This fixture answered every shell request with
// `exec bash -i` whatever `-shell` named, and bash's readline announces
// bracketed paste (DECSET 2004) as it starts — so an e2e stand that configured
// an account shell of /bin/sh was in fact driving a program that had asked for
// mode 2004. nocx frames a submit by the program's own mode on a pane with no
// shell integration (ADR-0004), which is right for the program it was talking
// to and wrong for the one the spec described: two specs read the far pty's
// bytes expecting bare text with CR line endings and were handed a bracketed
// paste with LF ones.
func TestShell_RunsTheAccountsLoginShellRatherThanBash(t *testing.T) {
	dir := t.TempDir()
	accountShell := filepath.Join(dir, "account shell")
	const says = "the account shell ran"
	// #nosec G306 -- an executable test account shell inside t.TempDir.
	if writeErr := os.WriteFile(accountShell, []byte("#!/bin/sh\nprintf '%s\\n' "+shellQuote(says)+"\n"), 0o700); writeErr != nil {
		t.Fatalf("write the account shell: %v", writeErr)
	}
	fixtureLoginShell = accountShell
	t.Cleanup(func() { fixtureLoginShell = "" })

	client := dialFixture(t)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// Read the channel itself rather than handing `sess` a buffer: Wait
	// returns on the exit status, and a buffer filled by the library's own
	// copier can still be mid-copy when it does.
	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout: %v", err)
	}
	var stderr bytes.Buffer
	sess.Stderr = &stderr
	if shellErr := sess.Shell(); shellErr != nil {
		t.Fatalf("Shell: %v", shellErr)
	}
	out, readErr := io.ReadAll(stdout)
	if readErr != nil {
		t.Fatalf("read the shell channel: %v", readErr)
	}
	if waitErr := sess.Wait(); waitErr != nil {
		t.Fatalf("Wait: %v; the shell request's stderr %q", waitErr, stderr.String())
	}
	if !strings.Contains(string(out), says) {
		t.Fatalf("a bare shell request ran something else: output %q, want the account shell's %q", out, says)
	}
}

// And the fallback a stand that names no account shell keeps: a plain
// interactive bash, unchanged from every spec that never set the flag.
func TestShellRequestCommand_ServesTheAccountShellOrAPlainBash(t *testing.T) {
	t.Cleanup(func() { fixtureLoginShell = "" })
	fixtureLoginShell = ""
	if got, want := shellRequestCommand(), "exec bash -i"; got != want {
		t.Errorf("with no account shell the shell request runs %q, want %q", got, want)
	}
	fixtureLoginShell = "/bin/sh"
	if got, want := shellRequestCommand(), "exec '/bin/sh'"; got != want {
		t.Errorf("with /bin/sh as the account shell the shell request runs %q, want %q", got, want)
	}
}

// startFixture starts the in-process server the way run() does and returns
// everything a client needs to reach it: the address, the host key, and the
// user key's signer (the server accepts exactly that key). The listener is
// closed by the test's cleanup.
func startFixture(t *testing.T) (addr string, hostKey gossh.PublicKey, userSigner gossh.Signer) {
	t.Helper()
	hostSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	userSigner, _, _, err = signer()
	if err != nil {
		t.Fatalf("user signer: %v", err)
	}
	return serveFixture(t, hostSigner, userSigner, serverFaults{}), hostSigner.PublicKey(), userSigner
}

// serveFixture serves the fixture on an ephemeral loopback address through the
// accept loop run() uses, presenting hostSigner and accepting exactly
// userSigner, with f staged. It returns the address; the listener is closed by
// the test's cleanup.
func serveFixture(t *testing.T, hostSigner, userSigner gossh.Signer, f serverFaults) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go acceptor(ln, f, perConnection(newHostKeyRing(hostSigner), func(net.Conn) connConfig {
		return connConfig{
			userSigner:    userSigner,
			algorithms:    modernPubkeyAlgorithms,
			faults:        f,
			onAuthAttempt: func() {},
		}
	}))
	return ln.Addr().String()
}

// dial opens a client connection to the fixture, trusting exactly the host
// key startFixture returned.
func dial(t *testing.T, addr string, hostKey gossh.PublicKey, userSigner gossh.Signer) *gossh.Client {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	config := &gossh.ClientConfig{
		User: "e2e",
		Auth: []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
		HostKeyCallback: func(_ string, _ net.Addr, key gossh.PublicKey) error {
			if string(key.Marshal()) != string(hostKey.Marshal()) {
				return fmt.Errorf("host key mismatch")
			}
			return nil
		},
	}
	sshConn, chans, reqs, err := gossh.NewClientConn(conn, addr, config)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("ssh connect: %v", err)
	}
	client := gossh.NewClient(sshConn, chans, reqs)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestExecChannelIsPtyLess proves the fixture is faithful to sshd for exec
// channels: no pty means no line discipline, so a binary frame survives.
// A pty would turn the 0x0A into 0x0D 0x0A and echo the input back.
func TestExecChannelIsPtyLess(t *testing.T) {
	addr, hostKey, signer := startFixture(t)
	client := dial(t, addr, hostKey, signer)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	defer func() { _ = sess.Close() }()

	stdin, err := sess.StdinPipe()
	if err != nil {
		t.Fatalf("stdin: %v", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout: %v", err)
	}
	if err = sess.Start("cat"); err != nil {
		t.Fatalf("start: %v", err)
	}

	want := []byte{0x00, 0x0A, 0x0D, 0x0A, 0xFF, 'x'}
	if _, err = stdin.Write(want); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = stdin.Close()

	got, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("bytes mangled: want %v, got %v", want, got)
	}
}

// TestSFTPSubsystemServesTheRealFilesystem proves the fixture is faithful
// to sshd for the sftp subsystem: the helper install path (plan Task 9,
// internal/ssh.HelperInstallConn) writes the versioned binary through an
// SFTP lease, and a fixture that refuses the subsystem would make every
// remote helper install answer deployFailed instead of serving the panel.
// pkg/sftp's server serves the real filesystem with absolute paths, which
// is exactly what the installer needs — its paths are absolute
// (~/.nocx/helper/<version>-<goos>-<goarch>-<hash>/), and a server rooted
// at a virtual directory would fail the install in a different way. The
// create-and-read round trip through an absolute path is the assertion,
// not merely that the subsystem request was accepted.
func TestSFTPSubsystemServesTheRealFilesystem(t *testing.T) {
	addr, hostKey, signer := startFixture(t)
	client := dial(t, addr, hostKey, signer)

	conn, err := sftp.NewClient(client)
	if err != nil {
		t.Fatalf("sftp connect: %v", err)
	}
	defer func() { _ = conn.Close() }()

	target := filepath.Join(t.TempDir(), "installed-helper")
	want := []byte{0x00, 0x0A, 0x0D, 0xFF, 'f', 'r', 'a', 'm', 'e'}
	f, err := conn.Create(target)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err = f.Write(want); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err = f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	rf, err := conn.Open(target)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	got, err := io.ReadAll(rf)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	_ = rf.Close()
	if !bytes.Equal(got, want) {
		t.Fatalf("bytes mangled: want %v, got %v", want, got)
	}
}

// TestSFTPRootIsTheAccountHomeNotTheProcessCwd pins the sftp server's
// relative-path root: a real sshd's sftp-server starts in the user's home,
// and the helper install lease discovers that home via SFTP RealPath(".")
// (internal/ssh.HelperInstallConn.Home). The fixture chdirs into the seeded
// repository at -repo, so a server rooted at the process cwd would answer
// the repository path as the home and install the helper INTO the
// repository — the acceptance test caught exactly that. The process cwd is
// moved away from the home before the assertion, which is the condition
// that used to fail.
func TestSFTPRootIsTheAccountHomeNotTheProcessCwd(t *testing.T) {
	home := os.Getenv("HOME")
	if home == "" {
		t.Skip("no HOME to assert the sftp root against")
	}
	t.Chdir(t.TempDir()) // the server must NOT root relative paths here

	addr, hostKey, signer := startFixture(t)
	client := dial(t, addr, hostKey, signer)

	conn, err := sftp.NewClient(client)
	if err != nil {
		t.Fatalf("sftp connect: %v", err)
	}
	defer func() { _ = conn.Close() }()

	got, err := conn.Getwd() // client Getwd is the server's RealPath(".")
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if got != home {
		t.Fatalf("sftp root = %q, want the account home %q", got, home)
	}
}

// The fixture must carry a direct-tcpip channel, because that is what an API
// request routed through a connection IS.
//
// `apisend`'s connection route leases the pooled SSH connection and dials
// through it — one direct-tcpip channel per HTTP connection — and REFUSES
// rather than falling back to a local dial, so a far side that rejects the
// channel type makes the whole routed half of the import unwatchable: the
// fetch fails for a reason that has nothing to do with the product. This
// fixture rejected every type but `session` until nocx-n4rep.
//
// A round trip, not an accept. A server that accepted the channel and spliced
// nothing would satisfy `Dial` and fail every byte after it, so this writes
// through the channel and reads the answer back off a listener the test owns.
func TestDirectTCPIP_ForwardsToTheAddressTheChannelNames(t *testing.T) {
	client := dialFixture(t)

	// The far side of the forward: an echo listener this test binds on an
	// ephemeral port, so nothing outside the run is ever reached.
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = target.Close() })
	go func() {
		for {
			c, acceptErr := target.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	conn, err := client.Dial("tcp", target.Addr().String())
	if err != nil {
		t.Fatalf("Dial through the fixture: %v — the far side forwards no TCP, so nothing routed through a connection can be watched", err)
	}
	defer func() { _ = conn.Close() }()

	const payload = "the request rides the channel, not this machine's interface"
	if _, err := conn.Write([]byte(payload)); err != nil {
		t.Fatalf("Write through the channel: %v", err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("ReadFull from the channel: %v", err)
	}
	if string(got) != payload {
		t.Errorf("read back %q, want %q", got, payload)
	}
}

// And the paired failure: an address the fixture cannot reach is REFUSED, and
// the refusal arrives — it does not hang.
//
// Both halves matter. A fixture that answered success for an address nothing
// is listening on would let a spec pass while the bytes went nowhere; one that
// simply never answered would turn a wrong address into a timeout somewhere
// else entirely, which is the failure mode the dial bound above exists for.
func TestDirectTCPIP_AnAddressItCannotReachIsRefusedNotHung(t *testing.T) {
	client := dialFixture(t)

	// A port nothing holds: bound and released, so the number is real and
	// certainly free rather than hand-picked.
	spare, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	dead := spare.Addr().String()
	if err := spare.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// The bound is the assertion: `Dial` must come back, not sit there. It is
	// far below the fixture's own dial timeout, so a fixture that waited out
	// its bound would fail here rather than pass slowly.
	answered := make(chan error, 1)
	go func() {
		c, dialErr := client.Dial("tcp", dead)
		if c != nil {
			_ = c.Close()
		}
		answered <- dialErr
	}()
	select {
	case dialErr := <-answered:
		if dialErr == nil {
			t.Errorf("Dial(%s) succeeded; nothing is listening there", dead)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Dial(%s) never answered; a far side that hangs turns a wrong address into a timeout elsewhere", dead)
	}
}

// Everything the fixture does not serve is STILL refused, and by name.
//
// Teaching it direct-tcpip widened what it accepts, and the risk of that
// change is a handler that accepts anything: a fixture that took an x11
// channel and did nothing with it would let a spec above it prove the wrong
// thing. `UnknownChannelType` is the reason code gossh reports as
// `ssh.OpenChannelError`, and it is what a real sshd answers.
func TestChannel_AnUnknownTypeIsStillRejectedByName(t *testing.T) {
	client := dialFixture(t)

	_, _, err := client.OpenChannel("x11", nil)
	if err == nil {
		t.Fatal("the fixture accepted a channel type it does not serve")
	}
	var openErr *gossh.OpenChannelError
	if !errors.As(err, &openErr) {
		t.Fatalf("OpenChannel(x11) error = %v, want an *ssh.OpenChannelError", err)
	}
	if openErr.Reason != gossh.UnknownChannelType {
		t.Errorf("reason = %v, want %v", openErr.Reason, gossh.UnknownChannelType)
	}
}

// The fixture's slow link is a STATE, not a rate the suite hopes for: uploads
// are paced while the gate file is absent and are ordinary the moment it
// exists. That is what lets a spec watch a helper install for as long as its
// assertions need and then let the same install finish (nocx-3an1s.2.10).
func TestSFTPUploadRateIsTheSlowLinkOnlyWhileItsGateIsAbsent(t *testing.T) {
	previousUntil, previousBps := sftpSlowUntil, sftpUploadBps
	t.Cleanup(func() { sftpSlowUntil, sftpUploadBps = previousUntil, previousBps })

	gate := filepath.Join(t.TempDir(), "full-speed")

	sftpSlowUntil, sftpUploadBps = "", 500_000
	if got := sftpUploadRate(); got != 0 {
		t.Fatalf("with no gate named the link is paced at %d, want ordinary", got)
	}

	sftpSlowUntil, sftpUploadBps = gate, 0
	if got := sftpUploadRate(); got != 0 {
		t.Fatalf("with no rate configured the link is paced at %d, want ordinary", got)
	}

	sftpSlowUntil, sftpUploadBps = gate, 500_000
	if got := sftpUploadRate(); got != 500_000 {
		t.Fatalf("while the gate is absent the link is paced at %d, want 500000", got)
	}

	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatalf("create the gate: %v", err)
	}
	if got := sftpUploadRate(); got != 0 {
		t.Fatalf("once the gate exists the link is paced at %d, want ordinary", got)
	}
}

// The far program's input record: what a spec reads to decide "the bytes the
// shell received equal the bytes that were typed" (nocx-3j4ua).
//
// The writer must record exactly what the pty ACCEPTED, never what it tried
// to write: a short write recorded whole would make the file claim bytes the
// program never had, which is the one error a comparison against typed input
// cannot absorb.
func TestInputLog_RecordsOnlyTheBytesThePtyAccepted(t *testing.T) {
	dir := t.TempDir()
	inputLogDir = dir
	t.Cleanup(func() { inputLogDir = "" })

	first, firstName, err := openInputLog()
	if err != nil {
		t.Fatalf("openInputLog: %v", err)
	}
	if firstName == "" || !strings.HasPrefix(firstName, dir) {
		t.Fatalf("the input log path %q is not under the directory that was asked for (%q)", firstName, dir)
	}
	second, secondName, err := openInputLog()
	if err != nil {
		t.Fatalf("openInputLog: %v", err)
	}
	if secondName == firstName {
		t.Fatalf("two shell channels share the input log %q; a spec could not tell one session's bytes from another's", firstName)
	}

	// A real pty on one side, so the accepted count is the kernel's answer
	// rather than a number this test made up.
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty open: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	w := recordingWriter{master: master, log: first}
	payload := []byte("apt-get update\r")
	n, werr := w.Write(payload)
	if werr != nil || n != len(payload) {
		t.Fatalf("recorded write = (%d, %v), want (%d, nil)", n, werr, len(payload))
	}
	_ = first.Close()
	_ = second.Close()

	recorded, err := os.ReadFile(firstName) //nolint:gosec // a path this test just created under t.TempDir()
	if err != nil {
		t.Fatalf("read the input log: %v", err)
	}
	if string(recorded) != string(payload) {
		t.Fatalf("the log holds %q, want exactly the bytes the pty accepted %q", recorded, payload)
	}
	other, err := os.ReadFile(secondName) //nolint:gosec // a path this test just created under t.TempDir()
	if err != nil {
		t.Fatalf("read the second input log: %v", err)
	}
	if len(other) != 0 {
		t.Fatalf("the second shell channel's log holds %q; it saw no input", other)
	}
}

// TestWindowChange_ResizesThePtyOfARunningShell proves the fixture's
// window-change reaches the child's pty after the shell has started.
//
// It did not. startCommand closes the parent's slave copy as soon as the child
// owns the pty (so the child's exit is an EOF on the master), and the
// window-change handler then called pty.Setsize on that closed fd. Setsize
// answered "use of closed file", the error was dropped, and every resize after
// a shell started left the remote pty at its pty-req size. A client whose
// window had a different size then painted the program at one width and read
// it at another — the ssh case of e2e/top-split.spec.ts.
func TestWindowChange_ResizesThePtyOfARunningShell(t *testing.T) {
	addr, hostKey, userSigner := startFixture(t)
	client := dial(t, addr, hostKey, userSigner)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	defer func() { _ = sess.Close() }()

	stdin, err := sess.StdinPipe()
	if err != nil {
		t.Fatalf("stdin: %v", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout: %v", err)
	}
	if err = sess.RequestPty("xterm", 137, 43, gossh.TerminalModes{}); err != nil {
		t.Fatalf("pty-req: %v", err)
	}
	if err = sess.Shell(); err != nil {
		t.Fatalf("shell: %v", err)
	}

	// ONE reader for the whole session, so a chunk that arrives early is not
	// lost between two waits.
	chunks := make(chan string, 64)
	go func() {
		buf := make([]byte, 1024)
		for {
			n, readErr := stdout.Read(buf)
			if n > 0 {
				chunks <- string(buf[:n])
			}
			if readErr != nil {
				close(chunks)
				return
			}
		}
	}()
	waitFor := func(want string) {
		t.Helper()
		var seen strings.Builder
		deadline := time.After(10 * time.Second)
		for {
			if strings.Contains(seen.String(), want) {
				return
			}
			select {
			case chunk, ok := <-chunks:
				if !ok {
					t.Fatalf("the shell ended before it said %q; saw %q", want, seen.String())
				}
				seen.WriteString(chunk)
			case <-deadline:
				t.Fatalf("the shell never said %q; saw %q", want, seen.String())
			}
		}
	}

	// A command that has already run is what proves the shell, not merely the
	// channel, is up; only then does a window-change reach a running pty.
	if _, err = io.WriteString(stdin, "echo SHELL-READY\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	waitFor("SHELL-READY")

	if err = sess.WindowChange(41, 137); err != nil {
		t.Fatalf("window-change: %v", err)
	}
	if _, err = io.WriteString(stdin, "stty size\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	waitFor("41 137")
}

// -drop-after-accept stages what a real sshd does at MaxStartups: the TCP
// connection is ACCEPTED and then closed before a single SSH byte, so a client
// sees its dial succeed and its handshake die. The next attempt is served
// normally, because the shape being staged is one dropped connection and not a
// host that is gone — the distinction a reconnect path has to make.
func TestDropAfterAccept_ResetsTheNextConnectionAndThenServes(t *testing.T) {
	hostSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	userSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("user signer: %v", err)
	}
	addr := serveFixture(t, hostSigner, userSigner, serverFaults{dropAfterAccept: 1})

	// What the client sees is a connection that is reset and never carries a
	// handshake. Whether the reset lands before connect(2) returns or on the
	// first read afterwards is a race the kernel decides — a server that
	// accepts and resets at once can win either — so both are accepted here.
	// A REFUSAL is not: that would be a host that was never listening, which
	// is a different condition and a different fault.
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		if !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("dial: %v, want a reset connection", err)
		}
	} else {
		defer func() { _ = conn.Close() }()
		if dlErr := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); dlErr != nil {
			t.Fatalf("set read deadline: %v", dlErr)
		}
		var one [1]byte
		_, err = conn.Read(one[:])
		if err == nil {
			t.Fatal("the dropped connection sent an SSH version byte; a host at MaxStartups sends nothing at all")
		}
		if !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("read after the drop = %v, want a connection reset", err)
		}
	}

	// And the drop is bounded: the next connection authenticates and opens a
	// session.
	client := dial(t, addr, hostSigner.PublicKey(), userSigner)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession on the connection after the drop: %v", err)
	}
	_ = sess.Close()
}

// -changed-host-key presents a key other than the one the fixture's
// KNOWNHOSTS= line names, which is the shape of a host whose key changed under
// a client that trusts its own record. A client that trusts the advertised key
// must be refused, and the refusal must be about the key — not a timeout, and
// not a successful connection to a host somebody else is now answering as.
func TestChangedHostKey_RefusesAClientTrustingTheAdvertisedKey(t *testing.T) {
	advertised, _, _, err := signer()
	if err != nil {
		t.Fatalf("advertised signer: %v", err)
	}

	unchanged, err := presentedHostKey(false, advertised)
	if err != nil {
		t.Fatalf("presentedHostKey(false): %v", err)
	}
	if !bytes.Equal(unchanged.PublicKey().Marshal(), advertised.PublicKey().Marshal()) {
		t.Fatal("without -changed-host-key the fixture presents a key its KNOWNHOSTS= line does not name")
	}
	presented, err := presentedHostKey(true, advertised)
	if err != nil {
		t.Fatalf("presentedHostKey(true): %v", err)
	}
	if bytes.Equal(presented.PublicKey().Marshal(), advertised.PublicKey().Marshal()) {
		t.Fatal("with -changed-host-key the fixture presents the same key, so no client can see a change")
	}

	userSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("user signer: %v", err)
	}
	addr := serveFixture(t, presented, userSigner, serverFaults{})

	changed := errors.New("test: the host key differs from the record")
	_, err = gossh.Dial("tcp", addr, &gossh.ClientConfig{
		User: "e2e",
		Auth: []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
		HostKeyCallback: func(_ string, _ net.Addr, key gossh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), advertised.PublicKey().Marshal()) {
				return changed
			}
			return nil
		},
		Timeout: 10 * time.Second,
	})
	if err == nil {
		t.Fatal("a client trusting the advertised key was let in, so the fixture presented that key after all")
	}
	if !errors.Is(err, changed) {
		t.Fatalf("dial error = %v, want the host-key refusal", err)
	}
}

// -sign-in-delay holds the answer to a real userauth attempt, so a person
// waits at the prompt on a host that is slow rather than broken. The delay is
// asserted as a floor, and only a floor: the connection must ALSO authenticate
// and open a session, which is the half that says "late" and not "refused".
func TestSignInDelay_HoldsTheSignInWithoutRefusingIt(t *testing.T) {
	hostSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	userSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("user signer: %v", err)
	}
	const delay = 200 * time.Millisecond
	addr := serveFixture(t, hostSigner, userSigner, serverFaults{signInDelay: delay})

	started := time.Now()
	client := dial(t, addr, hostSigner.PublicKey(), userSigner)
	elapsed := time.Since(started)

	// The dial's work is the TCP connection, the version exchange and the
	// sign-in: nowhere near a fifth of a second by itself, so a connection
	// that came back faster than most of the hold was not held. The floor is
	// under the delay rather than at it, which is what keeps a slow machine
	// from tripping a test that only means to prove the hold happens.
	if elapsed < delay/4*3 {
		t.Fatalf("sign-in through -sign-in-delay=%v completed in %v, want at least %v", delay, elapsed, delay/4*3)
	}

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession after a delayed sign-in: %v", err)
	}
	_ = sess.Close()
}
