package codex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shady2k/nocx/internal/harness"
)

type launchMeta struct {
	Workspace      string `json:"workspace"`
	ManagedHome    string `json:"managedHome"`
	WrapperPath    string `json:"wrapperPath,omitempty"`
	HasTools       bool   `json:"hasTools"`
	Model          string `json:"model,omitempty"`
	RequestedModel string `json:"requestedModel,omitempty"`
	ResumeThreadID string `json:"resumeThreadId,omitempty"`
	ResumePath     string `json:"resumePath"`
	RunnerPath     string `json:"runnerPath"`
}

type launchRecord struct {
	meta launchMeta
}

type resumeRecord struct {
	ThreadID string `json:"threadId"`
	Path     string `json:"path,omitempty"`
}

func (c *Connector) rememberLaunch(key string, record launchRecord) {
	c.launchMu.Lock()
	defer c.launchMu.Unlock()
	if c.launches == nil {
		c.launches = make(map[string]launchRecord)
	}
	c.launches[key] = record
}

func (c *Connector) takeLaunch(key string) (launchRecord, bool) {
	c.launchMu.Lock()
	defer c.launchMu.Unlock()
	record, ok := c.launches[key]
	delete(c.launches, key)
	return record, ok
}

func (c *Connector) forgetLaunch(key string, record launchRecord) {
	c.launchMu.Lock()
	defer c.launchMu.Unlock()
	if current, ok := c.launches[key]; ok && current.meta.RunnerPath == record.meta.RunnerPath {
		delete(c.launches, key)
	}
}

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

func writeResumeRecord(path string, record resumeRecord) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".resume-*.json")
	if err != nil {
		return err
	}
	name := temp.Name()
	_, writeErr := temp.Write(raw)
	syncErr := temp.Sync()
	closeErr := temp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func readResumeRecord(path string) (resumeRecord, bool, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // connector-owned conversation metadata
	if errors.Is(err, os.ErrNotExist) {
		return resumeRecord{}, false, nil
	}
	if err != nil {
		return resumeRecord{}, false, err
	}
	var record resumeRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return resumeRecord{}, false, fmt.Errorf("invalid resume record: %w", err)
	}
	if strings.TrimSpace(record.ThreadID) == "" {
		return resumeRecord{}, false, errors.New("invalid resume record: missing thread id")
	}
	return record, true, nil
}

// Start describes one incarnation. The actor alone owns its lifetime.
func (c *Connector) Start(ctx context.Context, spec harness.TurnSpec) (harness.Launch, error) {
	root, err := filepath.Abs(filepath.Join(c.dataDir, "codex"))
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
	workspace := filepath.Join(root, "workspaces", key)
	if err = os.MkdirAll(workspace, 0o700); err != nil {
		return harness.Launch{}, err
	}
	resumePath := filepath.Join(root, "resume", key+".json")
	resume, hasResume, err := readResumeRecord(resumePath)
	if err != nil {
		return harness.Launch{}, fmt.Errorf("codex conversation session was lost: %w", err)
	}
	requestedModel := spec.Model
	model := ""
	if requestedModel != "" {
		snapshot, probeErr := c.catalog(ctx)
		if probeErr != nil {
			return harness.Launch{}, fmt.Errorf("validate codex's model: %w", probeErr)
		}
		for _, candidate := range snapshot.models {
			if candidate.offers(requestedModel) {
				model = candidate.id()
				break
			}
		}
		if model == "" {
			return harness.Launch{}, fmt.Errorf("%w: %s", harness.ErrModelNotOffered, requestedModel)
		}
	}
	if err = ctx.Err(); err != nil {
		return harness.Launch{}, err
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
	runnerPath := filepath.Join(privateDir, "run.sh")
	if err = writeRunner(runnerPath, executable); err != nil {
		_ = config.Close()
		return harness.Launch{}, err
	}
	wrapperPath := ""
	if len(spec.Tools.Command) > 0 {
		wrapperPath = filepath.Join(privateDir, "mcp.sh")
		if err = writeBridgeWrapper(wrapperPath, spec.Tools.Command, spec.Tools.Env); err != nil {
			_ = config.Close()
			return harness.Launch{}, err
		}
	}
	meta := launchMeta{
		Workspace:      workspace,
		ManagedHome:    setup.managed,
		WrapperPath:    wrapperPath,
		HasTools:       len(spec.Tools.Command) > 0,
		Model:          model,
		RequestedModel: requestedModel,
		ResumePath:     resumePath,
		RunnerPath:     runnerPath,
	}
	if hasResume {
		meta.ResumeThreadID = resume.ThreadID
	}
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		_ = config.Close()
		return harness.Launch{}, err
	}
	if _, err = config.Write(rawMeta); err != nil {
		_ = config.Close()
		return harness.Launch{}, err
	}
	if err = config.Close(); err != nil {
		return harness.Launch{}, err
	}
	argv := append([]string{runnerPath}, serverArgs()...)
	launch := harness.Launch{
		Argv: argv,
		Dir:  workspace,
		Env: []string{
			"CODEX_HOME=" + setup.managed,
			"DISABLE_AUTOUPDATER=1",
		},
		Cleanup: func() error {
			var errs []error
			if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			if err := os.RemoveAll(privateDir); err != nil {
				errs = append(errs, err)
			}
			c.forgetLaunch(runnerPath, launchRecord{meta: launchMeta{RunnerPath: runnerPath}})
			return errors.Join(errs...)
		},
	}
	_ = env
	ready = true
	c.rememberLaunch(runnerPath, launchRecord{meta: meta})
	return launch, nil
}

func (c *Connector) NewCodec(info harness.SessionInfo, launch harness.Launch) harness.Codec {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(info.ConversationID)))
	record, hasRecord := c.takeLaunchKey(launch)
	if !hasRecord {
		record = launchRecord{meta: launchMeta{
			Workspace:   launch.Dir,
			ResumePath:  filepath.Join(c.dataDir, "codex", "resume", key+".json"),
			ManagedHome: envValue(launch.Env, "CODEX_HOME"),
		}}
	}
	meta := record.meta
	codec := &codec{
		managedHome:    meta.ManagedHome,
		workspaceDir:   meta.Workspace,
		wrapperPath:    meta.WrapperPath,
		hasTools:       meta.HasTools,
		model:          meta.Model,
		modelRequested: meta.RequestedModel,
		resumeThreadID: meta.ResumeThreadID,
		resumePath:     meta.ResumePath,
		openTools:      make(map[string]string),
		deltaSeen:      make(map[string]bool),
	}
	codec.outcome.Model = codec.model
	return codec
}

func (c *Connector) takeLaunchKey(launch harness.Launch) (launchRecord, bool) {
	if len(launch.Argv) == 0 {
		return launchRecord{}, false
	}
	return c.takeLaunch(launch.Argv[0])
}

func envValue(env []string, key string) string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			return v
		}
	}
	return ""
}

type codec struct {
	managedHome    string
	workspaceDir   string
	wrapperPath    string
	hasTools       bool
	model          string
	modelRequested string
	resumeThreadID string
	resumePath     string

	systemPrompt    string
	promptText      string
	threadID        string
	initializedSent bool
	resuming        bool
	awaitingThread  bool
	threadResolved  bool
	promptSent      bool
	currentTurnID   string
	terminal        bool
	mcpStartupError string
	lastError       string
	outcome         harness.Outcome
	openTools       map[string]string
	deltaSeen       map[string]bool
}

func (c *codec) Setup() []harness.Step {
	return []harness.Step{
		{
			Command: harness.Command{Name: "initialize"},
			Check: func(payload any) error {
				raw, err := json.Marshal(payload)
				if err != nil {
					return err
				}
				var initialized struct {
					UserAgent string `json:"userAgent"`
					CodexHome string `json:"codexHome"`
				}
				if err = json.Unmarshal(raw, &initialized); err != nil {
					return fmt.Errorf("codex initialize returned an unexpected shape: %w", err)
				}
				if initialized.UserAgent == "" {
					return errors.New("codex initialize returned no user agent")
				}
				if !strings.Contains(initialized.UserAgent, supportedCodexVersion) {
					return fmt.Errorf("%w: codex app-server reported %q", errCodexUnsupportedVersion, initialized.UserAgent)
				}
				if initialized.CodexHome != "" && filepath.Clean(initialized.CodexHome) != filepath.Clean(c.managedHome) {
					return fmt.Errorf("codex used an unexpected home %q", initialized.CodexHome)
				}
				return nil
			},
		},
		{
			Command: harness.Command{Name: "thread"},
			Check: func(payload any) error {
				raw, err := json.Marshal(payload)
				if err != nil {
					return err
				}
				var response struct {
					Thread struct {
						ID    string `json:"id"`
						Model string `json:"model"`
						Path  string `json:"path"`
					} `json:"thread"`
				}
				if err = json.Unmarshal(raw, &response); err != nil {
					return fmt.Errorf("codex thread setup returned an unexpected shape: %w", err)
				}
				thread := response.Thread
				if thread.ID == "" {
					var fallback struct {
						ID    string `json:"id"`
						Model string `json:"model"`
						Path  string `json:"path"`
					}
					if json.Unmarshal(raw, &fallback) == nil && fallback.ID != "" {
						thread.ID, thread.Model, thread.Path = fallback.ID, fallback.Model, fallback.Path
					}
				}
				if thread.ID == "" {
					return errors.New("codex returned no thread id")
				}
				if c.resuming && c.resumeThreadID != "" && thread.ID != c.resumeThreadID {
					return fmt.Errorf("codex resumed thread %q instead of %q", thread.ID, c.resumeThreadID)
				}
				c.threadID = thread.ID
				c.threadResolved = true
				c.resuming = false
				c.awaitingThread = false
				if c.modelRequested != "" && thread.Model != "" && thread.Model != c.modelRequested {
					return fmt.Errorf("codex opened model %q, want %q", thread.Model, c.modelRequested)
				}
				if thread.Model != "" {
					c.model = thread.Model
				} else if c.model == "" {
					c.model = c.modelRequested
				}
				c.outcome.Model = c.model
				if err = writeResumeRecord(c.resumePath, resumeRecord{ThreadID: thread.ID, Path: thread.Path}); err != nil {
					return fmt.Errorf("record codex thread: %w", err)
				}
				return nil
			},
			Model: func() string { return c.model },
		},
	}
}

func (c *codec) BeginTurn(spec harness.TurnSpec) []harness.Step {
	c.promptText = spec.Text
	c.systemPrompt = spec.SystemPrompt
	if spec.Model != "" {
		c.modelRequested = spec.Model
	}
	c.promptSent = false
	c.currentTurnID = ""
	c.terminal = false
	c.lastError = ""
	c.outcome = harness.Outcome{Model: c.model}
	c.openTools = make(map[string]string)
	c.deltaSeen = make(map[string]bool)
	barrier := harness.Step{
		Command: harness.Command{Name: "barrier"},
		Barrier: true,
		Check: func(payload any) error {
			raw, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			var response struct {
				Thread struct {
					ID string `json:"id"`
				} `json:"thread"`
			}
			if err = json.Unmarshal(raw, &response); err != nil {
				return fmt.Errorf("codex thread read returned an unexpected shape: %w", err)
			}
			if response.Thread.ID != "" && response.Thread.ID != c.threadID {
				return fmt.Errorf("codex answered for thread %q, want %q", response.Thread.ID, c.threadID)
			}
			return nil
		},
	}
	prompt := harness.Step{
		Command: harness.Command{Name: "prompt"},
		Prompt:  true,
		Check: func(payload any) error {
			raw, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			var response struct {
				Turn struct {
					ID string `json:"id"`
				} `json:"turn"`
			}
			if err = json.Unmarshal(raw, &response); err != nil {
				return fmt.Errorf("codex turn start returned an unexpected shape: %w", err)
			}
			if response.Turn.ID == "" {
				return errors.New("codex returned no turn id")
			}
			if c.currentTurnID == "" {
				c.currentTurnID = response.Turn.ID
			} else if c.currentTurnID != response.Turn.ID {
				return fmt.Errorf("codex started turn %q after reporting %q", response.Turn.ID, c.currentTurnID)
			}
			c.outcome.Model = c.model
			return nil
		},
		Model: func() string { return c.model },
	}
	return []harness.Step{barrier, prompt}
}

func (c *codec) CancelSequence() []harness.Command {
	return []harness.Command{{Name: "interrupt"}}
}

func (c *codec) SteerCommand(text string) (harness.Command, bool) {
	return harness.Command{Name: "steer", Payload: text}, true
}

func codexRequest(id, method string, params any) ([]byte, error) {
	frame := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		frame["params"] = params
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func (c *codec) threadConfig() map[string]any {
	config := map[string]any{
		"project_doc_max_bytes": 0,
		"web_search":            "disabled",
		"skills":                map[string]any{"include_instructions": false},
	}
	servers := map[string]any{}
	if c.hasTools && c.wrapperPath != "" {
		servers["nocx"] = map[string]any{
			"command":                     c.wrapperPath,
			"args":                        []string{},
			"startup_timeout_sec":         30,
			"tool_timeout_sec":            120,
			"default_tools_approval_mode": "approve",
		}
	}
	config["mcp_servers"] = servers
	return config
}

func (c *codec) Encode(id string, command harness.Command) ([]byte, error) {
	switch command.Name {
	case "initialize":
		return codexRequest(id, "initialize", map[string]any{
			"clientInfo": map[string]any{"name": "nocx", "version": "0.11.0"},
		})
	case "thread":
		params := map[string]any{
			"cwd":            c.workspaceDir,
			"approvalPolicy": "never",
			"sandbox":        "read-only",
			"config":         c.threadConfig(),
		}
		method := "thread/start"
		if c.resumeThreadID != "" {
			method = "thread/resume"
			params["threadId"] = c.resumeThreadID
			params["excludeTurns"] = true
			c.resuming = true
		} else {
			if c.systemPrompt != "" {
				params["developerInstructions"] = c.systemPrompt
			}
		}
		if c.modelRequested != "" {
			params["model"] = c.modelRequested
		}
		c.awaitingThread = true
		frame, err := codexRequest(id, method, params)
		if err != nil {
			return nil, err
		}
		if !c.initializedSent {
			c.initializedSent = true
			frame = append([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"initialized\"}\n"), frame...)
		}
		return frame, nil
	case "barrier":
		return codexRequest(id, "thread/read", map[string]any{
			"threadId":     c.threadID,
			"includeTurns": false,
		})
	case "prompt":
		if c.hasTools && c.mcpStartupError != "" {
			return nil, errors.New(c.mcpStartupError)
		}
		c.promptSent = true
		c.currentTurnID = ""
		c.terminal = false
		params := map[string]any{
			"threadId": c.threadID,
			"input":    []map[string]any{{"type": "text", "text": c.promptText}},
		}
		if c.model != "" {
			params["model"] = c.model
		}
		return codexRequest(id, "turn/start", params)
	case "steer":
		text, _ := command.Payload.(string)
		if c.threadID == "" || c.currentTurnID == "" {
			return nil, errors.New("codex has no active turn to steer")
		}
		return codexRequest(id, "turn/steer", map[string]any{
			"threadId":       c.threadID,
			"expectedTurnId": c.currentTurnID,
			"input":          []map[string]any{{"type": "text", "text": text}},
		})
	case "interrupt":
		if c.threadID == "" || c.currentTurnID == "" {
			return nil, errors.New("codex has no active turn to interrupt")
		}
		return codexRequest(id, "turn/interrupt", map[string]any{
			"threadId": c.threadID,
			"turnId":   c.currentTurnID,
		})
	default:
		return nil, fmt.Errorf("codex codec: unknown command %q", command.Name)
	}
}
