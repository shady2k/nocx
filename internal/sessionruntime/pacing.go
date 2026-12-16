package sessionruntime

import "time"

// Only publication is paced. No snapshot or PTY bytes are retained by the
// timer. The session lock orders it with geometry, holds and explicit reads.
type screenPacing struct {
	hidden  bool
	last    time.Time
	pending *time.Timer
}

func (p *screenPacing) cancel() {
	if p.pending != nil {
		p.pending.Stop()
		p.pending = nil
	}
}

func (p *screenPacing) published() {
	p.cancel()
	if p.hidden {
		p.last = time.Now()
	}
}

// SetScreenVisible flushes a pending ordinary frame on reveal. A program's
// synchronized-output hold still owns its own release and fail-open bound.
func (s *Session) SetScreenVisible(visible bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.live(); err != nil {
		return err
	}
	s.pacing.hidden = !visible
	if visible {
		s.pacing.last = time.Time{}
		hadPending := s.pacing.pending != nil
		s.pacing.cancel()
		if hadPending {
			return s.publishNowLocked()
		}
	}
	return nil
}

func (s *Session) deferHiddenLocked() bool {
	p := &s.pacing
	if !p.hidden {
		return false
	}
	delay := 200*time.Millisecond - time.Since(p.last)
	if delay <= 0 {
		return false
	}
	if p.pending == nil {
		// A stopped callback may already be waiting for mu. Only the
		// timer that owns this interval may publish its trailing frame.
		var timer *time.Timer
		timer = time.AfterFunc(delay, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if p.pending != timer {
				return
			}
			p.pending = nil
			if s.live() == nil {
				_ = s.publishNowLocked()
			}
		})
		p.pending = timer
	}
	return true
}
