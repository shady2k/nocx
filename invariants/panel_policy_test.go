package invariants_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/assistant/assistanttest"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log/logtest"
)

const (
	configDir = "/nocx-fixture/config"
	dataDir   = "/nocx-fixture/data"
)

type approvalRecorder struct {
	questions []assistant.EffectQuestion
}

func (p *approvalRecorder) ApproveEffect(_ context.Context, q assistant.EffectQuestion) bool {
	p.questions = append(p.questions, q)
	return false
}

func TestPanelCommandsUseSharedPolicyAndRespectFloor(t *testing.T) {
	protectedWords := []string{"cat", configDir + "/settings.json"}
	protected := content.InvocationRule{
		Selector: content.InvocationSelector{Exact: [][]string{protectedWords}},
		Decision: content.DecisionPermit,
	}
	floor := content.NewFloor(configDir, dataDir)
	_, logger := logtest.New(t)
	_, registry, err := assistant.NewClientAndRegistry(logger, floor)
	if err != nil {
		t.Fatal(err)
	}
	ledger := assistanttest.OpenLedger(t)

	for _, tt := range []struct {
		name    string
		command string
		rule    *content.InvocationRule
		want    content.Decision
	}{
		{name: "unreadable", command: "echo 'fixture", want: content.DecisionAsk},
		{name: "pipe", command: "echo fixture | tee fixture-output", want: content.DecisionAsk},
		{name: "unresolved path", command: `cat "$NOCX_FIXTURE"`, want: content.DecisionAsk},
		{name: "data floor", command: "cat " + dataDir + "/settings.json", want: content.DecisionRefuse},
		{name: "config floor beats permit", command: protectedWords[0] + " " + protectedWords[1], rule: &protected, want: content.DecisionRefuse},
	} {
		t.Run(tt.name, func(t *testing.T) {
			policy := (content.EffectPolicy{}).WithFloor(floor)
			if tt.rule != nil {
				policy = policy.WithRule(*tt.rule)
			}
			port := &approvalRecorder{}
			executor := assistant.NewEffectExecutor(ledger, port, registry)
			command, err := json.Marshal(map[string]string{"command": tt.command})
			if err != nil {
				t.Fatal(err)
			}
			req := assistant.EffectRequest{
				Principal:   assistant.ServerPanelPrincipal,
				OperationID: tt.name,
				Binding: assistant.EffectBinding{
					Owner: 1, Session: "fixture-session", Connection: "fixture-connection", Local: true,
				},
				Tool:      "session.run",
				Arguments: command,
				Policy:    func() content.EffectPolicy { return policy },
			}

			result, err := executor.Execute(t.Context(), req, func(context.Context) (json.RawMessage, error) {
				t.Fatal("the provider ran without approval")
				return nil, nil
			})
			if result != nil || !errors.Is(err, assistant.ErrEffectDenied) {
				t.Fatalf("Execute returned %q, %v; want no result and ErrEffectDenied", result, err)
			}
			switch tt.want {
			case content.DecisionAsk:
				if len(port.questions) != 1 {
					t.Fatalf("got %d approval questions; want 1", len(port.questions))
				}
				q := port.questions[0]
				if q.OperationID != req.OperationID || q.Principal != req.Principal || string(q.Arguments) != string(command) {
					t.Fatalf("approval did not describe the attempted command: %+v", q)
				}
			case content.DecisionRefuse:
				if len(port.questions) != 0 {
					t.Fatalf("Floor refusal went to approval: %+v", port.questions)
				}
			default:
				t.Fatalf("unsupported expectation %q", tt.want)
			}
		})
	}
}
