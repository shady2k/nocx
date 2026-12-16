package transport

// This throwaway stand asks whether a parked session can keep its own runtime
// while the active session takes pane input and resize, and whether the real
// lifetimes can be restored or ended independently. The remote role uses a
// local shell under a real helper attachment so the experiment can control
// both runtimes without an SSH host or the typed-SSH resolver.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/paneview"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/sessionruntime"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/waittest"
)

type parkingHelper struct {
	*helperclient.Client
	reg              *session.Reg
	publish          func(session.ID, uint64, []byte) bool
	endMu            sync.Mutex
	ends             []session.ID
	beforeEnd        func(session.ID)
	visibilityEvents chan visibilityEvent
}

type parkingAttachment struct {
	*helperclient.AttachedSession
	helper *parkingHelper
	id     session.ID
}

func (a parkingAttachment) EndSession(ctx context.Context) error {
	if a.helper.beforeEnd != nil {
		a.helper.beforeEnd(a.id)
	}
	err := a.AttachedSession.EndSession(ctx)
	a.helper.endMu.Lock()
	defer a.helper.endMu.Unlock()
	a.helper.ends = append(a.helper.ends, a.id)
	return err
}

func (h *parkingHelper) ended() []session.ID {
	h.endMu.Lock()
	defer h.endMu.Unlock()
	return append([]session.ID(nil), h.ends...)
}

func (h *parkingHelper) OpenHosted(ctx context.Context, cfg session.Config, _ string) (HostedSessionOpen, bool, error) {
	entry, err := h.Spawn(ctx, proto.SpawnParams{
		Cwd: "/", Cols: cfg.Cols, Rows: cfg.Rows,
	})
	if err != nil {
		return HostedSessionOpen{}, true, err
	}
	hostID := entry.HostSessionID
	sid := session.ID(hostID.Session)
	attached, err := h.Attach(ctx, proto.AttachParams{
		Subscriber: proto.SubscriberID(session.NewID()),
		Session:    proto.HostSessionID{Generation: proto.GenerationID(hostID.Generation), Session: hostID.Session},
		Offset:     proto.StreamOffset(entry.Window.Base), Fresh: true, RequestWrite: true,
	})
	if err != nil {
		_ = h.CloseSession(ctx, hostID)
		return HostedSessionOpen{}, true, err
	}
	attached.OnScreenFrame(func(revision uint64, doc []byte) { h.publish(sid, revision, doc) })
	sess, err := h.reg.Adopt(ctx, cfg, sid, parkingAttachment{AttachedSession: attached, helper: h, id: sid})
	if err != nil {
		_ = attached.EndSession(ctx)
		return HostedSessionOpen{}, true, err
	}
	return HostedSessionOpen{Session: sess, Host: cfg.Host, Generation: hostID.Generation}, true, nil
}

func parkingHostID(id string) helperclient.HostSessionID {
	// The generation is fixed by the in-process helper fixture.
	return helperclient.HostSessionID{Generation: "output-gap-test", Session: id}
}

func (h *parkingHelper) AccessEpoch(ctx context.Context, id string) (uint64, error) {
	snap, err := h.Snapshot(ctx, parkingHostID(id))
	return snap.AccessEpoch, err
}

func (h *parkingHelper) Intent(ctx context.Context, id string, p proto.IntentParams) (proto.IntentResult, error) {
	hostID := parkingHostID(id)
	p.Session = proto.HostSessionID{Generation: proto.GenerationID(hostID.Generation), Session: hostID.Session}
	return h.Client.Intent(ctx, p)
}

func (h *parkingHelper) ResendScreen(ctx context.Context, id string) error {
	return h.Client.ResendScreen(ctx, parkingHostID(id))
}

type visibilityEvent struct {
	sid      string
	visible  bool
	revision uint64
	err      error
}

func (h *parkingHelper) SetScreenVisible(ctx context.Context, sid string, visible bool, revision uint64) error {
	err := h.Client.SetScreenVisible(ctx, parkingHostID(sid), visible, revision)
	select {
	case h.visibilityEvents <- visibilityEvent{sid: sid, visible: visible, revision: revision, err: err}:
	default:
	}
	return err
}

const parkingOutputMarker = "PARKED_OUTPUT"

type parkingStand struct {
	t                 *testing.T
	helper            *parkingHelper
	ws                *WSServer
	conn              *websocket.Conn
	parkedPublication <-chan bool
	nextID            int
}

func newParkingStand(t *testing.T, beforeEnd ...func(session.ID)) *parkingStand {
	t.Helper()
	return newParkingStandWithSSHPlan(t, nil, beforeEnd...)
}

func newParkingStandWithSSHPlan(t *testing.T, prepare func(context.Context, OpenSpec) (SSHOpenPlan, error), beforeEnd ...func(session.ID)) *parkingStand {
	t.Helper()
	ctx, logger := logtest.New(t)
	h := &parkingHelper{Client: inProcessOutputHelper(t), reg: session.New(logger, nil), visibilityEvents: make(chan visibilityEvent, 16)}
	if len(beforeEnd) > 0 {
		h.beforeEnd = beforeEnd[0]
	}
	ws := newSSHTestServer(logger, h.reg, WithHelperSessionOpener(h), WithScreenResender(h), WithPaneIntentSource(h),
		WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
			return "parking.test", &ssh.ConnectConfig{User: "test"}, nil
		}}))
	if prepare != nil {
		ws.SetSSHOpenPreparer(prepare)
	}
	parkedPublication := make(chan bool, 1)
	h.publish = func(id session.ID, revision uint64, doc []byte) bool {
		published := ws.PublishScreenFrame(id, revision, doc)
		if bytes.Contains(doc, []byte(parkingOutputMarker)) {
			select {
			case parkedPublication <- published:
			default:
			}
		}
		return published
	}
	if err := ws.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	return &parkingStand{t: t, helper: h, ws: ws, conn: conn, parkedPublication: parkedPublication}
}

func (s *parkingStand) call(method string, params, out any) {
	s.t.Helper()
	s.nextID++
	decodeJSONRPCResult(s.t, jsonrpcCallWithID(s.t, s.conn, method, params, s.nextID), out)
}

func (s *parkingStand) open(kind string) openResult {
	s.t.Helper()
	params := map[string]any{"kind": kind, "paneId": helperOpenPane, "cols": 92, "rows": 27}
	if kind == "ssh" {
		params["profileId"] = "parking-prototype"
	}
	var opened openResult
	s.call("open", params, &opened)
	awaitSubscriber(s.t, s.ws, session.ID(opened.SessionID))
	return opened
}

func (s *parkingStand) openOver(local openResult) openResult {
	s.t.Helper()
	var opened openResult
	params := openParams{
		Kind: "ssh", ProfileID: "parking-test", PaneID: helperOpenPane, Cols: 92, Rows: 27,
		Park: &sessionWireRef{SessionID: local.SessionID, InstanceID: local.InstanceID, SessionEpoch: local.SessionEpoch},
	}
	validateJSON(s.t, loadSchema(s.t, "open.params.schema.json"), mustMarshal(params), "hosted open inputs")
	s.call("open", params, &opened)
	awaitSubscriber(s.t, s.ws, session.ID(opened.SessionID))
	return opened
}

func (s *parkingStand) restore(local openResult) {
	s.t.Helper()
	var attached attachResult
	s.call("attach", map[string]any{
		"sessionId": local.SessionID, "instanceId": local.InstanceID, "sessionEpoch": local.SessionEpoch, "offset": 0,
	}, &attached)
	if !attached.Resumed || attached.Reset {
		s.t.Fatalf("attach parked local = %+v", attached)
	}
	awaitSubscriber(s.t, s.ws, session.ID(local.SessionID))
}

func (s *parkingStand) command(active openResult, line string) {
	s.t.Helper()
	for _, intent := range []struct{ kind, payload string }{{"text", line}, {"key", "enter"}} {
		var result sessionIntentResult
		s.call("session.intent", sessionIntentParams{
			SessionID: active.SessionID, AccessEpoch: active.AccessEpoch, Kind: intent.kind, Payload: []byte(intent.payload),
		}, &result)
		if result.State != "executed" || result.BytesWritten == 0 {
			s.t.Fatalf("%s intent for %s: %+v", intent.kind, active.SessionID, result)
		}
	}
}

func (s *parkingStand) awaitFrame(active openResult, marker, forbidden string) {
	s.t.Helper()
	waittest.WaitFor(s.t, "the runtime to ingest "+marker, func() bool {
		return parkingScreenContains(s.screen(active.SessionID), marker)
	})
	// The RPC inbox discards binary frames while it waits for a reply.
	// Ask the runtime for the now-observed revision through the helper.
	if err := s.helper.ResendScreen(s.t.Context(), active.SessionID); err != nil {
		s.t.Fatal(err)
	}
	s.awaitPublishedFrame(active, marker, forbidden)
}

func (s *parkingStand) awaitPublishedFrame(active openResult, marker, forbidden string) {
	s.t.Helper()
	_, err := awaitFrame(s.conn, time.Now().Add(5*time.Second), func(raw []byte) bool {
		frame, err := DecodeFrame(raw)
		if err != nil || frame.MsgType != MsgTypeMetadata {
			return false
		}
		var doc sessionruntime.Frame
		if err := json.Unmarshal(frame.Payload, &doc); err != nil {
			s.t.Fatalf("decode runtime frame: %v", err)
		}
		sid := session.IDFromBytes(frame.SessionID)
		for _, row := range doc.Rows {
			if forbidden != "" && strings.Contains(row.Text, forbidden) {
				s.t.Fatalf("parked output %q reached the pane while active session was %s (frame %s)", forbidden, active.SessionID, sid)
			}
			if strings.Contains(row.Text, marker) {
				if string(sid) != active.SessionID {
					s.t.Fatalf("marker %q arrived under session %s, want %s", marker, sid, active.SessionID)
				}
				return true
			}
		}
		return false
	})
	if err != nil {
		s.t.Fatalf("wait for %s's frame containing %q: %v", active.SessionID, marker, err)
	}
}

func (s *parkingStand) screen(id string) paneview.Frame {
	s.t.Helper()
	frame, err := s.helper.Screen(s.t.Context(), parkingHostID(id))
	if err != nil {
		s.t.Fatalf("read runtime screen for %s: %v", id, err)
	}
	return frame
}

func parkingScreenContains(f paneview.Frame, marker string) bool {
	for row := range f.Lines {
		if strings.Contains(f.Text(row), marker) {
			return true
		}
	}
	return false
}

func TestPaneParkingRestoredExit_OverTheWireConformsToContract(t *testing.T) {
	s := newParkingStand(t)
	local := s.open("local")

	// A job started before parking produces output only after the test
	// releases it. The local shell itself can remain at its prompt.
	dir := t.TempDir()
	const fifo = "release-output"
	path := filepath.Join(dir, fifo)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	release, err := root.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release.Close() })
	s.command(local, fmt.Sprintf("(read -r _ < %s; printf '\\n%s\\n') & printf '%s\\n'",
		shellQuoteForOutputGapTest(path), shellPrintfOctalForOutputGapTest(parkingOutputMarker),
		shellPrintfOctalForOutputGapTest("LOCAL_READY")))
	s.awaitFrame(local, "LOCAL_READY", "")
	beforePark, err := s.helper.Snapshot(t.Context(), parkingHostID(local.SessionID))
	if err != nil {
		t.Fatal(err)
	}

	remote := s.openOver(local)
	s.nextID++
	replacement := jsonrpcCallWithID(t, s.conn, "open", openParams{
		Kind: "local", PaneID: helperOpenPane, Cols: 92, Rows: 27,
	}, s.nextID)
	var refusal struct{ Error *jsonrpcErrorObj }
	if decodeErr := json.Unmarshal(replacement, &refusal); decodeErr != nil || refusal.Error == nil || refusal.Error.Code != -32602 {
		t.Fatalf("open over an occupied pane = %s, want invalid params refusal", replacement)
	}

	// Even a late request with the old id is refused by the real transport.
	for method, params := range map[string]any{
		"session.intent": sessionIntentParams{SessionID: local.SessionID, AccessEpoch: local.AccessEpoch, Kind: "text", Payload: []byte("stale")},
		"resize":         resizeParams{SessionID: local.SessionID, Cols: 100, Rows: 30},
		"attach":         map[string]any{"sessionId": local.SessionID, "instanceId": local.InstanceID, "sessionEpoch": local.SessionEpoch, "offset": 0},
	} {
		s.nextID++
		var envelope struct{ Error *jsonrpcErrorObj }
		raw := jsonrpcCallWithID(t, s.conn, method, params, s.nextID)
		if decodeErr := json.Unmarshal(raw, &envelope); decodeErr != nil || envelope.Error == nil || envelope.Error.Code != -32602 {
			t.Fatalf("parked %s = %s, want unknown session refusal", method, raw)
		}
	}

	var inventory sessionsLiveResult
	s.call("sessions.live", map[string]any{}, &inventory)
	if len(inventory.Sessions) != 2 {
		t.Fatalf("parking lost an inventory entry: %+v", inventory)
	}
	for _, entry := range inventory.Sessions {
		if entry.SessionID == local.SessionID && (entry.PaneID != nil || entry.Attached) {
			t.Fatalf("the parked session still presents a pane: %+v", entry)
		}
		if entry.SessionID == remote.SessionID && (entry.PaneID == nil || *entry.PaneID != helperOpenPane || !entry.Attached) {
			t.Fatalf("the active session is absent from the pane: %+v", entry)
		}
	}

	var empty struct{}
	s.call("resize", resizeParams{SessionID: remote.SessionID, Cols: 110, Rows: 35}, &empty)
	s.command(remote, "printf '"+shellPrintfOctalForOutputGapTest("REMOTE_ONLY")+"\\n'; read -r _")
	s.awaitFrame(remote, "REMOTE_ONLY", parkingOutputMarker)
	remoteBefore := s.screen(remote.SessionID)
	if remoteBefore.Cols != 110 || remoteBefore.Rows != 35 {
		t.Fatalf("remote runtime size = %dx%d, want 110x35", remoteBefore.Cols, remoteBefore.Rows)
	}

	if _, writeErr := release.WriteString("go\n"); writeErr != nil {
		t.Fatal(writeErr)
	}
	waittest.WaitFor(t, "the parked runtime to ingest its background output", func() bool {
		return parkingScreenContains(s.screen(local.SessionID), parkingOutputMarker)
	})
	parked, err := s.helper.Snapshot(t.Context(), parkingHostID(local.SessionID))
	if err != nil {
		t.Fatal(err)
	}
	if parked.Frame.Cols != 92 || parked.Frame.Rows != 27 || parked.InputFence != beforePark.InputFence {
		t.Fatalf("parked runtime changed input or geometry: fence %d (was %d), %dx%d",
			parked.InputFence, beforePark.InputFence, parked.Frame.Cols, parked.Frame.Rows)
	}
	select {
	case published := <-s.parkedPublication:
		if published {
			t.Fatal("the transport published the parked runtime's new frame")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper never offered the parked runtime's frame")
	}
	remoteAfter := s.screen(remote.SessionID)
	if !reflect.DeepEqual(remoteBefore.Lines, remoteAfter.Lines) {
		t.Fatal("the active grid changed while only the parked shell produced output")
	}
	s.awaitFrame(remote, "REMOTE_ONLY", parkingOutputMarker)
	s.command(remote, "resume")
	s.command(remote, "exit 0")
	rawExit := readNotification(t, s.conn, "exit", wantWithin)
	validateJSON(t, loadSchema(t, "exit.schema.json"), rawExit, "restored exit from the real socket")
	var exit exitNotificationParams
	if err := json.Unmarshal(rawExit, &exit); err != nil {
		t.Fatal(err)
	}
	if exit.SessionID != remote.SessionID || exit.Cause != "exited" || exit.Status == nil || *exit.Status != 0 {
		t.Fatalf("remote exit = %+v, want clean exit of %s", exit, remote.SessionID)
	}
	localRef := sessionWireRef{SessionID: local.SessionID, InstanceID: local.InstanceID, SessionEpoch: local.SessionEpoch}
	if exit.Restored == nil || *exit.Restored != localRef {
		t.Fatalf("restored incarnation = %+v, want %+v", exit.Restored, localRef)
	}
	s.restore(local)
	s.awaitPublishedFrame(local, parkingOutputMarker, "")
	if frame := s.screen(local.SessionID); frame.Cols != 92 || frame.Rows != 27 {
		t.Fatalf("restored geometry before resize: %dx%d", frame.Cols, frame.Rows)
	}
	s.call("resize", resizeParams{SessionID: local.SessionID, Cols: 100, Rows: 30}, &empty)
	s.command(local, "printf '"+shellPrintfOctalForOutputGapTest("LOCAL_RESTORED")+"\\n'")
	s.awaitFrame(local, "LOCAL_RESTORED", "")
	if restored := s.screen(local.SessionID); restored.Cols != 100 || restored.Rows != 30 {
		t.Fatalf("restored local runtime size = %dx%d, want 100x30", restored.Cols, restored.Rows)
	}
	s.call("close", closeParams{SessionID: local.SessionID}, &empty)
}

func TestPaneParkingTabCloseEndsBothSessionsTopFirst(t *testing.T) {
	workers := []string{
		"/internal/session.(*realSession).readPump",
		"/internal/session.(*realSession).startWriteLoop.func1",
		"/internal/transport.(*WSServer).monitorExit",
		"/internal/helper/session.(*sessionOwner).run(",
		"/internal/helper/session.(*hostSession).watchExit",
		"/internal/helper/client.(*ackPump).run",
	}
	pumps := []string{"/internal/transport.(*WSServer).ringToConn("}
	baselinePumps := parkingWorkerCounts(pumps)
	baseline := parkingWorkerCounts(workers)
	s := newParkingStand(t)
	local := s.open("local")
	remote := s.openOver(local)
	waittest.WaitFor(t, "both sessions' workers to be running", func() bool {
		for i, count := range parkingWorkerCounts(workers) {
			if count < baseline[i]+2 {
				return false
			}
		}
		return true
	})

	var empty struct{}
	s.call("close", closeParams{SessionID: remote.SessionID}, &empty)
	if got := s.helper.ended(); !reflect.DeepEqual(got, []session.ID{session.ID(remote.SessionID), session.ID(local.SessionID)}) {
		t.Fatalf("helper close order: %v", got)
	}
	remaining, err := s.helper.Sessions(t.Context())
	if err != nil || len(remaining) != 0 || len(s.helper.reg.List()) != 0 {
		t.Fatalf("after tab close: helper inventory %v, coordinator inventory %v, error %v",
			remaining, s.helper.reg.List(), err)
	}
	waittest.WaitFor(t, "both sessions' workers to return to baseline while the stand is still live", func() bool {
		return reflect.DeepEqual(parkingWorkerCounts(workers), baseline) &&
			reflect.DeepEqual(parkingWorkerCounts(pumps), baselinePumps)
	})
}

func TestPaneParkingTabCloseWinsAgainstCleanExit(t *testing.T) {
	ending, release := make(chan struct{}), make(chan struct{})
	var endingOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	s := newParkingStand(t, func(session.ID) {
		endingOnce.Do(func() { close(ending) })
		<-release
	})
	defer unblock()
	local := s.open("local")
	remote := s.openOver(local)
	s.command(remote, "exit 0")
	select {
	case <-ending:
	case <-time.After(wantWithin):
		t.Fatal("the active exit never reached helper teardown")
	}
	s.nextID++
	if err := s.conn.WriteJSON(map[string]any{
		"jsonrpc": "2.0", "id": s.nextID, "method": "close", "params": closeParams{SessionID: remote.SessionID},
	}); err != nil {
		t.Fatal(err)
	}
	waittest.WaitFor(t, "close to fence restoration before helper teardown completes", func() bool {
		s.ws.paneMu.Lock()
		defer s.ws.paneMu.Unlock()
		p := s.ws.parkedPanes[helperOpenPane]
		return p != nil && p.closeDone != nil
	})
	unblock()
	raw := readNotification(t, s.conn, "exit", wantWithin)
	var exit exitNotificationParams
	if err := json.Unmarshal(raw, &exit); err != nil || exit.SessionID != remote.SessionID || exit.Restored != nil {
		t.Fatalf("exit after close began: %s (%v)", raw, err)
	}
	waittest.WaitFor(t, "both sessions to leave the registry", func() bool {
		return len(s.helper.reg.List()) == 0 && len(s.helper.ended()) == 2
	})
	if got := s.helper.ended(); !reflect.DeepEqual(got, []session.ID{session.ID(remote.SessionID), session.ID(local.SessionID)}) {
		t.Fatalf("helper close order: %v", got)
	}
}

func TestPaneParkingRefusesStaleIncarnationBeforeOpening(t *testing.T) {
	s := newParkingStand(t)
	local := s.open("local")
	params := openParams{
		Kind: "ssh", ProfileID: "parking-test", PaneID: helperOpenPane, Cols: 92, Rows: 27,
		Park: &sessionWireRef{SessionID: local.SessionID, InstanceID: local.InstanceID, SessionEpoch: local.SessionEpoch + 1},
	}
	s.nextID++
	raw := jsonrpcCallWithID(t, s.conn, "open", params, s.nextID)
	var reply struct{ Error *jsonrpcErrorObj }
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Error == nil || reply.Error.Code != -32602 {
		t.Fatalf("stale open: %s (%v)", raw, err)
	}
	if live := s.helper.reg.List(); len(live) != 1 || string(live[0].ID()) != local.SessionID {
		t.Fatalf("stale open changed the pane's sessions: %v", live)
	}
	s.command(local, "printf '"+shellPrintfOctalForOutputGapTest("STILL_LOCAL")+"\n'")
	s.awaitFrame(local, "STILL_LOCAL", "")
}

func TestPaneParkingSingleSessionLocalAndSSH(t *testing.T) {
	for _, kind := range []string{"local", "ssh"} {
		t.Run(kind, func(t *testing.T) {
			s := newParkingStand(t)
			active := s.open(kind)
			var empty struct{}
			s.call("resize", resizeParams{SessionID: active.SessionID, Cols: 105, Rows: 30}, &empty)
			s.command(active, "printf '"+shellPrintfOctalForOutputGapTest("ACTIVE_ONLY")+"\n'")
			s.awaitFrame(active, "ACTIVE_ONLY", "")
			if frame := s.screen(active.SessionID); frame.Cols != 105 || frame.Rows != 30 {
				t.Fatalf("ordinary session size: %dx%d", frame.Cols, frame.Rows)
			}
			s.command(active, "exit 0")
			raw := readNotification(t, s.conn, "exit", wantWithin)
			var exit exitNotificationParams
			if err := json.Unmarshal(raw, &exit); err != nil || exit.SessionID != active.SessionID || exit.Restored != nil {
				t.Fatalf("ordinary exit: %s (%v)", raw, err)
			}
			s.ws.paneMu.Lock()
			defer s.ws.paneMu.Unlock()
			if len(s.ws.parkedPanes) != 0 {
				t.Fatal("an ordinary open allocated a pane stack")
			}
		})
	}
}

func parkingWorkerCounts(symbols []string) []int {
	// Count the worker stacks by entry point; a process-wide goroutine count
	// could hide a leak when an unrelated worker happens to finish.
	stack := make([]byte, 64<<10)
	n := runtime.Stack(stack, true)
	for n == len(stack) {
		stack = make([]byte, 2*len(stack))
		n = runtime.Stack(stack, true)
	}
	counts := make([]int, len(symbols))
	for _, goroutine := range strings.Split(string(stack[:n]), "\n\n") {
		for i, symbol := range symbols {
			if strings.Contains(goroutine, symbol) {
				counts[i]++
			}
		}
	}
	return counts
}

func TestTypedSSHPlain_OverTheWireConformsToContract(t *testing.T) {
	s := newParkingStandWithSSHPlan(t, func(_ context.Context, spec OpenSpec) (SSHOpenPlan, error) {
		if spec.TypedOptions == nil || spec.Host != "unmatched" {
			return SSHOpenPlan{}, fmt.Errorf("typed open plan was lost: %+v", spec)
		}
		reason := "no-saved-profile"
		if len(spec.TypedOptions) > 0 {
			reason = "typed-option"
		}
		return SSHOpenPlan{Plain: &proto.PlainSSHLaunch{Alias: spec.Host}, PlainReason: reason}, nil
	})
	local := s.open("local")
	params := map[string]any{
		"kind": "ssh", "paneId": helperOpenPane, "cols": 92, "rows": 27,
		"host": "unmatched", "typedOptions": []string{},
		"park": map[string]any{
			"sessionId": local.SessionID, "instanceId": local.InstanceID, "sessionEpoch": local.SessionEpoch,
		},
	}
	validateJSON(t, loadSchema(t, "open.params.schema.json"), mustMarshal(params), "typed SSH open params")
	long := make([]string, 70)
	for i := range long {
		long[i] = "-t"
	}
	long[len(long)-1] = "-oUnsupported=" + strings.Repeat("a", 5000)
	for _, row := range []struct {
		want    string
		options []string
	}{
		{"local-integration-required", []string{}},
		{"no-saved-profile", []string{}},
		{"typed-option", long},
	} {
		want := row.want
		params["typedOptions"] = row.options
		validateJSON(t, loadSchema(t, "open.params.schema.json"), mustMarshal(params), "typed SSH option list")
		if want == "no-saved-profile" {
			s.ws.RegisterIntegration(session.ID(local.SessionID), "/bin/bash", IntegrationIntegrated, ssh.ReasonNone, "")
		}
		s.nextID++
		raw := jsonrpcCallWithID(t, s.conn, "open", params, s.nextID)
		var envelope struct {
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		validateJSON(t, loadSchema(t, "open.typedPlain.schema.json"), envelope.Error, "typed SSH plain answer")
		var refusal struct {
			Data typedSSHPlainData `json:"data"`
		}
		if err := json.Unmarshal(envelope.Error, &refusal); err != nil || refusal.Data.Reason != want {
			t.Fatalf("plain SSH answer = %s (%v), want %q", envelope.Error, err, want)
		}
	}
	s.command(local, "printf 'local prompt was kept\\n'")
}

func TestPaneParkingQuietSwapStillRestoresLocalOnExit(t *testing.T) {
	for _, path := range []string{"attached winner", "winner exits before attach", "cancelled original open"} {
		t.Run(path, func(t *testing.T) { checkParkingQuietSwapExit(t, path) })
	}
}

func checkParkingQuietSwapExit(t *testing.T, path string) {
	s := newParkingStand(t)
	local := s.open("local")
	shown := s.openOver(local)

	hosted, selected, err := s.helper.OpenHosted(t.Context(), session.Config{
		Kind: session.KindRemote, Host: "parking.test", PaneID: helperOpenPane, Cols: 92, Rows: 27,
	}, "")
	if err != nil || !selected {
		t.Fatalf("spawn the open order's candidate: %v", err)
	}
	const connectionID = "parking-swap"
	const generation = 1
	s.ws.paneMu.Lock()
	record := s.ws.paneRecords[helperOpenPane]
	record.connectionID, record.bindingGeneration = connectionID, generation
	s.ws.paneMu.Unlock()
	if swapErr := s.ws.AdoptSwappedShell(PaneShellSwap{
		PaneID: helperOpenPane, Shown: session.ID(shown.SessionID), Hosted: hosted,
		ConnectionID: connectionID, BindingGeneration: generation,
		Commit: func(store func() error) (func(), bool, error) {
			return func() {}, true, store()
		},
	}); swapErr != nil {
		t.Fatalf("switch the visible remote shell to the candidate: %v", swapErr)
	}
	var inventory sessionsLiveResult
	s.call("sessions.live", map[string]any{}, &inventory)
	var foreground []string
	for _, entry := range inventory.Sessions {
		if entry.PaneID != nil && *entry.PaneID == helperOpenPane {
			foreground = append(foreground, entry.SessionID)
		}
	}
	if !reflect.DeepEqual(foreground, []string{string(hosted.Session.ID())}) {
		t.Fatalf("quiet swap foreground = %v, want only the winner %s", foreground, hosted.Session.ID())
	}
	known, err := s.ws.registry.Get(session.ID(shown.SessionID))
	if err != nil {
		t.Fatal(err)
	}
	if endErr := s.ws.endPaneSession(known); endErr != nil {
		t.Fatal(endErr)
	}

	active := refOf(hosted.Session)
	candidate := openResult{
		SessionID: string(active.ID), InstanceID: string(active.Identity.InstanceID), SessionEpoch: active.Identity.Epoch,
	}
	switch path {
	case "winner exits before attach":
		if _, writeErr := hosted.Session.Write([]byte("exit 0\r")); writeErr != nil {
			t.Fatal(writeErr)
		}
		s.awaitLocalForeground(local, candidate.SessionID)
		return
	case "cancelled original open":
		var empty struct{}
		s.call("close", closeParams{SessionID: shown.SessionID, RestoreLocal: true}, &empty)
		s.awaitLocalForeground(local, candidate.SessionID)
		return
	}
	s.restore(candidate)
	candidate.AccessEpoch, err = s.helper.AccessEpoch(t.Context(), candidate.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	s.command(candidate, "exit")
	var clean exitNotificationParams
	_, err = awaitFrame(s.conn, time.Now().Add(wantWithin), func(raw []byte) bool {
		var frame struct {
			Method string                 `json:"method"`
			Params exitNotificationParams `json:"params"`
		}
		if decodeErr := json.Unmarshal(raw, &frame); decodeErr == nil && frame.Method == "exit" &&
			frame.Params.SessionID == candidate.SessionID {
			clean = frame.Params
			return true
		}
		return false
	})
	if err != nil {
		t.Fatalf("wait for the candidate to exit: %v", err)
	}
	want := sessionWireRef{SessionID: local.SessionID, InstanceID: local.InstanceID, SessionEpoch: local.SessionEpoch}
	if clean.Cause != "exited" || clean.Restored == nil || *clean.Restored != want {
		t.Fatalf("candidate exit = %+v; want restoration of %+v", clean, want)
	}
	s.restore(local)
}

func TestPaneParkingAfterLocalSocketReconnect(t *testing.T) {
	s := newParkingStandWithSSHPlan(t, func(_ context.Context, spec OpenSpec) (SSHOpenPlan, error) {
		if spec.Host != "parking.test" || spec.TypedOptions == nil {
			return SSHOpenPlan{}, fmt.Errorf("received the wrong typed SSH plan: %+v", spec)
		}
		return SSHOpenPlan{Host: spec.Host, Config: &ssh.ConnectConfig{User: "test"}}, nil
	})
	local := s.open("local")
	s.ws.RegisterIntegration(session.ID(local.SessionID), "/bin/bash", IntegrationIntegrated, ssh.ReasonNone, "")
	_ = s.conn.Close()
	waittest.WaitFor(t, "the original pane connection to be unbound", func() bool {
		s.ws.paneMu.Lock()
		defer s.ws.paneMu.Unlock()
		return s.ws.paneRecords[helperOpenPane] == nil
	})
	s.conn = connectWS(t, s.ws)
	t.Cleanup(func() { _ = s.conn.Close() })
	s.restore(local)
	var remote openResult
	s.call("open", map[string]any{
		"kind": "ssh", "host": "parking.test", "typedOptions": []string{},
		"paneId": helperOpenPane, "cols": 92, "rows": 27,
		"park": sessionWireRef{SessionID: local.SessionID, InstanceID: local.InstanceID, SessionEpoch: local.SessionEpoch},
	}, &remote)
	awaitSubscriber(t, s.ws, session.ID(remote.SessionID))
	s.command(remote, "printf '"+shellPrintfOctalForOutputGapTest("AFTER_RECONNECT")+"\n'")
	s.awaitFrame(remote, "AFTER_RECONNECT", "")
}

func (s *parkingStand) awaitLocalForeground(local openResult, remoteID string) {
	s.t.Helper()
	waittest.WaitFor(s.t, "sessions.live to name the restored local shell as the foreground session", func() bool {
		var inventory sessionsLiveResult
		s.call("sessions.live", map[string]any{}, &inventory)
		for _, entry := range inventory.Sessions {
			if entry.SessionID == remoteID {
				return false
			}
		}
		for _, entry := range inventory.Sessions {
			if entry.SessionID == local.SessionID {
				return entry.PaneID != nil && *entry.PaneID == helperOpenPane &&
					entry.InstanceID == local.InstanceID && entry.SessionEpoch == local.SessionEpoch
			}
		}
		return false
	})
	s.restore(local)
	s.command(local, "printf '"+shellPrintfOctalForOutputGapTest("RESTORED_LOCAL")+"\n'")
	s.awaitFrame(local, "RESTORED_LOCAL", "")
}

func TestPaneParkingExitWhileSocketIsDownLeavesLocalForeground(t *testing.T) {
	s := newParkingStand(t)
	local := s.open("local")
	remote := s.openOver(local)
	rx := s.ws.getRx(session.ID(remote.SessionID))
	sess, err := s.ws.registry.Get(session.ID(remote.SessionID))
	if err != nil {
		t.Fatal(err)
	}
	_ = s.conn.Close()
	waittest.WaitFor(t, "the disconnected remote subscriber to be removed", func() bool {
		conn, _ := rx.getSubscriber()
		return conn == nil
	})
	if _, err := sess.Write([]byte("exit 0\r")); err != nil {
		t.Fatal(err)
	}
	<-sess.Done()
	s.conn = connectWS(t, s.ws)
	t.Cleanup(func() { _ = s.conn.Close() })
	s.awaitLocalForeground(local, remote.SessionID)
}

func TestPaneParkingCancelBeforeOrAfterAnswerAdmission(t *testing.T) {
	for _, step := range []string{"before-register", "before-socket-check"} {
		t.Run(step, func(t *testing.T) {
			s := newParkingStand(t)
			steps := newOpenSteps()
			var armed atomic.Bool
			s.ws.openStep = func(name string) {
				if armed.Load() {
					steps.step(name)
				}
			}
			local := s.open("local")
			hold := steps.holdAt(step)
			release := sync.OnceFunc(func() { close(hold) })
			defer release()
			armed.Store(true)
			s.nextID++
			openID := s.nextID
			openOverTheWire(t, s.conn, openID, map[string]any{
				"kind": "ssh", "profileId": "parking-test", "paneId": helperOpenPane, "cols": 92, "rows": 27,
				"park": sessionWireRef{SessionID: local.SessionID, InstanceID: local.InstanceID, SessionEpoch: local.SessionEpoch},
			})
			steps.wait(t, step)
			var empty struct{}
			// The client has not read the open answer. The cancellation reply
			// is the fence that proves the server processed the request.
			s.call("rpc.cancel", map[string]any{"id": openID}, &empty)
			release()
			steps.wait(t, "done")
			if step == "before-register" {
				s.command(local, "printf '"+shellPrintfOctalForOutputGapTest("LOCAL_UNPARKED")+"\n'")
				s.awaitFrame(local, "LOCAL_UNPARKED", "")
				return
			}

			remote := readAnswer(t, s.conn, openID)
			params := closeParams{SessionID: remote.SessionID, RestoreLocal: true}
			validateJSON(t, loadSchema(t, "close.params.schema.json"), mustMarshal(params), "cancel an accepted parked open")
			s.call("close", params, &empty)
			raw := readNotification(t, s.conn, "exit", wantWithin)
			validateJSON(t, loadSchema(t, "exit.schema.json"), raw, "cancelled parked open exit")
			var exit exitNotificationParams
			if err := json.Unmarshal(raw, &exit); err != nil || exit.SessionID != remote.SessionID ||
				exit.Restored == nil || exit.Restored.SessionID != local.SessionID {
				t.Fatalf("cancelled parked open exit = %s (%v)", raw, err)
			}
			s.awaitLocalForeground(local, remote.SessionID)
		})
	}
}
