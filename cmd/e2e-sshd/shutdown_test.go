package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

// These are the wiring tests the teardown did not have (nocx-y5jx1.1,
// ALX-3525).
//
// What a person does: a spec starts this fixture on a disposable account home,
// opens a shell or an exec through it, and — when the row is over — asks the
// fixture to stop and removes the home, which is what `stopSshd` plus `rmSync`
// do.
// What happened: the shells run in sessions of their own (`ptySetctty` sets
// Setsid), so the signal that ended the fixture left them running. An
// interactive bash writes `~/.bash_history` as the closed pty hangs it up, and
// a removal that started at the exit event answered `ENOTEMPTY` — a passing row
// reported as a failing one (CI run 48604641713,
// `e2e/ssh-acceptance-order.spec.ts:294`).
// What these require: after the fixture is asked to stop and its exit is
// observed, every process it started is gone — so the account home beside them
// can be removed without racing a writer.
//
// THE PID IS ASKED OF THE PROGRAM THAT MUST DIE, and that is the point the
// first version of these tests got wrong (ALX-3532 review). `sh -c 'echo $$'`
// inside single quotes is expanded by the ephemeral `sh`, not by the shell
// under test: the pid printed belongs to a process that has already exited, so
// a fixture that killed nothing would still pass. Each test here prints `$$`
// from the shell itself, requires that pid to be ALIVE before the stop, and only
// then requires it gone.
func TestFixture_StopEndsTheShellsItStarted(t *testing.T) {
	f := startFixtureBinary(t)
	shellPID := f.openPTYShell(t)

	requireAlive(t, shellPID)
	f.askToStop(t, 1)

	requireGone(t, shellPID)
	requireHomeRemovable(t, f.home)
}

// TestFixture_StopKillsAShellThatIgnoresTheHangup is the escalation: a shell
// that traps SIGHUP is killed rather than waited on, and the fixture still
// answers with an orderly exit — a shutdown that hung on it would hold every
// spec that uses this fixture.
//
// It is a PIPE session on purpose: closing a pty master also ends a shell that
// ignores the signal (its reads start failing), so a pty case would pass on the
// hangup and never reach the SIGKILL round.
func TestFixture_StopKillsAShellThatIgnoresTheHangup(t *testing.T) {
	f := startFixtureBinary(t)
	shellPID := f.openPipeShellIgnoringHangup(t)

	requireAlive(t, shellPID)
	f.askToStop(t, 1)

	requireGone(t, shellPID)
	requireHomeRemovable(t, f.home)
}

// TestFixture_StopEndsAPipeCommandsChildren covers the pty-less lane: the
// command forks a child that keeps the process group alive, and the sweep must
// reach both. Without the command's own process group this failed — the child
// outlived the fixture and kept os/exec's stdout pipe open, so the reap never
// happened and the sweep waited out both graces (ALX-3532 review).
func TestFixture_StopEndsAPipeCommandsChildren(t *testing.T) {
	f := startFixtureBinary(t)
	shellPID, childPID := f.openPipeCommand(t)

	requireAlive(t, shellPID)
	requireAlive(t, childPID)
	f.askToStop(t, 1)

	requireGone(t, shellPID)
	requireGone(t, childPID)
	requireHomeRemovable(t, f.home)
}

// fixtureRun is one fixture process, the account home beside it, and the lines
// it has said so far.
type fixtureRun struct {
	cmd     *exec.Cmd
	home    string
	lines   *fixtureLines
	addr    string
	userKey string
	client  *gossh.Client
	exited  bool
}

// startFixtureBinary spawns the real fixture on a disposable account home and
// answers once it has said READY.
func startFixtureBinary(t *testing.T) *fixtureRun {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("the account home: %v", err)
	}

	// os.Args[0] is this test binary, and fixtureModeEnv makes TestMain call
	// run() — the function main() calls — with these flags. TMPDIR is its own
	// because run() mints the fixture's keys under os.TempDir().
	//nolint:gosec // this test's own binary, in fixture mode, by this test's decision
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fixtureModeEnv+"=1", "HOME="+home, "TMPDIR="+t.TempDir())
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("the fixture's stdout: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the fixture: %v", err)
	}
	f := &fixtureRun{cmd: cmd, home: home, lines: readFixtureLines(stdout)}
	t.Cleanup(f.stopIfRunning)

	f.addr = strings.TrimPrefix(f.lines.waitFor(t, "ADDR=", func(line string) bool {
		return strings.HasPrefix(line, "ADDR=")
	}), "ADDR=")
	f.userKey = strings.TrimPrefix(f.lines.waitFor(t, "USERKEY=", func(line string) bool {
		return strings.HasPrefix(line, "USERKEY=")
	}), "USERKEY=")
	f.lines.waitFor(t, "READY", func(line string) bool { return line == "READY" })
	return f
}

// connect answers a client authenticated with the key this spawn minted.
func (f *fixtureRun) connect(t *testing.T) *gossh.Client {
	t.Helper()
	if f.client != nil {
		return f.client
	}
	keyBytes, err := os.ReadFile(f.userKey)
	if err != nil {
		t.Fatalf("the fixture's user key: %v", err)
	}
	userSigner, err := gossh.ParsePrivateKey(keyBytes)
	if err != nil {
		t.Fatalf("parse the fixture's user key: %v", err)
	}
	client, err := gossh.Dial("tcp", f.addr, &gossh.ClientConfig{
		User:            "e2e",
		Auth:            []gossh.AuthMethod{gossh.PublicKeys(userSigner)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // the fixture minted this host key for this test
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial the fixture: %v", err)
	}
	f.client = client
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// openPTYShell starts an interactive bash on a pty — after typing each setup
// line — and answers the shell's OWN pid.
func (f *fixtureRun) openPTYShell(t *testing.T) int {
	t.Helper()
	sess, stdin, stdout := f.newSession(t)
	if err := sess.RequestPty("xterm", 24, 80, gossh.TerminalModes{}); err != nil {
		t.Fatalf("request a pty: %v", err)
	}
	if err := sess.Start("exec bash -i"); err != nil {
		t.Fatalf("start the shell: %v", err)
	}
	// `$$` is expanded by the shell under test, not by a helper process.
	writeLine(t, stdin, `echo NOCXSHELL=""$$`)
	return requirePID(t, stdout, "NOCXSHELL=")
}

// openPipeCommand starts a pty-less exec whose shell reports its own pid and
// the pid of the child it forked, and answers both once they are printed.
func (f *fixtureRun) openPipeCommand(t *testing.T) (shellPID, childPID int) {
	t.Helper()
	sess, _, stdout := f.newSession(t)
	command := `exec bash -c 'sleep 300 & echo NOCXPIPE=$!; echo NOCXSHELL=$$; wait'`
	if err := sess.Start(command); err != nil {
		t.Fatalf("start the pipe command: %v", err)
	}
	// One reader for both markers: the shell prints them in this order.
	pids := readPIDs(t, stdout, "NOCXPIPE=", "NOCXSHELL=")
	return pids[1], pids[0]
}

// openPipeShellIgnoringHangup starts a pty-less bash that ignores SIGHUP and
// answers its own pid once it is printed.
func (f *fixtureRun) openPipeShellIgnoringHangup(t *testing.T) int {
	t.Helper()
	sess, _, stdout := f.newSession(t)
	command := `exec bash -c 'trap "" HUP; echo NOCXSHELL=$$; while :; do sleep 1; done'`
	if err := sess.Start(command); err != nil {
		t.Fatalf("start the pipe shell: %v", err)
	}
	return requirePID(t, stdout, "NOCXSHELL=")
}

// newSession opens a session and its streams.
func (f *fixtureRun) newSession(t *testing.T) (*gossh.Session, io.WriteCloser, io.Reader) {
	t.Helper()
	sess, err := f.connect(t).NewSession()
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
	return sess, stdin, stdout
}

// requirePID answers the number that follows the marker, printed by the far
// program itself.
func requirePID(t *testing.T, stdout io.Reader, marker string) int {
	t.Helper()
	return readPIDs(t, stdout, marker)[0]
}

// readPIDs reads one stream until each marker has been followed by a number,
// and answers them in the order the markers were given. The PTY echoes a typed
// line as well as the answer, so a match that is not a number is skipped — the
// echo carries the literal `$$` and the answer carries the pid.
func readPIDs(t *testing.T, stdout io.Reader, markers ...string) []int {
	t.Helper()
	done := make(chan []int, 1)
	go func() {
		got := make([]int, len(markers))
		found := make([]bool, len(markers))
		missing := len(markers)
		scan := bufio.NewScanner(stdout)
		for missing > 0 && scan.Scan() {
			line := scan.Text()
			for i, marker := range markers {
				if found[i] {
					continue
				}
				if _, text, ok := strings.Cut(line, marker); ok {
					pid, convErr := strconv.Atoi(strings.TrimSpace(text))
					if convErr != nil {
						continue
					}
					got[i], found[i] = pid, true
					missing--
				}
			}
		}
		done <- got
	}()
	guard := time.NewTimer(30 * time.Second)
	defer guard.Stop()
	select {
	case got := <-done:
		for i, marker := range markers {
			if got[i] <= 0 {
				t.Fatalf("the far program printed no pid after %q", marker)
			}
		}
		return got
	case <-guard.C:
		t.Fatalf("the far program did not print %v", markers)
		return nil
	}
}

// writeLine types one line into the session.
func writeLine(t *testing.T, stdin io.WriteCloser, line string) {
	t.Helper()
	if _, err := io.WriteString(stdin, line+"\n"); err != nil {
		t.Fatalf("write %q: %v", line, err)
	}
}

// requireAlive states the premise each test rests on, at the moment it is
// consumed: the process the fixture is supposed to end is running BEFORE the
// stop, so a fixture that never started it fails here rather than passing.
func requireAlive(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("pid %d is not running before the stop: %v", pid, err)
	}
}

// requireGone states the result: the process is not running after the fixture's
// exit event.
//
// NOT `kill(pid, 0) != nil`, and the difference was measured in the e2e image.
// A descendant of a session is reparented when its shell dies, and a container
// whose PID 1 does not reap leaves it a ZOMBIE: it is dead — every descriptor
// closed, nothing left to write — but the pid still answers `kill(pid, 0)` for
// ever. Asserting its absence would fail a correct fixture; asserting nothing
// would miss the leak. `ps` states which of the two it is, portably (macOS has
// no /proc), and the wait is on that state rather than on a duration.
func requireGone(t *testing.T, pid int) {
	t.Helper()
	waittest.WaitFor(t, fmt.Sprintf("pid %d to be gone", pid), func() bool {
		return processGone(pid)
	})
}

// processGone reports whether the pid no longer names a running process.
func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return true
	}
	state := strings.TrimSpace(string(out))
	return state == "" || strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")
}

// requireHomeRemovable is the user's own act made true: the removal a spec does
// right after the stop, with nothing left to write into the directory.
func requireHomeRemovable(t *testing.T, home string) {
	t.Helper()
	if err := os.RemoveAll(home); err != nil {
		t.Fatalf("the account home could not be removed after the fixture stopped: %v", err)
	}
}

// askToStop sends SIGTERM, waits for the fixture's own exit, requires the
// orderly status, and requires it to report how many sessions it ended.
func (f *fixtureRun) askToStop(t *testing.T, wantEnded int) {
	t.Helper()
	if err := f.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("ask the fixture to stop: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- f.cmd.Wait() }()
	guard := time.NewTimer(60 * time.Second)
	defer guard.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the fixture did not exit cleanly after SIGTERM: %v", err)
		}
		f.exited = true
	case <-guard.C:
		t.Fatalf("the fixture is still running 60s after SIGTERM")
	}
	want := "SESSIONSENDED=" + strconv.Itoa(wantEnded)
	line := f.lines.waitFor(t, want, func(line string) bool {
		return strings.HasPrefix(line, "SESSIONSENDED=")
	})
	if line != want {
		t.Fatalf("the fixture reported %q, want %q", line, want)
	}
}

// stopIfRunning ends the fixture if a failing test left it running, so a leaked
// process cannot outlive the run.
func (f *fixtureRun) stopIfRunning() {
	if f.exited {
		return
	}
	_ = f.cmd.Process.Kill()
	_ = f.cmd.Wait()
	f.exited = true
}

// The three tests below hold the CONTRACT the flake of ALX-3589 broke: a child
// the fixture starts is in the registry before anything outside can see it, and
// a stop that has already begun starts no child at all. `startTrackedSession`
// is that one step, and `endSessions` its consumer.
//
// What went wrong without it: starting the child and recording it were two
// calls with a gap between them. A stop that arrived inside the gap swept a
// registry that did not yet hold a shell already running and already printing
// its pid to the client, and answered `SESSIONSENDED=0` — measured by widening
// the gap by 50 ms, which fails every run.

// nopListener is a listener a test closes without a socket.
type nopListener struct{}

func (nopListener) Close() error { return nil }

// resetStopForTheNextTest clears the process-wide stop a test just set, so the
// fixture's next test in this process starts sessions again.
func resetStopForTheNextTest(t *testing.T) {
	t.Helper()
	liveSessions.mu.Lock()
	liveSessions.stopping = false
	liveSessions.mu.Unlock()
}

// TestStartTrackedSession_StartsNothingOnceTheStopHasBegun is the half that
// makes a sweep's snapshot FINAL rather than merely early: a channel that
// arrives after the stop would start a shell the sweep can no longer see, so it
// must not start one.
func TestStartTrackedSession_StartsNothingOnceTheStopHasBegun(t *testing.T) {
	stopServing(nopListener{})
	t.Cleanup(func() { resetStopForTheNextTest(t) })

	//nolint:gosec // this test's own command, and it is never started
	cmd := exec.Command("sleep", "300")
	session, err := startTrackedSession(cmd, nil)
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if !errors.Is(err, errStopBegan) {
		t.Fatalf("a start after the stop answered %v, want errStopBegan", err)
	}
	if session != nil {
		t.Fatalf("a start after the stop answered a session for pid %d", session.pid)
	}
	if cmd.Process != nil {
		t.Fatalf("a start after the stop started a child anyway, pid %d", cmd.Process.Pid)
	}
}

// TestStartTrackedSession_RecordsTheChildBeforeItAnswers states the order the
// sweep rests on: when the start answers, the registry already holds the
// session whose child is running.
func TestStartTrackedSession_RecordsTheChildBeforeItAnswers(t *testing.T) {
	//nolint:gosec // this test's own command, killed below
	cmd := exec.Command("sleep", "300")
	session, err := startTrackedSession(cmd, nil)
	if err != nil {
		t.Fatalf("start a session: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		session.exited()
	})

	liveSessions.mu.Lock()
	recorded, ok := liveSessions.m[session.pid]
	liveSessions.mu.Unlock()
	if !ok || recorded != session {
		t.Fatalf("the registry does not hold pid %d the moment its start answered", session.pid)
	}
}

// TestEndSessions_EndsAndCountsAStartedSession is the sweep's own answer for a
// session it was given: the pid it reports and the count the caller compares
// against are the sessions it actually ended.
func TestEndSessions_EndsAndCountsAStartedSession(t *testing.T) {
	//nolint:gosec // this test's own command, ended by the sweep
	cmd := exec.Command("sleep", "300")
	session, err := startTrackedSession(cmd, nil)
	if err != nil {
		t.Fatalf("start a session: %v", err)
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		session.exited()
		close(reaped)
	}()
	ended := endSessions()
	t.Cleanup(func() { resetStopForTheNextTest(t) })

	if len(ended) != 1 || ended[0] != session.pid {
		t.Fatalf("the sweep ended %v, want exactly pid %d", ended, session.pid)
	}
	<-reaped
}
