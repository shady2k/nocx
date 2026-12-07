package vault

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"unicode"

	"github.com/shady2k/nocx/internal/credential"
)

var (
	ErrInvalidSudoBinding  = errors.New("sudo password requires a resolved SSH host, port, and authentication account")
	ErrSudoBindingConflict = errors.New("a sudo password already exists for this host, port, and account; rotate the existing secret")
)

// SudoBinding names an already-resolved SSH endpoint and the verified sudo
// authentication account. The SSH owner resolves aliases before using Vault.
type SudoBinding struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Account string `json:"account"`
}

func (b SudoBinding) normalized() (SudoBinding, bool) {
	if b.Host == "" || b.Account == "" || b.Port < 1 || b.Port > 65535 ||
		strings.ContainsFunc(b.Host+b.Account, invalidSudoIdentityRune) ||
		strings.ContainsAny(b.Host, "@/[]\\") {
		return SudoBinding{}, false
	}
	if addr, err := netip.ParseAddr(b.Host); err == nil {
		b.Host = addr.String()
	} else {
		if strings.Contains(b.Host, ":") {
			return SudoBinding{}, false
		}
		b.Host = strings.ToLower(b.Host)
	}
	return b, true
}

func invalidSudoIdentityRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

func cloneSudoBinding(binding *SudoBinding) *SudoBinding {
	if binding == nil {
		return nil
	}
	copy := *binding
	return &copy
}

// SudoPasswordApproval identifies the exact secret revision offered for
// confirmation. It is backend-only and contains no password.
type SudoPasswordApproval struct {
	id       credential.SecretID
	revision uint64
}

// SudoPasswordCandidate performs a catalogue-only lookup. A caller must
// establish the live endpoint and authentication account before using it.
func (v *Vault) SudoPasswordCandidate(target SudoBinding) (SudoPasswordApproval, bool) {
	target, ok := target.normalized()
	if !ok {
		return SudoPasswordApproval{}, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, record := range v.doc.Secrets {
		if record.Kind == KindSudoPassword && record.SudoBinding != nil && *record.SudoBinding == target &&
			!v.sudoMutationPendingLocked(record.ID) {
			return SudoPasswordApproval{id: record.ID, revision: record.SudoRevision}, true
		}
	}
	return SudoPasswordApproval{}, false
}

// GetSudoPassword reads only the exact target and revision that was offered.
// Both are checked before provider access and again before returning material.
func (v *Vault) GetSudoPassword(ctx context.Context, approval SudoPasswordApproval, target SudoBinding) (credential.Secret, error) {
	target, ok := target.normalized()
	if !ok || approval.id == "" {
		return credential.Secret{}, ErrSecretNotFound
	}
	return v.readSecret(ctx, approval.id, func(record SecretRecord) bool {
		return record.Kind == KindSudoPassword && record.SudoBinding != nil && *record.SudoBinding == target &&
			record.SudoRevision == approval.revision && !v.sudoMutationPendingLocked(approval.id)
	})
}

func (v *Vault) sudoMutationPendingLocked(id credential.SecretID) bool {
	for _, entry := range v.doc.Journal {
		if entry.NewID == id && entry.Op == "replace" {
			return true
		}
	}
	return false
}

func (v *Vault) sudoBindingTakenLocked(binding SudoBinding) bool {
	for _, record := range v.doc.Secrets {
		if record.SudoBinding != nil && *record.SudoBinding == binding {
			return true
		}
	}
	for _, entry := range v.doc.Journal {
		if entry.SudoBinding != nil && *entry.SudoBinding == binding {
			return true
		}
	}
	return false
}
