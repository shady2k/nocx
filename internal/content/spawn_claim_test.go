package content_test

// A durable spawn claim is a ROW OF ITS OWN KIND (nocx-oalo1.8.7, design
// §5.2), and these are the two facts the restart pass depends on: the store
// carries the install generation the claim was written under, and settling a
// claim removes that claim — not the binding a spawn may have written over it.
//
// The distinction is what keeps "the request is over" from becoming "the
// session is gone": a claim names a request, a binding names a session, and
// only the first may be deleted on a helper's word about an idempotency key.

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/content"
)

func TestADurableSpawnClaimCarriesItsGenerationAndIsSettledAlone(t *testing.T) {
	db, led, path := newLedgerAt(t)
	ctx := context.Background()

	const claimID = "spawn-0123456789abcdef"
	const bindingID = "0123456789abcdef0123456789abcdef"

	// THE CLAIM, in the shape claimSpawn writes: no session id space of its
	// own (Generation empty — that is what reconciliation tells a claim from a
	// binding by), the pane it is about, and the install generation whose key
	// table settles it.
	if err := led.CreateSession(ctx, content.Session{
		ID: claimID, WorkspaceID: content.DefaultWorkspaceID, PaneID: "pane-1",
		ClaimGeneration: "generation-from-the-claim",
	}); err != nil {
		t.Fatalf("CreateSession(claim): %v", err)
	}
	// A BINDING under the same generation: the row a spawn wrote when it
	// answered. It must survive every claim operation.
	if err := led.CreateSession(ctx, content.Session{
		ID: bindingID, WorkspaceID: content.DefaultWorkspaceID, Generation: "generation-from-the-binding",
		PaneID: "pane-2",
	}); err != nil {
		t.Fatalf("CreateSession(binding): %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// A REPLACING INCARNATION reads what the previous one left.
	reopened, err := content.Open(ctx, content.Config{Path: path, Key: testKey(), Budget: testBudget})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	pending, err := reopened.Reconcile().Pending(ctx)
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	byID := make(map[string]content.PendingSession, len(pending))
	for _, p := range pending {
		byID[p.SessionID] = p
	}
	claim, ok := byID[claimID]
	if !ok {
		t.Fatalf("the claim was not carried over: %+v", pending)
	}
	if claim.ClaimGeneration != "generation-from-the-claim" {
		t.Fatalf("claim generation = %q, want the install generation the claim recorded", claim.ClaimGeneration)
	}
	if claim.Generation != "" {
		t.Fatalf("the claim carries a session generation %q: a claim that looks like a binding is one "+
			"reconciliation would try to re-adopt", claim.Generation)
	}

	// SETTLED: the claim goes.
	if err := reopened.Reconcile().DropSpawnClaim(ctx, claimID); err != nil {
		t.Fatalf("DropSpawnClaim(claim): %v", err)
	}
	// AND A BINDING IS NEVER DROPPED BY THE SAME CALL, even when a helper's
	// answer named the same id: the claim it answered for no longer exists.
	if err := reopened.Reconcile().DropSpawnClaim(ctx, bindingID); err != nil {
		t.Fatalf("DropSpawnClaim(binding): %v", err)
	}
	// A repeat is not an error either: the caller's question is whether the
	// request is over, and it is.
	if err := reopened.Reconcile().DropSpawnClaim(ctx, claimID); err != nil {
		t.Fatalf("a repeated DropSpawnClaim: %v", err)
	}

	pending, err = reopened.Reconcile().Pending(ctx)
	if err != nil {
		t.Fatalf("Pending after the drop: %v", err)
	}
	if len(pending) != 1 || pending[0].SessionID != bindingID {
		t.Fatalf("after settling the claim the carried-over set is %+v, want only the binding %q",
			pending, bindingID)
	}
}
