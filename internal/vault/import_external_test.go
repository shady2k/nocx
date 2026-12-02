package vault_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/vault"
	"github.com/shady2k/nocx/internal/vault/file"
	"github.com/shady2k/nocx/internal/vault/vaulttest"
)

const importTestPassphrase = "test import passphrase"

type importFaultDocs struct {
	storage.DocumentStore
	failCatalogue     bool
	uncertainProfiles bool
	failRetirement    bool
	fileWrites        int
}

func (d *importFaultDocs) Write(name string, value any) error {
	if name == "vault-file.json" {
		d.fileWrites++
	}
	if doc, ok := value.(*vault.Document); ok && d.failCatalogue && len(doc.Secrets) != 0 {
		return errors.New("vault catalogue write failed")
	}
	if name == "vault.json" && d.failRetirement {
		return errors.New("import journal retirement failed")
	}
	if err := d.DocumentStore.Write(name, value); err != nil {
		return err
	}
	if name == "profiles.json" && d.uncertainProfiles {
		return storage.ErrPublicationUncertain
	}
	return nil
}

func openImportVault(t *testing.T, docs storage.DocumentStore, ps *profile.JSONStore, provider vault.WritableProvider) *vault.Vault {
	t.Helper()
	registry, err := vault.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.New(docs, registry, logtest.Slog(t), vault.WithImportCommitCheck(ps.ConfirmImport))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	return v
}

func setupImportVault(t *testing.T, v *vault.Vault) {
	t.Helper()
	if _, err := v.Setup(t.Context(), vault.SetupRequest{Passphrase: importTestPassphrase}); err != nil {
		t.Fatal(err)
	}
}

func readImportJournal(t *testing.T, docs storage.DocumentStore) vault.Document {
	t.Helper()
	var doc vault.Document
	if found, err := docs.Read("vault.json", &doc); !found || err != nil {
		t.Fatalf("read Vault document: found=%v err=%v", found, err)
	}
	return doc
}

func TestImportRecoversAcrossTheProfilePublicationBoundary(t *testing.T) {
	for _, scenario := range []string{"rename failed", "interrupted before publish", "interrupted after publish", "directory sync failed"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			docs := &importFaultDocs{DocumentStore: storage.NewDocumentStore(root)}
			ps := profile.NewJSONStoreWithDocStore(docs, "profiles.json")
			svc := profile.NewProfileService(ps)
			v := openImportVault(t, docs, ps, file.New(docs, "vault-file.json"))
			setupImportVault(t, v)
			if scenario == "rename failed" {
				const existing = "existing-profiles.json"
				if err := docs.Write(existing, struct{}{}); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, existing), filepath.Join(root, "profiles.json")); err != nil {
					t.Fatal(err)
				}
			}
			var id credential.SecretID
			var batchID string
			interrupted := errors.New("interrupted")
			var result error
			func() {
				defer func() {
					if p := recover(); p != nil && p != interrupted {
						panic(p)
					}
				}()
				result = v.ImportSecrets(t.Context(), []vault.ImportSecret{
					{Value: credential.NewSecret("new password"), Meta: vault.SecretMeta{Name: "Server password", Kind: vault.KindPassword}},
					{Value: credential.NewSecret("new passphrase"), Meta: vault.SecretMeta{Name: "Key passphrase", Kind: vault.KindKeyPassphrase}},
				}, func(batch string, ids []credential.SecretID) error {
					id, batchID = ids[0], batch
					if scenario == "interrupted before publish" {
						panic(interrupted)
					}
					profiles := []profile.SSHProfile{
						{Base: profile.Base{ID: "p", Name: "Server"}, Options: profile.StoredSSHProfileOptions{Host: "example", PasswordSecret: string(id)}},
					}
					docs.uncertainProfiles = scenario == "directory sync failed"
					_, err := svc.ConfirmedImport(profiles, nil, profile.ImportCollisions{}, batch)
					if err == nil && scenario == "interrupted after publish" {
						panic(interrupted)
					}
					return err
				})
			}()
			if id == "" || batchID == "" {
				t.Fatalf("publish callback never reached: %v", result)
			}
			if scenario == "rename failed" && (result == nil || errors.Is(result, storage.ErrPublicationUncertain)) {
				t.Fatalf("pre-rename refusal: %v", result)
			}
			if scenario == "directory sync failed" && !errors.Is(result, storage.ErrPublicationUncertain) {
				t.Fatalf("uncertain publication: %v", result)
			}
			journal := readImportJournal(t, docs).Journal
			if scenario == "rename failed" {
				if len(journal) != 0 {
					t.Fatalf("known pre-publish failure left journal: %v", journal)
				}
			} else if len(journal) != 2 {
				t.Fatalf("interruption lost journal ownership: %v", journal)
			}
			docs.uncertainProfiles = false
			v.Close()
			v = openImportVault(t, docs, ps, file.New(docs, "vault-file.json"))
			if err := v.Unseal(t.Context(), vault.UnsealRequest{Passphrase: importTestPassphrase}); err != nil {
				t.Fatal(err)
			}
			wantPublished := scenario == "interrupted after publish" || scenario == "directory sync failed"
			published, err := ps.LoadProfiles()
			if err != nil || (len(published) == 1) != wantPublished {
				t.Fatalf("profiles after restart: %+v, %v", published, err)
			}
			if wantPublished && published[0].Options.PasswordSecret != string(id) {
				t.Fatal("published profile lost its password reference")
			}
			exists, err := v.Exists(t.Context(), id)
			if err != nil || exists != wantPublished {
				t.Fatalf("secret after restart: exists=%v, err=%v", exists, err)
			}
			doc := readImportJournal(t, docs)
			if len(doc.Journal) != 0 || wantPublished && len(doc.Secrets) != 2 || !wantPublished && len(doc.Secrets) != 0 {
				t.Fatalf("journal and catalogue after restart: %v, %v", doc.Journal, doc.Secrets)
			}
		})
	}
}

type faultImportProvider struct {
	*vaulttest.Fake
	failAfterPut bool
	deleteCalls  int
	beforeDelete func() error
	lastPut      credential.SecretID
}

func (p *faultImportProvider) Put(ctx context.Context, id credential.SecretID, value credential.Secret) error {
	if err := p.Fake.Put(ctx, id, value); err != nil {
		return err
	}
	p.lastPut = id
	if p.failAfterPut {
		return errors.New("provider failed after storing")
	}
	return nil
}

func (p *faultImportProvider) Delete(ctx context.Context, id credential.SecretID) error {
	p.deleteCalls++
	if p.beforeDelete != nil {
		if err := p.beforeDelete(); err != nil {
			return err
		}
	}
	return p.Fake.Delete(ctx, id)
}

func TestImportRecoversAfterProviderWriteAndCatalogueFailures(t *testing.T) {
	for _, providerFailure := range []bool{false, true} {
		name := "catalogue failure"
		if providerFailure {
			name = "provider failure after write"
		}
		t.Run(name, func(t *testing.T) {
			docs := &importFaultDocs{DocumentStore: storage.NewDocumentStore(t.TempDir())}
			ps := profile.NewJSONStoreWithDocStore(docs, "profiles.json")
			provider := &faultImportProvider{Fake: vaulttest.NewFakeWithID(vault.ProviderFile), failAfterPut: providerFailure}
			v := openImportVault(t, docs, ps, provider)
			setupImportVault(t, v)
			provider.beforeDelete = func() error { return errors.New("delete temporarily unavailable") }
			docs.failCatalogue = !providerFailure
			secrets := []vault.ImportSecret{
				{Value: credential.NewSecret("one"), Meta: vault.SecretMeta{Name: "First", Kind: vault.KindPassword}},
				{Value: credential.NewSecret("two"), Meta: vault.SecretMeta{Name: "Second", Kind: vault.KindPassword}},
			}
			noPublish := func(string, []credential.SecretID) error {
				t.Fatal("published profiles after a failed secret write")
				return nil
			}
			if err := v.ImportSecrets(t.Context(), secrets, noPublish); err == nil {
				t.Fatal("import reported success")
			}
			doc := readImportJournal(t, docs)
			if len(doc.Journal) != 2 || provider.lastPut == "" {
				t.Fatalf("failed import lost ownership of written IDs: %v", doc.Journal)
			}

			// Recovery may start a deletion before cancellation. It must
			// leave every unattempted entry durable for the next startup.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			before := provider.deleteCalls
			provider.beforeDelete = func() error { cancel(); return context.Canceled }
			if err := v.ImportSecrets(ctx, secrets, noPublish); !errors.Is(err, context.Canceled) {
				t.Fatalf("recover with canceled context: %v", err)
			}
			if provider.deleteCalls != before+1 || len(readImportJournal(t, docs).Journal) != 2 {
				t.Fatal("recovery started another deletion after cancellation or lost journal entries")
			}

			provider.beforeDelete = nil
			docs.failCatalogue = false
			v.Close()
			openImportVault(t, docs, ps, provider)
			if _, err := provider.Get(t.Context(), provider.lastPut); !errors.Is(err, vault.ErrSecretNotFound) {
				t.Fatalf("orphan after restart: %v", err)
			}
			doc = readImportJournal(t, docs)
			if len(doc.Secrets) != 0 || len(doc.Journal) != 0 {
				t.Fatalf("restart left catalogue or journal entries: %v, %v", doc.Secrets, doc.Journal)
			}
		})
	}
}

func TestFileImportPersistsOneBlobPerWriteAndRollback(t *testing.T) {
	for _, publish := range []bool{true, false} {
		t.Run(fmt.Sprintf("publish=%t", publish), func(t *testing.T) {
			docs := &importFaultDocs{DocumentStore: storage.NewDocumentStore(t.TempDir())}
			ps := profile.NewJSONStoreWithDocStore(docs, "profiles.json")
			provider := file.New(docs, "vault-file.json")
			v := openImportVault(t, docs, ps, provider)
			setupImportVault(t, v)
			old, err := v.CreateNamed(t.Context(), credential.NewSecret("keep me"), vault.SecretMeta{Name: "Existing", Kind: vault.KindPassword})
			if err != nil {
				t.Fatal(err)
			}
			writesBefore := docs.fileWrites
			batch := make([]vault.ImportSecret, 20)
			for i := range batch {
				batch[i] = vault.ImportSecret{
					Value: credential.NewSecret(fmt.Sprintf("value %d", i)),
					Meta:  vault.SecretMeta{Name: fmt.Sprintf("secret %d", i), Kind: vault.KindPassword},
				}
			}
			refusal := errors.New("profile publication refused")
			var ids []credential.SecretID
			err = v.ImportSecrets(t.Context(), batch, func(marker string, written []credential.SecretID) error {
				ids = written
				if !publish {
					return refusal
				}
				_, publishErr := profile.NewProfileService(ps).ConfirmedImport(nil, nil, profile.ImportCollisions{}, marker)
				return publishErr
			})
			if publish && err != nil || !publish && !errors.Is(err, refusal) {
				t.Fatalf("import result: %v", err)
			}
			if len(ids) != len(batch) {
				t.Fatalf("publication got %d secret IDs, want %d", len(ids), len(batch))
			}
			wantWrites := 1
			if !publish {
				wantWrites++
			}
			if writes := docs.fileWrites - writesBefore; writes != wantWrites {
				t.Fatalf("encrypted blob writes = %d, want %d", writes, wantWrites)
			}
			v.Close()
			reopened := file.New(docs, "vault-file.json")
			v = openImportVault(t, docs, ps, reopened)
			if err := v.Unseal(t.Context(), vault.UnsealRequest{Passphrase: importTestPassphrase}); err != nil {
				t.Fatal(err)
			}
			if _, err := v.Get(t.Context(), old); err != nil {
				t.Fatalf("existing secret was lost: %v", err)
			}
			for _, id := range ids {
				_, err := reopened.Get(t.Context(), id)
				if publish && err != nil || !publish && !errors.Is(err, vault.ErrSecretNotFound) {
					t.Fatalf("provider after restart: %v", err)
				}
			}
		})
	}
}

func TestPublishedImportRowsAreAvailableWhenJournalRetirementFails(t *testing.T) {
	docs := &importFaultDocs{DocumentStore: storage.NewDocumentStore(t.TempDir())}
	ps := profile.NewJSONStoreWithDocStore(docs, "profiles.json")
	v := openImportVault(t, docs, ps, file.New(docs, "vault-file.json"))
	setupImportVault(t, v)
	var id credential.SecretID
	err := v.ImportSecrets(t.Context(), []vault.ImportSecret{
		{Value: credential.NewSecret("value"), Meta: vault.SecretMeta{Name: "Password", Kind: vault.KindPassword}},
	}, func(marker string, ids []credential.SecretID) error {
		id = ids[0]
		if _, err := profile.NewProfileService(ps).ConfirmedImport(nil, nil, profile.ImportCollisions{}, marker); err != nil {
			return err
		}
		docs.failRetirement = true
		return nil
	})
	if err != nil {
		t.Fatalf("durable import returned an error: %v", err)
	}
	if len(readImportJournal(t, docs).Journal) != 1 {
		t.Fatal("fixture did not leave the journal on disk")
	}
	rows, err := v.BuildInventory(t.Context(), nil)
	if err != nil || len(rows) != 1 || rows[0].ID != vault.RowFor(id) {
		t.Fatalf("durably published row not offered: %+v, %v", rows, err)
	}
	if resolved, ok := v.ResolveRow(rows[0].ID, nil); !ok || resolved != id {
		t.Fatal("durably published row cannot be selected")
	}
	if _, err := v.Get(t.Context(), id); err != nil {
		t.Fatalf("durably published secret cannot be read: %v", err)
	}
}
