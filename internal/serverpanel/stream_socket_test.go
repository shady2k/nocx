package serverpanel_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/serverpanel"
)

type waitingStreamBridge struct {
	fakeBridge
	stopped chan struct{}
	settle  chan struct{}
}

func (b *waitingStreamBridge) Stream(ctx context.Context, req serverpanel.StreamRequest, emit func([]byte) bool) serverpanel.Failure {
	if req.Kind != "logs.follow" || req.Source != "journal" || req.Target != "test.service" || req.AsRoot {
		return serverpanel.FailureUnsupported
	}
	if !emit([]byte("line\n")) {
		return serverpanel.FailureCancelled
	}
	<-ctx.Done()
	close(b.stopped)
	<-b.settle
	return serverpanel.FailureCancelled
}

func TestStreamCancellationWaitsForTheProducerWithoutBlockingExec(t *testing.T) {
	t.Parallel()
	bridge := &waitingStreamBridge{stopped: make(chan struct{}), settle: make(chan struct{})}
	settle := bridge.settle
	defer func() {
		if settle != nil {
			close(settle)
		}
	}()
	enc, dec := panelSocket(t, bridge, "logs")
	sendFrame(t, enc, map[string]any{
		"op": "stream.open", "id": 1, "kind": "logs.follow",
		"args": map[string]any{"kind": "journal", "target": "test.service", "asRoot": false},
	})
	wantPanelFrame(t, dec, "stream.data", 1)
	sendFrame(t, enc, map[string]any{"op": "stream.cancel", "id": 1})
	waitForPanelSignal(t, bridge.stopped, "the producer did not observe cancellation")
	sendFrame(t, enc, map[string]any{"op": "exec", "id": 2, "args": map[string]any{"line": "uptime"}})
	wantPanelFrame(t, dec, "exec", 2)
	close(settle)
	settle = nil
	if end := wantPanelFrame(t, dec, "stream.end", 1); end["error"] != "cancelled" {
		t.Fatalf("terminal reply = %v", end)
	}
	sendFrame(t, enc, map[string]any{"op": "exec", "id": 3, "args": map[string]any{"argv": []string{"true"}}})
	wantPanelFrame(t, dec, "exec", 3)
}

func sendFrame(t *testing.T, enc *json.Encoder, frame map[string]any) {
	t.Helper()
	wire, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	var instance map[string]any
	if err := json.Unmarshal(wire, &instance); err != nil {
		t.Fatal(err)
	}
	validateBridgeFrame(t, instance)
	if err := enc.Encode(json.RawMessage(wire)); err != nil {
		t.Fatal(err)
	}
}

func wantPanelFrame(t *testing.T, dec *json.Decoder, op string, id float64) map[string]any {
	t.Helper()
	var reply map[string]any
	if err := dec.Decode(&reply); err != nil {
		t.Fatal(err)
	}
	validateBridgeFrame(t, reply)
	if reply["op"] != op || reply["id"] != id {
		t.Fatalf("reply = %v, want %s %g", reply, op, id)
	}
	return reply
}

type settlingExecBridge struct {
	fakeBridge
	started chan struct{}
	stopped chan struct{}
	settle  chan struct{}
}

func (b *settlingExecBridge) Exec(ctx context.Context, req serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	if req.Line != "long operation" {
		return serverpanel.BridgeAnswer{Stdout: []byte("ready")}
	}
	close(b.started)
	<-ctx.Done()
	close(b.stopped)
	<-b.settle
	return serverpanel.BridgeAnswer{Failure: serverpanel.FailureCancelled}
}

func TestExecCancellationWaitsForHostSettlement(t *testing.T) {
	t.Parallel()
	bridge := &settlingExecBridge{
		started: make(chan struct{}), stopped: make(chan struct{}), settle: make(chan struct{}),
	}
	settle := bridge.settle
	defer func() {
		if settle != nil {
			close(settle)
		}
	}()
	enc, dec := panelSocket(t, bridge, "logs")
	sendFrame(t, enc, map[string]any{"op": "exec", "id": 1, "args": map[string]any{"line": "long operation"}})
	waitForPanelSignal(t, bridge.started, "the operation never reached the host")
	sendFrame(t, enc, map[string]any{"op": "exec.cancel", "id": 1})
	waitForPanelSignal(t, bridge.stopped, "the host did not observe cancellation")
	sendFrame(t, enc, map[string]any{"op": "exec", "id": 2, "args": map[string]any{"argv": []string{"uptime"}}})
	wantPanelFrame(t, dec, "exec", 2)
	close(settle)
	settle = nil
	if end := wantPanelFrame(t, dec, "exec", 1); end["error"] != "cancelled" {
		t.Fatalf("cancellation reply = %v", end)
	}
}

func waitForPanelSignal(t *testing.T, observed <-chan struct{}, reason string) {
	t.Helper()
	select {
	case <-observed:
	case <-time.After(4 * time.Second):
		t.Fatal(reason)
	}
}
