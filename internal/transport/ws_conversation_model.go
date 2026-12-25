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

func (h agentHandlers) resolveAnsweringHarness(ctx context.Context) (string, agentharness.Harness, error) {
	selected := ""
	if h.configOp != nil {
		if err := h.configOp.Run(ctx, func(_ context.Context, svc capability.ConfigService) error {
			var loadErr error
			selected, loadErr = svc.AnsweringAgent()
			return loadErr
		}); err != nil {
			return "", nil, err
		}
	}
	if selected == "" {
		return h.harnessID, h.harness, nil
	}
	if target, ok := h.harnesses[selected]; ok {
		return selected, target, nil
	}
	if selected == h.harnessID && h.harness != nil {
		return h.harnessID, h.harness, nil
	}
	return selected, nil, fmt.Errorf("the selected answering agent %q is not available", selected)
}

func (h agentHandlers) agentChatFor(ctx context.Context, harnessID, anchor string) (content.AgentChat, error) {
	chat := content.AgentChat{Conversation: anchor}
	if anchor == "" || h.op == nil {
		return chat, nil
	}
	err := h.op.Run(ctx, func(ctx context.Context, svc capability.AgentService) error {
		var err error
		chat, err = svc.AgentChat(ctx, anchor, harnessID)
		return err
	})
	return chat, err
}

// answeringChoiceFor reads only persisted choices for harnessID. Catalogue and
// process checks belong to the asynchronous run, after the prepared response.
func (h agentHandlers) answeringChoiceFor(ctx context.Context, harnessID string, chat content.AgentChat) (model string, pinned bool, err error) {
	if chat.Conversation != "" && h.op != nil {
		if err = h.op.Run(ctx, func(ctx context.Context, svc capability.AgentService) error {
			var readErr error
			model, readErr = svc.ConversationModel(ctx, chat.Conversation, harnessID)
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
		model = profile.AssignedModel(profile.RoleAnswering, harnessID, assignments)
		return loadErr
	})
	return model, false, err
}

func checkAnsweringModelFor(ctx context.Context, target agentharness.Harness, model string) (agentharness.Readiness, error) {
	if checker, ok := target.(agentharness.ModelCheck); ok {
		ready, err := checker.CheckModel(ctx, model)
		if errors.Is(err, agentharness.ErrModelNotOffered) {
			err = fmt.Errorf("%w: %s", profile.ErrRoleModelGone, model)
		}
		return ready, err
	}
	if catalogue, ok := target.(agentharness.Cataloguer); ok {
		models, err := catalogue.Models(ctx)
		if err != nil {
			if ready := target.Readiness(ctx); ready.State != agentharness.Ready {
				return ready, nil
			}
			return agentharness.Readiness{}, fmt.Errorf("the answering agent's model catalogue could not be read: %w", err)
		}
		if model != "" && !slices.ContainsFunc(models, func(m agentharness.Model) bool { return m.ID == model }) {
			return agentharness.Readiness{}, fmt.Errorf("%w: %s", profile.ErrRoleModelGone, model)
		}
	}
	if checker, ok := target.(agentharness.ModelReadiness); ok {
		return checker.ReadinessForModel(ctx, model), nil
	}
	return target.Readiness(ctx), nil
}
