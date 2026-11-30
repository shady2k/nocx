package transport

import (
	"context"
	"errors"
	"sync"

	"github.com/shady2k/nocx/internal/session"
)

// parkedPane exists only after a pane has opened a hosted shell over its
// local one. paneMu guards its binding and owner. teardown orders a natural
// exit against a tab close even after the registry has retired the top ID.
type parkedPane struct {
	stack       session.PaneStack
	local       session.Ref
	remote      session.Ref
	localRx     *sessionRx
	localParams openParams
	owner       *connState
	teardown    sync.Mutex
	closeDone   chan struct{}
	closeErr    error
}

type parkingOpen struct {
	record     *paneRecord
	local      session.Session
	rx         *sessionRx
	generation uint64
}

func refOf(sess session.Session) session.Ref {
	return session.Ref{ID: sess.ID(), Identity: sess.Identity()}
}

func (p sessionWireRef) ref() session.Ref {
	return session.Ref{
		ID:       session.ID(p.SessionID),
		Identity: session.Identity{InstanceID: session.InstanceID(p.InstanceID), Epoch: p.SessionEpoch},
	}
}

func sessionWireRefOf(ref session.Ref) *sessionWireRef {
	return &sessionWireRef{SessionID: string(ref.ID), InstanceID: string(ref.Identity.InstanceID), SessionEpoch: ref.Identity.Epoch}
}

func (s *WSServer) prepareParking(paneID string, conn *wsConn, state *connState, expected session.Ref) (*parkingOpen, error) {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	record := s.paneRecords[paneID]
	local, owned := state.get(expected.ID)
	if record == nil || record.wconn != conn || record.busy || !owned ||
		local.PaneID() != paneID || local.Host() != "" || refOf(local) != expected {
		return nil, &openRefusal{code: -32602, message: "The pane no longer owns that local session"}
	}
	rx := s.getRx(local.ID())
	if rx == nil {
		return nil, &openRefusal{code: -32602, message: "The local session has no active attachment"}
	}
	record.busy = true
	return &parkingOpen{record: record, local: local, rx: rx, generation: record.bindingGeneration}, nil
}

func (s *WSServer) finishParkingOpen(open *parkingOpen, committed bool) {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	open.record.busy = false
	if !committed {
		open.record.bindingGeneration = open.generation
	}
}

// commitParking is called from the existing open commit point with paneMu,
// ringsMu and the local activity fence held. A failed answer keeps the local
// subscriber, helper attachment and geometry in place.
func (s *WSServer) commitParking(open *parkingOpen, remoteRx *sessionRx, remote session.Session, hosted *HostedSessionOpen, params openParams, ack func() error) error {
	record := open.record
	state := record.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.gone || state.sessions[open.local.ID()] != open.local || !s.canClaimCloseLocked(open.local) {
		return context.Canceled
	}
	conn, _ := open.rx.getSubscriber()
	if conn != record.wconn {
		return context.Canceled
	}
	parked := s.parkedPanes[params.PaneID]
	base, next := refOf(open.local), refOf(remote)
	stack := session.NewPaneStack(base)
	if parked != nil {
		stack = parked.stack
	}
	if !stack.Push(base, next) {
		return context.Canceled
	}
	if err := ack(); err != nil {
		return err
	}
	if parked == nil {
		parked = &parkedPane{local: base, localRx: open.rx, localParams: record.params}
		open.rx.parking.Store(parked)
		if s.parkedPanes == nil {
			s.parkedPanes = make(map[string]*parkedPane)
		}
		s.parkedPanes[params.PaneID] = parked
	}
	parked.remote, parked.owner, parked.stack = next, state, stack
	remoteRx.parking.Store(parked)
	open.rx.parkingGeneration.Add(1)
	// Remove only the renderer's subscription. The PTY keeps its current
	// size and records output while another session paints the pane.
	open.rx.clearSubscriber(conn)
	open.rx.ring.wake()
	delete(state.sessions, open.local.ID())
	state.sessions[remote.ID()] = remote
	params.Park = nil
	record.params = params
	record.hostedShell = hostedShellOf(remote.ID(), hosted)
	return nil
}

// commitParkingReplacement runs under the pane fence as the existing SSH
// reconnect publishes its replacement. The parked base stays underneath it.
func (s *WSServer) commitParkingReplacement(paneID string, rx *sessionRx, sess session.Session, ack func() error) error {
	parked := s.parkedPanes[paneID]
	if parked == nil {
		return ack()
	}
	stack := parked.stack
	next := refOf(sess)
	if !stack.Replace(parked.remote, next) {
		return context.Canceled
	}
	if err := ack(); err != nil {
		return err
	}
	parked.remote, parked.stack = next, stack
	rx.parking.Store(parked)
	return nil
}

// settleParkedExit runs after the remote helper has finished teardown. The
// exit carries the restored incarnation so the renderer can reclaim its
// existing handle through the normal attach and screen snapshot path.
func (s *WSServer) settleParkedExitLocked(parked *parkedPane, sess session.Session, clean bool) *sessionWireRef {
	paneID := sess.PaneID()
	if s.parkedPanes[paneID] != parked {
		return nil
	}
	active, _ := parked.stack.Active()
	exited := refOf(sess)
	if active == parked.local && active == exited {
		delete(s.parkedPanes, paneID)
		return nil
	}
	if !clean || !parked.stack.Pop(exited) {
		return nil
	}
	ref, _ := parked.stack.Active()
	local, err := s.registry.Get(ref.ID)
	if err != nil || refOf(local) != ref {
		delete(s.parkedPanes, paneID)
		return nil
	}
	if record := s.paneRecords[paneID]; record != nil {
		record.params = parked.localParams
		record.hostedShell = nil
		record.offer = false
	}
	parked.localRx.parkingGeneration.Add(1)
	return sessionWireRefOf(ref)
}

// findParkingForOwner is called with paneMu held. It consults only panes
// that have parked a session, including one waiting to complete restoration.
func (s *WSServer) findParkingForOwner(owner *connState, id session.ID) string {
	for paneID, parked := range s.parkedPanes {
		if (parked.remote.ID == id || parked.local.ID == id) &&
			(parked.owner == owner || owner.has(id)) {
			return paneID
		}
	}
	return ""
}

// closeParkedPane fences restoration before waiting for any helper I/O.
// Closing by the last foreground handle also works during an exit/rebind.
func (s *WSServer) closeParkedPane(paneID string, owner *connState, id session.ID) (bool, error) {
	s.paneMu.Lock()
	if paneID == "" {
		paneID = s.findParkingForOwner(owner, id)
	}
	parked := s.parkedPanes[paneID]
	if parked == nil {
		s.paneMu.Unlock()
		return false, nil
	}
	if parked.closeDone != nil {
		done := parked.closeDone
		s.paneMu.Unlock()
		<-done
		return true, parked.closeErr
	}
	parked.closeDone = make(chan struct{})
	refs := parked.stack.BeginClose()
	if record := s.paneRecords[paneID]; record != nil {
		record.cancel()
	}
	parked.localRx.parkingGeneration.Or(1)
	boundOwner := parked.owner
	s.paneMu.Unlock()

	parked.teardown.Lock()
	defer parked.teardown.Unlock()
	var closeErr error
	for _, ref := range refs {
		if sess, err := s.registry.Get(ref.ID); err == nil && refOf(sess) == ref {
			closeErr = errors.Join(closeErr, s.endPaneSession(sess))
			boundOwner.removeIfSame(sess)
		}
	}
	s.paneMu.Lock()
	delete(s.parkedPanes, paneID)
	parked.closeErr = closeErr
	close(parked.closeDone)
	s.paneMu.Unlock()
	return true, closeErr
}

func (s *WSServer) recordStackAttachment(rx *sessionRx, sess session.Session, owner *connState) {
	parked := rx.parking.Load()
	if parked == nil {
		return
	}
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	active, _ := parked.stack.Active()
	if active == refOf(sess) {
		parked.owner = owner
	}
}

func (c *connState) activeAt(id session.ID, rx *sessionRx) (session.Session, uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sess, owned := c.sessions[id]
	var generation uint64
	if rx != nil {
		generation = rx.parkingGeneration.Load()
	}
	return sess, generation, owned && generation%2 == 0
}

// The generation is odd while parked. A queued operation carries the exact
// generation it saw, including across a park and restore of the same ID.
func (rx *sessionRx) lockActive(generation uint64) bool {
	rx.activityMu.RLock()
	if generation%2 != 0 || rx.parkingGeneration.Load() != generation {
		rx.activityMu.RUnlock()
		return false
	}
	return true
}
