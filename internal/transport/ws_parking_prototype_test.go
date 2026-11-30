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
	reg     *session.Reg
	publish func(session.ID, uint64, []byte) bool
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
	sess, err := h.reg.Adopt(ctx, cfg, sid, attached)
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

const parkingOutputMarker = "PARKED_OUTPUT"

type parkingStand struct {
	t                 *testing.T
	helper            *parkingHelper
	ws                *WSServer
	conn              *websocket.Conn
	parkedPublication <-chan bool
	nextID            int
}

func newParkingStand(t *testing.T) *parkingStand {
	t.Helper()
	ctx, logger := logtest.New(t)
	h := &parkingHelper{Client: inProcessOutputHelper(t), reg: session.New(logger, nil)}
	ws := newSSHTestServer(logger, h.reg, WithHelperSessionOpener(h), WithScreenResender(h), WithPaneIntentSource(h),
		WithProfileResolver(&fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
			return "parking.test", &ssh.ConnectConfig{User: "test"}, nil
		}}))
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

func (s *parkingStand) park(local openResult) {
	s.t.Helper()
	rx := s.ws.getRx(session.ID(local.SessionID))
	if rx == nil {
		s.t.Fatal("local session has no receive state")
	}
	wconn, state := rx.getSubscriber()
	if wconn == nil || state == nil || !rx.clearSubscriber(wconn) {
		s.t.Fatal("local session has no subscriber to park")
	}
	// Detach the pane's presentation and input admission while leaving
	// the helper attachment and last geometry in place. Ordinary detach
	// resets the session to its no-client size.
	state.remove(session.ID(local.SessionID))
	rx.ring.wake()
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

func TestParkingPrototypeRestoresLocalSessionOverTheWire(t *testing.T) {
	s := newParkingStand(t)
	local := s.open("local")

	// A job started before parking produces output only after the test
	// releases it. The local shell itself can remain at its prompt.
	path := filepath.Join(t.TempDir(), "release-output")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := os.OpenFile(path, os.O_RDWR, 0o600)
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

	s.park(local)
	remote := s.open("ssh")
	// Even a late request with the old id is refused by the real transport.
	for method, params := range map[string]any{
		"session.intent": sessionIntentParams{SessionID: local.SessionID, AccessEpoch: local.AccessEpoch, Kind: "text", Payload: []byte("stale")},
		"resize":         resizeParams{SessionID: local.SessionID, Cols: 100, Rows: 30},
	} {
		s.nextID++
		var envelope struct{ Error *jsonrpcErrorObj }
		raw := jsonrpcCallWithID(t, s.conn, method, params, s.nextID)
		if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Error == nil || envelope.Error.Code != -32602 {
			t.Fatalf("parked %s = %s, want unknown session refusal", method, raw)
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

	if _, err := release.WriteString("go\n"); err != nil {
		t.Fatal(err)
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
	exit := awaitExit(t, s.conn)
	if exit.SessionID != remote.SessionID || exit.Cause != "exited" || exit.Status == nil || *exit.Status != 0 {
		t.Fatalf("remote exit = %+v, want clean exit of %s", exit, remote.SessionID)
	}
	s.restore(local)
	s.awaitFrame(local, parkingOutputMarker, "")
	s.call("resize", resizeParams{SessionID: local.SessionID, Cols: 100, Rows: 30}, &empty)
	s.command(local, "printf '"+shellPrintfOctalForOutputGapTest("LOCAL_RESTORED")+"\\n'")
	s.awaitFrame(local, "LOCAL_RESTORED", "")
	if restored := s.screen(local.SessionID); restored.Cols != 100 || restored.Rows != 30 {
		t.Fatalf("restored local runtime size = %dx%d, want 100x30", restored.Cols, restored.Rows)
	}
	s.call("close", closeParams{SessionID: local.SessionID}, &empty)
}

func TestParkingPrototypeTabCloseEndsBothSessionsTopFirst(t *testing.T) {
	workers := []string{
		"/internal/session.(*realSession).readPump",
		"/internal/session.(*realSession).startWriteLoop.func1",
		"/internal/transport.(*WSServer).monitorExit",
		"/internal/helper/session.(*sessionOwner).run(",
		"/internal/helper/session.(*hostSession).watchExit",
		"/internal/helper/client.(*ackPump).run",
	}
	baseline := parkingWorkerCounts(workers)
	s := newParkingStand(t)
	local := s.open("local")
	s.park(local)
	remote := s.open("ssh")
	waittest.WaitFor(t, "both sessions' workers to be running", func() bool {
		for i, count := range parkingWorkerCounts(workers) {
			if count < baseline[i]+2 {
				return false
			}
		}
		return true
	})

	// This is the prototype's pane close. Close the active subscription,
	// then end the parked session directly without making it active again.
	var empty struct{}
	s.call("close", closeParams{SessionID: remote.SessionID}, &empty)
	remaining, err := s.helper.Sessions(t.Context())
	if err != nil || len(remaining) != 1 || string(remaining[0].HostSessionID.Session) != local.SessionID {
		t.Fatalf("after the first close the helper should hold only local %s: %v, %v", local.SessionID, remaining, err)
	}
	if err := s.helper.reg.EndSession(session.ID(local.SessionID)); err != nil {
		t.Fatal(err)
	}
	remaining, err = s.helper.Sessions(t.Context())
	if err != nil || len(remaining) != 0 || len(s.helper.reg.List()) != 0 {
		t.Fatalf("after tab close: helper inventory %v, coordinator inventory %v, error %v",
			remaining, s.helper.reg.List(), err)
	}
	waittest.WaitFor(t, "both sessions' workers to return to baseline while the stand is still live", func() bool {
		return reflect.DeepEqual(parkingWorkerCounts(workers), baseline)
	})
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
