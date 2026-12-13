package transport

import (
	"context"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/notify"
)

type boundEffectWait struct {
	owner uint64
	ctx   context.Context
	wait  *answerWait
	rule  content.InvocationRule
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
	var standing agentApprovalStanding
	pending := boundEffectWait{owner: q.Binding.Owner, ctx: ctx, wait: wait}
	if q.Tool == "session.run" && s.panelPolicy != nil {
		rule, refusal := content.StandingRule(q.Invocation)
		standing.Code, standing.Reason = refusal.Code, refusal.Reason
		if !refusal.Refused() {
			rule.GrantedUnder = q.Effect
			pending.rule = rule
			standing = agentApprovalStanding{Available: true, Rule: rule.Label()}
		}
	}
	if _, exists := s.boundEffectWaits.LoadOrStore(q.OperationID, pending); exists {
		return false
	}
	defer s.boundEffectWaits.Delete(q.OperationID)
	question := agentApprovalRequested{
		OperationID: q.OperationID, PanelHost: q.Binding.Host,
		Attempt: 1, Tool: q.Tool, CallID: q.OperationID, ArgHash: q.ArgHash,
		Arguments: string(q.Arguments), Reason: "policy", Effect: string(q.Effect), Standing: standing,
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

func (s *WSServer) answerBoundEffect(owner uint64, p approveParams) (agentApproveResponse, bool) {
	item, ok := s.boundEffectWaits.Load(p.OperationID)
	if !ok || p.RunID != "" {
		return agentApproveResponse{}, false
	}
	pending, ok := item.(boundEffectWait)
	if !ok || pending.owner != owner || !pending.wait.answersCall(assistant.Approval{
		Attempt: p.Attempt, Tool: p.Tool, CallID: p.CallID, ArgHash: p.ArgHash,
	}) {
		return agentApproveResponse{}, false
	}
	wait := pending.wait
	wait.mu.Lock()
	defer wait.mu.Unlock()
	if wait.settled || pending.ctx.Err() != nil {
		return agentApproveResponse{}, false
	}
	result := agentApproveResponse{State: "settled"}
	switch p.Scope {
	case approveScopeOnce:
	case approveScopeAlways:
		if !p.Approved || pending.rule.Decision == "" {
			return agentApproveResponse{}, false
		}
		if _, err := s.panelPolicy.SetRule(pending.rule); err != nil {
			result.Warning = "The action was approved once. Server Panel could not save the exact command."
		}
	default:
		return agentApproveResponse{}, false
	}
	if p.Approved {
		wait.settleLocked(assistant.Approved{})
	} else {
		wait.settleLocked(assistant.Declined{})
	}
	return result, true
}
