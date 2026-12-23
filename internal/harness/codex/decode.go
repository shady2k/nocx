package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/shady2k/nocx/internal/harness"
)

type codexEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func rawIDString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.TrimSpace(string(raw))
}

func parseRPCError(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var message string
	if json.Unmarshal(raw, &message) == nil && message != "" {
		return message
	}
	var object struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if object.Message != "" {
			return object.Message
		}
		if object.Code != 0 {
			return fmt.Sprintf("codex RPC error %d", object.Code)
		}
	}
	return string(raw)
}

func refusalReply(id json.RawMessage, method string, params json.RawMessage) ([]byte, error) {
	var result any
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		result = map[string]any{"decision": "cancel"}
	case "mcpServer/elicitation/request":
		result = map[string]any{"action": "decline"}
	case "item/permissions/requestApproval":
		return nil, errors.New("codex requested permissions outside nocx's authority")
	case "item/tool/requestUserInput":
		return nil, errors.New("codex requested user input outside nocx's authority")
	case "item/tool/call":
		return nil, errors.New("codex requested a dynamic tool call outside nocx's bridge")
	case "account/chatgptAuthTokens/refresh":
		return nil, errors.New("codex requested refreshed credentials outside nocx's authority")
	case "execCommandApproval", "applyPatchApproval":
		return nil, fmt.Errorf("codex requested legacy approval %q outside nocx's authority", method)
	default:
		return nil, fmt.Errorf("codex sent unexpected server request %q", method)
	}
	_ = params
	reply, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
	if err != nil {
		return nil, err
	}
	return append(reply, '\n'), nil
}

func (c *codec) Decode(line []byte) (harness.Decoded, error) {
	decoded := harness.Decoded{Outcome: &c.outcome}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return decoded, nil
	}
	var envelope codexEnvelope
	if err := json.Unmarshal(line, &envelope); err != nil {
		return decoded, fmt.Errorf("codex frame is not JSON: %w", err)
	}
	if envelope.Method != "" {
		if len(envelope.ID) > 0 && string(envelope.ID) != "null" {
			reply, err := refusalReply(envelope.ID, envelope.Method, envelope.Params)
			if err != nil {
				return decoded, err
			}
			decoded.Replies = [][]byte{reply}
			decoded.Outcome = &c.outcome
			return decoded, nil
		}
		if c.terminal && envelope.Method != "mcpServer/startupStatus/updated" {
			return decoded, nil
		}
		events, err := c.decodeNotification(envelope.Method, envelope.Params)
		if err != nil {
			return decoded, err
		}
		decoded.Events = events
		decoded.Outcome = &c.outcome
		return decoded, nil
	}
	if message := parseRPCError(envelope.Error); message != "" {
		if c.awaitingThread && c.resuming {
			message = "codex conversation session was lost: " + message
			c.awaitingThread = false
			c.resuming = false
		}
		decoded.Response = &harness.Response{ID: rawIDString(envelope.ID), Error: message}
		return decoded, nil
	}
	var payload any
	if len(envelope.Result) > 0 && string(envelope.Result) != "null" {
		if err := json.Unmarshal(envelope.Result, &payload); err != nil {
			return decoded, fmt.Errorf("codex result is not JSON: %w", err)
		}
	}
	decoded.Response = &harness.Response{ID: rawIDString(envelope.ID), Payload: payload}
	decoded.Outcome = &c.outcome
	return decoded, nil
}

func (c *codec) finishOpenTools() []harness.Event {
	if len(c.openTools) == 0 {
		return nil
	}
	ids := make([]string, 0, len(c.openTools))
	for id := range c.openTools {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	events := make([]harness.Event, 0, len(ids))
	for _, id := range ids {
		events = append(events, harness.Event{
			Kind: harness.EventToolFinished,
			Tool: &harness.ToolCall{Name: c.openTools[id], ID: id},
		})
	}
	c.openTools = make(map[string]string)
	return events
}

func (c *codec) turnMatches(turnID string) bool {
	if turnID == "" {
		return true
	}
	if c.currentTurnID == "" {
		c.currentTurnID = turnID
		return true
	}
	return c.currentTurnID == turnID
}

func (c *codec) decodeNotification(method string, raw json.RawMessage) ([]harness.Event, error) {
	if method == "mcpServer/startupStatus/updated" && !c.terminal {
		var params struct {
			Server string `json:"server"`
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		if json.Unmarshal(raw, &params) == nil && params.Server == "nocx" && params.Status == "failed" {
			message := "codex could not start the nocx tool bridge"
			if params.Error != "" {
				message += ": " + params.Error
			}
			c.mcpStartupError = message
			if c.promptSent {
				events := c.finishOpenTools()
				c.terminal = true
				events = append(events, harness.Event{
					Kind:    harness.EventFailure,
					Outcome: &c.outcome,
					Failure: &harness.Failure{Reason: message},
				})
				return events, nil
			}
		}
		return nil, nil
	}
	if !c.promptSent || c.terminal {
		return nil, nil
	}
	switch method {
	case "turn/started":
		var params struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(raw, &params) == nil && params.Turn.ID != "" && c.currentTurnID == "" {
			c.currentTurnID = params.Turn.ID
		}
		return nil, nil
	case "turn/completed":
		var params struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, fmt.Errorf("codex turn/completed has an unexpected shape: %w", err)
		}
		if params.ThreadID != "" && params.ThreadID != c.threadID {
			return nil, fmt.Errorf("codex reported a turn on thread %q, want %q", params.ThreadID, c.threadID)
		}
		if params.Turn.ID != "" && c.currentTurnID != "" && params.Turn.ID != c.currentTurnID {
			return nil, nil
		}
		events := c.finishOpenTools()
		c.terminal = true
		switch params.Turn.Status {
		case "completed":
			events = append(events, harness.Event{Kind: harness.EventEnd, Outcome: &c.outcome})
		case "interrupted":
			events = append(events, harness.Event{
				Kind:    harness.EventFailure,
				Outcome: &c.outcome,
				Failure: &harness.Failure{Reason: "codex turn was interrupted"},
			})
		case "failed":
			reason := c.lastError
			if params.Turn.Error != nil && params.Turn.Error.Message != "" {
				reason = params.Turn.Error.Message
			}
			if reason == "" {
				reason = "codex turn failed"
			}
			events = append(events, harness.Event{
				Kind:    harness.EventFailure,
				Outcome: &c.outcome,
				Failure: &harness.Failure{Reason: reason},
			})
		default:
			events = append(events, harness.Event{
				Kind:    harness.EventFailure,
				Outcome: &c.outcome,
				Failure: &harness.Failure{Reason: fmt.Sprintf("codex turn ended with status %q", params.Turn.Status)},
			})
		}
		return events, nil
	case "error":
		var params struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			WillRetry bool   `json:"willRetry"`
			TurnID    string `json:"turnId"`
		}
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, fmt.Errorf("codex error notification has an unexpected shape: %w", err)
		}
		if params.WillRetry {
			return nil, nil
		}
		if !c.turnMatches(params.TurnID) {
			return nil, nil
		}
		reason := params.Error.Message
		if reason == "" {
			reason = "codex reported an error"
		}
		c.lastError = reason
		events := c.finishOpenTools()
		c.terminal = true
		events = append(events, harness.Event{
			Kind:    harness.EventFailure,
			Outcome: &c.outcome,
			Failure: &harness.Failure{Reason: reason},
		})
		return events, nil
	case "thread/tokenUsage/updated":
		var params struct {
			TurnID     string `json:"turnId"`
			TokenUsage struct {
				Last *tokenUsage `json:"last"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(raw, &params) != nil || !c.turnMatches(params.TurnID) || params.TokenUsage.Last == nil {
			return nil, nil
		}
		last := params.TokenUsage.Last
		if c.outcome.Usage == nil {
			c.outcome.Usage = &harness.Usage{}
		}
		c.outcome.Usage.InputTokens += last.InputTokens
		c.outcome.Usage.OutputTokens += last.OutputTokens
		c.outcome.Usage.CacheReadTokens += last.CachedInputTokens
		c.outcome.Usage.CacheWriteTokens += last.CacheWriteInputTokens
		return nil, nil
	case "item/agentMessage/delta":
		var params struct {
			Delta  string `json:"delta"`
			ItemID string `json:"itemId"`
			TurnID string `json:"turnId"`
		}
		if json.Unmarshal(raw, &params) != nil || !c.turnMatches(params.TurnID) || params.Delta == "" {
			return nil, nil
		}
		if params.ItemID != "" {
			c.deltaSeen[params.ItemID] = true
		}
		return []harness.Event{{Kind: harness.EventAnswerDelta, Text: params.Delta}}, nil
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		var params struct {
			Delta  string `json:"delta"`
			TurnID string `json:"turnId"`
		}
		if json.Unmarshal(raw, &params) != nil || !c.turnMatches(params.TurnID) || params.Delta == "" {
			return nil, nil
		}
		return []harness.Event{{Kind: harness.EventReasoningDelta, Text: params.Delta}}, nil
	case "item/started":
		var params struct {
			TurnID string   `json:"turnId"`
			Item   itemBody `json:"item"`
		}
		if json.Unmarshal(raw, &params) != nil || !c.turnMatches(params.TurnID) {
			return nil, nil
		}
		switch params.Item.Type {
		case "mcpToolCall":
			if params.Item.ID == "" {
				return nil, nil
			}
			name := mcpToolName(params.Item.Server, params.Item.Tool)
			c.openTools[params.Item.ID] = name
			return []harness.Event{{
				Kind: harness.EventToolStarted,
				Tool: &harness.ToolCall{Name: name, ID: params.Item.ID},
			}}, nil
		case "agentMessage":
			if params.Item.ID != "" {
				c.deltaSeen[params.Item.ID] = false
			}
		}
		return nil, nil
	case "item/completed":
		var params struct {
			TurnID string   `json:"turnId"`
			Item   itemBody `json:"item"`
		}
		if json.Unmarshal(raw, &params) != nil || !c.turnMatches(params.TurnID) {
			return nil, nil
		}
		switch params.Item.Type {
		case "mcpToolCall":
			name, ok := c.openTools[params.Item.ID]
			if !ok {
				return nil, nil
			}
			delete(c.openTools, params.Item.ID)
			return []harness.Event{{
				Kind: harness.EventToolFinished,
				Tool: &harness.ToolCall{Name: name, ID: params.Item.ID},
			}}, nil
		case "agentMessage":
			seen := c.deltaSeen[params.Item.ID]
			delete(c.deltaSeen, params.Item.ID)
			if !seen && params.Item.Text != "" {
				return []harness.Event{{Kind: harness.EventAnswerDelta, Text: params.Item.Text}}, nil
			}
		}
		return nil, nil
	}
	return nil, nil
}

type tokenUsage struct {
	InputTokens           int `json:"inputTokens"`
	CachedInputTokens     int `json:"cachedInputTokens"`
	CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
	OutputTokens          int `json:"outputTokens"`
	ReasoningOutputTokens int `json:"reasoningOutputTokens"`
}

type itemBody struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Server string `json:"server"`
	Tool   string `json:"tool"`
	Text   string `json:"text"`
}

func mcpToolName(server, tool string) string {
	server = strings.TrimSpace(server)
	tool = strings.TrimSpace(tool)
	if server == "" {
		return "mcp__" + tool
	}
	return "mcp__" + server + "__" + tool
}
