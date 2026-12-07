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
// A host without systemctl is an ANSWER: the listing ran, the host said 127,
// and the child draws its own "tool missing" from that. A pass that hit its
// capture bound, or one whose command did not exit with a status in 0…255, is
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
			// A host WITHOUT systemctl is an answer, not an outage: the child's own
			// contract spells it `ok`, exit 127, empty output (docs/panel.md,
			// ADR-5pfm5ste §5), which is how `systemctl` itself reports a missing
			// program. `unavailable` means this connection cannot tell, and a host
			// that plainly lacks the tool is not that.
			return proto.ServicesListResult{
				State:  proto.ServicesStateAvailable,
				Exit:   127,
				Stdout: "",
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
	// A killed command reports -1 on Unix, and the contract's `exit` is
	// `minimum: 0, maximum: 255`: a status outside that range is a pass that did
	// not produce an answer, not an exit code to hand over.
	if res.ExitStatus < 0 || res.ExitStatus > 255 {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Detail: "the listing did not exit with a status",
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
