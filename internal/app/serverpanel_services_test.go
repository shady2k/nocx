package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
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
)

func TestServicesPolicyOverPanelSocket(t *testing.T) {
	list := []string{"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--output=json"}
	plain := []string{"systemctl", "list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend"}
	status := []string{
		"systemctl", "show", "getty@tty1.service", "--no-pager", "-p",
		"Description,LoadState,ActiveState,SubState,UnitFileState,ActiveEnterTimestampMonotonic,MainPID,MemoryCurrent,NRestarts,Result,FragmentPath,TriggeredBy",
	}
	uptime := []string{"cat", "/proc/uptime"}
	journal := []string{"journalctl", "-u", "getty@tty1.service", "-n", "200", "--no-pager", "-o", "short-iso"}
	otherUnit := append([]string(nil), status...)
	otherUnit[2] = "getty.socket"
	for _, tc := range []struct {
		name, connection, module string
		argv                     []string
		line                     string
		stdin                    []byte
		refuseRead, allow        bool
		approval                 content.Effect
		approve, refuseWrite     bool
		readScope                string
		reason                   string
		inspector                bool
	}{
		{name: "local list", connection: discovery.LocalTargetID, argv: list, allow: true},
		{name: "ssh list", connection: "remote", argv: list, allow: true},
		{name: "plain list", argv: plain, allow: true},
		{name: "plain list in logs", module: "logs", argv: plain, approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "plain list with stdin", argv: plain, stdin: []byte("input"), approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "plain list shell line", line: strings.Join(plain, " "), approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "plain list explicit refusal", argv: plain, refuseRead: true, reason: "policy prohibits"},
		{name: "plain list outside project scope", argv: plain, readScope: "/srv/project", reason: "requested resource"},
		{name: "Inspector on a clean profile", inspector: true, allow: true},
		{name: "Inspector in the wrong module", module: "logs", argv: status, approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "Inspector with stdin", argv: status, stdin: []byte("input"), approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "Inspector nonstandard properties", argv: append(append([]string{}, status[:5]...), "Environment"), approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "Inspector non-service unit", argv: otherUnit, approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "Inspector explicit refusal", argv: journal, refuseRead: true, reason: "policy prohibits"},
		{name: "Inspector resource scope", argv: uptime, readScope: "/srv/project", reason: "requested resource"},
		{name: "opaque shell", argv: []string{"sh", "-c", "printf hi; unknown-program"}, reason: "could not safely determine"},
		{name: "Docker version", module: "docker", argv: []string{"docker", "--version"}, allow: true},
		{name: "Podman version", module: "docker", argv: []string{"podman", "--version"}, allow: true},
		{name: "Docker list", module: "docker", argv: []string{"docker", "ps", "-a", "--no-trunc", "--format", "{{json .}}"}, allow: true},
		{name: "Docker stats", module: "docker", argv: []string{"docker", "stats", "--no-stream", "--no-trunc", "--format", "{{json .}}"}, allow: true},
		{name: "Podman stats", module: "docker", argv: []string{"podman", "stats", "--no-stream", "--no-trunc", "--format", "{{.ID}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.PIDs}}"}, allow: true},
		{name: "Docker version from Services", argv: []string{"docker", "--version"}, approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "restart approved", argv: []string{"systemctl", "restart", "cron.service"}, approval: content.EffectMutateReversible, approve: true, allow: true},
		{name: "restart declined", argv: []string{"systemctl", "restart", "cron.service"}, approval: content.EffectMutateReversible, reason: "requires confirmation"},
		{name: "restart prohibited", argv: []string{"systemctl", "restart", "cron.service"}, refuseWrite: true, reason: "policy prohibits"},
		{name: "other read", argv: []string{"cat", "/etc/shadow"}, approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "other query", argv: []string{"systemctl", "list-unit-files"}, approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "other module", module: "logs", argv: list, approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "stdin", argv: list, stdin: []byte("input"), approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "shell line", line: strings.Join(list, " "), approval: content.EffectObserve, reason: "requires confirmation"},
		{name: "explicit refusal", argv: list, refuseRead: true, reason: "policy prohibits"},
		{name: "project scope excludes host units", argv: list, readScope: "/srv/project", reason: "requested resource"},
		{name: "host-wide scope includes host units", argv: list, readScope: "/", allow: true},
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
				Owner: 7, SessionID: "services-test", Host: "test host",
				Module: serverpanel.ModuleServices, ConnectionID: discovery.LocalTargetID,
			}
			if tc.connection != "" {
				target.ConnectionID = tc.connection
			}
			if tc.module != "" {
				target.Module = tc.module
			}
			var policy content.EffectPolicy
			if tc.readScope != "" {
				policy.Observe = content.EffectRow{Decision: content.DecisionAsk, Scopes: []content.GrantScope{
					{Kind: content.ResourcePath, ID: tc.readScope},
				}}
			}
			if tc.refuseRead {
				policy = policy.WithRule(content.InvocationRule{
					Selector: content.InvocationSelector{Exact: [][]string{tc.argv}}, Decision: content.DecisionRefuse,
				})
			}
			if tc.refuseWrite {
				policy.MutateReversible.Decision = content.DecisionRefuse
			}
			questions := make(chan assistant.EffectQuestion, 1)
			port := panelApproval(func(_ context.Context, question assistant.EffectQuestion) bool {
				if tc.inspector {
					t.Errorf("Inspector asked for approval: %s", question.Effect)
					return false
				}
				questions <- question
				return tc.approve
			})
			effects := newPanelEffects(db.Ledger(), port, registry, func() content.EffectPolicy { return policy }, target)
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
				if tc.inspector {
					return serverpanel.BridgeAnswer{Stdout: []byte(map[string]string{
						"systemctl": "ActiveState=active", "cat": "73.0 19.0", "journalctl": "fixture journal entry",
					}[request.Argv[0]])}
				}
				return serverpanel.BridgeAnswer{Stdout: []byte("ssh.service")}
			}
			bridge := panelBridge{
				client: &panelTestHelper{done: make(chan struct{})}, lifetime: t.Context(), target: target, effects: effects,
			}
			socket, replies := openServicesSocket(t, ctx, target, bridge)
			if tc.inspector {
				for i, step := range []struct {
					argv []string
					want string
				}{{status, "ActiveState=active"}, {uptime, "73.0 19.0"}, {journal, "fixture journal entry"}} {
					id := i + 1
					if err := json.NewEncoder(socket).Encode(map[string]any{
						"op": "exec", "id": id, "args": map[string]any{"argv": step.argv},
					}); err != nil {
						t.Fatal(err)
					}
					var result struct {
						ID     int
						Error  serverpanel.Failure
						Stdout []byte
					}
					if err := replies.Decode(&result); err != nil {
						t.Fatal(err)
					}
					if result.ID != id || result.Error != "" || string(result.Stdout) != step.want {
						t.Errorf("Inspector reply %d = %+v, want %q", id, result, step.want)
					}
				}
				if len(toasts) != 0 {
					t.Error("Inspector triggered a refusal toast")
				}
				return
			}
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
				if question.Effect != tc.approval || question.Principal != assistant.ServerPanelPrincipal {
					t.Errorf("approval question = %+v, want %q", question, tc.approval)
				}
			default:
				if tc.approval != "" {
					t.Error("missing approval question")
				}
			}
			if tc.allow {
				if result.Error != "" || string(result.Stdout) != "ssh.service" || len(toasts) != 0 {
					t.Fatalf("list reply = %+v, toasts = %d", result, len(toasts))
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

func openServicesSocket(t *testing.T, ctx context.Context, target serverpanel.Request, bridge serverpanel.Bridge) (net.Conn, *json.Decoder) {
	t.Helper()
	var child *servicesSocketChild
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
			hello := map[string]string{"op": "hello", "version": "davish-panel-v4", "token": values["DAVISH_PANEL_TOKEN"]}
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
			child = &servicesSocketChild{Conn: conn, done: make(chan struct{})}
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

type servicesSocketChild struct {
	net.Conn
	done chan struct{}
	stop sync.Once
}

func (*servicesSocketChild) Stdout() io.ReadCloser {
	return io.NopCloser(strings.NewReader("http://127.0.0.1:45678/boot\n"))
}

func (c *servicesSocketChild) Kill() error {
	c.stop.Do(func() { close(c.done) })
	return nil
}

func (c *servicesSocketChild) Wait() error {
	<-c.done
	return nil
}
