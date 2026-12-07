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
	if len(secrets) == 0 {
		return errors.New("import requires at least one secret")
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
	}
	if err := putImportSecrets(ctx, provider, secrets, ids); err != nil {
		return v.abortImport(ctx, target, fmt.Errorf("store imported secrets: %w", err))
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

func putImportSecrets(ctx context.Context, provider WritableProvider, secrets []ImportSecret, ids []credential.SecretID) error {
	if batch, ok := provider.(BatchWritableProvider); ok {
		writes := make([]SecretWrite, len(ids))
		for i, id := range ids {
			writes[i] = SecretWrite{ID: id, Value: secrets[i].Value}
		}
		return batch.PutBatch(ctx, writes)
	}
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := provider.Put(ctx, id, secrets[i].Value); err != nil {
			return err
		}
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
		if secret.Meta.Kind == KindSudoPassword || secret.Meta.SudoBinding != nil {
			return nil, nil, 0, ErrInvalidSudoBinding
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
	entry := v.doc.Journal[index]
	v.mu.Unlock()
	if entry.Target == "" || v.importCommitted == nil {
		return errors.New("import commit check unavailable")
	}
	scope := catalog.BeginInternal(ctx, catalog.OpInternalVaultRecovery)
	defer scope.Complete()
	if entry.Phase == PhaseMetadataRepointed {
		return v.settleImport(entry.Target, nil, true)
	}
	committed, err := v.importCommitted(entry.Target)
	if err != nil {
		return err
	}
	if committed {
		return v.settleImport(entry.Target, nil, true)
	}
	return v.removeImportOrphans(ctx, entry.Target)
}

func (v *Vault) removeImportOrphans(ctx context.Context, target string) error {
	v.mu.Lock()
	entries := slices.Clone(v.doc.Journal)
	v.mu.Unlock()
	var cleanupErr error
	byProvider := make(map[ProviderID][]credential.SecretID)
	for _, entry := range entries {
		if entry.Op != importJournalOp || entry.Target != target {
			continue
		}
		providerID, err := parseID(entry.NewID)
		if err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
			continue
		}
		byProvider[providerID] = append(byProvider[providerID], entry.NewID)
	}

	removed := make(map[credential.SecretID]bool)
	for providerID, ids := range byProvider {
		if err := ctx.Err(); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
			break
		}
		provider, ok := v.reg.Writable(providerID)
		if !ok {
			cleanupErr = errors.Join(cleanupErr, unavailable(providerID, ReasonUnknownProvider, errors.New("import provider unavailable")))
			continue
		}
		cleanupErr = errors.Join(cleanupErr, deleteImportSecrets(ctx, provider, ids, removed))
	}
	if len(removed) != 0 {
		cleanupErr = errors.Join(cleanupErr, v.settleImport(target, removed, false))
	}
	return cleanupErr
}

func deleteImportSecrets(ctx context.Context, provider WritableProvider, ids []credential.SecretID, removed map[credential.SecretID]bool) error {
	if batch, ok := provider.(BatchWritableProvider); ok {
		if err := batch.DeleteBatch(ctx, ids); err != nil {
			return err
		}
		for _, id := range ids {
			removed[id] = true
		}
		return nil
	}
	var cleanupErr error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errors.Join(cleanupErr, err)
		}
		if err := provider.Delete(ctx, id); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
			continue
		}
		removed[id] = true
	}
	return cleanupErr
}

func importEntryPending(entry JournalEntry) bool {
	return entry.Op == importJournalOp && entry.Phase != PhaseMetadataRepointed
}

// importPendingLocked keeps the catalogue and its legacy reference fallback
// private until the profile store has durably committed the batch.
func (v *Vault) importPendingLocked(id credential.SecretID) bool {
	return slices.ContainsFunc(v.doc.Journal, func(entry JournalEntry) bool {
		return entry.NewID == id && importEntryPending(entry)
	})
}

func (v *Vault) settleImport(target string, removed map[credential.SecretID]bool, committed bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if committed {
		// Publication is already durable. Release the rows now, even when
		// persisting the journal retirement must wait for another attempt.
		for i := range v.doc.Journal {
			entry := &v.doc.Journal[i]
			if entry.Op == importJournalOp && entry.Target == target {
				entry.Phase = PhaseMetadataRepointed
			}
		}
	}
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
