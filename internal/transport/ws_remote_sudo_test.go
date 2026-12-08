package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/sudoask"
	"github.com/shady2k/nocx/internal/vault"
)

type remoteSudoTestHost struct {
	t        *testing.T
	failOpen bool
	port     int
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
		EndpointHost: "remote.example", EndpointPort: h.port,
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

// fakeSudoPasswordStore answers the transport's Vault seam with a fixed offer.
// It records which approval was released so the test can prove the card's
// confirmation is what released it, and nothing else.
type fakeSudoPasswordStore struct {
	binding    vault.SudoBinding
	secret     string
	releaseErr error
	releases   int
	approved   []string
	// offer decides the catalogue answer, so a test can add a second row or
	// withdraw the row between the ticket opening and the card being shown.
	offer func() bool
	// getHook runs inside the read, which is how a test holds it open across
	// a revocation.
	getHook func()
}

func (f *fakeSudoPasswordStore) SudoPasswordForEndpoint(host string, port int) (vault.SudoPasswordApproval, vault.SudoBinding, bool) {
	if host != `remote.example` || port != 2222 {
		return vault.SudoPasswordApproval{}, vault.SudoBinding{}, false
	}
	if f.offer != nil && !f.offer() {
		return vault.SudoPasswordApproval{}, vault.SudoBinding{}, false
	}
	return vault.SudoPasswordApproval{}, f.binding, true
}

func (f *fakeSudoPasswordStore) GetSudoPassword(_ context.Context, approval vault.SudoPasswordApproval, target vault.SudoBinding) (credential.Secret, error) {
	f.releases++
	f.approved = append(f.approved, approval.Handle())
	if f.getHook != nil {
		f.getHook()
	}
	if target != f.binding {
		return credential.Secret{}, errors.New("released for the wrong binding")
	}
	if f.releaseErr != nil {
		return credential.Secret{}, f.releaseErr
	}
	return credential.NewSecret(f.secret), nil
}

func savedSudoStore() *fakeSudoPasswordStore {
	return &fakeSudoPasswordStore{
		binding: vault.SudoBinding{Host: "remote.example", Port: 2222, Account: "deploy"},
		secret:  "stored-sudo-secret", //nolint:gosec // synthetic answer held only by this test
	}
}

// raiseRemoteSudoChallenge raises one sudo challenge on an open ticket and
// returns the answer channel of the waiting Ask.
func raiseRemoteSudoChallenge(t *testing.T, callbacks RemoteSudoCallbacks, number int) (<-chan []byte, <-chan error) {
	t.Helper()
	id, err := sudoask.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	password := make(chan []byte, 1)
	done := make(chan error, 1)
	go func() {
		value, askErr := callbacks.Ask(t.Context(), id, number)
		password <- value
		done <- askErr
	}()
	return password, done
}

func readRemoteSudoPrompt(t *testing.T, e *lifecycleTestEnv) sudoPasswordPrompt {
	t.Helper()
	raw := readNotification(t, e.conn, sudoPasswordRequested, wantWithin)
	validateJSON(t, loadSchema(t, "session.sudoPasswordRequested.schema.json"), raw, "remote sudo prompt")
	var prompt sudoPasswordPrompt
	if err := json.Unmarshal(raw, &prompt); err != nil {
		t.Fatal(err)
	}
	return prompt
}

// promptAfterAnswer returns the next sudo card, whether it arrived with the
// answer's reply or after it. Reading them in either order matters: the reply
// and a replacement card are two messages with no promised order, and a test
// that drops the one it already read waits forever for the other.
func promptAfterAnswer(t *testing.T, e *lifecycleTestEnv, notices []*rpcResult) sudoPasswordPrompt {
	t.Helper()
	for _, notice := range notices {
		if notice.Method != sudoPasswordRequested {
			continue
		}
		raw := mustMarshal(notice.Params)
		validateJSON(t, loadSchema(t, "session.sudoPasswordRequested.schema.json"), raw, "replacement sudo prompt")
		var prompt sudoPasswordPrompt
		if err := json.Unmarshal(raw, &prompt); err != nil {
			t.Fatal(err)
		}
		return prompt
	}
	return readRemoteSudoPrompt(t, e)
}

// A stored password turns the first challenge into a confirmation: the card
// carries the row's account as an expectation, and the material is released
// only by the person's "saved" answer.
func TestRemoteSudoOffersAStoredPasswordAndReleasesItOnConfirmation(t *testing.T) {
	store := savedSudoStore()
	host := remoteSudoTestHost{t: t, port: 2222, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	e.ws.sudoPasswords = store
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 61))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
	callbacks := <-host.opened
	password, done := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	if prompt.SavedPassword == nil {
		t.Fatalf("the card did not offer the stored password: %+v", prompt)
	}
	if prompt.SavedPassword.Account != "deploy" || prompt.SavedPassword.Host != "remote.example" || prompt.SavedPassword.Port != 2222 {
		t.Fatalf("the offer named a row the store did not return: %+v", prompt.SavedPassword)
	}
	if prompt.Command != "sudo -A id -u" || prompt.Account != "" {
		t.Fatalf("the confirmation card lost the command or claimed an account: %+v", prompt)
	}
	if store.releases != 0 {
		t.Fatal("the stored secret was read before the person confirmed")
	}
	if reply, _ := callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": prompt.RequestID, "outcome": "saved"}, 62); reply.Error != nil {
		t.Fatalf("the confirmation was refused: %+v", reply.Error)
	}
	select {
	case value := <-password:
		defer clear(value)
		if string(value) != store.secret {
			t.Fatal("the confirmed stored secret did not reach the helper")
		}
	case <-time.After(wantWithin):
		t.Fatal("the confirmation did not settle the helper's challenge")
	}
	if err := <-done; err != nil {
		t.Fatalf("the helper refused a confirmed stored password: %v", err)
	}
	if store.releases != 1 {
		t.Fatalf("stored secret reads = %d, want exactly one", store.releases)
	}
}

// The owner's third branch, stated as far as the product can honestly state
// it: a stored password sudo refuses sends the SAME challenge back as a manual
// field, and nothing is inferred from that second request. The next attempt
// asks for confirmation again, because sudo asking twice cannot distinguish a
// wrong secret from a second factor, and `passwd_tries=1` may produce no second
// request at all (ADR-z4dej96g).
func TestRemoteSudoRefusedStoredPasswordFallsBackToManualEntry(t *testing.T) {
	store := savedSudoStore()
	host := remoteSudoTestHost{t: t, port: 2222, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	e.ws.sudoPasswords = store
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 63))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))

	callbacks := <-host.opened
	first, _ := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	if prompt.SavedPassword == nil {
		t.Fatal("the first challenge did not offer the stored password")
	}
	callAndReadAll(t, e.conn, "session.sudoPasswordResolved", map[string]any{"requestId": prompt.RequestID, "outcome": "saved"}, 64)
	select {
	case value := <-first:
		clear(value)
	case <-time.After(wantWithin):
		t.Fatal("the stored answer did not settle the first challenge")
	}

	// sudo asks again: the card must ask for manual input itself.
	second, _ := raiseRemoteSudoChallenge(t, callbacks, 2)
	again := readRemoteSudoPrompt(t, e)
	if again.SavedPassword != nil {
		t.Fatalf("the same attempt offered the stored password twice: %+v", again.SavedPassword)
	}
	const typed = "typed-after-refusal" //nolint:gosec // synthetic answer held only by this test
	callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": again.RequestID, "outcome": "submit", "password": typed}, 65)
	select {
	case value := <-second:
		defer clear(value)
		if string(value) != typed {
			t.Fatal("the manual answer did not reach the helper")
		}
	case <-time.After(wantWithin):
		t.Fatal("the manual fallback did not settle the challenge")
	}
	if store.releases != 1 {
		t.Fatalf("stored secret reads = %d, want the first confirmation only", store.releases)
	}
	// Nothing was concluded from the second request: the next attempt asks
	// for confirmation again rather than silently withholding a secret that
	// may have worked.
	if offer := e.ws.savedSudoOfferFor("remote.example", 2222); offer == nil {
		t.Fatal("a later attempt stopped offering the saved password on no evidence")
	}
}

// A second row for the endpoint appearing after the ticket opened must stop
// the offer before the card is shown: the offer is decided when the challenge
// is presented, never cached from the ticket's open.
func TestRemoteSudoStopsOfferingWhenASecondRowAppearsBeforeTheCard(t *testing.T) {
	store := savedSudoStore()
	unique := true
	store.offer = func() bool { return unique }
	host := remoteSudoTestHost{t: t, port: 2222, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	e.ws.sudoPasswords = store
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 71))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
	callbacks := <-host.opened
	// The second row lands between the ticket's open and the first askpass.
	unique = false
	password, done := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	if prompt.SavedPassword != nil {
		t.Fatalf("the card offered a row the endpoint no longer answers for: %+v", prompt.SavedPassword)
	}
	const typed = "typed-when-ambiguous" //nolint:gosec // synthetic answer held only by this test
	callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": prompt.RequestID, "outcome": "submit", "password": typed}, 72)
	select {
	case value := <-password:
		defer clear(value)
		if string(value) != typed {
			t.Fatal("the manual answer did not reach the helper")
		}
	case <-time.After(wantWithin):
		t.Fatal("the manual card did not settle the challenge")
	}
	_ = done
}

// A confirmation whose row stopped being the endpoint's only one before the
// answer must not release it: the card comes back asking for manual input and
// the Vault is never read.
func TestRemoteSudoWithdrawnOfferFallsBackWithoutReadingTheVault(t *testing.T) {
	store := savedSudoStore()
	unique := true
	store.offer = func() bool { return unique }
	host := remoteSudoTestHost{t: t, port: 2222, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	e.ws.sudoPasswords = store
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 73))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
	callbacks := <-host.opened
	password, _ := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	if prompt.SavedPassword == nil {
		t.Fatal("the first card did not offer the stored password")
	}
	unique = false
	reply, notices := callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": prompt.RequestID, "outcome": "saved"}, 74)
	if reply.Error != nil {
		t.Fatalf("the confirmation was refused before the withdrawal mattered: %+v", reply.Error)
	}
	replacement := promptAfterAnswer(t, e, notices)
	if replacement.SavedPassword != nil {
		t.Fatal("the replacement card offered a row that is no longer unique")
	}
	const typed = "typed-after-withdrawal" //nolint:gosec // synthetic answer held only by this test
	callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": replacement.RequestID, "outcome": "submit", "password": typed}, 75)
	select {
	case value := <-password:
		defer clear(value)
		if string(value) != typed {
			t.Fatal("the manual answer did not reach the helper")
		}
	case <-time.After(wantWithin):
		t.Fatal("the replacement card did not settle the challenge")
	}
	if store.releases != 0 {
		t.Fatalf("the withdrawn row was read %d time(s)", store.releases)
	}
}

// A permission is one attempt. A revocation that lands while the Vault is
// being read must keep the secret out of the helper's waiting callback.
func TestRemoteSudoRevocationDuringTheReadWithholdsTheSecret(t *testing.T) {
	store := savedSudoStore()
	entered := make(chan struct{})
	finish := make(chan struct{})
	store.getHook = func() {
		close(entered)
		<-finish
	}
	host := remoteSudoTestHost{t: t, port: 2222, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	e.ws.sudoPasswords = store
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 76))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
	callbacks := <-host.opened
	password, done := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	if prompt.SavedPassword == nil {
		t.Fatal("the card did not offer the stored password")
	}
	// The answer is sent without waiting for its reply: the handler is blocked
	// inside the provider read, and the reply only arrives after it returns.
	go func() {
		req, marshalErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 77, "method": "session.sudoPasswordResolved",
			"params": map[string]any{"requestId": prompt.RequestID, "outcome": "saved"},
		})
		if marshalErr != nil {
			return
		}
		if writeErr := e.conn.WriteMessage(websocket.TextMessage, req); writeErr != nil {
			return
		}
		_ = e.conn.SetReadDeadline(time.Now().Add(wantWithin))
		_, _, _ = e.conn.ReadMessage()
	}()
	select {
	case <-entered:
	case <-time.After(wantWithin):
		t.Fatal("the Vault read never started")
	}
	// Stop lands while the provider is reading: the ticket is revoked, and a
	// secret that arrives afterwards must go nowhere.
	e.ws.remoteSudo.revoke(sudoask.ReasonStopped, func(candidate *remoteSudoGrant) bool {
		return candidate.plan.Attempt == result.ID
	})
	close(finish)
	select {
	case value := <-password:
		clear(value)
		if len(value) != 0 {
			t.Fatal("a revoked ticket still received the stored secret")
		}
	case <-time.After(wantWithin):
		t.Fatal("the revoked challenge never settled")
	}
	if err := <-done; err == nil {
		t.Fatal("a revoked challenge reported success")
	}
}

// A renderer cannot name a stored password the backend never offered on this
// prompt: the answer is refused and the helper waits for a real one.
func TestRemoteSudoRefusesAConfirmationItDidNotOffer(t *testing.T) {
	host := remoteSudoTestHost{t: t, port: 2222, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 66))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
	callbacks := <-host.opened
	password, _ := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	if prompt.SavedPassword != nil {
		t.Fatal("a card with no Vault offered a stored password")
	}
	reply, _ := callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": prompt.RequestID, "outcome": "saved"}, 67)
	if reply.Error == nil {
		t.Fatal("a confirmation with no offer was accepted")
	}
	select {
	case value := <-password:
		clear(value)
		t.Fatal("the refused confirmation released an answer")
	case <-time.After(50 * time.Millisecond):
	}
}

// A stored password the backend cannot read (sealed vault, vanished row) is a
// soft degrade the product shows: the same challenge comes back as a manual
// field, and the person's answer still reaches sudo.
func TestRemoteSudoUnreadableStoredPasswordAsksManually(t *testing.T) {
	store := savedSudoStore()
	store.releaseErr = vault.ErrVaultSealed
	host := remoteSudoTestHost{t: t, port: 2222, opened: make(chan RemoteSudoCallbacks, 1), revoked: make(chan struct{})}
	e, pub, lane, domain, _ := openRemoteSudoTestPane(t, host)
	e.ws.sudoPasswords = store
	result := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(domain.Domain), "sudo -A id -u"), 68))
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, domain, 3, lifecycleStartEvt(nil, result.SudoLaunchLine)))
	callbacks := <-host.opened
	password, done := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	if prompt.SavedPassword == nil {
		t.Fatal("the card did not offer the stored password")
	}
	_, notices := callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": prompt.RequestID, "outcome": "saved"}, 69)
	replacement := promptAfterAnswer(t, e, notices)
	if replacement.SavedPassword != nil || replacement.RequestID == prompt.RequestID {
		t.Fatalf("the replacement card did not ask for manual input: %+v", replacement)
	}
	if replacement.Command != "sudo -A id -u" {
		t.Fatalf("the replacement card lost the command: %+v", replacement)
	}
	const typed = "typed-on-replacement" //nolint:gosec // synthetic answer held only by this test
	callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": replacement.RequestID, "outcome": "submit", "password": typed}, 70)
	select {
	case value := <-password:
		defer clear(value)
		if string(value) != typed {
			t.Fatal("the manual answer did not reach the helper")
		}
	case <-time.After(wantWithin):
		t.Fatal("the replacement card did not settle the challenge")
	}
	if err := <-done; err != nil {
		t.Fatalf("the helper refused the manual answer: %v", err)
	}
}
