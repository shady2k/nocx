package transport

import (
	"testing"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
)

func TestUnclaimedSudoLaunchExpirySettlesTheExactAttempt(t *testing.T) {
	e, pub, lane, domain, sid, db := newLifecycleLedgerEnv(t, true)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 2, lifecyclePromptEvt()))
	params := lifecycleSubmitParams(string(domain.Domain), "sudo -A id")
	a := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", params, 41))
	projection := e.ws.ownedAttemptProjection(session.ID(sid), a.ID)
	if projection == nil {
		t.Fatal("submit has no attempt projection")
	}

	id := lifecycle.AttemptID(a.ID)
	e.ws.retireUnclaimedSudoAttempt(t.Context(), id, &attemptProjection{session: session.ID(sid)})
	if got, _ := pub.Attempt(id); got.State != lifecycle.AttemptOpen {
		t.Fatalf("foreign projection changed the attempt: %+v", got)
	}
	e.ws.retireUnclaimedSudoAttempt(t.Context(), id, projection)
	row, err := db.Ledger().Entry(t.Context(), a.ID)
	if err != nil || row == nil || row.Phase != content.PhaseClosed || row.Status != content.EntryUnknown {
		t.Fatalf("expired attempt ledger row = %+v, %v", row, err)
	}
	next := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "printf next"), 42))
	e.ws.retireUnclaimedSudoAttempt(t.Context(), id, projection)
	if got, _ := pub.Attempt(lifecycle.AttemptID(next.ID)); got.State != lifecycle.AttemptOpen {
		t.Fatalf("repeated expiry changed the next attempt: %+v", got)
	}
}

func TestSudoLaunchWaitsForAuthenticatedStart(t *testing.T) {
	for _, tc := range []struct {
		name       string
		nextOpen   bool
		revoke     bool
		foreground bool
		want       bool
	}{
		{name: "start then matching foreground", nextOpen: true, foreground: true, want: true},
		{name: "start then different foreground", nextOpen: true},
		{name: "attempt closed first", foreground: true},
		{name: "ticket revoked first", nextOpen: true, revoke: true, foreground: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			revoked := make(chan struct{})
			reads := 0
			got := awaitSudoLaunch(revoked, func() (bool, bool) {
				reads++
				if reads == 1 {
					if tc.revoke {
						close(revoked)
					}
					return true, false
				}
				return tc.nextOpen, tc.nextOpen
			}, func() bool {
				if reads < 2 {
					t.Error("foreground checked before the authenticated start")
				}
				return tc.foreground
			})
			if got != tc.want {
				t.Errorf("launch allowed = %t, want %t", got, tc.want)
			}
		})
	}
}
