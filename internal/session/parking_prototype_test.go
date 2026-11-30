package session

import (
	"testing"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/pty"
)

// The parking prototype asks whether one pane can hold two independent
// session lifetimes. A registry collision or a close that retires both
// sessions would require changing session ownership before trying a pane stack.
func TestParkingPrototypeRegistryKeepsLocalIncarnation(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	reg := New(logger, nil)
	ctx := t.Context()
	const pane = "0198f2b0-0000-7000-8000-0000000000b7"

	local, err := reg.Adopt(ctx, Config{Kind: KindLocal, PaneID: pane, Cols: 92, Rows: 27}, NewID(), pty.NewStub(logger))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.EndSession(local.ID()) })
	remote, err := reg.Adopt(ctx, Config{Kind: KindRemote, PaneID: pane, Cols: 80, Rows: 24}, NewID(), pty.NewStub(logger))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.EndSession(remote.ID()) })

	if local.PaneID() != pane || remote.PaneID() != pane || len(reg.List()) != 2 {
		t.Fatalf("same-pane sessions did not coexist: local pane %q, remote pane %q, inventory %v", local.PaneID(), remote.PaneID(), reg.List())
	}
	if resizeErr := remote.Resize(ctx, Size{Cols: 110, Rows: 35}); resizeErr != nil {
		t.Fatal(resizeErr)
	}
	if endErr := reg.EndSession(remote.ID()); endErr != nil {
		t.Fatal(endErr)
	}
	select {
	case <-remote.Done():
	default:
		t.Fatal("ending remote left its channel open")
	}
	restored, err := reg.Get(local.ID())
	if err != nil || restored != local || restored.Identity() != local.Identity() {
		t.Fatalf("get parked incarnation after remote ended: %v, %v", restored, err)
	}
	select {
	case <-restored.Done():
		t.Fatal("ending remote closed the parked channel")
	default:
	}
	if got := restored.EffectiveSize(); got != (Size{Cols: 92, Rows: 27}) {
		t.Fatalf("parked session size = %+v, want 92x27", got)
	}
	if err := restored.Resize(ctx, Size{Cols: 100, Rows: 30}); err != nil {
		t.Fatalf("resize restored session: %v", err)
	}
}
