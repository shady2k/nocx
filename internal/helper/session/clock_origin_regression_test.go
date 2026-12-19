package session

import (
	"context"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/monoclock"
)

// TestInputDoesNotDependOnOtherMachineMonotonicOrigin proves authorized
// interactive and token-bearing intents succeed regardless of any monotonic
// clock origin offset in protocol 59 CommitBy values.
func TestInputDoesNotDependOnOtherMachineMonotonicOrigin(t *testing.T) {
	now := int64(monoclock.Now())
	skewOffsets := []struct {
		name     string
		commitBy int64
	}{
		{name: "zero_commit_by", commitBy: 0},
		{name: "tiny_remote_origin", commitBy: 1},
		{name: "remote_108h_behind_helper", commitBy: now - int64(108*time.Hour)},
		{name: "remote_108h_ahead_of_helper", commitBy: now + int64(108*time.Hour)},
	}

	t.Run("interactive_ssh_session_flow", func(t *testing.T) {
		proc := newRawReaderFakeProcess()
		svc, hs := spawnScripted(t, proc, 0)
		commands := []string{"htop\n", "top\n", "q", "pwd\n"}
		var wantPayloads []string

		for i, tc := range skewOffsets {
			cmd := commands[i]
			got := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
				Session:     hs.id,
				Interactive: true,
				AccessEpoch: 1,
				CommitBy:    tc.commitBy,
				Kind:        "text",
				Payload:     []byte(cmd),
			})
			if got.State != "executed" || got.BytesWritten != len(cmd) {
				t.Fatalf("%s: interactive %q = %+v, want executed with %d bytes", tc.name, cmd, got, len(cmd))
			}
			wantPayloads = append(wantPayloads, cmd)
		}

		written := proc.writtenPayloads()
		if len(written) != len(wantPayloads) {
			t.Fatalf("writes = %q, want %q", written, wantPayloads)
		}
		for i, want := range wantPayloads {
			if string(written[i]) != want {
				t.Fatalf("write %d = %q, want %q", i, written[i], want)
			}
		}
	})

	t.Run("token_bearing_session_keys", func(t *testing.T) {
		proc := newRawReaderFakeProcess()
		svc, hs := spawnScripted(t, proc, 0)

		for _, tc := range skewOffsets {
			snap := callOp[proto.SnapshotResult](t, svc, proto.OpSnapshot, proto.SnapshotParams{Session: hs.id})
			target := callOp[proto.TargetResult](t, svc, proto.OpTarget, proto.TargetParams{
				Session:    hs.id,
				SnapshotID: snap.SnapshotID,
				Kind:       "region",
				First:      0,
				Last:       snap.Frame.Rows - 1,
			})
			before := len(proc.writtenPayloads())
			got := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
				Session:     hs.id,
				Token:       target.Token,
				AccessEpoch: snap.AccessEpoch,
				CommitBy:    tc.commitBy,
				Kind:        "text",
				Payload:     []byte("pwd\n"),
			})
			if got.State != "executed" || got.BytesWritten != 4 {
				t.Fatalf("%s: token intent = %+v, want executed 4 bytes", tc.name, got)
			}
			written := proc.writtenPayloads()
			if len(written) != before+1 || string(written[len(written)-1]) != "pwd\n" {
				t.Fatalf("%s: written = %q, want trailing \"pwd\\n\"", tc.name, written)
			}
		}
	})
}

// TestTokenLifetimeAndReplaySecurityAfterRemovingDeadlines separates:
//  1. An intent submitted while its helper-local token is valid whose delivery
//     or retry completes past tokenLifetime (60s): allowed, plus replay & reuse guard.
//  2. A brand-new first send attempted after an unused token has already
//     expired past tokenLifetime (60s) on the helper's own clock: refused ("expired").
//  3. Post-revocation (access-bump): refused ("access_revoked"), zero bytes.
func TestTokenLifetimeAndReplaySecurityAfterRemovingDeadlines(t *testing.T) {
	t.Run("sent_while_valid_delivery_delayed_past_token_lifetime", func(t *testing.T) {
		proc := newBlockingProcess()
		svc, hs := spawnScripted(t, proc, 0)
		clock := newFakeClock()
		hs.tokens.now = clock.Now

		snap := callOp[proto.SnapshotResult](t, svc, proto.OpSnapshot, proto.SnapshotParams{Session: hs.id})
		target := callOp[proto.TargetResult](t, svc, proto.OpTarget, proto.TargetParams{
			Session:    hs.id,
			SnapshotID: snap.SnapshotID,
			Kind:       "region",
			First:      0,
			Last:       snap.Frame.Rows - 1,
		})

		// Occupy the PTY writer so the validly admitted intent waits in the queue.
		blockerDone, err := hs.owner.submit(ownerItem{kind: itemClientFrame, payload: []byte("busy")})
		if err != nil {
			t.Fatalf("submit blocker: %v", err)
		}
		proc.awaitEntered(t)

		type intentCall struct {
			res proto.IntentResult
			err error
		}
		delayedCh := make(chan intentCall, 1)
		futureCommitBy := int64(monoclock.Now()) + int64(time.Minute)

		go func() {
			res, callErr := hs.intent(context.Background(), proto.IntentParams{
				Token:       target.Token,
				AccessEpoch: snap.AccessEpoch,
				CommitBy:    futureCommitBy,
				Kind:        "text",
				Payload:     []byte("pwd\n"),
			})
			delayedCh <- intentCall{res, callErr}
		}()

		// Wait until tokenGate has bound the token while still valid (t=0 <= 60s).
		deadline := time.After(hangLimit)
		for {
			if st, _ := hs.tokens.Status(decodeTokenIDForTest(t, target.TokenID)); st == "in_progress" {
				break
			}
			select {
			case <-deadline:
				t.Fatal("valid intent was never bound in_progress")
			case <-time.After(2 * time.Millisecond):
			}
		}

		// Delivery is delayed past tokenLifetime (60s) on the helper's clock.
		clock.Advance(tokenLifetime + time.Minute)

		// An in-flight retry during delayed delivery still sees in_progress, not expired.
		retryInFlight := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
			Session:     hs.id,
			Token:       target.Token,
			AccessEpoch: snap.AccessEpoch,
			CommitBy:    futureCommitBy,
			Kind:        "text",
			Payload:     []byte("pwd\n"),
		})
		if retryInFlight.State != "in_progress" {
			t.Fatalf("retry while valid-bound write delayed past 60s = %+v, want in_progress", retryInFlight)
		}

		// Release writer: delayed intent finishes cleanly after 60s.
		proc.release()
		_ = awaitResult(t, blockerDone)
		delayed := <-delayedCh
		if delayed.err != nil || delayed.res.State != "executed" || delayed.res.BytesWritten != 4 {
			t.Fatalf("delayed delivery past 60s = %+v, err=%v; want executed/4", delayed.res, delayed.err)
		}

		// Same token + same canonical intent replay past 60s (within resultRetention) returns recorded without extra writes.
		replay := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
			Session:     hs.id,
			Token:       target.Token,
			AccessEpoch: snap.AccessEpoch,
			CommitBy:    futureCommitBy,
			Kind:        "text",
			Payload:     []byte("pwd\n"),
		})
		if replay.State != "executed" || replay.BytesWritten != 4 {
			t.Fatalf("replay past 60s = %+v, want executed/4", replay)
		}

		// Same token + different canonical intent past 60s refuses token_spent with 0 extra writes.
		conflict := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
			Session:     hs.id,
			Token:       target.Token,
			AccessEpoch: snap.AccessEpoch,
			CommitBy:    futureCommitBy,
			Kind:        "text",
			Payload:     []byte("ls\n"),
		})
		if conflict.State != "refused" || conflict.Refusal == nil || conflict.Refusal.Cause != "token_spent" || conflict.BytesWritten != 0 {
			t.Fatalf("conflicting reuse past 60s = %+v, want refused/token_spent/0", conflict)
		}

		firstWrite := string(proc.awaitWrite(t))
		secondWrite := string(proc.awaitWrite(t))
		if firstWrite != "busy" || secondWrite != "pwd\n" || len(proc.written) != 0 {
			t.Fatalf("writes = [%q %q] (+%d extra), want [\"busy\" \"pwd\\n\"]", firstWrite, secondWrite, len(proc.written))
		}
	})

	t.Run("first_send_after_unused_token_expired_is_refused", func(t *testing.T) {
		proc := newRawReaderFakeProcess()
		svc, hs := spawnScripted(t, proc, 0)
		clock := newFakeClock()
		hs.tokens.now = clock.Now

		snap := callOp[proto.SnapshotResult](t, svc, proto.OpSnapshot, proto.SnapshotParams{Session: hs.id})
		unusedTarget := callOp[proto.TargetResult](t, svc, proto.OpTarget, proto.TargetParams{
			Session:    hs.id,
			SnapshotID: snap.SnapshotID,
			Kind:       "region",
			First:      0,
			Last:       snap.Frame.Rows - 1,
		})

		// Never sent before expiry: helper clock crosses 60s tokenLifetime.
		clock.Advance(tokenLifetime + time.Second)

		expired := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
			Session:     hs.id,
			Token:       unusedTarget.Token,
			AccessEpoch: snap.AccessEpoch,
			CommitBy:    int64(monoclock.Now()) + int64(time.Minute),
			Kind:        "text",
			Payload:     []byte("echo\n"),
		})
		if expired.State != "refused" || expired.Refusal == nil || expired.Refusal.Cause != "expired" || expired.BytesWritten != 0 {
			t.Fatalf("first send of expired unused target = %+v, want refused/expired/0", expired)
		}
		if len(proc.writtenPayloads()) != 0 {
			t.Fatalf("expired unused target wrote bytes: %q", proc.writtenPayloads())
		}
	})

	t.Run("post_revocation_blocks_both_token_and_interactive", func(t *testing.T) {
		proc := newRawReaderFakeProcess()
		svc, hs := spawnScripted(t, proc, 0)

		snap := callOp[proto.SnapshotResult](t, svc, proto.OpSnapshot, proto.SnapshotParams{Session: hs.id})
		revokedTarget := callOp[proto.TargetResult](t, svc, proto.OpTarget, proto.TargetParams{
			Session:    hs.id,
			SnapshotID: snap.SnapshotID,
			Kind:       "region",
			First:      0,
			Last:       snap.Frame.Rows - 1,
		})
		bump := callOp[proto.AccessBumpResult](t, svc, proto.OpAccessBump, proto.AccessBumpParams{
			Session: hs.id,
			Above:   snap.AccessEpoch,
		})
		if bump.Epoch <= snap.AccessEpoch {
			t.Fatalf("bump epoch = %d, want > %d", bump.Epoch, snap.AccessEpoch)
		}
		revokedTokRes := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
			Session:     hs.id,
			Token:       revokedTarget.Token,
			AccessEpoch: snap.AccessEpoch,
			CommitBy:    0,
			Kind:        "text",
			Payload:     []byte("blocked\n"),
		})
		if revokedTokRes.State != "refused" || revokedTokRes.Refusal == nil || revokedTokRes.Refusal.Cause != "access_revoked" || revokedTokRes.BytesWritten != 0 {
			t.Fatalf("revoked token = %+v, want refused/access_revoked/0", revokedTokRes)
		}
		revokedInteractive := callOp[proto.IntentResult](t, svc, proto.OpIntent, proto.IntentParams{
			Session:     hs.id,
			Interactive: true,
			AccessEpoch: snap.AccessEpoch,
			CommitBy:    0,
			Kind:        "text",
			Payload:     []byte("blocked\n"),
		})
		if revokedInteractive.State != "refused" || revokedInteractive.Refusal == nil || revokedInteractive.Refusal.Cause != "access_revoked" || revokedInteractive.BytesWritten != 0 {
			t.Fatalf("revoked interactive = %+v, want refused/access_revoked/0", revokedInteractive)
		}
		if len(proc.writtenPayloads()) != 0 {
			t.Fatalf("revoked attempts wrote bytes: %q", proc.writtenPayloads())
		}
	})
}

func decodeTokenIDForTest(t *testing.T, s string) TokenID {
	t.Helper()
	id, err := decodeTokenID(s)
	if err != nil {
		t.Fatalf("decodeTokenID(%q): %v", s, err)
	}
	return id
}
