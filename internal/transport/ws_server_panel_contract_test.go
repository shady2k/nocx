package transport

// The serverpanel.bootstrap wire contract, from both ends (AGENTS.md rule 5):
// the DTO marshals to something the schema accepts, and the REAL result off the
// REAL socket satisfies it.
//
// THE ANSWER IS NOW A REASON, NOT A PAGE (ADR-5pfm5ste). The launcher that will
// return davish's URL is the next commit of this slice; what this method must do
// today — and must keep doing after it — is say which thing is missing instead
// of handing out a URL that opens on nothing.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
)

func TestServerpanelBootstrap_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.bootstrap.schema.json")

	cases := map[string]serverPanelInfo{
		"a URL to frame": {
			URL:     "http://127.0.0.1:52341/" + strings.Repeat("a", 64) + "/",
			Sandbox: serverpanel.Sandbox,
		},
		// The shape of today: no URL, and the reason instead.
		"a reason instead of a URL": {
			Sandbox: serverpanel.Sandbox,
			Reason:  serverpanel.ReasonDavishNotInstalled,
		},
	}
	for name, info := range cases {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(info)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			validateJSON(t, schema, raw, "serverpanel.bootstrap result ("+name+")")
		})
	}
}

func TestServerpanelBootstrap_OverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.bootstrap.schema.json")
	ws, stop := newServerPanelWSServer(t)
	defer stop()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", map[string]any{"sessionId": "session-1", "module": "services"}, 1)
	if resp.Error != nil {
		t.Fatalf("serverpanel.bootstrap refused: %+v", resp.Error)
	}
	validateJSON(t, schema, resp.Result, "serverpanel.bootstrap result")

	var got serverPanelInfo
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// The frame's tokens ride every answer: they are a measured decision, not a
	// preference of whichever surface draws the tab.
	if got.Sandbox != serverpanel.Sandbox {
		t.Fatalf("sandbox = %q, want the measured list %q", got.Sandbox, serverpanel.Sandbox)
	}
	if got.URL != "" || got.Reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("answered (%q, %q), want the reason %q and no URL", got.URL, got.Reason, serverpanel.ReasonDavishNotInstalled)
	}
}

// A server with no source wired must ANSWER a wiring error, not panic: a typed
// nil inside a non-nil interface passes a nil check on the concrete type, which
// is the defect this test was written for.
func TestServerpanelBootstrap_UnwiredSourceIsARefusal(t *testing.T) {
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", map[string]any{"sessionId": "session-1", "module": "services"}, 1)
	if resp.Error == nil {
		t.Fatalf("an unwired source answered a result: %s", resp.Result)
	}
	if resp.Error.Code != -32603 {
		t.Fatalf("an unwired source answered %d, want -32603 (internal error)", resp.Error.Code)
	}
}

// A bootstrap with no pane names no host to read. The refusal is the
// transport's ordinary bad-params answer, not a page that opens on nothing.
func TestServerpanelBootstrap_RequiresAPane(t *testing.T) {
	ws, stop := newServerPanelWSServer(t)
	defer stop()

	for _, params := range []map[string]any{{}, {"sessionId": "session-1"}, {"sessionId": "", "module": "services"}, {"sessionId": "session-1", "module": strings.Repeat("m", 200)}} {
		resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", params, 1)
		if resp.Error == nil {
			t.Fatalf("params %v were accepted: %s", params, resp.Result)
		}
		if resp.Error.Code != -32602 {
			t.Fatalf("params %v answered %d, want -32602", params, resp.Error.Code)
		}
	}
}

// The schema is a contract with the SERVER, so the shapes it must never send
// have to be refused by it: an answer with neither a URL nor a reason is the
// empty panel this method exists to make impossible.
func TestServerpanelBootstrapSchema_RefusesNeitherAndBoth(t *testing.T) {
	schema := loadSchema(t, "serverpanel.bootstrap.schema.json")
	const sandbox = serverpanel.Sandbox

	cases := map[string]string{
		"neither a URL nor a reason":     `{"sandbox":"` + sandbox + `"}`,
		"a URL and a reason at once":     `{"sandbox":"` + sandbox + `","url":"http://127.0.0.1:1/` + strings.Repeat("a", 64) + `/","reason":"tool missing"}`,
		"a reason the panel never sends": `{"sandbox":"` + sandbox + `","reason":"because"}`,
		"a URL that is not the origin":   `{"sandbox":"` + sandbox + `","url":"https://example.com/` + strings.Repeat("a", 64) + `/"}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if err := validateJSONErr(schema, []byte(raw)); err == nil {
				t.Fatalf("the schema accepted %s — a shape the server must never send", raw)
			}
		})
	}
}

func newServerPanelWSServer(t *testing.T) (*WSServer, func()) {
	t.Helper()
	_, logger := logtest.New(t)
	source, err := serverpanel.New(serverpanel.Config{})
	if err != nil {
		t.Fatalf("server panel source: %v", err)
	}
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source))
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
