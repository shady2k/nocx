package app

// The quiet swap's two halves have one order, and getting it wrong is what made
// a swapped pane input-dead (design §5.2, nocx-oalo1.8.8; ALX-2156 §2).
//
// The winner was spawned and adopted by the order while it was hidden, and no
// `open` request ever named it. The transport therefore has none of the
// per-session machinery it installs around an open — its receiver, its output
// pump, its exit monitor, its lifecycle lane, its integration axis — and every
// one of those has to exist BEFORE anything publishes the session id. This test
// pins the order itself, which is the part a later refactor could invert
// without any other test noticing.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/transport"
)

// swapRecordingBinder is the store seam, recording what the swap asked of it.
type swapRecordingBinder struct {
	mu     sync.Mutex
	swaps  [][3]string
	events *[]string
}

func (b *swapRecordingBinder) BindSpawnedSession(context.Context, content.Session, string) error {
	return nil
}

func (b *swapRecordingBinder) note(event string) {
	if b.events != nil {
		*b.events = append(*b.events, event)
	}
}

func TestAQuietSwapInstallsTheTransportBeforeItPublishesTheShell(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := session.New(log.NewSlogAdapter(logger), &reachPTYFactory{stub: pty.NewStub(log.NewSlogAdapter(logger))})
	endSessionsOnCleanup(t, reg)

	// TWO REAL SHELLS: the one on screen when the order started, and the proved
	// candidate the order is about to put in its place.
	shown, err := reg.Open(context.Background(), session.Config{Kind: session.KindLocal, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open the shown shell: %v", err)
	}
	proved, err := reg.Open(context.Background(), session.Config{Kind: session.KindLocal, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open the proved shell: %v", err)
	}

	driver := panedriver.New("instance-under-test", log.NewSlogAdapter(logger))
	const paneID = "pane-swap"
	generation := driver.Bind(paneID, "conn-1")
	driver.AdoptSession(paneID, "conn-1", string(shown.ID()), "", generation)

	var events []string
	binder := &swapRecordingBinder{events: &events}
	carrier := &paneOrderCarrier{
		driver: driver, cfg: session.Config{PaneID: paneID},
		ctx: context.Background(), binder: binder,
		connectionID: "conn-1", generation: generation,
	}

	var swaps []transport.PaneShellSwap
	carrier.opener = &localHelperOpener{
		log:      logger,
		registry: reg,
		adoptSwappedShell: func(swap transport.PaneShellSwap) error {
			// THE ORDER, READ AT THE MOMENT IT MATTERS: nothing has published
			// this id yet — not the driver's binding and not the store — so the
			// renderer cannot have adopted a session the transport is still
			// installing.
			if current, ok := driver.CurrentSession(paneID, "conn-1", generation); !ok || current != string(shown.ID()) {
				t.Errorf("the transport was handed the proved shell while the pane already showed %q "+
					"(current=%v); a renderer can adopt it before its receiver exists", current, ok)
			}
			binder.mu.Lock()
			store := len(binder.swaps)
			binder.mu.Unlock()
			if store != 0 {
				t.Errorf("the store had already moved the binding before the transport was told; a " +
					"binding that outruns the receiver is a pane with a dead stream")
			}
			events = append(events, "transport")
			swaps = append(swaps, swap)
			// THE TRANSPORT'S ONE COMMIT, in the order the real one runs it:
			// the driver rechecks and runs the store transaction inside its
			// lock, the winner is revealed, and only then is the snapshot
			// emitted — after the transport has released its own fence.
			emit, ok, err := swap.Commit(func() error {
				if swap.Store == nil {
					return nil
				}
				return swap.Store(context.Background(), swap.PaneID, string(swap.Shown), string(swap.Hosted.Session.ID()))
			})
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("the pane moved on")
			}
			if swap.Reveal != nil {
				if rerr := swap.Reveal(); rerr != nil {
					return rerr
				}
			}
			emit()
			return nil
		},
	}

	shell := newOrderedShell()
	shell.res = hostedSpawnResult{
		Session: proved,
		Entry: helperclient.SessionEntry{
			HostSessionID: helperclient.HostSessionID{Generation: "gen-1", Session: string(proved.ID())},
		},
	}
	shell.proved()

	if err := carrier.Show(shell); err != nil {
		t.Fatalf("show the proved shell: %v", err)
	}

	if len(swaps) != 1 {
		t.Fatalf("the transport was handed %d swapped shells, want exactly one", len(swaps))
	}
	if got := swaps[0]; got.PaneID != paneID || got.Shown != shown.ID() || got.Hosted.Session != proved {
		t.Fatalf("the transport was handed %+v, want pane %q, shown %q, proved %q",
			got, paneID, shown.ID(), proved.ID())
	}
	// AND THEN THE PUBLICATION: the driver's binding names the proved shell, and
	// the store moved the pane onto it afterwards.
	if current, ok := driver.CurrentSession(paneID, "conn-1", generation); !ok || current != string(proved.ID()) {
		t.Fatalf("after the swap the pane shows %q (current=%v), want %q", current, ok, proved.ID())
	}
	binder.mu.Lock()
	swapsTaken := append([][3]string(nil), binder.swaps...)
	binder.mu.Unlock()
	if len(swapsTaken) != 1 || swapsTaken[0] != [3]string{paneID, string(shown.ID()), string(proved.ID())} {
		t.Fatalf("the store's swaps = %+v, want the pane moved from %q to %q",
			swapsTaken, shown.ID(), proved.ID())
	}
}

// SwapSessionPane records the quiet swap and takes its place in the events log.
func (b *swapRecordingBinder) SwapSessionPane(_ context.Context, paneID, fromID, toID string) error {
	b.mu.Lock()
	b.swaps = append(b.swaps, [3]string{paneID, fromID, toID})
	b.mu.Unlock()
	b.note("store")
	return nil
}

func (b *swapRecordingBinder) DeleteSession(context.Context, string) error { return nil }
