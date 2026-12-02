package app

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/panedriver"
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

// An unpinned profile's first open authenticates through the fallback. That
// key unlocks the connection's background helper decision; a later open on
// the same connection can then use the far helper without replacing the first.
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
	cfg.PaneID = "alx895-pane"
	cfg.ProfileID = "ssh:alx895"
	cfg.Cols, cfg.Rows = 80, 24
	first, selected, err := hosted.OpenHosted(t.Context(), cfg, "alx895-first")
	if err != nil || !selected || first.Session == nil {
		t.Fatalf("first open: selected=%v, session=%v, err=%v", selected, first.Session, err)
	}
	defer func() { _ = first.Session.Close() }()
	if n := provider.laneCount(); n != 0 || first.HelperCommand != "" {
		t.Fatalf("first open used a far helper: %d shell lanes, command %q", n, first.HelperCommand)
	}

	connection := alx895ConnectionAt(t, farConns, service.connectionID)
	if connection.HostKeyFingerprint != service.fingerprint {
		t.Fatalf("farConnections entry %q has fingerprint %q, want the fallback's authenticated %q",
			service.connectionID, connection.HostKeyFingerprint, service.fingerprint)
	}
	// Deliver the local helper's link-state observation. It does not carry a
	// fingerprint, so the background decision relies on the open's record.
	farConns.Apply("", proto.ConnectionStateEvent{
		ConnectionID: service.connectionID, Seq: 1, Generation: 1,
		State: proto.ConnectionConnected, PlainShells: 1, ShellReady: true,
	})
	waitForServingFarShellFixture(t, remote.far, service.connectionID)

	cfg = stand.sshConfig("helper", nil)
	cfg.PaneID = "alx895-next-pane"
	cfg.ProfileID = "ssh:alx895"
	cfg.Cols, cfg.Rows = 80, 24
	second, selected, err := hosted.OpenHosted(t.Context(), cfg, "alx895-next")
	if err != nil || !selected || second.Session == nil {
		t.Fatalf("second open: selected=%v, session=%v, err=%v", selected, second.Session, err)
	}
	defer func() { _ = second.Session.Close() }()
	if n := provider.laneCount(); n != 1 || second.HelperCommand == "" || second.Fingerprint != service.fingerprint {
		t.Fatalf("second open did not use the authenticated far helper: %d shell lanes, command %q, key %q",
			n, second.HelperCommand, second.Fingerprint)
	}
	if pin := provider.asked(0).pin; pin != service.fingerprint {
		t.Fatalf("far shell lane pin = %q, want %q", pin, service.fingerprint)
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
