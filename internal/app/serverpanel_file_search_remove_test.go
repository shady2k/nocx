package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
)

func TestPanelFilesSearchAndRemove_OverTheWireConformsToContract(t *testing.T) {
	for _, scenario := range []string{"removed", "declined", "protected descendant", "changed during approval", "revoked during approval"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, logger := logtest.New(t)
			hostRoot, resolveErr := filepath.EvalSymlinks(t.TempDir())
			if resolveErr != nil {
				t.Fatal(resolveErr)
			}
			folder := filepath.Join(hostRoot, "documents")
			name := filepath.Join(folder, "notes.txt")
			if err := os.Mkdir(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte("First\nFind Me\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			db, openErr := content.Open(ctx, content.Config{
				Path: filepath.Join(t.TempDir(), "content.db"), Key: make([]byte, 32), Logger: logger,
				Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: .8},
			})
			if openErr != nil {
				t.Fatal(openErr)
			}
			t.Cleanup(func() { _ = db.Close() })
			sessionDone := make(chan struct{})
			target := serverpanel.Request{
				Owner: 7, SessionID: "panel-files", Host: "remote-fixture",
				ConnectionID: "test-connection", Module: "files",
			}
			asked := make(chan assistant.EffectQuestion, 1)
			confirm := make(chan bool)
			approval := panelApproval(func(ctx context.Context, question assistant.EffectQuestion) bool {
				asked <- question
				select {
				case ok := <-confirm:
					return ok
				case <-ctx.Done():
					return false
				}
			})
			policy := content.EffectPolicy{}
			if scenario == "protected descendant" {
				policy = policy.WithFloor(content.NewFloor(name, ""))
			}
			effects := newPanelEffects(db.Ledger(), approval, agenttools.Registry{}, func() content.EffectPolicy { return policy }, target)
			bridge := panelBridge{client: panelWritePeer(t, hostRoot), lifetime: ctx, target: target, effects: effects}
			// The live frame has a separate socket lifetime, letting this test
			// observe that a dead session revokes the in-flight mutation.
			bridge.target.SessionDone = sessionDone
			conn, replies := openPolicySocket(t, ctx, target, bridge)
			schema := loadPanelFileContract(t)
			send := func(op string, id int, args any) {
				t.Helper()
				frame, err := json.Marshal(map[string]any{"op": op, "id": id, "args": args})
				if err != nil {
					t.Fatal(err)
				}
				validateAppContract(t, schema, frame, "panel file request")
				if err := json.NewEncoder(conn).Encode(json.RawMessage(frame)); err != nil {
					t.Fatal(err)
				}
			}
			receive := func() json.RawMessage {
				t.Helper()
				var frame json.RawMessage
				if err := replies.Decode(&frame); err != nil {
					t.Fatal(err)
				}
				validateAppContract(t, schema, frame, "panel file response")
				return frame
			}
			for id, mode := range []string{"name", "content"} {
				query := map[string]any{"dir": hostRoot, "mode": mode, "query": "*.txt", "matchCase": false}
				if mode == "content" {
					query["query"] = "find me"
				}
				send("file.search", id+1, query)
				var search struct {
					Value struct {
						Hits []struct {
							Path, Text string
							Line       int
						}
					}
				}
				if err := json.Unmarshal(receive(), &search); err != nil {
					t.Fatal(err)
				}
				hits := search.Value.Hits
				if len(hits) != 1 || hits[0].Path != name || (mode == "content" && (hits[0].Line != 2 || hits[0].Text != "Find Me")) {
					t.Fatalf("%s search = %+v", mode, hits)
				}
			}

			send("file.planRemove", 3, map[string]string{"path": folder})
			var plan struct {
				Value struct {
					Version  string
					NonEmpty bool
				}
			}
			if err := json.Unmarshal(receive(), &plan); err != nil || !plan.Value.NonEmpty || plan.Value.Version == "" {
				t.Fatalf("plan = %+v, %v", plan, err)
			}
			send("file.remove", 4, map[string]string{"path": folder, "version": plan.Value.Version})
			if scenario != "protected descendant" {
				select {
				case question := <-asked:
					if question.Principal != assistant.ServerPanelPrincipal || question.ArgHash == "" {
						t.Fatalf("approval = %+v", question)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("delete never asked for approval")
				}
				if scenario == "changed during approval" {
					if err := os.WriteFile(name, []byte("Second\nNew contents\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "revoked during approval" {
					close(sessionDone)
				}
				confirm <- scenario != "declined"
			}
			var result struct {
				Value bool
				Error serverpanel.Failure
			}
			if err := json.Unmarshal(receive(), &result); err != nil {
				t.Fatal(err)
			}
			want := map[string]serverpanel.Failure{
				"declined": serverpanel.FailureDenied, "protected descendant": serverpanel.FailureDenied,
				"changed during approval": serverpanel.FailureVersionConflict,
				"revoked during approval": serverpanel.FailureDisconnected,
			}[scenario]
			if result.Error != want || result.Value != (want == "") {
				t.Fatalf("remove = %+v, want failure %q", result, want)
			}
			_, statErr := os.Lstat(name)
			if want == "" && !errors.Is(statErr, os.ErrNotExist) || want != "" && statErr != nil {
				t.Fatalf("file after remove = %v (failure = %q)", statErr, want)
			}
		})
	}
}
