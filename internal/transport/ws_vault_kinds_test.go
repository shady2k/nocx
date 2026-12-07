package transport

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/vault"
)

func TestVaultSudoPassword_OverTheWireConformsToContract(t *testing.T) {
	h := newInventoryHarness(t)
	h.setupAndUnseal()
	params := vaultCreateSecretParams{
		Name: "maintenance", Kind: vault.KindSudoPassword, Value: "fixture sudo",
		SudoBinding: &vault.SudoBinding{Host: "SSH.example.test", Port: 2222, Account: "deploy"},
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	validateJSON(t, loadSchema(t, "vault.createSecret.params.schema.json"), raw, "bound creation params")
	resp := jsonrpcCall(t, h.conn, "vault.createSecret", params)
	validateJSON(t, loadSchema(t, "vault.createSecret.schema.json"), decodeCreateSecretResult(t, resp), "bound create result")
	resp = jsonrpcCall(t, h.conn, "vault.inventory", map[string]any{})
	var envelope struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(resp, &envelope); err != nil {
		t.Fatal(err)
	}
	validateJSON(t, loadSchema(t, "vault.inventory.schema.json"), envelope.Result, "bound inventory result")
	var inventory struct {
		Entries []vault.InventoryEntry `json:"entries"`
	}
	if err := json.Unmarshal(envelope.Result, &inventory); err != nil {
		t.Fatal(err)
	}
	if len(inventory.Entries) != 1 {
		t.Fatalf("inventory rows: %d", len(inventory.Entries))
	}
	entry := inventory.Entries[0]
	if entry.Kind != vault.KindSudoPassword || entry.SudoBinding == nil ||
		*entry.SudoBinding != (vault.SudoBinding{Host: "ssh.example.test", Port: 2222, Account: "deploy"}) ||
		strings.Contains(string(resp), params.Value) {
		t.Fatal("inventory did not expose only the normalized binding and metadata")
	}
	h.createProfile(profile.SSHProfile{
		Base:    profile.Base{ID: "ssh:sudo:1", Name: "maintenance", Type: "ssh"},
		Options: profile.StoredSSHProfileOptions{Host: "ssh.example.test", User: profile.Ptr("deploy")},
	})
	denied := jsonrpcCall(t, h.conn, "profiles.patch", map[string]any{
		"id": "ssh:sudo:1", "set": map[string]any{"options.passwordSecret": entry.ID},
	})
	if !isErrorResponse(t, denied) || !strings.Contains(string(denied), "unknown secret row") {
		t.Fatal("SSH profile did not refuse the sudo password row")
	}
}

func TestVaultAPIToken_CreateInventoryRenameReplaceDelete(t *testing.T) {
	h := newInventoryHarness(t)
	h.setupAndUnseal()

	createResp := jsonrpcCall(t, h.conn, "vault.createSecret", map[string]any{
		"name":  "service token",
		"kind":  "api-token",
		"value": "token-one",
	})
	if isErrorResponse(t, createResp) {
		t.Fatalf("vault.createSecret: %s", string(createResp))
	}

	inv := h.callInventory()
	if len(inv.Entries) != 1 {
		t.Fatalf("inventory entries = %d, want 1", len(inv.Entries))
	}
	entry := inv.Entries[0]
	if entry.Kind != "api-token" {
		t.Fatalf("inventory kind = %q, want %q", entry.Kind, "api-token")
	}

	renameResp := jsonrpcCall(t, h.conn, "vault.renameSecret", map[string]any{
		"id":   entry.ID,
		"name": "renamed service token",
	})
	if isErrorResponse(t, renameResp) {
		t.Fatalf("vault.renameSecret: %s", string(renameResp))
	}

	replaceResp := jsonrpcCall(t, h.conn, "vault.replaceSecret", map[string]any{
		"id":    entry.ID,
		"value": "token-two",
	})
	if isErrorResponse(t, replaceResp) {
		t.Fatalf("vault.replaceSecret: %s", string(replaceResp))
	}

	inv = h.callInventory()
	if len(inv.Entries) != 1 {
		t.Fatalf("inventory entries after replace = %d, want 1", len(inv.Entries))
	}
	if got := inv.Entries[0]; got.ID != entry.ID || got.Name != "renamed service token" || got.Kind != "api-token" {
		t.Fatalf("inventory after rename/replace = %+v, want same row with renamed api-token", got)
	}

	deleteResp := jsonrpcCall(t, h.conn, "vault.deleteSecret", map[string]any{"id": entry.ID})
	if isErrorResponse(t, deleteResp) {
		t.Fatalf("vault.deleteSecret: %s", string(deleteResp))
	}
	if inv = h.callInventory(); len(inv.Entries) != 0 {
		t.Fatalf("inventory entries after delete = %d, want 0", len(inv.Entries))
	}
}

func TestVaultCreateSecret_RejectsRowLookingNameBeforeWriting(t *testing.T) {
	h := newInventoryHarness(t)
	h.setupAndUnseal()

	resp := jsonrpcCall(t, h.conn, "vault.createSecret", map[string]any{
		"name":  "secrow:foo",
		"kind":  "api-token",
		"value": "token",
	})
	assertRowLookingNameError(t, resp, "vault.createSecret")
	if inv := h.callInventory(); len(inv.Entries) != 0 {
		t.Fatalf("inventory entries after refused create = %d, want 0", len(inv.Entries))
	}
}

func TestVaultRenameSecret_RejectsRowLookingNameBeforeWriting(t *testing.T) {
	h := newInventoryHarness(t)
	h.setupAndUnseal()

	createResp := jsonrpcCall(t, h.conn, "vault.createSecret", map[string]any{
		"name":  "old name",
		"kind":  "api-token",
		"value": "token",
	})
	if isErrorResponse(t, createResp) {
		t.Fatalf("vault.createSecret: %s", string(createResp))
	}
	inv := h.callInventory()
	if len(inv.Entries) != 1 {
		t.Fatalf("precondition inventory entries = %d, want 1", len(inv.Entries))
	}
	row := inv.Entries[0].ID

	resp := jsonrpcCall(t, h.conn, "vault.renameSecret", map[string]any{
		"id":   row,
		"name": "secrow:foo",
	})
	assertRowLookingNameError(t, resp, "vault.renameSecret")

	inv = h.callInventory()
	if len(inv.Entries) != 1 {
		t.Fatalf("inventory entries after refused rename = %d, want 1", len(inv.Entries))
	}
	if inv.Entries[0].Name != "old name" {
		t.Fatalf("name after refused rename = %q, want %q", inv.Entries[0].Name, "old name")
	}
}

func TestVaultNamesContainingRowPrefixLaterAreAccepted(t *testing.T) {
	h := newInventoryHarness(t)
	h.setupAndUnseal()

	createResp := jsonrpcCall(t, h.conn, "vault.createSecret", map[string]any{
		"name":  "my secrow:thing",
		"kind":  "api-token",
		"value": "token",
	})
	if isErrorResponse(t, createResp) {
		t.Fatalf("vault.createSecret: %s", string(createResp))
	}
	inv := h.callInventory()
	if len(inv.Entries) != 1 || inv.Entries[0].Name != "my secrow:thing" {
		t.Fatalf("inventory after containing-prefix create = %+v, want one accepted name", inv.Entries)
	}

	resp := jsonrpcCall(t, h.conn, "vault.renameSecret", map[string]any{
		"id":   inv.Entries[0].ID,
		"name": "renamed secrow:thing",
	})
	if isErrorResponse(t, resp) {
		t.Fatalf("vault.renameSecret containing prefix: %s", string(resp))
	}
}

func assertRowLookingNameError(t *testing.T, raw json.RawMessage, method string) {
	t.Helper()
	var envelope struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("%s response: %v\nraw: %s", method, err, string(raw))
	}
	if envelope.Error == nil {
		t.Fatalf("%s accepted a display name that looks like a row handle", method)
	}
	if want := "secret name must not begin with secrow:"; !strings.Contains(envelope.Error.Message, want) {
		t.Fatalf("%s error = %q, want it to contain %q", method, envelope.Error.Message, want)
	}
}
