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

func TestPrivilegedPanelExec_OverTheWireConformsToContract(t *testing.T) {
	bridgeSchema := panelExecWireSchema(t, "serverpanel", "bridge.schema.json")
	paramsSchema := panelExecWireSchema(t, "helper", "panel.exec.params.schema.json")
	systemctl := []string{"systemctl", "restart", "demo.service"}
	crontab := []string{"crontab", "-u", "root", "-"}
	for _, tc := range []struct {
		name, module      string
		privilege         proto.PanelExecPrivilege
		argv              []string
		stdin             []byte
		confirm, approved bool
		saved, floor      bool
		cancel, race      bool
		exit              int
		failure           serverpanel.Failure
		status            content.EntryStatus
		reason            string
	}{
		{name: "race admits one start", module: "services", privilege: proto.PanelSystemdUnit, argv: systemctl, confirm: true, approved: true, race: true, status: content.EntrySuccess},
		{name: "nonzero exit records failure", module: "cron", privilege: proto.PanelRootCrontab, argv: crontab, stdin: []byte("@daily /usr/bin/true\n"), confirm: true, approved: true, exit: 7, status: content.EntryFailure},
		{name: "cancellation revokes unused start", module: "services", privilege: proto.PanelSystemdUnit, argv: systemctl, confirm: true, approved: true, cancel: true, failure: serverpanel.FailureCancelled, status: content.EntryInterrupted},
		{name: "unavailable host broker", module: "cron", privilege: proto.PanelRootCrontab, argv: crontab, confirm: true, approved: true, failure: serverpanel.FailureUnsupported, status: content.EntryFailure},
		{name: "declined confirmation", module: "services", privilege: proto.PanelSystemdUnit, argv: systemctl, confirm: true, failure: serverpanel.FailureDenied, status: content.EntryInterrupted},
		{name: "saved rule refuses", module: "services", privilege: proto.PanelSystemdUnit, argv: systemctl, saved: true, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "policy prohibits"},
		{name: "floor refuses", module: "services", privilege: proto.PanelSystemdUnit, argv: []string{"systemctl", "restart", "mkfs-fixture.service"}, floor: true, failure: serverpanel.FailureDenied, status: content.EntryInterrupted, reason: "protected by the floor"},
		{name: "services intent from cron", module: "cron", privilege: proto.PanelSystemdUnit, argv: systemctl, failure: serverpanel.FailureDenied},
		{name: "services intent from logs", module: "logs", privilege: proto.PanelSystemdUnit, argv: systemctl, failure: serverpanel.FailureDenied},
		{name: "cron intent from services", module: "services", privilege: proto.PanelRootCrontab, argv: crontab, failure: serverpanel.FailureDenied},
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

			rootArgv := proto.PanelSudoArgv(tc.argv)
			store := assistant.NewGlobalPolicyStore(storage.NewDocumentStore(t.TempDir()), "server-panel-policy.json")
			if tc.saved {
				if _, err := store.SetRule(content.InvocationRule{
					Selector:     content.InvocationSelector{Exact: [][]string{rootArgv}},
					GrantedUnder: content.EffectDelegate, Decision: content.DecisionRefuse,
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
					policy = policy.WithFloor(content.NewFloor("", ""))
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
				digest := proto.DigestPanelSudoExec(params.Privilege, proto.PanelSudoArgv(params.Argv), params.Stdin)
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
			args := map[string]any{"argv": tc.argv, "privilege": tc.privilege}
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
				if !tc.confirm || q.Principal != assistant.ServerPanelPrincipal || q.Binding.Module != tc.module || q.Effect != content.EffectDelegate {
					t.Fatalf("unexpected approval: %+v", q)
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
					observed.Privilege != tc.privilege || !slices.Equal(observed.Argv, tc.argv) || !slices.Equal(observed.Stdin, tc.stdin) {
					t.Fatalf("helper received a different invocation: %s", emitted)
				}
				digest := proto.DigestPanelSudoExec(tc.privilege, rootArgv, tc.stdin)
				invocation := proto.PanelSudoInvocation{PanelSudoRef: *observed.Sudo, Digest: digest}
				assertNoPanelSudoPassword(t, ctx, engine, invocation)
				relay.mu.Lock()
				pending := len(relay.panel)
				relay.mu.Unlock()
				if pending != 0 {
					t.Fatal("helper grant remained registered after exec settled")
				}
			}
			checkPanelExecLedger(t, ctx, db, tc.status, target)
		})
	}
}

func checkPanelExecLedger(t *testing.T, ctx context.Context, db content.ContentDB, want content.EntryStatus, target serverpanel.Request) {
	t.Helper()
	rows, err := db.Ledger().ListEntries(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want == "" {
		if len(rows) != 0 {
			t.Fatal("cross-module request reached the effect ledger")
		}
		return
	}
	if len(rows) != 1 || rows[0].Status != want {
		t.Fatalf("want one %s ledger entry, got %+v", want, rows)
	}
	var attribution struct{ Principal, Module, SessionID string }
	if err := json.Unmarshal([]byte(rows[0].Payload), &attribution); err != nil ||
		attribution.Principal != string(assistant.ServerPanelPrincipal) || attribution.Module != target.Module || attribution.SessionID != target.SessionID {
		t.Fatalf("incorrect ledger attribution: %+v (%v)", attribution, err)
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
		Stdin: []byte("@daily /usr/bin/true\n"), Privilege: proto.PanelRootCrontab,
		Sudo: &proto.PanelSudoRef{OperationID: panelSudoID(), Attempt: proto.PanelSudoAttemptPrefix + panelSudoID()},
	}
	wire, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	assertPanelExecSchema(t, panelExecWireSchema(t, "helper", "panel.exec.params.schema.json"), wire)
}
