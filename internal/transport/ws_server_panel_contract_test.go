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
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/downloadsave"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/transfer"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestServerpanelBootstrap_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.bootstrap.schema.json")

	cases := map[string]serverPanelInfo{
		"a URL to frame": {
			URL:     "http://127.0.0.1:52341/" + strings.Repeat("a", 64) + "/",
			Sandbox: serverpanel.Sandbox,
		},
		// Both installed-incompatible and missing children refuse without a URL.
		"a reason instead of a URL": {
			Sandbox: serverpanel.Sandbox,
			Reason:  serverpanel.ReasonDavishNotInstalled,
		},
		"incompatible davish": {
			Sandbox: serverpanel.Sandbox,
			Reason:  serverpanel.ReasonDavishIncompatible,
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

func TestServerpanelBootstrap_IncompatibleOverTheWireConformsToContract(t *testing.T) {
	source := &recordingPanelSource{reason: serverpanel.ReasonDavishIncompatible}
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source))
	if err := ws.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })
	conn := connectWS(t, ws)
	sessionID := openPortsPane(t, conn, "0190d3a0-1c2b-7def-8abc-0123456789ab")
	reply := snippetCall(t, conn, "serverpanel.bootstrap", map[string]any{"sessionId": sessionID, "module": "services"}, 2)
	if reply.Error != nil {
		t.Fatalf("serverpanel.bootstrap: %+v", reply.Error)
	}
	validateJSON(t, loadSchema(t, "serverpanel.bootstrap.schema.json"), reply.Result, "incompatible serverpanel.bootstrap result")
	var info serverPanelInfo
	if err := json.Unmarshal(reply.Result, &info); err != nil {
		t.Fatal(err)
	}
	if info.URL != "" || info.Reason != serverpanel.ReasonDavishIncompatible {
		t.Fatalf("got %+v, want an incompatible reason without URL", info)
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

// The frame's context is the connection's, and the answer is not where it ends.
//
// A panel is not a request: the child it starts keeps talking to the host long
// after `serverpanel.bootstrap` answered. A window disconnect ends anything
// still open. A source handed the request's own context
// would look right in every green test — the answer arrives, the URL is framed —
// and would kill the frame on the next keystroke of unrelated work; a source
// handed a context nobody cancels would leave a child process running for the
// life of the app. Both ends are asserted here, through the real dispatcher: the
// context is alive when the answer lands, and it is over once the socket is.
func TestServerpanelBootstrap_FrameContextLivesWithTheConnection(t *testing.T) {
	source := &recordingPanelSource{}
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ws.Stop(context.Background()) }()

	conn := connectWS(t, ws)
	// A real pane of this very connection: the panel resolves its helper lane
	// through that pane record, which is the ownership rule ports.* already uses.
	const pane = "0190d3a0-1c2b-7def-8abc-0123456789ab"
	sessionID := openPortsPane(t, conn, pane)

	resp := snippetCall(t, conn, "serverpanel.bootstrap", map[string]any{"sessionId": sessionID, "module": "services"}, 2)
	if resp.Error != nil {
		t.Fatalf("serverpanel.bootstrap refused: %+v", resp.Error)
	}
	frameCtx, target := source.frameBinding()
	if frameCtx == nil {
		t.Fatalf("the answer came back without the frame's source ever being asked")
	}
	if err := frameCtx.Err(); err != nil {
		t.Fatalf("the frame's context was already over while the panel was still open: %v", err)
	}
	sess, err := ws.registry.Get(session.ID(sessionID))
	if err != nil {
		t.Fatal(err)
	}
	if target.SessionDone == nil || target.SessionDone != sess.Done() {
		t.Fatal("the frame did not capture the owning session's channel lifetime")
	}

	_ = conn.Close()
	waittest.WaitFor(t, "the frame's context to end with the socket that asked for it", func() bool {
		return frameCtx.Err() != nil
	})
}

func TestServerpanelClose_OverTheWireConformsToContract(t *testing.T) {
	source := &recordingPanelSource{closed: make(chan string, 1)}
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	conn := connectWS(t, ws)
	url := "http://127.0.0.1:52341/" + strings.Repeat("a", 64) + "/"
	reply := snippetCall(t, conn, "serverpanel.close", map[string]any{"url": url}, 1)
	if reply.Error != nil {
		t.Fatalf("serverpanel.close: %+v", reply.Error)
	}
	validateJSON(t, loadSchema(t, "serverpanel.close.schema.json"), reply.Result, "serverpanel.close result")
	select {
	case got := <-source.closed:
		if got != url {
			t.Fatalf("closed frame %q, want %q", got, url)
		}
	default:
		t.Fatal("the close response preceded frame retirement")
	}
}

// recordingPanelSource stands in for the launcher and keeps the one fact the
// launcher cannot be asked afterwards: the context it was handed.
//
// Its default answer is a valid frame so callers can observe its lifetime.
type recordingPanelSource struct {
	mu      sync.Mutex
	ctx     context.Context
	request serverpanel.Request
	closed  chan string
	reason  string
}

func (s *recordingPanelSource) Bootstrap(ctx context.Context, req serverpanel.Request) (string, string, error) {
	s.mu.Lock()
	s.ctx = ctx
	s.request = req
	s.mu.Unlock()
	if s.reason != "" {
		return "", s.reason, nil
	}
	return "http://127.0.0.1:52341/" + strings.Repeat("a", 64) + "/", "", nil
}

func (s *recordingPanelSource) frameBinding() (context.Context, serverpanel.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctx, s.request
}

func (s *recordingPanelSource) lastRequest() serverpanel.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.request
}

// The scheme the window applied rides the bootstrap, and it is the SCHEME: the
// renderer owns the catalogue that decides which of its themes is light, and the
// launcher is handed the answer rather than a second copy of the catalogue
// (ALX-3496).
func TestServerpanelBootstrapCarriesTheWindowsScheme(t *testing.T) {
	source := &recordingPanelSource{}
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })

	conn := connectWS(t, ws)
	const pane = "0190d3a0-1c2b-7def-8abc-0123456789ab"
	sessionID := openPortsPane(t, conn, pane)
	reply := snippetCall(t, conn, "serverpanel.bootstrap", map[string]any{
		"sessionId": sessionID, "module": "services", "theme": "light",
	}, 2)
	if reply.Error != nil {
		t.Fatalf("serverpanel.bootstrap: %+v", reply.Error)
	}
	if got := source.lastRequest().Theme; got != serverpanel.ThemeLight {
		t.Fatalf("the frame was started for the scheme %q, want %q", got, serverpanel.ThemeLight)
	}
}

// A theme ID is not a scheme, and the two vocabularies are close enough that a
// renderer could send the wrong one without noticing: the wire refuses the third
// value instead of starting a frame that would paint in the default anyway.
func TestServerpanelBootstrapRefusesASchemeThePanelCannotPaint(t *testing.T) {
	ws, stop := newServerPanelWSServer(t)
	defer stop()

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.bootstrap", map[string]any{
		"sessionId": "session-1", "module": "services", "theme": "solarized-light",
	}, 1)
	if resp.Error == nil {
		t.Fatalf("a theme id was accepted as a scheme: %s", resp.Result)
	}
	if resp.Error.Code != -32602 {
		t.Fatalf("a theme id answered %d, want -32602", resp.Error.Code)
	}
}

func newServerPanelWSServer(t *testing.T, opts ...WSServerOption) (*WSServer, func()) {
	t.Helper()
	_, logger := logtest.New(t)
	source, err := serverpanel.New(serverpanel.Config{})
	if err != nil {
		t.Fatalf("server panel source: %v", err)
	}
	ws := NewWSServer(logger, newRegWithStub(logger), append(opts, WithServerPanelSource(source))...)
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

func (s *recordingPanelSource) CloseFrame(_ uint64, url string) {
	if s.closed != nil {
		s.closed <- url
	}
}

// OPENING SERVICES LEAVES A LINE IN nocx.log (ALX-3419), whichever way the
// answer goes. The owner opened two panel tabs on a Mac, the frame drew nothing,
// and `grep panel nocx.log` found no records at all: every control handler here
// is silent on success, the only method-naming line is the dispatch record at
// DEBUG, and the shipped build logs at info. The failure itself is inside a
// cross-origin frame nocx cannot read, so this line is the whole account.
//
// Both ends are asserted, because a line only on the success path would leave
// the interesting case — a tab that framed nothing — exactly as blind as before.
func TestServerpanelBootstrap_LeavesAnInfoLineForBothAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source *recordingPanelSource
		want   string
	}{
		{name: "a frame was handed out", source: &recordingPanelSource{}, want: "server panel: frame handed out"},
		{name: "nothing was framed", source: &recordingPanelSource{reason: serverpanel.ReasonDavishIncompatible}, want: "server panel: nothing to frame"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(tc.source))
			if err := ws.Start(ctx); err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() { _ = ws.Stop(context.Background()) }()

			conn := connectWS(t, ws)
			sessionID := openPortsPane(t, conn, "0190d3a0-1c2b-7def-8abc-0123456789ab")
			reply := snippetCall(t, conn, "serverpanel.bootstrap", map[string]any{"sessionId": sessionID, "module": "services"}, 2)
			if reply.Error != nil {
				t.Fatalf("serverpanel.bootstrap: %+v", reply.Error)
			}

			// An INFO line, not a debug one: the shipped build's default level is
			// info (`internal/log/build_release.go`), and a line nobody ships is
			// the defect this test was written for.
			if !logtest.WaitFor(ctx, 5*time.Second, func(r logtest.Record) bool {
				return r.Message == tc.want && r.Level == slog.LevelInfo
			}) {
				t.Fatalf("no info line %q in the log", tc.want)
			}
		})
	}
}

func TestServerpanelDownload_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.download.schema.json")
	for _, result := range []panelDownloadResult{
		{},
		{Name: "payload.bin"},
		{Name: "payload.bin", Ticket: strings.Repeat("a", 64), TransferID: strings.Repeat("b", 32)},
	} {
		validateJSON(t, schema, mustMarshal(result), "serverpanel.download result")
	}
}

type contractPanelDownloadSource struct {
	recordingPanelSource
	download *serverpanel.Download
}

func (*contractPanelDownloadSource) ReserveDownload(_ uint64, _, _, _ string, done <-chan struct{}) (string, bool) {
	return "payload.bin", done != nil
}

func (s *contractPanelDownloadSource) FinishDownload(_ uint64, _, _, _ string, _ <-chan struct{}, save bool) (*serverpanel.Download, bool) {
	if !save {
		return nil, true
	}
	download := s.download
	s.download = nil
	return download, true
}

func TestServerpanelDownload_OverTheWireConformsToContract(t *testing.T) {
	source := &contractPanelDownloadSource{}
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source))
	if err := ws.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })
	conn := connectWS(t, ws)
	sessionID := openPortsPane(t, conn, "0190d3a0-1c2b-7def-8abc-0123456789ab")
	reply := snippetCall(t, conn, "serverpanel.download", map[string]any{
		"action": "reserve", "sessionId": sessionID,
		"url": "http://127.0.0.1:52341/frame/", "ticket": strings.Repeat("a", 64),
	}, 2)
	if reply.Error != nil {
		t.Fatalf("serverpanel.download: %+v", reply.Error)
	}
	validateJSON(t, loadSchema(t, "serverpanel.download.schema.json"), reply.Result, "serverpanel.download result")
	var result panelDownloadResult
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.Name != "payload.bin" || result.Ticket != "" || result.TransferID != "" {
		t.Fatalf("unexpected reservation result: %+v", result)
	}
}

func TestServerpanelDownload_NativeSaveWritesAndVerifiesSHA256(t *testing.T) {
	const name = "payload.bin"
	body := strings.Repeat("panel download fixture\x00", 72_000)
	ws, _, result := startTestPanelDownload(t, name, body)
	backend := downloadsave.Backend{Address: fmt.Sprintf("127.0.0.1:%d", ws.Port())}
	target := filepath.Join(t.TempDir(), result.Name)
	var saver downloadsave.Destinations
	t.Cleanup(saver.Close)
	destination, err := saver.Prepare(target, backend)
	if err != nil {
		t.Fatal(err)
	}

	saved, err := saver.Save(backend, destination, result.TransferID, result.Ticket)
	if err != nil || saved.Path != target || filepath.Base(saved.Path) != name {
		t.Fatalf("save = %+v, %v; want %q", saved, err, target)
	}
	got, err := os.ReadFile(target) //nolint:gosec // fixture under t.TempDir
	if err != nil {
		t.Fatalf("read saved file: %v", err)
	}
	if len(got) != len(body) {
		t.Errorf("saved %d bytes, want %d", len(got), len(body))
	}
	if got, want := sha256.Sum256(got), sha256.Sum256([]byte(body)); got != want {
		t.Errorf("saved SHA-256 = %x, want %x", got, want)
	}
}

func TestServerpanelDownload_CancelClosesTheUnclaimedTransfer(t *testing.T) {
	ws, conn, result := startTestPanelDownload(t, "payload.bin", "unclaimed")
	rt := ws.transferFor(result.TransferID)
	if rt == nil {
		t.Fatal("save did not register the transfer")
	}
	reply := snippetCall(t, conn, "files.downloadCancel", map[string]any{
		"transferId": result.TransferID,
	}, 4)
	if reply.Error != nil {
		t.Fatalf("cancel: %+v", reply.Error)
	}
	select {
	case <-rt.done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel left the transfer waiting for a download")
	}
	if state, _, _, _ := rt.snapshot(); state != downloadStateCancelled {
		t.Fatalf("transfer state = %q, want cancelled", state)
	}
	if code, _ := getDownload(t, ws, result.Ticket); code != http.StatusGone {
		t.Fatalf("cancelled ticket returned HTTP %d, want 410", code)
	}
}

func startTestPanelDownload(t *testing.T, name, body string) (*WSServer, *websocket.Conn, panelDownloadResult) {
	t.Helper()
	reader := transfer.NewSource(pinnedFS{body: body}, transfer.DefaultChunk)
	file, err := reader.Open("/" + name)
	if err != nil {
		t.Fatal(err)
	}
	source := &contractPanelDownloadSource{download: &serverpanel.Download{
		File: file, Source: reader, Context: t.Context(),
	}}
	_, logger := logtest.New(t)
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source))
	if err := ws.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })
	conn := connectWS(t, ws)
	sessionID := openPortsPane(t, conn, "0190d3a0-1c2b-7def-8abc-0123456789ab")
	params := map[string]any{
		"action": "reserve", "sessionId": sessionID,
		"url": "http://127.0.0.1:52341/frame/", "ticket": strings.Repeat("a", 64),
	}
	if reply := snippetCall(t, conn, "serverpanel.download", params, 2); reply.Error != nil {
		t.Fatalf("reserve: %+v", reply.Error)
	}
	params["action"] = "save"
	reply := snippetCall(t, conn, "serverpanel.download", params, 3)
	if reply.Error != nil {
		t.Fatalf("start save: %+v", reply.Error)
	}
	validateJSON(t, loadSchema(t, "serverpanel.download.schema.json"), reply.Result, "serverpanel.download save result")
	var result panelDownloadResult
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.Name != name || result.Ticket == "" || result.TransferID == "" {
		t.Fatalf("incomplete save result: %+v", result)
	}
	return ws, conn, result
}
