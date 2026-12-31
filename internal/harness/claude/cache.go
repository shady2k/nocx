package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/shady2k/nocx/internal/agentapproval"
	"github.com/shady2k/nocx/internal/agentdetect"
	"github.com/shady2k/nocx/internal/harness"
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
}

type probeSnapshot struct {
	loggedIn   bool
	authMethod string
	models     []claudeModel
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

// InvalidateModelAuth retires the cached catalogue while keeping the login
// shell environment snapshot.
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

var errClaudeNotInstalled = errors.New("Install Claude Code to use this agent.")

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
			return probeEnvironment{}, fmt.Errorf("claude could not be checked: %w", err)
		}
		env = slices.Clone(env)
		for _, override := range c.env {
			env = setEnvOverride(env, override)
		}
		env = setEnvOverride(env, "DISABLE_AUTOUPDATER=1")
		env = setEnvOverride(env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
		path, ok := shellenv.Path(env)
		if !ok {
			return probeEnvironment{}, errors.New("claude could not be checked: the login shell did not provide a PATH")
		}
		executable, err := agentapproval.LookupExecutableInPath("claude", path, dir)
		if err != nil {
			return probeEnvironment{}, errClaudeNotInstalled
		}
		setup := probeEnvironment{env: env, dir: dir, executable: executable}
		if err = probeVersion(ctx, setup); err != nil {
			return probeEnvironment{}, fmt.Errorf("claude could not be checked: %w", err)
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
			return probeSnapshot{}, fmt.Errorf("claude's models could not be checked: %w", err)
		}
		return snapshot, nil
	})
}

func (c *Connector) Readiness(ctx context.Context) harness.Readiness {
	return c.ReadinessForModel(ctx, "")
}

// ReadinessForModel is the Settings readiness view of the same model check.
func (c *Connector) ReadinessForModel(ctx context.Context, chosen string) harness.Readiness {
	ready, _ := c.CheckModel(ctx, chosen)
	return ready
}

// Snapshot answers a Settings or popover catalogue row from one RPC run.
func (c *Connector) Snapshot(ctx context.Context) harness.CatalogueSnapshot {
	snapshot, ready, _ := c.observe(ctx, "")
	models := make([]harness.Model, 0, len(snapshot.models))
	for _, model := range snapshot.models {
		models = append(models, model.catalogue())
	}
	return harness.CatalogueSnapshot{Readiness: ready, Models: models}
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
	case errors.Is(err, errClaudeNotInstalled):
		return harness.Readiness{State: harness.NotInstalled, Message: fmt.Sprint(err)}, nil
	case err != nil:
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint(err)}, nil
	case !snapshot.loggedIn:
		return harness.Readiness{State: harness.NotConfigured, Message: "Sign in to Claude Code with claude auth login, then check again."}, nil
	case len(snapshot.models) == 0:
		return harness.Readiness{State: harness.NotConfigured, Message: "Claude Code reports no models."}, nil
	}
	chosen := requested
	if chosen == "" {
		chosen = snapshot.defaultModel()
	}
	if !snapshot.offers(chosen) {
		ready := harness.Readiness{State: harness.NotConfigured, Message: "The selected model is not in Claude Code's catalogue: " + chosen}
		if requested == "" {
			return ready, nil
		}
		return ready, harness.ErrModelNotOffered
	}
	return harness.Readiness{State: harness.Ready, Message: "Claude Code is ready to answer."}, nil
}

func (s probeSnapshot) offers(model string) bool {
	return slices.ContainsFunc(s.models, func(m claudeModel) bool { return m.offers(model) })
}

func (s probeSnapshot) servesDefault() bool {
	if len(s.models) == 0 {
		return false
	}
	return s.offers(s.defaultModel())
}

func (s probeSnapshot) defaultModel() string {
	for _, model := range s.models {
		if model.Value == "default" {
			if model.ResolvedModel != "" {
				return model.ResolvedModel
			}
			return model.Value
		}
	}
	if len(s.models) > 0 {
		if s.models[0].ResolvedModel != "" {
			return s.models[0].ResolvedModel
		}
		return s.models[0].Value
	}
	return ""
}

// Warm starts one background check of the configured choice during app startup.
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

// TurnFailed invalidates the snapshot used by a failed launch or an
// authentication failure.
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
