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
	for _, tc := range []struct {
		name         string
		setup        string
		command      string
		pasteWritten bool
		started      bool
		keepsRunning bool
		wantPrompt   bool
	}{
		{name: "confirmed prompt and zero-byte paste", command: "cd /tmp", wantPrompt: true},
		{name: "focus in flight before submit", setup: "focus", command: "cd /tmp", wantPrompt: true},
		{name: "prompt arrives during focus", setup: "focus-before-prompt", command: "cd /tmp", wantPrompt: true},
		{name: "re-adopted after restart without a fresh prompt", setup: "adopted", command: "cd /tmp"},
		{name: "established before first prompt", setup: "hello", command: "cd /tmp"},
		{name: "first prompt arrives after submit", setup: "late-prompt", command: "cd /tmp"},
		{name: "submit replaces primed attempt", setup: "primed", command: "cd /tmp"},
		{name: "zero-byte multiline paste", command: "cd /tmp\npwd", wantPrompt: true},
		{name: "plain paste written before Enter expires", command: "cd /tmp", pasteWritten: true},
		{name: "multiline paste written before Enter expires", command: "cd /tmp\npwd", pasteWritten: true, keepsRunning: true},
		{name: "started command and expired paste", command: "sleep 600", started: true, keepsRunning: true},
		{name: "started command and expired Enter", command: "sleep 600", started: true, pasteWritten: true, keepsRunning: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &heldFocusExpirySource{
				entered: make(chan struct{}),
				release: make(chan struct{}),
			}
			e, pub, lane, sid := newLifecycleLedgerLane(t, nil, nil, WithPaneIntentSource(source))
			e.ws.AttachBlockRows(session.ID(sid))
			var domain lifecycle.DomainHandle
			var domainErr error
			if tc.setup == "adopted" {
				// A fresh coordinator adopts the helper's surviving identity
				// and resumes at the stored cursor, with no new prompt event.
				domain, domainErr = pub.AdoptDomainWithEpisode(lane, "persisted-domain", 7,
					lifecycle.Capability{1}, lifecycleFence(1), "rec-00000000000000000000000000000001", "T")
			} else {
				domain, domainErr = pub.RequestDomain(lane, nil, "T")
			}
			if domainErr != nil {
				t.Fatal(domainErr)
			}
			seq := uint64(0)
			ingest := func(event lifecycle.Event) {
				t.Helper()
				seq++
				mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, seq, event))
			}
			if tc.setup != "adopted" {
				ingest(lifecycleHelloEvt())
				ackEstablishmentFrom(t, pub, lane, domain, e.conn)
			}
			intentParams := func(kind, payload string) map[string]any {
				return map[string]any{"sessionId": sid, "accessEpoch": 1, "kind": kind, "payload": []byte(payload)}
			}
			submit := func(id int) lifecycle.AttemptID {
				t.Helper()
				result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
					lifecycleSubmitParams(string(domain.Domain), tc.command), id))
				return lifecycle.AttemptID(result.ID)
			}
			switch tc.setup {
			case "adopted", "hello", "late-prompt", "focus-before-prompt":
			default:
				ingest(lifecyclePromptEvt())
			}
			heldFocus := tc.setup == "focus" || tc.setup == "focus-before-prompt"
			if heldFocus {
				if err := e.conn.WriteJSON(map[string]any{
					"jsonrpc": "2.0", "id": 81, "method": "session.intent", "params": intentParams("focus", "in"),
				}); err != nil {
					t.Fatal(err)
				}
				select {
				case <-source.entered:
				case <-time.After(wantWithin):
					t.Fatal("focus did not reach helper")
				}
				if tc.setup == "focus-before-prompt" {
					ingest(lifecyclePromptEvt())
				}
			}
			if tc.setup == "primed" {
				submit(80)
				ingest(lifecyclePromptEvt())
			}
			id := submit(82)
			if tc.setup == "late-prompt" {
				ingest(lifecyclePromptEvt())
			}
			source.setResult(deadlineRefusal())
			if heldFocus {
				close(source.release)
				raw, err := awaitFrame(e.conn, time.Now().Add(wantWithin), isResponseTo(81))
				if err != nil {
					t.Fatalf("waiting for the focus receipt: %v", err)
				}
				assertIntentExpiry(t, raw)
				if att, _ := pub.Attempt(id); att.State != lifecycle.AttemptOpen {
					t.Fatalf("focus refusal settled command %+v", att)
				}
			}
			kind, payload := "paste", tc.command
			if tc.pasteWritten {
				source.setResult(proto.IntentResult{State: "executed", BytesWritten: len(payload)})
				jsonrpcCallWithID(t, e.conn, "session.intent", intentParams(kind, payload), 83)
				source.setResult(deadlineRefusal())
				kind, payload = "key", "enter"
			}
			if tc.started {
				ingest(lifecycleStartEvt(&id, tc.command))
			}
			assertIntentExpiry(t, jsonrpcCallWithID(t, e.conn, "session.intent", intentParams(kind, payload), 84))
			if tc.keepsRunning {
				// Drain the previous intent's deferred settlement on the
				// per-session queue before allowing the shell to complete.
				assertIntentExpiry(t, jsonrpcCallWithID(t, e.conn, "session.intent", intentParams("key", "x"), 85))
				if att, _ := pub.Attempt(id); att.State != lifecycle.AttemptOpen || att.Started != tc.started {
					t.Fatalf("expired input settled a command that could have run: %+v", att)
				}
				if n := closedCount(t, e, session.ID(sid), string(id)); n != 0 {
					t.Fatalf("expired input closed the live block %d times", n)
				}
				if !tc.started {
					ingest(lifecycleStartEvt(&id, tc.command))
				}
				ingest(lifecycleCompleteEvt(id, 0, lifecycleFence(2)))
				readLifecycleWhere(t, e.conn, "the shell completes the original attempt", func(f lifecyclepub.Fact) bool {
					return f.Attempt != nil && f.Attempt.ID == string(id) && f.Attempt.State == lifecyclepub.AttemptCompleted
				})
				return
			}
			if _, err := awaitFrame(e.conn, time.Now().Add(wantWithin), func(msg []byte) bool {
				frame, ok := decodeFrame(msg)
				var closed blockClosedParams
				return ok && frame.ID == nil && frame.Method == "block.closed" &&
					json.Unmarshal(frame.Params, &closed) == nil && closed.EntryID == string(id)
			}); err != nil {
				t.Fatalf("waiting for expired input to close block %s: %v", id, err)
			}
			readLifecycleWhere(t, e.conn, "expired input settles the running command", func(f lifecyclepub.Fact) bool {
				return f.Attempt != nil && f.Attempt.ID == string(id) && f.Attempt.State == lifecyclepub.AttemptUnknown
			})
			snapshot, err := pub.State(lane)
			if err != nil || (snapshot.Lifecycle == lifecycle.LifecyclePromptReady) != tc.wantPrompt {
				t.Fatalf("want restored prompt=%v, got %+v (%v)", tc.wantPrompt, snapshot, err)
			}
		})
	}
}

func deadlineRefusal() proto.IntentResult {
	return proto.IntentResult{State: "refused", Refusal: &proto.IntentRefusal{Cause: "commit_deadline"}}
}

func assertIntentExpiry(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var response struct {
		Result sessionIntentResult `json:"result"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Result.State != "refused" ||
		response.Result.BytesWritten != 0 || response.Result.Refusal == nil || response.Result.Refusal.Cause != "commit_deadline" {
		t.Fatalf("want zero-byte commit deadline refusal: %s (%v)", raw, err)
	}
}

type heldFocusExpirySource struct {
	fakePaneIntentSource
	entered chan struct{}
	release chan struct{}
}

func (s *heldFocusExpirySource) setResult(result proto.IntentResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.result = result
}

func (s *heldFocusExpirySource) Intent(ctx context.Context, sid string, p proto.IntentParams) (proto.IntentResult, error) {
	if p.Kind == "focus" {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return proto.IntentResult{}, ctx.Err()
		}
	}
	return s.fakePaneIntentSource.Intent(ctx, sid, p)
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
