package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/assistant"
	hostcoord "github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/panel"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/sudoask"
	"github.com/shady2k/nocx/internal/transport"
)

const (
	panelSudoFixtureAnswer = "synthetic-panel-sudo-password"
	panelSudoFixtureRecord = "NOCX_PANEL_SUDO_FIXTURE_RECORD"
	panelSudoFixtureLog    = "panel log fixture\n"
)

// The test binary serves as both sudo and askpass. Only the sudo process
// checks the answer, using the same askpass stdout pipe as real sudo.
func panelSudoTestProcess() (int, bool) {
	record := os.Getenv(panelSudoFixtureRecord)
	if record == "" {
		return 0, false
	}
	if _, ok := sudoask.TicketFromArgv0(os.Args[0]); ok {
		if err := sudoask.RunAskpass(context.Background(), os.Args[0], os.Stdout,
			hostcoord.SystemPeerCredentials{}, hostcoord.SelfUID(), nil); err != nil {
			return 1, true
		}
		return 0, true
	}
	if filepath.Base(os.Args[0]) != "sudo" {
		return 0, false
	}
	askpass := os.Getenv("SUDO_ASKPASS")
	if askpass == "" || strings.Contains(strings.Join(os.Environ(), "\n"), panelSudoFixtureAnswer) {
		return 1, true
	}
	process := strings.Join(os.Args, "\n") + "\nSUDO_ASKPASS=" + askpass
	if err := os.WriteFile(record, []byte(process), 0o600); err != nil {
		return 1, true
	}
	// #nosec G204 -- test fixture invokes the ticket symlink set by the broker.
	answer, err := exec.Command(askpass).Output()
	defer clear(answer)
	if err != nil || !bytes.Equal(answer, []byte(panelSudoFixtureAnswer+"\n")) {
		return 1, true
	}
	_, err = os.Stdout.WriteString(panelSudoFixtureLog)
	if err != nil {
		return 1, true
	}
	return 0, true
}

func TestPanelSudoPasswordRoundTrip(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the hosted sudo broker runs on Linux")
	}
	for _, tc := range []struct {
		name    string
		cancel  bool
		execute bool
		outcome string
		answer  string
	}{
		{name: "deliver to sudo", answer: panelSudoFixtureAnswer},
		{name: "cancel with askpass pending", cancel: true, answer: panelSudoFixtureAnswer},
		{name: "exec correct password", execute: true, answer: panelSudoFixtureAnswer},
		{name: "exec incorrect password", execute: true, answer: "bad"},
		{name: "exec empty password", execute: true},
		{name: "exec decline", execute: true, outcome: "cancel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			dir := t.TempDir()
			record := filepath.Join(dir, "invocation")
			t.Setenv(panelSudoFixtureRecord, record)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if linkErr := os.Symlink(exe, filepath.Join(dir, "sudo")); linkErr != nil {
				t.Fatal(linkErr)
			}
			brokerDir, err := os.MkdirTemp("", "nocx-askpass-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.RemoveAll(brokerDir) }()
			broker, err := sudoask.New(sudoask.Config{
				Dir: brokerDir, Exe: exe, UID: hostcoord.SelfUID(), Peers: hostcoord.SystemPeerCredentials{},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer broker.Close()

			logger := logtest.Slog(t)
			adapter := log.NewSlogAdapter(logger)
			ws := transport.NewWSServer(adapter, session.New(adapter, nil))
			ws.SetRemoteSudoHost(&helperRegistry{})
			if startErr := ws.Start(ctx); startErr != nil {
				t.Fatal(startErr)
			}
			t.Cleanup(func() { _ = ws.Stop(context.Background()) })
			window := dialTraceWSServer(t, ws)
			deadline, _ := ctx.Deadline()
			if deadlineErr := window.SetReadDeadline(deadline); deadlineErr != nil {
				t.Fatal(deadlineErr)
			}
			fileApprovalRPC(t, window, 1, "settings.describe", map[string]any{})
			readFileApprovalFrame(t, window, "", 1)

			relay := &remoteSudoRelay{}
			reverse := relay.handlers()
			carrier, engine := openPanelSudoCarrier(t, reverse, logger, panel.Service{Sudo: broker})
			_, other := openPanelSudoTestCarrier(t, reverse)
			binding := assistant.EffectBinding{
				Owner: 1, Host: "remote test", Session: "logs pane", Connection: "generation 1", Module: "logs",
			}
			ref := proto.PanelSudoRef{OperationID: panelSudoID(), Attempt: proto.PanelSudoAttemptPrefix + panelSudoID()}
			params := proto.PanelStreamParams{StreamID: panelSudoID(), Kind: "logs.follow", Source: "journal", Sudo: &ref}
			argv := proto.PanelSudoArgv(proto.PanelLogsArgv(params))
			invocation := proto.PanelSudoInvocation{PanelSudoRef: ref, Digest: proto.DigestPanelSudo(params, argv)}
			execParams := proto.PanelExecParams{
				Line: "crontab -u root -l > /root/.crontab.bak-fixture && crontab -u root -", Privilege: proto.PanelExecRoot,
				Stdin: []byte("@daily /usr/bin/true\n"), Sudo: &ref,
			}
			program := "journalctl"
			if tc.execute {
				binding.Module = "cron"
				program = "/bin/sh\n-c\n" + execParams.Line
				argv = proto.PanelSudoArgv([]string{"/bin/sh", "-c", execParams.Line})
				invocation.Digest = proto.DigestPanelSudoExec(execParams.Privilege, argv, execParams.Stdin)
			}
			streamCtx, cancelStream := context.WithCancel(ctx)
			defer cancelStream()
			callbacks, revoke, err := ws.OpenPanelSudo(streamCtx, binding, ref.Attempt, strings.Join(argv, " "))
			if err != nil {
				t.Fatal(err)
			}
			defer revoke()
			var asks atomic.Int32
			ask := callbacks.Ask
			callbacks.Ask = func(ctx context.Context, id string, number int) ([]byte, error) {
				asks.Add(1)
				return ask(ctx, id, number)
			}
			defer relay.addPanel(ref, &panelSudoRelayGrant{
				peer: carrier, ctx: streamCtx, digest: invocation.Digest, callbacks: callbacks,
			})()

			check := func(digest string) bool {
				t.Helper()
				var result proto.SudoStartResult
				parameters := proto.SudoCheckStartRequest{Panel: &proto.PanelSudoInvocation{PanelSudoRef: ref, Digest: digest}}
				if checkErr := engine.Ask(ctx, proto.ServiceSession, proto.OpCheckSudoStart, parameters, &result); checkErr != nil {
					t.Fatal(checkErr)
				}
				return result.Started
			}
			if tc.execute {
				otherLine := proto.PanelSudoArgv([]string{"/bin/sh", "-c", "crontab -u root -l"})
				if check(proto.DigestPanelSudo(params, argv)) ||
					check(proto.DigestPanelSudoExec(execParams.Privilege, argv, nil)) ||
					check(proto.DigestPanelSudoExec(execParams.Privilege, otherLine, execParams.Stdin)) {
					t.Fatal("an exec grant accepted a different operation, stdin or shell line")
				}
			} else if check(proto.DigestPanelSudoExec(execParams.Privilege, argv, nil)) {
				t.Fatal("an active stream grant authorized an exec with the same argv")
			}
			done := make(chan error, 1)
			var output bytes.Buffer
			var helperResult json.RawMessage
			go func() {
				if tc.execute {
					var result proto.PanelExecResult
					execErr := carrier.CallCancellableRead(streamCtx, proto.ServicePanel, proto.OpPanelExec, execParams, &helperResult)
					if execErr == nil {
						execErr = json.Unmarshal(helperResult, &result)
						_, _ = output.Write(result.Stdout)
					}
					if execErr == nil && result.Exit != 0 {
						execErr = errors.New("the sudo test process refused execution")
					}
					done <- execErr
					return
				}
				end, streamErr := carrier.OpenPanelStream(streamCtx, params, func(data []byte) bool {
					_, _ = output.Write(data)
					return true
				})
				if streamErr == nil && end.Exit != 0 {
					streamErr = errors.New("the sudo test process exited unsuccessfully")
				}
				done <- streamErr
			}()
			var prompt struct {
				RequestID string `json:"requestId"`
				AttemptID string `json:"attemptId"`
			}
			raw := readFileApprovalFrame(t, window, "session.sudoPasswordRequested", 0)
			if decodeErr := json.Unmarshal(raw, &prompt); decodeErr != nil || prompt.RequestID == "" || prompt.AttemptID != ref.Attempt {
				t.Fatal("the shared dialog did not show the stream's challenge")
			}
			altered := invocation
			altered.Digest = proto.DigestPanelSudo(params, append(append([]string{}, argv...), "--unit=other"))
			assertNoPanelSudoPassword(t, ctx, other, invocation)
			assertNoPanelSudoPassword(t, ctx, engine, altered)
			if tc.cancel {
				cancelStream()
				raw := readFileApprovalFrame(t, window, "session.sudoPasswordClosed", 0)
				if !bytes.Contains(raw, []byte(prompt.RequestID)) {
					t.Fatal("cancellation did not close the active dialog")
				}
				assertNoPanelSudoPassword(t, ctx, engine, invocation)
			}
			outcome := tc.outcome
			if outcome == "" {
				outcome = "submit"
			}
			answer := map[string]string{"requestId": prompt.RequestID, "outcome": outcome}
			if outcome == "submit" {
				answer["password"] = tc.answer
			}
			fileApprovalRPC(t, window, 2, "session.sudoPasswordResolved", answer)
			refusal := panelSudoAnswerError(t, window)
			expectRefusal := tc.cancel || outcome == "submit" && tc.answer == ""
			if (refusal != nil) != expectRefusal {
				t.Fatalf("unexpected renderer response with cancel=%v: %s", tc.cancel, refusal)
			}
			if tc.execute && tc.answer == "" && outcome == "submit" {
				// An invalid answer leaves the prompt open. Decline to settle
				// the original invocation without delivering a credential.
				fileApprovalRPC(t, window, 2, "session.sudoPasswordResolved", map[string]string{
					"requestId": prompt.RequestID, "outcome": "cancel",
				})
				if refusal := panelSudoAnswerError(t, window); refusal != nil {
					t.Fatalf("declining an open prompt: %s", refusal)
				}
			}
			select {
			case streamErr := <-done:
				if tc.cancel {
					if !errors.Is(streamErr, context.Canceled) || output.Len() != 0 {
						t.Fatalf("cancelled stream emitted %d bytes, error %v", output.Len(), streamErr)
					}
				} else if tc.answer != panelSudoFixtureAnswer {
					if streamErr == nil || output.Len() != 0 {
						t.Fatalf("password rejection emitted %d bytes, error %v", output.Len(), streamErr)
					}
				} else if streamErr != nil || output.String() != panelSudoFixtureLog {
					t.Fatalf("approved stream emitted %d bytes, error %v", output.Len(), streamErr)
				}
			case <-ctx.Done():
				t.Fatal("stream did not end")
			}
			if tc.execute {
				assertPanelExecSchema(t, panelExecWireSchema(t, "helper", "panel.exec.schema.json"), helperResult)
			}
			if asks.Load() != 1 {
				t.Fatal("a rejected reverse request reached the password callback")
			}
			if check(invocation.Digest) {
				t.Fatal("a spent grant started another command")
			}
			revoke()
			if check(invocation.Digest) {
				t.Fatal("a revoked grant started another command")
			}
			process, err := os.ReadFile(record)
			if err != nil || !bytes.Contains(process, []byte("\n-A\n-k\n-u\nroot\n--\n"+program+"\n")) ||
				!bytes.Contains(process, []byte("\nSUDO_ASKPASS=")) {
				t.Fatal("the subprocess did not receive the expected sudo invocation and ticket")
			}
			if bytes.Contains(process, []byte(panelSudoFixtureAnswer)) ||
				strings.Contains(logtest.TextSlog(logger), panelSudoFixtureAnswer) ||
				bytes.Contains(output.Bytes(), []byte(panelSudoFixtureAnswer)) {
				t.Fatal("password escaped the askpass pipe")
			}
		})
	}
}

func assertNoPanelSudoPassword(t *testing.T, ctx context.Context, engine *host.Host, invocation proto.PanelSudoInvocation) {
	t.Helper()
	requestID, err := sudoask.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	var answer proto.SudoPasswordAnswer
	err = engine.Ask(ctx, proto.ServiceSession, proto.OpAskSudoPassword, proto.SudoPasswordRequest{
		Panel: &invocation, RequestID: requestID, Number: 2,
	}, &answer)
	defer clear(answer.Password)
	if err == nil || ctx.Err() != nil || len(answer.Password) != 0 {
		t.Fatal("invalid reverse request did not receive a refusal")
	}
}

func panelSudoAnswerError(t *testing.T, window *websocket.Conn) json.RawMessage {
	t.Helper()
	for {
		var reply struct {
			ID    int             `json:"id"`
			Error json.RawMessage `json:"error"`
		}
		if err := window.ReadJSON(&reply); err != nil {
			t.Fatal(err)
		}
		if reply.ID == 2 {
			return reply.Error
		}
	}
}
