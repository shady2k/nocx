package transport

// Taking a helper-hosted session back after the coordinator was replaced
// (nocx-k6p18.30) — the transport's half of it.
//
// WHAT WAS MISSING. The epic's sentence is "quit nocx mid-build on a remote
// host, reopen, and the build is still running". The helper genuinely kept the
// shell alive; the coordinator simply could not find it again. `sessions.live`
// is served straight off the in-process registry, so a new process held
// nothing; the durable binding had exactly one reader, restart reconciliation,
// and a verdict creates no session and opens no connection.
//
// WHY THE RE-ADOPTION IS SERVER-SIDE, and this is the decision worth
// recording. The tempting fix is to relax `judgeClaim`, which refuses a claim
// carried across a restart as `reasonForeignInstance`. That refusal is right
// and stays: an instance id names the PROCESS, and a claim carried across a
// restart could otherwise resolve to a different session than the renderer
// meant. So the renderer never re-adopts anything. The coordinator reads its
// own binding at start, re-attaches to the helper's existing host session, and
// adopts the result under a FRESH instance id — new process, new instance, the
// same authoritative session id, which is AD-7 as amended: the execution
// host's helper minted the id and the server adopts and returns it. The
// renderer then discovers the session through `sessions.live` like any other.
//
// THE INTERVAL, both ends named. From the moment ReadoptHostedSession returns
// nil — the helper has answered the attach and the registry holds the
// session — until that session is closed (the tab, or monitorExit on the
// shell's own exit), the session appears in `sessions.live` with the pane it
// was the pipe of. An attempt that fails at ANY step leaves nothing behind:
// no receiver, no ring, no registry entry, no pump. There is no state in which
// a session is listed as live having failed to be taken back.

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
)

// HostedSessionReattach re-attaches one helper-hosted session and adopts it
// into the registry. It is the coordinator's half — internal/app owns the
// helper connection, the consent decision and the registry insert — and this
// package supplies the only fact that half cannot know: `from`, the offset
// this machine's recording of that session ends at, which is where the
// attachment must resume so the two stretches of one stream share a
// coordinate.
//
// It returns the same shape an ordinary hosted open does, so the wiring below
// is the wiring handleOpen already does and not a second copy of it.
type HostedSessionReattach func(ctx context.Context, from uint64) (HostedSessionOpen, error)

// ReadoptHostedSession installs the transport-owned half of a session taken
// back from a helper: the replay ring at the offset the recording ends at, the
// hole observer, the output pump and the exit monitor.
//
// The receiver reserves the ID before the helper is asked and belongs to the
// re-adoption attempt until it binds the adopted session's identity. On
// failure, the attempt can only remove its own reservation.
func (s *WSServer) ReadoptHostedSession(ctx context.Context, sid session.ID, reattach HostedSessionReattach) error {
	if reattach == nil {
		return fmt.Errorf("transport: no re-attachment for session %s", string(sid))
	}
	rx, err := s.reserveReadoptRx(ctx, sid)
	if err != nil {
		return err
	}
	defer s.rollbackReadoptRx(sid, rx)

	hosted, err := reattach(ctx, rx.ring.recordedLocked())
	if err != nil {
		return err
	}
	if hosted.Session == nil {
		// The re-attachment succeeded far enough to have taken a lifecycle
		// domain over; refusing it here without this would leave that domain
		// in the kernel with a carrier nothing reads (nocx-k6p18.31). Both
		// arms below dispose it for the same reason, and it is the same
		// AbortLifecycle handleOpen already runs on its own failure paths.
		abortLifecycle(hosted)
		return fmt.Errorf("transport: re-attaching session %s returned no session", string(sid))
	}
	if hosted.Session.ID() != sid {
		// The helper answered about a different session than the binding
		// named. Refused rather than adopted: the id is the one thing the
		// whole reconciliation ordering is built on, and a coordinator that
		// silently accepted a substitution would attach one pane's ring to
		// another pane's shell.
		abortLifecycle(hosted)
		return fmt.Errorf("transport: re-attaching session %s answered for %s",
			string(sid), string(hosted.Session.ID()))
	}

	if !s.bindReadoptRx(hosted.Session, rx) {
		abortLifecycle(hosted)
		return fmt.Errorf("transport: session %s lost its receiver reservation", sid)
	}

	armLifecycleDetach(&hosted)
	// A soft reconnect is still provisional here. openInto publishes its
	// pane metadata under the captured binding after the helper returns.
	if _, soft := ctx.Value(softReconnectKey{}).(softReconnect); soft {
		rx.softReadoptPending.Store(true)
	} else {
		s.recordReadoptedPane(hosted)
	}

	// The helper's holes reach the ring from here, BEFORE the pump starts —
	// the same rule and the same reason as handleOpen's: the observer fires on
	// the pump's own goroutine as it reads, so registering it after the pump
	// would be a window in which a hole is dropped instead of recorded. On
	// this path the FIRST thing the attachment reports is usually a hole:
	// everything the host's bounded window reclaimed while no coordinator was
	// listening (nocx-k6p18.25's `hostWindow`).
	if hosted.ObserveOutputHoles != nil {
		hosted.ObserveOutputHoles(func(lost uint64, reason string) {
			rx.recordOutputHole(lost, sessionOutputHoleReason(reason))
		})
	}

	// No ack to wait for and no client to race: AD-7's rule that the open
	// result precedes a session's own traffic is about a client that has just
	// been told an id, and nobody has been told anything here. The pump starts
	// immediately so the bytes the host is still producing go to the recording
	// rather than being dropped by the helper's window, which is the thing
	// that was dropping them.
	//
	// Background is deliberate, with the same ownership handleOpen's pump has.
	// Owner: the session and its replay ring, which outlive every WebSocket
	// (AD-9) — and on this path outlive the coordinator too, which is the whole
	// point. Closing event: session teardown, in monitorExit below, which waits
	// on the session's Done and ends the read pump StartOutput started.
	s.pumpToRing(context.Background(), hosted.Session, rx.ring)
	rx.monitorOnce.Do(func() {
		go s.monitorExit(rx, hosted.Session)
	})
	// THE ORDER OF THE THREE CALLS BELOW IS THE WHOLE OF WHETHER THE PANE
	// SAYS ANYTHING (nocx-k6p18.31), and each one names what the next needs.
	//
	// The axis first: noteIntegrationLive refuses a session that is not on it,
	// so a lane registered before the axis would publish a live domain into
	// nothing and the pane would sit at `starting` for ever.
	//
	// The lane second: PublishLifecycle routes by lane, and an unregistered
	// lane is dropped with a debug line. The adoption's own publication has
	// already happened by now — inside the re-attachment, before this package
	// was told anything — which is why the replay below is not optional.
	//
	// The bridge third, and the replay last: the bridge is what lets the
	// shell's next frame arrive, and the replay is what delivers the fact the
	// adoption produced while nobody was listening. Without it the pane holds
	// an authenticated domain and renders as a plain terminal, which is
	// precisely the silent degrade this step exists to end.
	if hosted.IntegrationShell != "" {
		s.noteSessionShell(sid, hosted.IntegrationShell)
	}
	if hosted.IntegrationStatus != "" && hosted.IntegrationShell != "" {
		s.RegisterIntegration(sid, hosted.IntegrationShell, hosted.IntegrationStatus, hosted.IntegrationReason, hosted.IntegrationShellVersion)
	}
	if hosted.LifecycleLane != "" {
		s.RegisterLifecycleLane(hosted.LifecycleLane, sid)
		if hosted.LifecycleResumeIntact {
			s.restoreRunningCommand(ctx, sid, hosted.LifecycleLane)
		}
	}
	if hosted.StartLifecycle != nil {
		hosted.StartLifecycle()
	}
	s.replayLifecycleFacts(sid)
	// The replay derives nothing for a domain the helper already closed
	// before the lane registered — the one-shot settle it would have
	// carried was lost to the unregistered lane (nocx-zg3k3.5.3 Round 9).
	// The kernel still holds the domain's recorded terminal state; the
	// session's open entry settles from it here — behind an armed end hold
	// (nocx-zg3k3.5.11 Round 4), where the settle waits for the replayed
	// window instead of reading a kernel that has ingested nothing yet.
	if !s.settleWhenEndHoldLifts(sid) {
		s.settleAdoptedTerminalDomains(sid)
	}
	return nil
}

// restoreRunningCommand restores the authenticated start already committed at
// the replay cursor. It must run before the bridge, so a completion retained
// by the helper can settle the same attempt even if it arrived during restart.
func (s *WSServer) restoreRunningCommand(ctx context.Context, sid session.ID, lane lifecycle.LaneID) {
	if s.lifecyclePub == nil {
		return
	}
	ledger := s.ledgerForBlocks()
	if ledger == nil {
		return
	}
	open := s.adoptableOpenBlock(sid)
	if open.EntryID == "" || open.Fence != "" {
		return
	}
	entry, err := ledger.Entry(ctx, open.EntryID)
	if err != nil {
		log.From(ctx).Warn("cannot read the reattached command", "session", sid, "error", err)
		return
	}
	if entry == nil || entry.Kind != content.EntryShell || entry.Phase != content.PhaseBound || entry.StartedAt == nil {
		return
	}
	for _, execution := range entry.Executions {
		if execution.EndedAt != nil || !slices.ContainsFunc(execution.Artifacts, func(a content.Artifact) bool {
			return a.ID == open.ArtifactID
		}) {
			continue
		}
		shellID := execution.ShellAttempt()
		if entry.Client == lifecycleShellLedgerClient {
			shellID = entry.ID
		}
		if shellID == "" {
			return
		}
		if err := s.lifecyclePub.RestoreRunningAttempt(lane, lifecycle.RunningAttempt{
			ID: lifecycle.AttemptID(entry.ID), ShellID: lifecycle.AttemptID(shellID),
			Command: entry.Intent, Cwd: entry.Cwd, StartedAt: time.UnixMilli(*entry.StartedAt),
		}); err != nil {
			log.From(ctx).Debug("reattached lifecycle did not take the retained command", "session", sid, "error", err)
		}
		return
	}
}

// reserveReadoptRx reserves admission before waiting for old bindings and
// output to drain. The predecessor keeps its receiver until its monitor
// claims teardown, so a failed or cancelled Attach cannot orphan its bindings.
func (s *WSServer) reserveReadoptRx(ctx context.Context, sid session.ID) (*sessionRx, error) {
	cleaned, err := s.beginReadopt(sid)
	if err != nil {
		return nil, err
	}
	defer func() {
		s.ringsMu.Lock()
		delete(s.readopting, sid)
		s.ringsMu.Unlock()
	}()
	if err := waitReadopt(ctx, cleaned); err != nil {
		return nil, err
	}

	// A closed ring can still have bytes owed to the store. Read the cursor
	// only after those appends finish and no old receiver can admit a pump.
	s.ringsMu.Lock()
	drain := s.recorderDrains[sid]
	s.ringsMu.Unlock()
	if drain != nil {
		if err := waitReadopt(ctx, drain.done); err != nil {
			return nil, err
		}
	}
	from := s.recordedThrough(ctx, sid)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	if s.stopped {
		return nil, fmt.Errorf("transport: server is shutting down; session %s was not taken back", sid)
	}
	if _, err := s.registry.Get(sid); err == nil || s.rx[sid] != nil {
		return nil, fmt.Errorf("transport: session %s is already live", sid)
	}
	return s.installRxLocked(sid, from), nil
}

func waitReadopt(ctx context.Context, done <-chan struct{}) error {
	if done != nil {
		select {
		case <-ctx.Done():
		case <-done:
		}
	}
	return ctx.Err()
}

func (s *WSServer) beginReadopt(sid session.ID) (<-chan struct{}, error) {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	if s.stopped {
		return nil, fmt.Errorf("transport: server is shutting down; session %s was not taken back", sid)
	}
	if _, closing := s.closing[sid]; closing {
		return nil, fmt.Errorf("transport: session %s is still closing", sid)
	}
	current := s.rx[sid]
	if _, pending := s.readopting[sid]; pending || (current != nil && !current.hasIncarnation) {
		return nil, fmt.Errorf("transport: session %s is already being taken back", sid)
	}
	if _, err := s.registry.Get(sid); err == nil {
		return nil, fmt.Errorf("transport: session %s is already live", sid)
	}

	s.readopting[sid] = struct{}{}
	if current != nil {
		return current.exitCleaned, nil
	}
	return s.exitCleanup[sid], nil
}

func (s *WSServer) bindReadoptRx(sess session.Session, rx *sessionRx) bool {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	if s.stopped || s.rx[sess.ID()] != rx || rx.hasIncarnation || !s.canClaimCloseLocked(sess) {
		return false
	}
	rx.bindIncarnation(sess.Identity())
	return true
}

func (s *WSServer) rollbackReadoptRx(sid session.ID, rx *sessionRx) {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	if rx.hasIncarnation {
		return
	}
	if s.rx[sid] == rx {
		delete(s.rx, sid)
	}
	rx.ring.close()
}

// recordedThrough is where this machine's recording of a session ends: the
// offset the next byte belongs at, and therefore both where the re-attachment
// must resume the HOST's stream and where the ring's own persistence cursor
// starts (the recorder loop reads it from the ring, not from here — one store
// read per re-adoption, not one per session).
//
// It asks the RECORDER and not a second store, because the recorder is the one
// owner of that number — it is the single writer of the recording's tables and
// the only thing that knows what its own retention bound dropped (AD-8, and
// SessionOutputRecorder's own comment says the read and the write are two
// halves of one capability).
//
// Zero on every failure and on a server with no recorder at all, and that is
// the honest answer rather than a degrade to hide. Zero means "the recording
// starts at the beginning", which is true when there is no recording; the
// consequence is a hole recorded from zero to wherever the stream actually
// resumes, which is a statement about what is missing rather than a silent
// splice. A wrong NON-zero guess would do the opposite and claim a recording
// holds bytes it never had.
func (s *WSServer) recordedThrough(ctx context.Context, sid session.ID) uint64 {
	if s.sessionRecorder == nil {
		return 0
	}
	rec, err := s.sessionRecorder.RecoveryStatus(ctx, string(sid))
	if err != nil {
		s.log.Warn("a session's recovery metadata could not be read, so it resumes from the beginning; whatever is already recorded will be reported as a hole",
			"session_id", string(sid), "error", err)
		return 0
	}
	return rec.Produced
}

// abortLifecycle disposes a re-attachment's lifecycle channel when the
// transport refuses the session it belongs to. Safe on an open that has none.
func abortLifecycle(hosted HostedSessionOpen) {
	if hosted.AbortLifecycle != nil {
		hosted.AbortLifecycle()
	}
}

// armLifecycleDetach gives every hosted entry path the same orderly ending.
// The registry invokes it before closing the session carrier (ADR-0076).
// Arm before any pump starts, including when no lifecycle bridge can start:
// shutdown must still dispose that leg as a handover, never as carrier loss.
func armLifecycleDetach(hosted *HostedSessionOpen) {
	if hosted == nil || hosted.Session == nil || hosted.DetachLifecycle == nil {
		return
	}
	if detacher, ok := hosted.Session.(interface{ SetLifecycleDetach(func()) }); ok {
		detacher.SetLifecycleDetach(hosted.DetachLifecycle)
	}
}
