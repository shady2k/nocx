package app

import "testing"

// TestProductionWiringHandsTheFarRouteItsBindingStore proves the shipped
// composition root actually gives the far route a place to write a spawned
// helper's session row, not merely that the field exists.
//
// The defect this test is for was a one-line absence: app.go's !stubbed block
// handed helperReg.lifecycleCursors a ledger and never handed helperReg.bindings
// one, so in a shipped build r.bindings was nil and farOrderSpawn skipped
// BindSpawnedSession entirely. The cursor then had no row to apply prompt_ready
// to, and every serving far helper's open fell back to plain SSH after its
// three-second window. Nothing failed to compile and no unit test of either
// half could see it, because each half was correct alone (AGENTS.md rule 2).
//
// It boots the real root — newLocalPaneApp runs New over an isolated home and a
// real content store — and asks the two questions together, because the pair is
// the invariant: the cursor store and the binding store are the same ledger,
// and a build that supplies one without the other has a lifecycle leg that can
// never complete.
func TestProductionWiringHandsTheFarRouteItsBindingStore(t *testing.T) {
	a := newLocalPaneApp(t)
	if a.helperRegistry == nil {
		t.Fatal("the composition root built no helper registry")
	}
	if a.helperRegistry.lifecycleCursors == nil {
		t.Fatal("the far route has no lifecycle cursor store: its prompt_ready frame would be refused as missing")
	}
	if a.helperRegistry.bindings == nil {
		t.Fatal("the far route has no binding store: a serving helper's session row is never written, so prompt_ready has no row to apply to")
	}
}
