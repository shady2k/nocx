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
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/update"
)

// testInstallID is one renderer-minted id, valid UUIDv7: the version nibble and
// the RFC 4122 variant are what the wire checks, so a fixture that forgot them
// would be refused before any of these tests reached their subject.
const testInstallID = "018f4c1a-2b3c-7def-8a01-23456789abcd"

// installParams is the request a renderer sends: the attempt's own id and
// nothing else.
func installParams(installID string) map[string]any {
	return map[string]any{"installId": installID}
}

// stubInstaller answers without a network: the wire test is about what the
// method sends, and a real channel is internal/update's own subject.
type stubInstaller struct {
	version string
	err     error
}

func (s stubInstaller) Install(context.Context, func(serverpanel.InstallProgress)) (string, error) {
	return s.version, s.err
}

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
		"the component version or protocol is incompatible": {
			Status: "refused", Reason: serverPanelInstallIncompatible,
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

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", installParams(testInstallID), 1)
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
		{"sha256 mismatch", &update.ComponentError{Check: "sha256", Err: errors.New("digest mismatch")}, serverPanelInstallRefused},
		{"incompatible component", &update.ComponentError{Check: "compatibility", Err: errors.New(`the component speaks "davish-panel-v5", this build serves "davish-panel-v8"`)}, serverPanelInstallIncompatible},
		{"network", errors.New("dial tcp: no route to host"), serverPanelInstallUnavailable},
		{"cache conflict", fmt.Errorf("%w: %w", update.ErrLocalInstall, update.ErrCacheConflict), "cached component conflict"},
		{"marker rename", fmt.Errorf("%w: %w", update.ErrLocalInstall, update.ErrMarkerWrite), "component marker write failed"},
		{"local activation", update.ErrLocalInstall, "local installation failed"},
		{"unreadable cached component", &update.ComponentError{Check: "read", Err: errors.New("permission denied")}, "local installation failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, stop := newServerPanelInstallWSServer(t, stubInstaller{err: tc.err})
			defer stop()

			resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", installParams(testInstallID), 1)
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

func TestServerpanelInstall_DoesNotLogCredentials(t *testing.T) {
	const secret = "synthetic-credential-should-not-appear"
	ctx, logger := logtest.New(t)
	source, err := serverpanel.New(serverpanel.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	ws := NewWSServer(logger, newRegWithStub(logger), WithServerPanelSource(source),
		WithServerPanelInstall(stubInstaller{err: &update.ComponentError{Check: "https://host/?token=" + secret, Err: errors.New("https://host/?token=" + secret)}}))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Stop(ctx) }()
	resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", installParams(testInstallID), 1)
	if resp.Error != nil {
		t.Fatalf("install: %+v", resp.Error)
	}
	if !logtest.WaitFor(ctx, time.Second, func(record logtest.Record) bool {
		if record.Message != "server panel component install refused" {
			return false
		}
		if strings.Contains(fmt.Sprint(record.Attrs), secret) {
			t.Error("credential appeared in install log")
		}
		return true
	}) {
		t.Fatal("install refusal was not logged")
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

	resp := snippetCall(t, connectWS(t, ws), "serverpanel.install", installParams(testInstallID), 1)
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

// The request carries ONE field and nothing else: the attempt's own id. A
// payload that names a session, a path or a channel is refused rather than
// ignored, so a renderer inventing a second way to choose what runs has to meet
// a deliberate change here.
func TestServerpanelInstall_RefusesAPayload(t *testing.T) {
	ws, stop := newServerPanelInstallWSServer(t, stubInstaller{version: "1.2.3"})
	defer stop()
	conn := connectWS(t, ws)

	cases := map[string]any{
		"no params at all":      nil,
		"an empty object":       map[string]any{},
		"an id that is not one": map[string]any{"installId": "install-1"},
		"a v4 id":               map[string]any{"installId": "018f4c1a-2b3c-4def-8a01-23456789abcd"},
		"an id and a session":   map[string]any{"installId": testInstallID, "sessionId": "session-1"},
		"an id and a path":      map[string]any{"installId": testInstallID, "path": "/tmp/davish"},
		"an id as a number":     map[string]any{"installId": 1},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			resp := snippetCall(t, conn, "serverpanel.install", params, 1)
			if resp.Error == nil {
				t.Fatalf("params %v were accepted: %s", params, resp.Result)
			}
			if resp.Error.Code != -32602 {
				t.Fatalf("params %v answered %d, want -32602", params, resp.Error.Code)
			}
		})
	}
}

// reportingInstaller reports the frames a real channel's ComponentInstaller
// reports, without a network: the wire test is about what reaches the socket.
// It waits on `seen` between frames, so the test reads each one off the wire
// before the next may be produced.
type reportingInstaller struct {
	frames []serverpanel.InstallProgress
	seen   chan struct{}
}

func (r *reportingInstaller) Install(_ context.Context, progress func(serverpanel.InstallProgress)) (string, error) {
	for _, f := range r.frames {
		if progress != nil {
			progress(f)
		}
		<-r.seen
	}
	return "1.2.3", nil
}

// oneInstallAtATime is the INSTALLER's own barrier, as internal/update runs it:
// the first call reports and waits, every later one is the named refusal. The
// transport must not fix that by routing — the request id does.
type oneInstallAtATime struct {
	frame   serverpanel.InstallProgress
	release chan struct{}

	mu    sync.Mutex
	calls int
}

func (o *oneInstallAtATime) Install(_ context.Context, progress func(serverpanel.InstallProgress)) (string, error) {
	o.mu.Lock()
	o.calls++
	call := o.calls
	o.mu.Unlock()
	if call > 1 {
		return "", update.ErrInstallInProgress
	}
	if progress != nil {
		progress(o.frame)
	}
	<-o.release
	return "1.2.3", nil
}

func TestServerpanelInstallProgress_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.installProgress.schema.json")
	cases := map[string]serverPanelInstallProgress{
		"the size is named before the first byte": {InstallID: testInstallID, Phase: "downloading", Done: 0, Total: 18_200_000},
		"halfway through the download":            {InstallID: testInstallID, Phase: "downloading", Done: 9_100_000, Total: 18_200_000},
		"every byte arrived and the checks run":   {InstallID: testInstallID, Phase: "verifying", Done: 18_200_000, Total: 18_200_000},
		"a component whose size nobody measured":  {InstallID: testInstallID, Phase: "downloading", Done: 0, Total: 0},
	}
	for name, frame := range cases {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(frame)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			validateJSON(t, schema, raw, "serverpanel.installProgress params ("+name+")")
		})
	}
}

// The REAL frames off the REAL socket, addressed to the socket that asked.
//
// IT WAITS FOR THE FRAME ON THE WIRE, NOT FOR THE INSTALLER TO REPORT IT. The
// outbound queue gives a RESULT priority over a notification queued before it
// (outbound.go), so an installer that reports and answers immediately can have
// its answer read first — and an inbox that keeps the frames it did not match
// would then let this test pass having never seen a frame ahead of the result.
// The gate below holds the installer until the test has read the frame off the
// socket, which makes the ordering a fact rather than a hope.
func TestServerpanelInstallProgress_OverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "serverpanel.installProgress.schema.json")
	installer := &reportingInstaller{
		frames: []serverpanel.InstallProgress{
			{Phase: update.PhaseDownloading, Done: 0, Total: 10},
			{Phase: update.PhaseVerifying, Done: 10, Total: 10},
		},
		seen: make(chan struct{}),
	}
	ws, stop := newServerPanelInstallWSServer(t, installer)
	defer stop()
	conn := connectWS(t, ws)
	writeInstallRequest(t, conn, 1, testInstallID)

	for _, want := range installer.frames {
		raw := readNotification(t, conn, "serverpanel.installProgress", wantWithin)
		validateJSON(t, schema, raw, "serverpanel.installProgress params (real socket)")
		var got serverPanelInstallProgress
		if decodeErr := json.Unmarshal(raw, &got); decodeErr != nil {
			t.Fatalf("unmarshal progress: %v", decodeErr)
		}
		if got.InstallID != testInstallID {
			t.Fatalf("frame names install %q, want the request that asked %q", got.InstallID, testInstallID)
		}
		if got.Phase != string(want.Phase) || got.Done != want.Done || got.Total != want.Total {
			t.Fatalf("progress frame is %+v, want phase %q done %d total %d", got, want.Phase, want.Done, want.Total)
		}
		// The frame is on the wire before the installer is allowed to report
		// the next one, and long before it may answer.
		installer.seen <- struct{}{}
	}

	result, err := awaitFrame(conn, time.Now().Add(wantWithin), isResponseTo(1))
	if err != nil {
		t.Fatalf("waiting for the install result: %v", err)
	}
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		t.Fatalf("unmarshal the install's response: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("the install answered an error after reporting: %+v", resp.Error)
	}
	validateJSON(t, loadSchema(t, "serverpanel.install.schema.json"), resp.Result, "serverpanel.install result")
}

// TWO TABS SHARE ONE SOCKET, and a frame belongs to the request that asked for
// it — not to the socket it arrived on.
//
// This is the defect the review found (ALX-3512): while tab A downloaded, tab B
// pressed «Download and open» and subscribed on the same socket, so B drew A's
// bytes until its own refusal arrived. The id the renderer mints is what makes
// the two distinguishable, and this pins it on the wire: B's answer is the named
// refusal, and no frame carrying B's id is ever sent for A's work.
func TestServerpanelInstallProgress_BelongsToTheRequestThatAsked(t *testing.T) {
	const secondID = "018f4c1a-2b3c-7def-8a01-23456789abce"

	installer := &oneInstallAtATime{frame: serverpanel.InstallProgress{
		Phase: update.PhaseDownloading, Done: 5, Total: 10,
	}, release: make(chan struct{})}
	ws, stop := newServerPanelInstallWSServer(t, installer)
	defer stop()
	conn := connectWS(t, ws)

	writeInstallRequest(t, conn, 1, testInstallID)
	// A's frame is on the wire while A is still installing — read it before
	// B is even asked, so the ordering is the gate's, not the clock's.
	first := readNotification(t, conn, "serverpanel.installProgress", wantWithin)
	var frame serverPanelInstallProgress
	if err := json.Unmarshal(first, &frame); err != nil {
		t.Fatalf("unmarshal first frame: %v", err)
	}
	if frame.InstallID != testInstallID {
		t.Fatalf("the first frame names %q, want %q", frame.InstallID, testInstallID)
	}

	// B asks on the SAME socket while A is in flight. Its answer is the named
	// refusal, and it must not be attended by a frame of its own.
	writeInstallRequest(t, conn, 2, secondID)
	idSeen := map[string]bool{}
	deadline := time.Now().Add(wantWithin)
	for {
		msg, err := awaitFrame(conn, deadline, func([]byte) bool { return true })
		if err != nil {
			t.Fatalf("waiting for B's refusal: %v", err)
		}
		f, ok := decodeFrame(msg)
		if !ok {
			continue
		}
		if f.Method == "serverpanel.installProgress" {
			var p serverPanelInstallProgress
			if err := json.Unmarshal(f.Params, &p); err == nil {
				idSeen[p.InstallID] = true
			}
			continue
		}
		if f.ID == nil || string(*f.ID) != "2" {
			continue
		}
		var resp struct {
			Result json.RawMessage `json:"result"`
			Error  *RPCError       `json:"error"`
		}
		if err := json.Unmarshal(msg, &resp); err != nil {
			t.Fatalf("unmarshal B's answer: %v", err)
		}
		if resp.Error != nil {
			t.Fatalf("B was answered an error %+v; the contract carries a reason", resp.Error)
		}
		var info serverPanelInstallInfo
		if err := json.Unmarshal(resp.Result, &info); err != nil {
			t.Fatalf("unmarshal B's reason: %v", err)
		}
		if info.Status != "refused" || info.Reason != serverPanelInstallRunning {
			t.Fatalf("B answered %+v, want refused/%q", info, serverPanelInstallRunning)
		}
		break
	}
	if idSeen[secondID] {
		t.Fatalf("a progress frame carried B's id %q for A's download", secondID)
	}

	// A finishes, and everything the socket has said about progress was A's.
	close(installer.release)
	if _, err := awaitFrame(conn, time.Now().Add(wantWithin), isResponseTo(1)); err != nil {
		t.Fatalf("waiting for A's result: %v", err)
	}
}

// writeInstallRequest puts one serverpanel.install call on the wire, with the
// attempt's own id.
func writeInstallRequest(t *testing.T, conn *websocket.Conn, id int, installID string) {
	t.Helper()
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "serverpanel.install",
		"params":  installParams(installID),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if writeErr := conn.WriteMessage(websocket.TextMessage, req); writeErr != nil {
		t.Fatalf("write request: %v", writeErr)
	}
}

// A download reports once per read; the bar moves in percent. The emitter is
// VALUE-driven, so a fast link and a slow one produce the same handful of
// frames and no assertion here waits on a clock.
func TestServerpanelInstallProgress_CoalescesToPercentSteps(t *testing.T) {
	var sent []serverPanelInstallProgress
	emit := serverPanelProgressEmitter(testInstallID, func(params json.RawMessage) {
		var frame serverPanelInstallProgress
		if err := json.Unmarshal(params, &frame); err != nil {
			t.Fatalf("unmarshal emitted frame: %v", err)
		}
		sent = append(sent, frame)
	})

	const total = 1000
	emit(serverpanel.InstallProgress{Phase: update.PhaseDownloading, Total: total})
	for done := int64(1); done <= total; done++ {
		emit(serverpanel.InstallProgress{Phase: update.PhaseDownloading, Done: done, Total: total})
	}
	emit(serverpanel.InstallProgress{Phase: update.PhaseVerifying, Done: total, Total: total})

	// The first frame, one per percent boundary and the phase change: three
	// orders of magnitude fewer than the reports that fed it, and never more
	// than 103.
	if len(sent) < 3 {
		t.Fatalf("emitted %d frames, want the start, the steps and the verification", len(sent))
	}
	if len(sent) > 103 {
		t.Fatalf("emitted %d frames for 1000 reports, want at most one per percent step", len(sent))
	}
	if sent[0].Done != 0 || sent[0].Phase != "downloading" {
		t.Fatalf("first frame is %+v, want downloading at zero", sent[0])
	}
	last := sent[len(sent)-1]
	if last.Phase != "verifying" || last.Done != total {
		t.Fatalf("last frame is %+v, want the verification phase with every byte behind it", last)
	}
	for i := 1; i < len(sent); i++ {
		if sent[i].Done < sent[i-1].Done {
			t.Fatalf("emitted progress went backwards: %d after %d", sent[i].Done, sent[i-1].Done)
		}
	}
}

// A phase the contract's enum does not carry is refused rather than sent as a
// token no renderer has words for.
func TestServerpanelInstallProgress_RefusesAPhaseTheContractDoesNotName(t *testing.T) {
	var count int
	emit := serverPanelProgressEmitter(testInstallID, func(json.RawMessage) { count++ })
	emit(serverpanel.InstallProgress{Phase: "activating", Done: 1, Total: 1})
	if count != 0 {
		t.Fatalf("an unknown phase produced %d frames, want none", count)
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
