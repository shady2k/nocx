package helperfs_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/filesystem/helperfs"
	"github.com/shady2k/nocx/internal/filesystem/local"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestBoundCommitUsesTheOpeningHelperAndChecksTheVersionAtInstall(t *testing.T) {
	root := tempTree(t)
	name := filepath.Join(root, "panel.conf")
	writeFile(t, name, []byte("read by the panel"))
	svc := &fsObserver{Service: newHostService(t, local.New(local.WithRoot(root)))}
	var changeAtInstall atomic.Bool
	svc.intercept = func(_ context.Context, op string, _ json.RawMessage, next func() (any, error)) (any, error) {
		if op == proto.OpWriteCommit && changeAtInstall.Load() {
			writeFile(t, name, []byte("external update"))
		}
		return next()
	}
	peer, _ := servePeer(t, svc, "instance-1")
	files := helperfs.NewBoundFiles(peer).Versioned()
	ctx := testContext(t)
	_, version, err := files.ReadVersion(ctx, name, 1024)
	if err != nil {
		t.Fatal(err)
	}

	installed, err := files.Commit(ctx, name, []byte("approved update"), filesystem.Expect{Version: &version})
	if err != nil || installed == version || string(readFile(t, name)) != "approved update" {
		t.Fatalf("approved commit = %+v, %v", installed, err)
	}
	changeAtInstall.Store(true)

	_, err = files.Commit(ctx, name, []byte("overwrites external update"), filesystem.Expect{Version: &installed})
	var changed *filesystem.ErrChangedSinceRead
	if !errors.As(err, &changed) || string(readFile(t, name)) != "external update" {
		t.Fatalf("commit after external update = %v, file = %q", err, readFile(t, name))
	}
	assertNoTemporaries(t, root)
}

func TestBoundCommitDoesNotReplayOnAnotherHelperAfterLosingTheReply(t *testing.T) {
	root := tempTree(t)
	name := filepath.Join(root, "panel.conf")
	svc := &fsObserver{Service: newHostService(t, local.New(local.WithRoot(root)))}
	peer, lane := servePeer(t, svc, "instance-1")
	files := helperfs.NewBoundFiles(peer).Versioned()

	svc.intercept = func(_ context.Context, op string, _ json.RawMessage, next func() (any, error)) (any, error) {
		value, err := next()
		if op == proto.OpWriteCommit {
			lane.dropReply()
		}
		return value, err
	}
	_, err := files.Commit(testContext(t), name, []byte("approved creation"), filesystem.Expect{Absent: true})
	var unknown *filesystem.ErrUnknownWriteOutcome
	if !errors.As(err, &unknown) || string(readFile(t, name)) != "approved creation" {
		t.Fatalf("lost reply = %v, file = %q", err, readFile(t, name))
	}
	assertNoTemporaries(t, root)
}
