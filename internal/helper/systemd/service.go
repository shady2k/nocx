// Package systemd serves the helper's fixed, read-only systemd operation.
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
func (*Service) Ops() []string              { return []string{proto.OpSystemdListUnits} }

func (*Service) ParamsSchema(op string) *host.Schema {
	if op == proto.OpSystemdListUnits {
		return host.SchemaFor(proto.SystemdListUnitsParams{})
	}
	return nil
}

func (s *Service) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	var params proto.SystemdListUnitsParams
	if op != proto.OpSystemdListUnits || json.Unmarshal(raw, &params) != nil {
		return nil, errBadParams
	}
	argv := []string{"systemctl", "list-units", "--type=service", "--all", "--no-pager"}
	switch params.Format {
	case "json":
		argv = append(argv, "--output=json")
	case "plain":
		argv = append(argv, "--plain", "--no-legend")
	default:
		return nil, errBadParams
	}
	res, err := s.runner.Run(ctx, portsprobe.Command{Argv: argv, Env: []string{"LC_ALL=C"}})
	if errors.Is(err, portsprobe.ErrCommandAbsent) {
		return proto.ProbeExecResult{ExitStatus: 127}, nil
	}
	if err != nil {
		return nil, err
	}
	return proto.ProbeExecResult{
		Stdout: res.Stdout, Stderr: res.Stderr, ExitStatus: res.ExitStatus, Truncated: res.Truncated,
	}, nil
}

var errBadParams = errors.New("systemd: expected list-units with format json or plain")

func (*Service) Refusal(err error) (string, json.RawMessage) {
	switch {
	case errors.Is(err, errBadParams):
		return proto.ErrCodeBadParams, nil
	case errors.Is(err, os.ErrPermission):
		return proto.ErrCodeExecProhibited, nil
	default:
		return proto.ErrCodeInternal, nil
	}
}
