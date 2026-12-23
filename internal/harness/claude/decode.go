package claude

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/shady2k/nocx/internal/harness"
)

type streamDecoder struct {
	outcome      *harness.Outcome
	hasTools     bool
	promptID     *string
	promptAcked  bool
	pinnedModel  string
	model        string
	configDir    string
	sessionID    string
	markerPath   string
	tracker      *nativeResumeTracker
	checkpoint   func() error
	terminal     bool
	sawAnswer    bool
	sawReasoning bool
	toolNames    map[string]string
	toolStarted  map[string]bool
	toolFinished map[string]bool
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

type claudeMessage struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Role    string         `json:"role"`
	Model   string         `json:"model"`
	Content []contentBlock `json:"content"`
	Usage   *claudeUsage   `json:"usage"`
}

type claudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

type claudeModelUsage struct {
	InputTokens              int `json:"inputTokens"`
	OutputTokens             int `json:"outputTokens"`
	CacheReadInputTokens     int `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int `json:"cacheCreationInputTokens"`
}

func (d *streamDecoder) initMaps() {
	if d.toolNames == nil {
		d.toolNames = make(map[string]string)
		d.toolStarted = make(map[string]bool)
		d.toolFinished = make(map[string]bool)
	}
}

func (d *streamDecoder) failure(reason string) harness.Decoded {
	d.terminal = true
	return harness.Decoded{
		Events:  []harness.Event{{Kind: harness.EventFailure, Failure: &harness.Failure{Reason: reason}}},
		Outcome: d.outcome,
	}
}

func (d *streamDecoder) decodeLine(line []byte) (harness.Decoded, error) {
	if d.terminal {
		return harness.Decoded{Outcome: d.outcome}, nil
	}
	var record struct {
		Type       string          `json:"type"`
		Subtype    string          `json:"subtype"`
		RequestID  string          `json:"request_id"`
		Event      json.RawMessage `json:"event"`
		Message    json.RawMessage `json:"message"`
		Content    json.RawMessage `json:"content"`
		Result     string          `json:"result"`
		IsError    bool            `json:"is_error"`
		Terminal   string          `json:"terminal_reason"`
		Errors     []string        `json:"errors"`
		StartFail  string          `json:"startup_failure_reason"`
		Model      string          `json:"model"`
		Tools      []string        `json:"tools"`
		MCPServers []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Source string `json:"source"`
		} `json:"mcp_servers"`
		Usage       *claudeUsage                `json:"usage"`
		ModelUsage  map[string]claudeModelUsage `json:"modelUsage"`
		CommandID   string                      `json:"command_uuid"`
		State       string                      `json:"state"`
		Attempt     int                         `json:"attempt"`
		Error       string                      `json:"error"`
		ErrorStatus *int                        `json:"error_status"`
		Request     struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return harness.Decoded{}, err
	}
	outcome := func() *harness.Outcome {
		snapshot := *d.outcome
		return &snapshot
	}
	switch record.Type {
	case "command_lifecycle":
		if d.promptID == nil || *d.promptID == "" || d.promptAcked {
			return harness.Decoded{Outcome: outcome()}, nil
		}
		if record.CommandID != *d.promptID {
			return harness.Decoded{Outcome: outcome()}, nil
		}
		d.promptAcked = true
		response := &harness.Response{ID: *d.promptID, Payload: map[string]any{"state": record.State}}
		if record.State == "cancelled" {
			response.Error = "claude cancelled the prompt"
		}
		return harness.Decoded{Response: response, Outcome: outcome()}, nil
	case "control_request":
		if record.Request.Subtype == "can_use_tool" {
			return d.failure("Claude Code requested permission outside nocx's tool boundary"), nil
		}
		return harness.Decoded{Outcome: outcome()}, nil
	case "system":
		switch record.Subtype {
		case "init":
			if err := d.checkInit(record.Model, record.Tools, record.MCPServers); err != nil {
				return d.failure(err.Error()), nil
			}
		case "api_retry":
			status := 0
			if record.ErrorStatus != nil {
				status = *record.ErrorStatus
			}
			if record.Error == "authentication_failed" || status == 401 {
				return d.failure("Claude Code authentication failed (HTTP 401); sign in with claude auth login"), nil
			}
		}
		return harness.Decoded{Outcome: outcome()}, nil
	case "stream_event":
		return d.decodeStreamEvent(record.Event, outcome)
	case "assistant":
		return d.decodeAssistant(record.Message, outcome)
	case "user":
		return d.decodeUser(record.Message, record.Content, outcome)
	case "result":
		return d.decodeResult(record.Result, record.IsError, record.Subtype, record.Terminal, record.Errors, record.StartFail, record.Usage, record.ModelUsage, outcome)
	}
	return harness.Decoded{Outcome: outcome()}, nil
}

func (d *streamDecoder) checkInit(model string, tools []string, servers []struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Source string `json:"source"`
},
) error {
	for _, server := range servers {
		if server.Name != serverName {
			return fmt.Errorf("Claude Code exposed foreign MCP server %q", server.Name)
		}
		if server.Status != "connected" {
			return fmt.Errorf("Claude Code MCP server %q did not connect (status %q)", server.Name, server.Status)
		}
	}
	allowed := 0
	for _, name := range tools {
		if !strings.HasPrefix(name, "mcp__"+serverName+"__") {
			return fmt.Errorf("Claude Code exposed a tool outside nocx's boundary: %q", name)
		}
		allowed++
	}
	if d.hasTools && allowed == 0 {
		return fmt.Errorf("Claude Code started without its nocx MCP tools")
	}
	if model != "" {
		if d.pinnedModel != "" && model != d.pinnedModel {
			return fmt.Errorf("Claude Code changed the pinned model: wanted %q, selected %q", d.pinnedModel, model)
		}
		if d.model == "" {
			d.model = model
		}
		if d.outcome.Model == "" {
			d.outcome.Model = model
		}
	}
	return nil
}

func (d *streamDecoder) decodeStreamEvent(raw json.RawMessage, outcome func() *harness.Outcome) (harness.Decoded, error) {
	var event struct {
		Type  string `json:"type"`
		Delta struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return harness.Decoded{}, err
	}
	if event.Type != "content_block_delta" {
		return harness.Decoded{Outcome: outcome()}, nil
	}
	switch event.Delta.Type {
	case "text_delta":
		if event.Delta.Text == "" {
			return harness.Decoded{Outcome: outcome()}, nil
		}
		d.sawAnswer = true
		return harness.Decoded{Events: []harness.Event{{Kind: harness.EventAnswerDelta, Text: event.Delta.Text}}, Outcome: outcome()}, nil
	case "thinking_delta":
		text := event.Delta.Thinking
		if text == "" {
			text = event.Delta.Text
		}
		if text == "" {
			return harness.Decoded{Outcome: outcome()}, nil
		}
		d.sawReasoning = true
		return harness.Decoded{Events: []harness.Event{{Kind: harness.EventReasoningDelta, Text: text}}, Outcome: outcome()}, nil
	}
	return harness.Decoded{Outcome: outcome()}, nil
}

func (d *streamDecoder) decodeAssistant(raw json.RawMessage, outcome func() *harness.Outcome) (harness.Decoded, error) {
	d.initMaps()
	var message claudeMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return harness.Decoded{}, err
	}
	if message.Model != "" {
		d.outcome.Model = message.Model
		d.model = message.Model
	}
	var events []harness.Event
	for _, block := range message.Content {
		if block.Type != "tool_use" || block.ID == "" {
			continue
		}
		if d.toolStarted[block.ID] {
			continue
		}
		d.toolStarted[block.ID] = true
		d.toolNames[block.ID] = block.Name
		events = append(events, harness.Event{
			Kind: harness.EventToolStarted,
			Tool: &harness.ToolCall{Name: block.Name, ID: block.ID, AgentCallKey: block.ID},
		})
	}
	return harness.Decoded{Events: events, Outcome: outcome()}, nil
}

func (d *streamDecoder) decodeUser(messageRaw, contentRaw json.RawMessage, outcome func() *harness.Outcome) (harness.Decoded, error) {
	d.initMaps()
	var blocks []contentBlock
	if len(messageRaw) > 0 {
		var message claudeMessage
		if err := json.Unmarshal(messageRaw, &message); err == nil && len(message.Content) > 0 {
			blocks = message.Content
		}
	}
	if len(blocks) == 0 && len(contentRaw) > 0 {
		_ = json.Unmarshal(contentRaw, &blocks)
	}
	var events []harness.Event
	for _, block := range blocks {
		if block.Type != "tool_result" || block.ToolUseID == "" {
			continue
		}
		if d.toolFinished[block.ToolUseID] {
			continue
		}
		d.toolFinished[block.ToolUseID] = true
		events = append(events, harness.Event{
			Kind: harness.EventToolFinished,
			Tool: &harness.ToolCall{Name: d.toolNames[block.ToolUseID], ID: block.ToolUseID},
		})
	}
	return harness.Decoded{Events: events, Outcome: outcome()}, nil
}

func (d *streamDecoder) decodeResult(result string, isError bool, subtype, terminal string, errors []string, startupFailure string, usage *claudeUsage, modelUsage map[string]claudeModelUsage, outcome func() *harness.Outcome) (harness.Decoded, error) {
	d.terminal = true
	actualModel := ""
	if len(modelUsage) > 0 {
		keys := make([]string, 0, len(modelUsage))
		for key := range modelUsage {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		actualModel = keys[0]
		for _, key := range keys {
			if key == d.model || key == d.outcome.Model {
				actualModel = key
				break
			}
		}
	}
	if actualModel == "" {
		actualModel = d.outcome.Model
	}
	if actualModel == "" {
		actualModel = d.model
	}
	d.outcome.Model = actualModel
	var total harness.Usage
	hasUsage := false
	if usage != nil {
		total = harness.Usage{
			InputTokens:      usage.InputTokens,
			OutputTokens:     usage.OutputTokens,
			CacheReadTokens:  usage.CacheReadInputTokens,
			CacheWriteTokens: usage.CacheCreationInputTokens,
		}
		hasUsage = true
	} else if len(modelUsage) > 0 {
		for _, entry := range modelUsage {
			total.InputTokens += entry.InputTokens
			total.OutputTokens += entry.OutputTokens
			total.CacheReadTokens += entry.CacheReadInputTokens
			total.CacheWriteTokens += entry.CacheCreationInputTokens
		}
		hasUsage = true
	}
	if hasUsage {
		d.outcome.Usage = &total
	}
	if d.checkpoint != nil {
		if err := d.checkpoint(); err != nil {
			return harness.Decoded{}, fmt.Errorf("checkpoint claude session: %w", err)
		}
	}
	failed := isError || subtype != "success" || (terminal != "" && terminal != "completed" && terminal != "aborted_streaming" && terminal != "aborted_tools")
	if terminal == "aborted_streaming" || terminal == "aborted_tools" {
		failed = true
	}
	if failed {
		reason := d.failureReason(result, errors, startupFailure, terminal, subtype)
		return harness.Decoded{
			Events:  []harness.Event{{Kind: harness.EventFailure, Failure: &harness.Failure{Reason: reason}, Outcome: outcome()}},
			Outcome: outcome(),
		}, nil
	}
	var events []harness.Event
	if !d.sawAnswer && !d.sawReasoning && result != "" {
		events = append(events, harness.Event{Kind: harness.EventAnswerDelta, Text: result})
	}
	events = append(events, harness.Event{Kind: harness.EventEnd, Outcome: outcome()})
	return harness.Decoded{Events: events, Outcome: outcome()}, nil
}

func (d *streamDecoder) failureReason(result string, errors []string, startupFailure, terminal, subtype string) string {
	if startupFailure == "resume_target_not_found" {
		detail := strings.Join(errors, "; ")
		if detail == "" {
			detail = result
		}
		if detail == "" {
			detail = "no conversation found"
		}
		return "Claude Code conversation session was lost: " + detail
	}
	parts := make([]string, 0, 4)
	add := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		for _, part := range parts {
			if strings.Contains(part, text) || strings.Contains(text, part) {
				return
			}
		}
		parts = append(parts, text)
	}
	for _, text := range errors {
		add(text)
	}
	add(result)
	if startupFailure != "" {
		add("startup failure: " + startupFailure)
	}
	if terminal != "" {
		add(terminal)
	}
	if len(parts) == 0 {
		add(subtype)
	}
	if len(parts) == 0 {
		return "Claude Code failed the turn"
	}
	return strings.Join(parts, ": ")
}
