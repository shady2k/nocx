package transport

import (
	"context"
	"errors"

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

// errSavedSudoWithdrawn says a confirmation that was valid when the card was
// shown no longer is: another row appeared for the endpoint, the confirmed row
// was rotated or deleted, or the ticket was revoked while the Vault was read.
// The card falls back to manual entry; no substitute is ever sent.
var errSavedSudoWithdrawn = errors.New("the saved sudo password is no longer the one this route offers")

// savedSudoOfferFor decides whether a card may offer a stored secret for this
// endpoint right now. It is asked at the moment the FIRST challenge of a
// ticket is shown — never cached from the ticket's open, because a row added
// or removed in between would leave the card offering something the route no
// longer answers for. A request for any later challenge gets no offer at all:
// the same command asking again is the same attempt, and the person answers it
// themselves.
func (s *WSServer) savedSudoOfferFor(host string, port int) *savedSudoOffer {
	if s.sudoPasswords == nil || host == "" || port < 1 {
		return nil
	}
	approval, binding, ok := s.sudoPasswords.SudoPasswordForEndpoint(host, port)
	if !ok {
		return nil
	}
	return &savedSudoOffer{approval: approval, binding: binding}
}

// releaseSavedSudoPassword reads the confirmed revision and hands back its
// bytes. The caller owns the slice and must clear it.
//
// TWO CHECKS GUARD THE READ, both of which can only be made here. First the
// offer is re-asked: if the endpoint no longer answers with the row the card
// showed (a second row appeared, the row was rotated or deleted), the
// confirmation no longer describes what would happen and the read is refused —
// the card falls back to manual entry rather than sending a substitute.
// Second, the granted approval itself revalidates the exact revision before and
// after provider access (vault.GetSudoPassword), so a rotation mid-read cannot
// deliver the old material.
func (s *WSServer) releaseSavedSudoPassword(ctx context.Context, host string, port int, offer savedSudoOffer) ([]byte, error) {
	current := s.savedSudoOfferFor(host, port)
	if current == nil || current.approval.Handle() != offer.approval.Handle() {
		return nil, errSavedSudoWithdrawn
	}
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
