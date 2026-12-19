package transport

import (
	"testing"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
)

// TestMonitorExitTeardownPreservesReadoptedIncarnation pins the same-session.ID
// re-adoption race caught by Q5 (`nocx-oalo1.7.4`): when a helper-backed SSH
// session reconnects and adopts a newer incarnation under the SAME session.ID
// while the retiring predecessor's monitorExit is still cleaning up, the
// predecessor must not delete the successor's lifecycle lane, integration
// status, or connState entry.
func TestMonitorExitTeardownPreservesReadoptedIncarnation(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := session.New(logger, nil)
	ws := NewWSServer(logger, reg)

	sid := session.ID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	lane := lifecycle.LaneID("lane-readopt-race")
	cfg := session.Config{Kind: session.KindRemote, Host: "remote.example"}

	oldSess, err := reg.Adopt(ctx, cfg, sid, newExitEndableChannel())
	if err != nil {
		t.Fatalf("adopt old incarnation: %v", err)
	}
	if err = reg.EndSession(sid); err != nil {
		t.Fatalf("retire old incarnation: %v", err)
	}
	newSess, err := reg.Adopt(ctx, cfg, sid, newExitEndableChannel())
	if err != nil {
		t.Fatalf("adopt new incarnation: %v", err)
	}
	if oldSess.Identity() == newSess.Identity() {
		t.Fatalf("expected distinct identities across re-adopted incarnations, got %+v", newSess.Identity())
	}

	// Register the successor's lane, integration status, and connState entry.
	ws.RegisterLifecycleLane(lane, sid)
	ws.RegisterIntegration(sid, "bash", IntegrationIntegrated, "", "")
	state := newConnState()
	state.add(newSess)

	// Predecessor's guarded teardown must leave all successor entries intact.
	state.retireIfSame(oldSess, true)
	ws.unregisterLifecycleLanesFor(oldSess)
	ws.unregisterIntegrationFor(oldSess)

	if cur, ok := state.get(sid); !ok || cur != newSess {
		t.Fatalf("connState evicted re-adopted successor: ok=%v cur==new:%v", ok, cur == newSess)
	}
	if found, _ := state.closeReceipt(sid); found {
		t.Fatal("connState remembered an exit for a live successor")
	}
	ws.lifecycleMu.Lock()
	gotSid, laneOK := ws.lifecycleLanes[lane]
	ws.lifecycleMu.Unlock()
	if !laneOK || gotSid != sid {
		t.Fatalf("lifecycle lane deleted by superseded predecessor: ok=%v sid=%s", laneOK, gotSid)
	}
	ws.integrationMu.Lock()
	_, intOK := ws.integrations[sid]
	ws.integrationMu.Unlock()
	if !intOK {
		t.Fatalf("integration status deleted by superseded predecessor")
	}

	// Paired normal case: when the live incarnation itself exits with no newer
	// successor in the registry, teardown MUST remove all three entries.
	if err = reg.EndSession(sid); err != nil {
		t.Fatalf("end successor: %v", err)
	}
	state.retireIfSame(newSess, true)
	ws.unregisterLifecycleLanesFor(newSess)
	ws.unregisterIntegrationFor(newSess)

	if found, err := state.closeReceipt(sid); state.has(sid) || !found || err != nil {
		t.Fatalf("connState did not replace the exited session with a successful close receipt: found=%v, err=%v", found, err)
	}
	ws.lifecycleMu.Lock()
	_, laneOK = ws.lifecycleLanes[lane]
	ws.lifecycleMu.Unlock()
	if laneOK {
		t.Fatalf("lifecycle lane retained after final session exit")
	}
	ws.integrationMu.Lock()
	_, intOK = ws.integrations[sid]
	ws.integrationMu.Unlock()
	if intOK {
		t.Fatalf("integration status retained after final session exit")
	}
}
