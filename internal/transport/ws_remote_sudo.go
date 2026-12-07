package transport

import (
	"context"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/sudoask"
)

// RemoteSudoHost issues a ticket on the helper connection that owns the
// remote shell. That helper verifies the kernel foreground group.
type RemoteSudoHost interface {
	HasRemoteSudo(session.ID) bool
	OpenRemoteSudo(context.Context, session.ID, lifecycle.AttemptID, RemoteSudoCallbacks) (RemoteSudoTicket, error)
}

type RemoteSudoCallbacks struct {
	CheckStart func(context.Context) bool
	Ask        func(context.Context, string, int) ([]byte, error)
}

type RemoteSudoTicket struct {
	Path string
	// Host and Port are the SSH endpoint the ticket was opened on. They come
	// from the connection the helper is actually bound to, so a saved sudo
	// password can be matched to the live route instead of to a profile
	// spelling the session may no longer share.
	Host   string
	Port   int
	Done   <-chan struct{}
	Revoke func()
}

type remoteSudoGrants struct {
	mu      sync.Mutex
	stopped bool
	grants  map[lifecycle.AttemptID]*remoteSudoGrant
}

type remoteSudoGrant struct {
	owner      *unsentAttemptOwner
	projection *attemptProjection
	state      *connState
	session    session.ID
	lease      *runLease
	plan       sudoask.Plan
	done       chan struct{}

	// Mutable fields are held by remoteSudoGrants.mu.
	started bool
	number  int
	reason  sudoask.Reason
	pending *remoteSudoPrompt
	// saved is the stored sudo password this ticket MAY offer, decided once
	// when the ticket opened. Nil means the card only ever asks for manual
	// input. savedDelivered records that the stored secret was handed to sudo
	// on this ticket, which is what makes a repeat challenge evidence that
	// sudo refused it.
	saved          *savedSudoOffer
	savedDelivered bool
}

type remoteSudoPrompt struct {
	id       string
	answered chan struct{}
	password []byte
	reason   sudoask.Reason
	// saved is the offer the card carried, nil for a manual-only card. An
	// answer that confirms a stored password is accepted only when this is
	// set, so a renderer cannot name a row the backend never offered.
	saved *savedSudoOffer
}

var errRemoteSudoUnavailable = errors.New("the remote sudo attempt is unavailable")

func remoteSudoLaunchError() RPCError {
	return RPCError{Code: -32017, Message: "The remote sudo launch is unavailable"}
}

func (s *WSServer) SetRemoteSudoHost(host RemoteSudoHost) {
	s.remoteSudoHost = host
}

func (s *WSServer) supportsRemoteSudo(sess session.Session, command string) bool {
	if s.remoteSudoHost == nil || sess.Kind() != session.KindRemote || !assistant.IsRemoteSudoCommand(command) {
		return false
	}
	_, nested := sess.Parent()
	return !nested && s.runLeaseIntegrationAvailable(sess.ID()) && s.remoteSudoHost.HasRemoteSudo(sess.ID())
}

func (s *WSServer) prepareRemoteSudo(ctx context.Context, state *connState, command string, attempt lifecycle.AttemptID, projection *attemptProjection, lease *runLease) (string, error) {
	owner := projection.unsent
	g := &remoteSudoGrant{
		owner: owner, projection: projection, state: state, session: projection.session, lease: lease, done: make(chan struct{}),
		plan: sudoask.Plan{Attempt: string(attempt), Session: string(projection.session), Responder: connectionID(owner.conn), Command: command},
	}
	binding := s.lockUnsentBinding(owner, state, projection.session)
	if binding == nil {
		return "", errRemoteSudoUnavailable
	}
	grants := &s.remoteSudo
	grants.mu.Lock()
	if grants.stopped || !s.clientConnected(owner.conn) {
		grants.mu.Unlock()
		binding()
		return "", errRemoteSudoUnavailable
	}
	if grants.grants == nil {
		grants.grants = make(map[lifecycle.AttemptID]*remoteSudoGrant)
	}
	grants.grants[attempt] = g
	grants.mu.Unlock()
	binding()

	deadline := time.Now().Add(sudoLaunchWindow)
	ticket, err := s.remoteSudoHost.OpenRemoteSudo(ctx, projection.session, attempt, RemoteSudoCallbacks{
		CheckStart: func(ctx context.Context) bool { return s.checkRemoteSudoStart(ctx, attempt, g) },
		Ask: func(ctx context.Context, requestID string, number int) ([]byte, error) {
			return s.askRemoteSudo(ctx, attempt, g, requestID, number)
		},
	})
	if err != nil {
		grants.revoke(sudoask.ReasonDone, func(candidate *remoteSudoGrant) bool { return candidate == g })
		return "", err
	}
	go s.watchRemoteSudo(ctx, attempt, g, ticket, deadline)

	grants.mu.Lock()
	g.plan.Host = ticket.Host
	g.saved = s.savedSudoOfferFor(ticket)
	open := g.reason == ""
	grants.mu.Unlock()
	_, valid := sudoask.TicketFromArgv0(ticket.Path)
	if !open || !valid || !path.IsAbs(ticket.Path) || strings.ContainsAny(ticket.Path, "\x00\r\n") {
		grants.revoke(sudoask.ReasonDone, func(candidate *remoteSudoGrant) bool { return candidate == g })
		return "", errRemoteSudoUnavailable
	}
	return "env SUDO_ASKPASS=" + shellintegration.ShellQuote(ticket.Path) + " " + strings.TrimSpace(command), nil
}

func (s *WSServer) watchRemoteSudo(ctx context.Context, attempt lifecycle.AttemptID, g *remoteSudoGrant, ticket RemoteSudoTicket, deadline time.Time) {
	grants := &s.remoteSudo
	defer func() {
		ticket.Revoke()
		grants.mu.Lock()
		retire := !g.started && (g.reason == sudoask.ReasonExpired || g.reason == sudoask.ReasonDisconnected)
		grants.mu.Unlock()
		if retire {
			s.retireUnclaimedSudoAttempt(ctx, attempt, g.projection)
		}
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	expiry := timer.C
	for {
		select {
		case <-g.done:
			return
		case <-ticket.Done:
			grants.revoke(sudoask.ReasonDisconnected, func(candidate *remoteSudoGrant) bool { return candidate == g })
			return
		case <-expiry:
			expiry = nil
			grants.expire(attempt, g)
		}
	}
}

func (r *remoteSudoGrants) expire(attempt lifecycle.AttemptID, g *remoteSudoGrant) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g.reason == "" && !g.started {
		r.removeLocked(attempt, g, sudoask.ReasonExpired)
	}
}

func (s *WSServer) checkRemoteSudoStart(ctx context.Context, attempt lifecycle.AttemptID, g *remoteSudoGrant) bool {
	return awaitSudoLaunch(g.done, func() (bool, bool) {
		att, exists := s.lifecyclePub.Attempt(attempt)
		return ctx.Err() == nil && exists && att.State == lifecycle.AttemptOpen &&
			(g.lease == nil || g.lease.acceptsSudoLaunch(attempt)), att.Started
	}, func() bool {
		unlock := s.lockUnsentBinding(g.owner, g.state, g.session)
		if unlock == nil {
			return false
		}
		defer unlock()
		if s.attemptProjections[string(attempt)] != g.projection {
			return false
		}
		s.remoteSudo.mu.Lock()
		defer s.remoteSudo.mu.Unlock()
		if ctx.Err() != nil || g.reason != "" || g.plan.Host == "" || !s.clientConnected(g.owner.conn) {
			return false
		}
		g.started = true
		return true
	})
}

func (s *WSServer) askRemoteSudo(ctx context.Context, attempt lifecycle.AttemptID, g *remoteSudoGrant, hostRequestID string, number int) ([]byte, error) {
	if !sudoask.ValidRequestID(hostRequestID) || number > sudoask.MaxPromptsPerTicket || !s.checkRemoteSudoStart(ctx, attempt, g) {
		return nil, errRemoteSudoUnavailable
	}
	grants := &s.remoteSudo
	grants.mu.Lock()
	offer := s.remoteSudoOfferLocked(g, number)
	grants.mu.Unlock()
	// At most one replacement card is shown: a stored password the backend
	// could not release sends the person to manual entry, and a second such
	// round is a wiring fault rather than something a person can answer.
	for replacement := false; ; replacement = true {
		if replacement {
			offer = nil
		}
		answer, err := s.presentRemoteSudo(ctx, g, number, offer, !replacement)
		if err != nil {
			return nil, err
		}
		if answer.password != nil {
			return answer.password, nil
		}
		if answer.saved == nil {
			return nil, errRemoteSudoUnavailable
		}
		password, releaseErr := s.releaseSavedSudoPassword(ctx, *answer.saved)
		if releaseErr == nil {
			grants.mu.Lock()
			g.savedDelivered = true
			grants.mu.Unlock()
			return password, nil
		}
		if replacement {
			return nil, errRemoteSudoUnavailable
		}
		// The card comes back asking for manual input. The failure is named
		// for the log only: the person sees that they must type the password,
		// which is the honest degrade for a sealed vault or a vanished row.
		log.From(ctx).Warn("saved sudo password unavailable, asking manually", "attempt", attempt, "err", releaseErr)
	}
}

// remoteSudoOfferLocked decides what the current challenge may offer. Only a
// ticket's first challenge can carry a stored password; a later one is sudo
// refusing what it was given, and that revision is remembered so it is not
// offered again. Callers hold remoteSudoGrants.mu.
func (s *WSServer) remoteSudoOfferLocked(g *remoteSudoGrant, number int) *savedSudoOffer {
	if g.saved == nil {
		return nil
	}
	if number == 1 && !g.savedDelivered {
		return g.saved
	}
	if g.savedDelivered {
		s.sudoRefusals.refuse(g.saved.approval)
	}
	return nil
}

// remoteSudoAnswer is one settled card: a typed password, a confirmed stored
// offer, or neither (cancel, lost window, revoked ticket — all reported as an
// error by presentRemoteSudo).
type remoteSudoAnswer struct {
	password []byte
	saved    *savedSudoOffer
}

// presentRemoteSudo shows one card and waits for its answer. A replacement
// card answers the SAME sudo challenge, so it does not advance the prompt
// number.
func (s *WSServer) presentRemoteSudo(ctx context.Context, g *remoteSudoGrant, number int, offer *savedSudoOffer, advance bool) (remoteSudoAnswer, error) {
	id, err := sudoask.NewRequestID()
	if err != nil {
		return remoteSudoAnswer{}, err
	}
	prompt := &remoteSudoPrompt{id: id, answered: make(chan struct{}), saved: offer}
	presenter := sudoPasswordPresenter{server: s}
	grants := &s.remoteSudo
	grants.mu.Lock()
	if g.reason != "" || g.pending != nil || (advance && number != g.number+1) || (!advance && number != g.number) {
		grants.mu.Unlock()
		return remoteSudoAnswer{}, errRemoteSudoUnavailable
	}
	g.pending = prompt
	if advance {
		g.number = number
	}
	plan := g.plan
	present := presenter.Present
	if offer != nil {
		present = func(p sudoask.Prompt) error { return presenter.presentSaved(p, offer) }
	}
	if err := present(sudoask.Prompt{RequestID: id, Plan: plan}); err != nil {
		g.pending = nil
		grants.mu.Unlock()
		return remoteSudoAnswer{}, err
	}
	grants.mu.Unlock()

	reason := sudoask.ReasonAskpassGone
	defer func() {
		grants.mu.Lock()
		g.pending = nil
		clear(prompt.password)
		grants.mu.Unlock()
		presenter.Close(id, plan.Responder, reason)
	}()
	if g.lease != nil {
		g.lease.observeSudoPrompt(true)
		defer g.lease.observeSudoPrompt(false)
	}
	select {
	case <-ctx.Done():
	case <-g.done:
	case <-prompt.answered:
	}
	grants.mu.Lock()
	defer grants.mu.Unlock()
	switch {
	case g.reason != "":
		reason = g.reason
	case ctx.Err() == nil && prompt.reason != "":
		reason = prompt.reason
		if reason == sudoask.ReasonDelivered {
			if prompt.password == nil && prompt.saved != nil {
				return remoteSudoAnswer{saved: prompt.saved}, nil
			}
			password := prompt.password
			prompt.password = nil
			return remoteSudoAnswer{password: password}, nil
		}
	}
	return remoteSudoAnswer{}, errRemoteSudoUnavailable
}

func (s *WSServer) resolveRemoteSudo(conn *wsConn, answer sudoPasswordAnswer) (handled bool, err error) {
	grants := &s.remoteSudo
	grants.mu.Lock()
	var g *remoteSudoGrant
	for _, candidate := range grants.grants {
		if p := candidate.pending; p != nil && p.id == answer.requestID {
			g = candidate
			break
		}
	}
	grants.mu.Unlock()
	if g == nil {
		return false, nil
	}
	if g.owner.conn != conn {
		return true, errRemoteSudoUnavailable
	}
	unlock := s.lockUnsentBinding(g.owner, g.state, g.session)
	if unlock == nil {
		return true, errRemoteSudoUnavailable
	}
	defer unlock()
	if s.attemptProjections[g.plan.Attempt] != g.projection {
		return true, errRemoteSudoUnavailable
	}
	grants.mu.Lock()
	defer grants.mu.Unlock()
	prompt := g.pending
	if g.reason != "" || prompt == nil || prompt.id != answer.requestID || prompt.reason != "" || !s.clientConnected(conn) {
		return true, errRemoteSudoUnavailable
	}
	if answer.saved {
		// The stored password is released by the backend after this answer;
		// nothing crosses the wire and the card cannot name a row the
		// backend did not offer on THIS prompt.
		if prompt.saved == nil {
			return true, errRemoteSudoUnavailable
		}
		prompt.reason = sudoask.ReasonDelivered
		close(prompt.answered)
		return true, nil
	}
	if !answer.submit {
		if g.lease != nil {
			g.lease.mu.Lock()
			g.lease.remoteSudoCancelled = true
			g.lease.mu.Unlock()
		}
		grants.removeLocked(lifecycle.AttemptID(g.plan.Attempt), g, sudoask.ReasonCancelled)
		return true, nil
	}
	prompt.password = append([]byte(nil), answer.password...)
	prompt.reason = sudoask.ReasonDelivered
	close(prompt.answered)
	return true, nil
}

func (r *remoteSudoGrants) revoke(reason sudoask.Reason, matches func(*remoteSudoGrant) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, grant := range r.grants {
		if matches(grant) {
			r.removeLocked(id, grant, reason)
		}
	}
}

func (r *remoteSudoGrants) shutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for id, grant := range r.grants {
		r.removeLocked(id, grant, sudoask.ReasonShutdown)
	}
}

func (r *remoteSudoGrants) removeLocked(id lifecycle.AttemptID, grant *remoteSudoGrant, reason sudoask.Reason) {
	delete(r.grants, id)
	grant.reason = reason
	if grant.pending != nil {
		clear(grant.pending.password)
	}
	close(grant.done)
}
