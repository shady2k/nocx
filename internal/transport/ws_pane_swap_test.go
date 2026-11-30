package transport

// A quiet swap's winner is a session no `open` ever named (design §5.2,
// nocx-oalo1.8.8). Everything the transport installs around a session it was
// told about has to be installed here too, or the pane binds a shell this
// process cannot serve.

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestASwappedShellIsServableBeforeAnythingPublishesIt(t *testing.T) {
	ws, _, term := newPanesWS(t)

	sess, err := ws.registry.Open(context.Background(), session.Config{
		Kind: session.KindLocal, Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatalf("open the shell the order would have spawned: %v", err)
	}
	t.Cleanup(func() { _ = ws.registry.Close(sess.ID()) })
	sid := sess.ID()
	const lane = lifecycle.LaneID("lane-swapped")

	// A pane record exists for the swap to update, exactly as an open's own
	// binding would have made one.
	ws.paneMu.Lock()
	if ws.paneRecords == nil {
		ws.paneRecords = make(map[string]*paneRecord)
	}
	ws.paneRecords["pane-swap"] = &paneRecord{}
	ws.paneMu.Unlock()

	err = ws.AdoptSwappedShell(PaneShellSwap{
		PaneID: "pane-swap",
		Shown:  session.ID("plain-shell-that-was-on-screen"),
		Hosted: HostedSessionOpen{
			Session:                 sess,
			Generation:              "gen-1",
			Host:                    "host.example",
			Account:                 "dev",
			LifecycleLane:           lane,
			IntegrationShell:        "bash",
			IntegrationStatus:       IntegrationIntegrated,
			IntegrationShellVersion: "5.2",
			ObserveOutputHoles:      func(func(uint64, string)) {},
		},
	})
	if err != nil {
		t.Fatalf("AdoptSwappedShell: %v", err)
	}

	// THE RECEIVER: the pane's bind is answered from a ring this process made.
	rx := ws.getRx(sid)
	if rx == nil {
		t.Fatal("the swapped shell got no receiver: an attach would find no ring to deliver from")
	}
	// THE LANE: without this registration every lifecycle frame the shell
	// publishes is dropped as "lifecycle.changed for unregistered lane", and the
	// pane reads a conventional terminal for a shell that is integrated.
	ws.lifecycleMu.Lock()
	owner, registered := ws.lifecycleLanes[lane]
	ws.lifecycleMu.Unlock()
	if !registered || owner != sid {
		t.Fatalf("the lane %q is registered for %q, want %q — a frame from this shell reaches nobody",
			lane, owner, sid)
	}
	// THE AXIS: the attach replays it, so the pane learns the shell is
	// integrated instead of sitting at "Checking this shell…".
	ws.integrationMu.Lock()
	entry := ws.integrations[sid]
	ws.integrationMu.Unlock()
	if entry == nil || entry.status != IntegrationIntegrated || entry.shell != "bash" {
		t.Fatalf("the integration axis holds %+v, want bash/integrated", entry)
	}
	// THE PANE'S MEMORY OF ITS SHELL: a later transport loss asks about the
	// shell that is on screen now, not the plain one the swap ended.
	ws.paneMu.Lock()
	hostedShell := ws.paneRecords["pane-swap"].hostedShell
	ws.paneMu.Unlock()
	if hostedShell == nil || hostedShell.Session != sid || hostedShell.Generation != "gen-1" {
		t.Fatalf("the pane records %+v as its hosted shell, want the swapped session %q", hostedShell, sid)
	}

	// AND THE OUTPUT FLOWS: the pump is reading the session, so what the shell
	// printed while it was hidden — and what it prints next — lands in the ring
	// the pane binds.
	term.emit(t, "a prompt the pane will draw")
	waittest.WaitFor(t, "the swapped shell's output to reach its ring", func() bool {
		rx.ring.mu.Lock()
		defer rx.ring.mu.Unlock()
		return rx.ring.written() > 0
	})
}
