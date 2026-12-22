package harness

import (
	"context"
	"sync"
	"time"
)

// ProbeSlot holds a cached observation or the single in-flight load for one
// probe generation. Replacing the owning generation keeps old waiters on their
// own slot and keeps stale results out of the new cache.
type ProbeSlot[T any] struct {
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

// Cached returns the cached value, if one has settled. Callers must hold the
// owning ProbeRunner's lock.
func (s *ProbeSlot[T]) Cached() *T { return s.cached }

// Waiters returns the number of callers waiting on the active load, or 0.
// Callers must hold the owning ProbeRunner's lock.
func (s *ProbeSlot[T]) Waiters() int {
	if s.flight == nil {
		return 0
	}
	return s.flight.waiters
}

// Reset discards the cached value and active flight pointer. Callers must hold
// the owning ProbeRunner's lock.
func (s *ProbeSlot[T]) Reset() { *s = ProbeSlot[T]{} }

// ProbeRunner coordinates concurrent, cancellable, cached probes for a
// connector without coupling them to any RPC dialect.
type ProbeRunner struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	timeout time.Duration
}

// NewProbeRunner returns a runner whose background probes share one timeout and
// shutdown context.
func NewProbeRunner(timeout time.Duration) *ProbeRunner {
	ctx, cancel := context.WithCancel(context.Background())
	return &ProbeRunner{ctx: ctx, cancel: cancel, timeout: timeout}
}

func (r *ProbeRunner) Lock()        { r.mu.Lock() }
func (r *ProbeRunner) Unlock()      { r.mu.Unlock() }
func (r *ProbeRunner) Err() error   { return r.ctx.Err() }
func (r *ProbeRunner) Cancel()      { r.cancel() }
func (r *ProbeRunner) Wait()        { r.wg.Wait() }
func (r *ProbeRunner) Go(fn func()) { r.wg.Go(fn) }

// ReadProbe returns a cached value, joins an in-flight load, or starts one. If
// the last waiter cancels, the load context is cancelled and the slot is
// cleared so a replacement load can never be overwritten by the cancelled one.
func ReadProbe[T any](ctx context.Context, r *ProbeRunner, slot *ProbeSlot[T], cacheable func(T) bool, load func(context.Context) (T, error)) (T, bool, error) {
	var zero T
	r.mu.Lock()
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		return zero, false, err
	}
	if err := r.ctx.Err(); err != nil {
		r.mu.Unlock()
		return zero, false, err
	}
	if slot.cached != nil {
		value := *slot.cached
		r.mu.Unlock()
		return value, true, nil
	}
	call := slot.flight
	if call == nil {
		probeCtx, cancel := context.WithTimeout(r.ctx, r.timeout)
		call = &probeResult[T]{done: make(chan struct{}), cancel: cancel}
		slot.flight = call
		r.wg.Go(func() {
			defer cancel()
			call.value, call.err = load(probeCtx)
			r.mu.Lock()
			defer r.mu.Unlock()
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
	r.mu.Unlock()
	select {
	case <-ctx.Done():
		r.mu.Lock()
		call.waiters--
		if call.waiters == 0 && slot.flight == call {
			slot.flight = nil
			call.cancel()
		}
		r.mu.Unlock()
		return zero, false, ctx.Err()
	case <-call.done:
		return call.value, false, call.err
	}
}
