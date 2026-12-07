package vault

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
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
	if b.Account == "" || strings.ContainsFunc(b.Account, invalidSudoIdentityRune) {
		return SudoBinding{}, false
	}
	host, ok := normalizedSudoHost(b.Host, b.Port)
	if !ok {
		return SudoBinding{}, false
	}
	b.Host = host
	return b, true
}

// normalizedSudoHost is the one spelling of an SSH endpoint this package
// accepts, shared by a stored binding and an endpoint lookup so the two can
// never disagree about the same route. An IPv6 literal is canonicalized, a
// name is lower-cased, and every other shape (an empty host, an embedded
// scheme, a user or a port in the host, a bad port, whitespace) is refused.
func normalizedSudoHost(host string, port int) (string, bool) {
	if host == "" || port < 1 || port > 65535 ||
		strings.ContainsFunc(host, invalidSudoIdentityRune) ||
		strings.ContainsAny(host, "@/[]\\") {
		return "", false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.String(), true
	}
	if strings.Contains(host, ":") {
		return "", false
	}
	return strings.ToLower(host), true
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

// Handle names this exact revision for a caller that has to remember a
// decision about it — the remote dialog remembers a revision sudo refused so
// it is not offered again. It is opaque, contains no material, and changes on
// rotation, which is what makes a refused secret admissible once it is
// replaced.
func (a SudoPasswordApproval) Handle() string {
	return string(a.id) + "\x00" + strconv.FormatUint(a.revision, 10)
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

// SudoPasswordForEndpoint answers the saved sudo password a live SSH endpoint
// may offer for confirmation. The account is NOT inferred: a row is returned
// only when exactly one sudo password is bound to this endpoint, and the
// binding it returns is that row's own — the card shows the stored account as
// the expectation the person confirms, never as a fact the backend derived
// (ADR-nh7v6ga1, superseded by ADR-z4dej96g).
//
// THE COUNT COMES FIRST AND INCLUDES EVERY MATCH. A row in the middle of a
// rotation, or one whose create is still journaled, is still a row for this
// endpoint: skipping it before counting would make two saved accounts look
// like one and offer the surviving account to a challenge it may not answer.
// Only after the endpoint has been shown to hold exactly one binding does the
// candidate's own readiness decide whether anything may be offered — a row
// with no stable revision cannot be confirmed by anybody.
//
// The lookup reads the catalogue only — no provider is touched and no vault
// material is read before the person answers.
func (v *Vault) SudoPasswordForEndpoint(host string, port int) (SudoPasswordApproval, SudoBinding, bool) {
	host, ok := normalizedSudoHost(host, port)
	if !ok {
		return SudoPasswordApproval{}, SudoBinding{}, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	var candidate *SecretRecord
	bound := 0
	for i := range v.doc.Secrets {
		record := &v.doc.Secrets[i]
		if record.Kind != KindSudoPassword || record.SudoBinding == nil ||
			record.SudoBinding.Host != host || record.SudoBinding.Port != port {
			continue
		}
		bound++
		candidate = record
	}
	// A create that has not landed yet is a binding too: the journal carries
	// it from the moment the row is prepared.
	for _, entry := range v.doc.Journal {
		if entry.SudoBinding != nil && entry.SudoBinding.Host == host && entry.SudoBinding.Port == port {
			bound++
		}
	}
	if bound != 1 || candidate == nil {
		// Zero is nothing saved; more than one is two accounts, and picking
		// one would be the inference this record forbids.
		return SudoPasswordApproval{}, SudoBinding{}, false
	}
	if v.sudoMutationPendingLocked(candidate.ID) || v.importPendingLocked(candidate.ID) {
		return SudoPasswordApproval{}, SudoBinding{}, false
	}
	return SudoPasswordApproval{id: candidate.ID, revision: candidate.SudoRevision}, *cloneSudoBinding(candidate.SudoBinding), true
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
