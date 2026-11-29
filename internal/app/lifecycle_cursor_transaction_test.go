package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclecommit"
)

// The frame's entries, applied cursor and notifications must agree even
// when every transaction fails after the cursor write, at commit.
func TestAFrameThatCannotCommitLeavesItsRowsCursorAndNotificationUnchanged(t *testing.T) {
	ctx := context.Background()
	cfg := content.Config{
		Path:   filepath.Join(t.TempDir(), "content.db"),
		Key:    make([]byte, 32),
		Budget: content.Budget{RetentionBytes: 1 << 30, DiskCeilingBytes: 2 << 30, CompactionFloor: 0.8},
		FrameTimer: func(d time.Duration, fire func()) func() bool {
			if d == content.LifecycleFrameMaxHold {
				// The frame transaction's bound wins as commit disarms it.
				return func() bool { fire(); return false }
			}
			fire()
			return func() bool { return false }
		},
	}
	db, openErr := content.Open(ctx, cfg)
	if openErr != nil {
		t.Fatal(openErr)
	}
	t.Cleanup(func() { _ = db.Close() })
	const sid = "0123456789abcdef0123456789abcdef"
	const entry = "shell-build"
	previous := uint64(20)
	ledger := db.Ledger()
	if err := ledger.CreateSession(ctx, content.Session{ID: sid, WorkspaceID: content.DefaultWorkspaceID, LifecycleApplied: &previous}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.EnsureEnvironment(ctx, content.Environment{ID: "local", Kind: content.EnvLocal}); err != nil {
		t.Fatal(err)
	}
	cursor := newLifecycleCursor(ledger, nil)
	cursor.bind(sid, 20)
	cursor.relayed(20, 40)
	var told bool
	var verdicts []bool
	type turnKey struct{}
	turnCtx := context.WithValue(ctx, turnKey{}, true)
	entrySession := sid
	frameErr := cursor.applyFrame(turnCtx, 20, lifecycle.KindStart, func(ctx context.Context) {
		if ctx.Value(turnKey{}) != true {
			t.Error("the store's transaction context lost the frame's lane turn")
		}
		if _, err := ledger.Submit(ctx, content.SubmitEntry{
			ID: entry, Client: "lifecycle-shell", EnvironmentID: "local", Cwd: "/", Intent: "make build",
			Kind: content.EntryShell, Source: content.SourceUser, SessionID: &entrySession,
		}); err != nil {
			t.Errorf("Submit in frame: %v", err)
		}
		lifecyclecommit.OnCommit(ctx, func() { told = true })
		lifecyclecommit.After(ctx, nil, func(committed bool) { verdicts = append(verdicts, committed) })
	})
	var expired *content.FrameExpiredError
	if !errors.Is(frameErr, content.ErrLifecycleFrameFailed) || !errors.As(frameErr, &expired) {
		t.Fatalf("applyFrame = %v, want the frame to fail at commit", frameErr)
	}
	if told || len(verdicts) != 1 || verdicts[0] {
		t.Fatalf("sent notification = %v; verdicts = %v, want no notification and one rollback verdict", told, verdicts)
	}
	if cursor.appliedThrough(40) {
		t.Fatal("the failed frame advanced the applied cursor in memory")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, openErr := content.Open(ctx, cfg)
	if openErr != nil {
		t.Fatal(openErr)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if row, err := reopened.Ledger().Entry(ctx, entry); err != nil || row != nil {
		t.Fatalf("entry after restart = %v, %v, want no entry", row, err)
	}
	pending, err := reopened.Reconcile().Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].SessionID != sid || pending[0].LifecycleApplied == nil || *pending[0].LifecycleApplied != previous {
		t.Fatalf("bindings after restart = %+v, want session %s at cursor %d", pending, sid, previous)
	}
}
