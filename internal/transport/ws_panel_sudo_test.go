package transport

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/assistant"
)

func TestPanelSudoStartsOnceAndRevokesAnOpenDialog(t *testing.T) {
	e := newLifecycleTestEnv(t)
	sid := e.openSession(t, 1)
	e.ws.connsMu.Lock()
	var owner uint64
	for conn := range e.ws.conns {
		owner = conn.id
	}
	e.ws.connsMu.Unlock()
	panelCtx, closePanel := context.WithCancel(t.Context())
	defer closePanel()
	e.ws.SetRemoteSudoHost(remoteSudoTestHost{})
	binding := assistant.EffectBinding{Owner: owner, Session: sid, Connection: "remote", Module: "logs"}
	_, release, err := e.ws.OpenPanelSudo(panelCtx, binding, "panel-attempt", "sudo -A -- journalctl -f")
	if release != nil {
		release()
	}
	if !errors.Is(err, errRemoteSudoUnavailable) {
		t.Fatal("opened a panel sudo grant without a host")
	}
	binding.Host = "remote test"
	callbacks, revoke, err := e.ws.OpenPanelSudo(panelCtx, binding, "panel-attempt", "sudo -A -- journalctl -f")
	if err != nil {
		t.Fatal(err)
	}
	defer revoke()
	if !callbacks.CheckStart(t.Context()) || callbacks.CheckStart(t.Context()) {
		t.Fatal("grant did not authorize exactly one start")
	}
	password, done := raiseRemoteSudoChallenge(t, callbacks, 1)
	prompt := readRemoteSudoPrompt(t, e)
	closePanel()
	reply, _ := callAndReadAll(t, e.conn, "session.sudoPasswordResolved",
		map[string]any{"requestId": prompt.RequestID, "outcome": "submit", "password": fmt.Sprintf("synthetic-%d", owner)}, 2)
	if reply.Error == nil {
		t.Fatal("a revoked panel accepted an answer")
	}
	select {
	case value := <-password:
		defer clear(value)
		if len(value) != 0 {
			t.Fatal("a revoked panel delivered a secret")
		}
	case <-time.After(wantWithin):
		t.Fatal("closing the panel did not settle the prompt")
	}
	if err := <-done; err == nil {
		t.Fatal("revoked prompt succeeded")
	}
}
