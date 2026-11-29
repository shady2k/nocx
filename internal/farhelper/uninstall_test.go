package farhelper_test

import (
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/helper/client"
)

func TestUninstallWaitsForActualDialAndFreezesNewEntries(t *testing.T) {
	h := newHarness(t)
	h.granted(machine)
	gate := newGate()
	defer gate.release()
	h.dial.gate, h.dial.ignoreCancel = gate, true
	h.conns.Put(connected("initial", 1))
	select {
	case <-h.dial.entered:
	case <-time.After(time.Second):
		t.Fatal("dial did not start")
	}
	type answer struct {
		peers []*client.Client
		err   error
	}
	done := make(chan answer, 1)
	go func() { peers, err := h.reg.FreezeFor(t.Context(), machine); done <- answer{peers, err} }()
	t.Cleanup(func() { h.reg.FinishFor(machine, false) })
	h.want("initial", farhelper.StateUnavailable, farhelper.ReasonHelperLost, farhelper.ActionNone)
	h.conns.Put(connected("arriving", 1))
	h.want("arriving", farhelper.StateUnavailable, farhelper.ReasonHelperLost, farhelper.ActionNone)
	if h.probe.count() != 1 || h.dial.count() != 1 {
		t.Fatal("an arriving entry started remote work")
	}
	select {
	case <-done:
		t.Fatal("freeze acknowledged a dial that has not returned")
	default:
	}
	gate.release()
	select {
	case got := <-done:
		if got.err != nil || len(got.peers) != 1 {
			t.Fatalf("freeze = %+v, want the late dial client", got)
		}
	case <-time.After(time.Second):
		t.Fatal("freeze did not acknowledge completed dial")
	}
	peer := h.dial.lastPeer(t)
	if peer.wasClosed() {
		t.Fatal("freeze closed the lane before the caller could inventory it")
	}
	if err := h.reg.ConfirmClosedFor(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	select {
	case <-peer.lane.waitDone:
	default:
		t.Fatal("lane not closed before confirmation returned")
	}
}
