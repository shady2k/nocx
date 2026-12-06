package transport

import (
	"context"
	"errors"
	"os"
	"os/user"
	"runtime"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/sudoask"
)

type localSudoRun struct {
	command     string
	arguments   []string
	quietStderr bool
}

func (s *WSServer) SupportsLocalSudo(sessionID, command string) bool {
	if runtime.GOOS != "linux" || s.sudoPasswordBroker == nil || s.lifecyclePub == nil {
		return false
	}
	id := session.ID(sessionID)
	sess, err := s.registry.Get(id)
	if err != nil || sess.Kind() != session.KindLocal || !s.runLeaseIntegrationAvailable(id) {
		return false
	}
	if _, nested := sess.Parent(); nested {
		return false
	}
	argv, _ := assistant.LocalSudoArguments(command)
	return len(argv) != 0
}

func (s *WSServer) revokeSudo(id lifecycle.AttemptID, reason sudoask.Reason) {
	if id != "" && s.sudoPasswordBroker != nil {
		s.sudoPasswordBroker.Revoke(string(id), reason)
	}
}

func (s *WSServer) openSudoLaunch(ctx context.Context, conn *wsConn, state *connState, sess session.Session, attempt lifecycle.AttemptID, lease *runLease) (string, error) {
	if lease == nil || len(lease.sudo.arguments) == 0 {
		return "", nil
	}
	line, err := s.prepareSudoLaunch(conn, sess, attempt, lease)
	if err != nil {
		_, _ = s.abandonUnsentAttempt(ctx, conn, state, string(attempt))
	}
	return line, err
}

func (s *WSServer) prepareSudoLaunch(conn *wsConn, sess session.Session, attempt lifecycle.AttemptID, lease *runLease) (string, error) {
	group, ok := sess.(runLeaseSession)
	if !ok {
		return "", errors.New("the local session cannot identify its foreground job")
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "", errors.New("the local host name is unavailable")
	}
	account, err := user.Current()
	if err != nil || account.Username == "" {
		return "", errors.New("the local account name is unavailable")
	}
	ticket, err := s.sudoPasswordBroker.Open(sudoask.Plan{
		Attempt: string(attempt), Session: string(sess.ID()), Responder: connectionID(conn),
		Host: host, Account: account.Username, Command: lease.sudo.command,
		Arguments: lease.sudo.arguments, ObservePrompt: lease.observeSudoPrompt,
		AuthorizeLaunch: func(pid int, revoked <-chan struct{}) bool {
			return awaitSudoLaunch(revoked, func() (open, started bool) {
				att, exists := s.lifecyclePub.Attempt(attempt)
				return exists && att.State == lifecycle.AttemptOpen && lease.acceptsSudoLaunch(attempt), att.Started
			}, func() bool {
				foreground, foregroundErr := group.ForegroundJob()
				return foregroundErr == nil && proc.InGroup(pid, foreground)
			})
		},
	})
	if err != nil {
		return "", err
	}
	// A Stop or a disconnect can occur while the per-ticket socket is
	// being opened. Such a ticket is never given to the renderer.
	connected := s.clientConnected(conn)
	if !connected || !lease.acceptsSudoLaunch(attempt) {
		ticket.Close()
		return "", errors.New("the local sudo attempt was withdrawn")
	}
	lease.mu.Lock()
	lease.sudoTicket = ticket
	lease.mu.Unlock()
	line := shellintegration.ShellQuote(ticket.LaunchPath)
	if lease.sudo.quietStderr {
		line += " 2>/dev/null"
	}
	return line, nil
}

// The launch socket and the authenticated shell start take independent paths.
// Wait for the attempt's own start before checking the launcher's foreground group.
func awaitSudoLaunch(revoked <-chan struct{}, attemptState func() (open, started bool), ownsForeground func() bool) bool {
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(jobHandoverPoll)
	defer poll.Stop()
	for {
		open, started := attemptState()
		if !open {
			return false
		}
		if started {
			return ownsForeground()
		}
		select {
		case <-revoked:
			return false
		case <-deadline.C:
			return false
		case <-poll.C:
		}
	}
}

func (s *WSServer) clientConnected(conn *wsConn) bool {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	_, ok := s.conns[conn]
	return ok
}

func (l *runLease) acceptsSudoLaunch(attempt lifecycle.AttemptID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pinnedAttempt == attempt && !l.done && !l.cancelStarted && l.firedReason == "" && !l.stopClaimed
}

func (l *runLease) observeSudoPrompt(waiting bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if waiting {
		l.sudoWaiters++
		return
	}
	l.sudoWaiters--
	if l.sudoWaiters == 0 && l.cfg.Inactivity > 0 && l.inactTimer != nil && !l.done && !l.suspended && l.firedReason == "" {
		l.lastOutput = time.Now()
		l.inactTimer.Reset(l.cfg.Inactivity)
	}
}

func (l *runLease) sudoCancelled() bool {
	l.mu.Lock()
	ticket := l.sudoTicket
	l.mu.Unlock()
	return ticket != nil && ticket.Outcome().Reason == sudoask.ReasonCancelled
}
