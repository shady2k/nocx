package transport

import (
	"context"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/paneview"
	"github.com/shady2k/nocx/internal/session"
)

// paneScreens is the transport's narrow view of the pane store (AD-8): what the
// emitting view reads, and what a session's end closes. It may not enrol, may
// not classify and may not type — the observation interval belongs to the
// enrolment act, and a second way to open one is the defect this seam exists to
// prevent.
type paneScreens interface {
	Frame(paneID string) (paneview.Frame, error)
	Withdraw(paneID string)
}

// WithPaneScreens attaches the store a pane's frame is read from.
//
// When it is not wired nothing is observed and every session runs exactly as
// before — the reading is an addition, never a dependency of the byte path.
func WithPaneScreens(s paneScreens) WSServerOption {
	return func(ws *WSServer) { ws.paneScreens = s }
}

// paneAdmissions is the transport's narrow view of the ADMISSION INTERVAL a
// pane's enrolment opened (AD-8, ADR-0058): a session that is over holds no
// admitted tool caller.
//
// It is a seam of its own rather than part of the pane store, because the thing
// that ends is not a reading of the screen: closing the watch and withdrawing
// the frame say nothing about the grant an agent's tool connection is holding,
// and that grant is what outlives a session nobody ended explicitly
// (nocx-9mn6z).
type paneAdmissions interface {
	// SessionEnded ends the interval a session's connections were admitted
	// under. Ending is idempotent and cannot fail: a caller racing a session
	// teardown must not have to care who won.
	SessionEnded(sessionID string)
}

// paneAdmissionsTransportLoss is an optional capability of paneAdmissions for
// sessions that ended due to transport loss rather than shell exit or explicit
// close (nocx-oalo1.7.2, C16). Admissions, tokens and dead sockets still end,
// while the far-helper carrier stays registered so a reconnect can ask the
// helper whether the shell is still running.
type paneAdmissionsTransportLoss interface {
	SessionTransportLost(sessionID string)
}

// WithPaneAdmissions attaches the end of the admission interval.
//
// When it is not wired, a session's end closes the observation and the frame
// and leaves anything an agent's tool connection was admitted under alone —
// which is what the transport did before this seam existed, and is why the
// composition root wires it.
func WithPaneAdmissions(a paneAdmissions) WSServerOption {
	return func(ws *WSServer) { ws.paneAdmissions = a }
}

// unwatchPane closes the observation when the SESSION is done — called from
// monitorExit, which waits on sess.Done().
//
// It is the end that does not depend on the enrolling shell surviving to send
// its own withdrawal: a session that is over cannot produce another frame, so
// keeping its watch alive would read a runtime that is about to be destroyed.
// The observation closes BEFORE the store, so a sweep that ran between the two
// would find no frame for a pane it is still watching — the ordinary race, and
// handled — but there is no reason to open it here.
//
// It is also the end that a session's own death reaches — an explicit close and
// a program that exited both surface as sess.Done() — so the ADMISSION goes with
// it, from the same call and in the same place. Leaving that to the enrolling
// shell's withdrawal was the defect (nocx-9mn6z): a pane whose shell never
// returned kept a live tool connection, and with it a grant nobody held, for as
// long as the socket happened to stay open.
func (s *WSServer) unwatchPane(sid session.ID) {
	s.withdrawPaneObservation(sid)
	if s.paneAdmissions != nil {
		s.paneAdmissions.SessionEnded(string(sid))
	}
}

func (s *WSServer) withdrawPaneObservation(sid session.ID) {
	if s.paneObserver != nil {
		s.paneObserver.Unwatch(string(sid))
	}
	if s.paneScreens != nil {
		s.paneScreens.Withdraw(string(sid))
	}
}

// paneAdmissionReleaser retires the admission without looking up a carrier.
// The caller holds the exact carrier release from the pane's closing claim.
type paneAdmissionReleaser interface {
	EndSessionAdmission(sessionID string)
}

// unwatchPaneTransportLost closes the observation and admissions of a session
// whose transport dropped while its far-helper shell may still be running.
func (s *WSServer) unwatchPaneTransportLost(sid session.ID) {
	s.withdrawPaneObservation(sid)
	if s.paneAdmissions != nil {
		if lost, ok := s.paneAdmissions.(paneAdmissionsTransportLoss); ok {
			lost.SessionTransportLost(string(sid))
		} else {
			s.paneAdmissions.SessionEnded(string(sid))
		}
	}
}

// paneIntentSource forwards ordinary renderer input to the helper that owns
// the pane. It extends the same helper session.intent operation used by
// target-bearing callers; it does not carry PTY bytes on the WebSocket.
//
// AccessEpoch is the other half of the same question and rides the same seam
// rather than a second lookup (nocx-zg3k3.3.1): a controller must present an
// epoch with every intent, so the transport has to be able to tell it which
// one — and "which helper holds this pane" is the lookup both methods need, so
// a second answer to it would be a second owner of one fact (AD-8).
type paneIntentSource interface {
	Intent(ctx context.Context, sessionID string, p proto.IntentParams) (proto.IntentResult, error)
	// AccessEpoch answers the epoch in force for a session's pane, or an
	// error when no helper holds it — the same cases Intent itself fails in.
	AccessEpoch(ctx context.Context, sessionID string) (uint64, error)
}

// WithPaneIntentSource attaches the helper route used by session.intent.
func WithPaneIntentSource(source paneIntentSource) WSServerOption {
	return func(ws *WSServer) { ws.paneIntentSource = source }
}
