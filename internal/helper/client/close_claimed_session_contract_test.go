package client_test

// The wire half of close-claimed-session (nocx-oalo1.8.7): the shapes and the
// REAL answers off a REAL socket.
//
// The op is how a coordinator that died between its durable claim and the
// spawn's answer settles the request the next start inherits. Its whole value
// is that `unknown` cannot be mistaken for `absent` — the first leaves a claim
// standing, the second licenses deleting it — so the shapes are pinned here,
// where a field rename or a dropped outcome fails, and not only in the session
// service's own tests.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestCloseClaimedSessionDTOsConformToContract(t *testing.T) {
	params := loadHelperSchema(t, "session.close-claimed-session.params.schema.json")
	result := loadHelperSchema(t, "session.close-claimed-session.schema.json")

	if err := validateHelperJSON(params, mustMarshal(t, proto.CloseClaimedSessionParams{
		Generation: "GJ4S6YVBNQKX2ZHM7TLDCPWA3E",
		Key:        "spawn-01h8x9",
	})); err != nil {
		t.Errorf("the params a coordinator sends do not satisfy the contract: %v", err)
	}
	for _, outcome := range []proto.ClaimOutcome{
		proto.ClaimOutcomeClosed, proto.ClaimOutcomeAbsent, proto.ClaimOutcomeUnknown,
	} {
		if err := validateHelperJSON(result, mustMarshal(t, proto.CloseClaimedSessionResult{Outcome: outcome})); err != nil {
			t.Errorf("outcome %q does not satisfy the result contract: %v", outcome, err)
		}
	}
}

// TestCloseClaimedSessionOverTheWireConformsToContract is the third check of
// contracts/README.md's three: the real session service, a real PTY behind it,
// and the bytes it actually sends. Each of the three outcomes is provoked for
// real — a key that holds a session, the same key after that session is gone,
// and a generation that is not this one — rather than read off a fixture.
func TestCloseClaimedSessionOverTheWireConformsToContract(t *testing.T) {
	c := hostedSessions(t)
	ctx := context.Background()
	resultSchema := loadHelperSchema(t, "session.close-claimed-session.schema.json")
	paramsSchema := loadHelperSchema(t, "session.close-claimed-session.params.schema.json")

	const key = "claim-under-contract"
	if _, err := c.Spawn(ctx, proto.SpawnParams{Cwd: "/", Cols: 80, Rows: 24, IdempotencyKey: key}); err != nil {
		t.Fatalf("spawn under a claim: %v", err)
	}

	ask := func(generation string) proto.CloseClaimedSessionResult {
		t.Helper()
		params := proto.CloseClaimedSessionParams{Generation: proto.GenerationID(generation), Key: key}
		if err := validateHelperJSON(paramsSchema, mustMarshal(t, params)); err != nil {
			t.Fatalf("the params the test sends do not satisfy the contract: %v", err)
		}
		var raw json.RawMessage
		if err := c.Call(ctx, proto.ServiceSession, proto.OpCloseClaimedSession, params, &raw); err != nil {
			t.Fatalf("close-claimed-session: %v", err)
		}
		if err := validateHelperJSON(resultSchema, raw); err != nil {
			t.Fatalf("the answer off the socket does not satisfy its contract:\n%v\n\npayload was:\n%s", err, raw)
		}
		var got proto.CloseClaimedSessionResult
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("decode the answer: %v", err)
		}
		return got
	}

	// A generation this helper is not: nobody may judge the key, and the
	// session must survive the question.
	if got := ask("another-generation"); got.Outcome != proto.ClaimOutcomeUnknown {
		t.Fatalf("a wrong-generation ask answered %q, want unknown", got.Outcome)
	}
	if entries, err := c.Sessions(ctx); err != nil || len(entries) != 1 {
		t.Fatalf("the wrong-generation ask touched the inventory: %d rows, %v", len(entries), err)
	}

	// This generation: the session the key held is closed.
	if got := ask("testhash"); got.Outcome != proto.ClaimOutcomeClosed {
		t.Fatalf("the right generation answered %q, want closed", got.Outcome)
	}
	if entries, err := c.Sessions(ctx); err != nil || len(entries) != 0 {
		t.Fatalf("the closed key left %d inventory rows (%v), want 0", len(entries), err)
	}

	// And a repeat is the other final answer: nothing is running under the key.
	if got := ask("testhash"); got.Outcome != proto.ClaimOutcomeAbsent {
		t.Fatalf("a repeat answered %q, want absent", got.Outcome)
	}
}

// TestTheClientMirrorsTheThreeOutcomes keeps the boundary honest: the client
// type is spelled the way the wire is, and an outcome this build cannot read is
// ClaimUnknown rather than anything that reads as final.
func TestTheClientMirrorsTheThreeOutcomes(t *testing.T) {
	if client.ClaimClosed != "closed" || client.ClaimAbsent != "absent" || client.ClaimUnknown != "unknown" {
		t.Fatalf("the client's outcomes drifted from the wire's spellings: %q %q %q",
			client.ClaimClosed, client.ClaimAbsent, client.ClaimUnknown)
	}
}
