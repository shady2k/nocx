package pi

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
	environment probe[probeEnvironment]
	catalogue   probe[probeCatalogue]
	auth        map[string]*probe[harness.Readiness]
}

type probeEnvironment struct {
	env        []string
	dir        string
	executable string
}

type probeCatalogue struct {
	models   []catalogueModel
	selected string
}

// A probe belongs to one generation or one model's auth entry. Replacing that
// owner leaves its old waiters with their result and keeps it out of the new cache.
type probe[T any] struct {
	cached *T
	flight *probeResult[T]
}

type probeResult[T any] struct {
	done    chan struct{}
	value   T
	err     error
	cancel  context.CancelFunc
	waiters int
}

func readProbe[T any](ctx context.Context, c *Connector, slot *probe[T], cacheable func(T) bool, load func(context.Context) (T, error)) (T, bool, error) {
	var zero T
	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return zero, false, err
	}
	if err := c.probeContext.Err(); err != nil {
		c.mu.Unlock()
		return zero, false, err
	}
	if slot.cached != nil {
		value := *slot.cached
		c.mu.Unlock()
		return value, true, nil
	}
	call := slot.flight
	if call == nil {
		probeCtx, cancel := context.WithTimeout(c.probeContext, readinessTimeout)
		call = &probeResult[T]{done: make(chan struct{}), cancel: cancel}
		slot.flight = call
		c.probes.Go(func() {
			defer cancel()
			call.value, call.err = load(probeCtx)
			c.mu.Lock()
			defer c.mu.Unlock()
			if slot.flight == call {
				if call.err == nil && probeCtx.Err() == nil && (cacheable == nil || cacheable(call.value)) {
					slot.cached = &call.value
				}
				slot.flight = nil
			}
			close(call.done)
		})
	}
	call.waiters++
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		c.mu.Lock()
		call.waiters--
		if call.waiters == 0 && slot.flight == call {
			slot.flight = nil
			call.cancel()
		}
		c.mu.Unlock()
		return zero, false, ctx.Err()
	case <-call.done:
		return call.value, false, call.err
	}
}

func newProbeGeneration() *probeGeneration {
	return &probeGeneration{auth: make(map[string]*probe[harness.Readiness])}
}

func (c *Connector) currentGeneration() *probeGeneration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// InvalidateCatalogue makes the next Settings pass re-read the shell,
// discover models and check credentials from that new snapshot.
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
	c.mu.Lock()
	defer c.mu.Unlock()
	if chosen == "" && c.generation.catalogue.cached != nil {
		snapshot := c.generation.catalogue.cached
		chosen = catalogueDefault(snapshot.models, snapshot.selected)
	}
	delete(c.generation.auth, chosen)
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

var errPiNotInstalled = errors.New("Install pi to use this agent.")

func (c *Connector) probeEnvironment(ctx context.Context, gen *probeGeneration) (probeEnvironment, error) {
	setup, _, err := readProbe(ctx, c, &gen.environment, nil, func(ctx context.Context) (probeEnvironment, error) {
		env, dir, err := c.readEnvironment(ctx)
		if err != nil {
			return probeEnvironment{}, fmt.Errorf("pi could not be checked: %w", err)
		}
		env = slices.Clone(env)
		for _, override := range c.env {
			key, _, _ := strings.Cut(override, "=")
			env = slices.DeleteFunc(env, func(value string) bool {
				return strings.HasPrefix(value, key+"=")
			})
			env = append(env, override)
		}
		path, ok := shellenv.Path(env)
		if !ok {
			return probeEnvironment{}, errors.New("pi could not be checked: the login shell did not provide a PATH")
		}
		executable, err := agentapproval.LookupExecutableInPath("pi", path, dir)
		if err != nil {
			return probeEnvironment{}, errPiNotInstalled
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

func (c *Connector) catalog(ctx context.Context) ([]catalogueModel, string, error) {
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
			return probeCatalogue{}, fmt.Errorf("pi's models could not be checked: %w", err)
		}
		return probeCatalogue{models: models, selected: selected}, nil
	})
}

// ReadinessForModel is the Settings readiness view of the same model check.
func (c *Connector) ReadinessForModel(ctx context.Context, chosen string) harness.Readiness {
	ready, _ := c.CheckModel(ctx, chosen)
	return ready
}

func (c *Connector) CheckModel(ctx context.Context, chosen string) (harness.Readiness, error) {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	gen := c.currentGeneration()
	snapshot, cached, err := c.catalogSnapshot(ctx, gen)
	find := func(snapshot probeCatalogue, choice string) int {
		return slices.IndexFunc(snapshot.models, func(m catalogueModel) bool { return m.ID == choice })
	}
	if err == nil && chosen != "" && cached && find(snapshot, chosen) < 0 {
		// A cached miss can mean the user has just added the provider. One
		// caller starts fresh discovery and others catching the same miss join it.
		gen = c.replaceGeneration(gen)
		snapshot, _, err = c.catalogSnapshot(ctx, gen)
	}
	switch {
	case errors.Is(err, errPiNotInstalled):
		return harness.Readiness{State: harness.NotInstalled, Message: fmt.Sprint(err)}, nil
	case err != nil:
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint(err)}, nil
	case len(snapshot.models) == 0 && chosen == "":
		c.replaceGeneration(gen)
		return harness.Readiness{State: harness.NotConfigured, Message: "Configure a provider in pi, then check again."}, nil
	}
	requested := chosen
	if chosen == "" {
		chosen = catalogueDefault(snapshot.models, snapshot.selected)
	}
	index := find(snapshot, chosen)
	if index < 0 {
		ready := harness.Readiness{State: harness.NotConfigured, Message: "The selected model is not in pi's catalogue: " + chosen}
		if requested == "" {
			c.replaceGeneration(gen)
			return ready, nil
		}
		return ready, harness.ErrModelNotOffered
	}

	c.mu.Lock()
	slot := gen.auth[chosen]
	if slot == nil {
		slot = &probe[harness.Readiness]{}
		gen.auth[chosen] = slot
	}
	c.mu.Unlock()
	ready, _, err := readProbe(ctx, c, slot, nil, func(ctx context.Context) (harness.Readiness, error) {
		setup, envErr := c.probeEnvironment(ctx, gen)
		if envErr != nil {
			return harness.Readiness{}, envErr
		}
		auth := authProbe{executable: setup.executable, env: setup.env, dir: setup.dir}
		result := auth.check(ctx, "--model", chosen)
		if result.reason == "invalid_state" {
			result = auth.check(ctx, "--provider", snapshot.models[index].provider)
		}
		// The standalone auth command cannot see providers loaded by RPC extensions.
		if result.err == nil || result.reason == "provider_not_found" {
			return harness.Readiness{State: harness.Ready, Message: "pi is ready to answer."}, nil
		}
		c.mu.Lock()
		if ctx.Err() == nil && c.generation == gen && gen.auth[chosen] == slot {
			// Credentials can come from the login environment. Re-read it
			// with the catalogue and auth after a repair.
			c.generation = newProbeGeneration()
		}
		c.mu.Unlock()
		return harness.Readiness{}, errors.New(result.failureMessage())
	})
	if err != nil {
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint(err)}, nil
	}
	return ready, nil
}

// Warm starts one background check of the configured choice during app startup.
func (c *Connector) Warm(chosen string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.warmStarted || c.probeContext.Err() != nil {
		return
	}
	c.warmStarted = true
	c.probes.Go(func() { _, _ = c.CheckModel(c.probeContext, chosen) })
}

// TurnFailed invalidates the snapshot used by a failed launch or a provider
// authentication failure. An older turn cannot retire a newer snapshot.
func (c *Connector) TurnFailed(ctx context.Context, reason string, early bool) {
	if !early && !isAuthFailure(reason) {
		return
	}
	gen, _ := ctx.Value(probeGenerationKey{}).(*probeGeneration)
	c.replaceGeneration(gen)
}

func isAuthFailure(reason string) bool {
	reason = strings.ToLower(reason)
	return strings.Contains(reason, "authentication_error") ||
		strings.Contains(reason, "invalid_api_key") ||
		strings.Contains(reason, "unauthorized") ||
		strings.Contains(reason, "no api key found")
}
