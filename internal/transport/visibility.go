package transport

import (
	"context"
	"encoding/json"

	"github.com/shady2k/nocx/internal/session"
)

type ScreenVisibility interface {
	SetScreenVisible(ctx context.Context, sessionID string, visible bool) error
}

func WithScreenVisibility(source ScreenVisibility) WSServerOption {
	return func(s *WSServer) { s.screenVisibility = source }
}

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

// The session lane orders rapid switches. Only the current subscriber may
// report visibility; a displaced window cannot throttle its successor.
func (s *WSServer) reportVisibility(ctx context.Context, w *wsConn, p visibilityParams) bool {
	rx := s.getRx(session.ID(p.SessionID))
	if rx == nil || s.screenVisibility == nil {
		return false
	}
	if current, _ := rx.getSubscriber(); current != w {
		return false
	}
	return s.screenVisibility.SetScreenVisible(ctx, p.SessionID, *p.Visible) == nil
}
