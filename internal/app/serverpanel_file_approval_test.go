package app

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/transport"
)

type fileApprovalFrame struct {
	RunID       string `json:"runId"`
	OperationID string `json:"operationId"`
	Attempt     int    `json:"attempt"`
	Tool        string `json:"tool"`
	CallID      string `json:"callId"`
	ArgHash     string `json:"argHash"`
}

func TestPanelFileMutationApproval_OverTheWireConformsToContract(t *testing.T) {
	requestSchema := loadAppContractSchema(t, "agent.approvalRequested.schema.json")
	retiredSchema := loadAppContractSchema(t, "agent.approvalRetired.schema.json")
	for _, op := range []string{"file.mkdir", "file.rename"} {
		for _, tc := range []struct {
			name    string
			policy  content.EffectPolicy
			approve bool
			reason  string
		}{
			{name: "approved", approve: true},
			{name: "declined", reason: "requires confirmation"},
			{name: "refused", policy: content.EffectPolicy{
				MutateDestructive: content.EffectRow{Decision: content.DecisionRefuse},
			}, reason: "policy prohibits"},
		} {
			t.Run(op+"/"+tc.name, func(t *testing.T) {
				ctx, logger := logtest.New(t)
				root := t.TempDir()
				destination := filepath.Join(root, "destination")
				source := filepath.Join(root, "source")
				args := map[string]string{"path": destination}
				if op == "file.rename" {
					args = map[string]string{"from": source, "to": destination}
					if err := os.WriteFile(source, []byte("contents"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				db, err := content.Open(ctx, content.Config{
					Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
					Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				ws := transport.NewWSServer(logger, session.New(logger, nil))
				if err := ws.Start(ctx); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ws.Stop(ctx) })
				window := dialTraceWSServer(t, ws)
				if err := window.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				// Wait for a control reply before opening the panel. The first
				// connection on this private server owns renderer ID 1.
				fileApprovalRPC(t, window, 1, "settings.describe", map[string]any{})
				readFileApprovalFrame(t, window, "", 1)

				target := serverpanel.Request{
					Owner: 1, SessionID: "panel-files",
					Host: "localhost", ConnectionID: discovery.LocalTargetID, Module: "files",
				}
				effects := newPanelEffects(db.Ledger(), ws, agenttools.Registry{},
					func() content.EffectPolicy { return tc.policy }, target)
				effects.toast = ws.ToastToRenderer
				bridge := panelBridge{client: panelWritePeer(t, root), lifetime: ctx, target: target, effects: effects}
				socket, replies := openPolicySocket(t, ctx, target, bridge)
				if err := json.NewEncoder(socket).Encode(map[string]any{"op": op, "id": 1, "args": args}); err != nil {
					t.Fatal(err)
				}

				if tc.name != "refused" {
					raw := readFileApprovalFrame(t, window, "agent.approvalRequested", 0)
					validateAppContract(t, requestSchema, raw, "panel approval request")
					var asked struct {
						fileApprovalFrame
						Arguments string `json:"arguments"`
					}
					if err := json.Unmarshal(raw, &asked); err != nil {
						t.Fatal(err)
					}
					var shown map[string]string
					if err := json.Unmarshal([]byte(asked.Arguments), &shown); err != nil || !maps.Equal(args, shown) {
						t.Fatalf("confirmation args = %v, %v, want %v", shown, err, args)
					}
					if asked.Tool != "files.edit" || asked.OperationID == "" {
						t.Errorf("approval binding = %+v", asked.fileApprovalFrame)
					}
					fileApprovalRPC(t, window, 2, "agent.approve", struct {
						fileApprovalFrame
						Approved bool   `json:"approved"`
						Scope    string `json:"scope"`
					}{asked.fileApprovalFrame, tc.approve, "once"})
					raw = readFileApprovalFrame(t, window, "agent.approvalRetired", 0)
					validateAppContract(t, retiredSchema, raw, "panel approval retirement")
					var retired fileApprovalFrame
					if err := json.Unmarshal(raw, &retired); err != nil || retired != asked.fileApprovalFrame {
						t.Fatalf("retired approval = %+v, %v, want %+v", retired, err, asked.fileApprovalFrame)
					}
				}

				var reply struct {
					Value bool                `json:"value"`
					Error serverpanel.Failure `json:"error"`
				}
				if err := replies.Decode(&reply); err != nil {
					t.Fatal(err)
				}
				if tc.approve {
					if !reply.Value || reply.Error != "" {
						t.Fatalf("approved reply = %+v", reply)
					}
					if op == "file.mkdir" {
						if info, err := os.Stat(destination); err != nil || !info.IsDir() {
							t.Fatalf("created directory = %v, %v", info, err)
						}
					} else {
						if data, err := os.ReadFile(destination); err != nil || string(data) != "contents" {
							t.Fatalf("renamed file = %q, %v", data, err)
						}
						if _, err := os.Lstat(source); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("source after rename = %v", err)
						}
					}
					return
				}

				if reply.Value || reply.Error != serverpanel.FailureDenied {
					t.Fatalf("refused reply = %+v", reply)
				}
				var toast struct {
					Body  string       `json:"body"`
					Level notify.Level `json:"level"`
				}
				raw := readFileApprovalFrame(t, window, "notify.toast", 0)
				if err := json.Unmarshal(raw, &toast); err != nil || toast.Level != notify.LevelWarning || !strings.Contains(toast.Body, tc.reason) {
					t.Fatalf("refusal toast = %+v, %v, want %q", toast, err, tc.reason)
				}
				if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("destination after refusal = %v", err)
				}
				if op == "file.rename" {
					if data, err := os.ReadFile(source); err != nil || string(data) != "contents" {
						t.Fatalf("source after refused rename = %q, %v", data, err)
					}
				}
			})
		}
	}
}

func fileApprovalRPC(t *testing.T, window *websocket.Conn, id int, method string, params any) {
	t.Helper()
	if err := window.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
}

func readFileApprovalFrame(t *testing.T, window *websocket.Conn, method string, id int) json.RawMessage {
	t.Helper()
	for {
		var frame struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Error  json.RawMessage `json:"error"`
		}
		if err := window.ReadJSON(&frame); err != nil {
			t.Fatalf("waiting for %q (id %d): %v", method, id, err)
		}
		if frame.ID == 2 && frame.Error != nil {
			t.Fatalf("agent.approve failed: %s", frame.Error)
		}
		if frame.ID == id && frame.Method == method {
			return frame.Params
		}
	}
}
