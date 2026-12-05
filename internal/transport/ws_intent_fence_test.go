package transport

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/session"
)

// TestAnUnresolvedIntentReleasesTheInputFence — review ALX-2982 item 1.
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
func TestAnUnresolvedIntentReleasesTheInputFence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source *fakePaneIntentSource
		fails  bool
	}{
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

			// A fresh authenticated prompt is the only thing that can confirm
			// the lane again. A fence left open here is exactly what stops it.
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecyclePromptEvt()))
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
