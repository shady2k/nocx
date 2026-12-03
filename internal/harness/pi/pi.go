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
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/proc"
)

// Connector exposes pi catalogue and readiness checks.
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
		// pi's steer is queued and delivered before its next model call.
		Steering: harness.Steers,
	}
}

// Readiness reports whether pi's selected/default model can authenticate.
func (c *Connector) Readiness(ctx context.Context) harness.Readiness {
	return c.ReadinessForModel(ctx, "")
}

// boundedOutput bounds a diagnostic without blocking the pipes that carry it.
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

// Models asks pi for the models its configured providers can run.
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

const readinessTimeout = 10 * time.Second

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
			return fmt.Errorf("pi catalogue: %s", r.Error)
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
	cmd := exec.CommandContext(ctx, setup.executable, "--mode", "rpc", "--no-session") //nolint:gosec // resolved pi executable, direct argv
	cmd.Env, cmd.Dir = setup.env, setup.dir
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
