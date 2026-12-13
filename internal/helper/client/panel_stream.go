package client

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/shady2k/nocx/internal/helper/proto"
)

var ErrPanelStreamLimit = errors.New("helper: panel stream buffer exceeded")

type panelStream struct {
	data     chan []byte
	cancel   context.CancelFunc
	overflow atomic.Bool
}

// OpenPanelStream delivers one bounded stream on this client generation. The
// notification reader never calls the consumer or waits for queue space.
func (c *Client) OpenPanelStream(ctx context.Context, params proto.PanelStreamParams, emit func([]byte) bool) (proto.PanelStreamEnd, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if params.StreamID == "" && params.Sudo == nil {
		params.StreamID = strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if !proto.ValidPanelStreamID(params.StreamID) {
		return proto.PanelStreamEnd{}, errors.New("helper: invalid panel stream ID")
	}
	stream := &panelStream{data: make(chan []byte, 16), cancel: cancel}
	c.mu.Lock()
	if c.panelStreams == nil {
		c.panelStreams = make(map[string]*panelStream)
	}
	if c.panelStreams[params.StreamID] != nil {
		c.mu.Unlock()
		return proto.PanelStreamEnd{}, errors.New("helper: panel stream ID already in use")
	}
	c.panelStreams[params.StreamID] = stream
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.panelStreams, params.StreamID)
		c.mu.Unlock()
	}()

	var end proto.PanelStreamEnd
	settled := make(chan error, 1)
	go func() {
		settled <- c.CallCancellableRead(streamCtx, proto.ServicePanel, proto.OpPanelStreamOpen, params, &end)
	}()
	for {
		select {
		case data := <-stream.data:
			if streamCtx.Err() == nil && !emit(data) {
				cancel()
			}
		case err := <-settled:
			if errors.Is(err, ErrCancelUnconfirmed) || errors.Is(err, ErrLost) {
				return end, err
			}
			if stream.overflow.Load() {
				return end, ErrPanelStreamLimit
			}
			if err != nil {
				return end, err
			}
			if end.StreamID != params.StreamID {
				return end, errors.New("helper: panel stream terminal id mismatch")
			}
			// The response trails the final notification on the wire. Drain
			// the queued bytes before the caller publishes its terminal frame.
			for len(stream.data) > 0 && streamCtx.Err() == nil {
				if !emit(<-stream.data) {
					cancel()
				}
			}
			return end, streamCtx.Err()
		case <-streamCtx.Done():
			err := <-settled
			if errors.Is(err, ErrCancelUnconfirmed) || errors.Is(err, ErrLost) {
				return end, err
			}
			if stream.overflow.Load() {
				return end, ErrPanelStreamLimit
			}
			if err == nil {
				err = streamCtx.Err()
			}
			return end, err
		}
	}
}

func (c *Client) panelStreamData(raw json.RawMessage) {
	var data proto.PanelStreamData
	if json.Unmarshal(raw, &data) != nil {
		return
	}
	c.mu.Lock()
	stream := c.panelStreams[data.StreamID]
	c.mu.Unlock()
	if stream == nil || stream.overflow.Load() || len(data.Data) == 0 {
		return
	}
	if len(data.Data) <= proto.MaxPanelStreamChunk {
		select {
		case stream.data <- data.Data:
			return
		default:
		}
	}
	stream.overflow.Store(true)
	stream.cancel()
}
