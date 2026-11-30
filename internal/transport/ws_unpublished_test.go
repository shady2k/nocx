package transport

// The hidden candidate of an open order, from the OUTSIDE (design §5.2,
// nocx-oalo1.8.7).
//
// While the order races, both candidates are real helper sessions with real
// lifecycle legs, and exactly one of them will become the pane's. Neither is a
// session a client may see: a fresh window that found the loser in
// `sessions.live` could attach to a shell the pane is about to close, and one
// that found the winner before the order showed it would be attaching to a
// decision nobody has taken yet.
//
// So there is ONE predicate — the session says whether it has been published —
// and these assert both of its ends: invisible before Show, addressable after,
// with the pane's own binding intact so the renderer can map it.

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/session"
)

// adoptHiddenCandidate puts one session into the registry the way the open
// order's carrier does — a real registry entry, a real channel, and no
// publication — and answers the session it created.
func adoptHiddenCandidate(t *testing.T, ws *WSServer, paneID string) (session.Session, *feedablePTY) {
	t.Helper()
	reg, ok := ws.registry.(*session.Reg)
	if !ok {
		t.Fatalf("the test stand's registry is %T, want *session.Reg", ws.registry)
	}
	ch := newFeedablePTY()
	t.Cleanup(func() { _ = ch.Close() })
	sess, err := reg.Adopt(context.Background(), session.Config{
		Kind: session.KindLocal, PaneID: paneID, Hidden: true,
	}, session.NewID(), ch)
	if err != nil {
		t.Fatalf("adopt a hidden candidate: %v", err)
	}
	return sess, ch
}

func TestAHiddenCandidateIsNeitherListedNorAttachable(t *testing.T) {
	ws, _ := newReclaimWS(t)
	conn := connectWS(t, ws)
	tap := newSocketTap(conn)
	hidden, _ := adoptHiddenCandidate(t, ws, reclaimPane)

	live, _ := liveSessions(t, conn, tap, 1)
	if len(live.Sessions) != 0 {
		t.Fatalf("sessions.live named a candidate no pane has been shown: %+v — a fresh window would "+
			"attach to a shell the order is still racing", live.Sessions)
	}

	result, rpcErr := attachCall(t, conn, tap, 2, map[string]any{
		"sessionId": string(hidden.ID()), "offset": 0,
	})
	if rpcErr == nil {
		t.Fatalf("attach to a hidden candidate was answered %s, want a refusal", result)
	}
	if got := refusalReason(t, rpcErr); got != reasonUnknownSession {
		t.Fatalf("attach to a hidden candidate refused with %q, want %q — it is a session this caller "+
			"has no id for, not a different kind of failure", got, reasonUnknownSession)
	}
	// NO SIDE EFFECTS: a refused attach must not have reserved a receiver for
	// the session, or the next real attach would find a ring nobody owns.
	if rx := ws.getRx(hidden.ID()); rx != nil {
		t.Fatal("a refused attach reserved an output receiver")
	}
}

func TestAPublishedCandidateIsListedAndAttachable(t *testing.T) {
	ws, _ := newReclaimWS(t)
	conn := connectWS(t, ws)
	tap := newSocketTap(conn)
	candidate, _ := adoptHiddenCandidate(t, ws, reclaimPane)

	reg, ok := ws.registry.(*session.Reg)
	if !ok {
		t.Fatalf("the test stand's registry is %T, want *session.Reg", ws.registry)
	}
	if err := reg.Publish(candidate.ID()); err != nil {
		t.Fatalf("publish the candidate the order showed: %v", err)
	}
	// A repeat is idempotent: the order may show the same shell again after a
	// reconnect, and publishing twice is not a second fact.
	if err := reg.Publish(candidate.ID()); err != nil {
		t.Fatalf("a repeated publish: %v", err)
	}

	live, _ := liveSessions(t, conn, tap, 1)
	entry := entryFor(t, live, string(candidate.ID()))
	if entry.PaneID == nil || *entry.PaneID != reclaimPane {
		t.Fatalf("the published candidate is listed with paneId %v, want %q — the renderer maps "+
			"sessions to panes by it", entry.PaneID, reclaimPane)
	}

	// The ring an open creates for its session, made here because this stand
	// adopted the session without an open to do it.
	if rx := ws.getOrCreateRx(candidate); rx == nil {
		t.Fatal("could not reserve the candidate's output receiver")
	}
	if _, rpcErr := attachCall(t, conn, tap, 2, map[string]any{
		"sessionId": string(candidate.ID()), "offset": 0,
	}); rpcErr != nil {
		t.Fatalf("attach to the published candidate was refused: %+v", rpcErr)
	}
}
