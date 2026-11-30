package transport

// A quiet swap's winner is a session no `open` ever named (design §5.2,
// nocx-oalo1.8.8). Everything the transport installs around a session it was
// told about has to be installed here too, or the pane binds a shell this
// process cannot serve.

import (
	"context"
	"errors"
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
	// binding would have made one: the generation and connection the order
	// raced under and the shell the pane currently shows.
	shown := session.ID("plain-shell-that-was-on-screen")
	const generation = uint64(7)
	ws.paneMu.Lock()
	if ws.paneRecords == nil {
		ws.paneRecords = make(map[string]*paneRecord)
	}
	ws.paneRecords["pane-swap"] = &paneRecord{
		ctx:               context.Background(),
		connectionID:      "conn-1",
		bindingGeneration: generation,
		hostedShell:       &hostedPaneShell{Session: shown, Generation: "gen-1"},
	}
	ws.paneMu.Unlock()

	err = ws.AdoptSwappedShell(PaneShellSwap{
		PaneID:            "pane-swap",
		Shown:             shown,
		ConnectionID:      "conn-1",
		BindingGeneration: generation,
		Commit: func(run func() error) (func(), bool, error) {
			if runErr := run(); runErr != nil {
				return nil, false, runErr
			}
			return func() {}, true, nil
		},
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

// TestQuietSwapRejectsStaleBindingAndClosingCandidate is the fence around the
// one commit (design §5.2; nocx-oalo1.8.8): a pane that moved on, or one whose
// lifetime is ending, is not the pane this order raced for, and neither may
// adopt a shell onto it.
func TestQuietSwapRejectsStaleBindingAndClosingCandidate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(rec *paneRecord)
	}{
		{name: "generation moved", mutate: func(rec *paneRecord) { rec.bindingGeneration++ }},
		{name: "connection moved", mutate: func(rec *paneRecord) { rec.connectionID = "conn-2" }},
		{name: "another shell shown", mutate: func(rec *paneRecord) { rec.hostedShell = &hostedPaneShell{Session: "someone-else"} }},
		{name: "pane closing", mutate: func(rec *paneRecord) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			rec.ctx = ctx
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, _, _ := newPanesWS(t)
			sess, err := ws.registry.Open(context.Background(), session.Config{Kind: session.KindLocal, Cols: 80, Rows: 24})
			if err != nil {
				t.Fatalf("open the candidate: %v", err)
			}
			t.Cleanup(func() { _ = ws.registry.Close(sess.ID()) })
			shown := session.ID("plain-shell-that-was-on-screen")
			const generation = uint64(7)
			rec := &paneRecord{
				ctx:               context.Background(),
				connectionID:      "conn-1",
				bindingGeneration: generation,
				hostedShell:       &hostedPaneShell{Session: shown, Generation: "gen-1"},
			}
			tc.mutate(rec)
			ws.paneMu.Lock()
			ws.paneRecords = map[string]*paneRecord{"pane-swap": rec}
			ws.paneMu.Unlock()

			err = ws.AdoptSwappedShell(PaneShellSwap{
				PaneID: "pane-swap", Shown: shown, ConnectionID: "conn-1", BindingGeneration: generation,
				Commit: func(run func() error) (func(), bool, error) {
					t.Error("a stale swap reached the driver's commit")
					return func() {}, true, nil
				},
				Hosted: HostedSessionOpen{Session: sess, Generation: "gen-1"},
			})
			if err == nil {
				t.Fatal("a stale swap was accepted")
			}
			ws.paneMu.Lock()
			after := ws.paneRecords["pane-swap"].hostedShell
			ws.paneMu.Unlock()
			if after == nil {
				t.Fatalf("a refused swap erased the pane's recovery reference")
			}
			if tc.name == "another shell shown" {
				if after.Session != "someone-else" {
					t.Fatalf("the recovery reference moved to %+v, want the shell the pane really shows", after)
				}
			} else if after.Session != shown {
				t.Fatalf("the pane's recovery reference moved to %+v, want the shell it showed %q", after, shown)
			}
			if rx := ws.getRx(sess.ID()); rx != nil {
				t.Fatal("a refused swap left a receiver behind")
			}
		})
	}
}

// TestQuietSwapBinderRefusalKeepsRecoverySID is the store's arm of the same
// fence: a transaction that refused leaves the pane on the shell it has, with
// its recovery reference untouched, and takes back only the candidate's
// registrations.
func TestQuietSwapBinderRefusalKeepsRecoverySID(t *testing.T) {
	ws, _, _ := newPanesWS(t)
	sess, err := ws.registry.Open(context.Background(), session.Config{Kind: session.KindLocal, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open the candidate: %v", err)
	}
	t.Cleanup(func() { _ = ws.registry.Close(sess.ID()) })
	shown := session.ID("plain-shell-that-was-on-screen")
	const generation = uint64(7)
	ws.paneMu.Lock()
	ws.paneRecords = map[string]*paneRecord{"pane-swap": {
		ctx:               context.Background(),
		connectionID:      "conn-1",
		bindingGeneration: generation,
		hostedShell:       &hostedPaneShell{Session: shown, Generation: "gen-1"},
	}}
	ws.paneMu.Unlock()

	err = ws.AdoptSwappedShell(PaneShellSwap{
		PaneID: "pane-swap", Shown: shown, ConnectionID: "conn-1", BindingGeneration: generation,
		Store: func(context.Context, string, string, string) error {
			return errors.New("the store refused the move")
		},
		Commit: func(run func() error) (func(), bool, error) {
			if runErr := run(); runErr != nil {
				return nil, false, runErr
			}
			return func() {}, true, nil
		},
		Hosted: HostedSessionOpen{Session: sess, Generation: "gen-1"},
	})
	if err == nil {
		t.Fatal("a refused store transaction was reported as a swap")
	}
	ws.paneMu.Lock()
	after := ws.paneRecords["pane-swap"].hostedShell
	ws.paneMu.Unlock()
	if after == nil || after.Session != shown {
		t.Fatalf("the pane's recovery reference moved to %+v, want %q", after, shown)
	}
	if rx := ws.getRx(sess.ID()); rx != nil {
		t.Fatal("a refused swap left a receiver behind")
	}
}

// TestQuietSwapReplaysProvedIntegrationOnAttach is the axis half of the swap:
// the prove fact the order saw before the swap must reach the pane's attach as
// `integrated`, not be left at `starting` for a shell that proved itself while
// it was hidden (design §5.2; nocx-oalo1.8.8).
func TestQuietSwapReplaysProvedIntegrationOnAttach(t *testing.T) {
	ws, _, _ := newPanesWS(t)
	ctx := context.Background()
	sess, err := ws.registry.Open(ctx, session.Config{Kind: session.KindLocal, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open the swapped shell: %v", err)
	}
	t.Cleanup(func() { _ = ws.registry.Close(sess.ID()) })
	sid := sess.ID()
	const generation = uint64(7)
	shown := session.ID("plain-shell-that-was-on-screen")
	ws.paneMu.Lock()
	ws.paneRecords = map[string]*paneRecord{"pane-swap": {
		ctx:               context.Background(),
		connectionID:      "conn-1",
		bindingGeneration: generation,
		hostedShell:       &hostedPaneShell{Session: shown, Generation: "gen-1"},
	}}
	ws.paneMu.Unlock()
	if err := ws.AdoptSwappedShell(PaneShellSwap{
		PaneID: "pane-swap", Shown: shown, ConnectionID: "conn-1", BindingGeneration: generation,
		Commit: func(run func() error) (func(), bool, error) {
			if err := run(); err != nil {
				return nil, false, err
			}
			return func() {}, true, nil
		},
		Hosted: HostedSessionOpen{
			Session: sess, Generation: "gen-1",
			IntegrationShell: "bash", IntegrationStatus: IntegrationIntegrated, IntegrationShellVersion: "5.2",
		},
	}); err != nil {
		t.Fatalf("AdoptSwappedShell: %v", err)
	}
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()
	assertNoRPCError(t, jsonrpcCallWithID(t, conn, "attach", map[string]any{"sessionId": string(sid), "offset": 0}, 2))
	_, got := readIntegrationWhere(t, conn, string(sid), "the swap's proved integration", func(f integrationChangedParams) bool {
		return f.Status == IntegrationIntegrated
	})
	if got.Shell != "bash" {
		t.Fatalf("the replay names shell %q, want bash", got.Shell)
	}
}
