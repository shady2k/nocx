package serverpanel

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
)

type legacySystemdBridge struct{ jsonDelay time.Duration }

func (legacySystemdBridge) HostKind() string { return "ssh" }

func (legacySystemdBridge) Done() <-chan struct{} { return nil }

func (b legacySystemdBridge) Exec(ctx context.Context, req ExecRequest) BridgeAnswer {
	if req.Params == (proto.SystemdListUnitsParams{Format: "plain"}) {
		<-ctx.Done()
		return BridgeAnswer{}
	}
	time.Sleep(b.jsonDelay)
	return BridgeAnswer{Stdout: []byte("example.service loaded active running Example")}
}

func TestLegacySystemdFallbackLeavesTimeToDeliverTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		bridge := legacySystemdBridge{jsonDelay: 15*time.Second - time.Nanosecond}
		first := runBridgeCommand(t.Context(), bridge, ModuleServices, execFrame{Action: "systemd.list-units", Args: []byte(`{"format":"json"}`)})
		if first.Failure != "" || len(first.Stdout) == 0 {
			t.Fatalf("JSON attempt should return the old systemd table, got %+v", first)
		}
		fallback := runBridgeCommand(t.Context(), bridge, ModuleServices, execFrame{Action: "systemd.list-units", Args: []byte(`{"format":"plain"}`)})
		if fallback.Failure != FailureCancelled {
			t.Fatalf("plain attempt should report the deadline, got %+v", fallback)
		}
		if elapsed := time.Since(start); elapsed > 25*time.Second {
			t.Fatalf("fallback took %s, want at least five seconds left before davish closes the bridge", elapsed)
		}
	})
}
