package transport

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/vault"
	"github.com/shady2k/nocx/internal/vault/file"
)

type configVaultHarness struct {
	t    *testing.T
	v    *vault.Vault
	ps   *profile.JSONStore
	dir  string
	ws   *WSServer
	conn *websocket.Conn
}

func newConfigVaultHarness(t *testing.T) *configVaultHarness {
	t.Helper()
	dir := t.TempDir()
	docStore := storage.NewDocumentStore(dir)

	reg, err := vault.NewRegistry(file.New(docStore, "vault-blob.json"))
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	v, err := vault.New(docStore, reg, logger)
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	t.Cleanup(v.Close)

	ps := profile.NewJSONStore(filepath.Join(dir, "p.json"))

	ws := NewWSServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)),
		WithProfileRepository(ps), WithGroupRepository(ps),
		WithCredentialStore(v),
		WithVaultLifecycle(v))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })

	return &configVaultHarness{t: t, v: v, ps: ps, dir: dir, ws: ws, conn: conn}
}

func (h *configVaultHarness) setupAndUnseal() {
	h.t.Helper()
	if _, err := h.v.Setup(h.t.Context(), vault.SetupRequest{Passphrase: "test"}); err != nil {
		h.t.Fatalf("Setup: %v", err)
	}
}

// The UI checks the vault state before profiles.create, but the vault can seal
// in between. The server owns the refusal: a duplicate carrying a secret row
// must fail with the canonical sealed shape and leave the profile store
// untouched.
func TestProfilesCreateRefusesSecretRowWhenVaultSealsBeforeWrite(t *testing.T) {
	h := newConfigVaultHarness(t)
	h.setupAndUnseal()

	mintResp := jsonrpcCall(t, h.conn, "secrets.savePassword", map[string]any{
		"password": "hunter2",
		"name":     "ops password",
	})
	var mint struct {
		Result struct {
			Row string `json:"row"`
		} `json:"result"`
		Error *rpcErrorReply `json:"error"`
	}
	if err := json.Unmarshal(mintResp, &mint); err != nil {
		t.Fatalf("secrets.savePassword unmarshal: %v\nraw: %s", err, mintResp)
	}
	if mint.Error != nil || mint.Result.Row == "" {
		t.Fatalf("secrets.savePassword failed: %s", mintResp)
	}

	original := profile.SSHProfile{
		Base: profile.Base{ID: "ssh:custom:original", Type: "ssh", Name: "original"},
		Options: profile.StoredSSHProfileOptions{
			Host:           "example.com",
			PasswordSecret: mint.Result.Row,
		},
	}
	createResp := jsonrpcCall(t, h.conn, "profiles.create", original)
	var created struct {
		Error *rpcErrorReply `json:"error"`
	}
	if err := json.Unmarshal(createResp, &created); err != nil {
		t.Fatalf("profiles.create unmarshal: %v\nraw: %s", err, createResp)
	}
	if created.Error != nil {
		t.Fatalf("profiles.create with open vault failed: %s", createResp)
	}

	h.v.Seal()
	if got := h.v.State(); got != vault.StateSealed {
		t.Fatalf("vault state = %v, want sealed", got)
	}

	duplicate := original
	duplicate.ID = "ssh:custom:copy"
	duplicate.Name = "copy"
	refusedResp := jsonrpcCall(t, h.conn, "profiles.create", duplicate)
	var refused struct {
		Error *rpcErrorReply `json:"error"`
	}
	if err := json.Unmarshal(refusedResp, &refused); err != nil {
		t.Fatalf("profiles.create unmarshal: %v\nraw: %s", err, refusedResp)
	}
	if refused.Error == nil {
		t.Fatalf("profiles.create while sealed succeeded: %s", refusedResp)
	}
	if refused.Error.Code != vaultSealedCode || refused.Error.Data == nil || refused.Error.Data.Reason != "vault-sealed" {
		t.Fatalf("error = %+v, want code %d reason vault-sealed", refused.Error, vaultSealedCode)
	}

	stored, err := h.ps.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	if len(stored) != 1 || stored[0].ID != original.ID {
		t.Fatalf("stored profiles = %+v, want only the original", stored)
	}
}

type rpcErrorReply struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    *struct {
		Reason string `json:"reason"`
	} `json:"data"`
}
