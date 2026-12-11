package client

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestPanelStreamOverflowLeavesOtherStreamsLive(t *testing.T) {
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	secondCtx, cancelSecond := context.WithCancel(t.Context())
	defer cancelSecond()

	first := &panelStream{data: make(chan []byte, 1), cancel: cancelFirst}
	second := &panelStream{data: make(chan []byte, 1), cancel: cancelSecond}
	c := &Client{panelStreams: map[string]*panelStream{"first": first, "second": second}}
	for _, id := range []string{"first", "first", "second"} {
		raw, err := json.Marshal(proto.PanelStreamData{StreamID: id, Data: []byte("chunk")})
		if err != nil {
			t.Fatal(err)
		}
		c.panelStreamData(raw)
	}

	if !first.overflow.Load() || firstCtx.Err() == nil {
		t.Fatal("a full stream must stop its own producer")
	}
	if secondCtx.Err() != nil || len(second.data) != 1 || string(<-second.data) != "chunk" {
		t.Fatal("the other stream lost delivery")
	}
}
