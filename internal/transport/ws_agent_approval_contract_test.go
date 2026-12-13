package transport

// The approval wire shapes against their contracts (nocx-z9hj4, contracts/
// README row 3 — the real payload off the real socket, not a test-built
// one): the agent.approvalRequested notification's params satisfy
// agent.approvalRequested.schema.json, and the agent.approve request the
// renderer actually sends satisfies agent.approve.schema.json —
// additionalProperties false, every field required.

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/storage"
)

// The DTO conformance: field tags, enum spelling and the omitted
// egress-only fields.
func TestAgentApprovalRequested_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "agent.approvalRequested.schema.json")

	cases := map[string]agentApprovalRequested{
		"policy": {
			RunID: "7", Attempt: 1, Tool: "files.read", CallID: "call_1",
			ArgHash: "hash-a", Arguments: `{"path":"/repo/a.txt"}`,
			Reason: "policy", Effect: "observe",
			Standing: agentApprovalStanding{Code: content.StandingRefusalNoInvocation, Reason: "the call has no invocation to show"},
			Resource: &content.GrantScope{Kind: content.ResourcePath, ID: "/repo/a.txt"},
		},
		"egress with findings": {
			RunID: "7", Attempt: 1, Tool: "files.read", CallID: "call_1",
			ArgHash: "hash-a", Arguments: `{"path":"/repo/a.txt"}`,
			Reason: "egress", Effect: "observe", WasError: true,
			Standing: agentApprovalStanding{Code: content.StandingRefusalResultDisclosure, Reason: "standing answers are not offered for result disclosure"},
			Findings: []assistant.EgressFinding{{
				Source: assistant.EgressFindingKnown, SecretName: "github-token", Start: 0, End: 5,
			}},
		},
	}
	for name, dto := range cases {
		raw, err := json.Marshal(dto)
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		validateJSON(t, schema, raw, "agent.approvalRequested DTO ("+name+")")
	}
}

// The real notification off the real socket satisfies its contract — the
// assertion that would catch a field nobody sends.
func TestAgentApprovalRequested_OverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "agent.approvalRequested.schema.json")
	h := suspendedRun(t, askObserveStore(t))
	raw := h.rawAsked
	validateJSON(t, schema, raw, "agent.approvalRequested params (real socket)")
}

// schema — every binding field required, additionalProperties false — and
// the same literal payload is what the over-the-socket flow accepts.
func TestAgentApprove_ParamsOverTheSocketConformsToContract(t *testing.T) {
	schema := loadSchema(t, "agent.approve.schema.json")
	h := suspendedRun(t, askObserveStore(t))
	// The renderer's literal payload — runId as the string the notification
	// carried, never a number a helper would complete the shape with.
	params := `{"runId":` + strconv.Quote(h.asked.RunID) +
		`,"attempt":1,"tool":` + strconv.Quote(h.asked.Tool) + `,"callId":` + strconv.Quote(h.asked.CallID) + `,"argHash":` + strconv.Quote(h.asked.ArgHash) + `,"approved":true,"scope":"once"}`
	validateJSON(t, schema, []byte(params), "agent.approve params (renderer's literal payload)")

	got, errObj := approveOverWireRaw(t, h.conn, []byte(params), 2)
	if errObj != nil {
		t.Fatalf("agent.approve with the literal payload: %+v", errObj)
	}
	if got.State != "streaming" {
		t.Fatalf("approve state = %q, want streaming", got.State)
	}
	// The resume ran: the answer streamed and the run completed.
	readNotification(t, h.conn, "agent.runDelta", 5*time.Second)
	raw := readNotification(t, h.conn, "agent.runState", 5*time.Second)
	if !strings.Contains(string(raw), "completed") {
		t.Fatalf("runState = %s, want completed", raw)
	}
}

// approveOverWireRaw drives agent.approve with a LITERAL raw params payload
// — the renderer's bytes, never a helper-completed shape.
func approveOverWireRaw(t *testing.T, conn *websocket.Conn, params json.RawMessage, id int) (approvalWireResult, *jsonrpcErrorObj) {
	t.Helper()
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "agent.approve", "params": params})
	if err != nil {
		t.Fatalf("marshal approve: %v", err)
	}
	if werr := conn.WriteMessage(websocket.TextMessage, req); werr != nil {
		t.Fatalf("write approve: %v", werr)
	}
	for {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, resp, rerr := conn.ReadMessage()
		if rerr != nil {
			t.Fatalf("read approve: %v", rerr)
		}
		var env struct {
			ID     *json.RawMessage   `json:"id"`
			Error  *jsonrpcErrorObj   `json:"error"`
			Result approvalWireResult `json:"result"`
		}
		_ = json.Unmarshal(resp, &env)
		if env.ID == nil {
			continue // a notification; keep looking for the response
		}
		return env.Result, env.Error
	}
}

// askObserveStore is the composition-root policy seam with the observe row
// set to ASK — every other row permits. A readScreen call on the run's own
// session is then IN scope and ESCALATES: the shortest real path to a policy
// question whose effect the gate, not the test, decided.
func askObserveStore(t *testing.T) *assistant.GlobalPolicyStore {
	t.Helper()
	m := autonomousMatrixForTests()
	m.Observe = content.EffectRow{Decision: content.DecisionAsk}
	store := assistant.NewGlobalPolicyStore(storage.NewDocumentStore(t.TempDir()), "agent-policy.json")
	if err := store.SetPolicy(m); err != nil {
		t.Fatalf("seed global policy: %v", err)
	}
	return store
}

// TestAgentApprovalRequested_RealEscalationOverTheWireNamesItsEffect is
// Task 3's contract check with nothing test-built in the payload: the REAL
// engine calls readScreen, the REAL policy gate escalates it, and the
// notification that crosses the REAL socket is what is validated. The
// scripted-suspension test above proves the transport's shape; only this one
// can prove the EFFECT is the gate's, because only here did a gate decide
// it. A renderer that had to map readScreen → observe itself would be a rule
// keyed by a tool name (ADR-0028 decision 4); this is the field that spares
// it.
func TestAgentApprovalRequested_RealEscalationOverTheWireNamesItsEffect(t *testing.T) {
	schema := loadSchema(t, "agent.approvalRequested.schema.json")

	h := suspendedRun(t, askObserveStore(t))
	sid := h.sid
	raw := h.rawAsked
	validateJSON(t, schema, raw, "agent.approvalRequested params (real gate, real socket)")

	var got struct {
		Tool     string `json:"tool"`
		Reason   string `json:"reason"`
		Effect   string `json:"effect"`
		Resource *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"resource"`
	}
	if uerr := json.Unmarshal(raw, &got); uerr != nil {
		t.Fatalf("approvalRequested unmarshal: %v\nraw: %s", uerr, raw)
	}
	if got.Tool != "session.read" || got.Reason != "policy" {
		t.Fatalf("notification = %s, want the policy escalation of session.read", raw)
	}
	if got.Effect != "observe" {
		t.Fatalf("effect = %q, want %q — session.read's declared class, as the gate decided it", got.Effect, "observe")
	}
	if got.Resource == nil {
		t.Fatalf("resource is null, want the session the call named: %s", raw)
	}
	if got.Resource.Kind != "session" || got.Resource.ID != sid {
		t.Fatalf("resource = %+v, want {session %s}", got.Resource, sid)
	}
}

// TestAgentApprovalRequested_EgressArmOverTheWireConformsToContract is the
// "one shape, whichever gate asked" half of the criterion: the egress
// suspension's notification satisfies the SAME schema, effect included. The
// egress surface ignores the field — its answers are allow/deny, once — but a
// required field present on one arm and absent on the other is a schema that
// has stopped being a contract.
func TestAgentApprovalRequested_EgressArmOverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "agent.approvalRequested.schema.json")
	h := suspendedEgressRun(t, askObserveStore(t))
	raw := h.rawAsked
	validateJSON(t, schema, raw, "agent.approvalRequested params (egress arm, real socket)")

	var got struct {
		Reason string `json:"reason"`
		Effect string `json:"effect"`
	}
	if uerr := json.Unmarshal(raw, &got); uerr != nil {
		t.Fatalf("approvalRequested unmarshal: %v\nraw: %s", uerr, raw)
	}
	if got.Reason != "egress" || got.Effect != "observe" {
		t.Fatalf("notification = %s, want the egress arm carrying effect observe", raw)
	}
}

// ── the standing refusal is a code, never prose (nocx-0mvpy.10) ──────────

// Every refusal the backend can produce satisfies the contract, and the
// diagnostic prose it logs never reaches the wire. The second assertion is
// the defect this shape exists to close: a Russian question showed an
// English sentence because the sentence was what crossed the socket.
func TestAgentApprovalRequested_StandingRefusalDTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "agent.approvalRequested.schema.json")
	base := agentApprovalRequested{
		RunID: "7", Attempt: 1, Tool: "session.run", CallID: "call_1",
		ArgHash: "hash-a", Arguments: `{"command":"sudo df -h"}`,
		Reason: "policy", Effect: "privilege-change",
	}
	for _, code := range []string{
		content.StandingRefusalNoEffect,
		content.StandingRefusalNoInvocation,
		content.StandingRefusalIndirectWrapper,
		content.StandingRefusalResultDisclosure,
	} {
		dto := base
		dto.Standing = agentApprovalStanding{Code: code, Reason: STANDING_DIAGNOSTIC}
		raw, err := json.Marshal(dto)
		if err != nil {
			t.Fatalf("%s: marshal: %v", code, err)
		}
		validateJSON(t, schema, raw, "agent.approvalRequested standing refusal ("+code+")")
		if strings.Contains(string(raw), STANDING_DIAGNOSTIC) {
			t.Errorf("%s: the diagnostic prose reached the wire: %s", code, raw)
		}
	}

}

// STANDING_DIAGNOSTIC is prose no catalogue could translate, kept only so the
// test can prove it stays off the socket.
const STANDING_DIAGNOSTIC = "the command uses an indirect wrapper or shell feature"

// The refusal vocabulary has two halves — this package's constants and the
// schema's enum — and a code added to one alone is invisible until a question
// happens to carry it. This is the same "a copy nothing checks is the trap"
// argument TestApprovalRequestedToolEnumMatchesTheTable makes for tool names.
func TestStandingRefusalCodesMatchTheContract(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/agent.approvalRequested.schema.json")
	if err != nil {
		t.Fatalf("read the approval contract: %v", err)
	}
	var contract struct {
		Properties struct {
			Standing struct {
				Required   []string `json:"required"`
				Properties struct {
					Code   struct{ Enum []string } `json:"code"`
					Reason json.RawMessage         `json:"reason"`
				} `json:"properties"`
			} `json:"standing"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatalf("parse the approval contract: %v", err)
	}
	standing := contract.Properties.Standing
	if !slices.Contains(standing.Required, "code") {
		t.Error("the contract does not require `standing.code`: the renderer loses the only field it can translate")
	}
	inSchema := slices.Clone(standing.Properties.Code.Enum)
	want := []string{
		"",
		content.StandingRefusalNoEffect,
		content.StandingRefusalNoInvocation,
		content.StandingRefusalIndirectWrapper,
		content.StandingRefusalResultDisclosure,
	}
	slices.Sort(inSchema)
	slices.Sort(want)
	if !slices.Equal(inSchema, want) {
		t.Fatalf("standing.code enum = %v, want exactly %v", inSchema, want)
	}
	if len(standing.Properties.Reason) != 0 {
		t.Errorf("the contract still accepts `standing.reason`: %s", standing.Properties.Reason)
	}
}
