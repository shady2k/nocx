package app

import (
	"testing"

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/waittest"
)

// attachFarShellFixture gives the panel axis and the shell provider separate
// clients of the same far daemon. The shell channel is still opened by the
// production carrier through the registry's lane provider.
func attachFarShellFixture(t *testing.T, reg *helperRegistry, source *farHelperConnections, provider *fakeLaneProvider) *gitFarSeams {
	t.Helper()
	seams := &gitFarSeams{t: t, peer: provider.peer}
	reg.far = farhelper.New(farhelper.Config{
		Clock: hostconntest.New(), Connections: source, Modes: reg.modes, Consents: reg.consent,
		Probe: seams, Install: seams, Dial: seams, Log: farHelperTestLogger(t),
	})
	t.Cleanup(reg.far.Close)
	return seams
}

// serveFarShellFixture models a connection whose background decision already
// found the installed helper. Its fingerprint matches the shell's own probe.
func serveFarShellFixture(t *testing.T, reg *helperRegistry, provider *fakeLaneProvider, destination proto.SSHDestination) sshPaneBinding {
	t.Helper()
	return serveFarShellConnection(t, reg, provider, destination, "conn")
}

func serveFarShellConnection(t *testing.T, reg *helperRegistry, provider *fakeLaneProvider, destination proto.SSHDestination, id string) sshPaneBinding {
	t.Helper()
	fingerprint := (&fakeProbeConn{fingerprint: provider.fingerprint}).HostKeyFingerprint()
	if reg.modes == nil {
		reg.modes = newTestHostModes(t)
	}
	mustRecordHostMode(t, reg.modes, fingerprint, hostmode.Helper)
	source := newFarHelperConnections()
	source.Observe(farhelper.Connection{
		ID: id, Destination: destination, HostKeyFingerprint: fingerprint,
		State: hostconn.Connected,
	})
	attachFarShellFixture(t, reg, source, provider)
	waitForServingFarShellFixture(t, reg.far, id)
	return sshPaneBinding{connectionID: id}
}

func waitForServingFarShellFixture(t *testing.T, far *farhelper.Registry, id string) {
	t.Helper()
	waittest.WaitFor(t, "the far helper to serve connection "+id, func() bool {
		_, ok := far.Serving(id)
		return ok
	})
}
