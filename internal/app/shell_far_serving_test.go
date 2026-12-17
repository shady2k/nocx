package app

import (
	"context"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/hostmode"
)

// A selected helper cannot hand its shell to the local helper.
func TestShellOpenRefusesWhenFarHelperIsUnavailable(t *testing.T) {
	provider := &fakeLaneProvider{owner: t.Name(), peer: realHelperPeerWithSpawner(t)}
	store := seedGrantedDocument(t, t.TempDir(), "SHA256:fake")
	r := newTestRegistry(t, provider, store)
	_, hold, selected, err := r.openHoldingLease(context.Background(), remoteConfigFor(), "claim")
	defer hold.release()
	if err == nil || !selected {
		t.Fatalf("open = selected %v, err %v; want a refusal without fallback", selected, err)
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

func TestShellOpenCancelsWhileTheFarHelperIsStarting(t *testing.T) {
	release := make(chan struct{})
	seams := &gitFarSeams{t: t, peer: realHelperPeerWithSpawner(t), probeStarted: make(chan struct{}), probeRelease: release}
	far, _, _ := gitFarStandWithSeams(t, hostmode.Helper, seams, false)
	t.Cleanup(func() { close(release) })
	<-seams.probeStarted
	const fingerprint = "SHA256:test-host"
	provider := &fakeLaneProvider{owner: t.Name(), peer: realHelperPeerWithSpawner(t), fingerprint: fingerprint}
	r := newTestRegistry(t, provider, seedGrantedDocument(t, t.TempDir(), fingerprint))
	mustRecordHostMode(t, r.modes, fingerprint, hostmode.Helper)
	r.far = far
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), sshPaneBindingKey{}, sshPaneBinding{connectionID: "conn"}))
	cancel()
	_, hold, selected, err := r.openHoldingLease(ctx, remoteConfigFor(), "claim")
	defer hold.release()
	if !errors.Is(err, context.Canceled) || !selected || provider.laneCount() != 0 {
		t.Fatalf("cancelled helper open: selected=%v err=%v shell lanes=%d", selected, err, provider.laneCount())
	}
}
