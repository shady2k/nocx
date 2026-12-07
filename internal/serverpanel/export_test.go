package serverpanel

import "time"

// SetClock pins the source's clock for a test that has to cross the session
// bound without sleeping. It exists only in the test build: the product has one
// clock and no reason to be told another.
func SetClock(s *Source, now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}
