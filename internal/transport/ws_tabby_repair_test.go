package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/vault"
	"github.com/shady2k/nocx/internal/vault/file"
	"github.com/shady2k/nocx/internal/vault/vaulttest"
)

func tabbyRepairConnection(t *testing.T, ps *profile.JSONStore, secrets credential.MaterialStore, extra ...WSServerOption) *websocket.Conn {
	t.Helper()
	_, logger := logtest.New(t)
	options := []WSServerOption{
		WithProfileRepository(ps), WithGroupRepository(ps),
		WithProfileService(profile.NewProfileService(ps)), WithCredentialStore(secrets),
	}
	if len(extra) == 0 {
		options = append(options, withTestTabbyVault(secrets))
	}
	options = append(options, extra...)
	ws := NewWSServer(logger, newRegWithStub(logger), options...)
	if err := ws.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func tabbyWireResult(t *testing.T, raw []byte, schema string) json.RawMessage {
	t.Helper()
	var response struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Error) > 0 || len(response.Result) == 0 {
		t.Fatalf("RPC failed: %s", raw)
	}
	var value any
	if err := json.Unmarshal(response.Result, &value); err != nil {
		t.Fatal(err)
	}
	if err := loadSchema(t, schema).Validate(value); err != nil {
		t.Fatalf("wire result violates %s: %v", schema, err)
	}
	return response.Result
}

func tabbyWireError(t *testing.T, raw []byte) string {
	t.Helper()
	var response struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.Error == nil {
		t.Fatalf("expected error, got %s", raw)
	}
	return response.Error.Message
}

func tabbyRepairPreview(t *testing.T, conn *websocket.Conn, config, passphrase string) TabbyPreviewResponse {
	t.Helper()
	raw := jsonrpcCall(t, conn, "profiles.tabbyPreview", map[string]any{"config": config, "passphrase": passphrase})
	var preview TabbyPreviewResponse
	if err := json.Unmarshal(tabbyWireResult(t, raw, "profiles.tabbyPreview.schema.json"), &preview); err != nil {
		t.Fatal(err)
	}
	return preview
}

func TestTabbyImport_NativeEnvelopeWireContractsAndPasswordPrecedence(t *testing.T) {
	for _, wildcardFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("wildcard-first=%t", wildcardFirst), func(t *testing.T) {
			ps := profile.NewJSONStore(filepath.Join(t.TempDir(), "p.json"))
			secrets := newTestStore()
			conn := tabbyRepairConnection(t, ps, secrets)
			exact := `{"type":"ssh:password","key":{"user":"root","host":"shared.example","port":22},"value":"exact-password"}`
			wildcard := `{"type":"ssh:password","key":{"user":"root","host":"","port":22},"value":"fallback-password"}`
			ordered := exact + "," + wildcard
			if wildcardFirst {
				ordered = wildcard + "," + exact
			}
			plaintext := `{"config":{"profiles":[
					{"id":"shared-a","type":"ssh","name":"Shared A","options":{"host":"shared.example"}},
					{"id":"shared-b","type":"ssh","name":"Shared B","options":{"host":"shared.example"}},
					{"id":"inline-a","type":"ssh","name":"Inline A","options":{"host":"shared.example","password":"inline-password-a"}},
					{"id":"inline-b","type":"ssh","name":"Inline B","options":{"host":"shared.example","password":"inline-password-b"}},
					{"id":"fallback","type":"ssh","name":"Fallback","options":{"host":"other.example"}},
					{"id":"group","type":"ssh","name":"Grouped","group":"g","options":{"host":"group.example"}},
					{"id":"default","type":"ssh","name":"Default","options":{"host":"default.example","privateKeys":["/tmp/key-a","/tmp/key-b"]}}
				],"groups":[{"id":"g","name":"Group","defaults":{"ssh":{"options":{"port":2200,"user":"deployer"}}}}]},"secrets":[` + ordered + `,
					{"type":"ssh:password","key":{"user":"deployer","host":"group.example","port":2200},"value":"group-password"},
					{"type":"ssh:password","key":{"host":"default.example"},"value":"default-password"}
				]}`
			v := encryptTabbyVaultForTest(t, plaintext, "native-passphrase")
			config := fmt.Sprintf("version: 7\nencrypted: true\nvault:\n  version: %d\n  contents: %q\n  keySalt: %q\n  iv: %q\n", v.Version, v.Contents, v.KeySalt, v.IV)
			preview := tabbyRepairPreview(t, conn, config, "native-passphrase")
			if preview.ProfilesToImport != 7 || preview.GroupsToImport != 1 || preview.SecretsToImport != 6 || len(preview.Warnings) == 0 {
				t.Fatalf("incorrect preview: %+v", preview)
			}
			encoded, err := json.Marshal(preview)
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{"exact-password", "fallback-password", "inline-password-a", "inline-password-b", "group-password", "default-password", "native-passphrase", "/tmp/key-a", "/tmp/key-b"} {
				if bytes.Contains(encoded, []byte(private)) {
					t.Fatalf("preview leaked private source value %q", private)
				}
			}
			before, err := ps.LoadProfiles()
			if err != nil || len(before) != 0 {
				t.Fatalf("preview wrote profiles: %v, %v", before, err)
			}
			assertTabbySecretCount(t, secrets, 0)
			raw := jsonrpcCall(t, conn, "profiles.tabbyExecute", map[string]any{"planToken": preview.PlanToken})
			tabbyWireResult(t, raw, "profiles.tabbyExecute.schema.json")
			profiles, err := ps.LoadProfiles()
			if err != nil || len(profiles) != 7 {
				t.Fatalf("imported profiles: %d, %v", len(profiles), err)
			}
			want := map[string]string{"shared-a": "exact-password", "shared-b": "exact-password", "inline-a": "inline-password-a", "inline-b": "inline-password-b", "fallback": "fallback-password", "group": "group-password", "default": "default-password"}
			for _, p := range profiles {
				secret, err := secrets.Get(context.Background(), credential.SecretID(p.Options.PasswordSecret))
				if err != nil {
					t.Fatal(err)
				}
				if err := secret.Use(func(value []byte) error {
					if string(value) != want[p.ID] {
						t.Errorf("profile %s got wrong password binding", p.ID)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			assertTabbySecretCount(t, secrets, 6)
		})
	}
}

func assertTabbySecretCount(t *testing.T, store *memSecretStore, want int) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.m) != want {
		t.Fatalf("secret count = %d, want %d", len(store.m), want)
	}
}

func TestTabbyImport_InvalidMergeBeforeMint(t *testing.T) {
	for _, invalid := range []string{"missing ID", "missing host", "merged group cycle"} {
		t.Run(invalid, func(t *testing.T) {
			ps := profile.NewJSONStore(filepath.Join(t.TempDir(), "p.json"))
			svc := profile.NewProfileService(ps)
			if err := svc.SaveGroup(profile.ProfileGroup{ID: "parent", Name: "Parent"}); err != nil {
				t.Fatal(err)
			}
			if err := svc.SaveGroup(profile.ProfileGroup{ID: "child", ParentGroupID: "parent", Name: "Child"}); err != nil {
				t.Fatal(err)
			}
			secrets := newFailAfterStore(0)
			conn := tabbyRepairConnection(t, ps, secrets)
			config := "profiles:\n  - type: ssh\n    id: valid\n    name: Valid\n    options:\n      host: valid.example\n      password: inline-secret\n"
			switch invalid {
			case "missing ID":
				config += "  - type: ssh\n    options:\n      host: invalid.example\n"
			case "missing host":
				config += "  - type: ssh\n    id: invalid\n"
			case "merged group cycle":
				config += "groups:\n  - id: parent\n    parentGroupId: child\n    name: Parent\n"
			}
			tabbyWireError(t, jsonrpcCall(t, conn, "profiles.tabbyPreview", map[string]any{"config": config}))
			secrets.mu.Lock()
			calls := secrets.successes
			secrets.mu.Unlock()
			if calls != 0 {
				t.Fatalf("invalid merge attempted %d secret writes", calls)
			}
			profiles, err := ps.LoadProfiles()
			if err != nil || len(profiles) != 0 {
				t.Fatalf("invalid merge wrote profiles: %v, %v", profiles, err)
			}
		})
	}
}

type tabbyFailingDocument struct {
	storage.DocumentStore
	mu   sync.Mutex
	fail bool
}

func (s *tabbyFailingDocument) Write(name string, doc any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("config write refused")
	}
	return s.DocumentStore.Write(name, doc)
}

func (s *tabbyFailingDocument) setFailure(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = fail
}

func TestTabbyExecute_RevalidatesMergedTreeAfterPreview(t *testing.T) {
	ps := profile.NewJSONStore(filepath.Join(t.TempDir(), "p.json"))
	svc := profile.NewProfileService(ps)
	if err := svc.SaveGroup(profile.ProfileGroup{ID: "parent", Name: "Parent"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveGroup(profile.ProfileGroup{ID: "child", Name: "Child"}); err != nil {
		t.Fatal(err)
	}
	secrets := newTestStore()
	conn := tabbyRepairConnection(t, ps, secrets)
	config := "profiles:\n  - id: new\n    type: ssh\n    options:\n      host: new.example\n      password: private\ngroups:\n  - id: parent\n    name: Parent\n    parentGroupId: child\n"
	preview := tabbyRepairPreview(t, conn, config, "")
	if err := svc.SaveGroup(profile.ProfileGroup{ID: "child", Name: "Child", ParentGroupID: "parent"}); err != nil {
		t.Fatal(err)
	}
	tabbyWireError(t, jsonrpcCall(t, conn, "profiles.tabbyExecute", map[string]any{"planToken": preview.PlanToken}))
	assertTabbySecretCount(t, secrets, 0)
}

func TestTabbyImport_VaultRollbackRemovesCatalogueRows(t *testing.T) {
	docs := storage.NewDocumentStore(t.TempDir())
	registry, err := vault.NewRegistry(file.New(docs, "vault.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc := &tabbyFailingDocument{DocumentStore: storage.NewDocumentStore(t.TempDir()), fail: true}
	ps := profile.NewJSONStoreWithDocStore(doc, "p.json")
	v, err := vault.New(docs, registry, logtest.Slog(t), vault.WithImportCommitCheck(ps.ConfirmImport))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	if _, setupErr := v.Setup(context.Background(), vault.SetupRequest{Passphrase: "test-password"}); setupErr != nil {
		t.Fatal(setupErr)
	}
	oldID, err := v.CreateNamed(context.Background(), credential.NewSecret("keep"), vault.SecretMeta{Name: "Existing", Kind: vault.KindPassword})
	if err != nil {
		t.Fatal(err)
	}
	conn := tabbyRepairConnection(t, ps, v, WithVaultLifecycle(v))
	config := "profiles:\n  - id: new\n    type: ssh\n    name: New\n    options:\n      host: new.example\n      password: new-password\n"
	params := map[string]any{"config": config}
	message := tabbyWireError(t, previewAndExecuteTabby(t, conn, params))
	if !strings.Contains(message, "config write refused") {
		t.Fatalf("unexpected import failure: %s", message)
	}
	inventory, err := v.BuildInventory(context.Background(), nil)
	if err != nil || len(inventory) != 1 {
		t.Fatalf("rollback left vault catalogue rows: %v, %v", inventory, err)
	}
	if exists, existsErr := v.Exists(context.Background(), oldID); existsErr != nil || !exists {
		t.Fatalf("rollback deleted preexisting vault row: %v", existsErr)
	}
	doc.setFailure(false)
	tabbyWireResult(t, previewAndExecuteTabby(t, conn, params), "profiles.tabbyExecute.schema.json")
	inventory, err = v.BuildInventory(context.Background(), nil)
	if err != nil || len(inventory) != 2 {
		t.Fatalf("retry accumulated vault catalogue rows: %v, %v", inventory, err)
	}
}

func TestTabbyExecute_RequiresFreshPreviewForNewProfileAndGroupCollisions(t *testing.T) {
	ps := profile.NewJSONStore(filepath.Join(t.TempDir(), "p.json"))
	secrets := newTestStore()
	conn := tabbyRepairConnection(t, ps, secrets)
	config := `groups: [{id: team, name: Team}]
profiles:
 - {id: new, type: ssh, name: Imported, group: team, options: {host: new.example, password: private}}
`
	preview := tabbyRepairPreview(t, conn, config, "")
	if len(preview.Collisions) != 0 {
		t.Fatalf("unexpected initial collisions: %v", preview.Collisions)
	}
	svc := profile.NewProfileService(ps)
	if err := svc.SaveGroup(profile.ProfileGroup{ID: "team", Name: "Existing group"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveProfile(profile.SSHProfile{
		Base:    profile.Base{ID: "new", Name: "Existing profile", Group: "team"},
		Options: profile.StoredSSHProfileOptions{Host: "keep.example"},
	}); err != nil {
		t.Fatal(err)
	}
	execute := func(token string) []byte {
		return jsonrpcCall(t, conn, "profiles.tabbyExecute", map[string]any{"planToken": token})
	}
	refusal := execute(preview.PlanToken)
	tabbyWireError(t, refusal)
	if !bytes.Contains(refusal, []byte(`"reason":"tabby-preview-stale"`)) {
		t.Fatalf("stale plan was not identified: %s", refusal)
	}
	assertTabbySecretCount(t, secrets, 0)
	profiles, err := ps.LoadProfiles()
	if err != nil || len(profiles) != 1 || profiles[0].Options.Host != "keep.example" {
		t.Fatalf("stale confirmation changed an existing profile: %v, %v", profiles, err)
	}
	tabbyWireError(t, execute(preview.PlanToken))

	fresh := tabbyRepairPreview(t, conn, config, "")
	if len(fresh.Collisions) != 2 {
		t.Fatalf("fresh preview omitted collisions: %v", fresh.Collisions)
	}
	tabbyWireResult(t, execute(fresh.PlanToken), "profiles.tabbyExecute.schema.json")
	assertTabbySecretCount(t, secrets, 1)
}

func TestTabbyPreview_UsesTheSelectedVaultProvider(t *testing.T) {
	docs := storage.NewDocumentStore(t.TempDir())
	ps := profile.NewJSONStoreWithDocStore(docs, "p.json")
	registry, err := vault.NewRegistry(vaulttest.NewFakeWithID(vault.ProviderSystem), file.New(docs, "vault-file.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.New(docs, registry, logtest.Slog(t), vault.WithImportCommitCheck(ps.ConfirmImport))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	if _, err := v.Setup(t.Context(), vault.SetupRequest{Passphrase: "test-password"}); err != nil {
		t.Fatal(err)
	}
	if v.DefaultProvider() != vault.ProviderSystem {
		t.Fatal("system provider is not ready in the fixture")
	}
	if err := v.SetDefaultProvider(t.Context(), vault.ProviderFile); err != nil {
		t.Fatal(err)
	}
	conn := tabbyRepairConnection(t, ps, v, WithVaultLifecycle(v))
	config := "profiles: [{id: p, type: ssh, name: Example, options: {host: example, password: private}}]"
	preview := tabbyRepairPreview(t, conn, config, "")
	if preview.SecretProvider != "file" {
		t.Fatalf("destination = %q, want encrypted file", preview.SecretProvider)
	}
	if err := v.SetDefaultProvider(t.Context(), vault.ProviderSystem); err != nil {
		t.Fatal(err)
	}
	refusal := jsonrpcCall(t, conn, "profiles.tabbyExecute", map[string]any{"planToken": preview.PlanToken})
	tabbyWireError(t, refusal)
	if !bytes.Contains(refusal, []byte(`"reason":"tabby-preview-stale"`)) {
		t.Fatalf("provider change accepted without new preview: %s", refusal)
	}
}

func TestTabbyExecute_WithoutSecretsDoesNotWaitForVaultRecovery(t *testing.T) {
	docs := storage.NewDocumentStore(t.TempDir())
	ps := profile.NewJSONStoreWithDocStore(docs, "p.json")
	provider := vaulttest.NewFakeWithID(vault.ProviderFile)
	registry, err := vault.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.New(docs, registry, logtest.Slog(t), vault.WithImportCommitCheck(ps.ConfirmImport))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	if _, setupErr := v.Setup(t.Context(), vault.SetupRequest{Passphrase: "test-password"}); setupErr != nil {
		t.Fatal(setupErr)
	}
	secrets := []vault.ImportSecret{
		{Value: credential.NewSecret("orphan"), Meta: vault.SecretMeta{Name: "Pending", Kind: vault.KindPassword}},
	}
	unavailable := errors.New("provider temporarily unavailable")
	err = v.ImportSecrets(t.Context(), secrets, func(string, []credential.SecretID) error {
		provider.SetFailure(unavailable)
		return errors.New("old profile publication refused")
	})
	if !errors.Is(err, unavailable) {
		t.Fatalf("wanted a pending cleanup: %v", err)
	}
	conn := tabbyRepairConnection(t, ps, v, WithVaultLifecycle(v))
	config := "profiles: [{id: clear, type: ssh, name: Clear, options: {host: example}}]"
	preview := tabbyRepairPreview(t, conn, config, "")
	if preview.SecretsToImport != 0 {
		t.Fatalf("preview expected no secrets: %+v", preview)
	}
	tabbyWireResult(t, jsonrpcCall(t, conn, "profiles.tabbyExecute", map[string]any{"planToken": preview.PlanToken}), "profiles.tabbyExecute.schema.json")
	profiles, err := ps.LoadProfiles()
	if err != nil || len(profiles) != 1 || profiles[0].ID != "clear" {
		t.Fatalf("import without secrets: %+v, %v", profiles, err)
	}
}

func TestTabbyImport_RequiresThePreviewRPC(t *testing.T) {
	ps := profile.NewJSONStore(filepath.Join(t.TempDir(), "p.json"))
	conn := tabbyRepairConnection(t, ps, newTestStore())
	raw := jsonrpcCall(t, conn, "profiles.importTabby", map[string]any{
		"config": "profiles: [{id: direct, type: ssh, name: Direct, options: {host: example}}]",
	})
	tabbyWireError(t, raw)
	if !bytes.Contains(raw, []byte(`"code":-32601`)) {
		t.Fatalf("retired method still reachable: %s", raw)
	}
}

// The picker reads vault.inventory. The normal profile write must also reject
// the handle if a client submits it directly while rollback is pending.
func TestTabbyImport_ProvisionalRowsCannotBeBound(t *testing.T) {
	docs := &tabbyRollbackDocs{DocumentStore: storage.NewDocumentStore(t.TempDir())}
	ps := profile.NewJSONStoreWithDocStore(docs, "profiles.json")
	provider := file.New(docs, "vault-file.json")
	registry, err := vault.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.New(docs, registry, logtest.Slog(t), vault.WithImportCommitCheck(ps.ConfirmImport))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	const passphrase = "test-password"
	if _, setupErr := v.Setup(t.Context(), vault.SetupRequest{Passphrase: passphrase}); setupErr != nil {
		t.Fatal(setupErr)
	}
	conn := tabbyRepairConnection(t, ps, v, WithVaultLifecycle(v))
	const config = "profiles: [{id: pending, type: ssh, name: Pending, options: {host: pending.example, password: private}}]"
	preview := tabbyRepairPreview(t, conn, config, "")
	docs.refuseProfileAndFirstCleanup()
	message := tabbyWireError(t, jsonrpcCall(t, conn, "profiles.tabbyExecute", map[string]any{"planToken": preview.PlanToken}))
	if !strings.Contains(message, "profile write refused") || !strings.Contains(message, "cleanup write refused") {
		t.Fatalf("expected both write failures: %s", message)
	}

	var document vault.Document
	if found, readErr := docs.Read("vault.json", &document); !found || readErr != nil || len(document.Journal) != 1 {
		t.Fatalf("pending import journal: %+v, %v", document.Journal, readErr)
	}
	id := document.Journal[0].NewID
	row := vault.RowFor(id)
	inventory := func() []vault.InventoryEntry {
		t.Helper()
		raw := jsonrpcCall(t, conn, "vault.inventory", map[string]any{})
		var result struct {
			Entries []vault.InventoryEntry `json:"entries"`
		}
		if decodeErr := json.Unmarshal(tabbyWireResult(t, raw, "vault.inventory.schema.json"), &result); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		return result.Entries
	}
	if rows := inventory(); len(rows) != 0 {
		t.Fatalf("picker offered provisional rows: %+v", rows)
	}

	if _, getErr := v.Get(t.Context(), id); !errors.Is(getErr, vault.ErrSecretNotFound) {
		t.Fatalf("provisional value was readable through Vault: %v", getErr)
	}
	if _, ok := v.ResolveRow(row, []vault.CredentialInventory{{ID: "existing", SecretID: string(id)}}); ok {
		t.Fatal("an existing reference made a provisional row selectable")
	}

	docs.allowProfileWrites()
	create := func(row string) []byte {
		t.Helper()
		return jsonrpcCall(t, conn, "profiles.create", map[string]any{
			"id": "other", "type": "ssh", "name": "Other",
			"options": map[string]any{"host": "other.example", "passwordSecret": row},
		})
	}
	if message := tabbyWireError(t, create(row)); !strings.Contains(message, "unknown secret row") {
		t.Fatalf("direct binding was not refused by Vault: %s", message)
	}
	var created struct {
		Result *profile.SSHProfile `json:"result"`
	}
	if raw := create(""); json.Unmarshal(raw, &created) != nil || created.Result == nil {
		t.Fatalf("ordinary profile create failed: %s", raw)
	}

	v.Seal()
	if unsealErr := v.Unseal(t.Context(), vault.UnsealRequest{Passphrase: passphrase}); unsealErr != nil {
		t.Fatal(unsealErr)
	}
	if _, getErr := provider.Get(t.Context(), id); !errors.Is(getErr, vault.ErrSecretNotFound) {
		t.Fatalf("recovery left the unpublished value: %v", getErr)
	}
	profiles, err := ps.LoadProfiles()
	if err != nil || len(profiles) != 1 || profiles[0].Options.PasswordSecret != "" {
		t.Fatalf("recovery left a profile referencing the orphan: %+v, %v", profiles, err)
	}

	encrypted := encryptTabbyVaultForTest(t, `{"secrets":[
		{"type":"ssh:password","key":{"user":"deploy","host":"web.example.com","port":22},"value":"password"},
		{"type":"ssh:key-passphrase","key":{"hash":"test-key-hash"},"value":"passphrase"}
	]}`, "source")
	raw := previewAndExecuteTabby(t, conn, map[string]any{
		"config": buildImportConfigYAML(t, &encrypted, 0), "passphrase": "source",
	})
	tabbyWireResult(t, raw, "profiles.tabbyExecute.schema.json")
	rows := inventory()
	if len(rows) != 2 {
		t.Fatalf("committed secrets were not offered: %+v", rows)
	}
	kinds := make(map[string]string)
	for _, entry := range rows {
		resolved, ok := v.ResolveRow(entry.ID, nil)
		if !ok {
			t.Fatalf("committed row %q cannot be selected", entry.ID)
		}
		if _, err := v.Get(t.Context(), resolved); err != nil {
			t.Fatalf("committed value %q cannot be used: %v", entry.ID, err)
		}
		kinds[entry.Kind] = entry.OwnerID
	}
	passphraseOwner, hasPassphrase := kinds[vault.KindKeyPassphrase]
	if kinds[vault.KindPassword] == "" || !hasPassphrase || passphraseOwner != "" {
		t.Fatalf("expected a bound password and a standalone passphrase: %+v", rows)
	}
}

type tabbyRollbackDocs struct {
	storage.DocumentStore
	mu           sync.Mutex
	failProfile  bool
	cleanupWrite int
}

func (d *tabbyRollbackDocs) Write(name string, value any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if name == "profiles.json" && d.failProfile {
		return errors.New("profile write refused")
	}
	if name == "vault-file.json" && d.cleanupWrite > 0 {
		d.cleanupWrite--
		if d.cleanupWrite == 0 {
			return errors.New("cleanup write refused")
		}
	}
	return d.DocumentStore.Write(name, value)
}

func (d *tabbyRollbackDocs) refuseProfileAndFirstCleanup() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failProfile = true
	d.cleanupWrite = 2 // The import writes one value before its first cleanup attempt.
}

func (d *tabbyRollbackDocs) allowProfileWrites() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failProfile = false
}
