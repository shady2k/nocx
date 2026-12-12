package transport

import (
	"context"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/notify"
)

type boundEffectWait struct {
	owner uint64
	ctx   context.Context
	wait  *answerWait
}

// ApproveEffect presents a panel question to its own renderer through the
// agent approval surface. The operation does not create an agent run.
func (s *WSServer) ApproveEffect(ctx context.Context, q assistant.EffectQuestion) bool {
	if q.Principal != assistant.ServerPanelPrincipal || ctx.Err() != nil {
		return false
	}
	renderer := s.rendererByID(q.Binding.Owner)
	if renderer == nil {
		return false
	}
	wait := newAnswerWait(notify.RealClock{}, q.Tool, answerLimit)
	wait.binding = assistant.Approval{Attempt: 1, Tool: q.Tool, CallID: q.OperationID, ArgHash: q.ArgHash}
	pending := boundEffectWait{q.Binding.Owner, ctx, wait}
	if _, exists := s.boundEffectWaits.LoadOrStore(q.OperationID, pending); exists {
		return false
	}
	defer s.boundEffectWaits.Delete(q.OperationID)
	question := agentApprovalRequested{
		OperationID: q.OperationID, PanelHost: q.Binding.Host,
		Attempt: 1, Tool: q.Tool, CallID: q.OperationID, ArgHash: q.ArgHash,
		Arguments: string(q.Arguments), Reason: "policy", Effect: string(q.Effect),
	}
	retired := agentApprovalRetired{
		OperationID: q.OperationID, Attempt: 1, Tool: q.Tool,
		CallID: q.OperationID, ArgHash: q.ArgHash, Reason: "policy",
	}
	_, allowed := exchangeApproval(ctx, renderer, wait, question, retired, nil).(assistant.Approved)
	return allowed && ctx.Err() == nil
}

func (s *WSServer) rendererByID(owner uint64) *wsConn {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	for conn := range s.conns {
		if conn.id == owner {
			return conn
		}
	}
	return nil
}

func (s *WSServer) answerBoundEffect(owner uint64, p approveParams) bool {
	item, ok := s.boundEffectWaits.Load(p.OperationID)
	if !ok || p.RunID != "" || p.Scope != approveScopeOnce {
		return false
	}
	pending, ok := item.(boundEffectWait)
	if !ok || pending.owner != owner || !pending.wait.answersCall(assistant.Approval{
		Attempt: p.Attempt, Tool: p.Tool, CallID: p.CallID, ArgHash: p.ArgHash,
	}) {
		return false
	}
	wait := pending.wait
	wait.mu.Lock()
	defer wait.mu.Unlock()
	if wait.settled || pending.ctx.Err() != nil {
		return false
	}
	if p.Approved {
		wait.settleLocked(assistant.Approved{})
	} else {
		wait.settleLocked(assistant.Declined{})
	}
	return true
}
