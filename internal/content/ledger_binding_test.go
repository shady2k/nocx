package content_test

// The binding an open writes for a spawned session, and the pane it may later
// gain (design §5.2, nocx-oalo1.8.3).
//
// THE DEFECT THESE PIN. An open order spawns a hidden candidate and starts its
// lifecycle leg before anything records the session; content then refuses the
// first frame with ErrLifecycleCursorMissing and the lane halts. The row must
// therefore be writable the moment the spawn answers, with no pane yet — and a
// pane is the winner's, so the row is completed, never rewritten.

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/content"
)

// rowsAsALaterCoordinatorSeesThem reads the table the way a restart does: a
// second store opened over the same file. Reconcile().Pending answers from the
// snapshot taken at Open, which is exactly the carried-over set a cold start
// judges.
func rowsAsALaterCoordinatorSeesThem(t *testing.T, path string) map[string]content.PendingSession {
	t.Helper()
	db, err := content.Open(context.Background(), content.Config{
		Path:   path,
		Key:    testKey(),
		Budget: testBudget,
	})
	if err != nil {
		t.Fatalf("reopen content: %v", err)
	}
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

func TestBindSpawnedSessionWritesTheRowAndDropsItsClaim(t *testing.T) {
	_, led, path := newLedgerAt(t)
	ctx := context.Background()
	zero := uint64(0)
	if err := led.CreateSession(ctx, content.Session{
		ID: "spawn-claim-1", WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-bind-1",
	}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-hidden-1", LifecycleApplied: &zero,
	}, "spawn-claim-1"); err != nil {
		t.Fatalf("binding the spawned session: %v", err)
	}
	rows := rowsAsALaterCoordinatorSeesThem(t, path)
	if _, ok := rows["spawn-claim-1"]; ok {
		t.Error("the claim outlived the binding that supersedes it")
	}
	row, ok := rows["sess-hidden-1"]
	if !ok {
		t.Fatalf("no binding for the spawned session; rows are %v", rows)
	}
	if row.PaneID != "" {
		t.Errorf("the hidden session records pane %q; the pane is the winner's", row.PaneID)
	}
	if row.LifecycleApplied == nil || *row.LifecycleApplied != 0 {
		t.Errorf("lifecycle cursor = %v, want 0 — the leg starts at the stream's head", row.LifecycleApplied)
	}
}

func TestBindSpawnedSessionCompletesThePaneAndNeverRewritesIt(t *testing.T) {
	_, led, path := newLedgerAt(t)
	ctx := context.Background()
	zero := uint64(0)
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-winner-1", WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-winner-1",
		LifecycleApplied: &zero,
	}, ""); err != nil {
		t.Fatalf("binding the hidden row: %v", err)
	}
	// THE WINNER COMPLETES THE SAME ROW.
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-winner-1", WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-winner-1",
		LifecycleApplied: &zero,
	}, ""); err != nil {
		t.Fatalf("completing the pane: %v", err)
	}
	rows := rowsAsALaterCoordinatorSeesThem(t, path)
	if got := rows["sess-winner-1"].PaneID; got != "pane-winner-1" {
		t.Fatalf("pane = %q, want pane-winner-1", got)
	}
	// A REPEAT DOES NOT TAKE A PANE ANOTHER ROW ALREADY NAMES.
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-winner-1", WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-somebody-else",
	}, ""); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	rows = rowsAsALaterCoordinatorSeesThem(t, path)
	if got := rows["sess-winner-1"].PaneID; got != "pane-winner-1" {
		t.Fatalf("a repeat rewrote the pane to %q", got)
	}
}

func TestBindSpawnedSessionIsIdempotentBySessionID(t *testing.T) {
	_, led, path := newLedgerAt(t)
	ctx := context.Background()
	zero := uint64(0)
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-repeat-1", WorkspaceID: content.DefaultWorkspaceID, LifecycleApplied: &zero,
	}, ""); err != nil {
		t.Fatalf("first binding: %v", err)
	}
	// THE CURSOR MOVES with a frame; a repeated spawn must not reset it.
	cursor := uint64(41)
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-repeat-1", WorkspaceID: content.DefaultWorkspaceID, LifecycleApplied: &cursor,
	}, ""); err != nil {
		t.Fatalf("repeat binding: %v", err)
	}
	rows := rowsAsALaterCoordinatorSeesThem(t, path)
	got := rows["sess-repeat-1"].LifecycleApplied
	if got == nil || *got != 0 {
		t.Fatalf("lifecycle cursor = %v, want the row's own 0 — a repeat is not a new binding", got)
	}
}

func TestSwapSessionPaneMovesThePaneAndLeavesTheOldRowForTeardown(t *testing.T) {
	_, led, path := newLedgerAt(t)
	ctx := context.Background()
	zero := uint64(0)
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-plain-1", WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-swap-1",
		LifecycleApplied: &zero,
	}, ""); err != nil {
		t.Fatalf("plain binding: %v", err)
	}
	if err := led.BindSpawnedSession(ctx, content.Session{
		ID: "sess-integrated-1", WorkspaceID: content.DefaultWorkspaceID, LifecycleApplied: &zero,
	}, ""); err != nil {
		t.Fatalf("integrated binding: %v", err)
	}
	if err := led.SwapSessionPane(ctx, "pane-swap-1", "sess-plain-1", "sess-integrated-1"); err != nil {
		t.Fatalf("swap: %v", err)
	}
	rows := rowsAsALaterCoordinatorSeesThem(t, path)
	if got := rows["sess-integrated-1"].PaneID; got != "pane-swap-1" {
		t.Fatalf("the integrated session records pane %q, want pane-swap-1", got)
	}
	if got := rows["sess-plain-1"].PaneID; got != "" {
		t.Fatalf("the replaced plain session still records pane %q", got)
	}
	// A pane the old row does not name is refused and nothing moves.
	if err := led.SwapSessionPane(ctx, "pane-swap-1", "sess-plain-1", "sess-integrated-1"); err == nil {
		t.Fatal("a swap from a row that no longer names the pane succeeded")
	}
}

func TestBindSpawnedSessionKeepsTheExplicitProfileForPaneRestore(t *testing.T) {
	db, led, _ := newLedgerAt(t)
	ctx := t.Context()
	seedWorkspace(t, db.Layout(), "ws-ssh", "tab-ssh", "initial-pane")
	pane := content.Pane{
		ID: "pane-ssh", TabID: "tab-ssh", Cwd: "/", Kind: content.PaneSSH, SizeShare: 1,
		Endpoint: str("deploy@workbox"), SSHHost: str("workbox"), ProfileID: str("original-profile"),
	}
	if _, err := db.Layout().CreatePane(ctx, pane); err != nil {
		t.Fatal(err)
	}
	bind := func(id, profile string, port int) {
		t.Helper()
		if err := led.BindSpawnedSession(ctx, content.Session{
			ID: id, PaneID: pane.ID, ProfileID: profile,
			Route: &content.SessionRoute{Host: "workbox", ProfileID: profile, User: "deploy", Port: port},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	bind("first", "original-profile", 2222)
	bind("replacement", "different-profile", 3333)
	panes, err := db.Layout().Panes(ctx, pane.TabID)
	if err != nil {
		t.Fatal(err)
	}
	for _, saved := range panes {
		if saved.ID != pane.ID {
			continue
		}
		if saved.ProfileID == nil || *saved.ProfileID != "original-profile" ||
			saved.SSHPort == nil || *saved.SSHPort != 2222 {
			t.Fatalf("restore identity changed: %+v", saved)
		}
		return
	}
	t.Fatal("missing SSH pane")
}
