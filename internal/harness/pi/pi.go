// Package pi connects the harness to pi's documented RPC mode.
//
// A private resume record checkpoints the native JSONL session, not nocx's
// ledger or a second copy of conversation history. It stores the session path,
// byte length and SHA-256 of its persisted prefix, including entry identities.
// It is atomically replaced after each persisted model/tool cycle and at turn
// settlement (success, failure or cancellation). Thus even a failed first turn
// that persisted messages is protected. A crash may leave later appended entries;
// these are allowed, but the next incarnation's get_state barrier requires the
// recorded prefix to remain intact. A stale, invalid or missing record for a
// nonempty native session reports the session as lost, never silently resumed.
// A missing record with no native messages is a new conversation. Recovery does
// not reconstruct history from the ledger or erase an invalid record.
package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/shady2k/nocx/internal/agentapproval"
	"github.com/shady2k/nocx/internal/agentdetect"
	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/shellenv"
)

// Connector exposes pi catalogue and readiness checks.
type Connector struct {
	dataDir       string
	env           []string
	catalogGate   chan struct{}
	cachedModels  []catalogueModel
	cachedDefault string
	catalogUntil  time.Time
	manager       *harness.SessionManager
}

func (*Connector) Facts() harness.Facts {
	return harness.Facts{
		ToolBoundary:              harness.NocxToolsOnly,
		ContinuesConversationByID: true,
		ReportsAnsweringModel:     true,
		// pi's steer is queued and delivered before its next model call.
		Steering: harness.Steers,
	}
}

type environment struct{ overrides []string }

func (e environment) Environment(ctx context.Context) ([]string, string, error) {
	env, dir, err := (agentdetect.LoginShell{}).Environment(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, v := range e.overrides {
		key, _, _ := strings.Cut(v, "=")
		for i := len(env) - 1; i >= 0; i-- {
			if strings.HasPrefix(env[i], key+"=") {
				env = append(env[:i], env[i+1:]...)
			}
		}
		env = append(env, v)
	}
	return env, dir, nil
}

// Readiness reports whether pi's selected/default model can authenticate.
func (c *Connector) Readiness(ctx context.Context) harness.Readiness {
	return c.ReadinessForModel(ctx, "")
}

// ReadinessForModel checks a chosen model, or pi's reported default when empty.
// Settings can check the same selection that a turn will use without changing
// pi's saved configuration.
func (c *Connector) ReadinessForModel(ctx context.Context, chosen string) harness.Readiness {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	env, dir, err := (environment{overrides: c.env}).Environment(ctx)
	if err != nil {
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint("pi could not be checked: ", err)}
	}
	path, ok := shellenv.Path(env)
	if !ok {
		return harness.Readiness{State: harness.NotConfigured, Message: "pi could not be checked: the login shell did not provide a PATH."}
	}
	executable, err := agentapproval.LookupExecutableInPath("pi", path, dir)
	if err != nil {
		return harness.Readiness{State: harness.NotInstalled, Message: "Install pi to use this agent."}
	}
	models, defaultModel, err := c.catalog(ctx)
	if err != nil {
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint("pi's models could not be checked: ", err)}
	}
	if len(models) == 0 {
		return harness.Readiness{State: harness.NotConfigured, Message: "Configure a provider in pi, then check again."}
	}
	if chosen == "" {
		chosen = catalogueDefault(models, defaultModel)
	}
	index := slices.IndexFunc(models, func(m catalogueModel) bool { return m.ID == chosen })
	if index < 0 {
		return harness.Readiness{State: harness.NotConfigured, Message: "The selected model is not in pi's catalogue: " + chosen}
	}

	probe := authProbe{executable: executable, env: env, dir: dir}
	result := probe.check(ctx, "--model", chosen)
	if result.reason == "invalid_state" {
		result = probe.check(ctx, "--provider", models[index].provider)
	}
	// The RPC catalogue loads extensions and lists their available models.
	// The standalone auth command cannot see those providers.
	if result.err == nil || result.reason == "provider_not_found" {
		return harness.Readiness{State: harness.Ready, Message: "pi is ready to answer."}
	}
	return harness.Readiness{State: harness.NotConfigured, Message: result.failureMessage()}
}

type authProbe struct {
	executable string
	env        []string
	dir        string
}

type authResult struct {
	err      error
	reason   string
	sentence string
}

func (p authProbe) check(ctx context.Context, selector, value string) authResult {
	args := []string{"auth", "check", selector, value, "--no-refresh"}
	stdout, stderr, err := p.run(ctx, append(args, "--json"))
	if err != nil && rejectsJSONFlag(stdout+"\n"+stderr) {
		stdout, stderr, err = p.run(ctx, args)
	}
	result := authResult{err: err, sentence: strings.TrimSpace(stdout + "\n" + stderr)}
	var reply struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal([]byte(stdout), &reply) == nil && reply.Status != "" {
		result.reason = reply.Reason
		result.sentence = ""
	}
	if reply.Status == "invalid" && result.reason == "" {
		result.reason = "invalid_credentials"
	}
	return result
}

func rejectsJSONFlag(output string) bool {
	output = strings.ToLower(output)
	return strings.Contains(output, "--json") &&
		(strings.Contains(output, "unknown option") || strings.Contains(output, "unrecognized option") ||
			strings.Contains(output, "unknown argument") || strings.Contains(output, "unexpected argument"))
}

func (p authProbe) run(ctx context.Context, args []string) (string, string, error) {
	cmd := exec.CommandContext(ctx, p.executable, args...) //nolint:gosec // resolved pi executable, direct argv
	cmd.Env, cmd.Dir = p.env, p.dir
	proc.InOwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroupImmediately(cmd) }
	cmd.WaitDelay = time.Second
	var stdout, stderr authOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (r authResult) failureMessage() string {
	switch r.reason {
	case "credentials_not_configured":
		return "Configure credentials for the selected provider in pi, then check again."
	case "expired", "credentials_expired":
		return "pi's credentials have expired."
	}
	sentence := r.sentence
	if sentence == "invalid" || sentence == "not_ready" {
		sentence = ""
	}
	var exit *exec.ExitError
	if errors.As(r.err, &exit) {
		switch exit.ExitCode() {
		case 2:
			if sentence != "" {
				return "pi's credentials are invalid. " + sentence
			}
			return "pi's credentials are invalid."
		case 1:
			if sentence != "" {
				return sentence
			}
			return "pi could not authenticate the selected model."
		}
	}
	return fmt.Sprint("pi could not authenticate: ", r.err)
}

// authOutput bounds the CLI's human-readable diagnostic without blocking its pipes.
type authOutput struct{ bytes.Buffer }

func (w *authOutput) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := 64<<10 - w.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = w.Buffer.Write(p)
	}
	return n, nil
}

// Run submits a turn to its conversation's session actor.
func (c *Connector) Run(ctx context.Context, spec harness.TurnSpec) (harness.Turn, error) {
	return c.manager.Run(ctx, spec)
}
func (c *Connector) Close(ctx context.Context) error { return c.manager.Close(ctx) }
func (c *Connector) CloseConversation(ctx context.Context, id string) error {
	return c.manager.CloseConversation(ctx, id)
}

// Models asks pi for the models its configured providers can run.
func (c *Connector) Models(ctx context.Context) ([]harness.Model, error) {
	models, _, err := c.catalog(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]harness.Model, len(models))
	for i, model := range models {
		result[i] = model.Model
	}
	return result, nil
}

type catalogueModel struct {
	harness.Model
	provider string
}

func catalogueDefault(models []catalogueModel, selected string) string {
	if selected == "" && len(models) > 0 {
		return models[0].ID
	}
	return selected
}

const (
	readinessTimeout   = 10 * time.Second
	catalogCacheWindow = 2 * time.Second
)

// catalog shares successful discovery between Settings readiness and Models.
func (c *Connector) catalog(ctx context.Context) ([]catalogueModel, string, error) {
	select {
	case c.catalogGate <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	defer func() { <-c.catalogGate }()
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if time.Now().Before(c.catalogUntil) {
		return slices.Clone(c.cachedModels), c.cachedDefault, nil
	}
	models, selected, err := c.queryCatalog(ctx)
	if err == nil {
		c.cachedModels = slices.Clone(models)
		c.cachedDefault = selected
		c.catalogUntil = time.Now().Add(catalogCacheWindow)
	}
	return models, selected, err
}

func (c *Connector) queryCatalog(ctx context.Context) ([]catalogueModel, string, error) {
	var models []catalogueModel
	var selected string
	var gotModels, gotState bool
	type model struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Provider string `json:"provider"`
	}
	decode := func(line []byte) error {
		var r struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Success bool   `json:"success"`
			Error   string `json:"error"`
			Data    struct {
				Models []model `json:"models"`
				Model  *model  `json:"model"`
			} `json:"data"`
		}
		if err := json.Unmarshal(line, &r); err != nil {
			return err
		}
		if r.Type != "response" || (r.Command != "get_available_models" && r.Command != "get_state") {
			return nil
		}
		if !r.Success {
			return fmt.Errorf("pi catalogue: %s", r.Error)
		}
		if r.Command == "get_available_models" {
			gotModels = true
			for _, m := range r.Data.Models {
				models = append(models, catalogueModel{
					Model:    harness.Model{ID: m.Provider + "/" + m.ID, Name: m.Name},
					provider: m.Provider,
				})
			}
		} else {
			gotState = true
			if m := r.Data.Model; m != nil {
				selected = m.Provider + "/" + m.ID
			}
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	env, dir, err := (environment{overrides: c.env}).Environment(ctx)
	if err != nil {
		return nil, "", err
	}
	path, _ := shellenv.Path(env)
	executable, err := agentapproval.LookupExecutableInPath("pi", path, dir)
	if err != nil {
		return nil, "", err
	}
	cmd := exec.CommandContext(ctx, executable, "--mode", "rpc", "--no-session") //nolint:gosec // resolved pi executable, direct argv
	cmd.Env, cmd.Dir = env, dir
	proc.InOwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroupImmediately(cmd) }
	cmd.WaitDelay = time.Second
	var stderr authOutput
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err = cmd.Start(); err != nil {
		return nil, "", err
	}
	encoder := json.NewEncoder(stdin)
	for _, command := range []string{"get_available_models", "get_state"} {
		if err = encoder.Encode(map[string]string{"type": command}); err != nil {
			break
		}
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for err == nil && !(gotModels && gotState) && scanner.Scan() {
		err = decode(scanner.Bytes())
	}
	if err == nil {
		err = scanner.Err()
	}
	complete := gotModels && gotState && err == nil
	// Discovery owns no conversation. End its process group even if an extension
	// keeps a pipe open or pi does not exit on stdin EOF.
	_ = stdin.Close()
	_ = proc.KillGroupImmediately(cmd)
	waitErr := cmd.Wait()
	if err != nil {
		return nil, "", err
	}
	if !complete {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", fmt.Errorf("pi catalogue ended before both responses: %w (%s)", errors.Join(waitErr, errors.New("incomplete catalogue")), strings.TrimSpace(stderr.String()))
	}
	return models, selected, nil
}
