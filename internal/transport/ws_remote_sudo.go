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
	// Host is the name this shell was opened by — an alias, a profile name, an
	// IP literal — and is what the card shows. It is NOT an endpoint.
	Host string
	// EndpointHost and EndpointPort are the address the helper's lane actually
	// dialed, which is the only thing a saved sudo password may be matched
	// against: an alias can resolve somewhere else tomorrow. Empty (or a zero
	// port) means the lane's destination is unknown, and the card then offers
	// no stored row rather than guessing one.
	EndpointHost string
	EndpointPort int
	Done         <-chan struct{}
	Revoke       func()
}

type remoteSudoGrants struct {
	mu      sync.Mutex
	stopped bool
	grants  map[lifecycle.AttemptID]*remoteSudoGrant
}

type remoteSudoGrant struct {
	owner      *unsentAttemptOwner
	responder  *wsConn
	panelCtx   context.Context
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
	// endpointHost and endpointPort are the resolved destination of the
	// helper's lane: the only thing a stored sudo password may be matched
	// against. Empty means unknown, and the card asks for the password.
	endpointHost string
	endpointPort int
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
		owner: owner, responder: owner.conn, projection: projection, state: state, session: projection.session, lease: lease, done: make(chan struct{}),
		plan: sudoask.Plan{Attempt: string(attempt), Session: string(projection.session), Responder: connectionID(owner.conn), Command: command},
	}
	binding := s.lockUnsentBinding(owner, state, projection.session)
	if binding == nil {
		return "", errRemoteSudoUnavailable
	}
	grants := &s.remoteSudo
	registered := s.registerRemoteSudo(attempt, g)
	binding()
	if !registered {
		return "", errRemoteSudoUnavailable
	}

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
	g.endpointHost, g.endpointPort = ticket.EndpointHost, ticket.EndpointPort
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
	if !sudoask.ValidRequestID(hostRequestID) || number > sudoask.MaxPromptsPerTicket || !s.remoteSudoMayPrompt(ctx, attempt, g) {
		return nil, errRemoteSudoUnavailable
	}
	grants := &s.remoteSudo
	grants.mu.Lock()
	host, port := g.endpointHost, g.endpointPort
	grants.mu.Unlock()
	// Only the FIRST challenge of a ticket may offer a stored password. A
	// later one is the same command asking again, and there is no trustworthy
	// way to tell "the secret was wrong" from "the password passed and a
	// second factor is being asked" — so the person answers it, and no
	// inference is recorded (ADR-z4dej96g).
	var offer *savedSudoOffer
	if number == 1 {
		offer = s.savedSudoOfferFor(host, port)
	}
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
			if !s.remoteSudoLive(ctx, g) {
				clear(answer.password)
				return nil, errRemoteSudoUnavailable
			}
			return answer.password, nil
		}
		if answer.saved == nil {
			return nil, errRemoteSudoUnavailable
		}
		password, releaseErr := s.releaseSavedSudoPassword(ctx, host, port, *answer.saved)
		if releaseErr == nil {
			// The confirmation is one attempt, not a standing grant. A Stop or
			// a lost window between the answer and the read has already
			// revoked the ticket; delivering the bytes now would hand them to
			// a helper nobody authorizes any more.
			if !s.remoteSudoLive(ctx, g) {
				clear(password)
				return nil, errRemoteSudoUnavailable
			}
			return password, nil
		}
		if replacement {
			return nil, errRemoteSudoUnavailable
		}
		// The card comes back asking for manual input. The failure is named
		// for the log only: the person sees that they must type the password,
		// which is the honest degrade for a sealed vault, a vanished row or a
		// row that stopped being the endpoint's only one.
		log.From(ctx).Warn("saved sudo password unavailable, asking manually", "attempt", attempt, "err", releaseErr)
	}
}

// remoteSudoLive reports whether the ticket still authorizes a delivery: the
// grant is not revoked, the answer's context is alive, the window that holds
// the card is still connected, and the attempt this ticket belongs to is still
// open (and, with a lease, still the attempt the lease pinned).
func (s *WSServer) remoteSudoLive(ctx context.Context, g *remoteSudoGrant) bool {
	grants := &s.remoteSudo
	grants.mu.Lock()
	live := g.reason == "" && ctx.Err() == nil
	grants.mu.Unlock()
	if !live || !s.clientConnected(g.responder) {
		return false
	}
	if g.panelCtx != nil {
		return g.panelCtx.Err() == nil
	}
	if s.lifecyclePub == nil {
		return false
	}
	att, exists := s.lifecyclePub.Attempt(lifecycle.AttemptID(g.plan.Attempt))
	if !exists || att.State != lifecycle.AttemptOpen {
		return false
	}
	return g.lease == nil || g.lease.acceptsSudoLaunch(lifecycle.AttemptID(g.plan.Attempt))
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
	if ctx.Err() != nil || g.reason != "" || (g.panelCtx != nil && g.panelCtx.Err() != nil) || g.pending != nil || (advance && number != g.number+1) || (!advance && number != g.number) {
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
	if g.responder != conn {
		return true, errRemoteSudoUnavailable
	}
	if g.panelCtx == nil {
		unlock := s.lockUnsentBinding(g.owner, g.state, g.session)
		if unlock == nil {
			return true, errRemoteSudoUnavailable
		}
		defer unlock()
		if s.attemptProjections[g.plan.Attempt] != g.projection {
			return true, errRemoteSudoUnavailable
		}
	}
	grants.mu.Lock()
	defer grants.mu.Unlock()
	prompt := g.pending
	if g.reason != "" || (g.panelCtx != nil && g.panelCtx.Err() != nil) || prompt == nil || prompt.id != answer.requestID || prompt.reason != "" || !s.clientConnected(conn) {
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
