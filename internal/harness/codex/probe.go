package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shady2k/nocx/internal/agentapproval"
	"github.com/shady2k/nocx/internal/agentdetect"
	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/shellenv"
)

type probeGenerationKey struct{}

type probeGeneration struct {
	environment harness.ProbeSlot[probeEnvironment]
	catalogue   harness.ProbeSlot[probeSnapshot]
}

type probeEnvironment struct {
	env        []string
	dir        string
	executable string
	managed    string
}

type probeSnapshot struct {
	loggedIn bool
	models   []codexModel
}

type codexModel struct {
	ID          string `json:"id"`
	Model       string `json:"model"`
	DisplayName string `json:"displayName"`
	Hidden      bool   `json:"hidden"`
	IsDefault   bool   `json:"isDefault"`
}

func (m codexModel) id() string {
	if m.Model != "" {
		return m.Model
	}
	return m.ID
}

func (m codexModel) catalogue() harness.Model {
	name := m.DisplayName
	if name == "" {
		name = m.id()
	}
	return harness.Model{ID: m.id(), Name: name}
}

func (m codexModel) offers(identifier string) bool {
	if identifier == "" {
		return false
	}
	return m.ID == identifier || m.Model == identifier
}

func readProbe[T any](ctx context.Context, c *Connector, slot *harness.ProbeSlot[T], cacheable func(T) bool, load func(context.Context) (T, error)) (T, bool, error) {
	return harness.ReadProbe(ctx, c.probes, slot, cacheable, load)
}

func newProbeGeneration() *probeGeneration {
	return &probeGeneration{}
}

func (c *Connector) currentGeneration() *probeGeneration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

func (c *Connector) InvalidateCatalogue() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation = newProbeGeneration()
}

func (c *Connector) replaceGeneration(gen *probeGeneration) *probeGeneration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation == gen {
		c.generation = newProbeGeneration()
	}
	return c.generation
}

func (c *Connector) InvalidateModelAuth(chosen string) {
	_ = chosen
	c.mu.Lock()
	defer c.mu.Unlock()
	harness.ResetProbe(c.probes, &c.generation.catalogue)
}

func environmentSource(base harness.Base) func(context.Context) ([]string, string, error) {
	if base.Environment == nil {
		return (agentdetect.LoginShell{}).Environment
	}
	return func(ctx context.Context) ([]string, string, error) {
		env, err := base.Environment(ctx)
		if err != nil {
			return nil, "", err
		}
		dir, err := os.Getwd()
		return env, dir, err
	}
}

var (
	errCodexNotInstalled       = errors.New("Install Codex to use this agent.")
	errCodexUnsupportedVersion = errors.New("unsupported Codex version")
)

const supportedCodexVersion = "0.180.0"

func setEnvOverride(env []string, entry string) []string {
	key, _, _ := strings.Cut(entry, "=")
	env = slices.DeleteFunc(env, func(value string) bool {
		return strings.HasPrefix(value, key+"=")
	})
	return append(env, entry)
}

func (c *Connector) probeEnvironment(ctx context.Context, gen *probeGeneration) (probeEnvironment, error) {
	setup, _, err := readProbe(ctx, c, &gen.environment, nil, func(ctx context.Context) (probeEnvironment, error) {
		env, dir, err := c.readEnvironment(ctx)
		if err != nil {
			return probeEnvironment{}, fmt.Errorf("codex could not be checked: %w", err)
		}
		env = slices.Clone(env)
		for _, override := range c.env {
			env = setEnvOverride(env, override)
		}
		path, ok := shellenv.Path(env)
		if !ok {
			return probeEnvironment{}, errors.New("codex could not be checked: the login shell did not provide a PATH")
		}
		executable, err := agentapproval.LookupExecutableInPath("codex", path, dir)
		if err != nil {
			return probeEnvironment{}, errCodexNotInstalled
		}
		managed, err := c.prepareManagedHome(env)
		if err != nil {
			return probeEnvironment{}, fmt.Errorf("codex could not be checked: %w", err)
		}
		env = setEnvOverride(env, "CODEX_HOME="+managed)
		env = setEnvOverride(env, "DISABLE_AUTOUPDATER=1")
		setup := probeEnvironment{env: env, dir: dir, executable: executable, managed: managed}
		if err = probeVersion(ctx, setup); err != nil {
			return probeEnvironment{}, err
		}
		return setup, nil
	})
	return setup, err
}

func (c *Connector) generationFor(ctx context.Context) *probeGeneration {
	if gen, ok := ctx.Value(probeGenerationKey{}).(*probeGeneration); ok {
		return gen
	}
	return c.currentGeneration()
}

func (c *Connector) sessionEnvironment(ctx context.Context) ([]string, error) {
	setup, err := c.probeEnvironment(ctx, c.generationFor(ctx))
	return slices.Clone(setup.env), err
}

func (c *Connector) catalog(ctx context.Context) (probeSnapshot, error) {
	snapshot, _, err := c.catalogSnapshot(ctx, c.generationFor(ctx))
	return snapshot, err
}

func (c *Connector) catalogSnapshot(ctx context.Context, gen *probeGeneration) (probeSnapshot, bool, error) {
	return readProbe(ctx, c, &gen.catalogue, func(value probeSnapshot) bool {
		return value.loggedIn && value.servesDefault()
	}, func(ctx context.Context) (probeSnapshot, error) {
		setup, err := c.probeEnvironment(ctx, gen)
		if err != nil {
			return probeSnapshot{}, err
		}
		snapshot, err := querySnapshot(ctx, setup)
		if err != nil {
			return probeSnapshot{}, fmt.Errorf("codex's models could not be checked: %w", err)
		}
		return snapshot, nil
	})
}

func (c *Connector) Readiness(ctx context.Context) harness.Readiness {
	return c.ReadinessForModel(ctx, "")
}

func (c *Connector) ReadinessForModel(ctx context.Context, chosen string) harness.Readiness {
	ready, _ := c.CheckModel(ctx, chosen)
	return ready
}

func (c *Connector) Snapshot(ctx context.Context) harness.CatalogueSnapshot {
	snapshot, ready, _ := c.observe(ctx, "")
	return harness.CatalogueSnapshot{Readiness: ready, Models: catalogueModels(snapshot.models)}
}

func (c *Connector) CheckModel(ctx context.Context, chosen string) (harness.Readiness, error) {
	_, ready, err := c.observe(ctx, chosen)
	return ready, err
}

func (c *Connector) observe(ctx context.Context, chosen string) (probeSnapshot, harness.Readiness, error) {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	gen := c.currentGeneration()
	snapshot, cached, err := c.catalogSnapshot(ctx, gen)
	if err == nil && chosen != "" && cached && !snapshot.offers(chosen) {
		gen = c.replaceGeneration(gen)
		snapshot, _, err = c.catalogSnapshot(ctx, gen)
	}
	ready, checkErr := snapshotVerdict(snapshot, err, chosen)
	if err == nil && chosen == "" && !snapshot.servesDefault() {
		c.replaceGeneration(gen)
	}
	return snapshot, ready, checkErr
}

func snapshotVerdict(snapshot probeSnapshot, err error, requested string) (harness.Readiness, error) {
	switch {
	case errors.Is(err, errCodexNotInstalled):
		return harness.Readiness{State: harness.NotInstalled, Message: fmt.Sprint(err)}, nil
	case err != nil:
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint(err)}, nil
	case !snapshot.loggedIn:
		return harness.Readiness{State: harness.NotConfigured, Message: "Sign in to Codex with codex login, then check again."}, nil
	case len(snapshot.models) == 0:
		return harness.Readiness{State: harness.NotConfigured, Message: "Codex reports no models."}, nil
	}
	chosen := requested
	if chosen == "" {
		chosen = snapshot.defaultModel()
	}
	if !snapshot.offers(chosen) {
		ready := harness.Readiness{State: harness.NotConfigured, Message: "The selected model is not in Codex's catalogue: " + chosen}
		if requested == "" {
			return ready, nil
		}
		return ready, harness.ErrModelNotOffered
	}
	return harness.Readiness{State: harness.Ready, Message: "Codex is ready to answer."}, nil
}

func (s probeSnapshot) offers(model string) bool {
	return slices.ContainsFunc(s.models, func(m codexModel) bool { return m.offers(model) })
}

func (s probeSnapshot) servesDefault() bool {
	if len(s.models) == 0 {
		return false
	}
	return s.offers(s.defaultModel())
}

func (s probeSnapshot) defaultModel() string {
	for _, model := range s.models {
		if model.IsDefault {
			return model.id()
		}
	}
	if len(s.models) > 0 {
		return s.models[0].id()
	}
	return ""
}

func (c *Connector) Warm(chosen string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.warmStarted {
		return
	}
	if !c.probes.Go(func() { _, _ = c.CheckModel(context.Background(), chosen) }) {
		return
	}
	c.warmStarted = true
}

func (c *Connector) TurnFailed(ctx context.Context, reason string, early bool) {
	if !early && !isAuthFailure(reason) {
		return
	}
	gen, ok := ctx.Value(probeGenerationKey{}).(*probeGeneration)
	if !ok {
		gen = c.currentGeneration()
	}
	c.replaceGeneration(gen)
}

func isAuthFailure(reason string) bool {
	reason = strings.ToLower(reason)
	return strings.Contains(reason, "authentication") ||
		strings.Contains(reason, "401") ||
		strings.Contains(reason, "invalid_api_key") ||
		strings.Contains(reason, "unauthorized") ||
		strings.Contains(reason, "no api key")
}

type boundedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.limit == 0 {
		b.limit = 16 << 10
	}
	remaining := b.limit - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.Buffer.Write(p[:remaining])
		} else {
			_, _ = b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

func probeVersion(ctx context.Context, setup probeEnvironment) error {
	cmd := exec.CommandContext(ctx, setup.executable, "--version") //nolint:gosec // resolved Codex executable, direct argv
	cmd.Env, cmd.Dir = setup.env, setup.dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("codex --version failed: %w", err)
	}
	version := ""
	lastLine := ""
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lastLine = line
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "codex-cli" {
			version = fields[1]
		}
	}
	if version == "" {
		return fmt.Errorf("%w: %q (nocx requires codex-cli %s)", errCodexUnsupportedVersion, lastLine, supportedCodexVersion)
	}
	if version != supportedCodexVersion {
		return fmt.Errorf("%w: codex-cli %s (nocx requires %s)", errCodexUnsupportedVersion, version, supportedCodexVersion)
	}
	return nil
}

func querySnapshot(ctx context.Context, setup probeEnvironment) (probeSnapshot, error) {
	cmd := exec.CommandContext(ctx, setup.executable, serverArgs()...) //nolint:gosec // resolved Codex executable, direct argv
	cmd.Env, cmd.Dir = setup.env, setup.dir
	proc.InOwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroupImmediately(cmd) }
	cmd.WaitDelay = time.Second
	var stderr boundedBuffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return probeSnapshot{}, err
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return probeSnapshot{}, err
	}
	if err = cmd.Start(); err != nil {
		return probeSnapshot{}, err
	}
	defer func() {
		_ = stdin.Close()
		_ = proc.KillGroupImmediately(cmd)
		_ = cmd.Wait()
	}()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	nextID := 0
	writeRequest := func(method string, params any) (string, error) {
		nextID++
		id := fmt.Sprintf("nocx-probe-%d", nextID)
		frame := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			frame["params"] = params
		}
		raw, marshalErr := json.Marshal(frame)
		if marshalErr != nil {
			return "", marshalErr
		}
		_, writeErr := stdin.Write(append(raw, '\n'))
		return id, writeErr
	}
	writeNotification := func(method string) error {
		raw, marshalErr := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
		if marshalErr != nil {
			return marshalErr
		}
		_, writeErr := stdin.Write(append(raw, '\n'))
		return writeErr
	}
	readResult := func(wantID string) (json.RawMessage, error) {
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			var envelope struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err = json.Unmarshal(line, &envelope); err != nil {
				return nil, err
			}
			if envelope.Method != "" {
				if len(envelope.ID) > 0 && string(envelope.ID) != "null" {
					refusal, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0", "id": envelope.ID,
						"error": map[string]any{"code": -32601, "message": "nocx readiness refuses server requests"},
					})
					_, _ = stdin.Write(append(refusal, '\n'))
				}
				continue
			}
			id := strings.Trim(string(envelope.ID), "\"")
			if id != wantID {
				continue
			}
			if envelope.Error != nil {
				return nil, fmt.Errorf("codex %s failed: %s", wantID, envelope.Error.Message)
			}
			return envelope.Result, nil
		}
		if err = scanner.Err(); err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("codex app-server ended before answering %s: %.300s", wantID, stderr.String())
	}
	id, err := writeRequest("initialize", map[string]any{"clientInfo": map[string]any{"name": "nocx", "version": "0.11.0"}})
	if err != nil {
		return probeSnapshot{}, err
	}
	if _, err = readResult(id); err != nil {
		return probeSnapshot{}, err
	}
	if err = writeNotification("initialized"); err != nil {
		return probeSnapshot{}, err
	}
	id, err = writeRequest("account/read", map[string]any{"refreshToken": false})
	if err != nil {
		return probeSnapshot{}, err
	}
	accountRaw, err := readResult(id)
	if err != nil {
		return probeSnapshot{}, err
	}
	var account struct {
		Account            any  `json:"account"`
		RequiresOpenaiAuth bool `json:"requiresOpenaiAuth"`
	}
	if err = json.Unmarshal(accountRaw, &account); err != nil {
		return probeSnapshot{}, err
	}
	snapshot := probeSnapshot{loggedIn: account.Account != nil || !account.RequiresOpenaiAuth}
	cursor := any(nil)
	for page := 0; page < 100; page++ {
		params := map[string]any{"includeHidden": false}
		if cursor != nil {
			params["cursor"] = cursor
		}
		id, err = writeRequest("model/list", params)
		if err != nil {
			return probeSnapshot{}, err
		}
		listRaw, listErr := readResult(id)
		if listErr != nil {
			return probeSnapshot{}, listErr
		}
		var pageData struct {
			Data       []codexModel `json:"data"`
			NextCursor any          `json:"nextCursor"`
		}
		if err = json.Unmarshal(listRaw, &pageData); err != nil {
			return probeSnapshot{}, err
		}
		for _, model := range pageData.Data {
			if model.Hidden {
				continue
			}
			snapshot.models = append(snapshot.models, model)
		}
		if pageData.NextCursor == nil {
			break
		}
		if next, ok := pageData.NextCursor.(string); ok && next == "" {
			break
		}
		cursor = pageData.NextCursor
	}
	return snapshot, nil
}

// serverArgs is the one app-server invocation: private home and no ambient
// extension surfaces, with Codex built-ins remaining present by design
// (ToolBoundary NocxToolsByInstruction).
func serverArgs() []string {
	return []string{
		"app-server",
		"--listen", "stdio://",
		"--disable", "shell_tool",
		"--disable", "view_image",
		"--disable", "goals",
		"--disable", "multi_agent",
		"--disable", "multi_agent_v2",
		"--disable", "deferred_executor",
		"--disable", "hooks",
		"--disable", "plugins",
		"--disable", "apps",
		"--disable", "browser_use",
		"--disable", "computer_use",
		"--disable", "memories",
		"--disable", "tool_suggest",
		"--disable", "remote_plugin",
		"-c", "agents.enabled=false",
		"-c", "tools.experimental_request_user_input.enabled=false",
		"-c", "mcp_servers={}",
		"-c", "hooks={}",
		"-c", "plugins={}",
		"-c", "skills={include_instructions=false}",
		"-c", `instructions=""`,
		"-c", `developer_instructions=""`,
		"-c", "project_doc_max_bytes=0",
		"-c", `web_search="disabled"`,
		"-c", `approval_policy="never"`,
		"-c", `sandbox_mode="read-only"`,
	}
}

func managedHomeFor(dataDir string) (string, error) {
	root, err := filepath.Abs(filepath.Join(dataDir, "codex"))
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "home"), nil
}
