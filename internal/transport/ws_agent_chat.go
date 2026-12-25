package transport

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/content"
	agentharness "github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/session"
)

type agentNewChatParams struct {
	SessionID string  `json:"sessionId"`
	Model     *string `json:"model"`
}

type agentNewChatResult struct {
	OK bool `json:"ok"`
}

func validateAgentNewChatRaw(raw json.RawMessage) string {
	var p agentNewChatParams
	if msg := decodeObject(raw, &p, "sessionId"); msg != "" {
		return msg
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return "sessionId must be a non-empty string"
	}
	return ""
}

func (h agentHandlers) handleNewChat(ctx context.Context, req jsonrpcRequest) {
	if h.op == nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32601, Message: "agent.newChat not available"})
		return
	}
	agentID, target, resolveErr := h.resolveAnsweringHarness(ctx)
	if resolveErr != nil {
		h.answerError(req, resolveErr)
		return
	}
	if target == nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32601, Message: "agent.newChat not available"})
		return
	}
	var p agentNewChatParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params"})
		return
	}
	sid := session.ID(p.SessionID)
	sess, ok := h.state.get(sid)
	if !ok {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params: unknown sessionId"})
		return
	}
	if p.Model != nil {
		if refresher, ok := target.(agentharness.ModelAuthInvalidator); ok {
			refresher.InvalidateModelAuth(*p.Model)
		}
		ready, err := checkAnsweringModelFor(ctx, target, *p.Model)
		if err != nil {
			h.answerError(req, err)
			return
		}
		if ready.State != agentharness.Ready {
			h.answerError(req, errors.New(ready.Message))
			return
		}
	}
	anchor := chatAnchor(sid, sess.PaneID())
	chat := content.AgentChat{Conversation: uuid.NewString(), Model: p.Model}
	if err := h.op.Run(ctx, func(ctx context.Context, svc capability.AgentService) error {
		return svc.SetAgentChat(ctx, anchor, agentID, chat)
	}); err != nil {
		h.answerError(req, err)
		return
	}
	_ = h.r.TryResult(req.ID, mustMarshal(agentNewChatResult{OK: true}))
}
