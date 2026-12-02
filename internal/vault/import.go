package vault

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/storage"
)

const importJournalOp = "import"

// MaxImportSecrets bounds provider writes and cleanup work per confirmation.
// The file provider rewrites one encrypted document per mutation.
const MaxImportSecrets = 16

const importCleanupTimeout = 30 * time.Second

type ImportSecret struct {
	Value credential.Secret
	Meta  SecretMeta
}

// ImportCommitCheck is supplied by the owner of the document published by
// ImportSecrets. It confirms that a batch marker is durably on disk.
type ImportCommitCheck func(batch string) (bool, error)

// Option configures a Vault at construction.
type Option func(*Vault)

func WithImportCommitCheck(check ImportCommitCheck) Option {
	return func(v *Vault) { v.importCommitted = check }
}

func (v *Vault) recoverPendingImport(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, importCleanupTimeout)
	defer cancel()
	v.importMu.Lock()
	defer v.importMu.Unlock()
	if err := v.recoverImport(ctx); err != nil {
		v.logger.WarnContext(ctx, "secret import recovery pending", "error", err)
	}
}

// ImportSecrets journals the entire batch before the first provider write.
// From then until publication is durable or every orphan has been removed,
// the Vault journal owns all minted IDs, including IDs a failed Put wrote.
func (v *Vault) ImportSecrets(ctx context.Context, secrets []ImportSecret, publish func(string, []credential.SecretID) error) error {
	if len(secrets) == 0 || len(secrets) > MaxImportSecrets {
		return fmt.Errorf("import requires 1 to %d secrets", MaxImportSecrets)
	}
	if v.importCommitted == nil {
		return errors.New("import commit check unavailable")
	}
	v.importMu.Lock()
	defer v.importMu.Unlock()
	if err := v.recoverImport(ctx); err != nil {
		return fmt.Errorf("recover previous secret import: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	batch, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	target := batch.String()
	entries, provider, gen, err := v.prepareImport(target, secrets)
	if err != nil {
		return err
	}

	ids := make([]credential.SecretID, len(entries))
	for i, entry := range entries {
		ids[i] = entry.NewID
		if err := ctx.Err(); err != nil {
			return v.abortImport(ctx, target, err)
		}
		if err := provider.Put(ctx, entry.NewID, secrets[i].Value); err != nil {
			return v.abortImport(ctx, target, fmt.Errorf("store imported secret: %w", err))
		}
	}
	if err := v.recordImport(entries, gen); err != nil {
		return v.abortImport(ctx, target, err)
	}
	if err := ctx.Err(); err != nil {
		return v.abortImport(ctx, target, err)
	}
	if err := publish(target, ids); err != nil {
		if errors.Is(err, storage.ErrPublicationUncertain) {
			// The visible document may already reference these IDs. Keep
			// both its secrets and the journal until recovery confirms it.
			return err
		}
		return v.abortImport(ctx, target, err)
	}
	if err := v.settleImport(target, nil, true); err != nil {
		// Publication is already durable. A failed journal save must
		// never turn this into a retryable import.
		v.logger.WarnContext(ctx, "settle published secret import", "error", err)
	}
	return nil
}

func (v *Vault) prepareImport(target string, secrets []ImportSecret) ([]JournalEntry, WritableProvider, uint64, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch v.stateLocked() {
	case StateUninitialized:
		return nil, nil, 0, ErrVaultUninitialized
	case StateSealed:
		return nil, nil, 0, ErrVaultSealed
	}
	provider, err := v.defaultWritableLocked()
	if err != nil {
		return nil, nil, 0, err
	}
	entries := make([]JournalEntry, 0, len(secrets))
	for _, secret := range secrets {
		name := strings.TrimSpace(secret.Meta.Name)
		if err := validateSecretName(name); err != nil {
			return nil, nil, 0, err
		}
		if err := validateKind(secret.Meta.Kind); err != nil {
			return nil, nil, 0, err
		}
		id, err := mintID(provider.ID())
		if err != nil {
			return nil, nil, 0, err
		}
		entries = append(entries, JournalEntry{
			Op: importJournalOp, Target: target, NewID: id,
			Name: name, Kind: secret.Meta.Kind, Phase: PhasePrepared,
		})
	}
	v.doc.Journal = append(v.doc.Journal, entries...)
	if err := saveDocument(v.store, v.doc); err != nil {
		return nil, nil, 0, fmt.Errorf("save import journal: %w", err)
	}
	return entries, provider, v.gen, nil
}

func (v *Vault) recordImport(entries []JournalEntry, gen uint64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.rootKey == nil {
		return ErrVaultSealed
	}
	if v.gen != gen {
		return ErrVaultGenerationChanged
	}
	doc := v.doc
	doc.Secrets = slices.Clone(doc.Secrets)
	doc.Journal = slices.Clone(doc.Journal)
	for _, entry := range entries {
		doc.Secrets = append(doc.Secrets, SecretRecord{ID: entry.NewID, Name: entry.Name, Kind: entry.Kind})
	}
	for i := range doc.Journal {
		if doc.Journal[i].Op == importJournalOp && doc.Journal[i].Target == entries[0].Target {
			doc.Journal[i].Phase = PhaseSecretWritten
		}
	}
	if err := saveDocument(v.store, doc); err != nil {
		return fmt.Errorf("save imported secret catalogue: %w", err)
	}
	v.doc = doc
	return nil
}

func (v *Vault) abortImport(ctx context.Context, target string, cause error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), importCleanupTimeout)
	defer cancel()
	return errors.Join(cause, v.removeImportOrphans(cleanup, target))
}

// recoverImport runs at construction, after unsealing, and before another
// secret-bearing import. The caller holds importMu when Vault is serving.
func (v *Vault) recoverImport(ctx context.Context) error {
	v.mu.Lock()
	index := slices.IndexFunc(v.doc.Journal, func(entry JournalEntry) bool {
		return entry.Op == importJournalOp
	})
	if index == -1 {
		v.mu.Unlock()
		return nil
	}
	target := v.doc.Journal[index].Target
	v.mu.Unlock()
	if target == "" || v.importCommitted == nil {
		return errors.New("import commit check unavailable")
	}
	scope := catalog.BeginInternal(ctx, catalog.OpInternalVaultRecovery)
	defer scope.Complete()
	committed, err := v.importCommitted(target)
	if err != nil {
		return err
	}
	if committed {
		return v.settleImport(target, nil, true)
	}
	return v.removeImportOrphans(ctx, target)
}

func (v *Vault) removeImportOrphans(ctx context.Context, target string) error {
	v.mu.Lock()
	entries := slices.Clone(v.doc.Journal)
	v.mu.Unlock()
	var cleanupErr error
	removed := make(map[credential.SecretID]bool)
	for _, entry := range entries {
		if entry.Op != importJournalOp || entry.Target != target {
			continue
		}
		if err := ctx.Err(); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
			break
		}
		if err := v.deleteImportSecret(ctx, entry.NewID); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
			continue
		}
		removed[entry.NewID] = true
	}
	if len(removed) != 0 {
		cleanupErr = errors.Join(cleanupErr, v.settleImport(target, removed, false))
	}
	return cleanupErr
}

func (v *Vault) deleteImportSecret(ctx context.Context, id credential.SecretID) error {
	providerID, err := parseID(id)
	if err != nil {
		return err
	}
	provider, ok := v.reg.Writable(providerID)
	if !ok {
		return unavailable(providerID, ReasonUnknownProvider, errors.New("import provider unavailable"))
	}
	return provider.Delete(ctx, id)
}

func (v *Vault) settleImport(target string, removed map[credential.SecretID]bool, committed bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	doc := v.doc
	doc.Journal = slices.DeleteFunc(slices.Clone(doc.Journal), func(entry JournalEntry) bool {
		return entry.Op == importJournalOp && entry.Target == target && (committed || removed[entry.NewID])
	})
	if !committed {
		doc.Secrets = slices.DeleteFunc(slices.Clone(doc.Secrets), func(record SecretRecord) bool {
			return removed[record.ID]
		})
	}
	if err := saveDocument(v.store, doc); err != nil {
		return fmt.Errorf("settle import journal: %w", err)
	}
	v.doc = doc
	return nil
}
