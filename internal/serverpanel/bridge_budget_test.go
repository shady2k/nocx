package serverpanel

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

type legacySystemdBridge struct{ jsonDelay time.Duration }

func (b legacySystemdBridge) ListUnits(ctx context.Context, format ListFormat) BridgeAnswer {
	if format == FormatPlain {
		<-ctx.Done()
		return BridgeAnswer{}
	}
	time.Sleep(b.jsonDelay)
	return BridgeAnswer{Stdout: "example.service loaded active running Example"}
}

func TestLegacySystemdFallbackLeavesTimeToDeliverTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		bridge := legacySystemdBridge{jsonDelay: 15*time.Second - time.Nanosecond}
		first := runBridgeCommand(t.Context(), bridge, FormatJSON)
		if first.Failure != "" || first.Stdout == "" {
			t.Fatalf("JSON attempt should return the old systemd table, got %+v", first)
		}
		fallback := runBridgeCommand(t.Context(), bridge, FormatPlain)
		if fallback.Failure != FailureDeadline {
			t.Fatalf("plain attempt should report the deadline, got %+v", fallback)
		}
		if elapsed := time.Since(start); elapsed > 25*time.Second {
			t.Fatalf("fallback took %s, want at least five seconds left before davish closes the bridge", elapsed)
		}
	})
}
