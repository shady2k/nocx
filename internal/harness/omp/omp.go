// Package omp connects the harness to omp's RPC mode under ADR-bh7gzj3p.
//
// omp runs without --no-extensions so providers registered by user-installed
// extension packages stay available. A per-incarnation shim extension package
// restricts active tools to the conversation's deterministic MCP server prefix
// and enforces a fail-closed tool_call gate. Tool names are normalized one way
// from mcp__<unique>_<tool> to mcp__nocx__<tool> when decoding RPC events.
//
// A private resume record checkpoints the native JSONL session, mirroring pi's
// prefix SHA-256 policy so a stale, invalid, or missing record for a nonempty
// native session fails explicitly as lost instead of resuming silently.
package omp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/proc"
)

// Connector exposes omp catalogue, readiness, and session execution.
type Connector struct {
	dataDir         string
	env             []string
	manager         *harness.SessionManager
	readEnvironment func(context.Context) ([]string, string, error)

	mu           sync.Mutex
	probeContext context.Context
	cancelProbes context.CancelFunc
	probes       sync.WaitGroup
	generation   *probeGeneration
	warmStarted  bool
}

func (*Connector) Facts() harness.Facts {
	return harness.Facts{
		ToolBoundary:              harness.NocxToolsOnly,
		ContinuesConversationByID: true,
		ReportsAnsweringModel:     true,
		// omp has no clear_queue command; mid-turn messages stay queued on the
		// nocx side as the conversation's next question (ADR-bh7gzj3p).
		Steering: harness.QueuesNextQuestion,
	}
}

// Readiness reports whether omp's default model can run.
func (c *Connector) Readiness(ctx context.Context) harness.Readiness {
	return c.ReadinessForModel(ctx, "")
}

type boundedOutput struct{ bytes.Buffer }

func (w *boundedOutput) Write(p []byte) (int, error) {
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
	return c.manager.Run(context.WithValue(ctx, probeGenerationKey{}, c.currentGeneration()), spec)
}

func (c *Connector) Close(ctx context.Context) error {
	c.mu.Lock()
	c.cancelProbes()
	c.mu.Unlock()
	err := c.manager.Close(ctx)
	c.probes.Wait()
	return err
}

func (c *Connector) CloseConversation(ctx context.Context, id string) error {
	return c.manager.CloseConversation(ctx, id)
}

// Models asks omp for the models its configured providers and packages offer.
func (c *Connector) Models(ctx context.Context) ([]harness.Model, error) {
	models, _, err := c.catalog(ctx)
	if err != nil {
		return nil, err
	}
	return slices.Clone(models), nil
}

func catalogueDefault(models []harness.Model, selected string) string {
	if selected == "" && len(models) > 0 {
		return models[0].ID
	}
	return selected
}

const readinessTimeout = 30 * time.Second

func queryCatalog(ctx context.Context, setup probeEnvironment) ([]harness.Model, string, error) {
	var models []harness.Model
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
			return fmt.Errorf("omp catalogue: %s", r.Error)
		}
		if r.Command == "get_available_models" {
			gotModels = true
			for _, m := range r.Data.Models {
				models = append(models, harness.Model{ID: m.Provider + "/" + m.ID, Name: m.Name})
			}
		} else {
			gotState = true
			if m := r.Data.Model; m != nil {
				selected = m.Provider + "/" + m.ID
			}
		}
		return nil
	}
	daemonDir, err := os.MkdirTemp("", "nocx-omp-cat-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(daemonDir) }()
	// Run without --no-extensions so providers from installed extension
	// packages appear in the catalogue; PI_AUTO_QA=0 suppresses Auto-QA and
	// --only-mcp prevents ambient MCP servers from launching during discovery.
	cmd := exec.CommandContext(ctx, setup.executable, "--mode", "rpc", "--no-session", "--tools", "", "--only-mcp", "nocx_catalogue_none") //nolint:gosec // resolved omp executable, direct argv
	cmd.Env, cmd.Dir = setEnvOverride(slices.Clone(setup.env), "OMP_DAEMON_DIR="+daemonDir), setup.dir
	proc.InOwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroupImmediately(cmd) }
	cmd.WaitDelay = time.Second
	var stderr boundedOutput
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
		stderrText := strings.TrimSpace(stderr.String())
		// omp 19.7.0 exits non-zero before entering the RPC loop when no
		// provider or default model is configured. That is an empty catalogue
		// (NotConfigured), not a broken transport.
		if strings.Contains(stderrText, "No default model selected") {
			return nil, "", nil
		}
		return nil, "", fmt.Errorf("omp catalogue ended before both responses: %w (%s)", errors.Join(waitErr, errors.New("incomplete catalogue")), stderrText)
	}
	return models, selected, nil
}
