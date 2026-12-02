package farhelper

import (
	"context"
	"errors"
	"sync"

	"github.com/shady2k/nocx/internal/helper/client"
)

// FreezeFor reserves the fingerprint even if there are no current entries.
// It cancels work and waits for the actual remote calls, keeping their late
// clients and serving clients open for the caller to enumerate sessions.
// A successful caller must FinishFor; on error the reservation is released.
func (r *Registry) FreezeFor(ctx context.Context, fp string) ([]*client.Client, error) {
	if r == nil || fp == "" {
		return nil, nil
	}
	r.mu.Lock()
	if r.closing[fp] != nil {
		r.mu.Unlock()
		return nil, errors.New("far helper uninstall already in progress")
	}
	r.closing[fp] = make(map[*entry]<-chan struct{})
	for e := range r.actors {
		if e.matchesMachine(fp) {
			r.freezeEntryLocked(fp, e)
		}
	}
	initial := r.frozenEntriesLocked(fp)
	r.mu.Unlock()
	var out []*client.Client
	for e, done := range initial {
		select {
		case <-ctx.Done():
			r.FinishFor(fp, false)
			return nil, ctx.Err()
		case <-done:
		}
		out = append(out, e.frozenClients(fp)...)
	}
	r.mu.Lock()
	unconfirmed := r.unconfirmed[fp]
	r.mu.Unlock()
	if unconfirmed {
		r.FinishFor(fp, false)
		return nil, ErrUnconfirmedRemoteEffect
	}
	return out, nil
}

func (r *Registry) unconfirmedRemoteEffect(fp string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unconfirmed == nil {
		r.unconfirmed = make(map[string]bool)
	}
	r.unconfirmed[fp] = true
}

// FinishFor releases the gate after the uninstall attempt. If files may have
// changed, thaw also clears the install cache before any decision can redial.
func (r *Registry) FinishFor(fp string, installInvalidated bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entries := r.closing[fp]
	delete(r.closing, fp)
	for e := range entries {
		if installInvalidated {
			e.uninstall.invalidate()
		}
		stillFrozen := false
		for _, remaining := range r.closing {
			if remaining[e] != nil {
				stillFrozen = true
				break
			}
		}
		if !stillFrozen {
			e.thaw(e.uninstall.takeInvalidation())
		}
	}
}

func (r *Registry) freezeEntryLocked(fp string, e *entry) {
	if entries := r.closing[fp]; entries != nil && entries[e] == nil {
		entries[e] = e.freeze()
	}
}

func (r *Registry) frozenEntriesLocked(fp string) map[*entry]<-chan struct{} {
	out := make(map[*entry]<-chan struct{}, len(r.closing[fp]))
	for e, done := range r.closing[fp] {
		out[e] = done
	}
	return out
}

func (r *Registry) actorFinished(e *entry) {
	r.mu.Lock()
	delete(r.actors, e)
	r.mu.Unlock()
}

// uninstallInbox holds the brief handoff between the actor and the uninstall
// caller. The actor alone mutates decision state; the caller only reads clients
// after the drain barrier has closed.
type frozenPeer struct {
	client      *client.Client
	fingerprint string
}

type uninstallInbox struct {
	mu          sync.Mutex
	late        []frozenPeer
	confirmed   *client.Client
	invalidated bool
}

func (in *uninstallInbox) invalidate() {
	in.mu.Lock()
	in.invalidated = true
	in.mu.Unlock()
}

func (in *uninstallInbox) takeInvalidation() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	invalidated := in.invalidated
	in.invalidated = false
	return invalidated
}

func (e *entry) matchesMachine(fp string) bool {
	e.inboxMu.Lock()
	ingress := e.ingress.HostKeyFingerprint == fp
	e.inboxMu.Unlock()
	e.mu.Lock()
	decided := e.conn.HostKeyFingerprint == fp
	e.mu.Unlock()
	return ingress || decided
}

func (e *entry) ackFreeze() {
	if e.active != 0 {
		return
	}
	for _, ack := range e.freezeAcks {
		close(ack)
	}
	e.freezeAcks = nil
}

func (e *entry) closedByUninstall(peer *client.Client) {
	e.uninstall.mu.Lock()
	defer e.uninstall.mu.Unlock()
	for i, late := range e.uninstall.late {
		if late.client == peer {
			e.uninstall.late = append(e.uninstall.late[:i], e.uninstall.late[i+1:]...)
			return
		}
	}
	e.uninstall.confirmed = peer
}

func (e *entry) confirmedClient() *client.Client {
	e.uninstall.mu.Lock()
	defer e.uninstall.mu.Unlock()
	return e.uninstall.confirmed
}

func (e *entry) finishFrozenClients() {
	e.uninstall.mu.Lock()
	late := e.uninstall.late
	e.uninstall.late = nil
	e.uninstall.confirmed = nil
	e.uninstall.mu.Unlock()
	for _, peer := range late {
		_ = peer.client.Close()
	}
}

func (e *entry) frozenClients(fp string) []*client.Client {
	e.uninstall.mu.Lock()
	defer e.uninstall.mu.Unlock()
	var out []*client.Client
	for _, peer := range e.uninstall.late {
		if peer.fingerprint == fp {
			out = append(out, peer.client)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.frozen && e.conn.HostKeyFingerprint == fp && e.client != nil && e.client != e.uninstall.confirmed {
		out = append(out, e.client)
	}
	return out
}

// ConfirmClosedFor closes all frozen lanes only after the caller enumerated
// and closed sessions across both helper owners.
func (r *Registry) ConfirmClosedFor(ctx context.Context, fp string) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	entries := r.frozenEntriesLocked(fp)
	r.mu.Unlock()
	for e, done := range entries {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
		for _, peer := range e.frozenClients(fp) {
			if err := peer.CloseConfirmed(ctx); err != nil {
				return err
			}
			e.closedByUninstall(peer)
		}
	}
	return nil
}
