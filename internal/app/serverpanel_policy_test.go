package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/storage"
)

func TestPanelCommandPermissionsOverSocket(t *testing.T) {
	list := []string{"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json"}
	release := []string{"cat", "/etc/os-release"}
	remove := []string{"rm", "--", "/srv/project/example"}
	for _, tc := range []struct {
		name, module string
		argv         []string
		line         string
		stdin        []byte
		approval     content.Effect
		approve      bool
		allow        bool
		policy       content.EffectPolicy
		rule         content.InvocationRule
		reason       string
	}{
		{name: "stock list follows default policy", argv: list, allow: true},
		{name: "service inspector status", argv: []string{"systemctl", "show", "docker.service", "--no-pager"}, allow: true},
		{name: "service inspector uptime", argv: []string{"cat", "/proc/uptime"}, allow: true},
		{name: "service inspector journal", argv: []string{"journalctl", "-u", "docker.service", "-n", "200", "--no-pager", "-o", "short-iso"}, allow: true},
		{name: "docker runtime probe", module: "docker", argv: []string{"sh", "-c", "command -v docker"}, allow: true},
		{name: "docker container list", module: "docker", argv: []string{"docker", "ps", "-a", "--no-trunc", "--format", "{{json .}}"}, allow: true},
		{name: "same command from another module", module: "logs", argv: list, allow: true},
		{name: "recognized read follows default policy", argv: release, approval: content.EffectObserve, approve: true, allow: true},
		{name: "saved panel rule covers a recognized read", argv: release, allow: true, rule: content.InvocationRule{
			Selector: content.InvocationSelector{Exact: [][]string{release}}, GrantedUnder: content.EffectObserve, Decision: content.DecisionPermit,
		}},
		{
			name: "compound read always asks", line: "cat /proc/uptime; cat /proc/uptime",
			approval: content.EffectObserve, reason: "requires confirmation",
			policy: content.EffectPolicy{Observe: content.EffectRow{Decision: content.DecisionPermit}},
		},
		{
			name: "explicit refusal of stock read", argv: list, reason: "policy prohibits",
			policy: content.EffectPolicy{Observe: content.EffectRow{Decision: content.DecisionRefuse}},
		},
		{
			name: "scope excludes read", argv: release, reason: "requested resource",
			policy: content.EffectPolicy{Observe: content.EffectRow{Decision: content.DecisionPermit, Scopes: []content.GrantScope{
				{Kind: content.ResourcePath, ID: "/srv/project"},
			}}},
		},
		{name: "mutation approved", argv: remove, approval: content.EffectMutateDestructive, approve: true, allow: true},
		{name: "mutation declined", argv: remove, approval: content.EffectMutateDestructive, reason: "requires confirmation"},
		// A named mutation carries the class of what it does to this host and
		// still asks (nocx-e6kmg.45): `restart asks` was the line that pinned
		// `delegate` for a unit stopped right here.
		{
			name: "restart asks as a reversible mutation", argv: []string{"systemctl", "restart", "nginx"},
			approval: content.EffectMutateReversible, reason: "requires confirmation",
		},
		{
			name: "stop asks as a reversible mutation", argv: []string{"systemctl", "stop", "nginx"},
			approval: content.EffectMutateReversible, reason: "requires confirmation",
		},
		{
			name: "container stop asks as a reversible mutation", module: "docker", argv: []string{"docker", "stop", "web"},
			approval: content.EffectMutateReversible, reason: "requires confirmation",
		},
		{
			name: "container removal asks as destructive", module: "docker", argv: []string{"docker", "rm", "web"},
			approval: content.EffectMutateDestructive, reason: "requires confirmation",
		},
		{
			name: "masking a unit asks as destructive", argv: []string{"systemctl", "mask", "nginx"},
			approval: content.EffectMutateDestructive, reason: "requires confirmation",
		},
		{name: "docker run asks", argv: []string{"docker", "run", "image"}, approval: content.EffectDelegate, reason: "requires confirmation"},
		{
			name: "journal vacuum asks as destructive", argv: []string{"journalctl", "--vacuum-time=1d"},
			approval: content.EffectMutateDestructive, reason: "requires confirmation",
		},
		{name: "sudo asks", argv: []string{"sudo", "ls"}, approval: content.EffectDelegate, reason: "requires confirmation"},
		{name: "redirect asks", line: "cat x > f", approval: content.EffectDelegate, reason: "requires confirmation"},
		{name: "stdin script asks", argv: []string{"sh", "-s"}, stdin: []byte("echo example"), approval: content.EffectDelegate, reason: "requires confirmation"},
		{name: "stdin prevents a read default", argv: list, stdin: []byte("example"), approval: content.EffectDelegate, reason: "requires confirmation"},
		{name: "unknown asks", argv: []string{"unknown-command", "status"}, approval: content.EffectDelegate, reason: "requires confirmation"},
		{name: "opaque shell declined", argv: []string{"sh", "-c", "printf hi"}, approval: content.EffectDelegate, reason: "requires confirmation"},
		{
			name: "raw floor takes precedence", line: ":(){ :|:& };:", reason: "protected by the floor",
			policy: content.EffectPolicy{Delegate: content.EffectRow{Decision: content.DecisionPermit}},
		},
		{
			name: "invocation floor takes precedence", argv: []string{"cat", "/protected/config/private"}, reason: "protected by the floor",
			policy: content.EffectPolicy{Observe: content.EffectRow{Decision: content.DecisionPermit}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			_, registry, err := assistant.NewClientAndRegistry(logger, content.Floor{})
			if err != nil {
				t.Fatal(err)
			}
			db, err := content.Open(ctx, content.Config{
				Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
				Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			target := serverpanel.Request{
				Owner: 7, SessionID: "panel-policy-test", Host: "test host",
				Module: serverpanel.ModuleServices, ConnectionID: discovery.LocalTargetID,
			}
			if tc.module != "" {
				target.Module = tc.module
			}
			policyStore := assistant.NewGlobalPolicyStore(storage.NewDocumentStore(t.TempDir()), "server-panel-policy.json")
			if tc.policy.Observe.Decision != "" || tc.policy.Delegate.Decision != "" {
				if err := policyStore.SetPolicy(tc.policy); err != nil {
					t.Fatal(err)
				}
			}
			if tc.rule.Decision != "" {
				if _, err := policyStore.SetRule(tc.rule); err != nil {
					t.Fatal(err)
				}
			}
			floor := content.NewFloor("/protected/config", "")
			questions := make(chan assistant.EffectQuestion, 1)
			port := panelApproval(func(_ context.Context, question assistant.EffectQuestion) bool {
				questions <- question
				return tc.approve
			})
			effects := newPanelEffects(db.Ledger(), port, registry, func() content.EffectPolicy {
				return policyStore.Policy().WithFloor(floor)
			}, target)
			toasts := make(chan notify.Event, 1)
			effects.toast = func(_ context.Context, owner uint64, event notify.Event) error {
				if owner != target.Owner {
					t.Errorf("toast owner = %d, want %d", owner, target.Owner)
				}
				select {
				case toasts <- event:
				default:
					t.Error("operation raised more than one toast")
				}
				return nil
			}
			effects.runExec = func(_ context.Context, _ panelHelperClient, request serverpanel.ExecRequest) serverpanel.BridgeAnswer {
				if !tc.allow {
					t.Error("a denied command reached the helper")
				}
				if request.Line != tc.line || !slices.Equal(request.Argv, tc.argv) {
					t.Errorf("helper received an altered invocation: %+v", request)
				}
				return serverpanel.BridgeAnswer{Stdout: []byte("helper output")}
			}
			bridge := panelBridge{
				client: &panelTestHelper{done: make(chan struct{})}, lifetime: t.Context(), target: target, effects: effects,
			}
			socket, replies := openPolicySocket(t, ctx, target, bridge)
			args := map[string]any{}
			if tc.line != "" {
				args["line"] = tc.line
			} else {
				args["argv"] = tc.argv
			}
			if len(tc.stdin) != 0 {
				args["stdin"] = tc.stdin
			}
			if err := json.NewEncoder(socket).Encode(map[string]any{"op": "exec", "id": 1, "args": args}); err != nil {
				t.Fatal(err)
			}
			var result struct {
				Error  serverpanel.Failure
				Stdout []byte
			}
			if err := replies.Decode(&result); err != nil {
				t.Fatal(err)
			}
			select {
			case question := <-questions:
				if tc.approval == "" || question.Effect != tc.approval || question.Principal != assistant.ServerPanelPrincipal {
					t.Errorf("approval question = %+v, want %q", question, tc.approval)
				}
			default:
				if tc.approval != "" {
					t.Error("missing approval question")
				}
			}
			if tc.allow {
				if result.Error != "" || string(result.Stdout) != "helper output" || len(toasts) != 0 {
					t.Fatalf("exec reply = %+v, toasts = %d", result, len(toasts))
				}
				return
			}
			if result.Error != serverpanel.FailureDenied || len(result.Stdout) != 0 {
				t.Fatalf("refusal reply = %+v", result)
			}
			select {
			case toast := <-toasts:
				if !strings.Contains(toast.Body, tc.reason) || toast.Level != notify.LevelWarning {
					t.Errorf("refusal toast = %+v, want %q", toast, tc.reason)
				}
				// THE PROSE IS NOT THE WHOLE MESSAGE (nocx-e6kmg.48). `body` is
				// English this process minted, which no catalogue reaches, so
				// the same refusal travels as a code the renderer translates.
				// Every refusal in this table has one — a row that reached the
				// window without it would be English prose under a translated
				// title.
				wantCode := map[string]assistant.DenialCode{
					// None of these lines is covered by a standing rule: the
					// ask is the row's own default, which is a different
					// sentence from a rule that requires confirmation
					// (nocx-e6kmg.48 review).
					"requires confirmation":  assistant.DenialUnmatched,
					"policy prohibits":       assistant.DenialProhibited,
					"requested resource":     assistant.DenialScope,
					"protected by the floor": assistant.DenialFloor,
				}[tc.reason]
				if toast.Denial == nil || toast.Denial.Reason != string(wantCode) ||
					toast.Denial.Decision != string(content.DecisionRefuse) {
					t.Errorf("refusal toast code = %+v, want %q as refuse", toast.Denial, wantCode)
				}
			default:
				t.Error("refusal returned without a toast")
			}
			if !logtest.WaitFor(ctx, time.Second, func(record logtest.Record) bool {
				attrs := fmt.Sprint(record.Attrs)
				return record.Message == "server panel operation denied" &&
					strings.Contains(attrs, "panel_module="+target.Module) && strings.Contains(attrs, "subject=server-panel") &&
					strings.Contains(attrs, "operation=exec") && strings.Contains(attrs, "decision=") &&
					strings.Contains(attrs, tc.reason)
			}) {
				t.Error("missing policy refusal log")
			}
		})
	}
}

func openPolicySocket(t *testing.T, ctx context.Context, target serverpanel.Request, bridge serverpanel.Bridge) (net.Conn, *json.Decoder) {
	t.Helper()
	var child *policySocketChild
	var replies *json.Decoder
	source, err := serverpanel.New(serverpanel.Config{
		Executable: func() (string, string) { return "davish", "" },
		BridgeFor:  func(context.Context, serverpanel.Request) serverpanel.Bridge { return bridge },
		Spawn: func(ctx context.Context, _ []string, env []string) (serverpanel.Process, error) {
			values := make(map[string]string)
			for _, entry := range env {
				key, value, _ := strings.Cut(entry, "=")
				values[key] = value
			}
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", values["DAVISH_PANEL_SOCKET"])
			if err != nil {
				return nil, err
			}
			t.Cleanup(func() { _ = conn.Close() })
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return nil, err
			}
			hello := map[string]string{"op": "hello", "version": serverpanel.ComponentProtocol, "token": values["DAVISH_PANEL_TOKEN"]}
			if err := json.NewEncoder(conn).Encode(hello); err != nil {
				return nil, err
			}
			replies = json.NewDecoder(conn)
			var response map[string]string
			if err := replies.Decode(&response); err != nil {
				return nil, err
			}
			if response["op"] != "hello" || response["version"] != hello["version"] {
				return nil, fmt.Errorf("bridge handshake = %v", response)
			}
			child = &policySocketChild{Conn: conn, done: make(chan struct{})}
			return child, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })
	if url, reason, err := source.Bootstrap(ctx, target); err != nil || reason != "" || url == "" {
		t.Fatalf("bootstrap = %q, %q, %v", url, reason, err)
	}
	return child, replies
}

type policySocketChild struct {
	net.Conn
	done chan struct{}
	stop sync.Once
}

func (*policySocketChild) Stdout() io.ReadCloser {
	return io.NopCloser(strings.NewReader("http://127.0.0.1:45678/boot\n"))
}

func (c *policySocketChild) Kill() error {
	c.stop.Do(func() { close(c.done) })
	return nil
}

func (c *policySocketChild) Wait() error {
	<-c.done
	return nil
}
