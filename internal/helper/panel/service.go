package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/sudoask"
)

const outputLimit = 1 << 20

type Service struct{ Sudo *sudoask.Broker }

func (Service) Name() string  { return proto.ServicePanel }
func (Service) Ops() []string { return []string{proto.OpPanelExec, proto.OpPanelStreamOpen} }

func (Service) ParamsSchema(op string) *host.Schema {
	switch op {
	case proto.OpPanelExec:
		return host.SchemaFor(proto.PanelExecParams{})
	case proto.OpPanelStreamOpen:
		return host.SchemaFor(proto.PanelStreamParams{})
	}
	return nil
}

type refusal string

func (r refusal) Error() string { return string(r) }

func (Service) Refusal(err error) (string, json.RawMessage) {
	var r refusal
	if errors.As(err, &r) {
		return string(r), nil
	}
	return "", nil
}

func (s Service) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(raw) {
		return nil, refusal(proto.ErrCodeBadParams)
	}
	switch op {
	case proto.OpPanelExec:
		var params proto.PanelExecParams
		if decoder.Decode(&params) != nil || len(params.Stdin) > proto.MaxPanelStdin {
			return nil, refusal(proto.ErrCodeBadParams)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, refusal(proto.ErrCodeBadParams)
		}
		args, hasArgv := fields["argv"]
		_, hasLine := fields["line"]
		if hasArgv == hasLine || hasArgv && !validArgvJSON(args) {
			return nil, refusal(proto.ErrCodeBadParams)
		}
		argv, valid := invocation(params)
		if !valid {
			return nil, refusal(proto.ErrCodeBadParams)
		}
		_, hasPrivilege := fields["privilege"]
		if _, hasSudo := fields["sudo"]; hasSudo != hasPrivilege ||
			hasArgv && proto.IsPanelSudoArgv(argv) ||
			hasSudo && (params.Sudo == nil || !hasArgv || !proto.ValidPanelSudoExec(params.Privilege, argv, params.Stdin)) {
			return nil, refusal(proto.ErrCodePanelSudoDenied)
		}
		return s.run(ctx, argv, params)
	case proto.OpPanelStreamOpen:
		var params proto.PanelStreamParams
		if decoder.Decode(&params) != nil {
			return nil, refusal(proto.ErrCodeBadParams)
		}
		return s.runStream(ctx, params)
	}
	return nil, refusal(proto.ErrCodeUnknownOp)
}

func validArgvJSON(raw json.RawMessage) bool {
	var args []*string
	if json.Unmarshal(raw, &args) != nil || len(args) == 0 {
		return false
	}
	for _, arg := range args {
		if arg == nil {
			return false
		}
	}
	return true
}

func invocation(params proto.PanelExecParams) ([]string, bool) {
	if params.Argv == nil {
		if params.Line == "" || len(params.Line) > proto.MaxPanelCommand || strings.ContainsRune(params.Line, 0) {
			return nil, false
		}
		return []string{"/bin/sh", "-c", params.Line}, true
	}
	if params.Line != "" || len(params.Argv) == 0 || params.Argv[0] == "" {
		return nil, false
	}
	size := 0
	for _, arg := range params.Argv {
		size += len(arg) + 1
		if size > proto.MaxPanelCommand || strings.ContainsRune(arg, 0) {
			return nil, false
		}
	}
	return params.Argv, true
}

func (s Service) run(ctx context.Context, argv []string, params proto.PanelExecParams) (proto.PanelExecResult, error) {
	// The request owns the command lifetime. The helper can also stop it
	// when either output exceeds its bound.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var cmd *exec.Cmd
	var run func() error
	if params.Sudo != nil {
		rootArgv := proto.PanelSudoArgv(argv)
		digest := proto.DigestPanelSudoExec(params.Privilege, rootArgv, params.Stdin)
		sudo, err := s.prepareSudoCommand(ctx, *params.Sudo, params.Sudo.OperationID, digest, rootArgv)
		if err != nil {
			return proto.PanelExecResult{}, err
		}
		defer sudo.close()
		cmd, run = sudo.cmd, sudo.run
	} else {
		cmd = command(ctx, argv)
		run = cmd.Run
	}
	cmd.Stdin = bytes.NewReader(params.Stdin)
	stdout, stderr := boundedOutput{stop: cancel}, boundedOutput{stop: cancel}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	err := run()
	if stdout.overflow || stderr.overflow {
		return proto.PanelExecResult{}, refusal(proto.ErrCodePanelOutput)
	}
	if ctx.Err() != nil {
		return proto.PanelExecResult{}, ctx.Err()
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return proto.PanelExecResult{}, refusal(proto.ErrCodePanelTool)
	}
	result := proto.PanelExecResult{
		Stdout: append([]byte{}, stdout.buffer.Bytes()...),
		Stderr: append([]byte{}, stderr.buffer.Bytes()...),
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		result.Exit = exit.ExitCode()
		return result, nil
	}
	return result, err
}

func command(ctx context.Context, argv []string) *exec.Cmd {
	// #nosec G204 -- ADR-9k5c1863: the private coordinator connection carries the authorized invocation.
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	proc.InOwnGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroupImmediately(cmd) }
	return cmd
}

type boundedOutput struct {
	buffer   bytes.Buffer
	stop     context.CancelFunc
	overflow bool
}

func (w *boundedOutput) Write(p []byte) (int, error) {
	size := min(len(p), outputLimit-w.buffer.Len())
	_, _ = w.buffer.Write(p[:size])
	if size < len(p) && !w.overflow {
		w.overflow = true
		w.stop()
	}
	return len(p), nil
}
