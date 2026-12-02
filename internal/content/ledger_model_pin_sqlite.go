package content

import (
	"context"
	"database/sql"
	"errors"
)

// ConversationModel reads the conversation record independently of retained runs.
func (s *sqliteContent) ConversationModel(ctx context.Context, conversationID, harnessID string) (string, error) {
	var model string
	err := s.conn(ctx).QueryRowContext(ctx, `SELECT model FROM agent_conversations WHERE id = ? AND harness = ?`, conversationID, harnessID).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return model, err
}

// PinConversationModel records a model before its first answer is published.
// Later answers keep the conversation's first model.
func (s *sqliteContent) PinConversationModel(ctx context.Context, conversationID, harnessID, model string) error {
	if conversationID == "" || model == "" {
		return nil
	}
	return s.run(ctx, func(ctx context.Context) error {
		_, err := s.conn(ctx).ExecContext(ctx, `INSERT INTO agent_conversations(id,harness,model) VALUES(?,?,?) ON CONFLICT DO NOTHING`, conversationID, harnessID, model)
		return err
	})
}

// AgentChat is the pane's current conversation and its optional composer choice.
// A nil model uses the Answering role. An empty model uses the agent's default.
type AgentChat struct {
	Conversation string
	Model        *string
}

func (s *sqliteContent) AgentChat(ctx context.Context, anchor, harnessID string) (AgentChat, error) {
	chat := AgentChat{Conversation: anchor}
	err := s.conn(ctx).QueryRowContext(ctx, `SELECT conversation,model FROM agent_chats WHERE anchor = ? AND harness = ?`, anchor, harnessID).Scan(&chat.Conversation, &chat.Model)
	if errors.Is(err, sql.ErrNoRows) {
		return chat, nil
	}
	return chat, err
}

func (s *sqliteContent) SetAgentChat(ctx context.Context, anchor, harnessID string, chat AgentChat) error {
	return s.run(ctx, func(ctx context.Context) error {
		_, err := s.conn(ctx).ExecContext(ctx, `INSERT INTO agent_chats(anchor,harness,conversation,model) VALUES(?,?,?,?)
			ON CONFLICT(anchor,harness) DO UPDATE SET conversation=excluded.conversation,model=excluded.model`,
			anchor, harnessID, chat.Conversation, chat.Model)
		return err
	})
}
