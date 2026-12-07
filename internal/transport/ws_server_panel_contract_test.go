package transport

// The serverpanel.bootstrap wire contract, from both ends (AGENTS.md rule 5):
// the DTO marshals to something the schema accepts, and the REAL result off the
// REAL socket satisfies it with the origin the process actually holds.
//
// THE SECOND IS THE ONE THAT MATTERS HERE. This method's answer is a URL with a
// nonce in it, and a test that built that URL itself would prove only that a
// string can look like a URL. The socket's answer is validated against the
// schema's pattern AND used: the page is fetched from it, because a bootstrap
// that named a port nothing listens on would satisfy the pattern too.

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
)

func TestServerpanelBootstrap_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.bootstrap.schema.json")

	cases := map[string]serverPanelInfo{
		"a page to frame": {
			URL:     "http://127.0.0.1:52341/" + strings.Repeat("a", 64) + "/",
			Sandbox: serverpanel.Sandbox,
		},
		// The other shape: no page, and the reason instead. An empty panel
		// reads as "there are no services", which is a different answer.
		"a reason instead of a page": {
			Sandbox: serverpanel.Sandbox,
			Reason:  serverpanel.ReasonHelperRequired,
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
	ws, stop := newServerPanelWSServer(t, "<!doctype html><title>panel</title>")
	defer stop()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", map[string]any{"paneId": "pane-1"}, 1)
	if resp.Error != nil {
		t.Fatalf("serverpanel.bootstrap refused: %+v", resp.Error)
	}
	validateJSON(t, schema, resp.Result, "serverpanel.bootstrap result")

	var got serverPanelInfo
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Sandbox != serverpanel.Sandbox {
		t.Fatalf("sandbox = %q, want the measured list %q", got.Sandbox, serverpanel.Sandbox)
	}
	if got.URL == "" {
		t.Fatalf("no URL came back for a source that has a page")
	}

	// The URL is REAL: the page is served from it under the policy, so the
	// renderer framing this string gets the panel rather than a connection
	// refused at the port the schema happily accepted.
	//nolint:gosec // the URL is the one this transport just minted.
	res, err := http.Get(got.URL)
	if err != nil {
		t.Fatalf("the minted URL is not fetchable: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("the minted URL answered %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Security-Policy"); got != serverpanel.Policy {
		t.Fatalf("the page came back without the measured policy: %q", got)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read the page: %v", err)
	}
	if !strings.Contains(string(body), "panel") {
		t.Fatalf("the minted URL served %q", body)
	}
}

// A build with no page wired answers with the reason, not an error and not an
// empty frame: the window has something to draw, and it is the truth.
func TestServerpanelBootstrap_NoPageAnswersWithTheReason(t *testing.T) {
	schema := loadSchema(t, "serverpanel.bootstrap.schema.json")
	ws, stop := newServerPanelWSServer(t, "")
	defer stop()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", map[string]any{"paneId": "pane-1"}, 1)
	if resp.Error != nil {
		t.Fatalf("serverpanel.bootstrap refused: %+v", resp.Error)
	}
	validateJSON(t, schema, resp.Result, "serverpanel.bootstrap result")
	var got serverPanelInfo
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.URL != "" || got.Reason != serverpanel.ReasonHelperRequired {
		t.Fatalf("answered (%q, %q), want the reason %q", got.URL, got.Reason, serverpanel.ReasonHelperRequired)
	}
}

func newServerPanelWSServer(t *testing.T, page string) (*WSServer, func()) {
	t.Helper()
	_, logger := logtest.New(t)
	source, err := serverpanel.New([]byte(page))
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

// A server with no source wired must ANSWER a wiring error, not panic. The
// interface check has to be on the value that arrives, and the value that
// arrives when the composition root skipped the option is nil — the difference
// between "no panel here" and "a typed nil inside a non-nil interface" is
// exactly the defect a nil check on a concrete type hides.
func TestServerpanelBootstrap_UnwiredSourceIsARefusal(t *testing.T) {
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(ctx) }()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", map[string]any{"paneId": "pane-1"}, 1)
	if resp.Error == nil {
		t.Fatalf("an unwired source answered a result: %s", resp.Result)
	}
	if resp.Error.Code != -32603 {
		t.Fatalf("an unwired source answered %d, want -32603 (internal error)", resp.Error.Code)
	}
}

// The schema is a contract with the SERVER, so the shapes the server must never
// send have to be refused by it. A `dependentRequired` on a field that is
// already required, plus a `not` that only forbids both at once, would accept
// `{"sandbox":…}` — an answer with neither a page nor a reason, which is the
// empty panel this method exists to make impossible.
func TestServerpanelBootstrapSchema_RefusesNeitherAndBoth(t *testing.T) {
	schema := loadSchema(t, "serverpanel.bootstrap.schema.json")
	const sandbox = serverpanel.Sandbox

	cases := map[string]string{
		"neither a page nor a reason":    `{"sandbox":"` + sandbox + `"}`,
		"a page and a reason at once":    `{"sandbox":"` + sandbox + `","url":"http://127.0.0.1:1/` + strings.Repeat("a", 64) + `/","reason":"tool missing"}`,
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

// A bootstrap with no pane names no host to read. The refusal is the transport's
// ordinary bad-params answer, not a page that opens on nothing.
func TestServerpanelBootstrap_RequiresAPane(t *testing.T) {
	ws, stop := newServerPanelWSServer(t, "<!doctype html>")
	defer stop()

	for _, params := range []map[string]any{{}, {"paneId": ""}, {"paneId": strings.Repeat("p", 200)}} {
		resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", params, 1)
		if resp.Error == nil {
			t.Fatalf("params %v were accepted: %s", params, resp.Result)
		}
		if resp.Error.Code != -32602 {
			t.Fatalf("params %v answered %d, want -32602", params, resp.Error.Code)
		}
	}
}
