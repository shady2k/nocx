package codex

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRefusalReplyNeverAcceptsNativeApprovals(t *testing.T) {
	tests := []struct {
		method  string
		want    string
		wantErr string
	}{
		{"item/commandExecution/requestApproval", `{"decision":"cancel"}`, ""},
		{"item/fileChange/requestApproval", `{"decision":"cancel"}`, ""},
		{"mcpServer/elicitation/request", `{"action":"decline"}`, ""},
		{"item/permissions/requestApproval", "", "outside nocx's authority"},
		{"item/tool/requestUserInput", "", "outside nocx's authority"},
		{"item/tool/call", "", "outside nocx's bridge"},
		{"account/chatgptAuthTokens/refresh", "", "outside nocx's authority"},
		{"applyPatchApproval", "", "legacy approval"},
		{"execCommandApproval", "", "legacy approval"},
		{"unexpected/request", "", "unexpected server request"},
	}
	for _, tt := range tests {
		reply, err := refusalReply(json.RawMessage(`"7"`), tt.method, json.RawMessage(`{}`))
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("%s: err = %v, want containing %q", tt.method, err, tt.wantErr)
			}
			if reply != nil {
				t.Fatalf("%s: reply = %s, want nil when refusing by ending the turn", tt.method, reply)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tt.method, err)
		}
		var frame struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  json.RawMessage `json:"result"`
		}
		if err = json.Unmarshal(reply, &frame); err != nil {
			t.Fatalf("%s: reply is not JSON: %v", tt.method, err)
		}
		if frame.JSONRPC != "2.0" || string(frame.ID) != `"7"` || string(frame.Result) != tt.want {
			t.Fatalf("%s: frame = %s, want result %s", tt.method, reply, tt.want)
		}
		for _, allowed := range []string{"accept", "approved", "persist"} {
			if strings.Contains(string(reply), allowed) {
				t.Fatalf("%s: refusal contains %q: %s", tt.method, allowed, reply)
			}
		}
	}
}
