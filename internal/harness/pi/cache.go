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
	return &probeGeneration{}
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

// InvalidateModelAuth retires what is known about the chosen model, for a
// selection that has just been written. Credentials are resolved by the same pi
// that answers the catalogue, so the model's readiness and the catalogue it
// comes from are one answer and are retired together: `chosen` names the model
// the caller wrote, and the next check asks pi again.
//
// The LOGIN SHELL is deliberately kept. A person picking a model changed their
// selection, not their environment, and re-reading the shell on every pick is a
// process launch nobody asked for. An environment that really changed is
// covered where it is observed: TurnFailed retires the whole generation on an
// authentication failure, and Settings' Refresh retires it deliberately.
func (c *Connector) InvalidateModelAuth(chosen string) {
	_ = chosen
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation.catalogue = probe[probeCatalogue]{}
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

// Snapshot answers a Settings or popover catalogue row from ONE `pi --mode rpc`
// run: the models pi listed and the verdict on its own default are two readings
// of the same answer. Asking for the models separately launched pi a second time
// per pass, and when that run failed its error removed a row the first run had
// already answered (ALX-2623).
func (c *Connector) Snapshot(ctx context.Context) harness.CatalogueSnapshot {
	snapshot, ready, _ := c.observe(ctx, "")
	return harness.CatalogueSnapshot{Readiness: ready, Models: slices.Clone(snapshot.models)}
}

// CheckModel validates a selection against the same observation of pi.
func (c *Connector) CheckModel(ctx context.Context, chosen string) (harness.Readiness, error) {
	_, ready, err := c.observe(ctx, chosen)
	return ready, err
}

// observe is the ONE reading of pi behind every readiness answer: one RPC
// catalogue run, the models it listed, and the verdict on the model asked
// about. `chosen` empty means pi's own default model.
func (c *Connector) observe(ctx context.Context, chosen string) (probeCatalogue, harness.Readiness, error) {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	gen := c.currentGeneration()
	snapshot, cached, err := c.catalogSnapshot(ctx, gen)
	if err == nil && chosen != "" && cached && !snapshot.offers(chosen) {
		// A cached miss can mean the user has just added the provider. One
		// caller starts fresh discovery and others catching the same miss join it.
		gen = c.replaceGeneration(gen)
		snapshot, _, err = c.catalogSnapshot(ctx, gen)
	}
	ready, checkErr := catalogueVerdict(snapshot, err, chosen)
	if err == nil && chosen == "" && !snapshot.servesDefault() {
		// A default pi does not offer — or no catalogue at all — is not kept as
		// the answer: the next read asks pi again, which is how a repaired
		// settings.json is picked up without a manual Refresh.
		c.replaceGeneration(gen)
	}
	return snapshot, ready, checkErr
}

// catalogueVerdict is the ONE place a snapshot becomes a readiness answer, so a
// catalogue row and a per-request model check cannot disagree about the same
// reading of pi.
func catalogueVerdict(snapshot probeCatalogue, err error, requested string) (harness.Readiness, error) {
	switch {
	case errors.Is(err, errPiNotInstalled):
		return harness.Readiness{State: harness.NotInstalled, Message: fmt.Sprint(err)}, nil
	case err != nil:
		return harness.Readiness{State: harness.NotConfigured, Message: fmt.Sprint(err)}, nil
	case requested == "" && len(snapshot.models) == 0:
		return harness.Readiness{State: harness.NotConfigured, Message: "Configure a provider in pi, then check again."}, nil
	}
	chosen := requested
	if chosen == "" {
		chosen = catalogueDefault(snapshot.models, snapshot.selected)
	}
	if !snapshot.offers(chosen) {
		ready := harness.Readiness{State: harness.NotConfigured, Message: "The selected model is not in pi's catalogue: " + chosen}
		if requested == "" {
			return ready, nil
		}
		return ready, harness.ErrModelNotOffered
	}

	// The model is one the RPC session itself offers, and that session is the
	// one that will run the turn: it resolved this provider's credentials to
	// list it. There is NO second opinion here. `pi auth check` builds its own
	// registry, never loads extensions, and answers
	// `credentials_not_configured` for a provider the running pi authenticates
	// in-process — so asking it refused every model of an extension-registered
	// provider (or of a built-in one an extension redirects), while pi answered
	// requests on exactly that model. ALX-2605, nocx-js5iq.
	return harness.Readiness{State: harness.Ready, Message: "pi is ready to answer."}, nil
}

// offers reports whether pi listed this exact model.
func (s probeCatalogue) offers(model string) bool {
	return slices.ContainsFunc(s.models, func(m harness.Model) bool { return m.ID == model })
}

// servesDefault reports whether the model pi names as its default — or, when it
// names none, the first it offers — is one it also offers.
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
	gen, ok := ctx.Value(probeGenerationKey{}).(*probeGeneration)
	if !ok {
		// No turn context to name the snapshot it ran against: the current one
		// is the only honest reading, and retiring nothing would leave a
		// refused request's facts in place forever.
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
