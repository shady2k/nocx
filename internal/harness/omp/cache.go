package omp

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
	catalogue   harness.ProbeSlot[probeCatalogue]
}

type probeEnvironment struct {
	env        []string
	dir        string
	executable string
}

type probeCatalogue struct {
	models   []harness.Model
	selected string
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

// InvalidateCatalogue makes the next Settings pass re-read the shell and
// re-discover models from a fresh snapshot.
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

var errOmpNotInstalled = errors.New("Install omp to use this agent.")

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
			return probeEnvironment{}, fmt.Errorf("omp could not be checked: %w", err)
		}
		env = slices.Clone(env)
		for _, override := range c.env {
			env = setEnvOverride(env, override)
		}
		env = setEnvOverride(env, "PI_AUTO_QA=0")
		path, ok := shellenv.Path(env)
		if !ok {
			return probeEnvironment{}, errors.New("omp could not be checked: the login shell did not provide a PATH")
		}
		executable, err := agentapproval.LookupExecutableInPath("omp", path, dir)
		if err != nil {
			return probeEnvironment{}, errOmpNotInstalled
		}
		return probeEnvironment{env: env, dir: dir, executable: executable}, nil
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

func (c *Connector) catalog(ctx context.Context) ([]harness.Model, string, error) {
	snapshot, _, err := c.catalogSnapshot(ctx, c.generationFor(ctx))
	return snapshot.models, snapshot.selected, err
}

func (c *Connector) catalogSnapshot(ctx context.Context, gen *probeGeneration) (probeCatalogue, bool, error) {
	return readProbe(ctx, c, &gen.catalogue, func(value probeCatalogue) bool { return len(value.models) > 0 }, func(ctx context.Context) (probeCatalogue, error) {
		setup, err := c.probeEnvironment(ctx, gen)
		if err != nil {
			return probeCatalogue{}, err
		}
		models, selected, err := queryCatalog(ctx, setup)
		if err != nil {
			return probeCatalogue{}, fmt.Errorf("omp's models could not be checked: %w", err)
		}
		return probeCatalogue{models: models, selected: selected}, nil
	})
}

// ReadinessForModel is the Settings readiness view of the same model check.
func (c *Connector) ReadinessForModel(ctx context.Context, chosen string) harness.Readiness {
	ready, _ := c.CheckModel(ctx, chosen)
	return ready
}

// Snapshot answers a Settings or popover catalogue row from one RPC run.
func (c *Connector) Snapshot(ctx context.Context) harness.CatalogueSnapshot {
	snapshot, ready, _ := c.observe(ctx, "")
	return harness.CatalogueSnapshot{Readiness: ready, Models: slices.Clone(snapshot.models)}
}

// CheckModel validates a selection against the same observation of omp.
func (c *Connector) CheckModel(ctx context.Context, chosen string) (harness.Readiness, error) {
	_, ready, err := c.observe(ctx, chosen)
	return ready, err
}

func (c *Connector) observe(ctx context.Context, chosen string) (probeCatalogue, harness.Readiness, error) {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	gen := c.currentGeneration()
	snapshot, cached, err := c.catalogSnapshot(ctx, gen)
	if err == nil && chosen != "" && cached && !snapshot.offers(chosen) {
		gen = c.replaceGeneration(gen)
		snapshot, _, err = c.catalogSnapshot(ctx, gen)
	}
	ready, checkErr := catalogueVerdict(snapshot, err, chosen)
	if err == nil && chosen == "" && !snapshot.servesDefault() {
		c.replaceGeneration(gen)
	}
	return snapshot, ready, checkErr
}

func catalogueVerdict(snapshot probeCatalogue, err error, requested string) (harness.Readiness, error) {
	switch {
	case errors.Is(err, errOmpNotInstalled):
		return harness.Readiness{State: harness.NotInstalled, Message: fmt.Sprint(err)}, nil
	case err != nil:
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint(err)}, nil
	case requested == "" && len(snapshot.models) == 0:
		return harness.Readiness{State: harness.NotConfigured, Message: "Configure a provider in omp, then check again."}, nil
	}
	chosen := requested
	if chosen == "" {
		chosen = catalogueDefault(snapshot.models, snapshot.selected)
	}
	if !snapshot.offers(chosen) {
		ready := harness.Readiness{State: harness.NotConfigured, Message: "The selected model is not in omp's catalogue: " + chosen}
		if requested == "" {
			return ready, nil
		}
		return ready, harness.ErrModelNotOffered
	}
	return harness.Readiness{State: harness.Ready, Message: "omp is ready to answer."}, nil
}

func (s probeCatalogue) offers(model string) bool {
	return slices.ContainsFunc(s.models, func(m harness.Model) bool { return m.ID == model })
}

func (s probeCatalogue) servesDefault() bool {
	if len(s.models) == 0 {
		return false
	}
	return s.offers(catalogueDefault(s.models, s.selected))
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
	return strings.Contains(reason, "authentication_error") ||
		strings.Contains(reason, "invalid_api_key") ||
		strings.Contains(reason, "unauthorized") ||
		strings.Contains(reason, "no api key found")
}
