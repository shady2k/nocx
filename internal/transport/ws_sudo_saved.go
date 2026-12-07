package transport

import (
	"context"
	"sync"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/vault"
)

// SudoPasswordStore is the Vault seam for a saved sudo password. It is
// deliberately two calls with an opaque approval in between — the catalogue
// answers "may this live route offer anything?" before the card is shown, and
// the material is read only after the person confirms (ADR-0032: no Vault
// admission is held while a person decides). *vault.Vault satisfies it.
type SudoPasswordStore interface {
	// SudoPasswordForEndpoint returns the one sudo password bound to this SSH
	// endpoint, with the binding it was stored for. It reads no material.
	SudoPasswordForEndpoint(host string, port int) (vault.SudoPasswordApproval, vault.SudoBinding, bool)
	// GetSudoPassword reads the exact revision that was offered and fails
	// rather than substituting a different row.
	GetSudoPassword(ctx context.Context, approval vault.SudoPasswordApproval, target vault.SudoBinding) (credential.Secret, error)
}

// WithSudoPasswordStore attaches the Vault that a remote sudo card may offer a
// saved password from. Unwired, every remote card asks for manual input — the
// behaviour before this seam existed, and the only honest one for a harness
// with no Vault.
func WithSudoPasswordStore(store SudoPasswordStore) WSServerOption {
	return func(s *WSServer) { s.sudoPasswords = store }
}

// savedSudoOffer is one saved password a card may offer for one live
// challenge. The account is the row's own binding, shown as the expectation to
// confirm — never derived from the SSH login, the UID or sudo's prompt.
type savedSudoOffer struct {
	approval vault.SudoPasswordApproval
	binding  vault.SudoBinding
}

// savedSudoRefusals remembers which exact secret revisions sudo already
// refused, so the same wrong secret is not offered again. A rotated revision
// is a different row and is offered again; the set is bounded because it is a
// convenience, not a durable fact — forgetting an entry can only cost one
// unnecessary confirmation, which the person can cancel.
type savedSudoRefusals struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// sudoRefusalsBound caps the memory. It is far above the number of endpoints a
// window is likely to touch before a restart.
const sudoRefusalsBound = 256

func (r *savedSudoRefusals) refused(approval vault.SudoPasswordApproval) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, seen := r.seen[approval.Handle()]
	return seen
}

func (r *savedSudoRefusals) refuse(approval vault.SudoPasswordApproval) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[string]struct{})
	}
	if len(r.seen) >= sudoRefusalsBound {
		// Flushing the whole set keeps it bounded without inventing an
		// eviction order for a hint nobody's correctness depends on.
		r.seen = make(map[string]struct{})
	}
	r.seen[approval.Handle()] = struct{}{}
}

// savedSudoOfferFor is the one decision about offering a stored secret: the
// ticket must name a real endpoint, the Vault must hold exactly one sudo
// password for it, and sudo must not have refused that revision already.
func (s *WSServer) savedSudoOfferFor(ticket RemoteSudoTicket) *savedSudoOffer {
	if s.sudoPasswords == nil || ticket.Host == "" || ticket.Port < 1 {
		return nil
	}
	approval, binding, ok := s.sudoPasswords.SudoPasswordForEndpoint(ticket.Host, ticket.Port)
	if !ok || s.sudoRefusals.refused(approval) {
		return nil
	}
	return &savedSudoOffer{approval: approval, binding: binding}
}

// releaseSavedSudoPassword reads the confirmed revision and hands back its
// bytes. The caller owns the slice and must clear it. A refusal here is a
// soft degrade the card reports: the person is asked to type the password.
func (s *WSServer) releaseSavedSudoPassword(ctx context.Context, offer savedSudoOffer) ([]byte, error) {
	secret, err := s.sudoPasswords.GetSudoPassword(ctx, offer.approval, offer.binding)
	if err != nil {
		return nil, err
	}
	var out []byte
	if err := secret.Use(func(value []byte) error {
		out = append([]byte(nil), value...)
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}
