package transport

import (
	"context"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/sudoask"
)

func (s *WSServer) registerRemoteSudo(attempt lifecycle.AttemptID, g *remoteSudoGrant) bool {
	r := &s.remoteSudo
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || r.grants[attempt] != nil || !s.clientConnected(g.responder) {
		return false
	}
	if r.grants == nil {
		r.grants = make(map[lifecycle.AttemptID]*remoteSudoGrant)
	}
	r.grants[attempt] = g
	return true
}

// OpenPanelSudo lends the existing sudo dialog a grant for one already
// authorized panel operation. Its caller owns the immutable helper generation
// and invocation binding. The frame context owns cancellation independently
// of whether sudo ever asks for a password.
func (s *WSServer) OpenPanelSudo(ctx context.Context, binding assistant.EffectBinding, attemptID, command string) (RemoteSudoCallbacks, func(), error) {
	conn := s.rendererByID(binding.Owner)
	if ctx.Err() != nil || conn == nil || binding.Session == "" || binding.Connection == "" ||
		binding.Module == "" || binding.Host == "" || attemptID == "" || command == "" {
		return RemoteSudoCallbacks{}, nil, errRemoteSudoUnavailable
	}
	attempt := lifecycle.AttemptID(attemptID)
	g := &remoteSudoGrant{
		responder: conn, panelCtx: ctx, session: session.ID(binding.Session), done: make(chan struct{}),
		plan: sudoask.Plan{Attempt: attemptID, Session: binding.Session, Responder: connectionID(conn), Host: binding.Host, Command: command},
	}
	if !s.registerRemoteSudo(attempt, g) {
		return RemoteSudoCallbacks{}, nil, errRemoteSudoUnavailable
	}
	revoke := func() {
		r := &s.remoteSudo
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.grants[attempt] == g {
			r.removeLocked(attempt, g, sudoask.ReasonDone)
		}
	}
	stop := context.AfterFunc(ctx, revoke)
	return RemoteSudoCallbacks{
		CheckStart: func(ctx context.Context) bool {
			r := &s.remoteSudo
			r.mu.Lock()
			defer r.mu.Unlock()
			if ctx.Err() != nil || g.panelCtx.Err() != nil || g.reason != "" || g.started || !s.clientConnected(g.responder) {
				return false
			}
			g.started = true
			return true
		},
		Ask: func(ctx context.Context, requestID string, number int) ([]byte, error) {
			return s.askRemoteSudo(ctx, attempt, g, requestID, number)
		},
	}, func() { stop(); revoke() }, nil
}

func (s *WSServer) remoteSudoMayPrompt(ctx context.Context, attempt lifecycle.AttemptID, g *remoteSudoGrant) bool {
	if g.panelCtx == nil {
		return s.checkRemoteSudoStart(ctx, attempt, g)
	}
	s.remoteSudo.mu.Lock()
	started := g.started
	s.remoteSudo.mu.Unlock()
	return started && s.remoteSudoLive(ctx, g)
}
