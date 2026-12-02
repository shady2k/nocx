package app

// WHAT A RESTART DOES WITH THE OPEN ORDER'S ROWS (design §5.2,
// nocx-oalo1.8.3).
//
// The order writes rows before it knows which shell a pane will show, so a
// coordinator that died mid-race leaves three shapes behind. Each one is a
// distinct question at the next start:
//
//   - a claim with no session id: a spawn nobody can name, which must never
//     become a race a later process resumes;
//   - the plain shell holding the pane with a live hidden candidate beside it:
//     only the shell ON the pane is taken back;
//   - the swap committed and the plain shell not yet closed: only the shell
//     that records the pane is taken back, with the cursor it stored.
//
// These tests build the rows the order writes, reopen the store the way a cold
// start does, and assert the two facts a resume is decided by: which row
// records the pane, and what cursor it kept.

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/content"
)

// restartStore opens a store at path with the key every stand here uses.
func restartStore(t *testing.T, path string) content.ContentDB {
	t.Helper()
	db, err := content.Open(context.Background(), content.Config{
		Path:   path,
		Key:    make([]byte, 32),
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
	})
	if err != nil {
		t.Fatalf("open content: %v", err)
	}
	return db
}

// pendingAfterRestart answers the carried-over set the way a cold start reads
// it: the first store writes, the second one is opened over the same file and
// its Reconcile snapshot is the one the pass judges.
func pendingAfterRestart(t *testing.T, path string) map[string]content.PendingSession {
	t.Helper()
	db := restartStore(t, path)
	defer func() { _ = db.Close() }()
	pending, err := db.Reconcile().Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	out := make(map[string]content.PendingSession, len(pending))
	for _, p := range pending {
		out[p.SessionID] = p
	}
	return out
}

func TestARestartResumesOnlyTheSessionThatRecordsThePane(t *testing.T) {
	ctx := context.Background()
	zero := uint64(0)

	t.Run("a claim without a session id is not a race to resume", func(t *testing.T) {
		path := t.TempDir() + "/content.db"
		db := restartStore(t, path)
		if err := db.Ledger().CreateSession(ctx, content.Session{
			ID: "spawn-crashed", WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-crashed",
		}); err != nil {
			t.Fatalf("claim: %v", err)
		}
		_ = db.Close()

		rows := pendingAfterRestart(t, path)
		claim, ok := rows["spawn-crashed"]
		if !ok {
			t.Fatalf("the claim is not carried over; rows are %v", rows)
		}
		if claim.Generation != "" {
			t.Fatalf("a claim carried generation %q: it names a request, never an id space", claim.Generation)
		}
		if resumable(claim) {
			t.Fatal("a claim with no session id would be resumed as a shell")
		}
	})

	t.Run("a live hidden candidate beside a shown plain shell is not resumed", func(t *testing.T) {
		path := t.TempDir() + "/content.db"
		db := restartStore(t, path)
		led := db.Ledger()
		// The plain shell was recorded and then shown.
		if err := led.BindSpawnedSession(ctx, content.Session{
			ID: "sess-plain-shown", Generation: "gen-local",
			WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-restart",
			LifecycleApplied: &zero,
		}, ""); err != nil {
			t.Fatalf("plain binding: %v", err)
		}
		// The integrated attempt is alive behind it and holds no pane.
		if err := led.BindSpawnedSession(ctx, content.Session{
			ID: "sess-hidden-live", Generation: "gen-local", Host: "host.example",
			WorkspaceID: content.DefaultWorkspaceID, LifecycleApplied: &zero,
		}, "spawn-restart"); err != nil {
			t.Fatalf("hidden binding: %v", err)
		}
		_ = db.Close()

		rows := pendingAfterRestart(t, path)
		if !resumable(rows["sess-plain-shown"]) {
			t.Fatal("the shell that records the pane would not be taken back")
		}
		if resumable(rows["sess-hidden-live"]) {
			t.Fatal("a hidden candidate that records no pane would be taken back")
		}
	})

	t.Run("a committed swap resumes the proved shell with its cursor", func(t *testing.T) {
		path := t.TempDir() + "/content.db"
		db := restartStore(t, path)
		led := db.Ledger()
		if err := led.BindSpawnedSession(ctx, content.Session{
			ID: "sess-plain-replaced", Generation: "gen-local",
			WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-restart",
			LifecycleApplied: &zero,
		}, ""); err != nil {
			t.Fatalf("plain binding: %v", err)
		}
		if err := led.BindSpawnedSession(ctx, content.Session{
			ID: "sess-integrated-proved", Generation: "gen-local", Host: "host.example",
			WorkspaceID: content.DefaultWorkspaceID, LifecycleApplied: &zero,
		}, ""); err != nil {
			t.Fatalf("integrated binding: %v", err)
		}
		// The frame that proved it moved the cursor; the swap then moved the
		// pane, and the plain row was left for its teardown.
		if err := led.ApplyLifecycleFrame(ctx, "sess-integrated-proved", 42, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("applying the proof frame: %v", err)
		}
		if err := led.SwapSessionPane(ctx, "pane-restart", "sess-plain-replaced", "sess-integrated-proved"); err != nil {
			t.Fatalf("swap: %v", err)
		}
		_ = db.Close()

		rows := pendingAfterRestart(t, path)
		if !resumable(rows["sess-integrated-proved"]) {
			t.Fatal("the proved shell that records the pane would not be taken back")
		}
		if resumable(rows["sess-plain-replaced"]) {
			t.Fatal("the replaced plain shell would be taken back beside the winner")
		}
		cursor, ok, err := restartStore(t, path).Ledger().LifecycleCursor(ctx, "sess-integrated-proved")
		if err != nil || !ok || cursor != 42 {
			t.Fatalf("the proved shell's cursor is (%d, %v, %v), want 42 with a row that records it", cursor, ok, err)
		}
	})
}
