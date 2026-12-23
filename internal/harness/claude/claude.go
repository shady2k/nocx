// Package claude connects the harness to Claude Code's stream-json mode.
//
// Each conversation runs one Claude Code process through the shared session
// actor. The connector launches the CLI with a private MCP configuration that
// carries only nocx's bridge command and environment, disables ambient
// settings and built-in tools, and resumes a conversation by its deterministic
// session UUID after cancellation or restart.
package claude

import (
	"context"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/harness"
)

// Connector exposes Claude Code catalogue, readiness, and session execution.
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
		ToolBoundary:              harness.NocxToolsOnly,
		ContinuesConversationByID: true,
		ReportsAnsweringModel:     true,
		// Claude queues a second user message and does not deliver it to the
		// running turn; priority:"now" aborts rather than steers.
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
	models := make([]harness.Model, 0, len(snapshot.models))
	for _, model := range snapshot.models {
		models = append(models, model.catalogue())
	}
	return models, nil
}

const readinessTimeout = 30 * time.Second
