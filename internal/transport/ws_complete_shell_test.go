package transport

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/completion"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

type recordingLocalCompleter struct {
	got  chan completion.Request
	done chan struct{}
}

func (c *recordingLocalCompleter) Complete(_ context.Context, req completion.Request) (*completion.Response, error) {
	select {
	case c.got <- req:
	default:
	}
	return &completion.Response{Candidates: []completion.Candidate{
		{Name: "adir", Path: req.Cwd + "/adir", Source: "path", IsDir: true},
	}}, nil
}

// The shell a local session was launched with reaches the local completer,
// and a session torn down drops its record.
func TestShellComplete_LocalSessionShellReachesTheCompleter(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	rec := &recordingLocalCompleter{got: make(chan completion.Request, 1), done: make(chan struct{})}
	ws := NewWSServer(logger, newRegWithStub(logger), WithCompleters(rec, nil))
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
	sid := session.ID(opened.SessionID)
	ws.noteSessionShell(sid, "/usr/bin/zsh")

	resp := vaultCall(t, conn, "shell.complete", map[string]any{
		"sessionId": opened.SessionID,
		"cwd":       "/repo",
		"line":      "cd ad",
		"pos":       5,
	}, 2)
	if resp.Error != nil {
		t.Fatalf("shell.complete: %+v", resp.Error)
	}
	select {
	case req := <-rec.got:
		if req.Shell != "/usr/bin/zsh" {
			t.Errorf("Request.Shell = %q, want the session's recorded shell", req.Shell)
		}
		if req.Cwd != "/repo" || req.Line != "cd ad" || req.Pos != 5 {
			t.Errorf("Request = %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("local completer never saw the request")
	}
	ws.unregisterIntegration(sid)
	if got := ws.sessionShell(sid); got != "" {
		t.Errorf("sessionShell after teardown = %q, want empty", got)
	}
}

// A remote session with an unpinned shell has no actual shell name yet: the
// placeholder "auto" must not be mistaken for one.
func TestRegisterIntegration_AutoShellIsNotRecordedAsActual(t *testing.T) {
	ws := NewWSServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)))
	sid := session.ID("0123456789abcdef0123456789abcdef")
	ws.registerIntegration(sid, string(ssh.ShellAuto), IntegrationConventional, ssh.ReasonNone, "", 0)
	if got := ws.sessionShell(sid); got != "" {
		t.Fatalf("sessionShell for auto = %q, want empty (the probe detects it)", got)
	}
	ws.registerIntegration(sid, "/bin/fish", IntegrationConventional, ssh.ReasonNone, "", 0)
	if got := ws.sessionShell(sid); got != "/bin/fish" {
		t.Fatalf("sessionShell for pinned shell = %q, want /bin/fish", got)
	}
}
