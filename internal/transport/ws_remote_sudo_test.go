package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/sudoask"
)

type remoteSudoTestHost struct {
	t        *testing.T
	failOpen bool
	opened   chan RemoteSudoCallbacks
	revoked  chan struct{}
}

func (h remoteSudoTestHost) HasRemoteSudo(session.ID) bool { return true }

func (h remoteSudoTestHost) OpenRemoteSudo(_ context.Context, _ session.ID, _ lifecycle.AttemptID, callbacks RemoteSudoCallbacks) (RemoteSudoTicket, error) {
	if h.failOpen {
		return RemoteSudoTicket{}, errors.New("helper refused the open")
	}
	id, err := sudoask.NewRequestID()
	if err != nil {
		return RemoteSudoTicket{}, err
	}
	h.opened <- callbacks
	return RemoteSudoTicket{
		Path: "/tmp/remote-ticket/askpass-" + id, Host: "remote.example",
		Done: h.t.Context().Done(), Revoke: func() { close(h.revoked) },
	}, nil
}

func openRemoteSudoTestPane(t *testing.T, host RemoteSudoHost) (*lifecycleTestEnv, *lifecyclepub.Publisher, lifecycle.LaneID, lifecycle.DomainHandle, session.ID) {
	t.Helper()
	_, logger := logtest.New(t)
	reg := newRegWithStub(logger)
	pub := lifecyclepub.New(lifecycle.New(lifecycle.Options{}))
	e := newLifecycleTestEnvWithSetup(t, reg, func(ws *WSServer) {
		ws.SetRemoteSudoHost(host)
		ws.SetSSHOpenPreparer(func(context.Context, OpenSpec) (SSHOpenPlan, error) {
			return SSHOpenPlan{Host: "remote.example", Config: &ssh.ConnectConfig{User: "deploy", Port: 22}}, nil
		})
	}, WithLifecyclePublisher(pub), sshHelperOpt(reg))
	pub.SetEmitter(e.ws)
	var result struct {
		SessionID session.ID `json:"sessionId"`
	}
	decodeJSONRPCResult(t, jsonrpcCallWithID(t, e.conn, "open", map[string]any{
		"kind": "ssh", "host": "remote.example", "cols": 80, "rows": 24,
	}, 1), &result)
	awaitSubscriber(t, e.ws, result.SessionID)

	const lane = lifecycle.LaneID("remote-sudo-lane")
	e.ws.RegisterLifecycleLane(lane, result.SessionID)
	if err := pub.BindTransport("T", noopPort{}); err != nil {
		t.Fatal(err)
	}
	domain, err := pub.RequestDomain(lane, nil, "T")
	if err != nil {
		t.Fatal(err)
	}
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 1, lifecycleHelloEvt()))
	ackEstablishmentFrom(t, pub, lane, domain, e.conn)
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 2, lifecyclePromptEvt()))
	e.ws.RegisterIntegration(result.SessionID, "bash", IntegrationIntegrated, "", "")
	return e, pub, lane, domain, result.SessionID
}

func TestRemoteSudoManualAndAgentUseOnlyTheirOriginalWindow(t *testing.T) {
	for _, source := range []string{"user", "assistant"} {
		t.Run(source, func(t *testing.T) {
			host := remoteSudoTestHost{t: t, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
			e, pub, lane, domain, sid := openRemoteSudoTestPane(t, host)
			owner, _ := e.ws.getRx(sid).getSubscriber()
			const command = "sudo -A id -u"
			params := lifecycleSubmitParams(string(domain.Domain), command)
			if source == "assistant" {
				const request = "authorized-remote-sudo-run"
				params["requestId"], params["source"] = request, source
				b := e.ws.broker
				b.mu.Lock()
				b.pending[request] = &pendingRequest{recipients: map[Conn]struct{}{owner: {}}, ch: make(chan resolution, 1)}
				b.runLeases[request] = &runLease{sid: sid, sudo: protectedSudoRun{command: command, remote: true}}
				b.mu.Unlock()
				t.Cleanup(func() {
					b.mu.Lock()
					defer b.mu.Unlock()
					delete(b.pending, request)
					delete(b.runLeases, request)
					delete(b.runAttempts, request)
				})
			}
			result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt", params, 41))
			if result.Invocation != "protected" || result.Command != command || result.SudoLaunchLine == "" {
				t.Fatalf("submit did not return a scoped protected invocation: %+v", result)
			}
			callbacks := <-host.opened
			cancelled, cancel := context.WithCancel(t.Context())
			cancel()
			if callbacks.CheckStart(cancelled) {
				t.Fatal("a withdrawn check authorized a launch before the lifecycle start")
			}
			mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
			if !callbacks.CheckStart(t.Context()) {
				t.Fatal("the authenticated start did not authorize the exact ticket")
			}
			helperID, err := sudoask.NewRequestID()
			if err != nil {
				t.Fatal(err)
			}
			received := make(chan []byte, 1)
			go func() {
				password, _ := callbacks.Ask(t.Context(), helperID, 1)
				received <- password
			}()
			raw := readNotification(t, e.conn, sudoPasswordRequested, wantWithin)
			validateJSON(t, loadSchema(t, "session.sudoPasswordRequested.schema.json"), raw, "remote sudo prompt")
			var prompt sudoPasswordPrompt
			if err := json.Unmarshal(raw, &prompt); err != nil {
				t.Fatal(err)
			}
			if prompt.RequestID == helperID || prompt.AttemptID != result.ID ||
				prompt.Host != "remote.example" || prompt.Account != "" || prompt.Command != command {
				t.Fatalf("the remote dialog carried unauthoritative details: %+v", prompt)
			}
			if got, err := callbacks.Ask(t.Context(), helperID, 2); got != nil || err == nil {
				t.Fatal("an overlapping challenge was accepted")
			}
			other := connectWS(t, e.ws)
			defer func() { _ = other.Close() }()
			const fixturePassword = "fixture-sudo-only" //nolint:gosec // Synthetic answer held only by this test.
			answer := map[string]any{"requestId": prompt.RequestID, "outcome": "submit", "password": fixturePassword}
			if reply, _ := callAndReadAll(t, other, "session.sudoPasswordResolved", answer, 51); reply.Error == nil {
				t.Fatal("a different window answered the ticket")
			}
			if reply, _ := callAndReadAll(t, e.conn, "session.sudoPasswordResolved", answer, 52); reply.Error != nil {
				t.Fatal("the owner could not answer the ticket")
			}
			select {
			case password := <-received:
				defer clear(password)
				if string(password) != fixturePassword {
					t.Fatal("the accepted answer did not reach the helper callback")
				}
			case <-time.After(wantWithin):
				t.Fatal("the callback did not settle")
			}
			if reply, _ := callAndReadAll(t, e.conn, "session.sudoPasswordResolved", answer, 53); reply.Error == nil {
				t.Fatal("the once-consumable answer was accepted twice")
			}
			if err := e.conn.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-host.revoked:
			case <-time.After(wantWithin):
				t.Fatal("closing the owner did not revoke the ticket")
			}
			if callbacks.CheckStart(t.Context()) {
				t.Fatal("the disconnected window still authorized a ticket")
			}
		})
	}
}

func TestRemoteSudoUnavailableDoesNotAuthorizeLiteralFallback(t *testing.T) {
	e, _, _, domain, _ := openRemoteSudoTestPane(t, remoteSudoTestHost{failOpen: true})
	declined := submitAttemptErr(t, e.conn, lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 41)
	if declined.Code != remoteSudoLaunchError().Code {
		t.Fatalf("protected launch refusal = %+v, want the protected refusal code", declined)
	}
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo id -u"), 42))
	if result.Invocation != "literal" || result.SudoLaunchLine != "" {
		t.Fatalf("plain sudo did not retain literal invocation: %+v", result)
	}
}

func TestRemoteSudoCancelRevokesTheTicket(t *testing.T) {
	host := remoteSudoTestHost{t: t, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 41))
	callbacks := <-host.opened
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
	requestID, err := sudoask.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	wait := make(chan bool, 1)
	go func() {
		password, err := callbacks.Ask(t.Context(), requestID, 1)
		defer clear(password)
		wait <- err != nil && password == nil
	}()
	raw := readNotification(t, e.conn, sudoPasswordRequested, wantWithin)
	var prompt sudoPasswordPrompt
	if err := json.Unmarshal(raw, &prompt); err != nil {
		t.Fatal(err)
	}
	reply, _ := callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": prompt.RequestID, "outcome": "cancel"}, 51)
	if reply.Error != nil {
		t.Fatalf("cancel failed: %+v", reply.Error)
	}
	select {
	case denied := <-wait:
		if !denied {
			t.Fatal("cancel supplied an answer to the helper")
		}
	case <-time.After(wantWithin):
		t.Fatal("cancel left the helper waiting")
	}
	if callbacks.CheckStart(t.Context()) {
		t.Fatal("the cancelled ticket could open another prompt")
	}
}
