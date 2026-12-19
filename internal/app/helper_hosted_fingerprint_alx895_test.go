package app

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
)

// alx895SSHService is this machine's helper's ssh service for the connection
// identity alone: a bind answers a stable id, a lease answers a stable host
// key, and the table is empty. The remote helper's own decisions are a fake
// provider's, not this service's.
type alx895SSHService struct {
	connectionID string
	fingerprint  string
}

func (*alx895SSHService) Refusal(err error) (string, json.RawMessage) {
	if refusal, ok := err.(*proto.Refusal); ok {
		return refusal.Code, refusal.Details
	}
	return "", nil
}
func (*alx895SSHService) Name() string { return proto.ServiceSSH }
func (*alx895SSHService) Ops() []string {
	return []string{proto.OpConnection, proto.OpConnections, proto.OpLease}
}

func (*alx895SSHService) ParamsSchema(op string) *host.Schema {
	switch op {
	case proto.OpConnection:
		return host.SchemaFor(proto.ConnectionParams{})
	case proto.OpConnections:
		return host.SchemaFor(proto.ConnectionsParams{})
	case proto.OpLease:
		return host.SchemaFor(proto.LeaseParams{})
	default:
		return nil
	}
}

func (s *alx895SSHService) Call(_ context.Context, op string, _ json.RawMessage) (any, error) {
	switch op {
	case proto.OpConnection:
		return proto.ConnectionResult{ConnectionID: s.connectionID}, nil
	case proto.OpConnections:
		return proto.ConnectionsResult{}, nil
	case proto.OpLease:
		return proto.LeaseResult{Lease: proto.LeaseID{1}, HostKeyFingerprint: s.fingerprint}, nil
	default:
		return nil, &proto.Refusal{Code: proto.ErrCodeUnknownOp}
	}
}

func alx895PaneStand(t *testing.T) (*paneStand, *alx895SSHService) {
	t.Helper()
	stand := startPaneStand(t)
	dir, err := os.MkdirTemp("", "alx895-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	spawner := &scriptedSpawner{}
	service := &alx895SSHService{connectionID: "alx895-conn", fingerprint: "SHA256:local"}
	daemon := startLocalEndpointWith(t, dir, stand.daemon.generation, spawner, spawner, service)
	stand.opener.dir = daemon.dir
	stand.daemon = daemon
	return stand, service
}

func alx895ConnectionAt(t *testing.T, source *farHelperConnections, id string) farhelper.Connection {
	t.Helper()
	for _, connection := range source.List() {
		if connection.ID == id {
			return connection
		}
	}
	t.Fatalf("connection %q is absent from the far-helper source: %+v", id, source.List())
	return farhelper.Connection{}
}

// An unpinned profile's first open supplies the authenticated key to the
// connection decision and waits for the remote helper to own its first shell.
func TestRemoteHelperOpenRecordsTheAuthenticatedFingerprint(t *testing.T) {
	stand, service := alx895PaneStand(t)
	provider := &fakeLaneProvider{owner: t.Name(), peer: realHelperPeerWithSpawner(t), fingerprint: service.fingerprint}
	store := seedGrantedDocument(t, t.TempDir(), service.fingerprint)
	remote := newTestRegistry(t, provider, store)
	mustRecordHostMode(t, remote.modes, service.fingerprint, hostmode.Helper)

	stand.opener.modes = remote.modes
	stand.opener.paneConns = panedriver.New("alx895-fingerprint", nil)
	farConns := newFarHelperConnections()
	stand.opener.farConnections = farConns
	seams := attachFarShellFixture(t, remote, farConns, provider)

	hosted := &hostedOpeners{local: stand.opener, remote: remote}
	cfg := stand.sshConfig("helper", nil)
	cfg.ShellInput = true
	cfg.PaneID = "alx895-pane"
	cfg.ProfileID = "ssh:alx895"
	cfg.Cols, cfg.Rows = 80, 24
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type result struct {
		opened   transport.HostedSessionOpen
		selected bool
		err      error
	}
	answer := make(chan result, 1)
	go func() {
		opened, selected, err := hosted.OpenHosted(ctx, cfg, "alx895-first")
		answer <- result{opened, selected, err}
	}()
	waittest.WaitFor(t, "the first open to record its authenticated key", func() bool {
		for _, connection := range farConns.List() {
			if connection.ID == service.connectionID && connection.HostKeyFingerprint == service.fingerprint {
				return true
			}
		}
		return false
	})
	farConns.Apply("", proto.ConnectionStateEvent{
		ConnectionID: service.connectionID, Seq: 1, Generation: 1,
		State: proto.ConnectionConnected,
	})
	var first transport.HostedSessionOpen
	select {
	case got := <-answer:
		first = got.opened
		if got.err != nil || !got.selected || first.Session == nil {
			t.Fatalf("first open: selected=%v, session=%v, err=%v", got.selected, first.Session, got.err)
		}
	case <-ctx.Done():
		t.Fatal("the first open did not receive a far shell")
	}
	defer func() { _ = first.Session.Close() }()
	if n := provider.laneCount(); n != 1 || first.HelperCommand == "" || first.Fingerprint != service.fingerprint {
		t.Fatalf("first open did not use the authenticated far helper: %d shell lanes, command %q, key %q",
			n, first.HelperCommand, first.Fingerprint)
	}

	cfg = stand.sshConfig("helper", nil)
	cfg.ShellInput = true
	cfg.PaneID = "alx895-next-pane"
	cfg.ProfileID = "ssh:alx895"
	cfg.Cols, cfg.Rows = 80, 24
	second, selected, err := hosted.OpenHosted(t.Context(), cfg, "alx895-next")
	if err != nil || !selected || second.Session == nil {
		t.Fatalf("second open: selected=%v, session=%v, err=%v", selected, second.Session, err)
	}
	defer func() { _ = second.Session.Close() }()
	if n := provider.laneCount(); n != 2 || second.HelperCommand == "" || second.Fingerprint != service.fingerprint {
		t.Fatalf("second open did not use the authenticated far helper: %d shell lanes, command %q, key %q",
			n, second.HelperCommand, second.Fingerprint)
	}
	for i := range 2 {
		if pin := provider.asked(i).pin; pin != service.fingerprint {
			t.Fatalf("far shell lane %d pin = %q, want %q", i, pin, service.fingerprint)
		}
	}
	if len(stand.daemon.spawner.sshSpawns()) != 0 {
		t.Fatal("a helper-mode open asked the local helper to spawn")
	}
	if seams.installs.Load() != 0 {
		t.Fatal("the fixture's installed helper was installed again")
	}
	select {
	case <-first.Session.Done():
		t.Fatal("opening the far shell ended the working first shell")
	default:
	}
}

// TestScriptOpenRecordsTheAuthenticatedFingerprintFromTheLocalBranch is the
// pair: when the far host declines, the local opener still learns the key from
// its own authenticated lease and records it exactly as before.
func TestScriptOpenRecordsTheAuthenticatedFingerprintFromTheLocalBranch(t *testing.T) {
	provider := &fakeLaneProvider{owner: t.Name(), peer: realHelperPeerWithSpawner(t)}
	store := seedGrantedDocument(t, t.TempDir(), "SHA256:fake")
	remote := newTestRegistry(t, provider, store)
	mustRecordHostMode(t, remote.modes, "SHA256:fake", hostmode.Script)

	stand, service := alx895PaneStand(t)
	stand.opener.modes = remote.modes
	stand.opener.paneConns = panedriver.New("alx895-script-fingerprint", nil)
	farConns := newFarHelperConnections()
	stand.opener.farConnections = farConns

	hosted := &hostedOpeners{local: stand.opener, remote: remote}
	cfg := stand.sshConfig("script", nil)
	cfg.PaneID = "alx895-script-pane"
	cfg.ProfileID = "ssh:alx895-script"
	cfg.Cols, cfg.Rows = 80, 24
	opened, _, err := hosted.OpenHosted(context.Background(), cfg, "alx895-script-claim")
	if err != nil {
		t.Fatalf("open through this machine's helper: %v", err)
	}
	defer func() { _ = opened.Session.Close() }()

	connection := alx895ConnectionAt(t, farConns, service.connectionID)
	if connection.HostKeyFingerprint != service.fingerprint {
		t.Errorf("farConnections entry %q has fingerprint %q, want the local lease's %q",
			service.connectionID, connection.HostKeyFingerprint, service.fingerprint)
	}
}
