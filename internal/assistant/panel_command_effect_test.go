package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log/logtest"
)

func TestStockPanelCommandDecisions(t *testing.T) {
	_, logger := logtest.New(t)
	_, registry, err := NewClientAndRegistry(logger, content.Floor{})
	if err != nil {
		t.Fatal(err)
	}
	executor := NewEffectExecutor(nil, nil, registry)
	for _, tc := range []struct {
		command      string
		effect       content.Effect
		decision     content.Decision
		hostResource bool
	}{
		{"systemctl list-units --type=service --all --no-pager --output=json", content.EffectObserve, content.DecisionPermit, true},
		{"systemctl list-units --type=service --all --no-pager --plain --no-legend", content.EffectObserve, content.DecisionPermit, true},
		{"systemctl status ssh", content.EffectObserve, content.DecisionPermit, true},
		{"systemctl show cron.service --no-pager -p Id,ActiveState", content.EffectObserve, content.DecisionPermit, true},
		{"systemctl cat cron.service", content.EffectObserve, content.DecisionPermit, true},
		{"systemctl restart cron.service", content.EffectMutateReversible, content.DecisionAsk, true},
		{"systemctl start cron.service", content.EffectMutateReversible, content.DecisionAsk, true},
		{"systemctl stop cron.service", content.EffectMutateReversible, content.DecisionAsk, true},
		{"journalctl -u ssh -n 50 --no-pager", content.EffectObserve, content.DecisionPermit, true},
		{"journalctl -u cron.service -n 200 --no-pager -o short-iso", content.EffectObserve, content.DecisionPermit, true},
		{"journalctl -t CRON -t CROND -n 5000 --no-pager -o short-iso", content.EffectObserve, content.DecisionPermit, true},
		{"docker ps -a --format '{{.Names}}'", content.EffectObserve, content.DecisionPermit, true},
		{"docker ps -a --no-trunc --format '{{json .}}'", content.EffectObserve, content.DecisionPermit, true},
		{"docker logs --tail 200 --timestamps web", content.EffectObserve, content.DecisionPermit, true},
		{"podman logs --tail 200 --timestamps web", content.EffectObserve, content.DecisionPermit, true},
		{"docker restart web", content.EffectMutateReversible, content.DecisionAsk, true},
		{"docker rm web", content.EffectMutateDestructive, content.DecisionAsk, true},
		{"crontab -l", content.EffectObserve, content.DecisionPermit, true},
		{"crontab -", content.EffectMutateReversible, content.DecisionAsk, true},
		{"nginx -t", content.EffectObserve, content.DecisionPermit, true},
		{"git -C /work/nocx status --porcelain", content.EffectObserve, content.DecisionPermit, true},
		{"ss -tulpn", content.EffectObserve, content.DecisionPermit, true},
		{"ip addr show", content.EffectObserve, content.DecisionPermit, true},
		{"df -h", content.EffectObserve, content.DecisionPermit, false},
		{"ps aux", content.EffectObserve, content.DecisionPermit, false},
		{"uptime", content.EffectObserve, content.DecisionPermit, false},
		{"cat /proc/uptime", content.EffectObserve, content.DecisionPermit, false},
		{"free", content.EffectObserve, content.DecisionPermit, false},
		{"du", content.EffectObserve, content.DecisionPermit, false},
		{"uname", content.EffectObserve, content.DecisionPermit, false},
		{"id", content.EffectObserve, content.DecisionPermit, false},
		{"ls", content.EffectObserve, content.DecisionPermit, false},
		{"/bin/bash -c 'echo hello'", content.EffectDelegate, content.DecisionRefuse, false},
		{"sh -c 'echo hello'", content.EffectDelegate, content.DecisionRefuse, false},
		{"eval 'echo hello'", content.EffectDelegate, content.DecisionRefuse, false},
		{"journalctl -u $(echo cron) -n 50 --no-pager | head", content.EffectDelegate, content.DecisionRefuse, false},
		{"journalctl --rotate", content.EffectDelegate, content.DecisionRefuse, false},
		{"journalctl -u cron.service -n 50 --no-pager --directory=/tmp/logs", content.EffectDelegate, content.DecisionRefuse, false},
		{"systemctl restart cron.service --host=other", content.EffectDelegate, content.DecisionRefuse, false},
		{"systemctl status cron.service --no-pager=unexpected", content.EffectDelegate, content.DecisionRefuse, false},
		{"systemctl status /tmp/cron.service", content.EffectDelegate, content.DecisionRefuse, false},
		{"systemctl list-units --type=service cron.service", content.EffectDelegate, content.DecisionRefuse, false},
		{"systemctl show cron.service -p", content.EffectDelegate, content.DecisionRefuse, false},
		{"systemctl help cron.service", content.EffectDelegate, content.DecisionRefuse, false},
		{"docker logs --tail all --timestamps web", content.EffectDelegate, content.DecisionRefuse, false},
		{"docker logs --tail 200 --timestamps web --follow", content.EffectDelegate, content.DecisionRefuse, false},
		{"docker ps --filter name=web --unknown", content.EffectDelegate, content.DecisionRefuse, false},
		{"git -C /work/nocx status --porcelain --unknown", content.EffectDelegate, content.DecisionRefuse, false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			args, err := json.Marshal(map[string]string{"command": tc.command})
			if err != nil {
				t.Fatal(err)
			}
			q := EffectQuestion{Principal: ServerPanelPrincipal, Tool: "session.run", Arguments: args}
			policy := content.EffectPolicy{Observe: content.EffectRow{Decision: content.DecisionPermit}}
			verdict, _ := executor.effectDecision(policy, q)
			if verdict.Effect != tc.effect || verdict.Decision != tc.decision {
				t.Fatalf("effect and decision = %s / %s (%s), want %s / %s", verdict.Effect, verdict.Decision, verdict.Reason, tc.effect, tc.decision)
			}
			if !tc.hostResource {
				return
			}
			scoped, _ := executor.effectDecision(policy.WithRunScopes([]content.GrantScope{
				{Kind: content.ResourcePath, ID: "/unrelated"},
			}), q)
			if scoped.Decision != content.DecisionRefuse || scoped.Scope != content.OutOfScopeFence {
				t.Errorf("unrelated path fence: got %+v", scoped)
			}
		})
	}
}

func TestPanelGitStatusChecksTheProtectedDirectory(t *testing.T) {
	_, logger := logtest.New(t)
	_, registry, err := NewClientAndRegistry(logger, content.Floor{})
	if err != nil {
		t.Fatal(err)
	}
	executor := NewEffectExecutor(nil, nil, registry)
	policy := content.EffectPolicy{Observe: content.EffectRow{Decision: content.DecisionPermit}}.
		WithFloor(content.NewFloor("/var/nocx/config", "/var/nocx/data"))
	verdict, _ := executor.effectDecision(policy, EffectQuestion{
		Principal: ServerPanelPrincipal, Tool: "session.run",
		Arguments: json.RawMessage(`{"command":"git -C /var/nocx/config status --porcelain"}`),
	})
	if verdict.Decision != content.DecisionRefuse || !strings.Contains(verdict.Reason, "protected by the floor") {
		t.Fatalf("protected Git directory: got %+v", verdict)
	}
}
