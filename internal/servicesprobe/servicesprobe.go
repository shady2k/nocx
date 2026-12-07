// Package servicesprobe reads the host's service units with the host's own
// tool, on the far side of the connection that already exists (ALX-3108).
//
// ONE TOOL, NOT A LADDER. Ports has three candidates because a host may carry
// any of them; systemd is the only service manager this product supports, so a
// ladder here would be a fiction with one rung. What the pass does carry is the
// port package's execution seam (portsprobe.Runner), because that seam already
// owns argv-not-shell, the output bound and the process-group kill — a second
// executor would be a second answer to those three questions.
package servicesprobe

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/portsprobe"
)

// listArgv is the ONE command this package runs. It is argv, never a command
// line: no caller text can reach it, and there is no parameter to inject.
var listArgvJSON = []string{
	"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json",
}

// listArgvPlain is the second of the two listings the panel's child may ask
// for: it is what davish requests when a successful JSON command did not return
// JSON. Two constants, never a caller's string.
var listArgvPlain = []string{
	"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend",
}

// List runs one listing pass and answers in the wire's spelling.
//
// A host without systemctl is `unavailable`, which the panel reports as "tool
// missing" — not as a broken helper. A pass that hit its bound or whose output
// was truncated is `failed-transiently`, because a prefix of a table is not a
// table and reading one as "no services" is the defect the bound exists to
// prevent.
func List(ctx context.Context, runner portsprobe.Runner, format string) proto.ServicesListResult {
	// EVERY ANSWER CARRIES A LIST, even the ones that are not a list: `units`
	// marshals as [] and never null, because a panel that receives null has to
	// guess whether the host runs no services or answered with nothing. The
	// probe's own failure states say which it is in `state`.
	empty := []proto.ServiceUnit{}
	if runner == nil {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Units:  empty,
			Detail: "no runner is wired",
		}
	}
	argv, ok := argvFor(format)
	if !ok {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Units:  empty,
			Detail: "the listing format is not one of the two this service has",
		}
	}
	res, err := runner.Run(ctx, portsprobe.Command{Argv: argv})
	if err != nil {
		if errors.Is(err, portsprobe.ErrCommandAbsent) {
			return proto.ServicesListResult{
				State:  proto.ServicesStateUnavailable,
				Units:  empty,
				Detail: "systemctl is not on this host",
			}
		}
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Units:  empty,
			Detail: "the listing could not be executed",
		}
	}
	if res.Truncated {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Units:  empty,
			Detail: "the listing was longer than the capture bound",
		}
	}
	if res.ExitStatus != 0 {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Units:  empty,
			Detail: "systemctl exited " + strconv.Itoa(res.ExitStatus),
		}
	}
	units, parseErr := parse(res.Stdout)
	if parseErr != nil {
		return proto.ServicesListResult{
			State:  proto.ServicesStateFailedTransiently,
			Units:  empty,
			Detail: parseErr.Error(),
		}
	}
	return proto.ServicesListResult{State: proto.ServicesStateAvailable, Units: units}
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

// parse turns systemd's JSON array into the wire's four fields. Unknown fields
// are ignored on purpose: systemd's vocabulary is wider than the panel's, and a
// reader that failed on a field it does not draw would break on an upgrade of
// the host rather than on a change here.
func parse(stdout []byte) ([]proto.ServiceUnit, error) {
	trimmed := strings.TrimSpace(string(stdout))
	if trimmed == "" {
		// systemd prints nothing when it is not the manager of this system.
		// That is not a list of zero services; it is no answer at all.
		return nil, errors.New("the host answered with no listing")
	}
	var rows []struct {
		Unit        string `json:"unit"`
		Load        string `json:"load"`
		Active      string `json:"active"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
		return nil, errors.New("the host's listing is not JSON")
	}
	units := make([]proto.ServiceUnit, 0, len(rows))
	for _, row := range rows {
		units = append(units, proto.ServiceUnit{
			Unit:        row.Unit,
			Load:        row.Load,
			Active:      row.Active,
			Description: row.Description,
		})
	}
	return units, nil
}
