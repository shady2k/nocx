package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/sudoask"
)

type decliningPanelPeer struct {
	checked    bool
	invocation proto.PanelSudoInvocation
}

func (*decliningPanelPeer) SendNotification(proto.Notification) error {
	return errors.New("a declined stream produced output")
}

func (p *decliningPanelPeer) Ask(_ context.Context, service, op string, params, _ any) error {
	req, ok := params.(proto.SudoCheckStartRequest)
	p.checked = service == proto.ServiceSession && op == proto.OpCheckSudoStart && ok && req.Panel != nil
	if p.checked {
		p.invocation = *req.Panel
	}
	return nil
}

func TestPanelSudoStreamRefusesBeforeSpawning(t *testing.T) {
	peer := &decliningPanelPeer{}
	params := proto.PanelStreamParams{
		StreamID: "0123456789abcdef0123456789abcdef", Kind: "logs.follow", Source: "journal",
		Sudo: &proto.PanelSudoRef{
			OperationID: "93c154d42d024684b6642e3017cec8b4", Attempt: "panel-2dc66b645ab54ca19f3a7dbdf68cb2f6",
		},
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	ctx := host.WithConnection(context.Background(), peer)
	_, err = (Service{Sudo: &sudoask.Broker{}}).Call(ctx, proto.OpPanelStreamOpen, raw)
	if !errors.Is(err, refusal(proto.ErrCodePanelSudoDenied)) || !peer.checked {
		t.Fatalf("stream did not get a start decision before using the broker: checked=%v err=%v", peer.checked, err)
	}
}

func TestPanelSudoStreamReportsMissingBroker(t *testing.T) {
	params := proto.PanelStreamParams{
		StreamID: "0123456789abcdef0123456789abcdef", Kind: "logs.follow", Source: "journal",
		Sudo: &proto.PanelSudoRef{
			OperationID: "93c154d42d024684b6642e3017cec8b4", Attempt: "panel-2dc66b645ab54ca19f3a7dbdf68cb2f6",
		},
	}
	peer := &decliningPanelPeer{}
	ctx := host.WithConnection(t.Context(), peer)
	_, err := (Service{}).runStream(ctx, params)
	if !errors.Is(err, refusal(errStreamUnsupported)) || peer.checked {
		t.Fatalf("unavailable sudo broker: checked=%v err=%v", peer.checked, err)
	}
}

func TestPanelSudoBrokerWaitsForThePublishedProcessGroup(t *testing.T) {
	group, err := syscall.Getpgid(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"same group", "wrong group", "revoke before publication", "failed start"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dir, err := os.MkdirTemp("", "nocx-askpass-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.RemoveAll(dir) }()
			peers := coordinator.SystemPeerCredentials{}
			broker, err := sudoask.New(sudoask.Config{Dir: dir, UID: coordinator.SelfUID(), Exe: exe, Peers: peers})
			if err != nil {
				t.Fatal(err)
			}
			defer broker.Close()
			launch := &sudoCommand{ready: make(chan struct{})}
			entered := make(chan struct{})
			presenter := sudoask.NewRelayPresenter(ctx, func(context.Context, sudoask.Prompt) ([]byte, error) {
				return []byte("group-fixture"), nil
			}, func(p sudoask.Prompt, delivered bool, secret []byte) {
				_ = broker.Resolve(p.RequestID, p.Plan.Responder, delivered, secret)
			})
			ticket, err := broker.Open(sudoask.Plan{
				Attempt: "one", Session: "stream", Responder: "panel", Presenter: presenter,
				AuthorizePrompt: func(pid int, revoked <-chan struct{}) bool {
					close(entered)
					return launch.authorizePrompt(ctx, pid, revoked)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer ticket.Close()
			var answer bytes.Buffer
			done := make(chan error, 1)
			go func() {
				done <- sudoask.RunAskpass(ctx, ticket.AskpassPath, &answer, peers, coordinator.SelfUID(), nil)
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("askpass did not reach broker authorization")
			}

			switch scenario {
			case "same group":
				launch.group.Store(int64(group))
				close(launch.ready)
			case "wrong group":
				launch.group.Store(-1)
				close(launch.ready)
			case "revoke before publication":
				ticket.Close()
			case "failed start":
				launch.cmd = command(ctx, []string{dir + "/missing"})
				if err := launch.run(); err == nil {
					t.Fatal("missing executable started")
				}
			}
			select {
			case err := <-done:
				if scenario == "same group" {
					if err != nil || answer.String() != "group-fixture\n" {
						t.Fatalf("published group did not receive the answer: %v", err)
					}
				} else if err == nil || answer.Len() != 0 {
					t.Fatalf("askpass received an answer in %s", scenario)
				}
			case <-ctx.Done():
				t.Fatal("askpass did not settle")
			}
		})
	}
}

func TestPanelSudoExecRequiresGrantForExactInvocation(t *testing.T) {
	ref := &proto.PanelSudoRef{
		OperationID: "93c154d42d024684b6642e3017cec8b4", Attempt: "panel-2dc66b645ab54ca19f3a7dbdf68cb2f6",
	}
	base := proto.PanelExecParams{
		Privilege: proto.PanelExecRoot, Argv: []string{"crontab", "-u", "root", "-"},
		Stdin: []byte("@daily /usr/bin/true\n"), Sudo: ref,
	}
	want := proto.DigestPanelSudoExec(base.Privilege, proto.PanelSudoArgv(base.Argv), base.Stdin)
	for _, tt := range []struct {
		name           string
		edit           func(*proto.PanelExecParams)
		check, matches bool
	}{
		{name: "valid", check: true, matches: true},
		{name: "without grant", edit: func(p *proto.PanelExecParams) { p.Sudo = nil }},
		{name: "already wrapped argv without privilege", edit: func(p *proto.PanelExecParams) {
			p.Argv = proto.PanelSudoArgv(p.Argv)
			p.Sudo = nil
			p.Privilege = ""
		}},
		{name: "changed input", check: true, edit: func(p *proto.PanelExecParams) { p.Stdin = []byte("@hourly /usr/bin/true\n") }},
		{name: "changed arguments", check: true, edit: func(p *proto.PanelExecParams) { p.Argv = []string{"crontab", "-u", "root", "-l"}; p.Stdin = nil }},
		{name: "shell line mismatches argv grant", check: true, edit: func(p *proto.PanelExecParams) { p.Argv = nil; p.Line = "crontab -u root -" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			params := base
			if tt.edit != nil {
				tt.edit(&params)
			}
			peer := &decliningPanelPeer{}
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			ctx := host.WithConnection(t.Context(), peer)
			_, err = (Service{Sudo: &sudoask.Broker{}}).Call(ctx, proto.OpPanelExec, raw)
			if err == nil || peer.checked != tt.check || (peer.invocation.Digest == want) != tt.matches {
				t.Fatalf("start checked=%v digest=%q err=%v", peer.checked, peer.invocation.Digest, err)
			}
		})
	}
}
