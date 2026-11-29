package content

// THE 25 → 26 EDGE: a pane row remembers which saved connection it was opened
// from and the route it applies at (nocx-oalo1.9.2, carrying nocx-yrgxc).
//
// Built from testdata/schema_v25.sql — the released shape, not the current
// schema with its stamp lowered — because a fixture the current code produced
// would agree with the migration by construction.

import (
	"context"
	"path/filepath"
	"testing"
)

// aDatabaseAtSchema25 is a released-shape file carrying the rows a person
// would have: a local pane and an ssh pane recorded before the four columns
// existed, plus the tab and workspace that hold them.
func aDatabaseAtSchema25(t *testing.T, path string) {
	t.Helper()
	rawExec(t, path,
		releasedSchema(t, 25),
		`INSERT INTO workspaces (id, name, created_at) VALUES ('workspace-25', 'preserved workspace', 2500)`,
		`INSERT INTO tabs (id, workspace_id, name) VALUES ('tab-25', 'workspace-25', 'preserved tab')`,
		`INSERT INTO panes (id, tab_id, cwd, kind) VALUES ('pane-25-local', 'tab-25', '/srv/twenty-five', 'local')`,
		`INSERT INTO panes (id, tab_id, cwd, kind, endpoint) VALUES ('pane-25-ssh', 'tab-25', '/srv', 'ssh', 'deploy@srv-01:22')`,
		`PRAGMA user_version=25`,
	)
}

// THE HEADLINE: a released schema 25 database opens, lands on the current
// schema, and keeps every row — with the four new columns NULL, which is the
// honest state for a pane recorded before they existed.
func TestAReleasedSchema25DatabaseKeepsItsRowsThroughThePaneRouteRung(t *testing.T) {
	path := filepath.Join(t.TempDir(), "content.db")
	aDatabaseAtSchema25(t, path)

	db := openStore(t, path)
	if got := rawUserVersion(t, path); got != schemaVersion {
		t.Fatalf("schema stamp = %d, want the current %d", got, schemaVersion)
	}
	if got := rawString(t, path, `SELECT name FROM tabs WHERE id = 'tab-25'`); got != "preserved tab" {
		t.Errorf("tab row after migration = %q", got)
	}
	if got := rawString(t, path, `SELECT cwd FROM panes WHERE id = 'pane-25-local'`); got != "/srv/twenty-five" {
		t.Errorf("local pane row after migration = %q", got)
	}
	if got := rawString(t, path, `SELECT endpoint FROM panes WHERE id = 'pane-25-ssh'`); got != "deploy@srv-01:22" {
		t.Errorf("ssh pane endpoint after migration = %q", got)
	}
	// The four columns exist and are NULL on the rows that predate them: a
	// pane recorded then was opened from something this build cannot name, and
	// inventing a route would be a claim about where it applies that nothing
	// measured.
	for _, column := range []string{"profile_id", "ssh_host", "ssh_port", "ssh_user"} {
		if got := rawString(t, path,
			`SELECT coalesce(`+column+`, 'NULL') FROM panes WHERE id = 'pane-25-ssh'`); got != "NULL" {
			t.Errorf("panes.%s on a migrated row = %q, want NULL", column, got)
		}
	}

	// And the store works on a file that got here by migration: a pane written
	// through the repository keeps the route beside the endpoint, and reads
	// back with it.
	ctx := context.Background()
	profile := "profile-25"
	host, user, port := "srv-01", "deploy", 2222
	written, err := db.Layout().CreatePane(ctx, Pane{
		ID: "pane-after", TabID: "tab-25", Cwd: "/srv/after", Kind: PaneSSH,
		Endpoint: paneStrPtr("deploy@srv-01:2222"), ProfileID: &profile,
		SSHHost: &host, SSHPort: &port, SSHUser: &user, SizeShare: 1,
	})
	if err != nil {
		t.Fatalf("CreatePane on a migrated file: %v", err)
	}
	if written.Object.ProfileID == nil || *written.Object.ProfileID != profile {
		t.Fatalf("the row that came back lost its profile: %+v", written.Object)
	}
	panes, err := db.Layout().Panes(ctx, "tab-25")
	if err != nil {
		t.Fatalf("Panes: %v", err)
	}
	var after Pane
	for _, p := range panes {
		if p.ID == "pane-after" {
			after = p
		}
	}
	if after.ID == "" {
		t.Fatalf("the pane written through the migrated file is not in its tab: %+v", panes)
	}
	if after.SSHPort == nil || *after.SSHPort != 2222 || after.SSHHost == nil || *after.SSHHost != "srv-01" {
		t.Fatalf("the route did not survive the write: %+v", after)
	}

	// A fresh file and this migrated one are the same shape.
	wantDigest, _, err := shapeOfDDL(ctx, schemaV1)
	if err != nil {
		t.Fatalf("fresh shape: %v", err)
	}
	conn, done := rawConn(t, path)
	defer done()
	objects, err := sqliteSchemaObjects(ctx, conn)
	if err != nil {
		t.Fatalf("migrated shape: %v", err)
	}
	if got := schemaObjectsDigest(objects); got != wantDigest {
		t.Errorf("migrated schema digest = %s, fresh = %s", got, wantDigest)
	}
}

// The fixture really is the shape the pin says it is, so the pin cannot be
// satisfied by a fixture that silently matches the current schema instead.
func TestSchema25FixtureIsThePinnedShape(t *testing.T) {
	digest, _, err := shapeOfDDL(context.Background(), releasedSchema(t, 25))
	if err != nil {
		t.Fatalf("v25 shape: %v", err)
	}
	if digest != schemaShapeDigests[25] {
		t.Fatalf("testdata/schema_v25.sql digest = %s, pinned %s", digest, schemaShapeDigests[25])
	}
}

func paneStrPtr(s string) *string { return &s }
