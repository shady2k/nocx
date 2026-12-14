package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/assistant/assistanttest"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/storage"
)

type effectQuestionFunc func(context.Context, EffectQuestion) bool

func (f effectQuestionFunc) ApproveEffect(ctx context.Context, q EffectQuestion) bool {
	return f(ctx, q)
}

func boundEffect(id string, policy func() content.EffectPolicy) EffectRequest {
	return EffectRequest{
		Principal: ServerPanelPrincipal, OperationID: id, Tool: "files.edit",
		Binding:   EffectBinding{Owner: 5, Session: "ss", Connection: "peer", Host: "user@fixture:22", Module: "files"},
		Arguments: json.RawMessage(`{"path":"/tmp/config.txt","sha256":"fixture"}`),
		Policy:    policy,
	}
}

func TestEffectExecutorSeparatesPolicyAndDoesNotReplay(t *testing.T) {
	ledger := assistanttest.OpenLedger(t)
	doc := storage.NewDocumentStore(t.TempDir())
	agent := NewGlobalPolicyStore(doc, "agent-policy.json")
	panel := NewGlobalPolicyStore(doc, "server-panel-policy.json")
	if err := agent.SetRowDecision(content.EffectMutateDestructive, content.DecisionPermit); err != nil {
		t.Fatal(err)
	}
	calls := 0
	run := func(context.Context) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{}`), nil
	}
	executor := NewEffectExecutor(ledger, effectQuestionFunc(func(_ context.Context, q EffectQuestion) bool {
		if q.Principal != ServerPanelPrincipal || q.ArgHash == "" || q.Binding.Host != "user@fixture:22" {
			t.Fatalf("question = %+v", q)
		}
		return false
	}), agenttools.Registry{})
	req := boundEffect("denied-panel-effect", panel.Policy)
	if _, err := executor.Execute(t.Context(), req, run); !errors.Is(err, ErrEffectDenied) {
		t.Fatalf("agent permit leaked into panel policy: %v", err)
	}
	refused, err := ledger.Entry(t.Context(), req.OperationID)
	if err != nil || refused.Client != string(ServerPanelPrincipal) || refused.Status != content.EntryInterrupted {
		t.Fatalf("refusal audit = %+v, %v", refused, err)
	}
	if err = agent.SetRowDecision(content.EffectMutateDestructive, content.DecisionRefuse); err != nil {
		t.Fatal(err)
	}
	if err = panel.SetRowDecision(content.EffectMutateDestructive, content.DecisionPermit); err != nil {
		t.Fatal(err)
	}
	req.OperationID = "approved-panel-effect"
	if _, err = executor.Execute(t.Context(), req, run); err != nil {
		t.Fatal(err)
	}
	saved, err := ledger.Entry(t.Context(), req.OperationID)
	if err != nil || saved.Client != string(ServerPanelPrincipal) ||
		saved.Environment == nil || saved.Environment.Host() != req.Binding.Host || saved.Status != content.EntrySuccess {
		t.Fatalf("success audit = %+v, %v", saved, err)
	}
	if _, err := executor.Execute(t.Context(), req, run); !errors.Is(err, ErrEffectConflict) {
		t.Fatalf("duplicate = %v", err)
	}
	if calls != 1 || agent.Policy().DecisionFor(content.EffectMutateDestructive) != content.DecisionRefuse {
		t.Fatalf("provider calls = %d, agent policy changed = %+v", calls, agent.Policy())
	}
}

func TestEffectExecutorRevokesDuringApproval(t *testing.T) {
	ledger := assistanttest.OpenLedger(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	asked := make(chan struct{})
	released := make(chan error, 1)
	executor := NewEffectExecutor(ledger, effectQuestionFunc(func(ctx context.Context, _ EffectQuestion) bool {
		close(asked)
		<-ctx.Done()
		return true
	}), agenttools.Registry{})
	req := boundEffect("revoked-panel-effect", func() content.EffectPolicy { return content.EffectPolicy{} })
	go func() {
		_, err := executor.Execute(ctx, req, func(context.Context) (json.RawMessage, error) {
			return nil, errors.New("provider ran after cancellation")
		})
		released <- err
	}()
	select {
	case <-asked:
	case err := <-released:
		t.Fatalf("operation finished without asking: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := executor.Execute(ctx, req, func(context.Context) (json.RawMessage, error) {
		return nil, errors.New("another request ran while approval was pending")
	}); !errors.Is(err, ErrEffectConflict) {
		t.Fatalf("in-flight duplicate = %v", err)
	}
	executor.Cancel(req.Principal, req.Binding, req.OperationID)
	if err := <-released; !errors.Is(err, context.Canceled) {
		t.Fatalf("revoked call = %v", err)
	}
	if _, err := executor.Execute(t.Context(), req, func(context.Context) (json.RawMessage, error) {
		return nil, errors.New("provider replayed a cancelled operation")
	}); !errors.Is(err, ErrEffectConflict) {
		t.Fatalf("revoked duplicate = %v", err)
	}
}

func TestThePanelsCommandUsesOnlyItsOwnSavedInvocationRules(t *testing.T) {
	_, logger := logtest.New(t)
	_, registry, err := NewClientAndRegistry(logger, content.Floor{})
	if err != nil {
		t.Fatal(err)
	}
	documents := storage.NewDocumentStore(t.TempDir())
	agent := NewGlobalPolicyStore(documents, "agent-policy.json")
	panel := NewGlobalPolicyStore(documents, "server-panel-policy.json")
	if _, err = agent.SetRule(exactRule("echo", "fixture")); err != nil {
		t.Fatal(err)
	}
	executor := NewEffectExecutor(assistanttest.OpenLedger(t), nil, registry)
	req := boundEffect("current-agent-rule", panel.Policy)
	req.Tool = "session.run"
	req.Arguments = json.RawMessage(fmt.Sprintf(`{"command":"echo fixture","stdinSha256":"%x"}`, sha256.Sum256(nil)))
	calls := 0
	run := func(context.Context) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{}`), nil
	}
	if _, err = executor.Execute(t.Context(), req, run); !errors.Is(err, ErrEffectDenied) {
		t.Fatalf("agent rule authorized the panel: %v", err)
	}
	if _, err = panel.SetRule(exactRule("echo", "fixture")); err != nil {
		t.Fatal(err)
	}
	req.OperationID = "own-panel-rule"
	if _, err = executor.Execute(t.Context(), req, run); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(agent.Policy().Rules) != 1 || len(panel.Policy().Rules) != 1 {
		t.Fatalf("calls = %d, agent rules = %d, panel rules = %d", calls, len(agent.Policy().Rules), len(panel.Policy().Rules))
	}
}

// TestARefusalForLackOfApprovalSaysWhichAskItWas (nocx-e6kmg.48 review): "the
// policy requires confirmation" covered two different facts. A standing rule
// the person answered requires the question, or NOTHING covers the operation
// at all and the row's own default is what asked. The second is the common one
// and the one worth answering, and a notification that could not tell them
// apart told a person nothing about whether their own answers had been read.
func TestARefusalForLackOfApprovalSaysWhichAskItWas(t *testing.T) {
	command := "systemctl restart ssh.service"
	inv := parseCanonicalInvocation(command)
	ask := content.EffectRow{Decision: content.DecisionAsk}

	uncovered := content.EffectPolicy{MutateReversible: ask}
	if got := describeEffectDecision(content.EffectMutateReversible, uncovered.ExplainInvocation(content.EffectMutateReversible, inv)); got.Code != DenialUnmatched {
		t.Fatalf("no matching rule: code = %q, want %q", got.Code, DenialUnmatched)
	}

	covered := content.EffectPolicy{
		MutateReversible: ask,
		Rules: []content.InvocationRule{{
			ID: "rule-1", Selector: content.InvocationSelector{Exact: inv.Commands},
			Decision: content.DecisionAsk, Source: content.SourceAnswered,
		}},
	}
	if got := describeEffectDecision(content.EffectMutateReversible, covered.ExplainInvocation(content.EffectMutateReversible, inv)); got.Code != DenialConfirm {
		t.Fatalf("matching rule: code = %q, want %q", got.Code, DenialConfirm)
	}
	if verdict := covered.ExplainInvocation(content.EffectMutateReversible, inv); !verdict.AskedByRule {
		t.Fatalf("the matched rule did not record that it asked: %+v", verdict)
	}
}
