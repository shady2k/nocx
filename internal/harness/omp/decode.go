package omp

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/shady2k/nocx/internal/harness"
)

type message struct {
	Role         string `json:"role"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
	Content      []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage *struct {
		Input      int `json:"input"`
		Output     int `json:"output"`
		CacheRead  int `json:"cacheRead"`
		CacheWrite int `json:"cacheWrite"`
	} `json:"usage"`
}

type promptResult struct {
	ID           string `json:"id"`
	AgentInvoked *bool  `json:"agentInvoked"`
	Status       string `json:"status"`
	Error        *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func newDecoder(total *harness.Outcome, serverName, shimDir string, promptID *string) func([]byte) ([]harness.Event, error) {
	var last message
	var usage *harness.Usage
	var result *promptResult
	return func(line []byte) ([]harness.Event, error) {
		var record struct {
			Type          string          `json:"type"`
			ID            string          `json:"id"`
			Command       string          `json:"command"`
			Success       *bool           `json:"success"`
			Status        string          `json:"status"`
			AgentInvoked  *bool           `json:"agentInvoked"`
			ExtensionPath string          `json:"extensionPath"`
			Error         json.RawMessage `json:"error"`
			Message       json.RawMessage `json:"message"`
			ToolCallID    string          `json:"toolCallId"`
			ToolName      string          `json:"toolName"`
			Args          json.RawMessage `json:"args"`
			Data          struct {
				AgentInvoked *bool `json:"agentInvoked"`
			} `json:"data"`
			Update struct {
				Type  string `json:"type"`
				Delta string `json:"delta"`
			} `json:"assistantMessageEvent"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			return nil, err
		}
		outcome := func() *harness.Outcome {
			model := last.Model
			if last.Provider != "" {
				model = last.Provider + "/" + model
			}
			*total = harness.Outcome{Model: model, Usage: statedUsage(usage)}
			snapshot := *total
			return &snapshot
		}
		failure := func(reason string) ([]harness.Event, error) {
			return []harness.Event{{Kind: harness.EventFailure, Outcome: outcome(), Failure: &harness.Failure{Reason: reason}}}, nil
		}
		switch record.Type {
		case "response":
			if record.Command == "prompt" && record.Success != nil && *record.Success && record.Data.AgentInvoked != nil && !*record.Data.AgentInvoked {
				return failure("omp handled the prompt without an answer")
			}
			if record.Success != nil && !*record.Success {
				return failure(decodeErrorText(record.Error))
			}
		case "extension_error":
			if isOurExtensionError(shimDir, record.ExtensionPath) {
				msg := decodeErrorText(record.Error)
				if msg == "" {
					msg = "omp shim extension failed"
				}
				return failure(msg)
			}
		case "message_update":
			switch record.Update.Type {
			case "text_delta":
				return []harness.Event{{Kind: harness.EventAnswerDelta, Text: record.Update.Delta}}, nil
			case "thinking_delta":
				return []harness.Event{{Kind: harness.EventReasoningDelta, Text: record.Update.Delta}}, nil
			}
		case "tool_execution_start", "tool_execution_end":
			kind := harness.EventToolStarted
			if record.Type == "tool_execution_end" {
				kind = harness.EventToolFinished
			}
			name := normalizeToolName(serverName, record.ToolName)
			call := &harness.ToolCall{Name: name, ID: record.ToolCallID}
			if kind == harness.EventToolStarted && name != record.ToolName {
				var args struct {
					Key string `json:"__nocx_tool_call_key"`
				}
				if json.Unmarshal(record.Args, &args) == nil {
					if id, ok := strings.CutPrefix(args.Key, "omp:"); ok && uuid.Validate(id) == nil {
						call.AgentCallKey = args.Key
					}
				}
			}
			return []harness.Event{{Kind: kind, Tool: call}}, nil
		case "message_end":
			var role struct {
				Role string `json:"role"`
			}
			if err := json.Unmarshal(record.Message, &role); err != nil {
				return nil, err
			}
			if role.Role == "assistant" {
				if err := json.Unmarshal(record.Message, &last); err != nil {
					return nil, err
				}
				if u := last.Usage; u != nil {
					if usage == nil {
						usage = &harness.Usage{}
					}
					usage.InputTokens += u.Input
					usage.OutputTokens += u.Output
					usage.CacheReadTokens += u.CacheRead
					usage.CacheWriteTokens += u.CacheWrite
				}
				outcome()
			}
		case "prompt_result":
			if promptID != nil && *promptID != "" && record.ID != *promptID {
				return nil, nil
			}
			pr := promptResult{ID: record.ID, AgentInvoked: record.AgentInvoked, Status: record.Status}
			if msg := decodeErrorText(record.Error); msg != "" {
				pr.Error = &struct {
					Message string `json:"message"`
				}{Message: msg}
			}
			result = &pr
		case "session_settled":
			if result == nil {
				return failure("omp ended without a prompt result")
			}
			pr := result
			result = nil
			if pr.AgentInvoked != nil && !*pr.AgentInvoked {
				return failure("omp handled the prompt without an answer")
			}
			switch pr.Status {
			case "aborted":
				return failure("omp aborted the turn")
			case "error":
				msg := ""
				if pr.Error != nil {
					msg = pr.Error.Message
				}
				if msg == "" {
					msg = last.ErrorMessage
				}
				if msg == "" {
					msg = "omp failed the turn"
				}
				return failure(msg)
			case "completed":
				if last.ErrorMessage != "" {
					return failure(last.ErrorMessage)
				}
				if last.StopReason != "stop" && last.StopReason != "length" {
					return failure("omp ended without a completed answer")
				}
				answer := false
				for _, block := range last.Content {
					if block.Type == "text" && block.Text != "" {
						answer = true
					}
				}
				if !answer {
					return failure("omp ended without an answer")
				}
				return []harness.Event{{Kind: harness.EventEnd, Outcome: outcome()}}, nil
			default:
				return failure("omp returned unexpected prompt status: " + pr.Status)
			}
		}
		return nil, nil
	}
}

func decodeErrorText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.Message
	}
	return ""
}

func isOurExtensionError(shimDir, extPath string) bool {
	if shimDir == "" || extPath == "" {
		return true
	}
	cleanShim := filepath.Clean(shimDir)
	cleanExt := filepath.Clean(extPath)
	return cleanExt == cleanShim || strings.HasPrefix(cleanExt, cleanShim+string(filepath.Separator))
}

func statedUsage(u *harness.Usage) *harness.Usage {
	if u == nil || (u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadTokens == 0 && u.CacheWriteTokens == 0) {
		return nil
	}
	return u
}
