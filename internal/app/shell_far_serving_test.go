package app

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/hostmode"
)

// A shell does not install a helper while the per-connection axis is not serving.
func TestShellOpenFallsBackWhenFarHelperIsNotServing(t *testing.T) {
	provider := &fakeLaneProvider{owner: t.Name(), peer: realHelperPeerWithSpawner(t)}
	store := seedGrantedDocument(t, t.TempDir(), "SHA256:fake")
	r := newTestRegistry(t, provider, store)
	_, hold, selected, err := r.openHoldingLease(context.Background(), remoteConfigFor(), "claim")
	defer hold.release()
	if err != nil || selected {
		t.Fatalf("open = selected %v, err %v; want fallback", selected, err)
	}
}

func TestShellOpenUsesServingLeaseWithoutClosingItsClient(t *testing.T) {
	seams := &gitFarSeams{t: t, peer: realHelperPeerWithSpawner(t)}
	far, _, _ := gitFarStandWithSeams(t, hostmode.Helper, seams, true)
	lease, ok := far.Serving("conn")
	if !ok {
		t.Fatal("helper is not serving")
	}
	const fingerprint = "SHA256:test-host" // the key gitFarStandWithSeams reports
	provider := &fakeLaneProvider{owner: t.Name(), peer: realHelperPeerWithSpawner(t), fingerprint: fingerprint}
	r := newTestRegistry(t, provider, seedGrantedDocument(t, t.TempDir(), fingerprint))
	mustRecordHostMode(t, r.modes, fingerprint, hostmode.Helper)
	r.far = far
	ctx := context.WithValue(context.Background(), sshPaneBindingKey{}, sshPaneBinding{connectionID: "conn"})
	opened, hold, selected, err := r.openHoldingLease(ctx, remoteConfigFor(), "claim")
	defer hold.release()
	if err != nil || !selected || opened.Session == nil {
		t.Fatalf("open selected=%v session=%v err=%v", selected, opened.Session, err)
	}
	r.hosts[opened.Session.ID()].sessionEnded()
	select {
	case <-lease.Client().Done():
		t.Fatal("shell closed the panel client")
	default:
	}
	if got := seams.installs.Load(); got != 0 {
		t.Fatalf("helper installs = %d, want none", got)
	}
	if got := provider.laneCount(); got != 1 {
		t.Fatalf("shell lanes = %d, want one separate from the panel client", got)
	}
}

func TestShellOpenDoesNotWaitForStartingFarHelper(t *testing.T) {
	release := make(chan struct{})
	seams := &gitFarSeams{t: t, peer: realHelperPeerWithSpawner(t), probeStarted: make(chan struct{}), probeRelease: release}
	far, _, _ := gitFarStandWithSeams(t, hostmode.Helper, seams, false)
	t.Cleanup(func() { close(release) })
	<-seams.probeStarted
	const fingerprint = "SHA256:test-host" // the key gitFarStandWithSeams reports
	provider := &fakeLaneProvider{owner: t.Name(), peer: realHelperPeerWithSpawner(t), fingerprint: fingerprint}
	r := newTestRegistry(t, provider, seedGrantedDocument(t, t.TempDir(), fingerprint))
	mustRecordHostMode(t, r.modes, fingerprint, hostmode.Helper)
	r.far = far
	ctx := context.WithValue(context.Background(), sshPaneBindingKey{}, sshPaneBinding{connectionID: "conn"})
	_, hold, selected, err := r.openHoldingLease(ctx, remoteConfigFor(), "claim")
	defer hold.release()
	if err != nil || selected {
		t.Fatalf("starting helper: selected=%v err=%v", selected, err)
	}
}
