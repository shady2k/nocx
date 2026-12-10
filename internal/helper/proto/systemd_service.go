package proto

import "regexp"

// ServiceSystemd executes a named, read-only operation on this helper's host.
const ServiceSystemd = "systemd"

// OpSystemdListUnits returns the bounded raw command result as ProbeExecResult.
const (
	OpSystemdListUnits = "list-units"
	OpSystemdStatus    = "status"
	OpSystemdJournal   = "journal"
	OpSystemdUptime    = "uptime"
)

// SystemdListUnitsParams selects one of the helper's two fixed argv lists.
type SystemdListUnitsParams struct {
	Format string `json:"format"`
}

type SystemdUnitParams struct {
	Unit string `json:"unit"`
}

// ErrCodeSystemdUtilityUnavailable reports a missing program before execution.
const ErrCodeSystemdUtilityUnavailable = "utility_unavailable"

// SystemdJournalOutputCap bounds stdout and stderr independently. Their
// combined base64 encoding leaves room for the JSON helper response envelope
// within MaxFrameBytes and fits the larger panel frame.
const SystemdJournalOutputCap = 352 << 10

var serviceUnit = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.@\\-]*\.service$`)

func ValidSystemdUnit(unit string) bool {
	return len(unit) <= 256 && serviceUnit.MatchString(unit)
}
