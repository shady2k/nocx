package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/transport"
)

type panelSudoTestHelper struct {
	panelTestHelper
	open func(context.Context, proto.PanelStreamParams, func([]byte) bool) (proto.PanelStreamEnd, error)
}

func (h *panelSudoTestHelper) OpenPanelStream(ctx context.Context, params proto.PanelStreamParams, emit func([]byte) bool) (proto.PanelStreamEnd, error) {
	return h.open(ctx, params, emit)
}

func TestPanelSudoStreamUsesSharedPermissionAndCancelsOnSocketRequest(t *testing.T) {
	for _, tc := range []struct {
		name        string
		approve     bool
		ruleRefuses bool
		protectFile bool
		source      string
		logTarget   string
	}{
		{name: "approval declined"},
		{name: "approval granted", approve: true},
		{name: "saved rule refuses journal", ruleRefuses: true},
		{name: "saved rule refuses docker", ruleRefuses: true, source: "docker", logTarget: "nocx"},
		{name: "saved rule refuses file", ruleRefuses: true, source: "file", logTarget: "/var/log/nocx.log"},
		{name: "floor refuses protected file", protectFile: true, source: "file", logTarget: "/private-nocx/nocx.log"},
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
			target := serverpanel.Request{Owner: 7, SessionID: "pane", Host: "remote host", Module: "logs", ConnectionID: "remote"}
			questions := make(chan assistant.EffectQuestion, 1)
			source, logTarget := tc.source, tc.logTarget
			if source == "" {
				source, logTarget = "journal", "nocx.service"
			}
			refusedByPolicy := tc.ruleRefuses || tc.protectFile
			var policy content.EffectPolicy
			if tc.protectFile {
				policy = policy.WithFloor(content.NewFloor("/private-nocx", ""))
			}
			if tc.ruleRefuses {
				policy.Rules = []content.InvocationRule{{
					Selector: content.InvocationSelector{Exact: [][]string{
						proto.PanelSudoArgv(proto.PanelLogsArgv(proto.PanelStreamParams{Kind: "logs.follow", Source: source, Target: logTarget})),
					}},
					GrantedUnder: content.EffectDelegate, Decision: content.DecisionRefuse,
				}}
			}
			effects := newPanelEffects(db.Ledger(), panelApproval(func(_ context.Context, q assistant.EffectQuestion) bool {
				questions <- q
				return tc.approve
			}), registry, func() content.EffectPolicy { return policy }, target)
			issued := make(chan string, 1)
			revoked := make(chan struct{})
			effects.sudoRelay = &remoteSudoRelay{}
			effects.sudoIssuer = func(_ context.Context, binding assistant.EffectBinding, attempt, _ string) (transport.RemoteSudoCallbacks, func(), error) {
				if binding.Session != target.SessionID || binding.Connection != target.ConnectionID ||
					binding.Owner != target.Owner || binding.Module != target.Module || !proto.ValidPanelSudoAttempt(attempt) {
					t.Errorf("wrong sudo binding %+v", binding)
				}
				issued <- attempt
				return transport.RemoteSudoCallbacks{}, func() { close(revoked) }, nil
			}
			peer := &panelSudoTestHelper{panelTestHelper: panelTestHelper{done: make(chan struct{})}}
			peer.open = func(ctx context.Context, params proto.PanelStreamParams, emit func([]byte) bool) (proto.PanelStreamEnd, error) {
				attempt := <-issued
				if params.Sudo == nil || params.Sudo.Attempt != attempt || !proto.ValidPanelStreamID(params.Sudo.OperationID) ||
					params.Kind != "logs.follow" || params.Source != source || params.Target != logTarget {
					t.Errorf("wrong sudo stream params %+v", params)
					return proto.PanelStreamEnd{}, errors.New("wrong params")
				}
				emit([]byte("log entry"))
				<-ctx.Done()
				return proto.PanelStreamEnd{}, ctx.Err()
			}
			socket, replies := openPolicySocket(t, ctx, target, panelBridge{client: peer, lifetime: t.Context(), target: target, effects: effects})
			frames := json.NewEncoder(socket)
			if sendErr := frames.Encode(map[string]any{"op": "stream.open", "id": 41, "kind": "logs.follow", "args": map[string]any{"kind": source, "target": logTarget, "asRoot": true}}); sendErr != nil {
				t.Fatal(sendErr)
			}
			var result struct {
				Op    string
				Error serverpanel.Failure
				Data  []byte
			}
			if decodeErr := replies.Decode(&result); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			select {
			case q := <-questions:
				if refusedByPolicy || q.Principal != assistant.ServerPanelPrincipal || q.Tool != "session.run" || q.Binding.Module != target.Module {
					t.Errorf("wrong approval question %+v", q)
				}
			default:
				if !refusedByPolicy {
					t.Fatal("no shared approval")
				}
			}
			if !tc.approve {
				if result.Op != "stream.end" || result.Error != serverpanel.FailureDenied || len(issued) != 0 {
					t.Fatalf("refusal reached the sudo owner: %+v", result)
				}
				return
			}
			if result.Op != "stream.data" || string(result.Data) != "log entry" {
				t.Fatalf("stream output: %+v", result)
			}
			if sendErr := frames.Encode(map[string]any{"op": "stream.cancel", "id": 41}); sendErr != nil {
				t.Fatal(sendErr)
			}
			if decodeErr := replies.Decode(&result); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			if result.Op != "stream.end" || result.Error != serverpanel.FailureCancelled {
				t.Fatalf("stream end: %+v", result)
			}
			select {
			case <-revoked:
			default:
				t.Fatal("stream returned before revoking the grant")
			}
			rows, err := db.Ledger().ListEntries(ctx, 2)
			if err != nil || len(rows) != 1 || rows[0].Status != content.EntryInterrupted {
				t.Fatalf("expected one interrupted ledger entry, got %+v, %v", rows, err)
			}
			var attribution struct{ Principal, Module, SessionID string }
			if err := json.Unmarshal([]byte(rows[0].Payload), &attribution); err != nil ||
				attribution.Principal != string(assistant.ServerPanelPrincipal) || attribution.Module != "logs" || attribution.SessionID != target.SessionID {
				t.Fatalf("root-follow ledger attribution = %+v, %v", attribution, err)
			}
		})
	}
}

func TestPanelSudoReverseRejectsAlteredInvocationAndCarrier(t *testing.T) {
	ctx := t.Context()
	relay := &remoteSudoRelay{}
	reverse := relay.handlers()
	peer, same := openPanelSudoTestCarrier(t, reverse)
	_, other := openPanelSudoTestCarrier(t, reverse)
	params := proto.PanelStreamParams{StreamID: panelSudoID(), Kind: "logs.follow", Source: "journal", Target: "nocx.service"}
	argv := proto.PanelSudoArgv(proto.PanelLogsArgv(params))
	ref := proto.PanelSudoRef{OperationID: panelSudoID(), Attempt: proto.PanelSudoAttemptPrefix + panelSudoID()}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	remove := relay.addPanel(ref, &panelSudoRelayGrant{
		peer: peer, ctx: runCtx, digest: proto.DigestPanelSudo(params, argv),
		callbacks: transport.RemoteSudoCallbacks{CheckStart: func(context.Context) bool { return true }},
	})
	defer remove()
	check := func(h *host.Host, params proto.PanelStreamParams, argv []string, ref proto.PanelSudoRef) bool {
		t.Helper()
		callCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		var result proto.SudoStartResult
		err := h.Ask(callCtx, proto.ServiceSession, proto.OpCheckSudoStart, proto.SudoCheckStartRequest{
			Panel: &proto.PanelSudoInvocation{PanelSudoRef: ref, Digest: proto.DigestPanelSudo(params, argv)},
		}, &result)
		if err != nil {
			t.Fatalf("reverse start: %v", err)
		}
		return result.Started
	}
	otherStream := params
	otherStream.StreamID = panelSudoID()
	otherTarget := params
	otherTarget.Target = "other.service"
	if !check(same, params, argv, ref) {
		t.Fatal("exact invocation refused")
	}
	if check(other, params, argv, ref) || check(same, params, argv, proto.PanelSudoRef{OperationID: ref.OperationID, Attempt: proto.PanelSudoAttemptPrefix + panelSudoID()}) {
		t.Fatal("another carrier or unissued reference received the grant")
	}
	if check(same, otherStream, argv, ref) || check(same, otherTarget, argv, ref) ||
		check(same, params, append(append([]string{}, argv...), "--unit=other"), ref) {
		t.Fatal("altered invocation received the grant")
	}
	cancel()
	if check(same, params, argv, ref) {
		t.Fatal("cancelled invocation received the grant")
	}
}

func openPanelSudoTestCarrier(t *testing.T, reverse *client.ReverseRegistry) (*client.Client, *host.Host) {
	t.Helper()
	return openPanelSudoCarrier(t, reverse, logtest.Slog(t))
}

func openPanelSudoCarrier(t *testing.T, reverse *client.ReverseRegistry, logger *slog.Logger, services ...host.Service) (*client.Client, *host.Host) {
	t.Helper()
	wire, upstream := net.Pipe()
	engine := host.New(wire, wire, "panel-sudo", "instance", logger)
	for _, service := range services {
		engine.Register(service)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = engine.Serve(t.Context())
	}()
	t.Cleanup(func() {
		_ = upstream.Close()
		_ = wire.Close()
		<-done
	})
	carrier, err := client.Dial(t.Context(), client.Config{
		Exec: client.NewSocketConn(upstream), ExpectHash: "panel-sudo", Log: logger, Reverse: reverse,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = carrier.Close() })
	return carrier, engine
}
