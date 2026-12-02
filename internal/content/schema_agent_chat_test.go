package content

import (
	"path/filepath"
	"testing"
)

func TestAgentChatUpgradeKeepsOldPinsAndStoresComposerChoice(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "content.db")
	rawExec(t, path, releasedSchema(t, 26),
		`INSERT INTO agent_conversations(id,harness,model) VALUES('pane','pi','provider/old')`,
		`PRAGMA user_version=26`)
	db := openStore(t, path)
	ledger := db.Ledger()
	chat, readErr := ledger.AgentChat(ctx, "pane", "pi")
	if readErr != nil || chat.Conversation != "pane" || chat.Model != nil {
		t.Fatalf("previous chat = %+v, %v", chat, readErr)
	}
	if pin, err := ledger.ConversationModel(ctx, chat.Conversation, "pi"); err != nil || pin != "provider/old" {
		t.Fatalf("previous pin = %q, %v", pin, err)
	}
	native := ""
	if err := ledger.SetAgentChat(ctx, "pane", "pi", AgentChat{Conversation: "new", Model: &native}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = openStore(t, path)
	chat, readErr = db.Ledger().AgentChat(ctx, "pane", "pi")
	if readErr != nil || chat.Conversation != "new" || chat.Model == nil || *chat.Model != "" {
		t.Fatalf("restored chat = %+v, %v", chat, readErr)
	}
}
