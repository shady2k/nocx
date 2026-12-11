package panel

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"strings"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
)

const errStreamUnsupported = "unsupported_operation"

// collectScript is the snapshot producer from Davish panel-v1.16.1-panel.2.
// It emits the original section markers and bytes read by Davish's parser.
//
//go:embed collect.sh
var collectScript string

var (
	streamIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	journalUnit     = regexp.MustCompile(`^[A-Za-z0-9_.@:\\-]+$`)
	containerName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

func streamInvocation(params proto.PanelStreamParams) ([]string, error) {
	if !streamIDPattern.MatchString(params.StreamID) || len(params.Target) > 4096 ||
		strings.ContainsAny(params.Target, "\x00\r\n") {
		return nil, refusal(proto.ErrCodeBadParams)
	}
	switch params.Kind {
	case "monitor.sample":
		if params.Source != "" || params.Target != "" {
			return nil, refusal(proto.ErrCodeBadParams)
		}
		if runtime.GOOS != "linux" {
			return nil, refusal(errStreamUnsupported)
		}
		return []string{"/bin/sh", "-c", collectScript}, nil
	case "logs.follow":
		switch params.Source {
		case "journal":
			args := []string{"journalctl", "-f", "-n", "200", "-o", "short-iso", "--no-pager"}
			if params.Target == "" {
				return args, nil
			}
			if journalUnit.MatchString(params.Target) {
				return append(args, "--unit="+params.Target), nil
			}
		case "file":
			if path.IsAbs(params.Target) && path.Clean(params.Target) == params.Target {
				return []string{"tail", "-F", "-n", "200", "--", params.Target}, nil
			}
		case "docker":
			if containerName.MatchString(params.Target) {
				return []string{"docker", "logs", "-f", "--tail", "200", params.Target}, nil
			}
		}
	}
	return nil, refusal(proto.ErrCodeBadParams)
}

func runStream(ctx context.Context, params proto.PanelStreamParams) (proto.PanelStreamEnd, error) {
	argv, err := streamInvocation(params)
	if err != nil {
		return proto.PanelStreamEnd{}, err
	}
	peer, ok := host.ConnectionFrom(ctx).(interface {
		SendNotification(proto.Notification) error
	})
	if !ok {
		return proto.PanelStreamEnd{}, errors.New("panel stream has no helper connection")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := command(ctx, argv)
	w := &streamWriter{ctx: ctx, peer: peer, id: params.StreamID, cancel: cancel}
	cmd.Stdout = w
	cmd.Stderr = io.Discard
	if params.Source == "docker" {
		// Docker keeps the container's stderr separate on its own output.
		cmd.Stderr = w
	}
	err = cmd.Run()
	end := proto.PanelStreamEnd{StreamID: params.StreamID}
	switch {
	case ctx.Err() != nil:
		return end, ctx.Err()
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return end, refusal(proto.ErrCodePanelTool)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		end.Exit = exit.ExitCode()
		return end, nil
	}
	return end, err
}

type streamWriter struct {
	ctx  context.Context
	peer interface {
		SendNotification(proto.Notification) error
	}
	id     string
	cancel context.CancelFunc
}

func (w *streamWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		if err := w.ctx.Err(); err != nil {
			return written, err
		}
		size := min(len(p), proto.MaxPanelStreamChunk)
		if err := w.peer.SendNotification(proto.Notification{
			Service: proto.ServicePanel, Event: proto.EventPanelStreamData,
			Params: proto.PanelStreamData{StreamID: w.id, Data: p[:size]},
		}); err != nil {
			w.cancel()
			return written, err
		}
		written += size
		p = p[size:]
	}
	return written, nil
}
