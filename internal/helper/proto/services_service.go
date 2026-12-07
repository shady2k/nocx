package proto

// The `services` service: the units a host's service manager reports, read
// through the far helper that already holds the connection (ALX-3108,
// ADR-727g63tr).
//
// # Why a service and not an ssh op
//
// The owner's invariant of 2026-09-13 puts every connection in the helper, so a
// list of units is a question asked ON that connection, by the side that owns
// it. What crosses here is a QUESTION and its ANSWER, never a command or an
// argv (D3): the helper owns which tool runs, with which fixed arguments, under
// which bound, and the sentence a failure is explained with.
//
// # Three outcomes, and no RPC-level refusal
//
// `available`, `unavailable` and `failed-transiently` are ANSWERS. In particular
// `unavailable` — a host with no service manager at all — is the service's
// answer, so the connection stays `serving` and the panel says which thing is
// missing instead of drawing an empty list.

// ServiceServices is the name of the helper service that lists this machine's
// units for a coordinator.
const ServiceServices = "services"

// OpServicesList asks for one listing pass. It takes no params: the tool, its
// arguments and its bound are the helper's, and a caller that could choose them
// could make the helper run a command it did not choose.
const OpServicesList = "list"

// The state spellings a listing answers with. They are this service's own
// values and the schema's enum is the fence that keeps them equal.
const (
	// ServicesStateAvailable: the pass ran and its list is the answer. An empty
	// list here means the host runs no services, which is a fact.
	ServicesStateAvailable = "available"
	// ServicesStateUnavailable: this host has no service manager the helper can
	// read. The panel turns it into "tool missing".
	ServicesStateUnavailable = "unavailable"
	// ServicesStateFailedTransiently: the pass hit its bound or its output was
	// truncated. Retryable, and never a connection-loss statement.
	ServicesStateFailedTransiently = "failed-transiently"
)

// ServicesListParams carries ONE thing a caller may say: which of the two fixed
// listings it wants. It is not a command, an argument, a host or an elevation —
// the two spellings map onto two argv this package owns, and the empty string is
// the JSON listing, which is what every caller that says nothing gets.
type ServicesListParams struct {
	// Format is "" or "json" for systemd's JSON listing, "plain" for the
	// no-legend plain one. Anything else is refused rather than guessed.
	Format string `json:"format,omitempty"`
}

// ServicesListResult is one listing pass.
type ServicesListResult struct {
	// State is one of the ServicesState* spellings.
	State string `json:"state"`
	// Units is never null: an empty pass marshals as [], so a reader never has
	// to tell "no services" from "no answer".
	Units []ServiceUnit `json:"units"`
	// Detail is a short, bounded sentence about a pass that did not answer with
	// a list. It is carried for a person, never parsed, and it never holds a
	// secret: the helper's own words about its own tool.
	Detail string `json:"detail,omitempty"`
}

// ServiceUnit is one unit as the panel shows it. These four fields are the ones
// that answer "is it running", and they are the ones systemd itself names —
// a second vocabulary for the same fact is the defect AD-8 names.
type ServiceUnit struct {
	// Unit is the full unit name ("sshd.service").
	Unit string `json:"unit"`
	// Load is the unit's load state ("loaded", "not-found").
	Load string `json:"load"`
	// Active is the unit's active state ("active", "inactive", "failed").
	Active string `json:"active"`
	// Description is the unit's one-line description.
	Description string `json:"description,omitempty"`
}
