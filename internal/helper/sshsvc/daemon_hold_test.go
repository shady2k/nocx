//go:build nocx_local_ssh

package sshsvc

import (
	"context"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
)

func TestDaemonHoldFollowsPaneOwner(t *testing.T) {
	s := New(&holdClient{}, logtest.Slog(t))
	active := 0
	s.SetAdmission(func() (func(), error) {
		active++
		return func() { active-- }, nil
	})
	conn := host.New(brokenWire{}, brokenWire{}, "hash", "instance", logtest.Slog(t))
	if err := s.retainPane(t.Context(), conn, "pane", testKey(), "auto"); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("active holds = %d", active)
	}
	s.ConnectionClosed(conn)
	if active != 0 {
		t.Fatalf("owner disconnect leaked %d holds", active)
	}
}

func TestDaemonHoldReleasedOnFailedConnection(t *testing.T) {
	s := New(&holdClient{}, logtest.Slog(t))
	active := 0
	s.SetAdmission(func() (func(), error) {
		active++
		return func() { active-- }, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := s.acquirePooled(ctx, nil, proto.SSHDestination{}, false, "", false, 0)
	if err == nil {
		t.Fatal("cancelled open succeeded")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("context was not cancelled")
	}
	if active != 0 {
		t.Fatalf("failed open leaked %d holds", active)
	}
}
