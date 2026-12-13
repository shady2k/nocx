package transport

// How far an answer reaches (nocx-ki305, design "The prompt grows six
// answers"): agent.approve carries a scope, and the BACKEND is what applies
// it. "once" is today's behaviour and writes nothing anywhere; "session"
// writes the run's session's overlay; "always" writes ONE row of the global
// matrix through the store. Egress keeps two answers, once only.
//
// Every assertion here is over the REAL socket against the REAL stores: the
// point of the change is that the renderer never edits the matrix, so a test
// that reached into the handler and called the applier would prove the one
// thing that is not in question.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/harness/fakeagent/protocol"
	"github.com/shady2k/nocx/internal/session"
)

// scopeHarness is a run suspended on a policy ask in a KNOWN session, over a
// global policy every row of which asks — the state a person is in when the
// six answers are drawn. The session id is the fact the "session" scope is
// about, so the harness carries it rather than deriving it later.
type scopeHarness struct {
	*askHarness
	policy assistant.GlobalPolicy
	sid    string
	runID  int64
	// entryID is the TURN's own ledger entry — the one agent.ask answered
	// with, and the one every notification about this turn must be routed
	// by. Kept because a test that wants to check routing cannot rebuild it
	// afterwards: the proposal has an entry of its own, and the whole class
	// of defect here is the two being confused.
	entryID  string
	asked    agentApprovalRequested
	rawAsked json.RawMessage
}

// suspendedRun exercises the real non-command policy gate.
func suspendedRun(t *testing.T, policy assistant.GlobalPolicy) *scopeHarness {
	t.Helper()
	return suspendedRunWith(t, policy, approvalToolScript("session.read", map[string]any{}))
}

// A declined tool exchange is a valid model answer even when MCP marks it as
// an error. Observe that exchange explicitly, without treating cancellation as
// a successful tool result in the shared fixture.
func suspendedDeclinableRun(t *testing.T, policy assistant.GlobalPolicy) *scopeHarness {
	t.Helper()
	script := approvalToolScript("session.read", map[string]any{})
	script.ResultFile = filepath.Join(t.TempDir(), "declined-exchange")
	script.Steps[0].ResultFile = script.ResultFile
	return suspendedRunWith(t, policy, script)
}

func suspendedNonCommandRun(t *testing.T, policy assistant.GlobalPolicy) *scopeHarness {
	t.Helper()
	return suspendedRun(t, policy)
}

func suspendedUnshowableRun(t *testing.T, policy assistant.GlobalPolicy) *scopeHarness {
	t.Helper()
	return suspendedRunWith(t, policy, approvalToolScript("session.run", map[string]any{"command": "echo 'unterminated"}))
}

// The invocation is converted back to model input; classification and the
// proposal binding are produced only by the real kernel.
func suspendedCommandRun(t *testing.T, policy assistant.GlobalPolicy, invocation content.Invocation) *scopeHarness {
	t.Helper()
	commands := make([]string, len(invocation.Commands))
	for i, command := range invocation.Commands {
		commands[i] = strings.Join(command, " ")
	}
	return suspendedRunWith(t, policy, approvalToolScript("session.run", map[string]any{"command": strings.Join(commands, "; ")}))
}

func suspendedEgressRun(t *testing.T, policy assistant.GlobalPolicy) *scopeHarness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(path, []byte("api key: sk-proj-abcdefghijklmnopqrstuvwx"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The result must reach the egress gate, not stop at the policy gate first.
	permit := policy.Policy()
	permit.Observe.Decision = content.DecisionPermit
	permit.Observe.Scopes = nil
	h := suspendedRunWith(t, egressPolicy{GlobalPolicy: policy, policy: permit}, approvalToolScript("files.read", map[string]any{"path": path}))
	h.policy = policy
	return h
}

type egressPolicy struct {
	assistant.GlobalPolicy
	policy content.EffectPolicy
}

func (p egressPolicy) Policy() content.EffectPolicy { return p.policy }

func approvalToolScript(name string, args map[string]any) protocol.Script {
	return protocol.Script{Steps: []protocol.Step{
		{Kind: protocol.StepTool, Name: name, Arguments: args},
		{Kind: protocol.StepAnswer, Text: "done"},
		{Kind: protocol.StepEnd, Model: "test-model"},
	}}
}

func suspendedRunWith(t *testing.T, policy assistant.GlobalPolicy, script protocol.Script) *scopeHarness {
	t.Helper()
	h := newAskHarnessWithOpts(t, script, WithAgentPolicy(policy), WithScreenCaptureSource(&recordingScreenCapture{body: screenCaptureBody(t, 12, "fixture screen")}))
	sid := openLocalSession(t, h.conn)
	res, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "ask-1", "sessionId": sid, "question": "please read it", "cwd": "/repo",
	}, 1)
	if errObj != nil {
		t.Fatalf("ask: %+v", errObj)
	}
	raw := readNotification(t, h.conn, "agent.approvalRequested", 5*time.Second)
	var asked agentApprovalRequested
	if err := json.Unmarshal(raw, &asked); err != nil {
		t.Fatalf("approvalRequested: %v", err)
	}
	return &scopeHarness{askHarness: h, policy: policy, sid: sid, runID: res.RunID, entryID: res.EntryID, asked: asked, rawAsked: raw}
}

// answer is the renderer's literal payload for this run's proposal.
func (s *scopeHarness) answer(approved bool, scope string) map[string]any {
	return map[string]any{
		"runId": s.asked.RunID, "attempt": s.asked.Attempt, "tool": s.asked.Tool,
		"callId": s.asked.CallID, "argHash": s.asked.ArgHash, "approved": approved, "scope": scope,
	}
}

// approve answers yes and fails the test on an error response.
func (s *scopeHarness) approve(t *testing.T, scope string) approvalWireResult {
	t.Helper()
	got, errObj := approveOverWire(t, s.conn, s.answer(true, scope), 2)
	if errObj != nil {
		t.Fatalf("agent.approve scope %q: %+v", scope, errObj)
	}
	return got
}

// deny answers no. The decline no longer terminalizes (nocx-uvac6.1): the
// refusal becomes the call's result, the run resumes, and the response names
// the run as streaming — there is no runState notification preceding it.
func (s *scopeHarness) deny(t *testing.T, scope string) approvalWireResult {
	t.Helper()
	got, errObj := approveOverWire(t, s.conn, s.answer(false, scope), 2)
	if errObj != nil {
		t.Fatalf("agent.approve deny scope %q: %+v", scope, errObj)
	}
	return got
}

// overlay is what this run's session has been told, read off the server's own
// store rather than a copy the test kept.
func (s *scopeHarness) overlay() content.SessionOverrides {
	return s.ws.sessionPolicy.For(session.ID(s.sid))
}

// failingPolicyStore is a GlobalPolicy whose SetPolicy always refuses — the
// store problem the person must not pay for (AGENTS.md: for every external
// call, a test where that call fails). Its Policy() is the all-ask matrix, so
// the run reaching the ask at all is the same as with a real store.
type failingPolicyStore struct{ err error }

func (f failingPolicyStore) Policy() content.EffectPolicy {
	ask := content.EffectRow{Decision: content.DecisionAsk}
	return content.EffectPolicy{
		Observe: ask, MutateReversible: ask, MutateDestructive: ask,
		PrivilegeChange: ask, Disclose: ask, CrossBoundary: ask, Delegate: ask,
	}
}

func (f failingPolicyStore) SetPolicy(content.EffectPolicy) error { return f.err }

func (f failingPolicyStore) SetRowDecision(content.Effect, content.Decision) error { return f.err }

func (f failingPolicyStore) SetRule(content.InvocationRule) (content.InvocationRule, error) {
	return content.InvocationRule{}, f.err
}

func (f failingPolicyStore) ForgetRule(string) (bool, error) { return false, f.err }

// ── "once": exactly today's behaviour ─────────────────────────────────────

// TestAgentApprove_ScopeOnce_WritesNothing: the default answer is not a
// standing one. Asserted by reading BOTH stores — a test that only checked
// that nothing crashed would pass against an implementation that wrote to
// either.
func TestAgentApprove_ScopeOnce_WritesNothing(t *testing.T) {
	h := suspendedRun(t, askPolicyStore(t))

	if got := h.approve(t, "once"); got.State != string(content.RunStreaming) {
		t.Fatalf("approve state = %q, want streaming", got.State)
	}

	if got := h.overlay(); len(got.Decisions) != 0 || len(got.Rules) != 0 {
		t.Fatalf("session overlay = %+v, want empty — once writes nothing", got)
	}
	if d := h.policy.Policy().DecisionFor(content.EffectObserve); d != content.DecisionAsk {
		t.Fatalf("global policy observe = %q, want the untouched ask", d)
	}
}

// ── "session": one session's overlay, and no other's ──────────────────────

func TestAgentApprove_ScopeSession_PermitsTheEffectForThatSessionOnly(t *testing.T) {
	h := suspendedRun(t, askPolicyStore(t))

	h.approve(t, "session")

	if got := h.overlay().Decisions[content.EffectObserve]; got != content.DecisionPermit {
		t.Fatalf("this session's observe = %q, want permit", got)
	}
	if _, ok := h.ws.sessionPolicy.For(session.ID("some-other")).Decisions[content.EffectObserve]; ok {
		t.Fatal("another session inherited the answer")
	}
	// A session answer is not a standing one.
	if d := h.policy.Policy().DecisionFor(content.EffectObserve); d != content.DecisionAsk {
		t.Fatalf("global policy observe = %q, want the untouched ask", d)
	}
}

func TestAgentApprove_ScopeSession_DenyRefusesTheEffectForThatSession(t *testing.T) {
	h := suspendedRun(t, askPolicyStore(t))

	h.deny(t, "session")

	if got := h.overlay().Decisions[content.EffectObserve]; got != content.DecisionRefuse {
		t.Fatalf("this session's observe = %q, want refuse", got)
	}
	if d := h.policy.Policy().DecisionFor(content.EffectObserve); d != content.DecisionAsk {
		t.Fatalf("global policy observe = %q, want the untouched ask", d)
	}
}

func TestAgentApprove_CommandLiteralWildcardIsNotSavedAsStandingRule(t *testing.T) {
	invocation := content.Invocation{
		Commands: [][]string{{"rm", "*"}},
		Parsed:   true,
	}
	differentInvocation := content.Invocation{
		Commands: [][]string{{"rm", "/etc"}},
		Parsed:   true,
	}

	for _, scope := range []string{"session", "always"} {
		t.Run(scope, func(t *testing.T) {
			h := suspendedCommandRun(t, askPolicyStore(t), invocation)
			got := h.approve(t, scope)
			if !strings.Contains(got.Warning, `the token "*"`) {
				t.Fatalf("warning = %q, want the person's literal token", got.Warning)
			}
			if !strings.Contains(got.Warning, "saved exactly as shown") ||
				!strings.Contains(got.Warning, "cover more than the command you were shown") {
				t.Fatalf("warning = %q, want the exact-command reason", got.Warning)
			}

			overlaid := content.ResolvePolicy(h.policy.Policy(), nil, h.overlay())
			if got := overlaid.DecisionForInvocation(content.EffectObserve, differentInvocation); got != content.DecisionAsk {
				t.Fatalf("different invocation decision = %q, want ask", got)
			}
			if len(h.overlay().Rules) != 0 {
				t.Fatalf("session rules = %+v, want none", h.overlay().Rules)
			}
			if len(h.policy.Policy().Rules) != 0 {
				t.Fatalf("global rules = %+v, want none", h.policy.Policy().Rules)
			}
		})
	}
}

func TestAgentApprove_ScopeAlways_CompoundInvocationIsNotSavedAsStandingRule(t *testing.T) {
	h := suspendedCommandRun(t, askPolicyStore(t), content.Invocation{
		Commands: [][]string{{"df", "-h"}, {"rm", "-rf", "/"}},
		Parsed:   true,
	})

	got := h.approve(t, "always")
	if !strings.Contains(got.Warning, "more than one command") {
		t.Fatalf("warning = %q, want the compound-invocation refusal reason", got.Warning)
	}
	if len(h.overlay().Rules) != 0 {
		t.Fatalf("session rules = %+v, want none", h.overlay().Rules)
	}
	if len(h.policy.Policy().Rules) != 0 {
		t.Fatalf("global rules = %+v, want none", h.policy.Policy().Rules)
	}
}

func TestAgentApprovalRequested_NonCommandOffersEffectStandingAnswer(t *testing.T) {
	h := suspendedNonCommandRun(t, askPolicyStore(t))

	if !h.asked.Standing.Available || h.asked.Standing.Rule != "" || h.asked.Standing.Code != "" {
		t.Fatalf("standing offer = %+v, want available effect standing with no backend vocabulary", h.asked.Standing)
	}
	if got := h.approve(t, "always"); got.Warning != "" {
		t.Fatalf("warning = %q, want none — the effect-row standing answer was saved", got.Warning)
	}
	if got := h.policy.Policy().DecisionFor(content.EffectObserve); got != content.DecisionPermit {
		t.Fatalf("observe = %q, want permit from the non-command standing answer", got)
	}
}

func TestAgentApprove_RunWithUnshowableInvocationStillRejectsStandingAnswer(t *testing.T) {
	h := suspendedUnshowableRun(t, askPolicyStore(t))

	if h.asked.Standing.Available || h.asked.Standing.Code != content.StandingRefusalNoInvocation {
		t.Fatalf("standing offer = %+v, want the canonical-invocation refusal", h.asked.Standing)
	}
	got := h.approve(t, "always")
	if !strings.Contains(got.Warning, "could not be parsed safely") {
		t.Fatalf("warning = %q, want the same canonical-invocation refusal", got.Warning)
	}
	if got := h.policy.Policy().DecisionFor(content.EffectObserve); got != content.DecisionAsk {
		t.Fatalf("observe = %q, want ask — unshowable run must not write an effect-row rule", got)
	}
}

func TestAgentApprovalRequested_StandingOfferOmitsUnshowableInvocations(t *testing.T) {
	tests := []struct {
		name string
		inv  content.Invocation
		code string
	}{
		{
			// A wrapper that still REACHES the question, which the interactive
			// sudo that used to stand here no longer does: it is refused before
			// the person is asked anything (TestAgentAsk_InteractiveSudoIsRefused
			// below pins that on the same socket). `timeout` is reported as an
			// indirect wrapper by the very parse the offer reads, so the answer
			// still has to be taken away on a call the person is looking at.
			name: "program wrapper",
			inv:  content.Invocation{Commands: [][]string{{"timeout", "5", "df", "-h"}}, Parsed: true, Disqualified: true},
			code: content.StandingRefusalIndirectWrapper,
		},
		{
			name: "compound command",
			inv:  content.Invocation{Commands: [][]string{{"df", "-h"}, {"rm", "-rf", "/"}}, Parsed: true, Disqualified: true},
			code: content.StandingRefusalNoInvocation,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := suspendedCommandRun(t, askPolicyStore(t), test.inv)
			if h.asked.Standing.Available || h.asked.Standing.Rule != "" {
				t.Fatalf("standing offer = %+v, want no standing control", h.asked.Standing)
			}
			// The wire carries the code; `reason` is the backend's log line and
			// is deliberately not sent (nocx-0mvpy.10).
			if h.asked.Standing.Code != test.code {
				t.Fatalf("standing code = %q, want %q", h.asked.Standing.Code, test.code)
			}
		})
	}
}

// TestAgentAsk_InteractiveSudoIsRefusedBeforeThePersonIsAsked (nocx-lavcs) is
// the other half of the offer assertion above: `sudo df -h` is recognized as a
// command an agent cannot carry, so the refusal is the call's OWN result — the
// turn carries on — and nothing reaches the renderer and no approval question
// is raised. Before the refusal existed this exact invocation stopped at the
// approval gate; that it no longer does is the change, so it is asserted on the
// real socket rather than by reading the kernel's chain.
func TestAgentAsk_InteractiveSudoIsRefusedBeforeThePersonIsAsked(t *testing.T) {
	// The refusal is a tool RESULT carrying an error, so the step's own file is
	// the one the fixture writes it to; the script-wide file skips error
	// results by design.
	resultPath := filepath.Join(t.TempDir(), "sudo-refusal")
	script := protocol.Script{
		ResultFile: resultPath,
		Steps: []protocol.Step{
			{Kind: protocol.StepTool, Name: "session.run", Arguments: map[string]any{"command": "sudo df -h"}, ResultFile: resultPath},
			{Kind: protocol.StepAnswer, Text: "The command was refused."},
			{Kind: protocol.StepEnd, Model: "test-model"},
		},
	}
	h := newAskHarnessWithOpts(t, script, WithAgentPolicy(askPolicyStore(t)))
	sid := openLocalSession(t, h.conn)
	if _, rpcErr := askOverWire(t, h.conn, map[string]any{
		"askId": "sudo-refusal", "sessionId": sid, "question": "check the disk", "cwd": "/repo",
	}, 2); rpcErr != nil {
		t.Fatalf("ask: %+v", rpcErr)
	}
	raw := readNotification(t, h.conn, "agent.runState", 15*time.Second)
	var state agentRunState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("runState: %v", err)
	}
	if state.State != "completed" || state.Error != "" {
		t.Fatalf("run state = %+v, want a completed turn — the refusal is the call's result", state)
	}
	if got := h.toolResult(); !strings.Contains(got, "sudo stops at a password prompt") || !strings.Contains(got, "sudo -n") {
		t.Fatalf("call result = %q, want the password-prompt refusal naming sudo -n", got)
	}
	if _, asked := inboxOf(h.conn).take(isNotification("agent.approvalRequested")); asked {
		t.Fatal("an interactive sudo raised an approval request")
	}
	if _, ran := inboxOf(h.conn).take(isNotification("agent.runRequest")); ran {
		t.Fatal("an interactive sudo reached the renderer as a command to run")
	}
}

// ── "always": ONE row of the matrix ───────────────────────────────────────

func TestAgentApprove_ScopeAlways_WritesTheRowIntoTheGlobalPolicy(t *testing.T) {
	h := suspendedRun(t, askPolicyStore(t))

	if got := h.approve(t, "always"); got.Warning != "" {
		t.Fatalf("warning = %q, want none — the write succeeded", got.Warning)
	}

	if d := h.policy.Policy().DecisionFor(content.EffectObserve); d != content.DecisionPermit {
		t.Fatalf("observe = %q, want permit", d)
	}
	// One row, not the matrix.
	for _, e := range []content.Effect{
		content.EffectMutateReversible, content.EffectMutateDestructive,
		content.EffectPrivilegeChange, content.EffectDisclose,
		content.EffectCrossBoundary, content.EffectDelegate,
	} {
		if d := h.policy.Policy().DecisionFor(e); d != content.DecisionAsk {
			t.Fatalf("%s = %q, want the untouched ask", e, d)
		}
	}
	// And a standing answer is not a session one: nothing was written to the
	// overlay that would die with the session.
	if got := h.overlay(); len(got.Decisions) != 0 || len(got.Rules) != 0 {
		t.Fatalf("session overlay = %+v, want empty — always is the standing row", got)
	}
}

func TestAgentApprove_ScopeAlways_DenyWritesRefuse(t *testing.T) {
	h := suspendedRun(t, askPolicyStore(t))

	h.deny(t, "always")

	if d := h.policy.Policy().DecisionFor(content.EffectObserve); d != content.DecisionRefuse {
		t.Fatalf("observe = %q, want refuse", d)
	}
}

// TestAgentApprove_ScopeAlways_KeepsTheRowsScopes: a standing answer changes
// the row's DECISION and never its bound. "Allow always" must not silently
// widen the resources the row was limited to.
func TestAgentApprove_ScopeAlways_KeepsTheRowsScopes(t *testing.T) {
	store := askPolicyStore(t)
	bounded := store.Policy()
	bounded.Observe = content.EffectRow{
		Decision: content.DecisionAsk,
		Scopes:   []content.GrantScope{{Kind: content.ResourcePath, ID: "/repo"}},
	}
	if err := store.SetPolicy(bounded); err != nil {
		t.Fatalf("seed bounded row: %v", err)
	}
	h := suspendedRun(t, store)

	h.approve(t, "always")

	got := h.policy.Policy().RowScopes(content.EffectObserve)
	if len(got) != 1 || got[0].ID != "/repo" {
		t.Fatalf("observe scopes = %+v, want the row's own bound kept", got)
	}
}

// ── the store fails, and the person does not pay for it ───────────────────

// TestAgentApprove_ScopeAlways_PolicyWriteFailureStillResumesTheRun: the
// person said yes. A store that cannot record the STANDING part must not cost
// them the call they answered — the run resumes and the result names the
// failure.
func TestAgentApprove_ScopeAlways_PolicyWriteFailureStillResumesTheRun(t *testing.T) {
	h := suspendedRun(t, failingPolicyStore{err: errors.New("disk is full")})

	res := h.approve(t, "always")

	if res.State != string(content.RunStreaming) {
		t.Fatalf("state = %q, want streaming — a failed write must not lose the call", res.State)
	}
	if !strings.Contains(res.Warning, "disk is full") {
		t.Fatalf("warning = %q, want it to name the failure", res.Warning)
	}
	// And the run really did resume: the engine was asked a second time.
	readNotification(t, h.conn, "agent.runDelta", 5*time.Second)
}

// TestAgentApprove_ScopeAlways_PolicyWriteFailureStillDeclines: the same at
// the other end of the decision. A deny whose standing part could not be
// recorded still goes through as the refusal of THIS call — the run resumes
// with the refusal as that call's result (nocx-uvac6.1) — and says so.
func TestAgentApprove_ScopeAlways_PolicyWriteFailureStillDeclines(t *testing.T) {
	h := suspendedRun(t, failingPolicyStore{err: errors.New("disk is full")})

	res := h.deny(t, "always")

	if res.State != string(content.RunStreaming) {
		t.Fatalf("state = %q, want streaming — a failed standing write must not lose the refusal", res.State)
	}
	if !strings.Contains(res.Warning, "disk is full") {
		t.Fatalf("warning = %q, want it to name the failure", res.Warning)
	}
	ap := assistant.Approval{
		RunID: h.asked.RunID, Attempt: h.asked.Attempt, Tool: h.asked.Tool,
		CallID: h.asked.CallID, ArgHash: h.asked.ArgHash,
	}
	if kind, ok := h.ws.agentApprovals.DeclinedKind(ap); !ok || kind != assistant.DeclineCallOnce {
		t.Fatalf("declined kind = %q/%v, want once/true — a failed standing write must not claim permanence", kind, ok)
	}
	// And the run really did resume: the engine was asked a second time and
	// streams its answer.
	readNotification(t, h.conn, "agent.runDelta", 5*time.Second)
}

// ── egress: two answers, once only ────────────────────────────────────────

// TestAgentApprove_EgressRefusesAnythingButOnce: "always send secrets to the
// model provider" is not a standing decision to be made by a button sitting
// next to five others. Asserted by TRYING both.
func TestAgentApprove_EgressRefusesAnythingButOnce(t *testing.T) {
	h := suspendedEgressRun(t, askPolicyStore(t))

	for _, scope := range []string{"session", "always"} {
		_, errObj := approveOverWire(t, h.conn, h.answer(true, scope), 2)
		if errObj == nil || errObj.Code != -32602 {
			t.Fatalf("egress scope %q: got %+v, want -32602", scope, errObj)
		}
		// The refusal wrote nothing either.
		if got := h.overlay(); len(got.Decisions) != 0 || len(got.Rules) != 0 {
			t.Fatalf("egress scope %q wrote a session overlay: %+v", scope, got)
		}
		if d := h.policy.Policy().DecisionFor(content.EffectObserve); d != content.DecisionAsk {
			t.Fatalf("egress scope %q wrote the global row: %q", scope, d)
		}
	}

	if res := h.approve(t, "once"); res.State != string(content.RunStreaming) {
		t.Fatalf("once = %q, want it still accepted for an egress question", res.State)
	}
}

// ── the wire is the contract ──────────────────────────────────────────────

// TestAgentApprove_MissingScopeIsRejected: the schema requires it, and the
// validator is what makes the schema true of the running server. An answer
// with no scope is not "once by default" — a default here would be a standing
// decision nobody expressed.
func TestAgentApprove_MissingScopeIsRejected(t *testing.T) {
	h := suspendedRun(t, askPolicyStore(t))

	params := h.answer(true, "")
	delete(params, "scope")
	_, errObj := approveOverWire(t, h.conn, params, 2)
	if errObj == nil || errObj.Code != -32602 {
		t.Fatalf("missing scope: got %+v, want -32602", errObj)
	}
}

func TestAgentApprove_UnknownScopeIsRejected(t *testing.T) {
	h := suspendedRun(t, askPolicyStore(t))

	_, errObj := approveOverWire(t, h.conn, h.answer(true, "forever"), 2)
	if errObj == nil || errObj.Code != -32602 {
		t.Fatalf("unknown scope: got %+v, want -32602", errObj)
	}
}

// TestAgentApprove_ParamsWithScopeConformToContract: the renderer's literal
// payload, scope included, validated against the schema AND accepted by the
// running server — the schema and the validator agreeing is the only thing
// that makes the required field real.
func TestAgentApprove_ParamsWithScopeConformToContract(t *testing.T) {
	schema := loadSchema(t, "agent.approve.schema.json")
	h := suspendedRun(t, askPolicyStore(t))

	params, err := json.Marshal(h.answer(true, "session"))
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	validateJSON(t, schema, params, "agent.approve params (scope carried)")

	got, errObj := approveOverWireRaw(t, h.conn, params, 2)
	if errObj != nil {
		t.Fatalf("agent.approve with the literal payload: %+v", errObj)
	}
	if got.State != string(content.RunStreaming) {
		t.Fatalf("approve state = %q, want streaming", got.State)
	}
}

// ── the row an "always" writes is the one a REAL gate decided ─────────────

// TestAgentApprove_ScopeAlways_RealEscalationWritesTheGatesRow holds the
// gate's row for a tool with no command carrier. The real engine calls
// readScreen, the real policy middleware escalates it, and "allow always"
// must write the observe row selected by that gate.
//
// The scripted suspensions above prove the transport applies a scope; only
// this real escalation can prove it applies the scope to the row the GATE
// chose. On the scripted path the transport creates the store record itself
// and could record the effect there; here the record already exists.
func TestAgentApprove_ScopeAlways_RealEscalationWritesTheGatesRow(t *testing.T) {
	policy := askObserveStore(t)
	h := newAskHarnessWithOpts(t, approvalToolScript("session.read", map[string]any{}), WithAgentPolicy(policy))

	sid := openLocalSession(t, h.conn)

	if _, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "ask-always-1", "sessionId": sid, "question": "what is on the screen?", "cwd": "/repo",
	}, 2); errObj != nil {
		t.Fatalf("ask: %+v", errObj)
	}
	raw := readNotification(t, h.conn, "agent.approvalRequested", 15*time.Second)
	var n agentApprovalRequested
	if uerr := json.Unmarshal(raw, &n); uerr != nil {
		t.Fatalf("approvalRequested unmarshal: %v\nraw: %s", uerr, raw)
	}

	got, errObj := approveOverWire(t, h.conn, map[string]any{
		"runId": n.RunID, "attempt": n.Attempt, "tool": n.Tool,
		"callId": n.CallID, "argHash": n.ArgHash, "approved": true, "scope": "always",
	}, 3)
	if errObj != nil {
		t.Fatalf("agent.approve: %+v", errObj)
	}
	if got.Warning != "" {
		t.Fatalf("warning = %q, want none — the row was there to write", got.Warning)
	}
	if d := policy.Policy().DecisionFor(content.EffectObserve); d != content.DecisionPermit {
		t.Fatalf("observe = %q, want permit — the gate's own row, written by the answer", d)
	}
}

// TestAgentApprove_ScopeAlways_RealRunClassificationWritesTheObserveRow
// holds the gate's row for a command whose declared worst case was lowered.
// The model proposes `run` with `df -h`; the gate must present observe, not
// the tool's declared destructive worst case. The stored destructive row
// starts at ask and must remain ask after "allow always".
func TestAgentApprove_ScopeAlways_RealRunClassificationWritesAnInvocationRule(t *testing.T) {
	policy := askObserveStore(t)
	initial := policy.Policy()
	initial.MutateDestructive = content.EffectRow{Decision: content.DecisionAsk}
	if err := policy.SetPolicy(initial); err != nil {
		t.Fatalf("seed destructive ask row: %v", err)
	}
	h := newAskHarnessWithOpts(t, approvalToolScript("session.run", map[string]any{"command": "df -h"}), WithAgentPolicy(policy))

	sid := openLocalSession(t, h.conn)

	if _, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "ask-always-1", "sessionId": sid, "question": "how much disk is free?", "cwd": "/repo",
	}, 2); errObj != nil {
		t.Fatalf("ask: %+v", errObj)
	}
	raw := readNotification(t, h.conn, "agent.approvalRequested", 15*time.Second)
	var n agentApprovalRequested
	if uerr := json.Unmarshal(raw, &n); uerr != nil {
		t.Fatalf("approvalRequested unmarshal: %v\nraw: %s", uerr, raw)
	}
	if n.Tool != "session.run" {
		t.Fatalf("approval tool = %q, want session.run", n.Tool)
	}
	if n.Effect != string(content.EffectObserve) {
		t.Fatalf("approval effect = %q, want observe — the call is read-only", n.Effect)
	}
	if !n.Standing.Available || n.Standing.Rule != "df -h" || n.Standing.Code != "" {
		t.Fatalf("standing offer = %+v, want the exact canonical invocation df -h", n.Standing)
	}

	got, errObj := approveOverWire(t, h.conn, map[string]any{
		"runId": n.RunID, "attempt": n.Attempt, "tool": n.Tool,
		"callId": n.CallID, "argHash": n.ArgHash, "approved": true, "scope": "always",
	}, 3)
	if errObj != nil {
		t.Fatalf("agent.approve: %+v", errObj)
	}
	if got.Warning != "" {
		t.Fatalf("warning = %q, want none — the row was there to write", got.Warning)
	}
	if got := policy.Policy().Rules; len(got) != 1 {
		t.Fatalf("rules = %+v, want one exact invocation rule", got)
	}
	if got := policy.Policy().Rules[0].Label(); got != n.Standing.Rule {
		t.Fatalf("saved rule label = %q, want the notification's rule sentence %q", got, n.Standing.Rule)
	}
	want := content.Invocation{Commands: [][]string{{"df", "-h"}}, Parsed: true}
	if d := policy.Policy().DecisionForInvocation(content.EffectObserve, want); d != content.DecisionPermit {
		t.Fatalf("df invocation = %q, want permit", d)
	}
	other := content.Invocation{Commands: [][]string{{"rm", "-rf", "/"}}, Parsed: true}
	if d := policy.Policy().DecisionForInvocation(content.EffectMutateDestructive, other); d != content.DecisionAsk {
		t.Fatalf("rm invocation = %q, want untouched ask", d)
	}
}

// TestAgentApprove_ScopeAlways_RealRunClassificationReadsTheInvocationRuleBeforeDestructiveEscalation
// holds the READ half of the standing answer. It uses the same run tool twice:
// after "allow always" for `df -h`, the next destructive proposal must reach
// the wire as approvalRequested instead of executing. The rule assertion above
// proves the exact invocation was saved; this test proves a differently-shaped
// destructive call is not widened by it.
func TestAgentApprove_ScopeAlways_RealRunClassificationReadsTheObserveGrantBeforeDestructiveEscalation(t *testing.T) {
	script := protocol.Script{Steps: []protocol.Step{
		{Kind: protocol.StepTool, Name: "session.run", Arguments: map[string]any{"command": "df -h"}},
		{Kind: protocol.StepTool, Name: "session.run", Arguments: map[string]any{"command": "rm -rf /"}},
		{Kind: protocol.StepEnd, Model: "test-model"},
	}}
	policy := askObserveStore(t)
	initial := policy.Policy()
	initial.MutateDestructive = content.EffectRow{Decision: content.DecisionAsk}
	if err := policy.SetPolicy(initial); err != nil {
		t.Fatalf("seed destructive ask row: %v", err)
	}
	h := newAskHarnessWithOpts(t, script, WithAgentPolicy(policy))

	sid := openLocalSession(t, h.conn)
	if _, errObj := askOverWire(t, h.conn, map[string]any{
		"askId": "ask-read-half", "sessionId": sid, "question": "how much disk is free?", "cwd": "/repo",
	}, 2); errObj != nil {
		t.Fatalf("ask: %+v", errObj)
	}
	raw := readNotification(t, h.conn, "agent.approvalRequested", 15*time.Second)
	var first agentApprovalRequested
	if err := json.Unmarshal(raw, &first); err != nil {
		t.Fatalf("first approvalRequested unmarshal: %v\nraw: %s", err, raw)
	}
	if first.Tool != "session.run" || first.Effect != string(content.EffectObserve) {
		t.Fatalf("first proposal = tool %q effect %q, want session.run/observe", first.Tool, first.Effect)
	}

	got, errObj := approveOverWire(t, h.conn, map[string]any{
		"runId": first.RunID, "attempt": first.Attempt, "tool": first.Tool,
		"callId": first.CallID, "argHash": first.ArgHash, "approved": true, "scope": "always",
	}, 3)
	if errObj != nil {
		t.Fatalf("first agent.approve: %+v", errObj)
	}
	if got.Warning != "" {
		t.Fatalf("first approval warning = %q, want none", got.Warning)
	}

	runRaw := readNotification(t, h.conn, "agent.runRequest", 15*time.Second)
	var runReq struct {
		RequestID string `json:"requestId"`
		SessionID string `json:"sessionId"`
		Command   string `json:"command"`
	}
	if err := json.Unmarshal(runRaw, &runReq); err != nil {
		t.Fatalf("first runRequest unmarshal: %v\nraw: %s", err, runRaw)
	}
	if runReq.SessionID != sid || runReq.Command != "df -h" {
		t.Fatalf("first runRequest = session %q command %q, want session %q command %q",
			runReq.SessionID, runReq.Command, sid, "df -h")
	}
	reply := jsonrpcCall(t, h.conn, "agent.runResolved",
		runResolvedWire(runReq.RequestID, "entry-read-half", 0, "success", 1, 0, 1, "free"))
	var rerr struct {
		Error *jsonrpcErrorObj `json:"error"`
	}
	if err := json.Unmarshal(reply, &rerr); err != nil {
		t.Fatalf("runResolved response unmarshal: %v", err)
	}
	if rerr.Error != nil {
		t.Fatalf("runResolved refused: %+v", rerr.Error)
	}

	secondRaw := readNotification(t, h.conn, "agent.approvalRequested", 15*time.Second)
	var second agentApprovalRequested
	if err := json.Unmarshal(secondRaw, &second); err != nil {
		t.Fatalf("second approvalRequested unmarshal: %v\nraw: %s", err, secondRaw)
	}
	if second.Tool != "session.run" {
		t.Fatalf("second proposal tool = %q, want session.run", second.Tool)
	}
	if second.RunID != first.RunID {
		t.Fatalf("second proposal runId = %q, want the first run %q", second.RunID, first.RunID)
	}
	if second.Effect != string(content.EffectMutateDestructive) {
		t.Fatalf("second proposal effect = %q, want mutate-destructive — the READ must escalate it", second.Effect)
	}
	if !strings.Contains(second.Arguments, `"command":"rm -rf /"`) {
		t.Fatalf("second proposal arguments = %s, want the destructive run call", second.Arguments)
	}
}
