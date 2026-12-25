package transport

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/completion"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/waittest"
)

// A withdrawn local completion runs a real shell in its own process group;
// rpc.cancel must end that group, not just stop waiting for it.
func TestRPCCancel_WithdrawsLocalNativeCompletionAndLeavesNoProcess(t *testing.T) {
	bin := t.TempDir()
	marker := t.TempDir()
	directFile := filepath.Join(marker, "direct.pid")
	childFile := filepath.Join(marker, "child.pid")
	fake := "#!/bin/sh\n" +
		"echo $$ > '" + directFile + "'\n" +
		"sleep 30 &\n" +
		"echo $! > '" + childFile + "'\n" +
		"wait\n"
	if err := os.WriteFile(filepath.Join(bin, "bash"), []byte(fake), 0o700); err != nil { //nolint:gosec // executable fixture
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	logger := log.NewSlogAdapter(nil)
	ws := NewWSServer(logger, newRegWithStub(logger), WithCompleters(completion.NewLocal(), nil))
	ctx := context.Background()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })

	openResp := vaultCall(t, conn, "open", map[string]any{
		"cols": 80, "rows": 24, "xpixel": 0, "ypixel": 0,
	}, 1)
	if openResp.Error != nil {
		t.Fatalf("open: %+v", openResp.Error)
	}
	var opened struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(openResp.Result, &opened); err != nil || opened.SessionID == "" {
		t.Fatalf("open result: %s", openResp.Result)
	}
	ws.noteSessionShell(session.ID(opened.SessionID), "bash")

	writeFrame(t, conn, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "shell.complete",
		"params": map[string]any{
			"sessionId": opened.SessionID, "cwd": "/repo", "line": "cat x", "pos": 5,
		},
	})
	direct := waitPIDFile(t, directFile)
	child := waitPIDFile(t, childFile)

	writeFrame(t, conn, map[string]any{
		"jsonrpc": "2.0", "method": "rpc.cancel", "params": map[string]any{"id": 2},
	})
	writeFrame(t, conn, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "transport.ping"})

	waittest.WaitFor(t, "completion process to be gone", func() bool {
		return errors.Is(syscall.Kill(direct, 0), syscall.ESRCH)
	})
	waittest.WaitFor(t, "completion child process to be gone", func() bool {
		return errors.Is(syscall.Kill(child, 0), syscall.ESRCH)
	})

	_ = conn.SetReadDeadline(deadlineFromNow())
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("no answer to the ping after withdrawal: %v", err)
		}
		var resp struct {
			ID *int `json:"id"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || resp.ID == nil {
			continue
		}
		if *resp.ID == 2 {
			t.Fatalf("withdrawn completion answered anyway: %s", raw)
		}
		if *resp.ID == 3 {
			break
		}
	}
}

func waitPIDFile(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waittest.WaitFor(t, "pid file "+filepath.Base(path), func() bool {
		raw, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || n <= 0 {
			return false
		}
		pid = n
		return true
	})
	return pid
}

func deadlineFromNow() time.Time {
	return time.Now().Add(2 * time.Second)
}
