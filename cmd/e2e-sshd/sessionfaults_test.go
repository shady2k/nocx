package main

// The shell-stage faults of design §10, asserted where the fixture decides
// them: a host at MaxSessions, and an account whose `.bashrc` breaks the login
// shell.
//
// WHAT THESE TESTS ARE FOR, and what they deliberately are not. Q7 and C2 say
// that whatever integration does, a raw terminal takes input — a statement
// about the product, proved by the specs that drive the app. What has to hold
// HERE is the premise: that the fixture really produces the two hosts those
// specs describe. A MaxSessions fixture that refused every channel, or a
// `.bashrc` that bash never sourced, would let a spec assert about a host
// nobody has.
//
// Every wait below is on an observable the action produces — the far program's
// input log, the kernel's echo of the bytes that were typed, the marker the
// planted rc writes, the channel the host grants once a slot is free. None of
// them sleeps a duration and then reads a value.

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// startFixtureWithFaults is startFixture with the server faults staged;
// main_test.go's startFixture stages none.
func startFixtureWithFaults(t *testing.T, f serverFaults) (addr string, hostKey gossh.PublicKey, userSigner gossh.Signer) {
	t.Helper()
	hostSigner, _, _, err := signer()
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	userSigner, _, _, err = signer()
	if err != nil {
		t.Fatalf("user signer: %v", err)
	}
	return serveFixture(t, hostSigner, userSigner, f), hostSigner.PublicKey(), userSigner
}

// waitFor waits for cond, which is a reading of a state some action produces.
// The deadline is not the assertion: it is how long a state that never arrives
// is allowed to keep the test waiting before the failure is reported.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited 10s for %s and it never happened", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// shellUnderTest opens one interactive shell channel on the fixture and returns
// it with a live copy of everything it wrote. The copy is read continuously by
// its own goroutine: the stream is the assertion's subject, and a reader that
// only drained at the end would have nothing to look at while the shell is
// still up.
//
// Stdin comes back with the session because gossh takes its pipes BEFORE the
// process starts — a StdinPipe asked for after Shell() answers "StdinPipe after
// process started".
func shellUnderTest(t *testing.T, client *gossh.Client) (sess *gossh.Session, out *lockedBuffer, stdin io.WriteCloser) {
	t.Helper()
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	if ptyErr := sess.RequestPty("xterm-256color", 24, 80, gossh.TerminalModes{}); ptyErr != nil {
		t.Fatalf("request pty: %v", ptyErr)
	}
	reader, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stdin, err = sess.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	out = &lockedBuffer{}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := reader.Read(buf)
			if n > 0 {
				_, _ = out.Write(buf[:n])
			}
			if readErr != nil {
				return
			}
		}
	}()
	if err := sess.Shell(); err != nil {
		t.Fatalf("start shell: %v", err)
	}
	return sess, out, stdin
}

// lockedBuffer is the shell's output, readable from the test while its reader
// goroutine appends.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// inputLogHolds reports whether any shell channel's input log under dir holds
// want. The record is the FAR PROGRAM's account of what arrived, which is the
// only place "the terminal took the input" can be read from: the echo below
// says the tty answered, and this says the bytes were given to the pty.
func inputLogHolds(dir, want string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		body, readErr := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // the fixture's own record under t.TempDir()
		if readErr == nil && strings.Contains(string(body), want) {
			return true
		}
	}
	return false
}

// withInputLog makes dir the fixture's input-log directory for one test and
// puts the package's switch back afterwards.
func withInputLog(t *testing.T, dir string) {
	t.Helper()
	previous := inputLogDir
	inputLogDir = dir
	t.Cleanup(func() { inputLogDir = previous })
}

// TestMaxSessions_RefusesTheChannelBeyondTheLimitAndFreesTheSlotOnClose is
// sshd's MaxSessions as §5.2 depends on it: the first channel is granted and
// usable, the second is refused as administratively prohibited, and the slot
// the first held is free again once it closes — which is what makes the
// candidate-closed-then-plain recovery possible at all. A fixture that never
// gave the slot back would stage `failed(no-channel)` where the design says the
// person gets a shell.
func TestMaxSessions_RefusesTheChannelBeyondTheLimitAndFreesTheSlotOnClose(t *testing.T) {
	addr, hostKey, userSigner := startFixtureWithFaults(t, serverFaults{maxSessions: 1})
	client := dial(t, addr, hostKey, userSigner)

	// An interactive shell HOLDS its channel. MaxSessions counts channels that
	// are open, so a command that finishes gives its slot back — which is why
	// the channel held here is a shell and not a one-shot exec.
	first, out, stdin := shellUnderTest(t, client)
	if _, err := stdin.Write([]byte("echo first-$((6*7))\r")); err != nil {
		t.Fatalf("write to the first channel: %v", err)
	}
	waitFor(t, "the first channel to run the typed command", func() bool {
		return strings.Contains(out.String(), "first-42")
	})

	if _, err := client.NewSession(); err == nil {
		t.Fatal("a second session channel was granted on a host at MaxSessions 1")
	} else if !strings.Contains(err.Error(), "administratively prohibited") {
		t.Fatalf("the second channel was refused with %q; a real sshd answers administratively prohibited, and the client names that reason", err)
	}

	// The server learns of the close asynchronously, so this waits for the
	// state the close produces — a channel the host grants — rather than
	// assuming the slot came back the moment Close returned.
	if err := first.Close(); err != nil {
		t.Fatalf("close the first channel: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		next, err := client.NewSession()
		if err == nil {
			nextOut, runErr := next.Output("printf slot-freed")
			if runErr != nil {
				t.Fatalf("the channel opened after a close must be usable: %v", runErr)
			}
			if string(nextOut) != "slot-freed" {
				t.Fatalf("the channel opened after a close printed %q, want %q", nextOut, "slot-freed")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the slot the closed channel held never came back: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestBashrc_HangTakesInputAndNeverExecutesIt is the hung `.bashrc` fault Q7
// is stated against.
//
// A login shell whose rc never returns is a host where integration cannot
// finish and a raw terminal still has to take the person's input. Three facts,
// each an observable: bash sourced the planted file (its marker), the pty was
// given the bytes that were typed (the far program's own input log), and the
// kernel echoed those bytes back (which is also the barrier — once the echo of
// what this test typed has arrived, anything bash wrote before it has arrived
// too). What did NOT happen is read at that barrier: the command was never
// executed, and no accepted-domain marker was emitted.
func TestBashrc_HangTakesInputAndNeverExecutesIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path, err := plantBashrc(home, bashrcHang)
	if err != nil {
		t.Fatalf("plantBashrc(hang): %v", err)
	}
	if want := filepath.Join(home, ".bashrc"); path != want {
		t.Fatalf("plantBashrc wrote %q, want %q — a login shell reads no other file", path, want)
	}
	logDir := t.TempDir()
	withInputLog(t, logDir)

	addr, hostKey, userSigner := startFixtureWithFaults(t, serverFaults{})
	client := dial(t, addr, hostKey, userSigner)
	_, out, stdin := shellUnderTest(t, client)
	// `$((6*7))` rather than a literal: the echo of the typed line carries the
	// formula, so RAN42 can only appear if the shell actually executed it.
	const typed = "echo RAN$((6*7))\r"
	if _, err := stdin.Write([]byte(typed)); err != nil {
		t.Fatalf("write to the shell: %v", err)
	}

	waitFor(t, "the planted .bashrc to be sourced", func() bool {
		_, statErr := os.Stat(filepath.Join(home, bashrcMarker))
		return statErr == nil
	})
	waitFor(t, "the shell's own input log to hold the typed bytes", func() bool {
		return inputLogHolds(logDir, "echo RAN$((6*7))")
	})
	waitFor(t, "the tty to echo the typed bytes", func() bool {
		return strings.Contains(out.String(), "echo RAN")
	})

	body := out.String()
	if strings.Contains(body, "RAN42") {
		t.Fatalf("a shell whose .bashrc never returns executed the command anyway; the output was %q", body)
	}
	if strings.Contains(body, "\x1b]133;") {
		t.Fatalf("a shell that never finished starting emitted an accepted-domain marker; the output was %q", body)
	}
}

// TestBashrc_NoisyChattersAndStillRunsACommand is C15's other half: an account
// that says things a sentence and then behaves. Nothing it printed is an
// accepted domain, and the shell is usable — so a fallback that paints no blocks
// over it keeps a working shell, which is the state C15 requires a failed
// acceptance to leave.
func TestBashrc_NoisyChattersAndStillRunsACommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if _, err := plantBashrc(home, bashrcNoisy); err != nil {
		t.Fatalf("plantBashrc(noisy): %v", err)
	}
	logDir := t.TempDir()
	withInputLog(t, logDir)

	addr, hostKey, userSigner := startFixtureWithFaults(t, serverFaults{})
	client := dial(t, addr, hostKey, userSigner)
	_, out, stdin := shellUnderTest(t, client)

	waitFor(t, "the planted .bashrc to be sourced", func() bool {
		_, statErr := os.Stat(filepath.Join(home, bashrcMarker))
		return statErr == nil
	})
	waitFor(t, "the account's chatter to arrive", func() bool {
		return strings.Contains(out.String(), "this account has something to say")
	})

	if _, err := stdin.Write([]byte("echo RAN$((6*7))\r")); err != nil {
		t.Fatalf("write to the shell: %v", err)
	}
	waitFor(t, "the noisy shell to execute the typed command", func() bool {
		return strings.Contains(out.String(), "RAN42")
	})
	if body := out.String(); strings.Contains(body, "\x1b]133;") {
		t.Fatalf("the fixture emitted an accepted-domain marker of its own; the output was %q", body)
	}
}

// TestPlantBashrc_RefusesAModeItDoesNotKnow keeps the switch honest: a typo in
// `-bashrc` must fail the run rather than plant nothing and leave a spec
// asserting about an account that was never broken.
func TestPlantBashrc_RefusesAModeItDoesNotKnow(t *testing.T) {
	if _, err := plantBashrc(t.TempDir(), "hung"); err == nil {
		t.Fatal("plantBashrc accepted the unknown mode \"hung\"")
	}
	home := t.TempDir()
	path, err := plantBashrc(home, "")
	if err != nil {
		t.Fatalf("the empty mode must plant nothing, not fail: %v", err)
	}
	if path != "" {
		t.Fatalf("the empty mode announced %q; it plants no file", path)
	}
	if _, err := os.Stat(filepath.Join(home, ".bashrc")); !os.IsNotExist(err) {
		t.Fatalf("the empty mode wrote a .bashrc anyway (stat err = %v)", err)
	}
}
