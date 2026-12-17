package transport

// pane.reconnect's refusals and its registration (design §5.3, §5.6;
// nocx-oalo1.5.4).
//
// The success path is one open run again and is covered where the open is; what
// this file pins is the GATE: a press is answered only for a pane this
// connection opened, at the epoch that offered the button, while the offer
// stands. Each refusal is a different sentence because each is a different thing
// for a surface to do — a stale frame is dropped, a withdrawn offer is not
// pressed, and an unknown pane belongs to another window.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/session"
)

// bindTestPane gives the server a pane record for the one connection it has.
func bindTestPane(t *testing.T, ws *WSServer, conn *wsConn, paneID string) {
	t.Helper()
	ws.bindPane(paneID, conn, newConnState(), openParams{PaneID: paneID, Cols: 80, Rows: 24})
}

// publishTestConnection sends one pane.connection the driver would have sent.
func publishTestConnection(ws *WSServer, paneID string, epoch uint64, state string, offer *PaneConnectionReconnect) {
	ws.PublishPaneConnection(PaneConnection{
		Generation:      1,
		PaneID:          paneID,
		ConnectionID:    "conn-1",
		ConnectionEpoch: epoch,
		InstanceID:      "instance-1",
		Helper:          PaneConnectionHelper{State: "serving", Action: "none"},
		Transport:       PaneConnectionTransport{State: state, StateMs: 1000},
		Attempt:         PaneConnectionAttempt{Shown: "none", Candidate: "none"},
		Reconnect:       offer,
		ObservedAt:      "2026-11-14T07:00:00Z",
	})
}

// TestPaneReconnectRefusesAPaneThisConnectionNeverOpened: a pane is addressed by
// the window that opened it.
func TestPaneReconnectRefusesAPaneThisConnectionNeverOpened(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	conn := connectWS(t, ws)

	resp := vaultCall(t, conn, "pane.reconnect", map[string]any{
		"paneId": "pane-1", "connectionEpoch": 1,
	}, 1)
	if resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("answer = %+v, want -32602", resp)
	}
	if resp.Error.Message != "Invalid params: unknown paneId" {
		t.Fatalf("message = %q", resp.Error.Message)
	}
}

// TestPaneReconnectRefusesWhenNoOfferStands: a healthy connection has no
// button, so a press is about a state the backend never offered.
func TestPaneReconnectRefusesWhenNoOfferStands(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	conn := connectWS(t, ws)
	wc := soleWSConn(t, ws)
	bindTestPane(t, ws, wc, "pane-1")
	publishTestConnection(ws, "pane-1", 1, "connected", nil)

	resp := vaultCall(t, conn, "pane.reconnect", map[string]any{
		"paneId": "pane-1", "connectionEpoch": 1,
	}, 1)
	if resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("answer = %+v, want -32602", resp)
	}
	if resp.Error.Message != "Invalid params: no reconnect is offered for this pane" {
		t.Fatalf("message = %q", resp.Error.Message)
	}
}

// TestPaneReconnectRefusesAStaleEpoch: a second press racing a state change is
// about an observation the person is no longer looking at.
func TestPaneReconnectRefusesAStaleEpoch(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	conn := connectWS(t, ws)
	wc := soleWSConn(t, ws)
	bindTestPane(t, ws, wc, "pane-1")
	publishTestConnection(ws, "pane-1", 1, "stalled", nil)
	publishTestConnection(ws, "pane-1", 2, "stalled", &PaneConnectionReconnect{EndsShells: 1})

	resp := vaultCall(t, conn, "pane.reconnect", map[string]any{
		"paneId": "pane-1", "connectionEpoch": 1,
	}, 1)
	if resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("answer = %+v, want -32602", resp)
	}
	if resp.Error.Message != "Invalid params: stale connectionEpoch" {
		t.Fatalf("message = %q", resp.Error.Message)
	}
}

// TestPaneReconnectPreservesTheOpenPathsActionableRefusal proves that a
// registration refusal does not erase the offer or become a generic error.
func TestPaneReconnectPreservesTheOpenPathsActionableRefusal(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	conn := connectWS(t, ws)
	wc := soleWSConn(t, ws)
	bindTestPane(t, ws, wc, "pane-1")
	publishTestConnection(ws, "pane-1", 1, "stalled", &PaneConnectionReconnect{EndsShells: 2})
	for i := 1; i <= 2; i++ {
		resp := vaultCall(t, conn, "pane.reconnect", map[string]any{"paneId": "pane-1", "connectionEpoch": 1}, i)
		if resp.Error == nil {
			t.Fatal("unwired SSH reconnect unexpectedly succeeded")
		}
		if resp.Error.Message == "Internal error: the reconnect did not open a shell" {
			t.Fatalf("actionable refusal flattened: %+v", resp.Error)
		}
		if !ws.paneRecordOf("pane-1").offer {
			t.Fatal("refusal withdrew standing offer")
		}
	}
}

// TestPaneReconnectRefusesASecondPressWhileOneRuns: two presses in one
// reconnect's window would open two shells, so the second is refused rather
// than queued.
func TestPaneReconnectRefusesASecondPressWhileOneRuns(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	conn := connectWS(t, ws)
	wc := soleWSConn(t, ws)
	bindTestPane(t, ws, wc, "pane-1")
	publishTestConnection(ws, "pane-1", 1, "stalled", &PaneConnectionReconnect{EndsShells: 1})
	ws.paneMu.Lock()
	ws.paneRecords["pane-1"].busy = true
	ws.paneMu.Unlock()

	resp := vaultCall(t, conn, "pane.reconnect", map[string]any{
		"paneId": "pane-1", "connectionEpoch": 1,
	}, 1)
	if resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("answer = %+v, want -32602", resp)
	}
	if resp.Error.Message != "Invalid params: a reconnect is already running for this pane" {
		t.Fatalf("message = %q", resp.Error.Message)
	}
}

// TestPaneReconnectRefusesABadEpochShape is the params gate: both fields are
// required and the epoch names an observation, so zero is not one.
func TestPaneReconnectRefusesABadEpochShape(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	conn := connectWS(t, ws)

	for name, params := range map[string]map[string]any{
		"no epoch":   {"paneId": "pane-1"},
		"zero epoch": {"paneId": "pane-1", "connectionEpoch": 0},
		"no pane":    {"connectionEpoch": 1},
	} {
		t.Run(name, func(t *testing.T) {
			resp := vaultCall(t, conn, "pane.reconnect", params, 7)
			if resp.Error == nil || resp.Error.Code != -32602 {
				t.Fatalf("answer = %+v, want -32602", resp)
			}
		})
	}
}

func TestPaneReconnectActionShape(t *testing.T) {
	for _, action := range []string{`null`, `""`, `"reconnect"`, `true`, `{}`} {
		raw := json.RawMessage(`{"paneId":"pane-1","connectionEpoch":1,"action":` + action + `}`)
		if got := validatePaneReconnectRaw(raw); got == "" {
			t.Errorf("accepted action %s", action)
		}
	}
	if got := validatePaneReconnectRaw(json.RawMessage(`{"paneId":"pane-1","connectionEpoch":1,"action":"open-plain"}`)); got != "" {
		t.Errorf("refused open-plain: %s", got)
	}
}

func TestSoftReconnectRefusesPanesWithoutARemoteHelperOverTheWire(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	conn := connectWS(t, ws)
	wc := soleWSConn(t, ws)
	for _, pane := range []string{"local", "plain"} {
		bindTestPane(t, ws, wc, pane)
		publishTestConnection(ws, pane, 1, "connected", nil)
		ws.paneMu.Lock()
		record := ws.paneRecords[pane]
		record.bindingGeneration = 1
		record.params.Kind = "local"
		if pane == "plain" {
			record.params.Kind = "ssh"
			record.hostedShell = &hostedPaneShell{Session: "local-helper-session", Generation: "local-helper"}
		}
		ws.paneMu.Unlock()
	}
	for _, pane := range []string{"local", "plain", "unknown"} {
		t.Run(pane, func(t *testing.T) {
			resp := vaultCall(t, conn, "pane.reconnect", map[string]any{
				"paneId": pane, "connectionEpoch": 1, "action": "soft",
			}, 7)
			want := "Invalid params: the pane has no remote helper session to reconnect"
			if pane == "unknown" {
				want = "Invalid params: unknown paneId"
			}
			if resp.Error == nil || resp.Error.Code != -32602 || resp.Error.Message != want {
				t.Fatalf("reply = %+v, want %q", resp.Error, want)
			}
		})
	}
}

type plainPressOpener struct {
	helperOpenTestOpener
	call chan session.Config
}

func (o *plainPressOpener) OpenHosted(ctx context.Context, cfg session.Config, claim string) (HostedSessionOpen, bool, error) {
	o.call <- cfg
	BindPaneConnection(ctx, 2)
	return o.helperOpenTestOpener.OpenHosted(ctx, cfg, claim)
}

func TestOpenPlainPressValidatesOwnerEpochAndActionOverTheWire(t *testing.T) {
	ws, stop := newPaneConnectionServer(t)
	defer stop()
	registry, ok := ws.registry.(*session.Reg)
	if !ok {
		t.Fatal("test server registry is not a session.Reg")
	}
	helper := &plainPressOpener{
		helperOpenTestOpener: helperOpenTestOpener{
			reg: registry, id: session.ID("0123456789abcdef0123456789abcdef"),
		},
		call: make(chan session.Config, 2),
	}
	ws.opener.helper = helper
	ws.SetSSHOpenPreparer(func(_ context.Context, spec OpenSpec) (SSHOpenPlan, error) {
		if !spec.OpenPlain {
			return SSHOpenPlan{}, errors.New("ordinary reconnect has no bound supervisor")
		}
		return SSHOpenPlan{
			Host: spec.Host, PlainReason: "user-requested",
			Plain: &proto.PlainSSHLaunch{Alias: spec.Host, Port: spec.Port},
		}, nil
	})
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	wc := soleWSConn(t, ws)
	foreign := connectWS(t, ws)
	t.Cleanup(func() { _ = foreign.Close() })
	ws.bindPane(helperOpenPane, wc, newConnState(), openParams{
		PaneID: helperOpenPane, Kind: "ssh", Host: "workbox", Port: new(float64(2222)), Cols: 80, Rows: 24,
	})
	ws.paneMu.Lock()
	ws.paneRecords[helperOpenPane].bindingGeneration = 1
	ws.paneMu.Unlock()
	publishTestConnection(ws, helperOpenPane, 4, "failed", nil)

	params := func(epoch int, action any) map[string]any {
		return map[string]any{"paneId": helperOpenPane, "connectionEpoch": epoch, "action": action}
	}
	for i, call := range []struct {
		socket *websocket.Conn
		params map[string]any
	}{
		{foreign, params(4, "open-plain")},
		{conn, params(3, "open-plain")},
		{conn, params(4, nil)},
		{conn, params(4, "other")},
		{conn, map[string]any{"paneId": helperOpenPane, "connectionEpoch": 4}},
	} {
		resp := vaultCall(t, call.socket, "pane.reconnect", call.params, i+10)
		if resp.Error == nil || resp.Error.Code != -32602 {
			t.Fatalf("unadmitted press %d: %+v", i, resp)
		}
	}
	if len(helper.call) != 0 {
		t.Fatal("an unadmitted press spawned a shell")
	}
	resp := vaultCall(t, conn, "pane.reconnect", params(4, "open-plain"), 20)
	if resp.Error != nil {
		t.Fatalf("explicit press: %+v", resp.Error)
	}
	validateJSON(t, loadSchema(t, "pane.reconnect.schema.json"), resp.Result, "wire system SSH registration")
	select {
	case cfg := <-helper.call:
		if cfg.Kind != session.KindRemote || cfg.PlainSSH == nil || cfg.PlainSSH.Port != 2222 {
			t.Fatalf("spawn config lost the SSH route: %+v", cfg)
		}
	default:
		t.Fatal("the accepted press did not spawn a process")
	}
	resp = vaultCall(t, conn, "pane.reconnect", params(4, "open-plain"), 21)
	if resp.Error == nil || resp.Error.Code != -32602 || len(helper.call) != 0 {
		t.Fatalf("duplicate press: %+v", resp)
	}
}
