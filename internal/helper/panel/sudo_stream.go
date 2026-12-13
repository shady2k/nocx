package panel

import (
	"context"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/sudoask"
)

type sudoStream struct {
	cmd    *exec.Cmd
	ticket *sudoask.Ticket
	group  atomic.Int64
	ready  chan struct{}
}

type sudoStreamPeer interface {
	Ask(context.Context, string, string, any, any) error
}

func (s Service) prepareSudoStream(ctx context.Context, params proto.PanelStreamParams, argv []string) (*sudoStream, error) {
	peer, ok := host.ConnectionFrom(ctx).(sudoStreamPeer)
	ref := *params.Sudo
	if s.Sudo == nil {
		return nil, refusal(errStreamUnsupported)
	}
	if !ok || !proto.ValidPanelStreamID(ref.OperationID) || !proto.ValidPanelSudoAttempt(ref.Attempt) {
		return nil, refusal(proto.ErrCodePanelSudoDenied)
	}
	rootArgv := proto.PanelSudoArgv(argv)
	invocation := proto.PanelSudoInvocation{PanelSudoRef: ref, Digest: proto.DigestPanelSudo(params, rootArgv)}
	startCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	var start proto.SudoStartResult
	if err := peer.Ask(startCtx, proto.ServiceSession, proto.OpCheckSudoStart,
		proto.SudoCheckStartRequest{Panel: &invocation}, &start); err != nil || !start.Started || startCtx.Err() != nil {
		return nil, refusal(proto.ErrCodePanelSudoDenied)
	}
	launch := &sudoStream{cmd: command(ctx, rootArgv), ready: make(chan struct{})}
	presenter := sudoask.NewRelayPresenter(ctx, func(promptCtx context.Context, prompt sudoask.Prompt) ([]byte, error) {
		var answer proto.SudoPasswordAnswer
		err := peer.Ask(promptCtx, proto.ServiceSession, proto.OpAskSudoPassword,
			proto.SudoPasswordRequest{Panel: &invocation, RequestID: prompt.RequestID, Number: prompt.Number}, &answer)
		return answer.Password, err
	}, func(prompt sudoask.Prompt, valid bool, password []byte) {
		valid = valid && launch.ownsPrompt(ctx, prompt.PeerPID)
		_ = s.Sudo.Resolve(prompt.RequestID, prompt.Plan.Responder, valid, password)
	})
	ticket, err := s.Sudo.Open(sudoask.Plan{
		Attempt: ref.Attempt, Session: params.StreamID, Responder: ref.OperationID,
		LaunchDeadline: time.Now().Add(30 * time.Second), Presenter: presenter,
		AuthorizePrompt: func(pid int, revoked <-chan struct{}) bool {
			return launch.authorizePrompt(ctx, pid, revoked)
		},
	})
	if err != nil {
		return nil, refusal(proto.ErrCodePanelSudoDenied)
	}
	launch.ticket = ticket
	launch.cmd.Env = append(launch.cmd.Environ(), "SUDO_ASKPASS="+ticket.AskpassPath)
	// The caller cannot signal a root child directly. Let sudo relay SIGTERM
	// to its command, keeping its monitor alive until it reaps that command.
	launch.cmd.Cancel = func() error {
		launch.close()
		return launch.cmd.Process.Signal(syscall.SIGTERM)
	}
	return launch, nil
}

// An askpass child can connect as soon as sudo starts, before Start returns
// the process group to this goroutine. A failed Start publishes group zero.
func (s *sudoStream) authorizePrompt(ctx context.Context, pid int, revoked <-chan struct{}) bool {
	startup, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	select {
	case <-startup.Done():
		return false
	case <-revoked:
		return false
	case <-s.ready:
	}
	select {
	case <-revoked:
		return false
	default:
		return s.ownsPrompt(startup, pid)
	}
}

func (s *sudoStream) ownsPrompt(ctx context.Context, pid int) bool {
	return ctx.Err() == nil && proc.InGroup(pid, int(s.group.Load()))
}

func (s *sudoStream) run() error {
	err := s.cmd.Start()
	if err == nil {
		s.group.Store(int64(s.cmd.Process.Pid))
	}
	close(s.ready)
	if err != nil {
		return err
	}
	return s.cmd.Wait()
}

func (s *sudoStream) close() {
	s.group.Store(0)
	s.ticket.Close()
}
