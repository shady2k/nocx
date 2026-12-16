package transport

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
)

// The existing screen route also accepts demand for a helper-owned screen.
type screenVisibilitySource interface {
	SetScreenVisible(ctx context.Context, sessionID string, visible bool, revision uint64) error
}

// A receiver can be replaced while the same helper attachment survives. The
// sequence belongs to the coordinator, so a new receiver still fences the old one.
var nextScreenVisibilityRevision atomic.Uint64

type visibilityParams struct {
	SessionID string `json:"sessionId"`
	Visible   *bool  `json:"visible"`
}

type visibilityResult struct {
	Applied bool `json:"applied"`
}

func validateVisibilityRaw(raw json.RawMessage) string {
	var p visibilityParams
	if msg := decodeObject(raw, &p, "sessionId", "visible"); msg != "" {
		return msg
	}
	if p.Visible == nil {
		return "visible is required"
	}
	return validateSessionIDShape(p.SessionID)
}

// Assign report and reset revisions under the subscriber lock. The helper
// rejects older revisions even if a call outlives its socket or times out.
func (s *WSServer) reportVisibility(ctx context.Context, w *wsConn, p visibilityParams) bool {
	source, ok := s.screenResender.(screenVisibilitySource)
	if !ok {
		return false
	}
	revision := s.screenVisibilityReportRevision(session.ID(p.SessionID), w)
	return revision != 0 && source.SetScreenVisible(ctx, p.SessionID, *p.Visible, revision) == nil
}

func (s *WSServer) screenVisibilityReportRevision(sid session.ID, w *wsConn) uint64 {
	s.ringsMu.Lock()
	defer s.ringsMu.Unlock()
	rx := s.rx[sid]
	if rx == nil {
		return 0
	}
	rx.mu.Lock()
	defer rx.mu.Unlock()
	if rx.subscriber != w {
		return 0
	}
	return nextScreenVisibilityRevision.Add(1)
}

func (s *WSServer) resetScreenVisibility(ctx context.Context, sid session.ID) {
	source, ok := s.screenResender.(screenVisibilitySource)
	rx := s.getRx(sid)
	if !ok || rx == nil {
		return
	}
	rx.mu.Lock()
	revision := rx.screenResetRevision
	rx.mu.Unlock()
	if revision == 0 {
		return
	}
	if err := source.SetScreenVisible(ctx, string(sid), true, revision); err != nil {
		log.From(ctx).Debug("could not reset screen visibility", "session_id", string(sid), "error", err)
	}
}
