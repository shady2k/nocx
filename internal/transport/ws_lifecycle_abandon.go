package transport

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
)

type lifecycleAbandonAttemptParams struct {
	AttemptID string `json:"attemptId"`
}

type lifecycleAbandonAttemptResult struct {
	Abandoned bool `json:"abandoned"`
}

func validateLifecycleAbandonAttemptRaw(raw json.RawMessage) string {
	var p lifecycleAbandonAttemptParams
	if msg := decodeParams(raw, &p); msg != "" {
		return msg
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 1 || fields["attemptId"] == nil {
		return "params must contain exactly attemptId"
	}
	suffix, ok := strings.CutPrefix(p.AttemptID, "att-")
	if !ok || !isLowerHex(suffix, 16) {
		return "attemptId must be a server attempt ID"
	}
	return ""
}

// unsentAttemptOwner survives broker withdrawal in the projection created
// by the accepted submit. Its authority ends when the binding is replaced.
type unsentAttemptOwner struct {
	conn                 *wsConn
	rx                   *sessionRx
	generation           uint64
	subscriberGeneration uint64
	session              session.Ref
	lane                 lifecycle.LaneID
}

func (s *WSServer) handleLifecycleAbandonAttempt(ctx context.Context, w *wsConn, r Responder, state *connState, req jsonrpcRequest) {
	if s.lifecyclePub == nil {
		_ = r.TryError(req.ID, RPCError{Code: -32601, Message: "lifecycle not available"})
		return
	}
	var p lifecycleAbandonAttemptParams
	if message := validateLifecycleAbandonAttemptRaw(req.Params); message != "" {
		_ = r.TryError(req.ID, RPCError{Code: -32602, Message: message})
		return
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		_ = r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params"})
		return
	}
	abandoned, err := s.abandonUnsentAttempt(ctx, w, state, p.AttemptID)
	if err != nil {
		_ = r.TryError(req.ID, RPCError{Code: -32603, Message: err.Error()})
		return
	}
	_ = r.TryResult(req.ID, mustMarshal(lifecycleAbandonAttemptResult{Abandoned: abandoned}))
}

func (s *WSServer) abandonUnsentAttempt(ctx context.Context, w *wsConn, state *connState, attempt string) (bool, error) {
	s.lifecycleMu.Lock()
	projection := s.attemptProjections[attempt]
	s.lifecycleMu.Unlock()
	if projection == nil || projection.unsent == nil || projection.unsent.conn != w {
		return false, nil
	}
	owner := projection.unsent
	sid := projection.session
	abandoned, err := s.lifecyclePub.AbandonUnsentAttempt(ctx, lifecycle.AttemptID(attempt), func() func() {
		unlock := s.lockUnsentBinding(owner, state, sid)
		if unlock != nil && s.attemptProjections[attempt] != projection {
			unlock()
			return nil
		}
		return unlock
	})
	if err != nil {
		return false, err
	}
	if abandoned {
		s.forgetUnsentAttempt(attempt, sid)
	}
	return abandoned, nil
}

func (s *WSServer) forgetUnsentAttempt(attempt string, sid session.ID) {
	s.lifecycleMu.Lock()
	delete(s.attemptProjections, attempt)
	delete(s.historySources, attempt)
	s.lifecycleMu.Unlock()
	s.blockStream.dropAttemptReservation(sid, attempt)
}

// lockUnsentBinding holds the exact active attachment through an admission
// or withdrawal. Both callers enter from the publisher's lane order.
func (s *WSServer) lockUnsentBinding(owner *unsentAttemptOwner, state *connState, sid session.ID) func() {
	rx := owner.rx
	if !rx.lockActive(owner.generation) {
		return nil
	}
	rx.mu.Lock()
	s.lifecycleMu.Lock()
	unlock := func() {
		s.lifecycleMu.Unlock()
		rx.mu.Unlock()
		rx.activityMu.RUnlock()
	}
	registered, err := s.registry.Get(sid)
	if err != nil || refOf(registered) != owner.session ||
		rx.subscriber != owner.conn || rx.subState != state || rx.subscriberGeneration != owner.subscriberGeneration ||
		s.lifecycleLanes[owner.lane] != sid {
		unlock()
		return nil
	}
	return unlock
}
