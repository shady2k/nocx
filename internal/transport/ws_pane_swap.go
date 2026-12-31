package transport

// The transport's half of a quiet swap (design §5.2, nocx-oalo1.8.8).
//
// WHAT WAS MISSING. The open order spawns a hidden integrated candidate and
// adopts it into the registry while it is hidden; `Show` makes it the pane's
// shell once the pause expires with nothing typed. No `open` request ever named
// that session, so none of the per-session machinery handleOpen installs
// existed for it: no receiver, no output pump, no exit monitor, no lifecycle
// lane in this process, no integration axis entry. The renderer binds the shell
// the driver's observation named, attaches, and is answered by a transport that
// has never heard of it — the pane sat on its startup composer while every
// frame the lane published was dropped as "lifecycle.changed for unregistered
// lane". That is the defect this file exists to end, and it is exactly the
// shape ReadoptHostedSession already installs for a shell taken back after a
// restart; the difference is only that this session is already in the registry.
//
// THE ORDER IS THE INTERVAL'S. From the moment this returns, the pane has a
// servable shell: a receiver with a pump, an exit monitor, a lane and an axis
// entry. That is why the open order calls it BEFORE the store's binding moves
// and before the driver publishes the swap (ALX-2156 §2): a renderer that
// adopted the session first would attach to a ring nobody had made.

import (
	"context"
	"errors"
	"fmt"

	"github.com/shady2k/nocx/internal/session"
)

// PaneShellSwap names the shell a pane's open order quietly put in place of the
// one it showed first.
//
// Shown is the session the pane had — recorded so the caller can say which
// shell this replaces, and so a log line names both ends — and Hosted is
// everything the opener knows about the winner, in the same shape an ordinary
// hosted open answers with.
//
// THE EXPECTED FACTS RIDE HERE because the transport, not the order, owns the
// one commit: Conn and Generation are the binding the order raced under, and
// the pane record must still name exactly that binding and exactly Shown before
// anything moves.
type PaneShellSwap struct {
	PaneID            string
	Shown             session.ID
	Hosted            HostedSessionOpen
	ConnectionID      string
	BindingGeneration uint64
	// Store runs the one transaction that moves the pane's recorded binding
	// from Shown to the winner. Nil records nothing.
	Store func(ctx context.Context, paneID, fromID, toID string) error
	// Commit is the driver's conditional adoption. It checks the generation,
	// the connection and the old session under the driver's own lock, runs the
	// store callback inside it, and returns the snapshot to emit AFTER the
	// transport has released its pane fence — the publisher takes that fence
	// again. Nil is a build with no pane driver, and then the swap cannot
	// proceed: a swap nobody can commit is a pane that must stay as it is.
	Commit func(run func() error) (emit func(), ok bool, err error)
	// Reveal publishes the winner. It runs under the transport's pane fence and
	// before the driver's snapshot is emitted, so the observation that names
	// the new shell never arrives ahead of the session it names.
	Reveal func() error
}

// errSwapStale is the one refusal a stale swap answers with: the pane is no
// longer the one this order raced for, and the shell the person is looking at
// is not this candidate's to replace.
var errSwapStale = errors.New("transport: the pane no longer has the binding and shell this swap expected")

// AdoptSwappedShell installs the transport's half of a shell a quiet swap made
// the pane's, and commits the whole move or none of it.
//
// NOTHING HERE ADOPTS THE SESSION: the order already did, through the same
// hostedSpawn.run every hosted pane goes through, so the registry holds it and
// its lifecycle leg is already pumped. What was missing is only what the
// transport installs around a session it was told about, and this is that same
// set in the order ReadoptHostedSession names — then ONE commit under the pane
// fence that moves the store, the driver's binding and the recovery reference
// together (design §5.2; nocx-oalo1.8.8).
//
// THE ORDER IS THE INTERVAL'S. From the moment this returns successfully the
// pane has a servable shell; on a refusal nothing has moved, the old shell is
// still the one the pane has, and the caller closes the candidate it owns.
func (s *WSServer) AdoptSwappedShell(swap PaneShellSwap) error {
	if swap.Hosted.Session == nil || swap.PaneID == "" || swap.ConnectionID == "" || swap.BindingGeneration == 0 || swap.Shown == "" {
		return errors.New("transport: a swapped shell needs a pane, a session and the binding it belonged to")
	}
	hosted := swap.Hosted
	sid := hosted.Session.ID()
	rx := s.getOrCreateRx(hosted.Session)
	if rx == nil {
		return fmt.Errorf("transport: server is shutting down; the swapped shell %s was not installed",
			string(sid))
	}
	armLifecycleDetach(&hosted)
	// The holes come before the pump for handleOpen's reason: the observer
	// fires on the pump's own goroutine, so registering it after would leave a
	// window in which a hole is dropped instead of recorded.
	if hosted.ObserveOutputHoles != nil {
		hosted.ObserveOutputHoles(func(lost uint64, reason string) {
			rx.recordOutputHole(lost, sessionOutputHoleReason(reason))
		})
	}
	// Background, with monitorExit below as the closing end: the pump's
	// lifetime is the session's, and the session outlives every socket (AD-9).
	// This is the same interval ReadoptHostedSession names: owner is the
	// session and its replay ring; the closing event is the session's teardown,
	// which monitorExit waits on — never the request that ordered the swap,
	// which may already have gone (AD-9).
	s.pumpToRing(context.Background(), hosted.Session, rx.ring)
	// THE AXIS FIRST, THEN THE LANE — ReadoptHostedSession's order and its
	// reasons: a lane's live domain is published INTO the axis, so a lane
	// registered before the axis would carry it into nothing and the pane would
	// read `starting` for ever.
	if hosted.IntegrationShell != "" {
		s.noteSessionShell(sid, hosted.IntegrationShell)
	}
	if hosted.IntegrationStatus != "" && hosted.IntegrationShell != "" {
		s.RegisterIntegration(sid, hosted.IntegrationShell, hosted.IntegrationStatus,
			hosted.IntegrationReason, hosted.IntegrationShellVersion)
	}

	// THE PREPARATION ABOVE NEVER TOUCHED THE RECOVERY REFERENCE. Everything
	// from here is the one commit: the pane record, the driver's binding, the
	// store's row and the publication move together, or the pane keeps the
	// shell it has.
	s.paneMu.Lock()
	rec := s.paneRecords[swap.PaneID]
	if rec == nil || rec.bindingGeneration != swap.BindingGeneration ||
		rec.connectionID != swap.ConnectionID || rec.ctx.Err() != nil || rec.socketGone ||
		rec.hostedShell == nil || rec.hostedShell.Session != swap.Shown {
		s.paneMu.Unlock()
		s.abandonSwappedShell(sid, hosted.Session)
		return errSwapStale
	}
	if swap.Commit == nil {
		s.paneMu.Unlock()
		s.abandonSwappedShell(sid, hosted.Session)
		return errors.New("transport: the swapped shell has no driver to commit it")
	}
	var emit func()
	err := s.commitParkingReplacement(swap.PaneID, rx, hosted.Session, func() error {
		var ok bool
		var commitErr error
		emit, ok, commitErr = swap.Commit(func() error {
			if swap.Store == nil {
				return nil
			}
			// The swap outlives the request that ordered it. The recorded
			// pane's context owns the store write.
			return swap.Store(rec.ctx, swap.PaneID, string(swap.Shown), string(sid))
		})
		if commitErr != nil {
			return fmt.Errorf("transport: the swapped shell's binding was refused: %w", commitErr)
		}
		if !ok {
			return errSwapStale
		}
		return nil
	})
	if err != nil {
		s.paneMu.Unlock()
		s.abandonSwappedShell(sid, hosted.Session)
		return err
	}
	// THE PANE REMEMBERS THE SHELL IT NOW HAS, under the same fence that moved
	// the driver: a later transport loss asks the helper about THIS session.
	rec.hostedShell = hostedShellOf(sid, &hosted)
	rec.softRecovery = nil
	// A winner can already have exited. Arm its monitor only after the
	// stack owns it and there will be no more registrations for it.
	defer func() {
		if hosted.LifecycleLane != "" {
			s.RegisterLifecycleLane(hosted.LifecycleLane, sid)
		}
		rx.monitorOnce.Do(func() {
			go s.monitorExit(rx, hosted.Session)
		})
	}()
	// AND THE SESSION IS REVEALED BEFORE THE SNAPSHOT IS EMITTED. The
	// observation that names it and the registry that serves it must not
	// disagree about whether it exists.
	if swap.Reveal != nil {
		if rerr := swap.Reveal(); rerr != nil {
			// THE TRANSACTION AND THE DRIVER HAVE ALREADY MOVED, so the pane
			// is this shell's and the candidate is not closed for a publication
			// that failed after it became the pane's. Report the fact; the next
			// accept attempt is the order's own.
			s.paneMu.Unlock()
			emit()
			return fmt.Errorf("transport: the swapped shell %s could not be published: %w", string(sid), rerr)
		}
	}
	s.paneMu.Unlock()
	emit()
	return nil
}

// abandonSwappedShell takes back the registrations the candidate gained and
// leaves the shell to its owner. It runs OUTSIDE every transport lock: ending
// what the registrations named is the order's job once Show has refused.
func (s *WSServer) abandonSwappedShell(sid session.ID, sess session.Session) {
	s.unregisterLifecycleLanes(sid)
	s.unregisterIntegration(sid)
	if rx, present := s.removeRxFor(sid, sess.Identity()); present && rx != nil {
		rx.ring.close()
	}
}
