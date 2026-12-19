package transport

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
)

// PaneShellEnd captures the coordinator-owned route to one helper-held shell.
// Release gives back only the captured carrier, including on a failed end.
type PaneShellEnd struct {
	// ControlAvailable is a snapshot for layout admission. End checks the
	// helper identity and connection again after the recovery attempt stops.
	ControlAvailable bool
	End              func(context.Context) error
	Release          func()
}

type sessionClose struct {
	id                     session.ID
	owner                  *connState
	live                   session.Session
	recovery               *plannedBridgeRecovery
	attempt                <-chan struct{}
	shell                  PaneShellEnd
	hosted                 bool
	layoutClose            bool // paneMu, set when a committed layout deletion joins a live close
	keepAddressableOnError bool
	beforeEnd              func(context.Context) error
	done                   chan struct{}
	err                    error
}

var errPaneNoLongerInTab = errors.New("pane is no longer in the tab being closed")

type sessionCloseReceipt struct {
	id  session.ID
	err error
}

func (c *connState) rememberCloseLocked(id session.ID, err error) {
	index := slices.IndexFunc(c.recentlyExited, func(receipt sessionCloseReceipt) bool { return receipt.id == id })
	if index >= 0 {
		c.recentlyExited = slices.Delete(c.recentlyExited, index, index+1)
	}
	if len(c.recentlyExited) == maxRecentlyExitedSessions {
		copy(c.recentlyExited, c.recentlyExited[1:])
		c.recentlyExited = c.recentlyExited[:len(c.recentlyExited)-1]
	}
	c.recentlyExited = append(c.recentlyExited, sessionCloseReceipt{id: id, err: err})
}

func (c *connState) closeReceipt(id session.ID) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, receipt := range c.recentlyExited {
		if receipt.id == id {
			return true, receipt.err
		}
	}
	return false, nil
}

func (c *connState) recordClose(id session.ID, sess session.Session, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if current := c.sessions[id]; current != nil {
		if current != sess {
			return
		}
		delete(c.sessions, id)
	}
	c.rememberCloseLocked(id, err)
}

// reserveSessionClose shares the admission fence with opens and natural exits.
// The caller holds paneMu to capture the pane and its recovery together.
func (s *WSServer) reserveSessionClose(id session.ID, owner *connState, live session.Session, recovery *plannedBridgeRecovery, ref *PaneShellRef) *sessionClose {
	closing := &sessionClose{id: id, owner: owner, live: live, recovery: recovery, done: make(chan struct{})}
	if recovery != nil {
		closing.attempt = recovery.attempt
		ref = recovery.shell
	}
	closing.hosted = recovery != nil || (ref != nil && ref.Session == id && ref.HelperCommand != "")
	s.ringsMu.Lock()
	if _, exists := s.closing[id]; exists || (live != nil && !s.canClaimCloseLocked(live)) {
		s.ringsMu.Unlock()
		return nil
	}
	s.closing[id] = closing
	s.ringsMu.Unlock()
	if closing.hosted && ref != nil && s.paneShellReattacher != nil {
		closing.shell = s.paneShellReattacher.CapturePaneShellEnd(*ref)
	}
	return closing
}

func (s *WSServer) liveClose(sess session.Session) *sessionClose {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	closing := s.closing[sess.ID()]
	if closing != nil && (closing.live == sess ||
		(closing.recovery != nil && closing.recovery.adopted.SameIncarnation(sess.ID(), sess))) {
		return closing
	}
	return nil
}

func (s *WSServer) closeOwnedSession(ctx context.Context, owner *connState, id session.ID, ops *capability.SessionOperations) (bool, error) {
	s.paneMu.Lock()
	if s.findParkingForOwner(owner, id) != "" {
		s.paneMu.Unlock()
		if found, err := s.closeParkedPane("", owner, id); found {
			return true, err
		}
		return owner.closeReceipt(id)
	}

	s.ringsMu.Lock()
	pending := s.closing[id]
	s.ringsMu.Unlock()
	// A layout close can already own teardown when the renderer closes the
	// same session. Return that outcome even for an ordinary SSH channel.
	if pending != nil && pending.owner == owner {
		s.paneMu.Unlock()
		if err := waitReadopt(ctx, pending.done); err != nil {
			return true, err
		}
		return true, pending.err
	}

	paneID, recovery := s.findBridgeRecoveryLocked(id)
	rec := s.paneRecords[paneID]
	var closing *sessionClose
	if recovery != nil && rec != nil && rec.state == owner {
		closing = s.reserveSessionClose(id, owner, nil, recovery, nil)
		if closing != nil {
			s.cancelPaneRecovery(rec)
		}
	}
	if closing == nil {
		if live, ok := owner.get(id); ok {
			ref := s.paneRecords[live.PaneID()].reconnectShell()
			closing = s.reserveSessionClose(id, owner, live, nil, ref)
		}
	}
	s.paneMu.Unlock()
	if closing == nil {
		return owner.closeReceipt(id)
	}
	return true, s.completeSessionClose(ctx, closing, ops)
}

// Cancel publication before giving the recovery attempt back its locks.
func (s *WSServer) cancelPaneRecovery(rec *paneRecord) {
	rec.softRecovery = nil
	rec.hostedShell = nil
	rec.cancel()
}

// Keep an offline tab addressable for retry. A planned reset drops the pane
// bridge, but the original helper can still accept a close on its serving lane.
// Returns the panes currently in soft recovery so tabs.close can complete their
// close claim before deleting the tab from the layout.
func (s *WSServer) checkTabClose(panes map[string]struct{}) ([]string, error) {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	var softPanes []string
	for pane := range panes {
		rec, detached := s.paneRecords[pane], s.detachedPanes[pane]
		var recovery *plannedBridgeRecovery
		if rec != nil {
			recovery = rec.softRecovery
		} else if detached != nil {
			recovery = detached.softRecovery
		}
		if recovery == nil {
			continue
		}
		if recovery.shell == nil || s.paneShellReattacher == nil ||
			!s.paneShellReattacher.CapturePaneShellEnd(*recovery.shell).ControlAvailable {
			return nil, errors.New("the original shell is reconnecting; retry closing the tab after it reconnects")
		}
		softPanes = append(softPanes, pane)
	}
	return softPanes, nil
}

// closeTabSoftRecoveries runs the existing close claim for panes in soft
// recovery BEFORE tabs.close removes the tab from the layout. If the serving
// lane drops between admission and close, or admit rejects the delete before
// irreversible teardown, the pane and its carrier remain addressable.
func (s *WSServer) closeTabSoftRecoveries(ctx context.Context, panes []string, admit func(context.Context, string) error) error {
	for _, paneID := range panes {
		if err := s.closeTabSoftRecoveryPane(ctx, paneID, admit); err != nil {
			return err
		}
	}
	return nil
}

func (s *WSServer) closeTabSoftRecoveryPane(ctx context.Context, paneID string, admit func(context.Context, string) error) error {
	if admit != nil {
		if err := admit(ctx, paneID); err != nil {
			if errors.Is(err, errPaneNoLongerInTab) {
				return nil
			}
			return err
		}
	}
	s.paneMu.Lock()
	rec := s.paneRecords[paneID]
	detached := s.detachedPanes[paneID]
	var owner *connState
	var recovery *plannedBridgeRecovery
	var shell *PaneShellRef
	if rec != nil {
		owner, recovery, shell = rec.state, rec.softRecovery, rec.reconnectShell()
	} else if detached != nil {
		recovery = detached.softRecovery
		shell = detached.hostedShell.ref(paneID)
	}
	if recovery == nil || recovery.shell == nil {
		s.paneMu.Unlock()
		return nil
	}
	sid := recovery.shell.Session
	s.ringsMu.Lock()
	pending := s.closing[sid]
	s.ringsMu.Unlock()
	if pending != nil {
		s.paneMu.Unlock()
		if err := waitReadopt(ctx, pending.done); err != nil {
			return err
		}
		return pending.err
	}
	closing := s.reserveSessionClose(sid, owner, nil, recovery, shell)
	if closing == nil {
		s.paneMu.Unlock()
		return nil
	}
	closing.keepAddressableOnError = true
	if admit != nil {
		closing.beforeEnd = func(endCtx context.Context) error {
			return admit(endCtx, paneID)
		}
	}
	recovery.stopRequested = true
	if recovery.cancelAttempt != nil {
		recovery.cancelAttempt()
	}
	s.paneMu.Unlock()

	err := s.completeSessionClose(ctx, closing, nil)
	if err != nil {
		s.paneMu.Lock()
		if recovery.attempt == nil {
			recovery.stopRequested = false
		}
		s.paneMu.Unlock()
		if errors.Is(err, errPaneNoLongerInTab) {
			return nil
		}
		return err
	}
	s.paneMu.Lock()
	if cur := s.paneRecords[paneID]; cur != nil && cur.softRecovery == recovery {
		cur.softRecovery = nil
		cur.hostedShell = nil
	}
	if cur := s.detachedPanes[paneID]; cur != nil && cur.softRecovery == recovery {
		cur.softRecovery = nil
		cur.hostedShell = nil
	}
	s.paneMu.Unlock()
	return nil
}

func (s *WSServer) closeLayoutPane(paneID string) error {
	s.paneMu.Lock()
	rec := s.paneRecords[paneID]
	var owner *connState
	var recovery *plannedBridgeRecovery
	var shell *PaneShellRef
	if rec != nil {
		owner, recovery, shell = rec.state, rec.softRecovery, rec.reconnectShell()
	} else if detached := s.detachedPanes[paneID]; detached != nil {
		recovery = detached.softRecovery
		shell = detached.hostedShell.ref(paneID)
	}
	var closings []*sessionClose
	if recovery != nil {
		if closing := s.reserveSessionClose(recovery.shell.Session, owner, nil, recovery, shell); closing != nil {
			closings = append(closings, closing)
		}
	}
	for _, sess := range s.registry.List() {
		if sess.PaneID() != paneID || (recovery != nil && sess.ID() == recovery.shell.Session) || s.parkedPanes[paneID] != nil {
			continue
		}
		subscriber := owner
		if rx := s.getRx(sess.ID()); rx != nil {
			if _, state := rx.getSubscriber(); state != nil {
				subscriber = state
			}
		}
		if closing := s.reserveSessionClose(sess.ID(), subscriber, sess, nil, shell); closing != nil {
			closings = append(closings, closing)
		} else if pending := s.liveClose(sess); pending != nil {
			pending.layoutClose = true
		}
	}
	// An unplanned loss still gives its detached carrier back when the layout
	// closes. Without a planned recovery we lack its readoption fence.
	var release func()
	if recovery == nil && shell != nil && s.paneShellReattacher != nil {
		s.ringsMu.Lock()
		_, closing := s.closing[shell.Session]
		_, liveErr := s.registry.Get(shell.Session)
		s.ringsMu.Unlock()
		if !closing && liveErr != nil {
			release = s.paneShellReattacher.CapturePaneShellEnd(*shell).Release
		}
	}
	policy := s.unbindPaneLocked(paneID)
	s.paneMu.Unlock()
	if policy != nil {
		policy.PaneClosed(paneID)
	}
	if release != nil {
		release()
	}
	_, err := s.closeParkedPane(paneID, nil, "")
	for _, closing := range closings {
		err = errors.Join(err, s.completeSessionClose(s.lifetimeCtx, closing, nil))
	}
	return err
}

func (s *WSServer) finishCloseClaim(closing *sessionClose, err error) {
	closing.err = err
	s.releaseClose(closing.id)
	close(closing.done)
}

func (s *WSServer) completeSessionClose(ctx context.Context, closing *sessionClose, ops *capability.SessionOperations) error {
	var retired session.Session
	var err error
	if closing.recovery != nil {
		retired, err = s.endRecoveringShell(closing)
	} else {
		retired, err = s.endLiveSession(ctx, closing.live, ops)
		if retired == nil && ops != nil {
			// The RPC was refused before retirement. A layout deletion that
			// already committed still owns its independently authorized close.
			s.paneMu.Lock()
			retry := closing.layoutClose
			if !retry {
				s.finishCloseClaim(closing, err)
			}
			s.paneMu.Unlock()
			if !retry {
				return err
			}
			retired, err = s.endLiveSession(s.lifetimeCtx, closing.live, nil)
		}
	}
	if retired != nil {
		s.closeSession(closing.id, retired)
		s.releaseClosedPane(closing, retired)
	}
	if closing.owner != nil && !(closing.keepAddressableOnError && err != nil) && (retired != nil || closing.recovery != nil) {
		closing.owner.recordClose(closing.id, retired, err)
	}
	if err != nil && !capability.IsRefused(err) && !errors.Is(err, errPaneNoLongerInTab) {
		log.From(ctx).Warn("session termination unconfirmed", "session_id", closing.id, "error", err)
	}
	s.finishCloseClaim(closing, err)
	return err
}

func (s *WSServer) releaseClosedPane(closing *sessionClose, retired session.Session) {
	if release := closing.shell.Release; release != nil {
		defer release()
		if !s.supersededByNewerIncarnation(retired) {
			s.withdrawPaneObservation(closing.id)
			if admissions, ok := s.paneAdmissions.(paneAdmissionReleaser); ok {
				admissions.EndSessionAdmission(string(closing.id))
			}
		}
		return
	}
	if !s.supersededByNewerIncarnation(retired) {
		s.unwatchPane(closing.id)
	}
}

func (s *WSServer) endLiveSession(ctx context.Context, sess session.Session, ops *capability.SessionOperations) (session.Session, error) {
	before := func(retired session.Session) {
		s.closeLane(retired.ID())
		s.ringsMu.Lock()
		if rx := s.rx[retired.ID()]; rx != nil && rx.sameIncarnation(retired.Identity()) {
			rx.closeRequested.Store(true)
			rx.closeCompleted.Store(true)
		}
		s.ringsMu.Unlock()
	}
	if ops != nil {
		op, err := ops.ForSessionEnd(sess.ID(), sess.Identity())
		if err != nil {
			return nil, err
		}
		return op.Run(ctx, before)
	}
	retired, finish, err := s.registry.PrepareEndSession(sess.ID(), sess.Identity())
	if err != nil {
		return nil, err
	}
	before(retired)
	return retired, finish()
}

func (s *WSServer) endRecoveringShell(closing *sessionClose) (session.Session, error) {
	ctx, cancel := context.WithTimeout(s.lifetimeCtx, 10*time.Second)
	defer cancel()
	recovery := closing.recovery
	for _, done := range []<-chan struct{}{closing.attempt, recovery.cleaned} {
		if err := waitReadopt(ctx, done); err != nil {
			if !closing.keepAddressableOnError {
				s.deferCarrierRelease(recovery, closing.shell.Release)
			}
			return nil, err
		}
	}
	if closing.beforeEnd != nil {
		if err := closing.beforeEnd(ctx); err != nil {
			if !closing.keepAddressableOnError && closing.shell.Release != nil {
				closing.shell.Release()
			}
			return nil, err
		}
	}
	if adopted, err := s.registry.Get(closing.id); err == nil {
		if adopted.Identity() == recovery.adopted || adopted.Identity() == recovery.identity {
			retired, closeErr := s.endLiveSession(ctx, adopted, nil)
			if retired != nil {
				return retired, closeErr
			}
			err = closeErr
		} else {
			err = errors.New("a different session incarnation now holds the ID")
		}
		if !closing.keepAddressableOnError && closing.shell.Release != nil {
			closing.shell.Release()
		}
		return nil, err
	}
	if closing.shell.End == nil {
		if !closing.keepAddressableOnError && closing.shell.Release != nil {
			closing.shell.Release()
		}
		return nil, errors.New("the original remote shell's route is unavailable")
	}
	err := closing.shell.End(ctx)
	if err != nil {
		if !closing.keepAddressableOnError && closing.shell.Release != nil {
			closing.shell.Release()
		}
		return nil, err
	}
	if closing.shell.Release != nil {
		closing.shell.Release()
	}
	return nil, nil
}

// At a deadline each outstanding operation hands back the exact carrier when
// it leaves it. The close request settles independently of a stuck readopt.
func (s *WSServer) deferCarrierRelease(recovery *plannedBridgeRecovery, release func()) {
	if release == nil {
		return
	}
	afterAttempt := func() {
		if rx := recovery.previous; rx != nil {
			s.ringsMu.Lock()
			select {
			case <-rx.exitCleaned:
			default:
				rx.afterExit = release
				s.ringsMu.Unlock()
				return
			}
			s.ringsMu.Unlock()
		}
		release()
	}
	s.paneMu.Lock()
	if recovery.attempt != nil {
		recovery.afterAttempt = afterAttempt
		s.paneMu.Unlock()
		return
	}
	s.paneMu.Unlock()
	afterAttempt()
}
