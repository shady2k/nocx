package proto

// ServiceSystemd executes a named, read-only operation on this helper's host.
const ServiceSystemd = "systemd"

// OpSystemdListUnits returns the bounded raw command result as ProbeExecResult.
const OpSystemdListUnits = "list-units"

// SystemdListUnitsParams selects one of the helper's two fixed argv lists.
type SystemdListUnitsParams struct {
	Format string `json:"format"`
}
