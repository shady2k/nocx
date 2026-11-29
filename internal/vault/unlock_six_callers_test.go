package vault

// SIX TABS ON ONE POOLKEY ASK THE VAULT ONCE (nocx-oalo1.7.4, C4).
//
// The reconnect is what makes this the default case rather than a corner: six
// tabs on one principal and one route share one pooled connection, so a lost
// transport brings all six back at once, and every one of them needs the key
// that lives in the vault. A vault that is sealed right then — which it always
// is right after a start — would otherwise raise six prompts, each with its
// own request id, and a person would answer the same question six times.
//
// The coalescing is the vault's (internal/vault/unlock.go): the first caller
// raises ONE prompt and every caller that arrives while it is outstanding
// joins it, so one answer releases all of them.
//
// The count is what is asserted, and it is counted at the RAISER: six racing
// callers produce exactly one RequestUnlock, and the six are released by the
// single answer. The wait is on the join state, which the vault publishes,
// never on a duration.

import (
	"context"
	"testing"
	"time"
)

// sixTabReasons are the six sentences the tabs carry, one per tab on the
// shared pool key.
func sixTabReasons() []string {
	return []string{
		"ssh tab 1 needs the vault",
		"ssh tab 2 needs the vault",
		"ssh tab 3 needs the vault",
		"ssh tab 4 needs the vault",
		"ssh tab 5 needs the vault",
		"ssh tab 6 needs the vault",
	}
}

func TestEnsureUnsealed_SixTabsOnOnePoolKeyRaiseOnePrompt(t *testing.T) {
	req := &fakeUnlockRequester{
		entered: make(chan struct{}, 1),
		release: make(chan error, 1),
	}
	v := sealedVault(t, req)

	ctx := context.Background()
	reasons := sixTabReasons()
	done := make(chan error, len(reasons))
	for _, reason := range reasons {
		go func(r string) {
			done <- v.EnsureUnsealed(ctx, r)
		}(reason)
	}

	select {
	case <-req.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first prompt was never raised")
	}

	// ALL SIX ARE WAITING ON THAT ONE PROMPT, and the answer they get is one.
	waitForJoined(t, v, len(reasons))
	req.release <- nil

	for i := 0; i < len(reasons); i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("tab %d = %v, want nil after a successful unlock", i+1, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("tab %d was never released by the single resolution", i+1)
		}
	}

	if n := req.callCount(); n != 1 {
		t.Fatalf("six tabs on one pool key raised %d prompts, want exactly 1", n)
	}
}
