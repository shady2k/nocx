// Package codex connects the harness to Codex's app-server over stdio.
//
// Each conversation runs one codex app-server process through the shared
// session actor. The connector launches it in an isolated private CODEX_HOME,
// injects only nocx's bridge as an MCP server, keeps Codex's native prompt and
// appends nocx's instructions once through developerInstructions, refuses every
// server-initiated permission request, and interrupts the active turn through
// app-server's own protocol. A person's message sent while the turn runs is
// queued for the next question rather than steered.
package codex

import (
	"context"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/harness"
)

// Connector exposes Codex catalogue, readiness, and session execution.
type Connector struct {
	dataDir         string
	env             []string
	manager         *harness.SessionManager
	readEnvironment func(context.Context) ([]string, string, error)

	mu          sync.Mutex
	probes      *harness.ProbeRunner
	generation  *probeGeneration
	warmStarted bool

	launchMu sync.Mutex
	launches map[string]launchRecord
}

func (*Connector) Facts() harness.Facts {
	return harness.Facts{
		ToolBoundary:              harness.NocxToolsByInstruction,
		ContinuesConversationByID: true,
		ReportsAnsweringModel:     true,
		// A confirmed turn/steer cannot be proven used or discarded on cancel,
		// so messages wait for the next question instead.
		Steering: harness.QueuesNextQuestion,
	}
}

func (c *Connector) Run(ctx context.Context, spec harness.TurnSpec) (harness.Turn, error) {
	return c.manager.Run(context.WithValue(ctx, probeGenerationKey{}, c.currentGeneration()), spec)
}

func (c *Connector) Close(ctx context.Context) error {
	c.probes.Cancel()
	err := c.manager.Close(ctx)
	c.probes.Wait()
	return err
}

func (c *Connector) CloseConversation(ctx context.Context, id string) error {
	return c.manager.CloseConversation(ctx, id)
}

func (c *Connector) Models(ctx context.Context) ([]harness.Model, error) {
	snapshot, err := c.catalog(ctx)
	if err != nil {
		return nil, err
	}
	return catalogueModels(snapshot.models), nil
}

func catalogueModels(models []codexModel) []harness.Model {
	out := make([]harness.Model, 0, len(models))
	for _, model := range models {
		out = append(out, model.catalogue())
	}
	return out
}

const readinessTimeout = 30 * time.Second
