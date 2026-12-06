package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/shady2k/nocx/internal/ssh"
)

// forwardLifecycle is the part every strategy shares (spec §7.3): an owned
// connection lease, a bound listener, the in-flight streams, and ONE teardown
// path that closes all three and reports the winning stop reason. The
// strategies differ only in where the listener lives and what happens to an
// accepted connection — the local (-L) and remote (-R) strategies proxy to a
// fixed destination (via the lease for -L, locally for -R), the dynamic (-D)
// strategy negotiates SOCKS5 — never in this machinery.
type forwardLifecycle struct {
	mu         sync.Mutex
	lease      ssh.TunnelConn
	listener   net.Listener
	streams    map[net.Conn]struct{}
	stopOnce   sync.Once
	doneCh     chan struct{}
	stopReason StopReason
	err        error
	// pin is the connection this forward was required to ride, empty when the
	// caller named none. See acquireLease.
	pin string
}

func newForwardLifecycle(pin string) *forwardLifecycle {
	return &forwardLifecycle{
		doneCh:  make(chan struct{}),
		streams: make(map[net.Conn]struct{}),
		pin:     pin,
	}
}

// ErrConnectionMismatch is what a pinned forward answers when its destination
// resolves to a connection other than the one it was pinned to: the caller's
// tab is on one connection and the saved profile now leads to another, and the
// forward is refused rather than opened somewhere the caller is not looking
// (nocx-oalo1.21, review). The sentence is what a person reads, because the
// transport carries the error's text to the panel's toast unchanged.
var ErrConnectionMismatch = errors.New(
	"this tab is connected to a different connection than the saved profile now resolves to; " +
		"reopen the tab to forward through the new address")

// acquireLease takes this forward's lease and enforces the pin, in the one
// place every direction shares: the lease is acquired, asked which connection
// it rides, and released again when the answer is not the one the caller
// required — BEFORE any listener exists, so a refused open leaves nothing
// behind. The identity comes from the lease (ssh.TunnelConn.ConnectionID) and
// is never recomputed here.
func acquireLease(ctx context.Context, fl *forwardLifecycle, conn Connector, host string, opts []ssh.ConnectOption) (ssh.TunnelConn, error) {
	lease, err := conn.TunnelConn(ctx, host, opts...)
	if err != nil {
		return nil, fmt.Errorf("tunnel: acquire connection: %w", err)
	}
	if fl.pin != "" && lease.ConnectionID() != fl.pin {
		_ = lease.Close()
		return nil, ErrConnectionMismatch
	}
	return lease, nil
}

// publish records the lease and listener atomically with a stopped check: if
// shutdown already ran (the connection died while the strategy was binding),
// it could not close a listener it never saw, so do not publish at all —
// fail the start instead of reporting success on a dead connection.
func (fl *forwardLifecycle) publish(lease ssh.TunnelConn, ln net.Listener) bool {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	select {
	case <-fl.doneCh:
		return false
	default:
	}
	fl.lease = lease
	fl.listener = ln
	return true
}

// watchLoss moves the strategy to stopped: connection lost when the lease's
// transport shuts down. The tunnel never silently rebinds and never claims
// to still be running; restoration is nocx-9le.7. It starts AFTER publish,
// so shutdown can always find and close the lease and listener; a loss
// during the bind is drained immediately — Done is already closed, the
// receive returns at once and shutdown runs.
func (fl *forwardLifecycle) watchLoss(lease ssh.TunnelConn) {
	<-lease.Done()
	fl.shutdown(StopReasonConnectionLost, lease.LostErr())
}

// serve runs the accept loop until the listener closes. The listener is
// passed in — never re-read from the lifecycle — because shutdown nil's the
// stored listener and then closes it, and the loop must keep calling Accept
// on the SAME object to observe the close. Each accepted connection is
// tracked and handed to the strategy's handler on its own goroutine (spec
// §7.1 trap 4: one failing stream never kills the listener).
func (fl *forwardLifecycle) serve(ln net.Listener, handler func(net.Conn)) {
	for {
		c, err := ln.Accept()
		if err != nil {
			// Closed by shutdown — the strategy is done. A transient accept
			// error on a live listener is not expected for TCP; retrying
			// would spin, so stop and let the loss watcher or owner
			// conclude.
			return
		}
		fl.track(c)
		go handler(c)
	}
}

// proxy proxies one accepted connection to dest via dial, then relays bytes
// until either side ends. dial is the strategy's path: -L dials through the
// SSH connection (dest resolves on the server's network), -R dials locally
// (OpenSSH -R resolves dest on the client's network). A failing stream —
// the target refusing — affects that stream only, never the listener.
func (fl *forwardLifecycle) proxy(c net.Conn, dest string, dial func(addr string) (net.Conn, error)) {
	defer func() {
		fl.untrack(c)
		_ = c.Close()
	}()

	fl.mu.Lock()
	lease := fl.lease
	fl.mu.Unlock()
	if lease == nil {
		// shutdown already ran — the listener closed between Accept and
		// here, orphaning this stream. Do not dial on a dead forward.
		return
	}

	remote, err := dial(dest)
	if err != nil {
		return
	}
	defer func() { _ = remote.Close() }()

	fl.relay(c, remote)
}

// relay copies bytes both ways; when either direction ends, close both sides
// so the other copy unblocks.
func (fl *forwardLifecycle) relay(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(b, a)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(a, b)
		done <- struct{}{}
	}()
	<-done
}

func (fl *forwardLifecycle) track(c net.Conn) {
	fl.mu.Lock()
	if fl.streams == nil {
		// shutdown already ran — the listener closed between Accept and
		// here, orphaning this stream. Close it and do not track it; the
		// handler (if it starts) finds no lease and returns.
		fl.mu.Unlock()
		_ = c.Close()
		return
	}
	fl.streams[c] = struct{}{}
	fl.mu.Unlock()
}

func (fl *forwardLifecycle) untrack(c net.Conn) {
	fl.mu.Lock()
	// delete on a nil map is a no-op, so a handler finishing after shutdown
	// (which nil'd the map) cannot panic.
	delete(fl.streams, c)
	fl.mu.Unlock()
}

// shutdown is the single teardown path. stopOnce decides which reason wins
// when a user stop and a connection loss race: the first to arrive.
func (fl *forwardLifecycle) shutdown(reason StopReason, cause error) {
	fl.stopOnce.Do(func() {
		fl.mu.Lock()
		fl.stopReason = reason
		fl.err = cause
		ln := fl.listener
		fl.listener = nil
		streams := fl.streams
		fl.streams = nil
		lease := fl.lease
		fl.lease = nil
		fl.mu.Unlock()

		if ln != nil {
			_ = ln.Close()
		}
		for s := range streams {
			_ = s.Close()
		}
		if lease != nil {
			_ = lease.Close()
		}
		close(fl.doneCh)
	})
}

func (fl *forwardLifecycle) done() <-chan struct{} { return fl.doneCh }

func (fl *forwardLifecycle) outcome() Outcome {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	return Outcome{StopReason: fl.stopReason, Err: fl.err}
}
