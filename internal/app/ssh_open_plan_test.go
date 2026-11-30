package app

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/shady2k/nocx/internal/connection"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
)

func TestSSHOpenPlanKeepsTheAliasWhenAProfileSuppliesCredentials(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	if err := os.Mkdir(filepath.Join(root, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(root, ".ssh", "config")
	if err := os.WriteFile(configFile, []byte("Host work-alias\n  HostName work.example\n  User deploy\n  Port 2222\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepare := sshRouteTestPreparer(t, root, configFile)
	spec := transport.OpenSpec{Host: "work-alias"}
	initial, err := prepare(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Host != "work-alias" || initial.ProfileID != "" || initial.Config == nil ||
		initial.Config.ProfileID != "lookalike" || initial.Config.SecretID != "vault-password" {
		t.Fatalf("the alias must own the route while borrowing the matching credential: %+v", initial)
	}
	route := transport.SessionRouteOf(session.Config{
		Kind: session.KindRemote, Host: initial.Host, ProfileID: initial.ProfileID, Remote: initial.Config,
	})
	if route == nil || route.ProfileID != "" || route.Host != "work-alias" {
		t.Fatalf("the durable route must belong to the alias: %+v", route)
	}

	spec.Restore, spec.StoredRoute = true, route
	restored, err := prepare(t.Context(), spec)
	if err != nil || restored.Config == nil || restored.Config.SecretID != "" ||
		restored.Host != "work-alias" || restored.Config.User != "deploy" || restored.Config.Port != 2222 {
		t.Fatalf("restore did not keep the alias and its own configuration: %+v, %v", restored, err)
	}
	spec.Restore, spec.OpenPlain = false, true
	plain, err := prepare(t.Context(), spec)
	if err != nil || plain.Plain == nil || plain.Plain.Alias != "work-alias" || plain.ProfileID != "" ||
		plain.Plain.User != "" || plain.Plain.Port != 0 ||
		plain.HostConfig.User != "deploy" || plain.HostConfig.Port != 2222 {
		t.Fatalf("fallback did not keep the alias and its own configuration: %+v, %v", plain, err)
	}
}

func TestSSHOpenPlanRestoresV25AddressWithoutAdoptingAProfile(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "v25.db")
	key := make([]byte, 32)
	raw, err := driver.Open("file:"+path+"?vfs=adiantum", func(conn *sqlite3.Conn) error {
		return conn.Exec("PRAGMA hexkey='" + hex.EncodeToString(key) + "'")
	})
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("../content/testdata/schema_v25.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.ExecContext(ctx, string(schema)+`
		INSERT INTO workspaces (id, name, created_at) VALUES ('ws', 'Workspace', 2500);
		INSERT INTO tabs (id, workspace_id, name) VALUES ('tab', 'ws', 'SSH');
		INSERT INTO panes (id, tab_id, cwd, kind, endpoint) VALUES ('pane', 'tab', '/', 'ssh', 'deploy@work.example:2222');
		PRAGMA user_version=25;
	`)
	_ = raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	db, err := content.Open(ctx, content.Config{
		Path: path, Key: key,
		Budget: content.Budget{RetentionBytes: 1 << 20, DiskCeilingBytes: 16 << 20, CompactionFloor: 0.5},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	prepare := sshRouteTestPreparer(t, root, "")
	panes, err := db.Layout().Panes(ctx, "tab")
	if err != nil || len(panes) != 1 || panes[0].ProfileID != nil {
		t.Fatalf("migrated pane: %+v, %v", panes, err)
	}
	spec := transport.OpenSpec{PaneID: panes[0].ID, Host: "work.example", User: "deploy", Port: 2222, Restore: true}
	plan, err := prepare(ctx, spec)
	if err != nil || plan.Config == nil || plan.ProfileID != "" || plan.Config.ProfileID != "" ||
		plan.Config.CredentialID != "" || plan.Config.SecretID != "" || plan.Config.Secrets != nil {
		t.Fatalf("restore borrowed a credential from the lookalike: %+v, %v", plan, err)
	}
	cfg := session.Config{Kind: session.KindRemote, Host: plan.Host, ProfileID: plan.ProfileID, Remote: plan.Config}
	if bindErr := db.Ledger().BindSpawnedSession(ctx, content.Session{
		ID: "restored", PaneID: spec.PaneID, WorkspaceID: "ws", Route: transport.SessionRouteOf(cfg),
	}, ""); bindErr != nil {
		t.Fatal(bindErr)
	}
	panes, err = db.Layout().Panes(ctx, "tab")
	if err != nil || len(panes) != 1 || panes[0].ProfileID != nil {
		t.Fatalf("binding the restored session changed the old profile ID: %+v, %v", panes, err)
	}
}

func sshRouteTestPreparer(t *testing.T, root, configFile string) func(context.Context, transport.OpenSpec) (transport.SSHOpenPlan, error) {
	t.Helper()
	store := profile.NewJSONStore(filepath.Join(root, "profiles.json"))
	user, port, secret := "deploy", 2222, "vault-password"
	if err := store.CreateProfile(profile.SSHProfile{
		Base:    profile.Base{ID: "lookalike", Name: "Lookalike"},
		Options: profile.StoredSSHProfileOptions{Host: "work.example", User: &user, Port: &port, PasswordSecret: secret},
	}); err != nil {
		t.Fatal(err)
	}
	logger := log.NewSlogAdapter(nil)
	resolver := connection.NewResolver(store, store, nil, connection.WithConfigResolver(ssh.NewSSHConfigResolver(logger, configFile, "")))
	return prepareSSHOpen(resolver)
}

func newSSHTestWSServer(logger log.Logger, registry session.Registry, resolver transport.ProfileResolver, opts ...transport.WSServerOption) *transport.WSServer {
	ws := transport.NewWSServer(logger, registry, append(opts, transport.WithProfileResolver(resolver))...)
	ws.SetSSHOpenPreparer(func(_ context.Context, spec transport.OpenSpec) (transport.SSHOpenPlan, error) {
		if spec.ProfileID == "" {
			return transport.SSHOpenPlan{Host: spec.Host, Config: &ssh.ConnectConfig{User: spec.User, Port: spec.Port}}, nil
		}
		host, cfg, err := resolver.Resolve(spec.ProfileID)
		return transport.SSHOpenPlan{Host: host, ProfileID: spec.ProfileID, Config: cfg}, err
	})
	return ws
}
