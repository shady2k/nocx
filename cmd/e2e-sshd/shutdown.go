// The fixture's own teardown: the shells and commands it started, and how they
// are ended when the fixture is asked to stop.
//
// WHY THIS EXISTS (nocx-y5jx1.1, ALX-3525). Every shell and exec this fixture
// serves is a child of this process in a session of its own (`ptySetctty`:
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
// `stopSshd` in e2e/sshd-fixture.ts asks with SIGTERM for that reason, and
// removes the fixture's directories only after the exit event.
//
// THREE THINGS A STOP HAS TO GET RIGHT, and each cost a review round
// (ALX-3532):
//
//  1. **The listener closes FIRST.** Ending the sessions while the listener is
//     still open lets the product — which is still connected in the rows that
//     use no fault proxy — open a fresh shell during the wait; that shell is not
//     in the snapshot taken before, and it would outlive everything. So a stop
//     shuts the door and only then sweeps (`stopping` below also refuses a
//     session that was already on its way in).
//  2. **The PTY master is closed.** A `Wait` on a shell whose foreground job
//     still holds the slave would otherwise block past both graces, and the job
//     would keep writing. Closing the master hangs up the session's foreground
//     group and unblocks the copy that the exit path waits on, which is what
//     `handleSession` already does for a single channel.
//  3. **A pipe session leads its own process group.** `exec` without a pty has
//     no Setsid, so a `kill(-pid)` would reach this fixture; with
//     `Setpgid: true` (main.go, startPipeCommand) it reaches exactly the
//     command's own tree, descendants included.
//
// A session is also reaped independently of its output copy: `exited()` closes
// the moment `cmd.Wait` returns, so a client that has stopped reading cannot
// hold the shutdown open.
package main

import (
	"errors"
	"os"
	"os/exec"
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
	registry *sessionRegistry
	pid      int
	// master is the PTY this session owns, or nil for a pty-less exec. The
	// shutdown closes it: a Wait must not depend on a foreground job letting
	// go of the slave.
	master *os.File
	proc   *os.Process
	// done is closed when `cmd.Wait` has returned — the process is reaped and
	// nothing it started under this pid is still on its way out.
	done chan struct{}
}

type sessionRegistry struct {
	mu       sync.Mutex
	m        map[int]*liveSession
	stopping bool
}

func newSessionRegistry() *sessionRegistry {
	return &sessionRegistry{m: make(map[int]*liveSession)}
}

var liveSessions = newSessionRegistry()

// errStopBegan is the answer to a session whose start reached the registry
// after the stop began.
var errStopBegan = errors.New("the fixture is stopping")

// start starts cmd and records it as one live session, as ONE
// step with respect to a stop, and answers that record. The caller hands it to
// exited once its `cmd.Wait` has returned.
//
// THE CHILD AND ITS RECORD ARE NEVER APART, and that is the defect this shape
// exists for (ALX-3589). Starting the child and recording it as two steps
// leaves an interval in which it runs, prints its own pid to the client, and is
// invisible to a sweep that takes its snapshot inside that interval: the client
// asked for a stop with a session it has SEEN, and the fixture answered
// `SESSIONSENDED=0` — the line `TestFixture_StopKillsAShellThatIgnoresTheHangup`
// went red with on ci-linux (run 48674884314). Measured: widening the interval
// by 50 ms between the old `cmd.Start()` and `trackSession` reproduces it every
// run, and that test's pid assertion passes both ways, so only the count
// reports the leak.
//
// The registry's lock is therefore held across the stop decision, the start and
// the record. A sweep cannot take its snapshot while a child is starting, so it
// waits and counts it; a start that finds the stop already begun starts
// NOTHING, which is what makes the snapshot final rather than merely early.
func (r *sessionRegistry) start(cmd *exec.Cmd, master *os.File) (*liveSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return nil, errStopBegan
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &liveSession{registry: r, pid: cmd.Process.Pid, master: master, proc: cmd.Process, done: make(chan struct{})}
	r.m[s.pid] = s
	return s, nil
}

// exited records that the child has been reaped, and is called from the one
// goroutine that waited for it.
func (s *liveSession) exited() {
	s.registry.remove(s.pid)
	close(s.done)
}

func (r *sessionRegistry) remove(pid int) {
	r.mu.Lock()
	delete(r.m, pid)
	r.mu.Unlock()
}

// stopServing marks the stop and closes the listener: no new connection starts
// after this returns, and no child starts after the mark.
func (r *sessionRegistry) stopServing(ln interface{ Close() error }) {
	r.mu.Lock()
	r.stopping = true
	r.mu.Unlock()
	_ = ln.Close()
}

// endSessions hangs up every session still live and answers the pids it ended,
// once their processes are gone. It runs after the listener has been closed, so
// the set it sweeps cannot grow behind it.
//
// The hangup is SIGHUP rather than SIGKILL because it is what a real sshd gives
// a session when it goes away, and because an ordinary shell answers it by
// exiting — which is the history write the caller's removal was racing, now
// finished instead of racing. A shell that ignores it is killed, and the second
// wait covers that.
func (r *sessionRegistry) endSessions() []int {
	r.mu.Lock()
	r.stopping = true
	pending := make([]*liveSession, 0, len(r.m))
	for _, s := range r.m {
		pending = append(pending, s)
	}
	r.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}

	for _, s := range pending {
		s.closeMaster()
	}
	signalSessions(pending, syscall.SIGHUP)
	remaining := waitSessions(pending, sessionHangupWait)
	if len(remaining) > 0 {
		for _, s := range remaining {
			s.closeMaster()
		}
		signalSessions(remaining, syscall.SIGKILL)
		waitSessions(remaining, sessionKillWait)
	}

	ended := make([]int, 0, len(pending))
	for _, s := range pending {
		ended = append(ended, s.pid)
	}
	return ended
}

// closeMaster hangs the session's terminal up, which is what unblocks a shell
// whose foreground job is still holding the slave.
func (s *liveSession) closeMaster() {
	if s.master != nil {
		_ = s.master.Close()
	}
}

// signalSessions gives every session the same signal, addressed so that it
// reaches the shell and the work it started.
//
// A pty session's shell is a SESSION LEADER (ptySetctty sets Setsid) and a pipe
// session gets its own group too (startPipeCommand sets Setpgid), so
// `kill(-pid)` is exactly its tree. The kernel is asked rather than assumed: a
// group that is not the child's would be this process's, and signalling that
// would signal the fixture itself.
func signalSessions(sessions []*liveSession, sig syscall.Signal) {
	for _, s := range sessions {
		if pgid, err := syscall.Getpgid(s.pid); err == nil && pgid == s.pid {
			_ = syscall.Kill(-s.pid, sig)
			continue
		}
		if s.proc != nil {
			_ = s.proc.Signal(sig)
		}
	}
}

// waitSessions answers the sessions still running when grace expires, in the
// order it was given. The wait is on each session's own `done`, never on a
// duration passing: the grace only ends a wait for a shell that did not leave.
//
// A session that finished while the head of the list was still running has its
// `done` closed and is not part of the answer — signalling a reaped pid would
// address a process that no longer exists, or worse, one that reused the number.
func waitSessions(sessions []*liveSession, grace time.Duration) []*liveSession {
	expired := time.NewTimer(grace)
	defer expired.Stop()
	remaining := sessions
	for len(remaining) > 0 {
		select {
		case <-remaining[0].done:
			remaining = remaining[1:]
		case <-expired.C:
			return stillRunning(remaining)
		}
	}
	return nil
}

// stillRunning filters out the sessions whose process has already been reaped.
func stillRunning(sessions []*liveSession) []*liveSession {
	out := make([]*liveSession, 0, len(sessions))
	for _, s := range sessions {
		select {
		case <-s.done:
		default:
			out = append(out, s)
		}
	}
	return out
}
