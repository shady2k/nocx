package transport

import (
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/waittest"
)

type replaceBeforeRetirement struct {
	session.Registry
	chosen        chan struct{}
	continueClose chan struct{}
}

func (r *replaceBeforeRetirement) PrepareEndSession(id session.ID, expected ...session.Identity) (session.Session, func() error, error) {
	close(r.chosen)
	<-r.continueClose
	return r.Registry.PrepareEndSession(id, expected...)
}

func TestCloseLayoutDoesNotEndReplacementIncarnation(t *testing.T) {
	ctx, logger := logtest.New(t)
	reg := session.New(logger, nil)
	selected := &replaceBeforeRetirement{
		Registry: reg, chosen: make(chan struct{}), continueClose: make(chan struct{}),
	}
	ws := NewWSServer(logger, selected)
	ws.lifetimeCtx = ctx
	const id session.ID = "0123456789abcdef0123456789abcdef"
	cfg := session.Config{Kind: session.KindRemote, PaneID: "old-pane"}
	old, err := reg.Adopt(ctx, cfg, id, newExitEndableChannel())
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ws.closeSessionsForPanes(map[string]struct{}{cfg.PaneID: {}})
	}()
	waittest.WaitFor(t, "layout closer selects the original incarnation", func() bool {
		select {
		case <-selected.chosen:
			return true
		default:
			return false
		}
	})
	defer func() {
		close(selected.continueClose)
		waittest.WaitFor(t, "layout closer finishes", func() bool {
			select {
			case <-done:
				return true
			default:
				return false
			}
		})
	}()
	if endErr := reg.EndSession(old.ID()); endErr != nil {
		t.Fatal(endErr)
	}
	newChannel := newExitEndableChannel()
	replacement, err := reg.Adopt(ctx, cfg, id, newChannel)
	if err != nil {
		t.Fatal(err)
	}
	// Check after the original close returns and the replacement can again
	// receive input. Its channel and registry entry must still be its own.
	t.Cleanup(func() {
		got, err := reg.Get(id)
		if err != nil || got != replacement {
			t.Fatalf("the replacement lost its registry entry: %v", err)
		}
		if _, err := replacement.Write([]byte("input")); err != nil {
			t.Fatalf("the replacement refused input: %v", err)
		}
		if closed, ended := newChannel.state(); closed || ended {
			t.Fatal("the replacement's channel was closed")
		}
	})
}
