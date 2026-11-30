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
type PaneShellSwap struct {
	PaneID string
	Shown  session.ID
	Hosted HostedSessionOpen
}

// AdoptSwappedShell installs the transport's half of a shell a quiet swap made
// the pane's.
//
// NOTHING HERE ADOPTS THE SESSION: the order already did, through the same
// hostedSpawn.run every hosted pane goes through, so the registry holds it and
// its lifecycle leg is already pumped. What was missing is only what the
// transport installs around a session it was told about, and this is that same
// set in the order ReadoptHostedSession names.
func (s *WSServer) AdoptSwappedShell(swap PaneShellSwap) error {
	if swap.Hosted.Session == nil || swap.PaneID == "" {
		return errors.New("transport: a swapped shell needs a pane and a session")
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
	s.pumpToRing(context.Background(), hosted.Session, rx.ring)
	rx.monitorOnce.Do(func() {
		go s.monitorExit(rx, hosted.Session)
	})
	// THE AXIS FIRST, THEN THE LANE — ReadoptHostedSession's order and its
	// reasons: a lane's live domain is published INTO the axis, so a lane
	// registered before the axis would carry it into nothing and the pane would
	// read `starting` for ever.
	if hosted.IntegrationStatus != "" && hosted.IntegrationShell != "" {
		s.RegisterIntegration(sid, hosted.IntegrationShell, hosted.IntegrationStatus,
			hosted.IntegrationReason, hosted.IntegrationShellVersion)
	}
	if hosted.LifecycleLane != "" {
		s.RegisterLifecycleLane(hosted.LifecycleLane, sid)
	}
	// THE PANE REMEMBERS THE SHELL IT NOW HAS. A later transport loss asks the
	// helper about THIS session; a record left naming the plain shell would ask
	// about a process this swap ended.
	s.paneMu.Lock()
	if rec := s.paneRecords[swap.PaneID]; rec != nil {
		rec.hostedShell = hostedShellOf(sid, &hosted)
	}
	s.paneMu.Unlock()
	return nil
}
