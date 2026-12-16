package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/log/logtest"
)

type visibilitySink chan bool

func (sink visibilitySink) SetScreenVisible(ctx context.Context, _ string, visible bool, _ uint64) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		sink <- visible
		return nil
	}
}

func (visibilitySink) ResendScreen(context.Context, string) error { return nil }

func TestSessionVisibility_DTOConformsToContract(t *testing.T) {
	validateJSON(t, loadSchema(t, "session.visibility.schema.json"), mustMarshal(visibilityResult{}), "visibility")
}

func TestSessionVisibility_OverTheWireConformsToContract(t *testing.T) {
	ctx, logger := logtest.New(t)
	sink := make(visibilitySink, 8)
	ws := NewWSServer(logger, newRegWithStub(logger), WithScreenResender(sink))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Stop(context.Background()) }()
	owner, other := connectWS(t, ws), connectWS(t, ws)
	defer func() { _ = owner.Close(); _ = other.Close() }()
	sid := openSessionOnConn(t, ws, owner, 1)
	if visible := waitVisibility(t, sink); !visible {
		t.Fatal("a new window must start at full cadence")
	}
	for i, visible := range []bool{false, true, true} {
		conn := owner
		if i == 1 {
			conn = other
		}
		sendControl(t, conn, "session.visibility", map[string]any{"sessionId": sid, "visible": visible}, i+2)
		result := resultOf(t, readResponseFor(t, conn, i+2, wantWithin))
		validateJSON(t, loadSchema(t, "session.visibility.schema.json"), result, "session.visibility")
		if string(result) != string(mustMarshal(visibilityResult{Applied: conn == owner})) {
			t.Fatalf("report %d: %s", i, result)
		}
	}
	if waitVisibility(t, sink) || !waitVisibility(t, sink) || len(sink) != 0 {
		t.Fatal("only the subscriber's hide and reveal should reach the helper")
	}
}

func waitVisibility(t *testing.T, sink visibilitySink) bool {
	t.Helper()
	select {
	case visible := <-sink:
		return visible
	case <-time.After(wantWithin):
		t.Fatal("no screen demand reached the screen source")
		return false
	}
}

func TestSocketLossResetsScreenVisibilityAfterRequestCancellation(t *testing.T) {
	ctx, logger := logtest.New(t)
	sink := make(visibilitySink, 4)
	ws := NewWSServer(logger, newRegWithStub(logger), WithScreenResender(sink))
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })

	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws.handleSession(w, r.WithContext(requestCtx))
	}))
	defer server.Close()
	dialer := websocket.Dialer{Subprotocols: []string{tokenProtocol(ws.Token())}}
	conn, _, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	t.Cleanup(func() { forgetInbox(conn) })

	sid := openSessionOnConn(t, ws, conn, 1)
	if !waitVisibility(t, sink) {
		t.Fatal("an attached window must start at full cadence")
	}
	sendControl(t, conn, "session.visibility", map[string]any{"sessionId": sid, "visible": false}, 2)
	result := resultOf(t, readResponseFor(t, conn, 2, wantWithin))
	if string(result) != string(mustMarshal(visibilityResult{Applied: true})) || waitVisibility(t, sink) {
		t.Fatal("the live window did not put the helper in hidden mode")
	}
	cancel()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if !waitVisibility(t, sink) {
		t.Fatal("losing the window must restore full cadence")
	}
}

func TestScreenVisibilityFollowsTheWindowAcrossRealConnections(t *testing.T) {
	stand := newParkingStand(t)
	active := stand.open("local")
	sid := active.SessionID
	first := stand.conn
	assertDemand := func(visible bool) visibilityEvent {
		t.Helper()
		select {
		case event := <-stand.helper.visibilityEvents:
			if event.sid != sid || event.visible != visible || event.err != nil {
				t.Fatalf("screen demand = %+v, want visible=%v for %s", event, visible, sid)
			}
			return event
		case <-time.After(wantWithin):
			t.Fatal("no screen demand received by the helper")
			return visibilityEvent{}
		}
	}
	report := func(conn *websocket.Conn, id int, visible, applied bool) {
		t.Helper()
		sendControl(t, conn, "session.visibility", map[string]any{"sessionId": sid, "visible": visible}, id)
		raw := resultOf(t, readResponseFor(t, conn, id, wantWithin))
		var result visibilityResult
		if err := json.Unmarshal(raw, &result); err != nil || result.Applied != applied {
			t.Fatalf("visibility = %s, want applied=%v: %v", raw, applied, err)
		}
	}

	assertDemand(true)
	report(first, 20, false, true)
	hidden := assertDemand(false)

	second := connectWS(t, stand.ws)
	t.Cleanup(func() { _ = second.Close() })
	stand.conn = second
	stand.restore(active)
	reset := assertDemand(true)
	if reset.revision <= hidden.revision {
		t.Fatal("takeover did not fence the previous visibility report")
	}
	// Re-deliver the request through the real helper connection to simulate
	// one that arrived after the takeover despite passing window admission.
	if err := stand.helper.Client.SetScreenVisible(t.Context(), parkingHostID(sid), false, hidden.revision); err == nil {
		t.Fatal("helper accepted a delayed report from the displaced window")
	}
	report(first, 21, false, false)
	report(second, 22, false, true)
	hidden = assertDemand(false)
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	reset = assertDemand(true)
	if reset.revision <= hidden.revision {
		t.Fatal("socket loss did not revoke the last window's demand")
	}

	stand.conn = connectWS(t, stand.ws)
	t.Cleanup(func() { _ = stand.conn.Close() })
	stand.restore(active)
	assertDemand(true)
	report(stand.conn, 23, true, true)
	assertDemand(true)
	stand.command(active, "printf AFTER_''RECONNECT")
	stand.awaitFrame(active, "AFTER_RECONNECT", "")

	report(stand.conn, 24, false, true)
	assertDemand(false)
	publishFromShell := func(body, marker string) {
		t.Helper()
		dir := t.TempDir()
		const gate = "release"
		path := filepath.Join(dir, gate)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		release, err := root.OpenFile(gate, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = release.Close() }()
		stand.command(active, fmt.Sprintf("read -r _ < %s; %s", shellQuoteForOutputGapTest(path), body))
		if _, err := release.WriteString("go\n"); err != nil {
			t.Fatal(err)
		}
		stand.awaitPublishedFrame(active, marker, "")
	}

	const redraw = "COMPLETED_REDRAW"
	publishFromShell(fmt.Sprintf("printf '\\033[?2026h%s\\033[?2026l\\n'", shellPrintfOctalForOutputGapTest(redraw)), redraw)
	const trailing = "QUIET_FINAL_SCREEN"
	publishFromShell(fmt.Sprintf("printf '%s\\n'", shellPrintfOctalForOutputGapTest(trailing)), trailing)
	const shutdown = "FINAL_SCREEN_BEFORE_EXIT"
	publishFromShell(fmt.Sprintf("printf '%s\\n'; exit", shellPrintfOctalForOutputGapTest(shutdown)), shutdown)
}
