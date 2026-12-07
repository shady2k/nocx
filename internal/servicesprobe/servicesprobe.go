// Package servicesprobe reads the host's service units with the host's own
// tool, on the far side of the connection that already exists (ALX-3108).
//
// ONE TOOL, NOT A LADDER. Ports has three candidates because a host may carry
// any of them; systemd is the only service manager this product supports, so a
// ladder here would be a fiction with one rung. What the pass does carry is the
// port package's execution seam (portsprobe.Runner), because that seam already
// owns argv-not-shell, the output bound and the process-group kill — a second
// executor would be a second answer to those three questions.
//
// RAW TEXT, NOT A PARSED LIST. The child that consumes this answer parses,
// filters and sorts the rows itself, so a parsed shape here would be a second
// owner of systemd's format — and the one that silently disagrees the day a
// field is added.
package servicesprobe

import (
	"context"
	"errors"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/portsprobe"
)

// The two listings the contract fixes. Their arguments are written here and
// nowhere else: a caller names a format, never a command.
var (
	listArgvJSON = []string{
		"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json",
	}
	listArgvPlain = []string{
		"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend",
	}
)

// List runs one listing pass and answers with the command's exit status and its
// unparsed text.
//
// A host without systemctl is `unavailable`, which the panel reports as "tool
// missing" — not as a broken helper. A pass that hit its capture bound is
// `failed-transiently`, because a prefix of a table is not a table.
func List(ctx context.Context, runner portsprobe.Runner, format string) proto.ServicesListResult {
	if runner == nil {
		return proto.ServicesListResult{State: proto.ServicesStateFailedTransiently, Detail: "no runner is wired"}
	}
	argv, ok := argvFor(format)
	if !ok {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Detail: "the listing format is not one of the two this service has",
		}
	}
	res, err := runner.Run(ctx, portsprobe.Command{Argv: argv})
	if err != nil {
		if errors.Is(err, portsprobe.ErrCommandAbsent) {
			return proto.ServicesListResult{
				State:  proto.ServicesStateUnavailable,
				Detail: "systemctl is not on this host",
			}
		}
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Detail: "the listing could not be executed",
		}
	}
	if res.Truncated {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Detail: "the listing was longer than the capture bound",
		}
	}
	// The exit status is an ANSWER, not a failure: 127 is how a host says it has
	// no systemctl, and the child decides what to draw from that.
	return proto.ServicesListResult{
		State:  proto.ServicesStateAvailable,
		Exit:   res.ExitStatus,
		Stdout: string(res.Stdout),
	}
}

// argvFor maps the ONE thing a caller may say onto the two commands this package
// owns. An unknown spelling is refused rather than defaulted: a listing nobody
// asked for is a wrong answer with a plausible shape.
func argvFor(format string) ([]string, bool) {
	switch format {
	case "", "json":
		return listArgvJSON, true
	case "plain":
		return listArgvPlain, true
	default:
		return nil, false
	}
}
