package helperfs_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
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

func TestBoundCommitDoesNotReplaceAResolvedAlias(t *testing.T) {
	root := tempTree(t)
	target := filepath.Join(root, "original")
	alias := filepath.Join(root, "alias")
	writeFile(t, target, []byte("original bytes"))
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	svc := &fsObserver{Service: newHostService(t, local.New(local.WithRoot(root)))}
	peer, _ := servePeer(t, svc, "instance-1")
	files := helperfs.NewBoundFiles(peer).Versioned()
	ctx := testContext(t)
	_, v, err := files.ReadVersion(ctx, alias, 1024)
	if err != nil {
		t.Fatal(err)
	}
	_, err = files.Commit(ctx, alias, []byte("unauthorized target"), filesystem.Expect{Version: &v})
	if !errors.Is(err, fs.ErrPermission) || string(readFile(t, target)) != "original bytes" {
		t.Fatalf("aliased commit = %v, target = %q", err, readFile(t, target))
	}
	assertNoTemporaries(t, root)
}
