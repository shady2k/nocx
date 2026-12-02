package transport

// The durable claim a remote open writes before it spawns (L7), and the one
// fact this stage adds to it (nocx-oalo1.8.7, design §5.2): the install
// generation whose idempotency-key table will settle the request.
//
// A claim names a REQUEST — its row has no session id space, which is what
// lets reconciliation tell it from a binding — and the key is the row's own id.
// The generation cannot be derived later: by the time a restart comes back for
// the row, the installed helper may be a different build, and the key table
// that knows the answer belongs to the daemon that was serving when the claim
// was written.

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
)

// claimNamingHelper is the opener's claim-time half: a helper that can name the
// generation it will spawn under. OpenHosted is never reached here — claimSpawn
// runs before the dial — so a call to it is a bug in the test.
type claimNamingHelper struct{ generation string }

func (claimNamingHelper) OpenHosted(context.Context, session.Config, string) (HostedSessionOpen, bool, error) {
	panic("the claim test never opens a session")
}

func (h claimNamingHelper) ClaimGeneration() string { return h.generation }

// claimOpenStore opens the store a claim is written into, the way the
// composition root does.
func claimOpenStore(t *testing.T, path string) content.ContentDB {
	t.Helper()
	db, err := content.Open(context.Background(), content.Config{
		Path:   path,
		Key:    make([]byte, 32),
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		Logger: log.NewSlogAdapter(nil),
	})
	if err != nil {
		t.Fatalf("content.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// claimsWritten closes the opening incarnation's store and reads the claims
// back through one opened afresh, which is the only way the carried-over set
// exists: it is computed at Open, so this incarnation's OWN writes are not in
// it.
func claimsWritten(t *testing.T, db content.ContentDB, path string) []content.PendingSession {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Fatalf("close the opening incarnation's store: %v", err)
	}
	reopened := claimOpenStore(t, path)
	pending, err := reopened.Reconcile().Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	return pending
}

// TestARemoteOpensClaimRecordsTheGenerationItsSpawnWillRide — a remote open
// with a pane writes TWO claims (the integrated attempt and the plain
// fallback, whose keys are one and "-plain"), both under the same install
// generation.
func TestARemoteOpensClaimRecordsTheGenerationItsSpawnWillRide(t *testing.T) {
	path := filepath.Join(t.TempDir(), "content.db")
	db := claimOpenStore(t, path)
	o := &sessionOpener{
		ledger: db.Ledger(),
		helper: claimNamingHelper{generation: "generation-of-this-install"},
	}
	key, claim, err := o.claimSpawn(context.Background(), OpenSpec{
		Kind: "ssh", Host: "host.example", PaneID: reclaimPane,
	}, content.DefaultWorkspaceID)
	if err != nil {
		t.Fatalf("claimSpawn: %v", err)
	}
	if key == "" || claim == nil {
		t.Fatal("a remote open with a pane minted no claim")
	}
	// THE CARRIER'S WRITE, exactly as a spawn does immediately before its RPC:
	// both attempts are two requests, each with its own row.
	ctx := withDurableSpawnClaim(context.Background(), claim)
	for _, id := range []string{key, key + "-plain"} {
		if err := WriteSpawnClaim(ctx, content.Session{
			ID: id, ClaimGeneration: "generation-of-this-install",
		}); err != nil {
			t.Fatalf("WriteSpawnClaim(%s): %v", id, err)
		}
	}

	pending := claimsWritten(t, db, path)
	if len(pending) != 2 {
		t.Fatalf("the open wrote %d claims, want the two attempts it may spawn: %+v", len(pending), pending)
	}
	want := map[string]bool{key: false, key + "-plain": false}
	for _, p := range pending {
		if _, ok := want[p.SessionID]; !ok {
			t.Fatalf("an unexpected claim row %q", p.SessionID)
		}
		want[p.SessionID] = true
		if p.ClaimGeneration != "generation-of-this-install" {
			t.Fatalf("claim %q records generation %q, want the install the spawn will ride", p.SessionID, p.ClaimGeneration)
		}
		if p.Generation != "" {
			t.Fatalf("claim %q carries a session generation %q: a claim that looks like a binding is one "+
				"reconciliation would try to adopt", p.SessionID, p.Generation)
		}
		if p.PaneID != reclaimPane {
			t.Fatalf("claim %q records pane %q, want %q", p.SessionID, p.PaneID, reclaimPane)
		}
	}
	for id, seen := range want {
		if !seen {
			t.Fatalf("the claim %q was not written", id)
		}
	}
}

// TestAnOpenerThatCannotNameItsGenerationWritesNoClaimGeneration — the
// conservative half: a claim with no generation is never asked about by key,
// because nobody can say whose key table to ask. It waits for the age bound.
func TestAnOpenerThatCannotNameItsGenerationWritesNoClaimGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "content.db")
	db := claimOpenStore(t, path)
	o := &sessionOpener{
		ledger: db.Ledger(),
		helper: namelessHelper{},
	}
	key, claim, err := o.claimSpawn(context.Background(), OpenSpec{
		Kind: "ssh", Host: "host.example", PaneID: reclaimPane,
	}, content.DefaultWorkspaceID)
	if err != nil {
		t.Fatalf("claimSpawn: %v", err)
	}
	ctx := withDurableSpawnClaim(context.Background(), claim)
	for _, id := range []string{key, key + "-plain"} {
		if err := WriteSpawnClaim(ctx, content.Session{ID: id}); err != nil {
			t.Fatalf("WriteSpawnClaim(%s): %v", id, err)
		}
	}
	pending := claimsWritten(t, db, path)
	for _, p := range pending {
		if p.ClaimGeneration != "" {
			t.Fatalf("claim %q names generation %q for an opener that could not name one", p.SessionID, p.ClaimGeneration)
		}
	}
	if len(pending) != 2 {
		t.Fatalf("the open wrote %d claims, want 2", len(pending))
	}
	_ = key
}

// namelessHelper is a helper opener from a build that cannot name its
// generation (no local helper installed at claim time).
type namelessHelper struct{}

func (namelessHelper) OpenHosted(context.Context, session.Config, string) (HostedSessionOpen, bool, error) {
	panic("the claim test never opens a session")
}
