// Package systemd serves the helper's fixed, read-only systemd operations.
package systemd

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/portsprobe"
)

type Service struct {
	runner portsprobe.Runner
}

func New(runner portsprobe.Runner) *Service { return &Service{runner: runner} }
func (*Service) Name() string               { return proto.ServiceSystemd }
func (*Service) Ops() []string {
	return []string{proto.OpSystemdListUnits, proto.OpSystemdStatus, proto.OpSystemdJournal, proto.OpSystemdUptime}
}

func (*Service) ParamsSchema(op string) *host.Schema {
	switch op {
	case proto.OpSystemdListUnits:
		return host.SchemaFor(proto.SystemdListUnitsParams{})
	case proto.OpSystemdStatus, proto.OpSystemdJournal:
		return host.SchemaFor(proto.SystemdUnitParams{})
	case proto.OpSystemdUptime:
		return host.SchemaFor(struct{}{})
	default:
		return nil
	}
}

func readCommand(op string, raw json.RawMessage) []string {
	switch op {
	case proto.OpSystemdListUnits:
		var p proto.SystemdListUnitsParams
		if json.Unmarshal(raw, &p) != nil {
			return nil
		}
		argv := []string{"systemctl", "list-units", "--type=service", "--all", "--no-pager"}
		switch p.Format {
		case "json":
			return append(argv, "--output=json")
		case "plain":
			return append(argv, "--plain", "--no-legend")
		}
	case proto.OpSystemdStatus, proto.OpSystemdJournal:
		var p proto.SystemdUnitParams
		if json.Unmarshal(raw, &p) != nil || !proto.ValidSystemdUnit(p.Unit) {
			return nil
		}
		if op == proto.OpSystemdJournal {
			return []string{"journalctl", "-n", "200", "--no-pager", "-o", "short-iso", "--unit=" + p.Unit}
		}
		const properties = "Description,LoadState,ActiveState,SubState,UnitFileState,ActiveEnterTimestampMonotonic,MainPID,MemoryCurrent,NRestarts,Result,FragmentPath,TriggeredBy"
		return []string{"systemctl", "show", "--no-pager", "-p", properties, "--", p.Unit}
	case proto.OpSystemdUptime:
		return []string{"cat", "/proc/uptime"}
	}
	return nil
}

func (s *Service) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	argv := readCommand(op, raw)
	if argv == nil {
		return nil, errBadParams
	}
	command := portsprobe.Command{Argv: argv, Env: []string{"LC_ALL=C"}}
	if op == proto.OpSystemdJournal {
		command.OutputLimit = proto.SystemdJournalOutputCap
	}
	res, err := s.runner.Run(ctx, command)
	if err != nil {
		return nil, err
	}
	return proto.ProbeExecResult{
		Stdout: res.Stdout, Stderr: res.Stderr, ExitStatus: res.ExitStatus, Truncated: res.Truncated,
	}, nil
}

var errBadParams = errors.New("systemd: invalid systemd read request")

func (*Service) Refusal(err error) (string, json.RawMessage) {
	switch {
	case errors.Is(err, errBadParams):
		return proto.ErrCodeBadParams, nil
	case errors.Is(err, portsprobe.ErrCommandAbsent):
		return proto.ErrCodeSystemdUtilityUnavailable, nil
	case errors.Is(err, os.ErrPermission):
		return proto.ErrCodeExecProhibited, nil
	default:
		return proto.ErrCodeInternal, nil
	}
}
