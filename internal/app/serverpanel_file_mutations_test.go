package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/serverpanel"
)

func TestPanelFileMutations_OverTheWireConformsToContract(t *testing.T) {
	ctx, logger := logtest.New(t)
	root := t.TempDir()
	source := filepath.Join(root, "source")
	folder := filepath.Join(root, "folder")
	destination := filepath.Join(folder, "destination")
	protected := filepath.Join(root, "protected")
	protectedPath := filepath.Join(protected, "entry")
	if err := os.WriteFile(source, []byte("contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(protected, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := content.Open(ctx, content.Config{
		Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	target := serverpanel.Request{
		Owner: 7, SessionID: "panel-files", Host: "localhost",
		ConnectionID: discovery.LocalTargetID, Module: "files",
	}
	floor := content.NewFloor(protected, "")
	effects := newPanelEffects(db.Ledger(), nil, agenttools.Registry{}, func() content.EffectPolicy {
		return content.EffectPolicy{MutateDestructive: content.EffectRow{Decision: content.DecisionPermit}}.WithFloor(floor)
	}, target)
	toasts := make(chan notify.Event, 4)
	effects.toast = func(_ context.Context, owner uint64, event notify.Event) error {
		if owner != target.Owner {
			t.Errorf("toast owner = %d, want %d", owner, target.Owner)
		}
		toasts <- event
		return nil
	}
	bridge := panelBridge{client: panelWritePeer(t, root), lifetime: ctx, target: target, effects: effects}
	socket, replies := openPolicySocket(t, ctx, target, bridge)
	schema := loadPanelFileContract(t)
	var id uint32
	call := func(op string, args map[string]string, wantError string) {
		t.Helper()
		id++
		values := make(map[string]any, len(args))
		for key, value := range args {
			values[key] = value
		}
		request := map[string]any{"op": op, "id": float64(id), "args": values}
		if err := schema.Validate(request); err != nil {
			t.Fatalf("%s request contract: %v", op, err)
		}
		if err := json.NewEncoder(socket).Encode(request); err != nil {
			t.Fatal(err)
		}
		var reply map[string]any
		if err := replies.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(reply); err != nil {
			t.Fatalf("%s reply contract: %v", op, err)
		}
		if reply["op"] != op || reply["id"] != float64(id) {
			t.Fatalf("mismatched reply: %v", reply)
		}
		if wantError == "" && reply["value"] != true || wantError != "" && reply["error"] != wantError {
			t.Fatalf("%s reply = %v, want successful mutation or error %q", op, reply, wantError)
		}
	}
	call("file.mkdir", map[string]string{"path": folder}, "")
	if info, err := os.Stat(folder); err != nil || !info.IsDir() {
		t.Fatalf("folder was not created: %v, %v", info, err)
	}
	call("file.mkdir", map[string]string{"path": folder}, "already_exists")
	call("file.rename", map[string]string{"from": source, "to": destination}, "")
	if data, err := os.ReadFile(destination); err != nil || string(data) != "contents" {
		t.Fatalf("destination = %q, %v", data, err)
	}
	if _, err := os.Lstat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renamed source still present: %v", err)
	}
	call("file.rename", map[string]string{"from": destination, "to": folder}, "already_exists")
	call("file.rename", map[string]string{"from": source, "to": destination}, "not_found")
	if len(toasts) != 0 {
		t.Fatal("filesystem errors were reported as policy refusals")
	}
	call("file.mkdir", map[string]string{"path": protectedPath}, "policy_denied")
	call("file.rename", map[string]string{"from": destination, "to": protectedPath}, "policy_denied")
	call("file.rename", map[string]string{"from": protectedPath, "to": source}, "policy_denied")
	if len(toasts) != 3 {
		t.Fatalf("got %d policy refusal toasts, want 3", len(toasts))
	}
	for range 3 {
		if toast := <-toasts; toast.Level != notify.LevelWarning || !strings.Contains(toast.Body, "protected by the floor") {
			t.Errorf("refusal toast = %+v", toast)
		}
	}
	if _, err := os.Lstat(protectedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("protected entry was changed: %v", err)
	}
	if data, err := os.ReadFile(destination); err != nil || string(data) != "contents" {
		t.Fatalf("denied rename changed the source: %q, %v", data, err)
	}
}

func loadPanelFileContract(t *testing.T) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.UseRegexpEngine(func(pattern string) (jsonschema.Regexp, error) {
		return regexp.Compile(strings.ReplaceAll(pattern, `\u0000`, `\x00`))
	})
	schema, err := compiler.Compile(filepath.Join("..", "..", "contracts", "serverpanel", "bridge.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	return schema
}
