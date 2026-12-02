package transport

import (
	"context"
	"errors"
	"fmt"
	"slices"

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

// answeringChoice reads only persisted choices. Catalogue and process checks
// belong to the asynchronous run, after the prepared response.
func (h agentHandlers) answeringChoice(ctx context.Context, chat content.AgentChat) (model string, pinned bool, err error) {
	if chat.Conversation != "" && h.op != nil {
		if err = h.op.Run(ctx, func(ctx context.Context, svc capability.AgentService) error {
			var readErr error
			model, readErr = svc.ConversationModel(ctx, chat.Conversation, h.harnessID)
			return readErr
		}); err != nil {
			return "", false, err
		}
	}
	if model != "" {
		return model, true, nil
	}
	if chat.Model != nil {
		return *chat.Model, false, nil
	}
	if h.configOp == nil {
		return "", false, nil
	}
	err = h.configOp.Run(ctx, func(_ context.Context, svc capability.ConfigService) error {
		assignments, loadErr := svc.ListRoleAssignments()
		model = profile.AssignedModel(profile.RoleAnswering, h.harnessID, assignments)
		return loadErr
	})
	return model, false, err
}

func (h agentHandlers) checkAnsweringModel(ctx context.Context, model string) (agentharness.Readiness, error) {
	if checker, ok := h.harness.(agentharness.ModelCheck); ok {
		ready, err := checker.CheckModel(ctx, model)
		if errors.Is(err, agentharness.ErrModelNotOffered) {
			err = fmt.Errorf("%w: %s", profile.ErrRoleModelGone, model)
		}
		return ready, err
	}
	if catalogue, ok := h.harness.(agentharness.Cataloguer); ok {
		models, err := catalogue.Models(ctx)
		if err != nil {
			if ready := h.harness.Readiness(ctx); ready.State != agentharness.Ready {
				return ready, nil
			}
			return agentharness.Readiness{}, fmt.Errorf("the answering agent's model catalogue could not be read: %w", err)
		}
		if model != "" && !slices.ContainsFunc(models, func(m agentharness.Model) bool { return m.ID == model }) {
			return agentharness.Readiness{}, fmt.Errorf("%w: %s", profile.ErrRoleModelGone, model)
		}
	}
	if checker, ok := h.harness.(agentharness.ModelReadiness); ok {
		return checker.ReadinessForModel(ctx, model), nil
	}
	return h.harness.Readiness(ctx), nil
}
