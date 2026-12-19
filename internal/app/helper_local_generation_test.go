package app

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperhost "github.com/shady2k/nocx/internal/helper/host"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/version"
)

type switchingConnectionTable struct {
	readoptConnectionService
	switchOwner func(context.Context) error
}

func (s *switchingConnectionTable) Call(ctx context.Context, op string, raw json.RawMessage) (any, error) {
	if op == proto.OpConnections {
		if err := s.switchOwner(ctx); err != nil {
			return nil, err
		}
	}
	return s.readoptConnectionService.Call(ctx, op, raw)
}

func TestLocalConnectResolvesAgainWhenItsOwnerChangesBeforeSpawn(t *testing.T) {
	oldCommit, oldDate := version.Commit, version.Date
	version.Commit, version.Date = "aaaa", "2026-12-17T00:00:00Z"
	t.Cleanup(func() { version.Commit, version.Date = oldCommit, oldDate })

	dir := endpoint.Dir(storagetest.IsolateWithHome(t))
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := endpoint.GenerationSelection{
		Generation: proto.GenerationID(strings.Repeat("a", 64)), SSH: true, Release: version.Identity(),
	}
	next := endpoint.GenerationSelection{
		Generation: proto.GenerationID(strings.Repeat("b", 64)), SSH: true,
		Release: version.BuildIdentity{Commit: "bbbb", BuiltAt: "2026-12-18T00:00:00Z"},
	}
	bind := func() error { return nil }
	if activateErr := admission.Activate(t.Context(), first, bind); activateErr != nil {
		t.Fatal(activateErr)
	}
	firstPeer := dialSwitchingHelper(t, first.Generation, &switchingConnectionTable{
		switchOwner: func(ctx context.Context) error { return admission.Activate(ctx, next, bind) },
	})
	nextPeer := dialSwitchingHelper(t, next.Generation, &readoptConnectionService{})
	opener := localHelperOpener{
		dir: dir, installed: helperlocal.Installed{Generation: first.Generation, Binary: filepath.Join(dir, "nocx-helper")},
		client: firstPeer, olderTransport: map[proto.GenerationID]*helperclient.Client{next.Generation: nextPeer},
		farConnections: newFarHelperConnections(),
	}
	client, generation, err := opener.connect(t.Context())
	if err != nil || client != nextPeer || generation != string(next.Generation) {
		t.Fatalf("connect = generation %s, error %v; want the replacement helper", generation, err)
	}
	select {
	case <-firstPeer.Done():
		t.Fatal("resolving the replacement closed the previous helper's connection")
	default:
	}
}

func dialSwitchingHelper(t *testing.T, generation proto.GenerationID, service helperhost.Service) *helperclient.Client {
	t.Helper()
	logger := discardLogger(t)
	lane := newFakeLaneConn(t.Name(), func(in io.Reader, out io.Writer) int {
		peer := helperhost.New(in, out, string(generation), string(generation), logger)
		peer.Register(service)
		if err := peer.Serve(t.Context()); err != nil {
			return 1
		}
		return 0
	})
	t.Cleanup(func() { _ = lane.Close() })
	client, err := helperclient.Dial(t.Context(), helperclient.Config{
		Exec: lane, ExpectHash: string(generation), Log: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}
