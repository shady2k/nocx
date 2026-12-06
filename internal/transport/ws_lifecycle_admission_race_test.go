package transport

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/session"
)

func TestWithdrawnRunCannotReserveThePrompt(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	e, pub, lane, domain, sid, _ := newLifecycleLedgerEnvWithSetup(t, newLedgerStore(t), func(ws *WSServer) {
		spec := ws.methods["lifecycle.submitAttempt"]
		build := spec.build
		spec.build = func(conn *wsConn, state *connState, responder Responder) handlerFunc {
			handle := build(conn, state, responder)
			return func(ctx context.Context, req jsonrpcRequest) {
				if string(req.ID) == "61" {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return
					}
				}
				handle(ctx, req)
			}
		}
		ws.methods[spec.method] = spec
	})
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 2, lifecyclePromptEvt()))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.ws.RequestRun(ctx, sid, "printf withdrawn")
		done <- err
	}()
	frame := readNotification(t, e.conn, "agent.runRequest", wantWithin)
	var request struct {
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(frame, &request); err != nil || request.RequestID == "" {
		t.Fatalf("run request: %s (%v)", frame, err)
	}
	params := lifecycleSubmitParams(string(domain.Domain), "printf withdrawn")
	params["source"] = "assistant"
	params["requestId"] = request.RequestID
	sendControl(t, e.conn, "lifecycle.submitAttempt", params, 61)
	select {
	case <-entered:
	case <-time.After(wantWithin):
		t.Fatal("submit did not reach its admission barrier")
	}
	cancel()
	readNotification(t, e.conn, "agent.runCancel", wantWithin)
	close(release)

	raw := readResponseFor(t, e.conn, 61, wantWithin)
	var response struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Error == nil {
		t.Fatalf("withdrawn submit was not refused: %s (%v)", raw, err)
	}
	if _, exists := pub.OpenAttempt(domain.Domain); exists {
		t.Fatal("withdrawn submit created an open attempt")
	}
	items, err := e.ws.ListSessionItems(t.Context(), sid, 10)
	if err != nil || len(items.Items) != 0 {
		t.Fatalf("withdrawn submit created a session item: %+v (%v)", items, err)
	}
	decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "printf next"), 62))
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("withdrawn run completed successfully")
		}
	case <-time.After(wantWithin):
		t.Fatal("withdrawn run did not finish")
	}
}

// seedFixtureRun seats a broker request for tests of the admission consumer.
func seedFixtureRun(t *testing.T, ws *WSServer, sid, request string) {
	t.Helper()
	owner, _ := ws.getRx(session.ID(sid)).getSubscriber()
	broker := ws.broker
	broker.mu.Lock()
	defer broker.mu.Unlock()
	broker.pending[request] = &pendingRequest{ch: make(chan resolution, 1), recipients: map[Conn]struct{}{owner: {}}}
	broker.runLeases[request] = &runLease{sid: session.ID(sid)}
	t.Cleanup(func() {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		delete(broker.pending, request)
		broker.forgetRunLeaseLocked(request)
	})
}
