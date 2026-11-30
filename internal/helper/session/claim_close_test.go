package session_test

// Closing a session by the KEY that claimed it (nocx-oalo1.8.7, design §5.2).
//
// A coordinator writes a pane's claim before the spawn and can die before the
// spawn's answer arrives. On the next start the row names a REQUEST, not a
// session, so nothing this helper mints can be closed by name — the key is the
// only address either party holds. These tests drive the op through the
// service's own Call, the way the host does, and assert the three outcomes as
// three DIFFERENT facts: an answer that cannot tell "nothing is running" from
// "I cannot tell" is an answer that deletes a live shell's only record.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/helper/session"
)

// closeClaim calls the op and returns the outcome beside any refusal. Transport
// errors never travel here — this is the service in-process — so an error is a
// refusal the caller has to decide about, and the outcome is only meaningful
// beside it.
func closeClaim(t *testing.T, svc *session.Service, ctx context.Context, generation, key string) (proto.ClaimOutcome, error) {
	t.Helper()
	res, err := svc.Call(ctx, proto.OpCloseClaimedSession, mustJSON(t, proto.CloseClaimedSessionParams{
		Generation: proto.GenerationID(generation),
		Key:        key,
	}))
	if err != nil {
		return "", err
	}
	// READ THROUGH THE WIRE SHAPE rather than a type assertion: the host does
	// exactly this, and a field the encoder dropped would fail here instead of
	// passing an in-process shortcut.
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal the answer: %v", err)
	}
	var closed proto.CloseClaimedSessionResult
	if err := json.Unmarshal(raw, &closed); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	return closed.Outcome, nil
}

// TestCloseClaimedSessionEndsTheSessionTheKeyHeld is the acceptance: the shell
// a dead coordinator left running is ended by the key its claim recorded, and
// the key is free afterwards — a later spawn carrying it forks a new shell
// rather than being handed the dead one.
func TestCloseClaimedSessionEndsTheSessionTheKeyHeld(t *testing.T) {
	spawner := &fakeSpawner{}
	svc := newService(t, newSink(), spawner, session.Limits{})

	held := spawnWithKey(t, svc, "claim-1")
	outcome, err := closeClaim(t, svc, callCtx(), "gen-under-test", "claim-1")
	if err != nil {
		t.Fatalf("close-claimed-session: %v", err)
	}
	if outcome != proto.ClaimOutcomeClosed {
		t.Fatalf("outcome = %q, want closed", outcome)
	}
	if inv := call[proto.SessionsResult](t, svc, proto.OpSessions, proto.SessionsParams{}); len(inv.Sessions) != 0 {
		t.Fatalf("the inventory still holds %+v after the key was closed", inv.Sessions)
	}
	if proc := spawner.last(); proc == nil {
		t.Fatal("no process was ever spawned")
	} else {
		proc.mu.Lock()
		stopped := proc.closed
		proc.mu.Unlock()
		if !stopped {
			t.Fatal("the process behind the closed key was not stopped")
		}
	}

	// AND THE KEY IS FREE: the same key now mints a fresh shell. If the close
	// had only removed the row, claimKey would hand the caller the dead id.
	again := spawnWithKey(t, svc, "claim-1")
	if again.Session == held.Session {
		t.Fatalf("the key still resolves to the closed session %v", held.Session)
	}

	// A repeat of the close finds the fresh shell's claim and closes THAT one:
	// the key names whatever request currently holds it, which is the same
	// rule a spawn retry follows.
	outcome, err = closeClaim(t, svc, callCtx(), "gen-under-test", "claim-1")
	if err != nil || outcome != proto.ClaimOutcomeClosed {
		t.Fatalf("the repeat = %q, %v; want closed — the key now names the second shell", outcome, err)
	}
}

// TestCloseClaimedSessionAbsentOnlyAfterNothingHoldsTheKey — the keyless and
// the just-closed cases. `absent` is final, so it is only ever said about a
// table this helper has looked at and found empty.
func TestCloseClaimedSessionAbsentOnlyAfterNothingHoldsTheKey(t *testing.T) {
	svc := newService(t, newSink(), &fakeSpawner{}, session.Limits{})

	outcome, err := closeClaim(t, svc, callCtx(), "gen-under-test", "never-minted")
	if err != nil {
		t.Fatalf("close-claimed-session: %v", err)
	}
	if outcome != proto.ClaimOutcomeAbsent {
		t.Fatalf("a key no spawn ever held answered %q, want absent", outcome)
	}
	// No key, and the answer is still a fact rather than an error: the op
	// names an empty request, which never exists.
	outcome, err = closeClaim(t, svc, callCtx(), "gen-under-test", "")
	if err != nil || outcome != proto.ClaimOutcomeAbsent {
		t.Fatalf("an empty key = %q, %v; want absent", outcome, err)
	}
}

// TestCloseClaimedSessionRefusesToJudgeAnotherGeneration — the key table is one
// process's, so the only generation allowed to say "nothing is running" is the
// one the claim was written to. A mismatch must not close anything and must not
// answer absent: an older daemon may still be holding the request.
func TestCloseClaimedSessionRefusesToJudgeAnotherGeneration(t *testing.T) {
	svc := newService(t, newSink(), &fakeSpawner{}, session.Limits{})
	held := spawnWithKey(t, svc, "claim-other-gen")

	outcome, err := closeClaim(t, svc, callCtx(), "some-other-generation", "claim-other-gen")
	if err != nil {
		t.Fatalf("close-claimed-session: %v", err)
	}
	if outcome != proto.ClaimOutcomeUnknown {
		t.Fatalf("a key asked about in another generation answered %q, want unknown", outcome)
	}
	inv := call[proto.SessionsResult](t, svc, proto.OpSessions, proto.SessionsParams{})
	if len(inv.Sessions) != 1 || inv.Sessions[0].Session != held.Session {
		t.Fatalf("the wrong-generation ask touched the inventory: %+v", inv.Sessions)
	}
	// And the right generation still closes it, so the refusal left nothing
	// half-judged behind it.
	if outcome, err = closeClaim(t, svc, callCtx(), "gen-under-test", "claim-other-gen"); err != nil || outcome != proto.ClaimOutcomeClosed {
		t.Fatalf("the right generation = %q, %v; want closed", outcome, err)
	}
}

// TestCloseClaimedSessionWaitsForAnInFlightSpawn is the race the op exists to
// survive. A close that answered `absent` while the spawn was still inside
// fork would license the caller's delete of the only record of a shell that is
// about to exist — so the answer waits for the claim to resolve, and a context
// that ends during that wait is `unknown`, never `absent`.
func TestCloseClaimedSessionWaitsForAnInFlightSpawn(t *testing.T) {
	spawner := newGatedSpawner()
	svc := newService(t, newSink(), spawner, session.Limits{})

	spawned := make(chan error, 1)
	go func() {
		_, err := svc.Call(context.Background(), proto.OpSpawn,
			mustJSON(t, proto.SpawnParams{Cols: 80, Rows: 24, IdempotencyKey: "in-flight"}))
		spawned <- err
	}()
	// THE SPAWN IS INSIDE THE FORK, provably: the spawner says so before it
	// blocks.
	<-spawner.entered

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cancel()
	outcome, err := closeClaim(t, svc, ctx, "gen-under-test", "in-flight")
	if err != nil {
		t.Fatalf("close-claimed-session: %v", err)
	}
	if outcome != proto.ClaimOutcomeUnknown {
		t.Fatalf("the close answered %q while the spawn was in flight, want unknown — absent here "+
			"would tell the caller to delete the claim of a shell that is about to exist", outcome)
	}

	// The spawn finishes, and the close now settles the session it made.
	close(spawner.release)
	if err := <-spawned; err != nil {
		t.Fatalf("the spawn: %v", err)
	}
	outcome, err = closeClaim(t, svc, callCtx(), "gen-under-test", "in-flight")
	if err != nil || outcome != proto.ClaimOutcomeClosed {
		t.Fatalf("the close after the spawn resolved = %q, %v; want closed", outcome, err)
	}
}

// TestTwoClosesOfOneKeySettleOnce — a coordinator's own retry may race its
// first ask over a second connection. Exactly one request ends the session; the
// other reads the table after it and sees the key gone, which is the truth.
func TestTwoClosesOfOneKeySettleOnce(t *testing.T) {
	spawner := &fakeSpawner{}
	svc := newService(t, newSink(), spawner, session.Limits{})
	spawnWithKey(t, svc, "double")

	type answer struct {
		outcome proto.ClaimOutcome
		err     error
	}
	answers := make(chan answer, 2)
	for range 2 {
		go func() {
			outcome, err := closeClaim(t, svc, callCtx(), "gen-under-test", "double")
			answers <- answer{outcome: outcome, err: err}
		}()
	}
	counts := map[proto.ClaimOutcome]int{}
	for range 2 {
		got := <-answers
		if got.err != nil {
			t.Fatalf("a concurrent close refused: %v", got.err)
		}
		counts[got.outcome]++
	}
	// BOTH ANSWERS ARE FINAL, and at least one of them watched the session
	// end. `closed` twice is not a defect: both requests named the same
	// session, both ended it (the closer is idempotent by row identity), and a
	// caller deletes the claim on either. What must never appear is `unknown`
	// about a key whose only session is provably gone, or a second process
	// closed.
	if counts[proto.ClaimOutcomeUnknown] != 0 {
		t.Fatalf("a close of a settled key answered unknown: %+v", counts)
	}
	if counts[proto.ClaimOutcomeClosed] == 0 {
		t.Fatalf("neither close saw the session end: %+v", counts)
	}
	if inv := call[proto.SessionsResult](t, svc, proto.OpSessions, proto.SessionsParams{}); len(inv.Sessions) != 0 {
		t.Fatalf("the inventory still holds %+v", inv.Sessions)
	}
}
