package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/panel"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/transport"
)

// Keep the real dispatch and reverse carrier. Substitute only for the host command.
type panelExecTestService struct {
	panel.Service
	call func(context.Context, string, json.RawMessage) (any, error)
}

func (s panelExecTestService) Call(ctx context.Context, op string, params json.RawMessage) (any, error) {
	return s.call(ctx, op, params)
}

// Davish internal/security/root.go (rootReportLine)
const davishRootReportFixture = `echo --journal--; journalctl -u ssh -u sshd --since '-7 days' --no-pager -o short-iso 2>/dev/null | grep -E 'Accepted |Failed password|Invalid user' | tail -n 5000` +
	`; echo --authlog--; [ -r /var/log/auth.log ] && grep -hE 'sshd.*(Accepted |Failed password|Invalid user)' /var/log/auth.log | tail -n 5000` +
	`; echo --lastb--; lastb -n 20 -i -w 2>&1 | grep -v '^$' | grep -v '^btmp begins'` +
	`; echo --ufw--; command -v ufw >/dev/null && { echo INSTALLED; ufw status 2>&1 | head -n 1000; }` +
	`; echo --f2b--; command -v fail2ban-client >/dev/null && { echo INSTALLED; fail2ban-client status sshd 2>&1 | head -n 30; }` +
	`; true`

// The fragments match the backup path in Davish internal/fs/root.go (rootSaveCommand)
const davishRootSaveFixture = `set -e; if test -e /etc/panel-fixture.conf.bak-20261214T120000Z; then exit 73; fi; ` +
	`cp -p -- /etc/panel-fixture.conf /etc/panel-fixture.conf.bak-20261214T120000Z; ` +
	`t=$(mktemp /etc/.panel-fixture.conf.davish-XXXXXX); trap 'rm -f -- "$t"' EXIT; ` +
	`cat > "$t"; chown -h 0:4 -- "$t"; test -f "$t"; test ! -h "$t"; chmod 2640 -- "$t"; mv -f -- "$t" /etc/panel-fixture.conf`

func TestPrivilegedPanelExec_OverTheWireConformsToContract(t *testing.T) {
	bridgeSchema := panelExecWireSchema(t, "serverpanel", "bridge.schema.json")
	paramsSchema := panelExecWireSchema(t, "helper", "panel.exec.params.schema.json")
	systemctl := []string{"systemctl", "restart", "demo.service"}
	crontab := []string{"crontab", "-u", "root", "-"}
	for _, tc := range []struct {
		name, module, line string
		argv               []string
		stdin              []byte
		confirm, approved  bool
		saved              content.Decision
		floor              bool
		cancel, race       bool
		repeat             bool
		exit               int
		failure            serverpanel.Failure
		status             content.EntryStatus
		reason             string
	}{
		{name: "race admits one start", module: "services", argv: systemctl, confirm: true, approved: true, race: true, status: content.EntrySuccess},
		{name: "nonzero exit records failure", module: "cron", argv: crontab, stdin: []byte("@daily /usr/bin/true\n"), confirm: true, approved: true, exit: 7, status: content.EntryFailure},
		{name: "cancellation revokes unused start", module: "services", argv: systemctl, confirm: true, approved: true, cancel: true, failure: serverpanel.FailureCancelled, status: content.EntryInterrupted},
		{name: "unavailable host broker", module: "cron", argv: crontab, confirm: true, approved: true, failure: serverpanel.FailureUnsupported, status: content.EntryFailure},
		{name: "declined confirmation", module: "services", argv: systemctl, confirm: true, failure: serverpanel.FailureDenied, status: content.EntryInterrupted},
		{name: "saved rule refuses", module: "services", argv: systemctl, saved: content.DecisionRefuse, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "policy prohibits"},
		{name: "floor refuses", module: "services", argv: []string{"systemctl", "restart", "mkfs-fixture.service"}, floor: true, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "protected by the floor"},
		{name: "command outside former allowlist", module: "nginx", argv: []string{"nginx", "-t"}, confirm: true, approved: true, status: content.EntrySuccess},
		{name: "saved permit still asks on consecutive requests", module: "logs", argv: []string{"cat", "/var/log/panel-fixture"}, saved: content.DecisionPermit, confirm: true, approved: true, repeat: true, status: content.EntrySuccess},
		{name: "opaque shell argv refused", module: "cron", argv: []string{"/bin/sh", "-c", "printf fixture"}, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "clustered shell option refused", module: "cron", argv: []string{"/bin/bash", "-ec", "printf fixture"}, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "nested shell in line refused", module: "cron", line: "id && sh -c 'printf fixture'", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell evaluation refused", module: "cron", line: "eval 'printf fixture'", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell source refused", module: "cron", line: "source /tmp/panel-fixture.sh", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell dot command refused", module: "cron", line: ". /tmp/panel-fixture.sh", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell stdin refused", module: "cron", argv: []string{"/bin/sh"}, stdin: []byte("printf fixture\n"), failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell after output redirection refused", module: "cron", line: "2>/dev/null /bin/sh", stdin: []byte("printf fixture\n"), failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell after input redirection refused", module: "cron", line: "</dev/null sh -c 'printf fixture'", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell in pipeline refused", module: "cron", line: "printf 'fixture' | /bin/sh", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "shell with script operand refused", module: "cron", argv: []string{"/bin/sh", "/tmp/panel-fixture.sh"}, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "grouped shell refused", module: "cron", line: "(/bin/sh)", stdin: []byte("printf fixture\n"), failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "nice shell refused", module: "cron", line: "nice /bin/sh", stdin: []byte("printf fixture\n"), failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "env embedded shell refused", module: "cron", line: "env -S 'sh -c printf'", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "timed shell refused", module: "cron", line: "time sh -c 'printf fixture'", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "xargs shell refused", module: "cron", line: "xargs sh -c 'printf fixture'", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "davish privileged security report", module: "security", line: davishRootReportFixture, floor: true, confirm: true, approved: true, status: content.EntrySuccess},
		{name: "davish disk xargs measurement", module: "disk", line: "xargs -r du -ck", floor: true, confirm: true, approved: true, status: content.EntrySuccess},
		{name: "davish root-save with stdin and backup", module: "files", line: davishRootSaveFixture, stdin: []byte("fixture data"), floor: true, confirm: true, approved: true, status: content.EntrySuccess},
		{name: "find with current directory and ctime", module: "disk", line: "find . -ctime +7", confirm: true, approved: true, status: content.EntrySuccess},
		{name: "stat dot path with format", module: "cron", line: "stat /etc/cron.d/. -c '%a'", confirm: true, approved: true, status: content.EntrySuccess},
		{name: "wrapped shell refused", module: "cron", line: "MODE=fixture env timeout 2 nohup sh -c 'printf fixture'", failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "opaque to the floor"},
		{name: "wrapped ordinary command asks", module: "disk", line: "timeout 2 find . -ctime +7", confirm: true, approved: true, status: content.EntrySuccess},
		{name: "multiline command asks", module: "cron", line: "id\nwhoami", confirm: true, approved: true, status: content.EntrySuccess},
		{name: "root crontab backup", module: "cron", line: "crontab -u root -l > /root/.crontab.bak-fixture && crontab -u root -", stdin: []byte("@daily /usr/bin/true\n"), floor: true, confirm: true, approved: true, race: true, status: content.EntrySuccess},
		{name: "floor refuses pipeline command", module: "cron", line: "crontab -u root -l | mkfs-fixture", floor: true, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "protected by the floor"},
		{name: "floor refuses redirection into protected state", module: "cron", line: "crontab -u root -l > /tmp/nocx-fixture-config/backup && crontab -u root -", floor: true, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "protected by the floor"},
		{name: "invalid shell line", module: "cron", line: "crontab -u root -l && '", failure: serverpanel.FailureDenied, reason: "could not be validated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, registry, registryErr := assistant.NewClientAndRegistry(logger, content.Floor{})
			if registryErr != nil {
				t.Fatal(registryErr)
			}
			db, dbErr := content.Open(ctx, content.Config{
				Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
				Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
			})
			if dbErr != nil {
				t.Fatal(dbErr)
			}
			t.Cleanup(func() { _ = db.Close() })

			ws := transport.NewWSServer(logger, session.New(logger, nil))
			ws.SetRemoteSudoHost(&helperRegistry{})
			if err := ws.Start(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ws.Stop(context.Background()) })
			window := dialTraceWSServer(t, ws)
			deadline, _ := ctx.Deadline()
			if err := window.SetReadDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			fileApprovalRPC(t, window, 1, "settings.describe", map[string]any{})
			readFileApprovalFrame(t, window, "", 1)

			argv := tc.argv
			if tc.line != "" {
				argv = []string{"/bin/sh", "-c", tc.line}
			}
			rootArgv := proto.PanelSudoArgv(argv)
			store := assistant.NewGlobalPolicyStore(storage.NewDocumentStore(t.TempDir()), "server-panel-policy.json")
			if tc.saved != "" {
				if _, err := store.SetRule(content.InvocationRule{
					Selector:     content.InvocationSelector{Exact: [][]string{rootArgv}},
					GrantedUnder: content.EffectDelegate, Decision: tc.saved,
				}); err != nil {
					t.Fatal(err)
				}
			}
			target := serverpanel.Request{Owner: 1, SessionID: "exec-pane", Module: tc.module, Host: "test host", ConnectionID: "test-generation"}
			questions := make(chan assistant.EffectQuestion, 1)
			effects := newPanelEffects(db.Ledger(), panelApproval(func(_ context.Context, q assistant.EffectQuestion) bool {
				questions <- q
				return tc.approved
			}), registry, func() content.EffectPolicy {
				policy := store.Policy()
				if tc.floor {
					policy = policy.WithFloor(content.NewFloor("/tmp/nocx-fixture-config", ""))
				}
				return policy
			}, target)
			denials := make(chan string, 1)
			effects.toast = func(_ context.Context, _ uint64, event notify.Event) error {
				denials <- event.Body
				return nil
			}

			relay := &remoteSudoRelay{}
			effects.sudoRelay = relay
			effects.sudoIssuer = ws.OpenPanelSudo
			dispatched := make(chan json.RawMessage, 1)
			service := panelExecTestService{call: func(runCtx context.Context, op string, wire json.RawMessage) (any, error) {
				dispatched <- wire
				if tc.failure == serverpanel.FailureUnsupported {
					return (panel.Service{}).Call(runCtx, op, wire)
				}
				if tc.cancel {
					<-runCtx.Done()
					return nil, runCtx.Err()
				}
				var params proto.PanelExecParams
				if err := json.Unmarshal(wire, &params); err != nil || params.Sudo == nil {
					return nil, fmt.Errorf("helper received an invalid privileged invocation: %s", wire)
				}
				engine, ok := host.ConnectionFrom(runCtx).(*host.Host)
				if !ok {
					return nil, fmt.Errorf("missing helper carrier")
				}
				argv := params.Argv
				if params.Line != "" {
					argv = []string{"/bin/sh", "-c", params.Line}
				}
				digest := proto.DigestPanelSudoExec(params.Privilege, proto.PanelSudoArgv(argv), params.Stdin)
				invocation := proto.PanelSudoInvocation{PanelSudoRef: *params.Sudo, Digest: digest}
				starts := 1
				if tc.race {
					starts = 12
				}
				if err := racePanelExecStarts(runCtx, engine, invocation, starts); err != nil {
					return nil, err
				}
				return proto.PanelExecResult{Exit: tc.exit, Stdout: []byte("fixture"), Stderr: []byte{}}, nil
			}}
			peer, engine := openPanelSudoCarrier(t, relay.handlers(), logtest.Slog(t), service)
			socket, replies := openPolicySocket(t, ctx, target, panelBridge{client: peer, target: target, lifetime: ctx, effects: effects})
			args := map[string]any{"privilege": proto.PanelExecRoot}
			if tc.line != "" {
				args["line"] = tc.line
			} else {
				args["argv"] = tc.argv
			}
			if len(tc.stdin) > 0 {
				args["stdin"] = tc.stdin
			}
			request, err := json.Marshal(map[string]any{"op": "exec", "id": 1, "args": args})
			if err != nil {
				t.Fatal(err)
			}
			assertPanelExecSchema(t, bridgeSchema, request)
			encoder := json.NewEncoder(socket)
			if err := encoder.Encode(json.RawMessage(request)); err != nil {
				t.Fatal(err)
			}
			var emitted json.RawMessage
			if tc.cancel {
				select {
				case emitted = <-dispatched:
				case <-ctx.Done():
					t.Fatal("no helper dispatch to cancel")
				}
				if err := encoder.Encode(map[string]any{"op": "exec.cancel", "id": 1}); err != nil {
					t.Fatal(err)
				}
			}
			var wire json.RawMessage
			if err := replies.Decode(&wire); err != nil {
				t.Fatal(err)
			}
			assertPanelExecSchema(t, bridgeSchema, wire)
			var reply struct {
				Op     string
				ID     uint32
				Error  serverpanel.Failure
				Exit   int
				Stdout []byte
				Stderr []byte
			}
			if err := json.Unmarshal(wire, &reply); err != nil ||
				reply.Op != "exec" || reply.ID != 1 || reply.Error != tc.failure || reply.Exit != tc.exit {
				t.Fatalf("unexpected bridge reply: %s", wire)
			}
			if tc.failure == "" && string(reply.Stdout) != "fixture" {
				t.Fatalf("helper output missing: %s", wire)
			}

			select {
			case q := <-questions:
				if !tc.confirm || q.Principal != assistant.ServerPanelPrincipal || q.Binding.Module != tc.module || q.Effect != content.EffectDelegate || !q.Invocation.AskEveryTime ||
					!slices.EqualFunc(q.Invocation.Commands, [][]string{rootArgv}, slices.Equal) {
					t.Fatalf("unexpected approval: %+v", q)
				}
				var preview struct{ Command string }
				if err := json.Unmarshal(q.Arguments, &preview); err != nil || preview.Command != shellintegration.QuoteAgentArgv(rootArgv) {
					t.Fatalf("approval did not show the command being executed: %s", q.Arguments)
				}
				if tc.saved == content.DecisionPermit {
					rules := store.Policy().Rules
					if len(rules) != 1 || !rules[0].Matches(q.Invocation) {
						t.Fatal("saved permit did not match the protected invocation")
					}
				}
			default:
				if tc.confirm {
					t.Fatal("missing server-panel delegation approval")
				}
			}
			if tc.reason != "" {
				select {
				case reason := <-denials:
					if !strings.Contains(strings.ToLower(reason), tc.reason) {
						t.Fatalf("denial reason %q does not name %q", reason, tc.reason)
					}
				default:
					t.Fatal("policy refusal was not visible")
				}
			}
			if emitted == nil {
				select {
				case emitted = <-dispatched:
				default:
				}
			}
			if (emitted != nil) != tc.approved {
				t.Fatal("helper dispatch did not follow approval")
			}
			if emitted != nil {
				assertPanelExecSchema(t, paramsSchema, emitted)
				var observed proto.PanelExecParams
				if err := json.Unmarshal(emitted, &observed); err != nil || observed.Sudo == nil ||
					observed.Privilege != proto.PanelExecRoot || observed.Line != tc.line || !slices.Equal(observed.Argv, tc.argv) || !slices.Equal(observed.Stdin, tc.stdin) {
					t.Fatalf("helper received a different invocation: %s", emitted)
				}
				digest := proto.DigestPanelSudoExec(proto.PanelExecRoot, rootArgv, tc.stdin)
				invocation := proto.PanelSudoInvocation{PanelSudoRef: *observed.Sudo, Digest: digest}
				assertNoPanelSudoPassword(t, ctx, engine, invocation)
				relay.mu.Lock()
				pending := len(relay.panel)
				relay.mu.Unlock()
				if pending != 0 {
					t.Fatal("helper grant remained registered after exec settled")
				}
			}
			count := 1
			if tc.repeat {
				count++
				if err := encoder.Encode(map[string]any{"op": "exec", "id": 2, "args": args}); err != nil {
					t.Fatal(err)
				}
				if err := replies.Decode(&wire); err != nil {
					t.Fatal(err)
				}
				assertPanelExecSchema(t, bridgeSchema, wire)
				if err := json.Unmarshal(wire, &reply); err != nil || reply.ID != 2 || reply.Error != "" || string(reply.Stdout) != "fixture" {
					t.Fatalf("unexpected second reply: %s", wire)
				}
				select {
				case q := <-questions:
					if !q.Invocation.AskEveryTime || !slices.EqualFunc(q.Invocation.Commands, [][]string{rootArgv}, slices.Equal) {
						t.Fatalf("unexpected second approval: %+v", q)
					}
				default:
					t.Fatal("second request skipped approval")
				}
				first, second := proto.PanelExecParams{}, proto.PanelExecParams{}
				if err := json.Unmarshal(emitted, &first); err != nil || first.Sudo == nil {
					t.Fatalf("invalid first grant: %v", err)
				}
				select {
				case wire := <-dispatched:
					if err := json.Unmarshal(wire, &second); err != nil || second.Sudo == nil || *first.Sudo == *second.Sudo {
						t.Fatalf("second dispatch did not have a fresh grant: %v", err)
					}
				default:
					t.Fatal("second request did not dispatch")
				}
			}
			checkPanelExecLedger(t, ctx, db, tc.status, target, count)
		})
	}
}

func checkPanelExecLedger(t *testing.T, ctx context.Context, db content.ContentDB, want content.EntryStatus, target serverpanel.Request, count int) {
	t.Helper()
	rows, err := db.Ledger().ListEntries(ctx, count+1)
	if err != nil {
		t.Fatal(err)
	}
	if want == "" {
		if len(rows) != 0 {
			t.Fatal("unadmitted request reached the effect ledger")
		}
		return
	}
	if len(rows) != count {
		t.Fatalf("want %d ledger entries, got %+v", count, rows)
	}
	for _, row := range rows {
		var attribution struct{ Principal, Module, SessionID string }
		if err := json.Unmarshal([]byte(row.Payload), &attribution); err != nil || row.Status != want ||
			attribution.Principal != string(assistant.ServerPanelPrincipal) || attribution.Module != target.Module || attribution.SessionID != target.SessionID {
			t.Fatalf("incorrect ledger entry: %s %+v (%v)", row.Status, attribution, err)
		}
	}
}

func racePanelExecStarts(ctx context.Context, engine *host.Host, invocation proto.PanelSudoInvocation, count int) error {
	ready := make(chan struct{}, count)
	start := make(chan struct{})
	type reply struct {
		proto.SudoStartResult
		err error
	}
	results := make(chan reply, count)
	for range count {
		go func() {
			ready <- struct{}{}
			<-start
			var result proto.SudoStartResult
			err := engine.Ask(ctx, proto.ServiceSession, proto.OpCheckSudoStart, proto.SudoCheckStartRequest{Panel: &invocation}, &result)
			results <- reply{result, err}
		}()
	}
	for range count {
		<-ready
	}
	close(start)
	var admitted int
	var responseErr error
	for range count {
		result := <-results
		if result.err != nil {
			responseErr = result.err
		}
		if result.Started {
			admitted++
		}
	}
	if responseErr != nil {
		return responseErr
	}
	if admitted != 1 {
		return fmt.Errorf("one start grant admitted %d of %d requests", admitted, count)
	}
	return nil
}

func panelExecWireSchema(t *testing.T, path ...string) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.UseRegexpEngine(func(pattern string) (jsonschema.Regexp, error) {
		return regexp.Compile(strings.ReplaceAll(pattern, `\u0000`, `\x00`))
	})
	schema, err := compiler.Compile(filepath.Join(append([]string{contractDir}, path...)...))
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func assertPanelExecSchema(t *testing.T, schema *jsonschema.Schema, wire []byte) {
	t.Helper()
	var instance any
	if err := json.Unmarshal(wire, &instance); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(instance); err != nil {
		t.Fatalf("wire contract rejected %s: %v", wire, err)
	}
}

func TestPrivilegedPanelExec_DTOConformsToContract(t *testing.T) {
	params := proto.PanelExecParams{
		Argv:  []string{"crontab", "-u", "root", "-"},
		Stdin: []byte("@daily /usr/bin/true\n"), Privilege: proto.PanelExecRoot,
		Sudo: &proto.PanelSudoRef{OperationID: panelSudoID(), Attempt: proto.PanelSudoAttemptPrefix + panelSudoID()},
	}
	wire, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	assertPanelExecSchema(t, panelExecWireSchema(t, "helper", "panel.exec.params.schema.json"), wire)
}
