//go:build nocx_local_ssh

package session

import (
	"context"
	"errors"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/plainssh"
	"github.com/shady2k/nocx/internal/pty"
)

func validatePlainSpawn(p proto.SpawnParams) error {
	if p.PlainSSH == nil {
		return nil
	}
	if p.Env != nil || p.Lifecycle != nil || p.Agents != nil ||
		p.AgentToolEndpoint != "" || p.AgentToolToken != "" {
		return errors.New("system SSH cannot receive shell environment or lifecycle settings")
	}
	_, err := plainssh.LaunchArgs(*p.PlainSSH)
	return err
}

type plainPTY struct{ localPTY }

func (p plainPTY) Resize(cols, rows uint16) error {
	return p.localPTY.Resize(context.Background(), cols, rows, 0, 0)
}

func (p plainPTY) Wait() error {
	<-p.Done()
	err, _ := p.WaitErr()
	return err
}

type plainPTYSpawner struct {
	local *LocalSpawner
	req   SpawnRequest
	pty   localPTY
}

func (s *plainPTYSpawner) Start(_ context.Context, cmd plainssh.Command) (plainssh.Terminal, error) {
	lp, err := s.local.openPTY(s.local.log, pty.Config{
		Command: cmd.Path, Args: cmd.Args, SessionID: s.req.SessionID,
		Cols: cmd.Cols, Rows: cmd.Rows, XPixel: s.req.XPixel, YPixel: s.req.YPixel,
	})
	if err != nil {
		return nil, err
	}
	s.pty = lp
	return plainPTY{lp}, nil
}

type plainSSHProcess struct {
	*localProcess
	link hostconn.Link
}

func (p *plainSSHProcess) Done() <-chan struct{} { return p.link.Done() }

func (p *plainSSHProcess) WaitErr() (error, bool) {
	select {
	case <-p.link.Done():
		return p.link.Err(), true
	default:
		return nil, false
	}
}

func (s *LocalSpawner) spawnPlainSSH(req SpawnRequest) (Process, error) {
	args, err := plainssh.LaunchArgs(*req.PlainSSH)
	if err != nil {
		return nil, err
	}
	spawner := &plainPTYSpawner{local: s, req: req}
	var carrier hostconn.Carrier = plainssh.New(s.log, spawner)
	link, err := carrier.Dial(context.Background(), hostconn.Plan{
		Carrier:  carrier.Name(),
		Material: plainssh.Command{Args: args, Cols: req.Cols, Rows: req.Rows},
	}, nil)
	if err != nil {
		return nil, err
	}
	return &plainSSHProcess{localProcess: &localProcess{localPTY: spawner.pty}, link: link}, nil
}
