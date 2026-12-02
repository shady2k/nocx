package transport

import (
	"context"
	"fmt"

	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/content"
	agentharness "github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/session"
)

// chatAnchor keeps the pane's conversation across session replacement.
func chatAnchor(sid session.ID, paneID string) string {
	if paneID != "" {
		return paneID
	}
	return string(sid)
}

func (h agentHandlers) agentChat(ctx context.Context, anchor string) (content.AgentChat, error) {
	chat := content.AgentChat{Conversation: anchor}
	if anchor == "" || h.op == nil {
		return chat, nil
	}
	err := h.op.Run(ctx, func(ctx context.Context, svc capability.AgentService) error {
		var err error
		chat, err = svc.AgentChat(ctx, anchor, h.harnessID)
		return err
	})
	return chat, err
}

// answeringModel prefers the conversation pin, then the composer's choice,
// then the Answering role. Catalogue validation never substitutes a model.
func (h agentHandlers) answeringModel(ctx context.Context, chat content.AgentChat) (model string, pinned bool, err error) {
	if chat.Conversation != "" && h.op != nil {
		if err = h.op.Run(ctx, func(ctx context.Context, svc capability.AgentService) error {
			var readErr error
			model, readErr = svc.ConversationModel(ctx, chat.Conversation, h.harnessID)
			return readErr
		}); err != nil {
			return "", false, err
		}
	}
	pinned = model != ""
	if !pinned && chat.Model != nil {
		model = *chat.Model
	}
	var models []agentharness.Model
	if catalogue, ok := h.harness.(agentharness.Cataloguer); ok {
		var catalogErr error
		models, catalogErr = catalogue.Models(ctx)
		if catalogErr != nil {
			return model, pinned, fmt.Errorf("the answering agent's model catalogue could not be read: %w", catalogErr)
		}
	}
	if model != "" {
		if _, ok := h.harness.(agentharness.Cataloguer); ok {
			found := false
			for _, candidate := range models {
				if candidate.ID == model {
					found = true
					break
				}
			}
			if !found {
				return model, pinned, fmt.Errorf("%w: %s", profile.ErrRoleModelGone, model)
			}
		}
		return model, pinned, nil
	}
	if h.configOp == nil || chat.Model != nil {
		return "", false, nil
	}
	err = h.configOp.Run(ctx, func(_ context.Context, svc capability.ConfigService) error {
		var roleErr error
		model, roleErr = svc.ResolveRole(profile.RoleAnswering, h.harnessID, models)
		return roleErr
	})
	return model, pinned, err
}
