package main

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// TestFixture_StopEndsTheShellsItStarted is the wiring test the teardown did
// not have (nocx-y5jx1.1, ALX-3525).
//
// What a person does: a spec starts this fixture on a disposable account home,
// opens a shell through it, and — when the row is over — asks the fixture to
// stop and removes the home, which is what `stopSshd` plus `rmSync` do.
// What happened: the shells run in sessions of their own (`ptySetctty` sets
// Setsid), so the signal that ended the fixture left them running. An
// interactive bash writes `~/.bash_history` as the closed pty hangs it up, and
// a removal that started at the exit event answered `ENOTEMPTY` — a passing row
// reported as a failing one (CI run 48604641713,
// `e2e/ssh-acceptance-order.spec.ts:294`).
// What this requires: after the fixture is asked to stop and its exit is
// observed, the shell it started is gone — so the account home beside it can be
// removed without racing a writer.
//
// The shell is asked for its own `$$` so the pid is the far program's account
// rather than this test's guess, and every wait is on an event: the fixture's
// READY line, the marker the shell printed, the process's exit.
func TestFixture_StopEndsTheShellsItStarted(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("the account home: %v", err)
	}

	// os.Args[0] is this test binary, and fixtureModeEnv makes TestMain call
	// run() — the function main() calls — with these flags. TMPDIR is its own
	// because run() mints the fixture's keys under os.TempDir().
	//nolint:gosec // this test's own binary, in fixture mode, by this test's decision
	fixture := exec.Command(os.Args[0])
	fixture.Env = append(os.Environ(), fixtureModeEnv+"=1", "HOME="+home, "TMPDIR="+t.TempDir())
	fixture.Stderr = os.Stderr
	stdout, err := fixture.StdoutPipe()
	if err != nil {
		t.Fatalf("the fixture's stdout: %v", err)
	}
	if startErr := fixture.Start(); startErr != nil {
		t.Fatalf("start the fixture: %v", startErr)
	}
	exited := false
	t.Cleanup(func() {
		if exited {
			return
		}
		_ = fixture.Process.Kill()
		_ = fixture.Wait()
	})

	lines := readFixtureLines(stdout)
	addr := strings.TrimPrefix(lines.waitFor(t, "ADDR=", func(line string) bool {
		return strings.HasPrefix(line, "ADDR=")
	}), "ADDR=")
	userKeyPath := strings.TrimPrefix(lines.waitFor(t, "USERKEY=", func(line string) bool {
		return strings.HasPrefix(line, "USERKEY=")
	}), "USERKEY=")
	lines.waitFor(t, "READY", func(line string) bool { return line == "READY" })

	keyBytes, err := os.ReadFile(userKeyPath)
	if err != nil {
		t.Fatalf("the fixture's user key: %v", err)
	}
	userSigner, err := gossh.ParsePrivateKey(keyBytes)
	if err != nil {
		t.Fatalf("parse the fixture's user key: %v", err)
	}
	client, err := gossh.Dial("tcp", addr, &gossh.ClientConfig{
		User:            "e2e",
		Auth:            []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // the fixture minted this host key for this test
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial the fixture: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	shellPID := openShellAndAskItsPID(t, client)

	if err := fixture.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("ask the fixture to stop: %v", err)
	}
	waitForFixtureExit(t, fixture)
	exited = true

	lines.waitFor(t, "SESSIONSENDED=", func(line string) bool {
		return strings.HasPrefix(line, "SESSIONSENDED=")
	})
	if err := syscall.Kill(shellPID, 0); err == nil {
		t.Fatalf("shell pid %d is still running after the fixture stopped", shellPID)
	}
	if err := os.RemoveAll(home); err != nil {
		t.Fatalf("the account home could not be removed after the fixture stopped: %v", err)
	}
}

// openShellAndAskItsPID starts an interactive shell over the fixture, has it
// print its own pid, and answers that pid once the marker has been read.
func openShellAndAskItsPID(t *testing.T, client *gossh.Client) int {
	t.Helper()
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("open a session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	stdin, err := sess.StdinPipe()
	if err != nil {
		t.Fatalf("session stdin: %v", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("session stdout: %v", err)
	}
	if err := sess.RequestPty("xterm", 24, 80, gossh.TerminalModes{}); err != nil {
		t.Fatalf("request a pty: %v", err)
	}
	if err := sess.Start("exec bash -i"); err != nil {
		t.Fatalf("start the shell: %v", err)
	}
	// The marker is split so the PTY's echo of this line cannot be mistaken
	// for the shell's answer (the same reason pty_lifetime_test.go splits its
	// own).
	if _, err := io.WriteString(stdin, `sh -c 'echo NOCXSHELL=""$$'`+"\n"); err != nil {
		t.Fatalf("ask the shell for its pid: %v", err)
	}
	seen := make(chan int, 1)
	go func() {
		scan := bufio.NewScanner(stdout)
		for scan.Scan() {
			if _, text, ok := strings.Cut(scan.Text(), "NOCXSHELL="); ok {
				pid, convErr := strconv.Atoi(strings.TrimSpace(text))
				if convErr != nil {
					continue
				}
				seen <- pid
				_, _ = io.Copy(io.Discard, stdout)
				return
			}
		}
		close(seen)
	}()
	guard := time.NewTimer(30 * time.Second)
	defer guard.Stop()
	select {
	case pid, ok := <-seen:
		if !ok || pid <= 0 {
			t.Fatal("the shell printed no pid")
		}
		return pid
	case <-guard.C:
		t.Fatal("the shell did not print its pid")
	}
	return 0
}

// waitForFixtureExit requires the fixture to have exited, with the status of an
// orderly stop rather than the one a signal leaves.
func waitForFixtureExit(t *testing.T, fixture *exec.Cmd) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fixture.Wait() }()
	guard := time.NewTimer(30 * time.Second)
	defer guard.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the fixture did not exit cleanly after SIGTERM: %v", err)
		}
	case <-guard.C:
		t.Fatalf("the fixture is still running 30s after SIGTERM")
	}
}
