package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/session"
)

func TestExpiredCommandInputSettlesOnlyItsUnstartedAttempt(t *testing.T) {
	for _, kind := range []string{"paste", "key"} {
		t.Run(kind, func(t *testing.T) {
			source := &fakePaneIntentSource{}
			e, pub, lane, domain, sid, _ := newLifecycleLedgerEnvWithStore(t, nil, WithPaneIntentSource(source))
			e.ws.AttachBlockRows(session.ID(sid))
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 2, lifecyclePromptEvt()))
			a := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
				lifecycleSubmitParams(string(domain.Domain), "cd /tmp"), 81))
			intent := func(kind, payload string, id int) {
				t.Helper()
				jsonrpcCallWithID(t, e.conn, "session.intent", map[string]any{
					"sessionId": sid, "accessEpoch": 1, "kind": kind, "payload": []byte(payload),
				}, id)
			}
			setResult := func(result proto.IntentResult) {
				source.mu.Lock()
				defer source.mu.Unlock()
				source.result = result
			}
			refusal := proto.IntentResult{State: "refused", Refusal: &proto.IntentRefusal{Cause: "commit_deadline"}}
			setResult(refusal)
			intent("focus", "in", 82)
			if att, _ := pub.Attempt(lifecycle.AttemptID(a.ID)); att.State != lifecycle.AttemptOpen {
				t.Fatalf("focus refusal settled command %+v", att)
			}
			payload := "cd /tmp"
			if kind == "key" {
				setResult(proto.IntentResult{State: "executed", BytesWritten: 7})
				intent("paste", "cd /tmp", 83)
				setResult(refusal)
				payload = "enter"
			}
			if err := e.conn.WriteJSON(map[string]any{
				"jsonrpc": "2.0", "id": 84, "method": "session.intent",
				"params": map[string]any{"sessionId": sid, "accessEpoch": 1, "kind": kind, "payload": []byte(payload)},
			}); err != nil {
				t.Fatal(err)
			}
			var closed blockClosedParams
			raw := readNotification(t, e.conn, "block.closed", wantWithin)
			if err := json.Unmarshal(raw, &closed); err != nil || closed.EntryID != a.ID {
				t.Fatalf("expired input closed the wrong block: %s (%v)", raw, err)
			}
			readLifecycleWhere(t, e.conn, "expired input settles the running command", func(f lifecyclepub.Fact) bool {
				return f.Attempt != nil && f.Attempt.ID == a.ID && f.Attempt.State == lifecyclepub.AttemptUnknown
			})
		})
	}
}

// TestIntentReceiptsReleaseTheInputFence checks the verdict on every route.
//
// The fence around an input handoff is released with ONE answer: could this
// write have reached the shell. A `delivery_unknown`, an `in_progress` and a
// failed intent call all mean "maybe", so each must still close the fence. The
// defect this holds shut is a counter that never comes back down: the lane then
// never confirms a prompt again, every later withdrawal of an unsent attempt
// waits for a shell fact that cannot arrive, and the next command after a Stop
// hangs for the life of the tab — ALX-2927 coming back through the other door.
//
// The route is the real one: a lifecycle kernel behind the publisher, a real
// socket, `session.intent` answered by a source that says nothing was proved,
// and a withdrawal that has to restore admission for the NEXT submission.
func TestIntentReceiptsReleaseTheInputFence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		source      *fakePaneIntentSource
		fails       bool
		keepsPrompt bool
	}{
		{
			name:        "executed without writing",
			source:      &fakePaneIntentSource{result: proto.IntentResult{State: "executed"}},
			keepsPrompt: true,
		},
		{
			name:   "delivery_unknown",
			source: &fakePaneIntentSource{result: proto.IntentResult{State: "delivery_unknown"}},
		},
		{
			name:   "in_progress",
			source: &fakePaneIntentSource{result: proto.IntentResult{State: "in_progress", RetryAfterMs: 50}},
		},
		{
			name:   "the intent call itself fails",
			source: &fakePaneIntentSource{err: errors.New("websocket closed while typing")},
			fails:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, pub, lane, domain, sid, _ := newLifecycleLedgerEnvWithStore(t, nil, WithPaneIntentSource(tc.source))
			// The shell is at a confirmed prompt: the reservation A takes.
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 2, lifecyclePromptEvt()))

			// Both withdrawals below need a live assistant run to bind, or the
			// accepted submit carries no unsent reservation at all.
			broker := e.ws.broker
			owner, _ := e.ws.getRx(session.ID(sid)).getSubscriber()
			bind := func(reqID string) {
				broker.mu.Lock()
				broker.pending[reqID] = &pendingRequest{recipients: map[Conn]struct{}{owner: {}}}
				broker.runLeases[reqID] = &runLease{sid: session.ID(sid)}
				broker.mu.Unlock()
				t.Cleanup(func() {
					broker.mu.Lock()
					defer broker.mu.Unlock()
					delete(broker.pending, reqID)
					delete(broker.runLeases, reqID)
					delete(broker.runAttempts, reqID)
				})
			}
			const firstRun, secondRun = "fence-run-first", "fence-run-second"
			bind(firstRun)
			bind(secondRun)

			first := lifecycleSubmitParams(string(domain.Domain), "printf first")
			first["source"] = "assistant"
			first["requestId"] = firstRun
			a := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", first, 41))

			// The person is typing when the helper cannot say whether the byte
			// landed — the fence opens around this intent and must shut again.
			raw := jsonrpcCallWithID(t, e.conn, "session.intent", map[string]any{
				"sessionId": sid, "accessEpoch": 1, "kind": "key", "payload": []byte("x"),
			}, 42)
			var answered struct {
				Result json.RawMessage  `json:"result"`
				Error  *jsonrpcErrorObj `json:"error"`
			}
			if err := json.Unmarshal(raw, &answered); err != nil {
				t.Fatalf("decode session.intent response: %v (%s)", err, raw)
			}
			if tc.fails != (answered.Error != nil) {
				t.Fatalf("session.intent error = %+v, want failure %t", answered.Error, tc.fails)
			}

			// A was stopped before it was sent: its reservation is withdrawn.
			// The uncertain input above means the prompt it held is gone, so
			// the lane cannot return to it and waits for the shell.
			abandon := func(id string, callID int) bool {
				t.Helper()
				var response struct {
					Result lifecycleAbandonAttemptResult `json:"result"`
					Error  *jsonrpcErrorObj              `json:"error"`
				}
				if err := json.Unmarshal(jsonrpcCallWithID(t, e.conn, "lifecycle.abandonAttempt", map[string]string{"attemptId": id}, callID), &response); err != nil || response.Error != nil {
					t.Fatalf("lifecycle.abandonAttempt: %v %+v", err, response.Error)
				}
				return response.Result.Abandoned
			}
			if !abandon(a.ID, 43) {
				t.Fatal("the unsent attempt was not withdrawn")
			}

			// Uncertain delivery needs a fresh prompt. The final zero-byte
			// receipt leaves the one the original attempt reserved ready.
			if !tc.keepsPrompt {
				mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecyclePromptEvt()))
			}
			second := lifecycleSubmitParams(string(domain.Domain), "printf second")
			second["source"] = "assistant"
			second["requestId"] = secondRun
			b := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", second, 44))

			// THE CRITERION: the second stop releases admission too. With the
			// leaked counter, B's submit was admitted onto an unconfirmed
			// prompt, so its own withdrawal cannot restore anything and the
			// command after it is refused.
			if !abandon(b.ID, 45) {
				t.Fatal("the second unsent attempt was not withdrawn")
			}
			c := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
				lifecycleSubmitParams(string(domain.Domain), "printf third"), 46))
			if c.ID == "" || c.ID == a.ID || c.ID == b.ID {
				t.Fatalf("the submission after two withdrawals = %+v", c)
			}
		})
	}
}

// The helper writes Enter before answering its RPC. Shell facts can complete
// the command and establish its next prompt while that answer is still held.
func TestDelayedEnterReceiptPreservesTheCompletedShellPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		cycle, ready bool
	}{
		{"completed cycle", "executed", true, true},
		{"priming prompt alone", "executed", false, false},
		{"uncertain delivery", "delivery_unknown", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &heldEnterSource{
				entered: make(chan struct{}), release: make(chan struct{}), result: tc.result,
			}
			e, pub, lane, domain, sid, _ := newLifecycleLedgerEnvWithStore(t, nil, WithPaneIntentSource(source))
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 2, lifecyclePromptEvt()))
			submit := func(request, command string, id int) lifecycleSubmitAttemptResult {
				seedFixtureRun(t, e.ws, sid, request)
				params := lifecycleSubmitParams(string(domain.Domain), command)
				params["source"], params["requestId"] = "assistant", request
				return decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", params, id))
			}
			a := submit("first-run", "printf first", 71)
			intent := func(kind, payload string) map[string]any {
				return map[string]any{"sessionId": sid, "accessEpoch": 1, "kind": kind, "payload": []byte(payload)}
			}
			jsonrpcCallWithID(t, e.conn, "session.intent", intent("paste", "printf first"), 72)
			if err := e.conn.WriteJSON(map[string]any{
				"jsonrpc": "2.0", "id": 73, "method": "session.intent", "params": intent("key", "enter"),
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-source.entered:
			case <-time.After(wantWithin):
				t.Fatal("Enter did not reach the source")
			}
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecyclePromptEvt()))
			if tc.cycle {
				aid := lifecycle.AttemptID(a.ID)
				mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 4, lifecycleStartEvt(&aid, "printf first")))
				mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 5, lifecycleCompleteEvt(aid, 0, lifecycleFence(1))))
				mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 6, lifecyclePromptEvt()))
			}
			close(source.release)
			readResponseFor(t, e.conn, 73, wantWithin)

			b := submit("second-run", "printf second", 74)
			raw := jsonrpcCallWithID(t, e.conn, "lifecycle.abandonAttempt", map[string]string{"attemptId": b.ID}, 75)
			var response struct {
				Result lifecycleAbandonAttemptResult `json:"result"`
			}
			if err := json.Unmarshal(raw, &response); err != nil || !response.Result.Abandoned {
				t.Fatalf("withdraw B: %s (%v)", raw, err)
			}
			closed, ok := pub.Attempt(lifecycle.AttemptID(b.ID))
			if !ok || closed.State != lifecycle.AttemptUnknown || closed.ExitCode != nil {
				t.Fatalf("B settled as %+v", closed)
			}
			next := lifecycleSubmitParams(string(domain.Domain), "printf third")
			raw = jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", next, 76)
			if tc.ready {
				decodeSubmitAttemptResult(t, raw)
			} else {
				var refused struct {
					Error *jsonrpcErrorObj `json:"error"`
				}
				if err := json.Unmarshal(raw, &refused); err != nil || refused.Error == nil {
					t.Fatalf("unproven Enter cycle restored admission: %s (%v)", raw, err)
				}
				mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 7, lifecyclePromptEvt()))
				decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", next, 77))
			}
		})
	}
}

type heldEnterSource struct {
	fakePaneIntentSource
	entered chan struct{}
	release chan struct{}
	result  string
}

func (s *heldEnterSource) Intent(ctx context.Context, _ string, p proto.IntentParams) (proto.IntentResult, error) {
	if p.Kind == "paste" {
		return proto.IntentResult{State: "executed", BytesWritten: len(p.Payload)}, nil
	}
	close(s.entered)
	select {
	case <-s.release:
		if s.result == "executed" {
			return proto.IntentResult{State: s.result, BytesWritten: 1}, nil
		}
		return proto.IntentResult{State: s.result}, nil
	case <-ctx.Done():
		return proto.IntentResult{}, ctx.Err()
	}
}
