package app

// A coordinator that dies with a durable spawn claim on disk (nocx-oalo1.8.7,
// design §5.2), driven through the SHIPPED reconciliation pass.
//
// The claim is written before the spawn and names a REQUEST, so no inventory
// can judge it and no binding can replace it. What the next start does is the
// whole of this file: it asks the helper generation the claim recorded, by the
// key the claim was written under, and removes the row only when that helper
// says the request is over — closed, or absent. Everything else — an unknown
// answer, an unreachable socket, a generation this build does not have — leaves
// the row for a later start.
//
// THE HELPER IS REAL ENOUGH TO ANSWER: a real Unix socket, the real host
// protocol, the real session service, and a scripted process behind the
// spawner. That is what makes the `closed` case an end-to-end fact rather than
// a fixture: the shell is spawned by one client, the client goes away, and the
// pass's own connection is what finds and ends it.

import (
	"context"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/storage/storagetest"
)

// claimStore writes rows as a PREVIOUS incarnation, closes the store, and hands
// back one opened over the same file — the shape every carried-over set has to
// be read in, because `Open` computes it once and only sees what was there.
func claimStore(t *testing.T, path string, rows ...content.Session) content.ContentDB {
	t.Helper()
	ctx := context.Background()
	first := openFaultPassStore(t, path)
	for _, row := range rows {
		if row.WorkspaceID == "" {
			row.WorkspaceID = content.DefaultWorkspaceID
		}
		if err := first.Ledger().CreateSession(ctx, row); err != nil {
			_ = first.Close()
			t.Fatalf("CreateSession(%s): %v", row.ID, err)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close the previous incarnation's store: %v", err)
	}
	return openFaultPassStore(t, path)
}

// spawnUnderClaim spawns one shell on this machine's scripted daemon under an
// idempotency key and leaves it there — the client is closed, which is the
// coordinator dying after its spawn was delivered.
func spawnUnderClaim(t *testing.T, home, generation, key string) proto.SessionEntry {
	t.Helper()
	ctx := context.Background()
	c, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir:        endpoint.Dir(home),
		Generation: proto.GenerationID(generation),
		// The daemon is already serving this endpoint; nothing may start one.
		Binary: "",
		Log:    discardLogger(t),
	})
	if err != nil {
		t.Fatalf("reach this machine's daemon: %v", err)
	}
	var spawned proto.SpawnResult
	if err := c.Call(ctx, proto.ServiceSession, proto.OpSpawn, proto.SpawnParams{
		Cwd: "/", Cols: 80, Rows: 24, IdempotencyKey: key,
	}, &spawned); err != nil {
		_ = c.Close()
		t.Fatalf("spawn under %q: %v", key, err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("close the spawning client: %v", err)
	}
	return spawned.Entry
}

// daemonInventoryWithReplacementConnection asks the daemon what it holds over a
// connection of its own, so the answer is not read off a client the test left
// attached.
func daemonInventoryWithReplacementConnection(t *testing.T, home, generation string) []helperclient.SessionEntry {
	t.Helper()
	c, err := helperlocal.Open(context.Background(), helperlocal.Config{
		Dir: endpoint.Dir(home), Generation: proto.GenerationID(generation), Binary: "",
		Log: discardLogger(t),
	})
	if err != nil {
		t.Fatalf("ask this machine's daemon: %v", err)
	}
	defer func() { _ = c.Close() }()
	entries, err := c.Sessions(context.Background())
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	return entries
}

// claimRestartPass is the shipped readopt pass over this machine's real daemon,
// with the one double that is a stub everywhere in this package: the transport
// half of an adoption.
func claimRestartPass(t *testing.T, home, generation string) (*readoptPass, *session.Reg, *stubAdopter) {
	t.Helper()
	logger := log.NewSlogAdapter(discardLogger(t))
	reg := session.New(logger, nil)
	endSessionsOnCleanup(t, reg)
	adopter := &stubAdopter{}
	t.Cleanup(adopter.endAdopted)
	opener := &localHelperOpener{
		log:      discardLogger(t),
		dir:      endpoint.Dir(home),
		registry: reg,
		installed: helperlocal.Installed{
			Generation: proto.GenerationID(generation),
		},
	}
	return &readoptPass{
		registry: &helperRegistry{registry: reg, log: discardLogger(t)},
		adopter:  adopter,
		local:    opener,
	}, reg, adopter
}

// TestARestartSettlesADurableSpawnClaimOnlyWhenTheHelperConfirms — the row's
// interval, both ends named: it exists from before the spawn's first
// irreversible effect until the generation that holds its key table has said no
// request under it is running. `closed`, `absent` close it; `unknown` and silence
// do not.
func TestARestartSettlesADurableSpawnClaimOnlyWhenTheHelperConfirms(t *testing.T) {
	t.Run("a spawned shell is found and ended", func(t *testing.T) {
		home := storagetest.IsolateWithHome(t)
		gen := fakeArtifacts{payload: syntheticPayload}.hash()
		daemon := startFakeLocalEndpoint(t, endpoint.Dir(home), gen)
		const key = "spawn-claim-the-helper-answered"
		// The claim names the REQUEST; the daemon mints the session id when
		// the spawn answers, and that id is precisely what the coordinator
		// that dies here never learns.
		spawnUnderClaim(t, home, gen, key)
		db := claimStore(t, t.TempDir()+"/claim.db", content.Session{
			ID: key, PaneID: "pane-claim-closed", ClaimGeneration: gen,
		})
		t.Cleanup(func() { _ = db.Close() })
		pass, _, _ := claimRestartPass(t, home, gen)

		reconcileSessions(context.Background(), db.Reconcile(), nil, pass,
			content.DefaultUnreconciledRetention, discardLogger(t))

		if pending, err := db.Reconcile().Pending(context.Background()); err != nil {
			t.Fatalf("Pending: %v", err)
		} else if len(pending) != 0 {
			t.Fatalf("a settled claim stayed carried over: %+v", pending)
		}
		if entries := daemonInventoryWithReplacementConnection(t, home, gen); len(entries) != 0 {
			t.Fatalf("the helper still holds %d sessions after the claim was settled: %+v", len(entries), entries)
		}
		if got := daemon.spawned(); got != 1 {
			t.Fatalf("the pass spawned %d shells, want the 1 it found", got)
		}
	})

	t.Run("a key with nothing under it is absent", func(t *testing.T) {
		home := storagetest.IsolateWithHome(t)
		gen := fakeArtifacts{payload: syntheticPayload}.hash()
		daemon := startFakeLocalEndpoint(t, endpoint.Dir(home), gen)
		const key = "spawn-claim-never-spawned"
		db := claimStore(t, t.TempDir()+"/claim.db", content.Session{
			ID: key, PaneID: "pane-claim-absent", ClaimGeneration: gen,
		})
		t.Cleanup(func() { _ = db.Close() })
		pass, _, _ := claimRestartPass(t, home, gen)

		reconcileSessions(context.Background(), db.Reconcile(), nil, pass,
			content.DefaultUnreconciledRetention, discardLogger(t))

		if pending, _ := db.Reconcile().Pending(context.Background()); len(pending) != 0 {
			t.Fatalf("an absent claim stayed carried over: %+v", pending)
		}
		if got := daemon.spawned(); got != 0 {
			t.Fatalf("the pass spawned %d shells for a claim nothing ran under", got)
		}
	})

	t.Run("an unreachable generation leaves the claim standing", func(t *testing.T) {
		home := storagetest.IsolateWithHome(t)
		gen := fakeArtifacts{payload: syntheticPayload}.hash()
		const key = "spawn-claim-with-no-helper"
		db := claimStore(t, t.TempDir()+"/claim.db", content.Session{
			ID: key, PaneID: "pane-claim-unanswered", ClaimGeneration: gen,
		})
		t.Cleanup(func() { _ = db.Close() })
		pass, _, _ := claimRestartPass(t, home, gen)

		reconcileSessions(context.Background(), db.Reconcile(), nil, pass,
			content.DefaultUnreconciledRetention, discardLogger(t))

		pending, err := db.Reconcile().Pending(context.Background())
		if err != nil {
			t.Fatalf("Pending: %v", err)
		}
		if len(pending) != 1 || pending[0].SessionID != key {
			t.Fatalf("a claim nobody could ask about was removed: %+v", pending)
		}
		if pending[0].ClaimGeneration != gen {
			t.Fatalf("the kept claim lost its generation: %+v", pending[0])
		}
	})
}

// attachRecordingLocal is this machine's route with the one fact recorded that
// the assertion needs: the attach params the re-adoption actually sent.
type attachRecordingLocal struct {
	*localHelperOpener
	mu       sync.Mutex
	attaches []proto.AttachParams
}

func (r *attachRecordingLocal) Attach(ctx context.Context, params proto.AttachParams, opts ...helperclient.AttachOption) (*helperclient.AttachedSession, error) {
	r.mu.Lock()
	r.attaches = append(r.attaches, params)
	r.mu.Unlock()
	return r.localHelperOpener.Attach(ctx, params, opts...)
}

func (r *attachRecordingLocal) lastAttach() (proto.AttachParams, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.attaches) == 0 {
		return proto.AttachParams{}, false
	}
	return r.attaches[len(r.attaches)-1], true
}

// TestARestartRestoresOnlyTheRecordedWinner is the restart's three-point
// acceptance in two shapes, both driven through the shipped pass, a real
// content store and a real daemon:
//
//   - the plain shell is the recorded winner and the integrated candidate is
//     still alive on the helper (the coordinator died inside the race): only
//     the plain shell comes back, and the candidate is NOT adopted into the
//     coordinator — an unpanned row is a hidden candidate or a replaced shell,
//     never a pane's.
//   - the quiet swap is recorded and the plain shell was never closed: only the
//     proved shell comes back, with the lifecycle cursor the previous
//     coordinator stored.
//
// Both assert the same negative, and it is the one that matters: NO SECOND
// SHELL. A replacement that spawned its own would look identical on screen and
// leave the person's work unreachable.
func TestARestartRestoresOnlyTheRecordedWinner(t *testing.T) {
	for _, tc := range []struct {
		name string
		// plainWins says which of the two spawned shells is the pane's: the
		// plain one when the race fell back (and the integrated candidate is
		// still alive), the proved one when the quiet swap was recorded before
		// the plain shell was closed.
		plainWins bool
		// rows returns the store rows: the winner carries the pane and the
		// cursor, the other row carries the generation alone.
		rows func(gen, winner, other string, cursor uint64) []content.Session
	}{
		{
			name:      "the plain shell is shown and the integrated candidate is alive",
			plainWins: true,
			rows: func(gen, winner, other string, cursor uint64) []content.Session {
				return []content.Session{
					{ID: winner, Generation: gen, PaneID: "pane-restart", LifecycleApplied: &cursor},
					{ID: other, Generation: gen},
				}
			},
		},
		{
			name: "the quiet swap is recorded before the plain shell was closed",
			rows: func(gen, winner, other string, cursor uint64) []content.Session {
				return []content.Session{
					{ID: other, Generation: gen},
					{ID: winner, Generation: gen, PaneID: "pane-restart", LifecycleApplied: &cursor},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := storagetest.IsolateWithHome(t)
			gen := fakeArtifacts{payload: syntheticPayload}.hash()
			daemon := startFakeLocalEndpoint(t, endpoint.Dir(home), gen)
			first := spawnUnderClaim(t, home, gen, "open-order-integrated")
			second := spawnUnderClaim(t, home, gen, "open-order-plain")
			winner := first.Session.Session
			other := second.Session.Session
			if tc.plainWins {
				// The first spawn in this shape is the integrated attempt; the
				// second is the plain shell that is shown while it is alive.
				winner, other = second.Session.Session, first.Session.Session
			}
			// Both shells are alive on the helper across the restart: that is
			// the state a coordinator dies in.
			if entries := daemonInventoryWithReplacementConnection(t, home, gen); len(entries) != 2 {
				t.Fatalf("the daemon holds %d shells before the restart, want 2", len(entries))
			}
			const cursor = uint64(7)
			db := claimStore(t, t.TempDir()+"/restart.db", tc.rows(gen, winner, other, cursor)...)
			t.Cleanup(func() { _ = db.Close() })

			pass, reg, adopter := claimRestartPass(t, home, gen)
			// The route records the attach, so "the cursor the previous
			// coordinator stored" is read off what the re-adoption sent.
			local, ok := pass.local.(*localHelperOpener)
			if !ok {
				t.Fatalf("the pass holds %T, want *localHelperOpener", pass.local)
			}
			recording := &attachRecordingLocal{localHelperOpener: local}
			pass.local = recording

			reconcileSessions(context.Background(), db.Reconcile(), nil, pass,
				content.DefaultUnreconciledRetention, discardLogger(t))

			// THE RECORDED WINNER IS BACK, in this coordinator's registry — the
			// set `sessions.live` is served from — and the other row is not.
			if _, err := reg.Get(session.ID(winner)); err != nil {
				t.Fatalf("the recorded winner %s was not restored: %v", winner, err)
			}
			if _, err := reg.Get(session.ID(other)); err == nil {
				t.Fatalf("a row with no pane was restored as a session (%s): nobody may adopt a hidden "+
					"candidate or a replaced shell onto a pane", other)
			}
			if adopted := adopter.adoptedIDs(); len(adopted) != 1 || string(adopted[0]) != winner {
				t.Fatalf("the pass adopted %v, want only %s", adopted, winner)
			}
			// NO SECOND SHELL: the restart re-attached the one that was there.
			if got := daemon.spawned(); got != 2 {
				t.Fatalf("the restart spawned a shell: %d across both starts, want the 2 the race made", got)
			}
			attach, ok := recording.lastAttach()
			if !ok {
				t.Fatal("the re-adoption never attached")
			}
			if attach.Session.Session != winner {
				t.Fatalf("the re-adoption attached to %s, want the recorded winner %s", attach.Session.Session, winner)
			}
			// THE CURSOR TRAVELS: the attach resumes the lifecycle stream one
			// past what the previous coordinator stored, never at the head —
			// which would re-deliver frames it already applied.
			if attach.LifecycleOffset != proto.StreamOffset(cursor) {
				t.Fatalf("the re-adoption resumed the lifecycle stream at %d, want the stored cursor %d",
					attach.LifecycleOffset, cursor)
			}
			if attach.LifecycleFresh {
				t.Fatal("the re-adoption called a stored cursor fresh")
			}
		})
	}
}
