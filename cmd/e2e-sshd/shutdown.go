// The fixture's own teardown: the shells and commands it started, and how they
// are ended when the fixture is asked to stop.
//
// WHY THIS EXISTS (nocx-y5jx1.1, ALX-3525). Every shell and exec this fixture
// serves is a child of this process in its own session (`ptySetctty`:
// Setsid, Setctty), so nothing ends it when this process dies — and a spec's
// teardown did exactly that: SIGKILL the fixture, then remove the account home.
// An interactive bash appends `$HISTFILE` as it EXITS (sessionfaults.go states
// the same hazard for a planted rc), and as the closed pty hangs it up it wrote
// `~/.bash_history` into a directory the removal was already walking, so
// `rmSync` answered ENOTEMPTY and a passing row reported a failing one
// (CI run 48604641713, `e2e/ssh-acceptance-order.spec.ts:294`; the same shape in
// `e2e/ssh-acceptance-faults.spec.ts:456`).
//
// The answer is not a retry around the removal: it is that the process which
// STARTED those shells is the one that ends them, and says when they are gone.
// `run()` installs this on SIGTERM/SIGINT, so a fixture asked to stop hangs up
// every session, waits for each shell to be reaped — its history write
// included — and only then lets the process exit. `stopSshd` in
// e2e/sshd-fixture.ts asks with SIGTERM for that reason, and removes the
// fixture's directories only after the exit event.
package main

import (
	"os"
	"sync"
	"syscall"
	"time"
)

const (
	// sessionHangupWait bounds the wait for a shell to leave on the hangup a
	// closing sshd gives it (SIGHUP to its process group). It is a guard
	// against a shell that ignores the hangup, not a pace: the ordinary exit
	// is observed on the process's own `done`.
	sessionHangupWait = 5 * time.Second
	// sessionKillWait bounds the wait after the hangup was refused. SIGKILL
	// cannot be refused, so this only covers a kernel that is slow to reap.
	sessionKillWait = 5 * time.Second
)

// liveSession is one shell or exec this fixture started, and the channel the
// goroutine that reaped it closes.
type liveSession struct {
	pid  int
	proc *os.Process
	done chan struct{}
}

var liveSessions = struct {
	mu sync.Mutex
	m  map[int]*liveSession
}{m: map[int]*liveSession{}}

// trackSession records a child this fixture just started, so a shutdown can end
// it. The caller hands the returned session to exited once its `cmd.Wait` has
// returned.
func trackSession(proc *os.Process) *liveSession {
	s := &liveSession{pid: proc.Pid, proc: proc, done: make(chan struct{})}
	liveSessions.mu.Lock()
	liveSessions.m[s.pid] = s
	liveSessions.mu.Unlock()
	return s
}

// exited records that the child has been reaped, and is called from the one
// goroutine that waited for it.
func (s *liveSession) exited() {
	liveSessions.mu.Lock()
	delete(liveSessions.m, s.pid)
	liveSessions.mu.Unlock()
	close(s.done)
}

// endSessions hangs up every session still live and answers the pids it ended,
// once their processes are gone. It is what a fixture asked to stop does before
// it exits: after this returns, nothing it started is still writing.
//
// The hangup is SIGHUP rather than SIGKILL because it is what a real sshd gives
// a session when it goes away, and because an ordinary shell answers it by
// exiting — which is the history write the caller's removal was racing, now
// finished instead of racing. A shell that ignores it is killed, and the second
// wait covers that.
func endSessions() []int {
	liveSessions.mu.Lock()
	pending := make([]*liveSession, 0, len(liveSessions.m))
	for _, s := range liveSessions.m {
		pending = append(pending, s)
	}
	liveSessions.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}

	signalSessions(pending, syscall.SIGHUP)
	remaining := waitSessions(pending, sessionHangupWait)
	if len(remaining) > 0 {
		signalSessions(remaining, syscall.SIGKILL)
		waitSessions(remaining, sessionKillWait)
	}

	ended := make([]int, 0, len(pending))
	for _, s := range pending {
		ended = append(ended, s.pid)
	}
	return ended
}

// signalSessions gives every session the same signal, addressed so that it
// reaches the shell and the jobs it started.
//
// A pty session's shell is a SESSION LEADER (ptySetctty sets Setsid), so its
// process group is its own and `kill(-pid)` is exactly its tree. A pipe session
// is not: it stays in this process's group, and signalling that group would
// signal the fixture itself — so the group is used only when the kernel says
// the child leads it, and the child alone otherwise.
func signalSessions(sessions []*liveSession, sig syscall.Signal) {
	for _, s := range sessions {
		if pgid, err := syscall.Getpgid(s.pid); err == nil && pgid == s.pid {
			_ = syscall.Kill(-s.pid, sig)
			continue
		}
		_ = s.proc.Signal(sig)
	}
}

// waitSessions answers the sessions still running when grace expires, in the
// order it was given. The wait is on each session's own `done`, never on a
// duration passing: the grace only ends a wait for a shell that did not leave.
func waitSessions(sessions []*liveSession, grace time.Duration) []*liveSession {
	expired := time.NewTimer(grace)
	defer expired.Stop()
	remaining := sessions
	for len(remaining) > 0 {
		select {
		case <-remaining[0].done:
			remaining = remaining[1:]
		case <-expired.C:
			return remaining
		}
	}
	return nil
}
