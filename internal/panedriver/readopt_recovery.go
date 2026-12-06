package panedriver

import (
	"context"
	"errors"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
)

// CauseReadoptBind means that a surviving shell's SSH transport could not be
// verified. It is a pane-local failure to restore a binding.
const CauseReadoptBind = "readopt-bind"

// ErrUnconfirmedTransport means the helper named a connection without providing
// a usable observation. A name alone cannot complete a re-adoption.
var ErrUnconfirmedTransport = errors.New("the helper did not confirm the restored SSH transport")

const readoptRetryCount = 4

// WithReadoptAttemptTimeout gives startup and retry attempts the same budget
// for binding a surviving SSH shell.
func WithReadoptAttemptTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 5*time.Second)
}

type readoptRecovery struct {
	ctx      context.Context
	cancel   context.CancelFunc
	lifetime uint64
	done     <-chan struct{}
	bind     func(context.Context, uint64) error
}

// RecoverReadoptTransport schedules bounded retries for a shell already in the
// registry. Reconnect uses the same binding callback once after that budget.
// The driver owns the offer and fences the callback to this pane lifetime.
func (d *Driver) RecoverReadoptTransport(paneID, sessionID, instanceID string, captured uint64,
	done <-chan struct{}, bind func(context.Context, uint64) error,
) {
	d.markTransportUnverified(paneID, sessionID, instanceID, captured, &readoptRecovery{done: done, bind: bind})
}

func (r *readoptRecovery) finished() bool {
	return r.ctx.Err() != nil || r.shellEnded()
}

func (r *readoptRecovery) shellEnded() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (b *binding) stopReadoptRecovery() {
	if b.readopt != nil {
		b.readopt.cancel()
		b.readopt = nil
	}
}

// startReadoptRecoveryLocked consumes the offer and publishes a running
// attempt before releasing the driver lock to the retry loop.
func (d *Driver) startReadoptRecoveryLocked(b *binding, c *connection, automatic bool) {
	r := b.readopt
	paneID := b.paneID
	c.transport = Transport{State: proto.ConnectionReconnecting, Attempt: 1}
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
	go d.runReadoptRecovery(paneID, r, automatic)
}

func (d *Driver) runReadoptRecovery(paneID string, r *readoptRecovery, automatic bool) {
	failed := Transport{State: proto.ConnectionFailed, Cause: CauseReadoptBind}
	defer func() {
		if r.shellEnded() {
			d.publishReadoptRecovery(paneID, r, failed)
		}
	}()
	count := 1
	if automatic {
		count = readoptRetryCount
	}
	for attempt := 1; attempt <= count; attempt++ {
		if automatic && !r.wait(d.retryBackoff(attempt-1)) {
			return
		}
		if r.finished() {
			return
		}
		ctx, cancel := WithReadoptAttemptTimeout(r.ctx)
		err := r.bind(ctx, r.lifetime)
		cancel()
		if err == nil || r.finished() {
			return
		}
		next := Transport{State: proto.ConnectionReconnecting, Attempt: attempt + 1}
		if attempt == count {
			next = failed
		}
		if !d.publishReadoptRecovery(paneID, r, next) {
			return
		}
	}

	// Keep the automatic recovery alive while Reconnect can still be offered.
	// Manual attempts reuse this watcher, including after another failed bind.
	if automatic {
		select {
		case <-r.done:
		case <-r.ctx.Done():
		}
	}
}

func (r *readoptRecovery) wait(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-r.ctx.Done():
		return false
	case <-r.done:
		return false
	case <-timer.C:
		return true
	}
}

func (d *Driver) publishReadoptRecovery(paneID string, r *readoptRecovery, state Transport) bool {
	d.mu.Lock()
	b := d.panes[paneID]
	if b == nil || b.readopt != r || r.ctx.Err() != nil {
		d.mu.Unlock()
		return false
	}
	ended := r.shellEnded()
	if ended {
		// Retire the recovery and its lifetime before reporting the failure.
		// There is no surviving shell for Reconnect to bind.
		d.nextLifetimeLocked(paneID)
		b.stopReadoptRecovery()
		state = Transport{State: proto.ConnectionFailed, Cause: CauseReadoptBind}
	}
	c := d.conns[b.connectionKey]
	c.transport = state
	snap := d.snapshotLocked(paneID, b, c)
	d.mu.Unlock()
	d.emit(snap)
	return !ended
}
