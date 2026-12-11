package app

// The dials this coordinator has in flight, so a helper asking to raise a
// question can be bound to one of them (ADR-zb1e12cx).
//
// # Why a registry rather than a flag on the request
//
// `ssh.sign` carries the attempt's context — the connection, the account, the
// address and whether a person could answer — because the ask has to name what
// it is about. It does NOT carry the PERMISSION: the helper's word alone would
// let a helper raise a dialog on a dial nobody started, which is exactly what a
// background reconnect is. So the coordinator records each dial it starts, with
// the keys it resolved for it, and a question is asked only when the sign
// arrives for one of those records while it is still open.
//
// The registry is bounded by construction: an entry lives from the moment a
// helper op is sent to the moment it answers, and the deferred end removes it.
// A reconnect — the helper re-dialing on its own after a lost link — happens
// when no entry is open, so it never asks; the pane stays at
// `waiting_person(passphrase)` until a person opens it explicitly.
//
// The keys are the coordinator's own credential references (`file:…`,
// `vault:…`, `agent:…`), which is what the sign request echoes back. A sign for
// a key this attempt never resolved is not this attempt's sign.

import (
	"sync"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
)

// attemptRegistry is the set of this coordinator's dials that are in flight.
// The zero value is usable; a nil pointer is a composition that does not ask,
// which is a legitimate wiring for a test double.
type attemptRegistry struct {
	mu   sync.Mutex
	live map[*attemptRecord]struct{}
}

// attemptRecord is one dial in flight.
type attemptRecord struct {
	connection string
	profileID  string
	host       string
	port       int
	user       string
	// keys are the credential references this dial resolved, as their wire
	// spelling. A sign for anything else is not this dial's.
	keys map[string]bool
	// ask says whether this dial may stop and ask a person. A probe is a
	// question the product asked itself and answers `needs-interactive`
	// instead; a pane open a person started may ask.
	ask bool
}

// begin records one dial and answers the function that ends it. A nil registry
// is a no-op: the caller's `defer end()` is always safe.
func (r *attemptRegistry) begin(target ssh.DialTarget, ask bool) func() {
	if r == nil {
		return func() {}
	}
	rec := &attemptRecord{
		connection: target.ConnectionName,
		profileID:  target.ProfileID,
		host:       target.Host,
		port:       target.Port,
		user:       target.User,
		keys:       make(map[string]bool, len(target.Keys)),
		ask:        ask,
	}
	for _, k := range target.Keys {
		if ref := k.Credential.String(); ref != "" {
			rec.keys[ref] = true
		}
	}
	// The hops are part of the same dial: a route's keys are offered by the
	// same handshake chain, and a question about a hop's key belongs to it.
	for _, hop := range target.Route {
		for _, k := range hop.Keys {
			if ref := k.Credential.String(); ref != "" {
				rec.keys[ref] = true
			}
		}
	}
	r.mu.Lock()
	if r.live == nil {
		r.live = make(map[*attemptRecord]struct{})
	}
	r.live[rec] = struct{}{}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.live, rec)
		r.mu.Unlock()
	}
}

// allowsAsk answers whether a sign request may raise a question about one
// credential: the request must say a person could answer, and it must match a
// dial this coordinator has in flight, for the same address and account, that
// itself allowed asking and resolved this key.
func (r *attemptRegistry) allowsAsk(ref string, at *proto.SignAttempt) bool {
	if r == nil || at == nil || !at.Interactive || ref == "" {
		return false
	}
	if at.Host == "" || at.User == "" || at.Port <= 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for rec := range r.live {
		if !rec.ask || !rec.keys[ref] {
			continue
		}
		if rec.host != at.Host || rec.port != at.Port || rec.user != at.User {
			continue
		}
		// A requested profile must be the one this dial was for. An empty
		// profile on either side is a direct host, which has no profile to
		// disagree about.
		if rec.profileID != "" && at.ProfileID != "" && rec.profileID != at.ProfileID {
			continue
		}
		return true
	}
	return false
}
