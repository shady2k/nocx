package transport

// The serverpanel.install wire contract, from both ends (AGENTS.md rule 5): the
// DTO marshals to something the schema accepts, and the REAL result off the
// REAL socket satisfies it.
//
// The mechanism behind this method is tested in internal/update. What this file
// pins down is the wire: a version exactly when something was activated, one of
// four reasons exactly when nothing was, and never both.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/update"
)

// stubInstaller answers without a network: the wire test is about what the
// method sends, and a real channel is internal/update's own subject.
type stubInstaller struct {
	version string
	err     error
}

func (s stubInstaller) Install(context.Context) (string, error) { return s.version, s.err }

func TestServerpanelInstall_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.install.schema.json")

	cases := map[string]serverPanelInstallInfo{
		"a component was activated": {Status: "installed", Version: "1.2.3"},
		"this build has no channel": {Status: "refused", Reason: serverPanelInstallNoChannel},
		"an install is already running": {
			Status: "refused", Reason: serverPanelInstallRunning,
		},
		"the bytes arrived and were refused": {
			Status: "refused", Reason: serverPanelInstallRefused,
		},
		"the channel could not be reached": {
			Status: "refused", Reason: serverPanelInstallUnavailable,
		},
	}
	for name, info := range cases {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(info)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			validateJSON(t, schema, raw, "serverpanel.install result ("+name+")")
		})
	}
}

func TestServerpanelInstall_OverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.install.schema.json")
	ws, stop := newServerPanelInstallWSServer(t, stubInstaller{version: "1.2.3"})
	defer stop()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", nil, 1)
	if resp.Error != nil {
		t.Fatalf("serverpanel.install refused: %+v", resp.Error)
	}
	validateJSON(t, schema, resp.Result, "serverpanel.install result")

	var got serverPanelInstallInfo
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Status != "installed" || got.Version != "1.2.3" || got.Reason != "" {
		t.Fatalf("answered %+v, want an installed 1.2.3 and no reason", got)
	}
}

// Every refusal the mechanism can produce reaches the window as one of the four
// sentences the renderer has words for — the reason is not an error the panel
// would have to guess at.
func TestServerpanelInstall_RefusalsReachTheWindowAsReasons(t *testing.T) {
	schema := loadSchema(t, "serverpanel.install.schema.json")
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"no channel", serverpanel.ErrNoInstaller, serverPanelInstallNoChannel},
		{"already running", update.ErrInstallInProgress, serverPanelInstallRunning},
		{"refused bytes", &update.ComponentError{Check: "signature", Err: errors.New("forged")}, serverPanelInstallRefused},
		{"network", errors.New("dial tcp: no route to host"), serverPanelInstallUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, stop := newServerPanelInstallWSServer(t, stubInstaller{err: tc.err})
			defer stop()

			resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", nil, 1)
			if resp.Error != nil {
				t.Fatalf("a refused install answered a JSON-RPC error %+v; the contract carries a reason", resp.Error)
			}
			validateJSON(t, schema, resp.Result, "serverpanel.install refusal")

			var got serverPanelInstallInfo
			if err := json.Unmarshal(resp.Result, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got.Status != "refused" || got.Reason != tc.want || got.Version != "" {
				t.Fatalf("answered %+v, want refused/%q and no version", got, tc.want)
			}
		})
	}
}

// A build compiled without a delivery channel answers the sentence a person can
// act on, not a 500: nothing here is broken, there is simply nowhere to
// download from (ALX-3202).
func TestServerpanelInstall_UnwiredIsANamedReason(t *testing.T) {
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", nil, 1)
	if resp.Error != nil {
		t.Fatalf("unwired install answered an error: %+v", resp.Error)
	}
	var got serverPanelInstallInfo
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Status != "refused" || got.Reason != serverPanelInstallNoChannel {
		t.Fatalf("answered %+v, want refused/%q", got, serverPanelInstallNoChannel)
	}
}

// The method takes no params. A payload is refused rather than ignored, so a
// renderer that starts naming a session, a path or a channel has to be met by a
// deliberate change here.
func TestServerpanelInstall_RefusesAPayload(t *testing.T) {
	ws, stop := newServerPanelInstallWSServer(t, stubInstaller{version: "1.2.3"})
	defer stop()

	for _, params := range []map[string]any{{"path": "/tmp/davish"}, {"sessionId": "session-1"}} {
		resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", params, 1)
		if resp.Error == nil {
			t.Fatalf("params %v were accepted: %s", params, resp.Result)
		}
		if resp.Error.Code != -32602 {
			t.Fatalf("params %v answered %d, want -32602", params, resp.Error.Code)
		}
	}
}

func newServerPanelInstallWSServer(t *testing.T, installer ServerPanelInstaller) (*WSServer, func()) {
	t.Helper()
	_, logger := logtest.New(t)
	source, err := serverpanel.New(serverpanel.Config{})
	if err != nil {
		t.Fatalf("server panel source: %v", err)
	}
	ws := NewWSServer(logger, newRegWithStub(logger),
		WithServerPanelSource(source), WithServerPanelInstall(installer))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		_ = source.Close()
		t.Fatalf("Start: %v", err)
	}
	return ws, func() {
		_ = ws.Stop(ctx)
		_ = source.Close()
	}
}
