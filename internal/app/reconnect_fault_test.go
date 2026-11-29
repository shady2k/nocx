//go:build nocx_local_ssh

package app

// THE RECONNECTION'S FAULT HARNESS (nocx-oalo1.7.4, ALX-2115).
//
// WHAT A PERSON CAN DO THAT THEY COULD NOT BEFORE, and what these tests
// watch: a tab whose shell lives on a helper comes back into THAT shell after
// the link to the helper died — no second shell, no divider, and no command
// run twice — and a helper that cannot be asked costs a WAIT rather than a
// shell beside a live one.
//
// THE LINK THAT DIES IS THE COORDINATOR'S LINK TO THE HELPER THAT HOLDS THE
// SHELL, and that is the whole shape of the case. The far helper keeps the
// shell through the loss (D1: the sessions outlive the connection), so the
// question the reconnect asks is not "is the shell alive" but "could anybody
// be asked" — and those two have different consequences:
//
//   - a DEAF link (the fault proxy's blackhole) is nobody could be asked: the
//     inventory ask times out, and the answer must be a WAIT. The host's
//     inventory is unchanged, because a slow helper must never cost a person
//     a second shell beside a live one (C16).
//   - a link that DIED (the fault proxy's reboot, which answers the next byte
//     with a reset) is the same case with the host's state gone: the
//     coordinator dials again and the helper still holds the shell, so the
//     SAME shell comes back (Q5, C7).
//   - a shell the helper really ended is CONFIRMED ABSENCE — the one answer
//     that justifies another shell, and the reattacher itself opens nothing
//     (C7).
//
// THE HARNESS IS THE REATTACH FIXTURE'S (pane_reattach_test.go) with the
// helper reached THROUGH A RELAY: the shipped opener, the real helper daemon,
// the real session service and the real reattacher are all in place, and the
// only thing that is new is that the link between them can be made to
// misbehave on cue.
//
// NO TIMING: every wait is on the fact being asked for — the reattacher's
// answer, the helper's inventory — and the only duration in the file is the
// bound on an attempt that must fail (a deaf link cannot answer), which is a
// limit and not an expectation.

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/sshtest"
	"github.com/shady2k/nocx/internal/transport"
)

// faultReattachFixture is one coordinator, one helper daemon behind a relay,
// and one live hosted shell whose link to the helper can be broken.
type faultReattachFixture struct {
	*reattachFixture
	proxy *sshtest.FaultProxy
	// spawner is the helper's own spawner, so the test can count what the
	// host was asked to start — the "no command re-run" half of C7 at the only
	// level where it can be counted.
	spawner *scriptedSpawner
	// pending is the durable binding the open wrote, which names the
	// generation the helper's own close-session operation needs.
	pending content.PendingSession
}

// newFaultReattachFixture assembles the stand: the helper daemon is reached
// through a relay, and everything else is the shipped path.
func newFaultReattachFixture(t *testing.T) *faultReattachFixture {
	t.Helper()
	spawner := &scriptedSpawner{}
	svc := helpersession.New(helpersession.Options{
		Generation: proto.GenerationID(syntheticArtifactHash),
		Spawner:    spawner,
		Log:        discardLogger(t),
	})
	// The daemon ends with the test that started it, so the sessions it holds
	// do too (nocx-1ebrs.66.1.29).
	t.Cleanup(svc.Close)

	// The helper's own end of the relay: a socket the relay dials.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the helper's end: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	proxy := sshtest.NewFaultProxy(t, ln.Addr().String())

	provider := &fakeLaneProvider{owner: t.Name(), peer: relayedHelperPeer(t, svc, ln, proxy.Addr())}
	first := newCoordinator(t, provider)
	binding := openHostedFixture(t, first, "pane-rewire")
	tp := transport.NewWSServer(log.NewSlogAdapter(discardLogger(t)), first.sess)
	if err := tp.Start(context.Background()); err != nil {
		t.Fatalf("start the transport half: %v", err)
	}
	t.Cleanup(func() { _ = tp.Stop(context.Background()) })
	return &faultReattachFixture{
		reattachFixture: &reattachFixture{
			coordinator: first, svc: svc, tp: tp,
			binding: binding.SessionID, paneID: binding.PaneID,
			reattacher: &paneShellReattacher{
				registry: first.reg,
				pass:     &readoptPass{registry: first.reg, adopter: tp},
				// The bound on ONE attempt. A deaf link cannot answer, so the
				// attempt must end; the bound is a limit and not a wait the
				// assertions depend on.
				timeout: 2 * time.Second,
			},
		},
		proxy:   proxy,
		spawner: spawner,
		pending: binding,
	}
}

// relayedHelperPeer is the helper's side of the relay: the same daemon the
// other fixture serves over a pipe, reached here through the fault proxy so
// the link can be made deaf or killed.
//
// THE TWO DIRECTIONS ARE COPIED, not proxied by the shell: the coordinator's
// bytes travel down the relay to the helper, and the helper's answers travel
// back up it. The helper serves the protocol on the socket the relay dialled,
// which is what makes a blackhole DEAF rather than DEAD — the helper is still
// there, holding the shell, and simply cannot be reached.
func relayedHelperPeer(t *testing.T, svc *helpersession.Service, ln net.Listener, relayAddr string) func(in io.Reader, out io.Writer) int {
	t.Helper()
	return func(in io.Reader, out io.Writer) int {
		// The coordinator's end of the relay. Dialling it is what makes the
		// relay dial the helper's listener, so it comes first.
		down, err := net.Dial("tcp", relayAddr)
		if err != nil {
			t.Errorf("dial the relay: %v", err)
			return 1
		}
		defer func() { _ = down.Close() }()
		// The helper's end: the socket the relay dialled.
		upstream, err := ln.Accept()
		if err != nil {
			t.Errorf("accept the helper's end: %v", err)
			return 1
		}
		defer func() { _ = upstream.Close() }()
		go func() {
			_, _ = io.Copy(down, in)
			// THE COORDINATOR'S END WENT AWAY: closing the relay's client
			// side is what lets the helper's Serve return, and a helper that
			// never returned would be a lane that never ended.
			_ = down.Close()
		}()
		go func() { _, _ = io.Copy(out, down) }()
		h := host.New(upstream, upstream, syntheticArtifactHash, "instance-1", discardLogger(t))
		h.Register(svc)
		// THE CONNECTION IS BOUND TO THE SERVICE AND NOT THE OTHER WAY
		// ROUND: the sessions outlive the connection, which is the whole of
		// D1 and the reason a broken link leaves the shell alive.
		release := svc.Bind(h)
		defer release()
		if err := h.Serve(context.Background()); err != nil {
			return 1
		}
		return 0
	}
}

// hostShells is what the helper holds, and how many processes it started.
func (f *faultReattachFixture) hostShells(t *testing.T) []proto.SessionEntry {
	t.Helper()
	return helperSessionsOnHost(t, f.svc)
}

// spawned is how many processes the helper was asked to start, which is the
// "no command re-run" half of C7 counted where it can be counted.
func (f *faultReattachFixture) spawned(t *testing.T) int {
	t.Helper()
	f.spawner.mu.Lock()
	defer f.spawner.mu.Unlock()
	return f.spawner.spawned
}

// TestABlackholedHelperLinkWaitsAndSpawnsNothingThenTakesTheSameShellBack
// is C16 and Q5 together, because they are the same moment seen from two
// sides: the link is deaf, so nobody can be asked, and a helper nobody could
// be asked must cost a WAIT and never a second shell.
//
// The wait is what the first attempt answers; the same shell is what the
// attempt after the host returns answers.
func TestABlackholedHelperLinkWaitsAndSpawnsNothingThenTakesTheSameShellBack(t *testing.T) {
	f := newFaultReattachFixture(t)
	before, ok := shellOnHost(t, f.svc, f.binding)
	if !ok {
		t.Fatalf("the fixture's shell %q is not on the host", f.binding)
	}
	spawnedBefore := f.spawned(t)
	heldBefore := len(f.hostShells(t))
	f.lose(t)

	// THE LINK GOES DEAF. The helper is alive and still holds the shell; the
	// coordinator simply cannot reach it.
	f.proxy.Blackhole()

	_, took, err := f.reattacher.ReattachPaneShell(context.Background(), f.spec(f.binding), f.route())
	var waiting *transport.PaneShellWait
	if took || !errors.As(err, &waiting) {
		t.Fatalf("a deaf helper answered took=%t err=%v, want a WAIT the automatic loop retries (C16)", took, err)
	}
	// AND NOTHING WAS SPAWNED. A slow helper is the case C16 exists for: the
	// answer must not cost a person a second shell beside a live one.
	if got := f.spawned(t); got != spawnedBefore {
		t.Fatalf("a refused re-attachment spawned %d process(es), want %d", got, spawnedBefore)
	}
	if got := len(f.hostShells(t)); got != heldBefore {
		t.Fatalf("a refused re-attachment changed what the host holds: %d, want %d", got, heldBefore)
	}

	// THE HOST RETURNS. The same attempt, asked again, now gets an answer.
	f.proxy.Pass()
	taken, took, err := f.reattacher.ReattachPaneShell(context.Background(), f.spec(f.binding), f.route())
	if err != nil {
		t.Fatalf("re-attach after the link returned: %v", err)
	}
	if !took || taken.Session == nil {
		t.Fatal(`a helper that holds the shell answered "absent"`)
	}
	if got := string(taken.Session.ID()); got != f.binding {
		t.Fatalf("re-attached %q, want the same shell %q", got, f.binding)
	}
	// THE SAME PROCESS, not only the same id: the host's own record of the
	// process is what says the shell that was there is the shell that is back.
	after, ok := shellOnHost(t, f.svc, f.binding)
	if !ok {
		t.Fatalf("the shell %q left the host's inventory during the re-attachment", f.binding)
	}
	if after.startedAt != before.startedAt || after.pid != before.pid {
		t.Fatalf("the re-attachment answers a different process: before %+v after %+v", before, after)
	}
	// AND NOTHING WAS RUN AGAIN. The helper was asked to start nothing, and it
	// holds exactly the one shell it held before the loss.
	if got := f.spawned(t); got != spawnedBefore {
		t.Fatalf("the re-attachment spawned %d process(es), want %d", got, spawnedBefore)
	}
	if got := len(f.hostShells(t)); got != heldBefore {
		t.Fatalf("the host holds %d entries after the re-attachment, want %d", got, heldBefore)
	}
}

// TestADeadLinkIsReachedAgainAndTheSameShellComesBack is the reboot shape: the
// host lost the flow's state behind it, so the coordinator's next byte is
// answered with a reset and the link is DEAD rather than deaf.
//
// The helper is still running and still holds the shell, so the reconnect
// dials again and takes THE SAME shell back — which is the case Q5 names: the
// host returns, the tab comes back into the shell it was in.
//
// THE FIRST ATTEMPT CANNOT ASK, and that is not a verdict: the link that died
// is still the one the coordinator holds, so the attempt fails on it and the
// pane waits (C16). The attempt after it dials again and finds the shell the
// helper never lost.
func TestADeadLinkIsReachedAgainAndTheSameShellComesBack(t *testing.T) {
	f := newFaultReattachFixture(t)
	before, ok := shellOnHost(t, f.svc, f.binding)
	if !ok {
		t.Fatalf("the fixture's shell %q is not on the host", f.binding)
	}
	spawnedBefore := f.spawned(t)
	f.lose(t)

	// THE HOST REBOOTS BEHIND THE FLOW: it holds nothing for this byte, and
	// answers it with a reset.
	f.proxy.SilenceEstablished()
	f.proxy.Reboot()

	_, took, err := f.reattacher.ReattachPaneShell(context.Background(), f.spec(f.binding), f.route())
	var waiting *transport.PaneShellWait
	if took || !errors.As(err, &waiting) {
		t.Fatalf("a dead link answered took=%t err=%v, want a WAIT the automatic loop retries (C16)", took, err)
	}
	// AND NOTHING WAS SPAWNED while the answer was not yet available.
	if got := f.spawned(t); got != spawnedBefore {
		t.Fatalf("a refused re-attachment spawned %d process(es), want %d", got, spawnedBefore)
	}

	// THE NEXT ATTEMPT DIALS AGAIN, and the helper is still there.
	taken, took, err := f.reattacher.ReattachPaneShell(context.Background(), f.spec(f.binding), f.route())
	if err != nil {
		t.Fatalf("re-attach after the link died: %v", err)
	}
	if !took || taken.Session == nil {
		t.Fatal(`a helper that holds the shell answered "absent" after the link died`)
	}
	if got := string(taken.Session.ID()); got != f.binding {
		t.Fatalf("re-attached %q, want the same shell %q", got, f.binding)
	}
	after, ok := shellOnHost(t, f.svc, f.binding)
	if !ok {
		t.Fatalf("the shell %q left the host's inventory during the re-attachment", f.binding)
	}
	if after.startedAt != before.startedAt || after.pid != before.pid {
		t.Fatalf("the re-attachment answers a different process: before %+v after %+v", before, after)
	}
	if got := f.spawned(t); got != spawnedBefore {
		t.Fatalf("the re-attachment spawned %d process(es), want %d", got, spawnedBefore)
	}
}

// TestAShellTheHelperReallyEndedIsConfirmedAbsence is C7's other half: the
// one answer that justifies another shell.
//
// The helper is asked to end the shell the way its own close-session
// operation does, so the inventory that comes back is a truthful "I do not
// hold that" rather than a fabricated one. The reattacher's answer must be
// that verdict — and it must open nothing itself: the CALLER opens the
// replacement, and the divider is the caller's to draw.
func TestAShellTheHelperReallyEndedIsConfirmedAbsence(t *testing.T) {
	f := newFaultReattachFixture(t)
	spawnedBefore := f.spawned(t)
	heldBefore := len(f.hostShells(t))
	f.lose(t)

	closeHelperSession(t, f.svc, f.pending)

	taken, took, err := f.reattacher.ReattachPaneShell(context.Background(), f.spec(f.binding), f.route())
	if err != nil {
		t.Fatalf("an answering helper's \"I do not hold that\" is an answer, not a failure: %v", err)
	}
	if took {
		t.Fatalf("an inventory that does not hold the session answered taken: %+v", taken.Session)
	}
	if got := f.spawned(t); got != spawnedBefore {
		t.Fatalf("a confirmed absence spawned a shell here: %d, want %d — the CALLER opens the replacement", got, spawnedBefore)
	}
	if got := len(f.hostShells(t)); got > heldBefore {
		t.Fatalf("a confirmed absence grew what the host holds: %d, want at most %d", got, heldBefore)
	}
}
