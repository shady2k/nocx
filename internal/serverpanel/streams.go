package serverpanel

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	bridgeOpStream = "stream.open"
	streamChunkMax = 32 << 10
)

// StreamRequest selects a bounded follow or sampling operation on the frame's
// host. AsRoot is a request for approval and carries no authority.
type StreamRequest struct {
	RequestID uint32
	Kind      string
	Source    string
	Target    string
	AsRoot    bool
}

// StreamBridge owns the work and calls emit synchronously while it is live.
// It returns after stopping the upstream producer and completing cleanup.
type StreamBridge interface {
	Stream(ctx context.Context, request StreamRequest, emit func([]byte) bool) Failure
}

type streamOpen struct {
	Op   string          `json:"op"`
	ID   uint32          `json:"id"`
	Kind string          `json:"kind"`
	Args json.RawMessage `json:"args"`
}

type streamData struct {
	Op   string `json:"op"`
	ID   uint32 `json:"id"`
	Data []byte `json:"data"`
}

type streamEnd struct {
	Op    string  `json:"op"`
	ID    uint32  `json:"id"`
	Error Failure `json:"error,omitempty"`
}

func streamRequest(frame streamOpen) (StreamRequest, bool) {
	request := StreamRequest{RequestID: frame.ID, Kind: frame.Kind}
	switch frame.Kind {
	case "monitor.sample":
		return request, decodeFrame(frame.Args, &struct{}{})
	case "logs.follow":
		var args struct {
			Kind   string `json:"kind"`
			Target string `json:"target"`
			AsRoot bool   `json:"asRoot"`
		}
		if !decodeFrame(frame.Args, &args, "kind", "target", "asRoot") ||
			utf8.RuneCountInString(args.Target) > 4096 || strings.ContainsAny(args.Target, "\x00\r\n") {
			return request, false
		}
		switch args.Kind {
		case "journal", "file", "docker":
			request.Source, request.Target, request.AsRoot = args.Kind, args.Target, args.AsRoot
			return request, true
		}
	}
	return request, false
}

func runStream(ctx context.Context, bridge Bridge, frame streamOpen, send func(any) bool) streamEnd {
	end := streamEnd{Op: "stream.end", ID: frame.ID, Error: FailureUnsupported}
	request, valid := streamRequest(frame)
	source, available := bridge.(StreamBridge)
	if !valid || !available || (request.Kind == "monitor.sample" && bridge.HostKind() == "local") {
		return end
	}
	if ctx.Err() != nil {
		end.Error = FailureCancelled
		return end
	}
	end.Error = source.Stream(ctx, request, func(data []byte) bool {
		for len(data) > 0 {
			size := min(len(data), streamChunkMax)
			if ctx.Err() != nil || !send(streamData{Op: "stream.data", ID: frame.ID, Data: data[:size]}) {
				return false
			}
			data = data[size:]
		}
		return ctx.Err() == nil
	})
	end.Error = operationFailure(end.Error)
	return end
}
