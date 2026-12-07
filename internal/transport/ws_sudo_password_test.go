package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/sudoask"
)

func TestSudoPassword_OverTheWireConformsToContract(t *testing.T) {
	dir, err := os.MkdirTemp("", "nocx-sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	_, logger := logtest.New(t)
	ws := newSSHTestServer(logger, newRegWithStub(logger))
	ws.SetSudoPasswordBroker(func(p sudoask.Presenter) *sudoask.Broker {
		broker, brokerErr := sudoask.New(sudoask.Config{
			Dir: dir, Exe: exe, UID: coordinator.SelfUID(),
			Peers: coordinator.SystemPeerCredentials{}, Presenter: p,
		})
		if brokerErr != nil {
			t.Fatal(brokerErr)
		}
		return broker
	})
	if startErr := ws.Start(t.Context()); startErr != nil {
		t.Fatal(startErr)
	}
	t.Cleanup(func() { _ = ws.Stop(t.Context()) })
	owner := attachClient(t, ws)
	defer func() { _ = owner.Close() }()
	serverConn, ok := ws.rendererConns()[0].(*wsConn)
	if !ok {
		t.Fatal("the server did not register the WebSocket connection")
	}
	responder := connectionID(serverConn)
	other := attachClient(t, ws)
	defer func() { _ = other.Close() }()

	plan := sudoask.Plan{
		Attempt: "att-1234567890abcdef", Responder: responder, Session: "s-local",
		Host: "local.test", Account: "tester", Command: "sudo id -u",
	}
	ticket, err := ws.sudoPasswordBroker.Open(plan)
	if err != nil {
		t.Fatal(err)
	}
	defer ticket.Close()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- sudoask.RunAskpass(t.Context(), ticket.AskpassPath, &output, coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), nil)
	}()
	prompt := readNotification(t, owner, sudoPasswordRequested, wantWithin)
	validateJSON(t, loadSchema(t, "session.sudoPasswordRequested.schema.json"), prompt, sudoPasswordRequested)
	var requested sudoPasswordPrompt
	if err := json.Unmarshal(prompt, &requested); err != nil {
		t.Fatal(err)
	}
	if requested.AttemptID != plan.Attempt || requested.SessionID != plan.Session || requested.Host != plan.Host ||
		requested.Account != plan.Account || requested.Command != plan.Command {
		t.Fatalf("card differs from the server plan: %+v", requested)
	}

	params := map[string]any{"requestId": requested.RequestID, "outcome": "cancel"}
	reply, notices := callAndReadAll(t, other, "session.sudoPasswordResolved", params, 1901)
	if reply.Error == nil {
		t.Fatal("the other connection answered the card")
	}
	for _, notice := range notices {
		if notice.Method == sudoPasswordRequested || notice.Method == sudoPasswordClosed {
			t.Fatalf("forwarded %s to the other connection", notice.Method)
		}
	}
	reply, notices = callAndReadAll(t, owner, "session.sudoPasswordResolved", params, 1902)
	if reply.Error != nil {
		t.Fatalf("the owner could not cancel: %+v", reply.Error)
	}
	validateJSON(t, loadSchema(t, "session.sudoPasswordResolved.schema.json"), reply.Result, "answer result")
	var closed json.RawMessage
	for _, notice := range notices {
		if notice.Method == sudoPasswordClosed {
			closed = mustMarshal(notice.Params)
		}
	}
	if closed == nil {
		closed = readNotification(t, owner, sudoPasswordClosed, wantWithin)
	}
	validateJSON(t, loadSchema(t, "session.sudoPasswordClosed.schema.json"), closed, sudoPasswordClosed)
	var resolved sudoPasswordClosedParams
	if err := json.Unmarshal(closed, &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.RequestID != requested.RequestID || resolved.Reason != sudoask.ReasonCancelled {
		t.Fatalf("closed the wrong request or reason: %+v", resolved)
	}
	select {
	case err := <-done:
		if !errors.Is(err, sudoask.ErrRefused) || output.Len() != 0 {
			t.Fatal("a cancelled askpass received an answer")
		}
	case <-time.After(wantWithin):
		t.Fatal("cancel did not release askpass")
	}

	plan.Attempt = "att-1234567890abcdea"
	next, openErr := ws.sudoPasswordBroker.Open(plan)
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer next.Close()
	output.Reset()
	go func() {
		done <- sudoask.RunAskpass(t.Context(), next.AskpassPath, &output, coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), nil)
	}()
	prompt = readNotification(t, owner, sudoPasswordRequested, wantWithin)
	if decodeErr := json.Unmarshal(prompt, &requested); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	const synthetic = "synthetic-sudo-answer"
	reply, _ = callAndReadAll(t, owner, "session.sudoPasswordResolved", map[string]any{
		"requestId": requested.RequestID, "outcome": "submit", "password": synthetic,
	}, 1903)
	if reply.Error != nil {
		t.Fatal("the owner could not submit the synthetic password")
	}
	select {
	case askpassErr := <-done:
		if askpassErr != nil || output.String() != synthetic+"\n" {
			t.Fatal("the designated askpass did not receive the synthetic password")
		}
	case <-time.After(wantWithin):
		t.Fatal("the response did not release askpass")
	}
	clear(output.Bytes())
}

// The local protected prompt never offers a stored password, so a "saved"
// answer there describes a promise nobody made. It must be refused WITHOUT
// ending the request: the person still has to be able to type the password.
func TestSudoPassword_ALocalPromptRefusesAConfirmationAndStaysOpen(t *testing.T) {
	dir, err := os.MkdirTemp("", "nocx-sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	_, logger := logtest.New(t)
	ws := newSSHTestServer(logger, newRegWithStub(logger))
	ws.SetSudoPasswordBroker(func(p sudoask.Presenter) *sudoask.Broker {
		broker, brokerErr := sudoask.New(sudoask.Config{
			Dir: dir, Exe: exe, UID: coordinator.SelfUID(),
			Peers: coordinator.SystemPeerCredentials{}, Presenter: p,
		})
		if brokerErr != nil {
			t.Fatal(brokerErr)
		}
		return broker
	})
	if startErr := ws.Start(t.Context()); startErr != nil {
		t.Fatal(startErr)
	}
	t.Cleanup(func() { _ = ws.Stop(t.Context()) })
	owner := attachClient(t, ws)
	defer func() { _ = owner.Close() }()
	serverConn, ok := ws.rendererConns()[0].(*wsConn)
	if !ok {
		t.Fatal("the server did not register the WebSocket connection")
	}
	plan := sudoask.Plan{
		Attempt: "att-1234567890abcdef", Responder: connectionID(serverConn), Session: "s-local",
		Host: "local.test", Account: "tester", Command: "sudo id -u",
	}
	ticket, err := ws.sudoPasswordBroker.Open(plan)
	if err != nil {
		t.Fatal(err)
	}
	defer ticket.Close()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- sudoask.RunAskpass(t.Context(), ticket.AskpassPath, &output, coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), nil)
	}()
	prompt := readNotification(t, owner, sudoPasswordRequested, wantWithin)
	var requested sudoPasswordPrompt
	if err := json.Unmarshal(prompt, &requested); err != nil {
		t.Fatal(err)
	}
	reply, _ := callAndReadAll(t, owner, "session.sudoPasswordResolved",
		map[string]any{"requestId": requested.RequestID, "outcome": "saved"}, 1951)
	if reply.Error == nil {
		t.Fatal("a local prompt accepted a stored-password confirmation")
	}
	select {
	case err := <-done:
		t.Fatalf("the refused confirmation ended the local request: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	const synthetic = "synthetic-local-answer"
	reply, _ = callAndReadAll(t, owner, "session.sudoPasswordResolved",
		map[string]any{"requestId": requested.RequestID, "outcome": "submit", "password": synthetic}, 1952)
	if reply.Error != nil {
		t.Fatalf("the prompt was not open for a manual answer: %+v", reply.Error)
	}
	select {
	case askpassErr := <-done:
		if askpassErr != nil || output.String() != synthetic+"\n" {
			t.Fatal("the manual answer did not reach the waiting askpass")
		}
	case <-time.After(wantWithin):
		t.Fatal("the manual answer did not settle the request")
	}
	clear(output.Bytes())
}
