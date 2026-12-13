package panel

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/sudoask"
)

type decliningPanelPeer struct{ checked bool }

func (*decliningPanelPeer) SendNotification(proto.Notification) error {
	return errors.New("a declined stream produced output")
}

func (p *decliningPanelPeer) Ask(_ context.Context, service, op string, params, _ any) error {
	req, ok := params.(proto.SudoCheckStartRequest)
	p.checked = service == proto.ServiceSession && op == proto.OpCheckSudoStart && ok && req.Panel != nil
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

func TestPanelSudoPromptRequiresThePublishedProcessGroup(t *testing.T) {
	launch := &sudoStream{}
	pid := os.Getpid()
	group, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatal(err)
	}
	if launch.ownsPrompt(t.Context(), pid) {
		t.Fatal("authorized an askpass before the group was published")
	}
	launch.group.Store(int64(group))
	if !launch.ownsPrompt(t.Context(), pid) || launch.ownsPrompt(t.Context(), -1) {
		t.Fatal("askpass identity did not require membership of the published group")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if launch.ownsPrompt(ctx, pid) {
		t.Fatal("authorized an askpass after revocation")
	}
}
