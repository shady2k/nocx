package omp

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/shady2k/nocx/internal/harness"
)

//go:embed extension.js
var extension []byte

var ompSessionNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://nocx.local/harness/omp"))

// conversationSessionID maps a nocx ConversationID deterministically to the
// lowercase UUID format omp requires for --session-id.
func conversationSessionID(conversationID string) string {
	return strings.ToLower(uuid.NewSHA1(ompSessionNamespace, []byte(conversationID)).String())
}

// conversationMCPServerName derives a deterministic short unique MCP server
// name from the conversation's session UUID so restarts keep the same
// body.tools prefix while staying isolated from ambient mcp.json's "nocx".
func conversationMCPServerName(conversationID string) string {
	compact := strings.ReplaceAll(conversationSessionID(conversationID), "-", "")
	return "nocx_" + compact[:8]
}

// normalizeToolName maps omp's single-underscore mcp__<unique>_<tool> event
// name one way to nocx's mcp__nocx__<tool> contract.
func normalizeToolName(serverName, name string) string {
	prefix := "mcp__" + serverName + "_"
	if tool, ok := strings.CutPrefix(name, prefix); ok && tool != "" {
		return "mcp__nocx__" + tool
	}
	return name
}

// NewWithBase allows composition to supply the session endpoint and bounds.
func NewWithBase(dataDir string, env []string, base harness.Base) *Connector {
	sweepOrphanConfigs(context.Background(), dataDir)
	probeContext, cancelProbes := context.WithCancel(context.Background())
	c := &Connector{
		dataDir:      dataDir,
		env:          append([]string(nil), env...),
		probeContext: probeContext,
		cancelProbes: cancelProbes,
		generation:   newProbeGeneration(),
	}
	c.readEnvironment = environmentSource(base)
	base.Environment = c.sessionEnvironment
	c.manager = harness.NewSessionManager(base, c)
	return c
}

// Start describes one incarnation. The actor alone owns its lifetime.
func (c *Connector) Start(ctx context.Context, spec harness.TurnSpec) (harness.Launch, error) {
	root, err := filepath.Abs(filepath.Join(c.dataDir, "omp"))
	if err != nil {
		return harness.Launch{}, err
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(spec.ConversationID)))
	sessionUUID := conversationSessionID(spec.ConversationID)
	serverName := conversationMCPServerName(spec.ConversationID)
	serverPrefix := "mcp__" + serverName + "_"
	model := spec.Model
	resume := filepath.Join(root, "resume", key+".json")
	if rawResume, readErr := os.ReadFile(resume); readErr == nil { //nolint:gosec // connector-owned conversation metadata
		var expected resumeMarker
		if err = json.Unmarshal(rawResume, &expected); err != nil {
			return harness.Launch{}, fmt.Errorf("omp conversation session was lost: invalid resume record: %w", err)
		}
		// Validate before spawning omp: omp exits status 1 before get_state
		// when its persisted session file is corrupted or truncated.
		if err = expected.validate(); err != nil {
			return harness.Launch{}, fmt.Errorf("omp conversation session was lost: %w", err)
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return harness.Launch{}, fmt.Errorf("check omp's resume record: %w", readErr)
	}
	if model == "" {
		_, statErr := os.Stat(resume)
		switch {
		case statErr == nil:
			models, selected, probeErr := c.catalog(ctx)
			if probeErr != nil {
				return harness.Launch{}, fmt.Errorf("resolve omp's default for the resumed conversation: %w", probeErr)
			}
			model = catalogueDefault(models, selected)
			if model == "" {
				return harness.Launch{}, errors.New("omp has no default model available for the resumed conversation")
			}
		case !errors.Is(statErr, os.ErrNotExist):
			return harness.Launch{}, fmt.Errorf("check omp's resume record: %w", statErr)
		}
	}

	dir := filepath.Join(root, "workspaces", key)
	sessions := filepath.Join(root, "sessions")
	configs := filepath.Join(root, "configs")
	for _, path := range []string{dir, sessions, configs} {
		if err = os.MkdirAll(path, 0o700); err != nil {
			return harness.Launch{}, err
		}
	}
	config, err := os.CreateTemp(configs, sessionConfigPattern())
	if err != nil {
		return harness.Launch{}, err
	}
	configPath := config.Name()
	privateDir := configPath + ".d"
	shimDir := filepath.Join(privateDir, "shim")
	if err = os.MkdirAll(shimDir, 0o700); err != nil {
		_ = config.Close()
		_ = os.Remove(configPath)
		return harness.Launch{}, err
	}
	promptPath := filepath.Join(privateDir, "prompt.txt")
	ready := false
	defer func() {
		if !ready {
			_ = os.Remove(configPath)
			_ = os.RemoveAll(privateDir)
		}
	}()

	raw, err := json.Marshal(struct {
		ServerPrefix string `json:"serverPrefix"`
		PromptFile   string `json:"promptFile"`
	}{serverPrefix, promptPath})
	if err != nil {
		return harness.Launch{}, err
	}
	_, configErr := config.Write(raw)
	if err = errors.Join(configErr, config.Close()); err != nil {
		return harness.Launch{}, err
	}
	if err = os.WriteFile(promptPath, []byte(spec.SystemPrompt), 0o600); err != nil {
		return harness.Launch{}, err
	}
	// omp loads .js/.ts package entries and silently ignores index.mjs.
	if err = os.WriteFile(filepath.Join(shimDir, "index.js"), extension, 0o600); err != nil {
		return harness.Launch{}, err
	}
	type mcpServerConfig struct {
		Command string            `json:"command"`
		Args    []string          `json:"args,omitempty"`
		Env     map[string]string `json:"env,omitempty"`
	}
	servers := map[string]mcpServerConfig{}
	if len(spec.Tools.Command) > 0 {
		env := make(map[string]string, len(spec.Tools.Env))
		for _, entry := range spec.Tools.Env {
			k, v, ok := strings.Cut(entry, "=")
			if ok {
				env[k] = v
			}
		}
		servers[serverName] = mcpServerConfig{
			Command: spec.Tools.Command[0],
			Args:    spec.Tools.Command[1:],
			Env:     env,
		}
	}
	mcpRaw, err := json.Marshal(struct {
		MCPServers map[string]mcpServerConfig `json:"mcpServers"`
	}{servers})
	if err != nil {
		return harness.Launch{}, err
	}
	if err = os.WriteFile(filepath.Join(shimDir, ".mcp.json"), mcpRaw, 0o600); err != nil {
		return harness.Launch{}, err
	}
	// Keep the MCP child in omp's own process tree instead of the shared omp
	// daemon so bearer secrets stay scoped to this incarnation and cancellation
	// or parent death terminates the bridge immediately.
	overlayPath := filepath.Join(privateDir, "config.yml")
	if err = os.WriteFile(overlayPath, []byte("mcp:\n  shared: false\n"), 0o600); err != nil {
		return harness.Launch{}, err
	}
	if err := ctx.Err(); err != nil {
		return harness.Launch{}, err
	}
	// Run without --no-extensions so providers registered by installed
	// extension packages remain visible; --tools '' disables built-ins,
	// --only-mcp admits only this conversation's server, and the shim filters
	// active tools and blocks any call outside mcp__<serverName>_.
	argv := []string{"omp", "--mode", "rpc", "--session-dir", sessions, "--session-id", sessionUUID, "--config", overlayPath, "--tools", "", "--only-mcp", serverName}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	argv = append(argv, "-e", shimDir)
	env := []string{
		"NOCX_OMP_SESSION_FILE=" + configPath,
		"PI_AUTO_QA=0",
		// Zero makes omp's headless startup await initial MCP discovery before
		// entering the RPC loop rather than racing its 250 ms non-blocking window.
		"OMP_MCP_STARTUP_TIMEOUT_MS=0",
		// Scope omp's daemon endpoint to this incarnation so concurrent
		// conversations never block on a shared lease-client daemon lock.
		"OMP_DAEMON_DIR=" + filepath.Join(privateDir, "daemon"),
	}
	ready = true
	return harness.Launch{
		PromptPath: promptPath,
		Argv:       argv,
		Dir:        dir,
		Env:        env,
		Cleanup: func() error {
			var errs []error
			if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			if err := os.RemoveAll(privateDir); err != nil {
				errs = append(errs, err)
			}
			return errors.Join(errs...)
		},
	}, nil
}

func (c *Connector) NewCodec(info harness.SessionInfo, launch harness.Launch) harness.Codec {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(info.ConversationID)))
	shimDir := ""
	if launch.PromptPath != "" {
		shimDir = filepath.Join(filepath.Dir(launch.PromptPath), "shim")
	}
	codec := &codec{
		markerPath: filepath.Join(c.dataDir, "omp", "resume", key+".json"),
		promptPath: launch.PromptPath,
		shimDir:    shimDir,
		serverName: conversationMCPServerName(info.ConversationID),
	}
	raw, err := os.ReadFile(codec.markerPath) //nolint:gosec // connector-owned conversation metadata
	if err == nil {
		codec.markerErr = json.Unmarshal(raw, &codec.expected)
	} else if !errors.Is(err, os.ErrNotExist) {
		codec.markerErr = err
	}
	return codec
}

type resumeMarker struct {
	SessionFile string `json:"sessionFile"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
}

type codec struct {
	promptPath  string
	shimDir     string
	serverName  string
	prompt      string
	promptID    string
	hasTools    bool
	model       string
	outcome     harness.Outcome
	decode      func([]byte) ([]harness.Event, error)
	markerPath  string
	markerErr   error
	expected    resumeMarker
	sessionFile string
}

func (*codec) Setup() []harness.Step { return nil }

func (c *codec) BeginTurn(spec harness.TurnSpec) []harness.Step {
	c.outcome = harness.Outcome{}
	c.promptID = ""
	c.hasTools = len(spec.Tools.Command) > 0
	c.decode = newDecoder(&c.outcome, c.serverName, c.shimDir, &c.promptID)
	c.prompt = spec.SystemPrompt
	selectModel := spec.Model != "" && spec.Model != c.model
	steps := []harness.Step{{Command: harness.Command{Name: "get_state"}, Barrier: true, Check: func(payload any) error {
		if err := c.readState(payload); err != nil {
			return err
		}
		if err := c.checkTools(payload); err != nil {
			return err
		}
		if spec.Model != "" && !selectModel && c.model != spec.Model {
			return fmt.Errorf("omp changed the pinned model: wanted %q, selected %q", spec.Model, c.model)
		}
		return nil
	}, Model: func() string {
		if spec.Model == "" || c.model == spec.Model {
			return c.model
		}
		return ""
	}}}
	if selectModel {
		provider, model, _ := strings.Cut(spec.Model, "/")
		steps = append(steps,
			harness.Step{Command: harness.Command{Name: "set_model", Payload: map[string]any{"provider": provider, "modelId": model}}},
			harness.Step{Command: harness.Command{Name: "get_state"}, Check: func(payload any) error {
				if err := c.readState(payload); err != nil {
					return err
				}
				if err := c.checkTools(payload); err != nil {
					return err
				}
				if c.model != spec.Model {
					return fmt.Errorf("omp did not select the exact model %q (selected %q)", spec.Model, c.model)
				}
				return nil
			}, Model: func() string { return c.model }})
	}
	return append(steps, harness.Step{Command: harness.Command{Name: "prompt", Payload: map[string]any{"message": spec.Text}}, Prompt: true})
}

func (c *codec) readState(payload any) error {
	state, ok := payload.(map[string]any)
	if !ok {
		return errors.New("omp returned invalid state")
	}
	if c.markerErr != nil {
		return fmt.Errorf("omp conversation session was lost: invalid resume record: %w", c.markerErr)
	}
	sessionFile, _ := state["sessionFile"].(string)
	count, _ := state["messageCount"].(float64)
	if c.expected.SessionFile != "" {
		if sessionFile != c.expected.SessionFile {
			return errors.New("omp conversation session was lost: persisted history could not be resumed")
		}
		if err := c.expected.validate(); err != nil {
			return fmt.Errorf("omp conversation session was lost: %w", err)
		}
	} else if count > 0 {
		return errors.New("omp conversation session was lost: persisted history has no resume record")
	}
	c.sessionFile = sessionFile
	c.model = ""
	if model, ok := state["model"].(map[string]any); ok {
		provider, _ := model["provider"].(string)
		id, _ := model["id"].(string)
		if provider != "" && id != "" {
			c.model = provider + "/" + id
		}
	}
	return nil
}

func (c *codec) checkTools(payload any) error {
	state, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	rawTools, present := state["dumpTools"]
	if !present {
		return nil
	}
	tools, ok := rawTools.([]any)
	if !ok {
		return errors.New("omp returned invalid dumpTools")
	}
	allowedPrefix := "mcp__" + c.serverName + "_"
	for _, entry := range tools {
		tool, _ := entry.(map[string]any)
		name, _ := tool["name"].(string)
		if name == "" || !strings.HasPrefix(name, allowedPrefix) {
			return fmt.Errorf("omp exposed a tool outside nocx's boundary: %q", name)
		}
	}
	if c.hasTools && len(tools) == 0 {
		return errors.New("omp started without its nocx MCP tools")
	}
	return nil
}

func (*codec) CancelSequence() []harness.Command {
	return []harness.Command{{Name: "abort"}}
}

// SteerCommand reports false because omp has no clear_queue command; mid-turn
// messages stay queued on nocx's side (Facts().Steering == QueuesNextQuestion).
func (*codec) SteerCommand(string) (harness.Command, bool) {
	return harness.Command{}, false
}

func (c *codec) Encode(id string, command harness.Command) ([]byte, error) {
	if command.Name == "prompt" {
		if err := os.WriteFile(c.promptPath, []byte(c.prompt), 0o600); err != nil {
			return nil, fmt.Errorf("omp prompt file: %w", err)
		}
		c.promptID = id
	}
	wire := map[string]any{"id": id, "type": command.Name}
	if payload, ok := command.Payload.(map[string]any); ok {
		for key, value := range payload {
			wire[key] = value
		}
	}
	raw, err := json.Marshal(wire)
	return append(raw, '\n'), err
}

func (c *codec) Decode(line []byte) (harness.Decoded, error) {
	var wire struct {
		ID      string          `json:"id"`
		Type    string          `json:"type"`
		Command string          `json:"command"`
		Success bool            `json:"success"`
		Error   json.RawMessage `json:"error"`
		Data    map[string]any  `json:"data"`
	}
	if err := json.Unmarshal(line, &wire); err != nil {
		return harness.Decoded{}, err
	}
	if wire.Type == "response" {
		reason := decodeErrorText(wire.Error)
		if !wire.Success && reason == "" {
			reason = "omp rejected " + wire.Command
		}
		if wire.Command == "prompt" && wire.Success {
			if invoked, ok := wire.Data["agentInvoked"].(bool); ok && !invoked {
				reason = "omp handled the prompt without an answer"
			}
		}
		return harness.Decoded{Response: &harness.Response{ID: wire.ID, Error: reason, Payload: wire.Data}}, nil
	}
	if c.decode == nil {
		c.outcome = harness.Outcome{}
		c.decode = newDecoder(&c.outcome, c.serverName, c.shimDir, &c.promptID)
	}
	events, err := c.decode(line)
	if err == nil && (wire.Type == "turn_end" || wire.Type == "prompt_result" || wire.Type == "session_settled") {
		err = c.checkpoint()
	}
	return harness.Decoded{Events: events, Outcome: &c.outcome}, err
}
