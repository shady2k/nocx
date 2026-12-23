package claude

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"strings"

	"github.com/shady2k/nocx/internal/harness"
)

const serverName = "nocx"

func NewWithBase(dataDir string, env []string, base harness.Base) *Connector {
	sweepOrphanConfigs(context.Background(), dataDir)
	c := &Connector{
		dataDir:    dataDir,
		env:        append([]string(nil), env...),
		probes:     harness.NewProbeRunner(readinessTimeout),
		generation: newProbeGeneration(),
		launches:   make(map[string]launchRecord),
	}
	c.readEnvironment = environmentSource(base)
	base.Environment = c.sessionEnvironment
	c.manager = harness.NewSessionManager(base, c)
	return c
}

// Start describes one incarnation. The actor alone owns its lifetime.
func (c *Connector) Start(ctx context.Context, spec harness.TurnSpec) (harness.Launch, error) {
	root, err := filepath.Abs(filepath.Join(c.dataDir, "claude"))
	if err != nil {
		return harness.Launch{}, err
	}
	gen := c.generationFor(ctx)
	setup, err := c.probeEnvironment(ctx, gen)
	if err != nil {
		return harness.Launch{}, err
	}
	env := append([]string(nil), setup.env...)
	executable := setup.executable
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(spec.ConversationID)))
	sessionUUID := conversationSessionID(spec.ConversationID)
	configDir := claudeConfigDir(env)
	if configDir == "" {
		configDir = filepath.Join(root, "config")
	}
	resume := filepath.Join(root, "resume", key+".json")
	var prevalidated *validatedResume
	if rawResume, readErr := os.ReadFile(resume); readErr == nil { //nolint:gosec // connector-owned conversation metadata
		var expected harness.ResumeMarker
		if err = json.Unmarshal(rawResume, &expected); err != nil {
			return harness.Launch{}, fmt.Errorf("claude conversation session was lost: invalid resume record: %w", err)
		}
		h, info, validateErr := harness.ValidateResumePrefix(expected)
		if validateErr != nil {
			return harness.Launch{}, fmt.Errorf("claude conversation session was lost: %w", validateErr)
		}
		prevalidated = &validatedResume{marker: expected, hash: h, info: info}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return harness.Launch{}, fmt.Errorf("check claude's resume record: %w", readErr)
	} else {
		harmless, checkErr := unrecordedNativeSession(configDir, sessionUUID)
		if checkErr != nil {
			return harness.Launch{}, fmt.Errorf("claude conversation session was lost: %w", checkErr)
		}
		for _, path := range harmless {
			_ = os.Remove(path)
		}
	}
	requestedModel := spec.Model
	model := spec.Model
	if model == "" && prevalidated != nil {
		snapshot, probeErr := c.catalog(ctx)
		if probeErr != nil {
			return harness.Launch{}, fmt.Errorf("resolve claude's default for the resumed conversation: %w", probeErr)
		}
		model = snapshot.defaultModel()
		if model == "" {
			return harness.Launch{}, errors.New("claude has no default model available for the resumed conversation")
		}
	}
	if model != "" {
		snapshot, probeErr := c.catalog(ctx)
		if probeErr != nil {
			return harness.Launch{}, fmt.Errorf("validate claude's model: %w", probeErr)
		}
		resolved := ""
		for _, candidate := range snapshot.models {
			if candidate.offers(model) {
				resolved = candidate.id()
				break
			}
		}
		if resolved == "" {
			return harness.Launch{}, fmt.Errorf("%w: %s", harness.ErrModelNotOffered, model)
		}
		model = resolved
	}

	dir := spec.Dir
	if dir == "" {
		dir = root
	}
	configs := filepath.Join(root, "configs")
	if err = os.MkdirAll(configs, 0o700); err != nil {
		return harness.Launch{}, err
	}
	config, err := os.CreateTemp(configs, sessionConfigPattern())
	if err != nil {
		return harness.Launch{}, err
	}
	configPath := config.Name()
	privateDir := configPath + ".d"
	if err = os.MkdirAll(privateDir, 0o700); err != nil {
		_ = config.Close()
		_ = os.Remove(configPath)
		return harness.Launch{}, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = os.Remove(configPath)
			_ = os.RemoveAll(privateDir)
		}
	}()
	type mcpServerConfig struct {
		Command string            `json:"command"`
		Args    []string          `json:"args,omitempty"`
		Env     map[string]string `json:"env,omitempty"`
	}
	servers := map[string]mcpServerConfig{}
	if len(spec.Tools.Command) > 0 {
		envMap := make(map[string]string, len(spec.Tools.Env))
		for _, entry := range spec.Tools.Env {
			k, v, ok := strings.Cut(entry, "=")
			if ok {
				envMap[k] = v
			}
		}
		servers[serverName] = mcpServerConfig{
			Command: spec.Tools.Command[0],
			Args:    spec.Tools.Command[1:],
			Env:     envMap,
		}
	}
	mcpRaw, err := json.Marshal(struct {
		MCPServers map[string]mcpServerConfig `json:"mcpServers"`
	}{servers})
	if err != nil {
		return harness.Launch{}, err
	}
	if _, err = config.Write(mcpRaw); err != nil {
		_ = config.Close()
		return harness.Launch{}, err
	}
	if err = config.Close(); err != nil {
		return harness.Launch{}, err
	}
	mcpPath := configPath
	if err = ctx.Err(); err != nil {
		return harness.Launch{}, err
	}
	runnerPath := filepath.Join(privateDir, "run-claude.sh")
	runner := `#!/bin/sh
parent=$PPID
exec 3<&0
"${NOCX_CLAUDE_BIN:-claude}" "$@" <&3 &
child=$!
while kill -0 "$child" 2>/dev/null; do
	if ! kill -0 "$parent" 2>/dev/null; then
		kill -s KILL -- -$$ 2>/dev/null
		exit 1
	fi
	sleep 0.2
done
wait "$child"
exit $?
`
	if err = os.WriteFile(runnerPath, []byte(runner), 0o700); err != nil { //nolint:gosec // executable supervisor script requires owner execute
		return harness.Launch{}, err
	}
	argv := []string{
		runnerPath,
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--tools", "",
		"--strict-mcp-config",
		"--mcp-config", mcpPath,
		"--setting-sources", "",
		"--allowedTools", "mcp__nocx__*",
		"--append-system-prompt", spec.SystemPrompt,
	}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	if prevalidated != nil {
		argv = append(argv, "--resume", sessionUUID)
	} else {
		argv = append(argv, "--session-id", sessionUUID)
	}
	launch := harness.Launch{
		Argv: argv,
		Dir:  dir,
		Env: []string{
			"CLAUDE_CONFIG_DIR=" + configDir,
			"DISABLE_AUTOUPDATER=1",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			"NOCX_CLAUDE_BIN=" + executable,
		},
		Cleanup: func() error {
			var errs []error
			if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			if err := os.RemoveAll(privateDir); err != nil {
				errs = append(errs, err)
			}
			c.forgetLaunch(configPath, launchRecord{meta: launchMeta{SessionID: sessionUUID}})
			return errors.Join(errs...)
		},
	}
	ready = true
	c.rememberLaunch(configPath, launchRecord{
		meta: launchMeta{
			SessionID:      sessionUUID,
			ConfigDir:      configDir,
			HasTools:       len(spec.Tools.Command) > 0,
			Model:          model,
			RequestedModel: requestedModel,
		},
		prevalidated: prevalidated,
	})
	return launch, nil
}

func (c *Connector) NewCodec(info harness.SessionInfo, launch harness.Launch) harness.Codec {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(info.ConversationID)))
	mcpPath := ""
	for i := 0; i+1 < len(launch.Argv); i++ {
		if launch.Argv[i] == "--mcp-config" {
			mcpPath = launch.Argv[i+1]
			break
		}
	}
	record, hasRecord := c.takeLaunch(mcpPath)
	if !hasRecord {
		record = launchRecord{meta: launchMeta{
			SessionID: conversationSessionID(info.ConversationID),
			HasTools:  len(launch.Argv) > 0,
		}}
		record.meta.ConfigDir = claudeConfigDir(launch.Env)
		for i := 0; i+1 < len(launch.Argv); i++ {
			if launch.Argv[i] == "--model" {
				record.meta.Model = launch.Argv[i+1]
				break
			}
		}
	}
	codec := &codec{
		markerPath:     filepath.Join(c.dataDir, "claude", "resume", key+".json"),
		configDir:      record.meta.ConfigDir,
		sessionID:      record.meta.SessionID,
		hasTools:       record.meta.HasTools,
		model:          record.meta.Model,
		modelRequested: record.meta.RequestedModel,
	}
	if record.prevalidated != nil {
		codec.expected = record.prevalidated.marker
		codec.hasExpected = true
		codec.seededHash = record.prevalidated.hash
		codec.seededInfo = record.prevalidated.info
		codec.reusedResume = true
	} else {
		raw, err := os.ReadFile(codec.markerPath) //nolint:gosec // connector-owned conversation metadata
		if err == nil {
			codec.markerErr = json.Unmarshal(raw, &codec.expected)
			codec.hasExpected = codec.markerErr == nil
		} else if !errors.Is(err, os.ErrNotExist) {
			codec.markerErr = err
		}
	}
	return codec
}

type codec struct {
	markerPath     string
	configDir      string
	sessionID      string
	hasTools       bool
	promptID       string
	promptAck      bool
	model          string
	modelRequested string
	outcome        harness.Outcome
	decode         *streamDecoder

	markerErr    error
	expected     harness.ResumeMarker
	hasExpected  bool
	tracker      nativeResumeTracker
	validated    bool
	reusedResume bool
	seededHash   hash.Hash
	seededInfo   os.FileInfo
	sessionFile  string
}

func (c *codec) Setup() []harness.Step {
	return []harness.Step{{
		Command: harness.Command{Name: "initialize", Payload: map[string]any{"hooks": map[string]any{}}},
		Check: func(payload any) error {
			fields, ok := payload.(map[string]any)
			if !ok {
				return errors.New("claude returned an invalid initialize response")
			}
			version, _ := fields["claude_code_version"].(string)
			if version == "" {
				return errors.New("claude did not report its version in initialize")
			}
			return nil
		},
	}}
}

func (c *codec) BeginTurn(spec harness.TurnSpec) []harness.Step {
	c.outcome = harness.Outcome{}
	c.promptID = ""
	c.promptAck = false
	selectModel := spec.Model != "" && spec.Model != c.model &&
		(c.modelRequested == "" || spec.Model != c.modelRequested)
	decoderModel := spec.Model
	if decoderModel == "" {
		decoderModel = c.model
	}
	c.decode = &streamDecoder{
		outcome:     &c.outcome,
		hasTools:    c.hasTools,
		promptID:    &c.promptID,
		pinnedModel: spec.Model,
		model:       decoderModel,
		configDir:   c.configDir,
		sessionID:   c.sessionID,
		markerPath:  c.markerPath,
		tracker:     &c.tracker,
		checkpoint:  c.checkpoint,
	}
	steps := []harness.Step{
		{
			Command: harness.Command{Name: "list_models"},
			Barrier: true,
			Check: func(payload any) error {
				if err := c.checkResume(); err != nil {
					return err
				}
				fields, ok := payload.(map[string]any)
				if !ok {
					return errors.New("claude returned an invalid list_models response")
				}
				rawModels, _ := fields["models"].([]any)
				if len(rawModels) == 0 {
					return errors.New("claude reported no models")
				}
				models := make([]claudeModel, 0, len(rawModels))
				for _, raw := range rawModels {
					encoded, err := json.Marshal(raw)
					if err != nil {
						return err
					}
					var model claudeModel
					if err = json.Unmarshal(encoded, &model); err != nil {
						return err
					}
					models = append(models, model)
				}
				snapshot := probeSnapshot{loggedIn: true, models: models}
				if spec.Model != "" {
					resolved := ""
					for _, candidate := range snapshot.models {
						if candidate.offers(spec.Model) {
							resolved = candidate.id()
							break
						}
					}
					if resolved == "" {
						return fmt.Errorf("claude does not offer the selected model %q", spec.Model)
					}
					c.model = resolved
					c.modelRequested = spec.Model
					if c.decode != nil {
						c.decode.pinnedModel = resolved
						c.decode.model = resolved
					}
				}
				return nil
			},
			Model: func() string { return c.model },
		},
	}
	if selectModel {
		steps = append(steps, harness.Step{
			Command: harness.Command{Name: "set_model", Payload: map[string]any{"model": spec.Model}},
			Check: func(payload any) error {
				fields, ok := payload.(map[string]any)
				if !ok {
					return errors.New("claude returned an invalid set_model response")
				}
				model, _ := fields["model"].(string)
				if model == "" {
					return errors.New("claude did not report the selected model")
				}
				if model != c.model {
					return fmt.Errorf("claude selected model %q, want %q", model, c.model)
				}
				return nil
			},
			Model: func() string { return c.model },
		})
	}
	steps = append(steps, harness.Step{
		Command: harness.Command{Name: "prompt", Payload: map[string]any{"text": spec.Text}},
		Prompt:  true,
	})
	return steps
}

func (c *codec) checkResume() error {
	if c.markerErr != nil {
		return fmt.Errorf("claude conversation session was lost: invalid resume record: %w", c.markerErr)
	}
	if c.hasExpected {
		if !c.validated {
			h, info := c.seededHash, c.seededInfo
			c.seededHash, c.seededInfo = nil, nil
			if h != nil && info != nil {
				current, err := os.Stat(c.expected.SessionFile)
				if err != nil || !os.SameFile(info, current) || info.Size() != current.Size() || !info.ModTime().Equal(current.ModTime()) {
					h = nil
				}
			}
			if h == nil || info == nil {
				var err error
				h, info, err = harness.ValidateResumePrefix(c.expected)
				if err != nil {
					return fmt.Errorf("claude conversation session was lost: %w", err)
				}
			}
			c.tracker.Seed(c.expected, h, info)
			c.validated = true
		}
		c.sessionFile = c.expected.SessionFile
	} else {
		harmless, err := unrecordedNativeSession(c.configDir, c.sessionID)
		if err != nil {
			return fmt.Errorf("claude conversation session was lost: %w", err)
		}
		for _, path := range harmless {
			_ = os.Remove(path)
		}
	}
	return nil
}

func (c *codec) checkpoint() error {
	sessionFile := c.sessionFile
	if sessionFile == "" && c.configDir != "" {
		matches, findErr := nativeSessionFiles(c.configDir, c.sessionID)
		if findErr != nil {
			return findErr
		}
		if len(matches) > 0 {
			sessionFile = matches[len(matches)-1]
			c.sessionFile = sessionFile
		}
	}
	marker, persisted, err := c.tracker.Checkpoint(c.markerPath, sessionFile)
	if err != nil {
		return err
	}
	if persisted {
		c.expected = marker
		c.hasExpected = true
		c.validated = true
		if c.sessionFile == "" {
			c.sessionFile = marker.SessionFile
		}
	}
	return nil
}

func (*codec) CancelSequence() []harness.Command {
	return []harness.Command{{Name: "interrupt"}}
}

func (*codec) SteerCommand(string) (harness.Command, bool) {
	return harness.Command{}, false
}

func (c *codec) Encode(id string, command harness.Command) ([]byte, error) {
	var raw []byte
	var err error
	switch command.Name {
	case "initialize", "list_models", "set_model", "interrupt":
		request := map[string]any{"subtype": command.Name}
		if payload, ok := command.Payload.(map[string]any); ok {
			for key, value := range payload {
				request[key] = value
			}
		}
		raw, err = json.Marshal(map[string]any{
			"type":       "control_request",
			"request_id": id,
			"request":    request,
		})
	case "prompt":
		text, _ := command.Payload.(map[string]any)["text"].(string)
		c.promptID = id
		raw, err = json.Marshal(map[string]any{
			"type": "user",
			"message": map[string]any{
				"role":    "user",
				"content": []map[string]any{{"type": "text", "text": text}},
			},
			"uuid": id,
		})
	default:
		return nil, fmt.Errorf("claude does not know command %q", command.Name)
	}
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func (c *codec) Decode(line []byte) (harness.Decoded, error) {
	var wire struct {
		Type      string          `json:"type"`
		Response  json.RawMessage `json:"response"`
		RequestID string          `json:"request_id"`
	}
	if err := json.Unmarshal(line, &wire); err != nil {
		return harness.Decoded{}, err
	}
	if wire.Type == "control_response" {
		var envelope struct {
			Subtype   string          `json:"subtype"`
			RequestID string          `json:"request_id"`
			ErrorCode string          `json:"error_code"`
			Response  json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal(wire.Response, &envelope); err != nil {
			return harness.Decoded{}, err
		}
		if envelope.Subtype != "success" {
			reason := "claude rejected a control request"
			if envelope.ErrorCode != "" {
				reason = "claude rejected a control request: " + envelope.ErrorCode
			}
			return harness.Decoded{Response: &harness.Response{ID: envelope.RequestID, Error: reason}}, nil
		}
		var payload any
		if len(envelope.Response) > 0 {
			if err := json.Unmarshal(envelope.Response, &payload); err != nil {
				return harness.Decoded{}, err
			}
		}
		return harness.Decoded{Response: &harness.Response{ID: envelope.RequestID, Payload: payload}}, nil
	}
	if c.decode == nil {
		c.decode = &streamDecoder{outcome: &c.outcome, hasTools: c.hasTools, configDir: c.configDir, sessionID: c.sessionID, markerPath: c.markerPath, tracker: &c.tracker, checkpoint: c.checkpoint}
	}
	decoded, err := c.decode.decodeLine(line)
	if err == nil && decoded.Response == nil {
		decoded.Outcome = &c.outcome
	}
	return decoded, err
}
