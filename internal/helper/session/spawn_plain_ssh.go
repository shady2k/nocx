//go:build nocx_local_ssh

package session

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/plainssh"
	"github.com/shady2k/nocx/internal/pty"
)

func validatePlainSpawn(p proto.SpawnParams) error {
	if p.PlainSSH == nil {
		return nil
	}
	if len(p.Env) != 0 || p.Lifecycle != nil || len(p.Agents) != 0 ||
		p.AgentToolEndpoint != "" || p.AgentToolToken != "" {
		return errors.New("system SSH cannot receive shell environment or lifecycle settings")
	}
	_, err := plainSSHArgs(*p.PlainSSH)
	return err
}

func plainSSHArgs(launch proto.PlainSSHLaunch) ([]string, error) {
	if !sshWord(launch.Alias, ".:-_") || (launch.User != "" && !sshWord(launch.User, ".-_")) ||
		launch.Port < 0 || launch.Port > 65535 || strings.ContainsAny(launch.IdentityFile, "\x00\r\n") {
		return nil, errors.New("invalid system SSH destination or identity file")
	}
	// The process owns its connection and exits with it. A pre-existing
	// ControlMaster could otherwise skip the host-key and authentication checks.
	args := []string{"-o", "ControlMaster=no", "-o", "ControlPath=none"}
	if launch.User != "" {
		args = append(args, "-l", launch.User)
	}
	if launch.Port != 0 {
		args = append(args, "-p", strconv.Itoa(launch.Port))
	}
	if launch.IdentityFile != "" {
		args = append(args, "-i", launch.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	if len(launch.Jumps) != 0 {
		hops := make([]string, 0, len(launch.Jumps))
		for _, hop := range launch.Jumps {
			if !sshWord(hop.Host, ".:-_") || (hop.User != "" && !sshWord(hop.User, ".-_")) ||
				hop.Port < 0 || hop.Port > 65535 {
				return nil, errors.New("invalid system SSH jump destination")
			}
			host := hop.Host
			if hop.Port > 0 {
				host = net.JoinHostPort(host, strconv.Itoa(hop.Port))
			} else if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
			if hop.User != "" {
				host = hop.User + "@" + host
			}
			hops = append(hops, host)
		}
		args = append(args, "-J", strings.Join(hops, ","))
	}
	return append(args, "--", launch.Alias), nil
}

// OpenSSH renders ProxyJump in a subprocess command. Keep shell syntax and
// percent expansions out of the typed destination components.
func sshWord(s, punctuation string) bool {
	if s == "" || s[0] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune(punctuation, r)) {
			return false
		}
	}
	return true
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
	args, err := plainSSHArgs(*req.PlainSSH)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	config := filepath.Join(home, ".ssh", "config")
	if _, err := os.Stat(config); errors.Is(err, os.ErrNotExist) {
		config = os.DevNull
	}
	args = append([]string{"-F", config}, args...)
	spawner := &plainPTYSpawner{local: s, req: req}
	carrier := plainssh.New(s.log, spawner)
	link, err := carrier.Dial(context.Background(), hostconn.Plan{
		Material: plainssh.Command{Args: args, Cols: req.Cols, Rows: req.Rows},
	}, nil)
	if err != nil {
		return nil, err
	}
	return &plainSSHProcess{localProcess: &localProcess{localPTY: spawner.pty}, link: link}, nil
}
