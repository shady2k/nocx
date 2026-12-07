package app

// THE RESTART NOTICE, SETTLED BY THE REPLAY THAT SETTLES IT (nocx-j5e11).
//
// A re-adopted session's carried-over commands read "neither running nor
// finished" until the lifecycle replay the re-adoption performs has settled
// them. That wait shared the ATTEMPT's budget with the connection bind, so a
// tab whose bind could not succeed spent it first and the notice stayed for the
// life of the pane — over a session the daemon had answered for and this
// coordinator was holding. These tests pin the two facts the fix turns on: the
// wait survives an attempt budget that is already gone, and it never clears a
// notice a replay did not earn.

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestARestartNoticeSettlesAfterTheAttemptBudgetIsSpent(t *testing.T) {
	store := newMemCursorStore()
	cursor := newLifecycleCursor(store, nil)
	const sid = session.ID("session-a")
	cursor.bind(string(sid), 0)
	// The window the helper retained, applied the way the adapter applies it.
	cursor.relayed(10, 10)
	if err := cursor.applyFrame(t.Context(), 10, lifecycle.KindComplete, func(context.Context) {}); err != nil {
		t.Fatal(err)
	}

	// The readopt attempt's own bound is long gone — the connection bind above
	// spent it — and the replay has still settled what the notice was waiting
	// for. Clearing it is the truth the ledger already holds.
	spent, cancel := context.WithCancel(t.Context())
	cancel()

	pass := &readoptPass{registry: &helperRegistry{lifecycleCursors: store}}
	pass.settleReplayedSession(spent, sid, "pane-a", cursor, 10)

	if !store.wasCleared(string(sid)) {
		t.Fatal("a replay that settled every carried-over command left the restart notice standing because the attempt's budget was spent")
	}
}

func TestARestartNoticeSurvivesAReplayThatEndedBeforeItSettled(t *testing.T) {
	store := newMemCursorStore()
	cursor := newLifecycleCursor(store, nil)
	const sid = session.ID("session-a")
	cursor.bind(string(sid), 0)
	// The leg ends having applied nothing of the window it was owed.
	cursor.end()

	pass := &readoptPass{registry: &helperRegistry{lifecycleCursors: store}}
	pass.settleReplayedSession(t.Context(), sid, "pane-a", cursor, 10)

	if store.wasCleared(string(sid)) {
		t.Fatal("an interrupted replay cleared the restart notice, claiming commands were settled that nobody applied")
	}
}

func TestASlowReplayIsNotAVerdictThatTheSessionIsUnreachable(t *testing.T) {
	store := newMemCursorStore()
	cursor := newLifecycleCursor(store, nil)
	const sid = session.ID("session-a")
	cursor.bind(string(sid), 0)

	pass := &readoptPass{registry: &helperRegistry{lifecycleCursors: store}}
	pass.settleReplayedSession(t.Context(), sid, "pane-a", cursor, 10)

	if store.wasCleared(string(sid)) {
		t.Fatal("a replay that had not reached its window head cleared the notice anyway")
	}
	cursor.relayed(10, 10)
	if err := cursor.applyFrame(t.Context(), 10, lifecycle.KindComplete, func(context.Context) {}); err != nil {
		t.Fatal(err)
	}
	waittest.WaitFor(t, "the late replay to clear the restart notice", func() bool {
		return store.wasCleared(string(sid))
	})
}
