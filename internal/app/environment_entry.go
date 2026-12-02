package app

// A confirmed environment change's own wire (nocx-2v80t.3.21): the block a
// local command opened must have its rows artifact sealed — a closing
// screen appended, with no fence — the moment a CHILD domain takes the lane,
// exactly as the frontend already freezes the same block on the same event
// (frontend/src/lifecycle/projections.ts: "A child domain took the lane:
// the remote session has begun... Only growth counts... Depth 1 is the
// FIRST domain of the lane integrating, which is not an entry into
// anything").
//
// WHY THIS IS NOT internal/helper/client's CompletionObservingKernel'S JOB,
// measured rather than assumed. That wrapper sees only the events that
// arrive on ONE PANE'S OWN transport — a local nested shell's (sudo, su)
// hello does, because it shares the parent's own inherited descriptor, but
// an SSH CHILD'S hello does not: internal/app/childdomain.go's
// buildSSHChildBootstrap authenticates it on a lifecyclechannel.Listener of
// its own, built fresh per grant over `pub` directly
// (lifecyclechannel.NewListener(lg, pub)), never over the pane's wrapped
// kernel. A first version of this fix read the wrapper's own Ingest for
// domain_suspended instead, and that is wrong for an entirely different,
// also-measured reason: domain_suspended fires the instant the LOCAL shell
// decides to hand off, before the child process has produced a single byte
// — a screen read then holds only the echoed command line, which the
// entry's own output-start bound (sessionruntime's outputMarkSkipLocked)
// correctly excludes, leaving an EMPTY closing screen every time
// (nocx-2v80t.3.21, measured against a real sshd).
//
// What IS common to every transport, local descriptor or ssh-forwarded
// listener alike, is lifecyclepub.Publisher.Ingest's own body: it calls
// publishLane, which derives the lane's fact and hands it to WHATEVER
// Emitter pub.SetEmitter was given, unconditionally, for every accepted
// envelope on every transport. That is the one seam this file hooks.

import (
	"context"
	"sync"

	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
)

// environmentEntryObserver is what a hosted pane's completion downlink
// offers this file: the one call that seals its runtime's currently open
// interval with no fence (helperclient.CompletionDownlink.
// ObserveEnvironmentEntry). Named narrowly, on purpose, so this package
// depends on the one method it uses rather than on the downlink's whole
// shape.
//
// It also carries the pane's accepted completions (nocx-2v80t.3.24): an ssh
// child authenticates on a listener of its own, so its completions never
// cross the pane's own observing kernel, and the lane this registry keys is
// how the child's listener finds the pane's downlink (childdomain.go's
// sshChildKernel). The registry is therefore the lane -> pane-runtime
// observer map, and entries are one of the two facts it carries.
type environmentEntryObserver interface {
	ObserveEnvironmentEntry(ctx context.Context, entry string)
	helperclient.CompletionObserver
}

// environmentEntryRegistry maps a lifecycle lane to the pane's own
// observer, registered once the lane is known — before the pane's shell can
// say anything on it (helper_hosted.go, helper_git.go,
// session_readopt_lifecycle.go) — and consulted by environmentEntryEmitter
// for every lane whose stack it watches. It is the ONE owner of per-lane
// state here: the observer and the depth the emitter last saw live in one
// entry, and the entry lives exactly as long as the pane (nocx-2v80t.3.32).
type environmentEntryRegistry struct {
	mu     sync.Mutex
	byLane map[lifecycle.LaneID]*laneEntry
}

// laneEntry is one registered lane: its pane's observer, and the stack depth
// environmentEntryEmitter last read for it (seen false until the first read).
type laneEntry struct {
	observer environmentEntryObserver
	depth    int
	seen     bool
}

func newEnvironmentEntryRegistry() *environmentEntryRegistry {
	return &environmentEntryRegistry{byLane: make(map[lifecycle.LaneID]*laneEntry)}
}

// register names the observer for a lane for as long as life lasts. life is
// the pane's own lifetime — the context its completion downlink delivers
// under, which every route ends when the pane ends and on every rollback —
// so the lane is forgotten with the pane rather than kept for the life of the
// process. A later registration of the same lane (a re-adoption) replaces
// this one, and this lifetime's end then leaves it alone. A blank lane or a
// nil observer is silently ignored: neither wiring ever wants to register a
// lane it could not otherwise reach at all — the same "nil wires nothing"
// shape blockRows and publishScreen already have.
func (r *environmentEntryRegistry) register(life context.Context, lane lifecycle.LaneID, o environmentEntryObserver) {
	if lane == "" || o == nil {
		return
	}
	e := &laneEntry{observer: o}
	r.mu.Lock()
	r.byLane[lane] = e
	r.mu.Unlock()
	context.AfterFunc(life, func() {
		r.mu.Lock()
		if r.byLane[lane] == e {
			delete(r.byLane, lane)
		}
		r.mu.Unlock()
	})
}

func (r *environmentEntryRegistry) lookup(lane lifecycle.LaneID) (environmentEntryObserver, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byLane[lane]
	if !ok {
		return nil, false
	}
	return e.observer, true
}

// observeDepth records the lane's stack depth and answers the observer to
// tell when the stack GREW past its first domain since the last read — the
// rule checkGrowth documents. A lane no pane holds records nothing: a fact
// that arrives after the pane is gone must not bring its lane back.
func (r *environmentEntryRegistry) observeDepth(lane lifecycle.LaneID, depth int) (environmentEntryObserver, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byLane[lane]
	if !ok {
		return nil, false
	}
	before, seen := e.depth, e.seen
	e.depth, e.seen = depth, true
	if !seen || depth < 2 || depth <= before {
		return nil, false
	}
	return e.observer, true
}

// environmentEntryEmitter decorates the app's real lifecyclepub.Emitter
// (*transport.WSServer) with one extra observation: a lane's domain stack
// GROWING. It forwards every other emitter interface unchanged — a decorator
// that dropped ProjectionEmitter or AttemptTransitionEmitter would silently
// break the Ctrl+C hold (ws_signal.go's PublishAttemptStarted/Closed) and the
// projection-only path the same Publisher already serves, both of which
// assert on whatever pub.SetEmitter was given.
type environmentEntryEmitter struct {
	inner    lifecyclepub.Emitter
	registry *environmentEntryRegistry
}

func newEnvironmentEntryEmitter(inner lifecyclepub.Emitter, registry *environmentEntryRegistry) *environmentEntryEmitter {
	return &environmentEntryEmitter{inner: inner, registry: registry}
}

func (e *environmentEntryEmitter) PublishLifecycle(ctx context.Context, f lifecyclepub.Fact) {
	// The first domain enables integration; only a later growth is an entry
	// into a nested environment. Use this fact's stack, not the live kernel.
	if o, grew := e.registry.observeDepth(lifecycle.LaneID(f.Lane), f.StackDepth); grew {
		o.ObserveEnvironmentEntry(ctx, f.Domain)
	}
	e.inner.PublishLifecycle(ctx, f)
}

// PublishLifecycleProjection forwards to the real emitter's own
// ProjectionEmitter, if it has one — this file adds no projection of its
// own, so there is nothing to check here.
func (e *environmentEntryEmitter) PublishLifecycleProjection(ctx context.Context, f lifecyclepub.Fact) {
	if pe, ok := e.inner.(lifecyclepub.ProjectionEmitter); ok {
		pe.PublishLifecycleProjection(ctx, f)
	}
}

// PublishAttemptStarted forwards to the real emitter's own
// AttemptTransitionEmitter, unchanged.
func (e *environmentEntryEmitter) PublishAttemptStarted(ctx context.Context, id lifecycle.AttemptID) {
	if te, ok := e.inner.(lifecyclepub.AttemptTransitionEmitter); ok {
		te.PublishAttemptStarted(ctx, id)
	}
}

// PublishAttemptClosed forwards to the real emitter's own
// AttemptTransitionEmitter, unchanged.
func (e *environmentEntryEmitter) PublishAttemptClosed(ctx context.Context, id lifecycle.AttemptID) {
	if te, ok := e.inner.(lifecyclepub.AttemptTransitionEmitter); ok {
		te.PublishAttemptClosed(ctx, id)
	}
}
