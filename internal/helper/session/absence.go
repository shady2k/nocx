package session

import "time"

// unclaimedSessionTTLDefault is the three-day absence policy (ADR-v7xk8mq8).
const unclaimedSessionTTLDefault = 3 * 24 * time.Hour

// defaultSweepInterval bounds how long an orphan can outlive its TTL before
// the scheduled sweep notices. It is independent of the absence policy.
const defaultSweepInterval = 10 * time.Minute

// defaultAbsenceNow is the daemon's clock when Options.Now is unset.
// The process test overlays this clock and the sweep interval at build time.
func defaultAbsenceNow() time.Time { return time.Now() }
