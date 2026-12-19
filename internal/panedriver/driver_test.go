package panedriver_test

// The mapping a pane's state comes from (design §5.6, nocx-oalo1.5.3).
//
// These tests assert the coordinator's half of the contract: which pane is told
// what when a connection says something, the epoch each observation carries, and
// the two refusals that keep a pane's state from moving backwards.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/waittest"
)

type sent struct {
	mu   sync.Mutex
	list []panedriver.Snapshot
}

func (s *sent) add(snap panedriver.Snapshot) {
	s.mu.Lock()
	s.list = append(s.list, snap)
	s.mu.Unlock()
}

func (s *sent) all() []panedriver.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]panedriver.Snapshot(nil), s.list...)
}

func (s *sent) last() panedriver.Snapshot {
	all := s.all()
	return all[len(all)-1]
}

// apply feeds one observation with the test's helper instance.
func apply(d *panedriver.Driver, ev proto.ConnectionStateEvent) { d.ApplyFrom("", ev) }

func newDriver(t *testing.T) (*panedriver.Driver, *sent) {
	t.Helper()
	out := &sent{}
	_, logger := logtest.New(t)
	d := panedriver.New("instance-1", logger)
	d.SetPublisher(out.add)
	return d, out
}

func connected(seq uint64, shells int) proto.ConnectionStateEvent {
	return proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: seq, State: proto.ConnectionConnected,
		StateMs: 1200, PlainShells: shells,
	}
}

func opening(seq uint64, stage string) proto.ConnectionStateEvent {
	return proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: seq, State: proto.ConnectionOpening,
		Stage: stage, StateMs: 0,
	}
}

// TestABindTellsThePaneTheStateItsConnectionIsAlreadyIn: a second pane on a
// host somebody else is connected to must be told `connected` at once, not at
// the next probe.
func TestABindTellsThePaneTheStateItsConnectionIsAlreadyIn(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 1))
	d.Bind("pane-1", "conn-a")

	snap := out.last()
	if snap.PaneID != "pane-1" || snap.ConnectionID != "conn-a" {
		t.Fatalf("snapshot names %q/%q, want pane-1/conn-a", snap.PaneID, snap.ConnectionID)
	}
	if snap.Transport.State != proto.ConnectionConnected {
		t.Fatalf("state = %q, want connected", snap.Transport.State)
	}
	if !snap.Transport.HasPlainShells || snap.Transport.PlainShells != 1 {
		t.Fatalf("plainShells = %+v, want 1 present", snap.Transport)
	}
	if snap.ConnectionEpoch != 1 {
		t.Fatalf("epoch = %d, want 1", snap.ConnectionEpoch)
	}
	if snap.InstanceID != "instance-1" {
		t.Fatalf("instanceId = %q", snap.InstanceID)
	}
	if snap.Attempt.Shown != "none" || snap.Attempt.Candidate != "none" {
		t.Fatalf("attempt = %+v, want the declared none", snap.Attempt)
	}
	if snap.ObservedAt.IsZero() {
		t.Fatal("observedAt is zero")
	}
}

func TestConnectionIDReadsTheLivePaneBinding(t *testing.T) {
	d, _ := newDriver(t)
	if id, ok := d.ConnectionID("pane"); ok || id != "" {
		t.Fatalf("unbound = %q, %v", id, ok)
	}
	d.Bind("pane", "conn-a")
	if id, ok := d.ConnectionID("pane"); !ok || id != "conn-a" {
		t.Fatalf("bound = %q, %v", id, ok)
	}
	d.Unbind("pane")
	if id, ok := d.ConnectionID("pane"); ok || id != "" {
		t.Fatalf("unbound after close = %q, %v", id, ok)
	}
}

func TestSessionConnectionIDRejectsAnOldShellOnAReboundPane(t *testing.T) {
	d, _ := newDriver(t)
	first := d.Bind("pane", "conn-a")
	d.AdoptSession("pane", "conn-a", "first", "instance-1", first)
	if id, ok := d.SessionConnectionID("pane", "first"); !ok || id != "conn-a" {
		t.Fatalf("adopted shell = %q, %v", id, ok)
	}
	second := d.Bind("pane", "conn-b")
	d.AdoptSession("pane", "conn-b", "second", "instance-1", second)
	if id, ok := d.SessionConnectionID("pane", "first"); ok || id != "" {
		t.Fatalf("old shell reached %q, %v after rebind", id, ok)
	}
	if id, ok := d.SessionConnectionID("pane", "second"); !ok || id != "conn-b" {
		t.Fatalf("replacement shell = %q, %v", id, ok)
	}
}

// TestABindBeforeAnyObservationPublishesTheOpening: the pane is painted before
// any network. The bind IS the start of the open, so `opening/resolve` is what
// the coordinator knows at that moment — and the renderer must not have to
// invent the same stage to keep its first frame honest.
func TestABindBeforeAnyObservationPublishesTheOpening(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")
	if got := len(out.all()); got != 1 {
		t.Fatalf("%d snapshot(s) at bind, want the opening", got)
	}
	snap := out.last()
	if snap.Transport.State != proto.ConnectionOpening || snap.Transport.Stage != "resolve" {
		t.Fatalf("bind published %+v, want opening/resolve", snap.Transport)
	}
	if snap.Transport.StateMs != 0 {
		t.Fatalf("stateMs = %d at the first frame, want 0", snap.Transport.StateMs)
	}
	if snap.SessionID != "" {
		t.Fatalf("sessionId = %q before any shell exists", snap.SessionID)
	}
	if snap.ConnectionEpoch != 1 {
		t.Fatalf("epoch = %d, want 1", snap.ConnectionEpoch)
	}
	apply(d, opening(1, "resolve"))
	if got := len(out.all()); got != 2 {
		t.Fatalf("%d snapshot(s) after the first observation, want 2", got)
	}
}

// TestTheFirstObservationOfAnOpenIsOpeningWithAStage is design §5.5's fact: the
// pane is told about the dial before there is a shell.
func TestTheFirstObservationOfAnOpenIsOpeningWithAStage(t *testing.T) {
	d, out := newDriver(t)
	apply(d, opening(1, "tcp"))
	d.Bind("pane-1", "conn-a")

	snap := out.last()
	if snap.Transport.State != proto.ConnectionOpening {
		t.Fatalf("state = %q, want opening", snap.Transport.State)
	}
	if snap.Transport.Stage != "tcp" {
		t.Fatalf("stage = %q, want tcp", snap.Transport.Stage)
	}
	if snap.SessionID != "" {
		t.Fatalf("sessionId = %q before any shell exists", snap.SessionID)
	}
}

// TestEveryPaneOnAConnectionIsToldAndEachHasItsOwnEpoch is the sharing rule:
// two panes, one connection, two independent observations.
func TestEveryPaneOnAConnectionIsToldAndEachHasItsOwnEpoch(t *testing.T) {
	d, out := newDriver(t)
	apply(d, opening(1, "resolve"))
	d.Bind("pane-1", "conn-a")
	d.Bind("pane-2", "conn-a")
	apply(d, connected(2, 2))

	all := out.all()
	if len(all) != 4 {
		t.Fatalf("%d snapshots, want 4 (2 binds + 2 panes observing one event)", len(all))
	}
	byEpoch := map[string][]uint64{}
	for _, snap := range all {
		byEpoch[snap.PaneID] = append(byEpoch[snap.PaneID], snap.ConnectionEpoch)
	}
	for _, pane := range []string{"pane-1", "pane-2"} {
		epochs := byEpoch[pane]
		if len(epochs) != 2 || epochs[0] != 1 || epochs[1] != 2 {
			t.Fatalf("%s epochs = %v, want 1,2", pane, epochs)
		}
	}
	if last := out.last(); last.Transport.State != proto.ConnectionConnected || last.Transport.PlainShells != 2 {
		t.Fatalf("last = %+v, want connected with 2 plain shells", last.Transport)
	}
}

// TestALateObservationIsRefused: a sequence that is not newer describes an
// older moment, whatever order it arrived in.
func TestALateObservationIsRefused(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")
	apply(d, connected(2, 1))
	before := len(out.all())
	apply(d, opening(1, "tcp"))
	if got := len(out.all()); got != before {
		t.Fatalf("a late observation produced %d snapshot(s)", got-before)
	}
}

// TestAnObservationForAnotherConnectionDoesNotMoveThePane: the pane rides one
// connection, and a fact about another is not about it.
func TestAnObservationForAnotherConnectionDoesNotMoveThePane(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")
	before := len(out.all())
	apply(d, proto.ConnectionStateEvent{
		ConnectionID: "conn-b", Seq: 1, State: proto.ConnectionConnected, PlainShells: 1,
	})
	if got := len(out.all()); got != before {
		t.Fatalf("an observation of another connection produced %d snapshot(s)", got-before)
	}
}

// TestAdoptSessionNamesTheSessionItBecame: the session id exists once, when a
// shell is adopted, and travels on the same notification.
func TestAdoptSessionNamesTheSessionItBecame(t *testing.T) {
	d, out := newDriver(t)
	apply(d, opening(1, "shell"))
	d.Bind("pane-1", "conn-a")
	d.AdoptSession("pane-1", "conn-a", "sess-1", "instance-1", 1)

	last := out.last()
	if last.SessionID != "sess-1" {
		t.Fatalf("sessionId = %q, want sess-1", last.SessionID)
	}
	if last.ConnectionEpoch != 2 {
		t.Fatalf("epoch = %d, want 2: an adoption is an observation", last.ConnectionEpoch)
	}
	if last.Transport.State != proto.ConnectionOpening {
		t.Fatalf("state = %q: adoption is not a state change", last.Transport.State)
	}
}

// TestRebindingClearsThePreviousConnectionsSession is finding 2 of the 5.3
// review: a pane moved to another connection must not publish the old
// connection's shell as if it were the new one's.
func TestRebindingClearsThePreviousConnectionsSession(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 1))
	d.Bind("pane-1", "conn-a")
	d.AdoptSession("pane-1", "conn-a", "sess-a", "instance-1", 1)
	if snap := out.last(); snap.SessionID != "sess-a" {
		t.Fatalf("sessionId = %q, want sess-a", snap.SessionID)
	}

	apply(d, proto.ConnectionStateEvent{ConnectionID: "conn-b", Seq: 1, State: proto.ConnectionConnected, PlainShells: 1})
	d.Bind("pane-1", "conn-b")
	snap := out.last()
	if snap.ConnectionID != "conn-b" {
		t.Fatalf("connection = %q, want conn-b", snap.ConnectionID)
	}
	if snap.SessionID != "" {
		t.Fatalf("the rebind carried the previous connection's session %q", snap.SessionID)
	}
}

// TestADelayedAdoptionFromTheOldConnectionIsRefused is the same defect's second
// half: an adoption that completes after the pane moved on belongs to the
// connection it named, not to the pane it used to be.
func TestADelayedAdoptionFromTheOldConnectionIsRefused(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 1))
	d.Bind("pane-1", "conn-a")
	apply(d, proto.ConnectionStateEvent{ConnectionID: "conn-b", Seq: 1, State: proto.ConnectionConnected, PlainShells: 1})
	d.Bind("pane-1", "conn-b")
	before := len(out.all())

	d.AdoptSession("pane-1", "conn-a", "sess-a", "instance-1", 1)
	if got := len(out.all()); got != before {
		t.Fatalf("a stale adoption published %d snapshot(s)", got-before)
	}
	if snap := out.last(); snap.SessionID != "" {
		t.Fatalf("the stale adoption set sessionId %q", snap.SessionID)
	}

	d.AdoptSession("pane-1", "conn-b", "sess-b", "instance-1", 2)
	if snap := out.last(); snap.SessionID != "sess-b" {
		t.Fatalf("the current connection's adoption set sessionId %q", snap.SessionID)
	}
}

func TestConcurrentHelperInstancesKeepIndependentConnections(t *testing.T) {
	d, out := newDriver(t)
	d.ApplyFrom("old-helper", connected(100, 1))
	if _, err := d.RebindReadopt("old-helper", "restored", "conn-a", "live-shell", 0, true); err != nil {
		t.Fatal(err)
	}
	d.SetHelperAxisInstance("new-helper")
	d.BindFrom("new-helper", "fresh", "conn-a")
	if snap := out.last(); snap.Transport.State != proto.ConnectionOpening {
		t.Fatalf("new pane inherited the old connection: %+v", snap)
	}
	d.ApplyFrom("new-helper", proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: 1, State: proto.ConnectionFailed, Cause: "auth-rejected",
	})
	if snap := out.last(); snap.PaneID != "fresh" || snap.Transport.State != proto.ConnectionFailed {
		t.Fatalf("new helper's failure was not scoped to its pane: %+v", snap)
	}
	d.ApplyFrom("old-helper", connected(101, 1))
	if snap := out.last(); snap.PaneID != "restored" || snap.SessionID != "live-shell" || snap.ConnectionSequence != 101 {
		t.Fatalf("restored pane stopped following its own helper: %+v", snap)
	}
	for _, snap := range out.all() {
		if snap.PaneID == "restored" && snap.Transport.State != proto.ConnectionConnected {
			t.Fatalf("restored pane received another helper's transport: %+v", snap)
		}
	}
}

// TestFailOpeningSettlesOnlyTheProvisionalBinding: the opening the transport
// publishes before the opener is asked anything must not outlive a failed
// open, and a real connection's failure is its own.
func TestFailOpeningSettlesOnlyTheProvisionalBinding(t *testing.T) {
	d, out := newDriver(t)
	generation := d.Bind("pane-1", "pending:pane-1")
	if snap := out.last(); snap.Transport.State != proto.ConnectionOpening {
		t.Fatalf("provisional bind published %+v", snap.Transport)
	}
	d.FailOpening("pane-1", generation, nil)
	snap := out.last()
	if snap.Transport.State != proto.ConnectionEnded || snap.Transport.Cause != "lost-link" {
		t.Fatalf("settle published %+v, want ended/lost-link", snap.Transport)
	}
	if snap.Reconnect == nil || snap.Reconnect.EndsShells != 0 {
		t.Fatalf("ended opening offers %+v, want the shell-less reconnect offer", snap.Reconnect)
	}

	// A real binding is not the provisional one; its failure is the
	// supervisor's to report and this must not overwrite it.
	before := len(out.all())
	d.Bind("pane-1", "conn-a")
	d.FailOpening("pane-1", generation, nil)
	if got := len(out.all()); got != before+1 {
		t.Fatalf("settling a real binding published %d extra notification(s)", got-before-1)
	}
}

// TestAHostThatRefusedEveryChannelSaysSoAndOffersTheOpenAgain — the state
// design §5.2 names `failed(no-channel)`: the far side granted no session
// channel at all, so there is no shell and nothing to claim on the connection;
// the server's refusal is the reason, and the pane's way out is its own open
// run again (nocx-oalo1.8.8).
func TestAHostThatRefusedEveryChannelSaysSoAndOffersTheOpenAgain(t *testing.T) {
	d, out := newDriver(t)
	generation := d.Bind("pane-1", "pending:pane-1")
	refusal := errors.New("open failed: administratively prohibited")
	d.FailOpening("pane-1", generation, &panedriver.NoChannelError{Refusal: refusal})

	snap := out.last()
	if snap.Transport.State != proto.ConnectionFailed || snap.Transport.Cause != panedriver.CauseNoChannel {
		t.Fatalf("settled as %+v, want failed/%s — a bare ended/lost-link is not what a person "+
			"whose host refused every channel is owed", snap.Transport, panedriver.CauseNoChannel)
	}
	if snap.Reconnect == nil {
		t.Fatal("failed(no-channel) offered no Reconnect: the state exists for that one action")
	}
	if !snap.Reconnect.Reopens {
		t.Fatalf("the offer is %+v; pressing it would ask a supervisor for a connection that "+
			"never carried a shell — it has to be the pane's own open again", snap.Reconnect)
	}
	if snap.Attempt.Reason != "" {
		// The order writes the reason on its own attempt frame; the driver does
		// not invent a second sentence for the same fact.
		t.Fatalf("the driver invented an attempt reason %q; the order's frame owns that sentence",
			snap.Attempt.Reason)
	}
}

// TestAFailedOpeningForAnyOtherReasonKeepsItsOwnEnding — the pair above: the
// no-channel state is not a general relabelling of a failed open. A spawn that
// never reached the far side is still ended/lost-link, and its press is not the
// pane's open.
func TestAFailedOpeningForAnyOtherReasonKeepsItsOwnEnding(t *testing.T) {
	d, out := newDriver(t)
	generation := d.Bind("pane-1", "pending:pane-1")
	d.FailOpening("pane-1", generation, errors.New("the helper did not answer"))
	if snap := out.last(); snap.Transport.State != proto.ConnectionEnded || snap.Transport.Cause != "lost-link" {
		t.Fatalf("a helper that never answered settled as %+v, want ended/lost-link", snap.Transport)
	}
}

// TestUnbindStopsThePaneBeingTold is finding 4's other half: with no binding,
// an observation of a shared connection has nobody to be about.
func TestUnbindStopsThePaneBeingTold(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 1))
	d.Bind("pane-1", "conn-a")
	before := len(out.all())
	d.Unbind("pane-1")
	apply(d, opening(2, "tcp"))
	if got := len(out.all()); got != before {
		t.Fatalf("an unbound pane received %d snapshot(s)", got-before)
	}
	// A rebind gets the cached state, which is the same observation a fresh
	// pane on a live connection is owed.
	d.Bind("pane-1", "conn-a")
	if snap := out.last(); snap.Transport.State != proto.ConnectionOpening {
		t.Fatalf("state = %q, want opening", snap.Transport.State)
	}
}

// TestTheStateCarriesTheMeasurements: the stall's look answer and the round
// trip's grade reach the pane with their own presence rules.
func TestTheStateCarriesTheMeasurements(t *testing.T) {
	d, out := newDriver(t)
	at := time.Now().Add(-20 * time.Second).UTC().Truncate(time.Second)
	apply(d, proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: 1, State: proto.ConnectionStalled,
		StateMs: 45000, PlainShells: 1,
		LookAnsweredAt: at.Format(time.RFC3339),
		RoundTripMs:    600, Slow: true,
	})
	d.Bind("pane-1", "conn-a")

	snap := out.last()
	if snap.Transport.StateMs != 45000 {
		t.Fatalf("stateMs = %d, want 45000", snap.Transport.StateMs)
	}
	if !snap.Transport.HasLook || !snap.Transport.LookAnsweredAt.Equal(at) {
		t.Fatalf("lookAnsweredAt = %v (present %v), want %v", snap.Transport.LookAnsweredAt, snap.Transport.HasLook, at)
	}
	if snap.Quality == nil || snap.Quality.RoundTripMs != 600 || !snap.Quality.Slow {
		t.Fatalf("quality = %+v, want 600ms slow", snap.Quality)
	}
}

// TestAnUnusableKnownHostsStoreIsDrawnAsAFailure: the cause a person must see
// is the one this side of the connection owns, and a driver that refused it
// would drop every frame and leave the head claiming it was still opening.
func TestAnUnusableKnownHostsStoreIsDrawnAsAFailure(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")
	apply(d, proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: 1, State: proto.ConnectionFailed,
		Cause: "known-hosts-invalid", StateMs: 5,
	})
	waittest.WaitFor(t, "the failure observation", func() bool {
		return out.last().Transport.State == proto.ConnectionFailed
	})
	if got := out.last().Transport.Cause; got != "known-hosts-invalid" {
		t.Fatalf("cause = %q, want known-hosts-invalid", got)
	}
}

// TestAStateWithoutItsCompanionIsRefused: the helper's event is fenced on what
// a state makes true, and a malformed one is dropped rather than drawn.
func TestAStateWithoutItsCompanionIsRefused(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")
	before := len(out.all())
	for _, ev := range []proto.ConnectionStateEvent{
		{ConnectionID: "conn-a", Seq: 5, State: proto.ConnectionOpening},
		{ConnectionID: "conn-a", Seq: 6, State: proto.ConnectionFailed},
		{ConnectionID: "conn-a", Seq: 7, State: "plain"},
		// Finding 6: a field the state does not own is refused, not copied.
		{ConnectionID: "conn-a", Seq: 8, State: proto.ConnectionConnected, Stage: "tcp"},
		{ConnectionID: "conn-a", Seq: 9, State: proto.ConnectionConnected, Cause: "released"},
		{ConnectionID: "conn-a", Seq: 10, State: proto.ConnectionWaitingPerson, Cause: "auth-rejected"},
		{ConnectionID: "conn-a", Seq: 11, State: proto.ConnectionReconnecting, Attempt: 1},
		{ConnectionID: "conn-a", Seq: 12, State: proto.ConnectionReconnecting, Attempt: 1, Cause: "auth-rejected"},
		{ConnectionID: "conn-a", Seq: 13, State: proto.ConnectionFailed, Cause: "lost-link"},
		{ConnectionID: "conn-a", Seq: 14, State: proto.ConnectionEnded, Cause: "host-key-changed"},
	} {
		apply(d, ev)
	}
	if got := len(out.all()); got != before {
		t.Fatalf("malformed events produced %d snapshot(s)", got-before)
	}
	// And a valid observation after the refusals still lands, so a bad frame
	// does not wedge the connection.
	apply(d, connected(8, 0))
	waittest.WaitFor(t, "the later observation", func() bool {
		return out.last().Transport.State == proto.ConnectionConnected
	})
}

// ── the reconnect offer and the policy (nocx-oalo1.5.4) ──────────────────

func stalled(seq uint64, shells int) proto.ConnectionStateEvent {
	at := time.Now().Add(-45 * time.Second).UTC().Format(time.RFC3339)
	return proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: seq, State: proto.ConnectionStalled,
		StateMs: 45000, PlainShells: shells, LookAnsweredAt: at,
	}
}

func reconnecting(seq uint64, attempt int, cause string) proto.ConnectionStateEvent {
	return proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: seq, State: proto.ConnectionReconnecting,
		Attempt: attempt, Cause: cause, StateMs: 100,
	}
}

// TestAHealthyPaneIsOfferedNothing is the ordinary case: a connected pane has
// no button, because there is nothing to reconnect.
func TestAHealthyPaneIsOfferedNothing(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 1))
	d.Bind("pane-1", "conn-a")
	if snap := out.last(); snap.Reconnect != nil {
		t.Fatalf("a connected pane offers %+v", snap.Reconnect)
	}
}

// TestAStalledPlainShellOffersAReconnectNamingItsShells is Q3's other half and
// design 5.4: the flow stopped answering, closing it would end the person's
// work, so the person decides — and is told how many shells that is.
func TestAStalledPlainShellOffersAReconnectNamingItsShells(t *testing.T) {
	d, out := newDriver(t)
	apply(d, stalled(1, 1))
	d.Bind("pane-1", "conn-a")
	snap := out.last()
	if snap.Reconnect == nil {
		t.Fatal("a stalled plain-shell connection offers no reconnect")
	}
	if snap.Reconnect.EndsShells != 1 {
		t.Fatalf("endsShells = %d, want 1", snap.Reconnect.EndsShells)
	}
}

// TestStalledWithNoPlainShellOffersNothing: a helper-owned connection is the
// supervisor's to put back; there is no work of the person's to end.
func TestStalledWithNoPlainShellOffersNothing(t *testing.T) {
	d, out := newDriver(t)
	apply(d, stalled(1, 0))
	d.Bind("pane-1", "conn-a")
	if snap := out.last(); snap.Reconnect != nil {
		t.Fatalf("a stalled connection with no shell offers %+v", snap.Reconnect)
	}
}

func TestADroppedPaneOffersTheButton(t *testing.T) {
	d, out := newDriver(t)
	apply(d, reconnecting(1, 1, "lost-link"))
	d.Bind("pane-1", "conn-a")
	if snap := out.last(); snap.Reconnect == nil {
		t.Fatal("a dropped pane has no reconnect offer")
	}
}

func TestOlderOpeningFailureCannotSettleNewerOpening(t *testing.T) {
	d, out := newDriver(t)
	older := d.Bind("pane-1", "pending:pane-1")
	newer := d.Bind("pane-1", "pending:pane-1")
	before := len(out.all())
	d.FailOpening("pane-1", older, nil)
	if len(out.all()) != before {
		t.Fatal("stale failure settled newer opening")
	}
	d.FailOpening("pane-1", newer, nil)
	if out.last().Transport.State != proto.ConnectionEnded {
		t.Fatal("current failure did not settle opening")
	}
}

// ── the far helper's axis on the connection ────────────────────────────────

// helperAxisAhead is what a source answers before anything has been decided.
func helperAxisAhead(connectionID string) panedriver.Helper {
	return panedriver.Helper{State: panedriver.HelperStarting, Action: panedriver.HelperActionNone}
}

// fakeHelper is the axis source a test drives: it holds one status per
// connection and reports every later write to its watchers, which is exactly
// the contract internal/farhelper.Registry offers.
type fakeHelper struct {
	mu       sync.Mutex
	axes     map[string]panedriver.Helper
	watchers map[uint64]func(string, panedriver.Helper)
	next     uint64
	asks     []string
	refresh  error
}

func newFakeHelper() *fakeHelper {
	return &fakeHelper{
		axes:     make(map[string]panedriver.Helper),
		watchers: make(map[uint64]func(string, panedriver.Helper)),
	}
}

func (f *fakeHelper) Axis(connectionID string) (panedriver.Helper, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	helper, ok := f.axes[connectionID]
	return helper, ok
}

func (f *fakeHelper) Watch(fn func(string, panedriver.Helper)) func() {
	f.mu.Lock()
	f.next++
	id := f.next
	f.watchers[id] = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.watchers, id)
		f.mu.Unlock()
	}
}

func (f *fakeHelper) Refresh(_ context.Context, connectionID string) error {
	f.mu.Lock()
	f.asks = append(f.asks, connectionID)
	err := f.refresh
	f.mu.Unlock()
	return err
}

// put stores a status and reports it, exactly as a registry publish does.
func (f *fakeHelper) put(connectionID string, helper panedriver.Helper) {
	f.mu.Lock()
	f.axes[connectionID] = helper
	watchers := make([]func(string, panedriver.Helper), 0, len(f.watchers))
	for _, watcher := range f.watchers {
		watchers = append(watchers, watcher)
	}
	f.mu.Unlock()
	for _, watcher := range watchers {
		watcher(connectionID, helper)
	}
}

func (f *fakeHelper) refreshAsks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asks...)
}

// TestAPaneIsToldTheHelperAxisTheConnectionHas: the helper member is required on
// every pane.connection, so a pane bound before anybody decided must carry the
// axis's own starting state rather than an absent object.
func TestAPaneIsToldTheHelperAxisTheConnectionHas(t *testing.T) {
	d, out := newDriver(t)
	source := newFakeHelper()
	source.put("conn-a", panedriver.Helper{
		State: panedriver.HelperUnavailable, Reason: "mode-raw", Action: panedriver.HelperActionHostSettings,
	})
	d.SetHelperSource(source)
	d.Bind("pane-1", "conn-a")

	snap := out.last()
	if snap.Helper.State != panedriver.HelperUnavailable ||
		snap.Helper.Reason != "mode-raw" ||
		snap.Helper.Action != panedriver.HelperActionHostSettings {
		t.Fatalf("helper = %+v, want unavailable(mode-raw, host-settings)", snap.Helper)
	}
}

func TestAPaneWithNoHelperSourceStillCarriesAStartingAxis(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")
	snap := out.last()
	if snap.Helper != helperAxisAhead("conn-a") {
		t.Fatalf("helper = %+v, want starting/none", snap.Helper)
	}
}

// TestAnAxisChangeReachesEveryPaneOnTheConnection: the axis is the
// connection's, so one helper-lost is one observation per pane riding it and
// none for a pane on another connection. Every one of them gets its own epoch.
func TestAnAxisChangeReachesEveryPaneOnTheConnection(t *testing.T) {
	d, out := newDriver(t)
	source := newFakeHelper()
	d.SetHelperSource(source)
	d.Bind("pane-1", "conn-a")
	d.Bind("pane-2", "conn-a")
	d.Bind("pane-3", "conn-b")
	first := map[string]uint64{}
	for _, snap := range out.all() {
		first[snap.PaneID] = snap.ConnectionEpoch
	}
	before := len(out.all())

	lost := panedriver.Helper{
		State: panedriver.HelperUnavailable, Reason: "helper-lost", Action: panedriver.HelperActionRefresh,
	}
	source.put("conn-a", lost)

	fresh := out.all()[before:]
	if len(fresh) != 2 {
		t.Fatalf("%d snapshot(s) after one axis change, want two panes", len(fresh))
	}
	seen := map[string]bool{}
	for _, snap := range fresh {
		seen[snap.PaneID] = true
		if snap.Helper != lost {
			t.Fatalf("pane %s helper = %+v, want %+v", snap.PaneID, snap.Helper, lost)
		}
		if snap.ConnectionEpoch <= first[snap.PaneID] {
			t.Fatalf("pane %s epoch = %d, want newer than %d", snap.PaneID, snap.ConnectionEpoch, first[snap.PaneID])
		}
	}
	if !seen["pane-1"] || !seen["pane-2"] || seen["pane-3"] {
		t.Fatalf("axis change reached %v, want pane-1 and pane-2 only", seen)
	}
}

// TestAPaneBoundBeforeTheSourceIsToldOnceItArrives: the source is installed
// after a pane can already exist — in the composition root it is not, but the
// interface does not require the order, and a pane left at `starting` for ever
// would be a fact nobody published.
func TestAPaneBoundBeforeTheSourceIsToldOnceItArrives(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")
	if out.last().Helper.State != panedriver.HelperStarting {
		t.Fatalf("bind without a source = %+v, want starting", out.last().Helper)
	}
	source := newFakeHelper()
	serving := panedriver.Helper{State: panedriver.HelperServing, Action: panedriver.HelperActionNone}
	source.axes["conn-a"] = serving
	d.SetHelperSource(source)
	if got := out.last().Helper; got != serving {
		t.Fatalf("after the source arrived = %+v, want %+v", got, serving)
	}
}

// TestAnUnchangedAxisCostsNoFrame: a status that is already what the pane was
// told is not an observation.
func TestAnUnchangedAxisCostsNoFrame(t *testing.T) {
	d, out := newDriver(t)
	source := newFakeHelper()
	serving := panedriver.Helper{State: panedriver.HelperServing, Action: panedriver.HelperActionNone}
	source.put("conn-a", serving)
	d.SetHelperSource(source)
	d.Bind("pane-1", "conn-a")
	before := len(out.all())

	source.put("conn-a", serving)
	if got := len(out.all()); got != before {
		t.Fatalf("%d snapshot(s) for an unchanged axis, want %d", got, before)
	}
}

// TestRefreshIsOfferedOnlyForHelperLost is the action's own rule
// (ADR-727g63tr decision 2): refresh redials a helper that was serving and is
// gone, and it is never offered for an absent decision.
func TestRefreshIsOfferedOnlyForHelperLost(t *testing.T) {
	d, out := newDriver(t)
	source := newFakeHelper()
	d.SetHelperSource(source)
	d.Bind("pane-1", "conn-a")

	for _, helper := range []panedriver.Helper{
		{State: panedriver.HelperServing, Action: panedriver.HelperActionNone},
		{State: panedriver.HelperUnavailable, Reason: "install-failed", Action: panedriver.HelperActionNone},
		{State: panedriver.HelperUnavailable, Reason: "mode-raw", Action: panedriver.HelperActionHostSettings},
		{State: panedriver.HelperPaused, Reason: "connection", Action: panedriver.HelperActionNone},
	} {
		source.put("conn-a", helper)
		err := d.RefreshHelper(context.Background(), "pane-1", out.last().ConnectionEpoch)
		if !errors.Is(err, panedriver.ErrNoHelperRefresh) {
			t.Fatalf("refresh on %+v = %v, want ErrNoHelperRefresh", helper, err)
		}
	}
	if got := source.refreshAsks(); len(got) != 0 {
		t.Fatalf("refusals asked the source to refresh %v", got)
	}
}

func TestRefreshRedialsTheConnectionsHelper(t *testing.T) {
	d, out := newDriver(t)
	source := newFakeHelper()
	d.SetHelperSource(source)
	d.Bind("pane-1", "conn-a")
	lost := panedriver.Helper{
		State: panedriver.HelperUnavailable, Reason: "helper-lost", Action: panedriver.HelperActionRefresh,
	}
	source.put("conn-a", lost)

	err := d.RefreshHelper(context.Background(), "pane-1", out.last().ConnectionEpoch)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := source.refreshAsks(); len(got) != 1 || got[0] != "conn-a" {
		t.Fatalf("refreshes = %v, want one for conn-a", got)
	}
}

func TestRefreshRefusesAStaleEpoch(t *testing.T) {
	d, out := newDriver(t)
	source := newFakeHelper()
	d.SetHelperSource(source)
	d.Bind("pane-1", "conn-a")
	source.put("conn-a", panedriver.Helper{
		State: panedriver.HelperUnavailable, Reason: "helper-lost", Action: panedriver.HelperActionRefresh,
	})
	stale := out.last().ConnectionEpoch
	// A second observation of the same connection moves the pane's epoch, so
	// the press names a frame the person is no longer looking at.
	source.put("conn-a", panedriver.Helper{
		State: panedriver.HelperServing, Action: panedriver.HelperActionNone,
	})
	if out.last().ConnectionEpoch == stale {
		t.Fatal("the second observation did not move the epoch")
	}
	err := d.RefreshHelper(context.Background(), "pane-1", stale)
	if !errors.Is(err, panedriver.ErrStaleEpoch) {
		t.Fatalf("stale refresh = %v, want ErrStaleEpoch", err)
	}
	if got := source.refreshAsks(); len(got) != 0 {
		t.Fatalf("a stale press asked the source to refresh %v", got)
	}
}

func endedReleased(seq uint64) proto.ConnectionStateEvent {
	return proto.ConnectionStateEvent{
		ConnectionID: "conn-a", Seq: seq, State: proto.ConnectionEnded,
		Cause: "released", StateMs: 40,
	}
}

// TestAReleasedConnectionOffersThePanesOwnOpenAgain is the first SSH
// connection a person makes to a host whose helper use is undecided
// (nocx-oalo1.25).
//
// The open refuses to answer the helper question itself, releases its
// probe-only connection and asks the person. The pane is bound to that
// connection, so the last holder letting go is a state it draws — and only a
// press on it can finish the job. A press that CLAIMED the connection could
// never work: nothing holds it, so the supervisor refuses every claim. So the
// offer says what it does (Reopens), and the press runs the pane's own open run
// again — the one an answered question takes.
func TestAReleasedConnectionOffersThePanesOwnOpenAgain(t *testing.T) {
	d, out := newDriver(t)
	actions := make(chan string, 4)
	d.SetAction(func(_ context.Context, pane string, _ uint64) error {
		actions <- pane
		return nil
	})
	apply(d, endedReleased(1))
	generation := d.Bind("pane-1", "conn-a")

	snap := out.last()
	if snap.Reconnect == nil {
		t.Fatal("the pane is offered nothing after its connection was released")
	}
	if !snap.Reconnect.Reopens {
		t.Fatalf("the offer claims a connection nobody holds: %+v", snap.Reconnect)
	}
	if err := d.RequestReopen(context.Background(), "pane-1", snap.ConnectionEpoch); err != nil {
		t.Fatalf("pressing the offer: %v", err)
	}
	waittest.WaitFor(t, "the pane's open run", func() bool { return len(actions) == 1 })
	if got := <-actions; got != "pane-1" {
		t.Fatalf("reopened pane %q", got)
	}
	if generation == 0 {
		t.Fatal("the binding has no generation")
	}
}

// TestAReleasedConnectionIsNotReopenedWithAnOlderEpoch is the refusal that
// keeps a press from acting on a state the person is no longer looking at.
func TestAReleasedConnectionIsNotReopenedWithAnOlderEpoch(t *testing.T) {
	d, out := newDriver(t)
	apply(d, endedReleased(1))
	d.Bind("pane-1", "conn-a")
	epoch := out.last().ConnectionEpoch
	apply(d, endedReleased(2))
	if err := d.RequestReopen(context.Background(), "pane-1", epoch); !errors.Is(err, panedriver.ErrStaleEpoch) {
		t.Fatalf("press with a superseded epoch = %v, want ErrStaleEpoch", err)
	}
}

// TestAWorkingConnectionThatEndedIsNotReopened is the other end: only an ended
// connection with nobody left to claim it reopens the pane. A connected one has
// a transport of its own, and its press is a claim the supervisor answers.
func TestAWorkingConnectionThatEndedIsNotReopened(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 0))
	d.Bind("pane-1", "conn-a")
	if err := d.RequestReopen(context.Background(), "pane-1", out.last().ConnectionEpoch); !errors.Is(err, panedriver.ErrNoOffer) {
		t.Fatalf("press on a connected pane = %v, want ErrNoOffer", err)
	}
}

func TestSwitchToBlocksPromotesTheReadyCandidate(t *testing.T) {
	d, out := newDriver(t)
	actions := make(chan string, 4)
	d.SetAction(func(_ context.Context, pane string, _ uint64) error {
		actions <- pane
		return nil
	})
	apply(d, connected(1, 1))
	d.Bind("pane-1", "conn-a")

	clock := hostconntest.New()
	carrier := newCarrier()
	integrated := newShell("integrated")
	plain := readyShell("plain")
	carrier.integrated = func(context.Context) (panedriver.Candidate, error) { return integrated, nil }
	carrier.plain = func(context.Context) (panedriver.Candidate, error) { return plain, nil }
	run := make(chan error, 1)
	go func() {
		_, err := d.StartOrder(context.Background(), "pane-1", carrier, clock, panedriver.DefaultOpenPause)
		run <- err
	}()
	waitOpened(t, carrier, "integrated")
	clock.Advance(panedriver.DefaultOpenPause)
	if err := <-run; err != nil {
		t.Fatalf("the order failed: %v", err)
	}

	trying := out.last()
	if trying.Attempt.Shown != panedriver.ShownPlain || trying.Attempt.Candidate != panedriver.CandidateTrying {
		t.Fatalf("attempt = %+v, want plain with the candidate still tried", trying.Attempt)
	}
	if trying.Reconnect != nil {
		t.Fatalf("a candidate still being tried already offers a press: %+v", trying.Reconnect)
	}
	if err := d.RequestReopen(context.Background(), "pane-1", trying.ConnectionEpoch); !errors.Is(err, panedriver.ErrNoOffer) {
		t.Fatalf("press while the candidate is still tried = %v, want ErrNoOffer", err)
	}

	// The person typed before channel 1 proved itself: the plain shell stays.
	plain.typeByte()
	integrated.prove()
	waittest.WaitFor(t, "the ready candidate", func() bool {
		return out.last().Attempt.Candidate == panedriver.CandidateReady
	})
	ready := out.last()
	if ready.Reconnect == nil {
		t.Fatal("a proved shell behind the plain one offers no way to take it")
	}
	if !ready.Reconnect.Reopens || ready.Reconnect.EndsShells != 1 {
		t.Fatalf("offer = %+v, want a reopen ending this pane's own shell", ready.Reconnect)
	}
	if err := d.RequestReopen(context.Background(), "pane-1", ready.ConnectionEpoch); err != nil {
		t.Fatalf("pressing the offer: %v", err)
	}
	waitClosed(t, carrier, plain)
	waittest.WaitFor(t, "the pane shows blocks", func() bool {
		return out.last().Attempt == (panedriver.Attempt{Shown: panedriver.ShownIntegrated, Candidate: panedriver.CandidateNone})
	})
	if got := carrier.actionsSeen(); !slices.Equal(got, []string{"integrated", "plain", "show:integrated", "close:plain"}) {
		t.Fatalf("shell actions = %v", got)
	}
	select {
	case pane := <-actions:
		t.Fatalf("switch redialed pane %q", pane)
	default:
	}
}

// TestANoChannelRefusalOnTheRealBindingIsSettledAndPressable is review item 6 of
// PR #900: a host that refused BOTH session channels answers after the opener
// has already bound the real connection, so the settlement has to accept that
// binding and not only the provisional `pending:<pane>` one. And once it is
// published as failed(no-channel), the offer's press must be accepted — the
// state exists for that one action.
func TestANoChannelRefusalOnTheRealBindingIsSettledAndPressable(t *testing.T) {
	d, out := newDriver(t)
	actions := make(chan string, 4)
	d.SetAction(func(_ context.Context, pane string, _ uint64) error {
		actions <- pane
		return nil
	})
	apply(d, connected(1, 0))
	generation := d.Bind("pane-1", "conn-a") // the real binding the SSH opener made
	refusal := &panedriver.NoChannelError{Refusal: errors.New("open failed: administratively prohibited")}
	d.FailOpening("pane-1", generation, refusal)

	snap := out.last()
	if snap.Transport.State != proto.ConnectionFailed || snap.Transport.Cause != panedriver.CauseNoChannel {
		t.Fatalf("settled as %+v, want failed/%s — the refusal arrived after the real bind", snap.Transport, panedriver.CauseNoChannel)
	}
	if snap.Reconnect == nil || !snap.Reconnect.Reopens {
		t.Fatalf("failed(no-channel) offered %+v, want the pane's own open again", snap.Reconnect)
	}
	if err := d.RequestReopen(context.Background(), "pane-1", snap.ConnectionEpoch); err != nil {
		t.Fatalf("pressing the no-channel offer: %v", err)
	}
	waittest.WaitFor(t, "the pane's own open run", func() bool { return len(actions) == 1 })
	if got := <-actions; got != "pane-1" {
		t.Fatalf("reopened pane %q", got)
	}
}

func TestFailOpeningAllowsAnotherReopenAfterNoChannel(t *testing.T) {
	d, out := newDriver(t)
	const pane = "pane-1"
	actions := make(chan uint64, 2)
	d.SetAction(func(_ context.Context, _ string, generation uint64) error {
		actions <- generation
		return nil
	})
	refusal := &panedriver.NoChannelError{Refusal: errors.New("channel refused")}

	for range 2 {
		generation := d.Bind(pane, "conn-a")
		d.FailOpening(pane, generation, refusal)
		failed := out.last()
		if failed.Transport.State != proto.ConnectionFailed || failed.Transport.Cause != panedriver.CauseNoChannel ||
			failed.Reconnect == nil || !failed.Reconnect.Reopens {
			t.Fatalf("generation %d did not offer a reopen after channel refusal: %+v", generation, failed)
		}
		if err := d.RequestReopen(t.Context(), pane, failed.ConnectionEpoch); err != nil {
			t.Fatalf("reopen after channel refusal in generation %d: %v", generation, err)
		}
		waittest.WaitFor(t, "reopen action to start", func() bool { return len(actions) > 0 })
		if got := <-actions; got != generation {
			t.Fatalf("reopen targeted generation %d, want %d", got, generation)
		}
	}
}

func TestNoChannelRefusalIsLocalToThePaneAndSurvivesConnectionEvents(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 1))
	d.Bind("holder", "conn-a")
	d.AdoptSession("holder", "conn-a", "holder-session", "instance-1", 1)
	generation := d.Bind("refused", "conn-a")
	d.FailOpening("refused", generation, &panedriver.NoChannelError{Refusal: errors.New("channel refused")})
	apply(d, connected(2, 1))
	latest := map[string]panedriver.Snapshot{}
	for _, snap := range out.all() {
		latest[snap.PaneID] = snap
	}
	if s := latest["holder"]; s.Transport.State != proto.ConnectionConnected || s.SessionID != "holder-session" {
		t.Fatalf("holder affected by another pane's refusal: %+v", s)
	}
	if s := latest["refused"]; s.Transport.State != proto.ConnectionFailed || s.Transport.Cause != panedriver.CauseNoChannel {
		t.Fatalf("refusal lost after connection observation: %+v", s)
	}
}

// TestAFailedRealBindingKeepsItsOwnEnding is the pair above: a real connection
// already owns every failure that is not the no-channel verdict, so the
// settlement must not relabel a spawn failure as ended/lost-link under it.
func TestAFailedRealBindingKeepsItsOwnEnding(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 0))
	generation := d.Bind("pane-1", "conn-a")
	before := len(out.all())

	d.FailOpening("pane-1", generation, errors.New("the helper did not answer"))

	if got := len(out.all()); got != before {
		t.Fatalf("a real binding was settled by a failure it does not own: %d snapshot(s)", got-before)
	}
	if snap := out.last(); snap.Transport.State != proto.ConnectionConnected {
		t.Fatalf("state = %+v, want the connection's own connected", snap.Transport)
	}
}

// TestARefusedShellKeepsItsIdentityAcrossRebindsAndMovesForANewOne
// (nocx-oalo1.25, ALX-2085 findings 1 and 2).
//
// A pane keeps its last refusal on every observation until a replacement shell
// is adopted, which is deliberate: the way out must stay on screen while the
// retry is in flight. So a rebind republishes the SAME refusal under a new
// epoch, and a surface that asked the person a question about it must be able
// to see that this is the same question. The sequence is that answer: it does
// not move for a republication, and it moves for a refusal the driver was told
// about after the first one.
func TestARefusedShellKeepsItsIdentityAcrossRebindsAndMovesForANewOne(t *testing.T) {
	d, out := newDriver(t)
	apply(d, connected(1, 0))
	first := d.Bind("pane-1", "conn-a")
	d.ShellFailed(context.Background(), "pane-1", first, -32001, "the method is not decided", map[string]any{"helperAsk": true}, false, "")
	refused := out.last()
	if refused.ShellFailure == nil || refused.ShellFailure.Sequence != 1 {
		t.Fatalf("first refusal = %+v, want sequence 1", refused.ShellFailure)
	}

	// The press binds the pane again: same refusal, new epoch — the frame the
	// renderer met as a second question.
	second := d.Bind("pane-1", "conn-a")
	again := out.last()
	if again.ShellFailure == nil || again.ShellFailure.Sequence != 1 {
		t.Fatalf("a rebind reported %+v, want the same refusal (sequence 1)", again.ShellFailure)
	}
	if again.ConnectionEpoch == refused.ConnectionEpoch {
		t.Fatalf("the epoch did not move (%d), so this test would not prove anything about it", again.ConnectionEpoch)
	}

	// The retried open fails with the same words. That is a NEW refusal: the
	// person must be asked again, and only an identity that counts can say so.
	d.ShellFailed(context.Background(), "pane-1", second, -32001, "the method is not decided", map[string]any{"helperAsk": true}, false, "")
	if got := out.last().ShellFailure; got == nil || got.Sequence != 2 {
		t.Fatalf("second refusal = %+v, want sequence 2", got)
	}
}

func TestKnownHostsFailureDetailsFlowThroughDriverAndRejectInvalidShapes(t *testing.T) {
	d, out := newDriver(t)
	d.Bind("pane-1", "conn-a")

	d.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: "conn-a",
		Seq:          1,
		Generation:   1,
		State:        proto.ConnectionFailed,
		Cause:        "known-hosts-invalid",
		KnownHosts:   &proto.KnownHostsFailure{Path: "/home/dev/.ssh/known_hosts", Line: 7},
		StateMs:      10,
	})
	snap := out.last()
	if snap.Transport.State != proto.ConnectionFailed || snap.Transport.Cause != "known-hosts-invalid" {
		t.Fatalf("transport = %+v, want failed(known-hosts-invalid)", snap.Transport)
	}
	if snap.Transport.KnownHostsPath != "/home/dev/.ssh/known_hosts" || snap.Transport.KnownHostsLine != 7 {
		t.Fatalf("knownHosts = %q:%d, want /home/dev/.ssh/known_hosts:7", snap.Transport.KnownHostsPath, snap.Transport.KnownHostsLine)
	}

	// Unreadable file (line 0) also passes through with path and zero line.
	d.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: "conn-a",
		Seq:          2,
		Generation:   1,
		State:        proto.ConnectionFailed,
		Cause:        "known-hosts-invalid",
		KnownHosts:   &proto.KnownHostsFailure{Path: "/home/dev/.ssh/known_hosts"},
		StateMs:      12,
	})
	snap = out.last()
	if snap.Transport.KnownHostsPath != "/home/dev/.ssh/known_hosts" || snap.Transport.KnownHostsLine != 0 {
		t.Fatalf("unreadable knownHosts = %q:%d, want /home/dev/.ssh/known_hosts:0", snap.Transport.KnownHostsPath, snap.Transport.KnownHostsLine)
	}

	// Impossible shapes (knownHosts on another cause, or empty path) must be refused.
	before := len(out.all())
	d.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: "conn-a",
		Seq:          3,
		Generation:   1,
		State:        proto.ConnectionFailed,
		Cause:        "auth-rejected",
		KnownHosts:   &proto.KnownHostsFailure{Path: "/home/dev/.ssh/known_hosts", Line: 2},
		StateMs:      15,
	})
	d.ApplyFrom("", proto.ConnectionStateEvent{
		ConnectionID: "conn-a",
		Seq:          4,
		Generation:   1,
		State:        proto.ConnectionFailed,
		Cause:        "known-hosts-invalid",
		KnownHosts:   &proto.KnownHostsFailure{Path: "", Line: 2},
		StateMs:      16,
	})
	if len(out.all()) != before {
		t.Fatalf("refused malformed knownHosts events still emitted snapshots: before=%d after=%d", before, len(out.all()))
	}
}

func TestSelectPlainPublishesBeforeAndAfterAdoptionAndFencesTheOldBinding(t *testing.T) {
	d, out := newDriver(t)
	before := d.Bind("pane-1", "conn-a")
	if !d.SelectPlain("pane-1", before, hostconn.PlainReasonIdentityAgent) {
		t.Fatal("current binding refused system SSH")
	}
	first := out.last()
	if first.Transport.State != "plain" || first.Transport.Reason != hostconn.PlainReasonIdentityAgent ||
		first.SessionID != "" || first.Quality != nil || first.Reconnect != nil ||
		first.Helper.State != panedriver.HelperUnavailable || first.Helper.Reason != "plain-ssh" ||
		first.Attempt.Shown != panedriver.ShownNone {
		t.Fatalf("before spawn: %+v", first)
	}
	id, gen, ok := d.PlainBinding("pane-1", before)
	if !ok || gen == before {
		t.Fatalf("process binding: %q/%d, %v", id, gen, ok)
	}
	d.ShellFailed(t.Context(), "pane-1", before, -1, "late refusal", nil, false, "")
	apply(d, opening(19, "tcp"))
	if got := out.last(); got.ConnectionEpoch != first.ConnectionEpoch {
		t.Fatalf("old binding changed the process state: %+v", got)
	}
	d.AdoptSession("pane-1", id, "process-session", "instance-1", gen)
	if got := out.last(); got.SessionID != "process-session" || got.Transport.State != "plain" {
		t.Fatalf("adopted process: %+v", got)
	}
}

// TestAdoptPlainSessionNamesTheProcessAndKeepsItsIdentity is the restart half of
// SelectPlain (nocx-btsii).
//
// TWO RESTORED PLAIN TABS ARE TWO PROCESSES, and each one's connection is its
// own daemon session. A generation-based id handed both of them the same
// `plain:0`, so the second overwrote the first's reason and pane list and a
// later bind of the second deleted a connection the first still rode. And a
// recovery that runs again must not renumber the pane's process out from under
// the panels and the renderer that already know the id.
//
// THE REASON IS OPTIONAL and never invented: a row written before the cause was
// recorded answers empty, and then the fact says `Plain SSH` with no cause
// because the daemon's launch record proves the process, not the why.
func TestAdoptPlainSessionNamesTheProcessAndKeepsItsIdentity(t *testing.T) {
	d, out := newDriver(t)
	if !d.AdoptPlainSession("pane-1", "session-a", "instance-1", hostconn.PlainReasonIdentityAgent, 0) {
		t.Fatal("the re-adopted system SSH process was refused")
	}
	a := out.last()
	if a.ConnectionID != "plain:session-a" || a.SessionID != "session-a" || a.PaneID != "pane-1" {
		t.Fatalf("re-adopted process named %+v", a)
	}
	if a.Transport.State != "plain" || a.Transport.Reason != hostconn.PlainReasonIdentityAgent ||
		a.Quality != nil || a.Reconnect != nil || a.ShellFailure != nil ||
		a.Helper.State != panedriver.HelperUnavailable || a.Helper.Reason != "plain-ssh" ||
		a.Attempt.Shown != panedriver.ShownNone {
		t.Fatalf("re-adopted process claimed more than the process: %+v", a)
	}

	// THE SAME FACT TWICE IS ONE OBSERVATION WITH A NEWER EPOCH, never a second
	// connection under a new name.
	captured := d.PaneLifetime("pane-1")
	if !d.AdoptPlainSession("pane-1", "session-a", "instance-1", hostconn.PlainReasonIdentityAgent, captured) {
		t.Fatal("the second adoption was refused")
	}
	again := out.last()
	if again.ConnectionID != "plain:session-a" || again.ConnectionEpoch <= a.ConnectionEpoch {
		t.Fatalf("second adoption = %+v, want a newer epoch of the same plain connection", again)
	}

	// A SECOND PANE'S PROCESS IS ANOTHER CONNECTION, and neither disturbs the
	// other.
	if !d.AdoptPlainSession("pane-2", "session-b", "instance-1", "", 0) {
		t.Fatal("the second restored plain process was refused")
	}
	b := out.last()
	if b.ConnectionID != "plain:session-b" || b.ConnectionID == again.ConnectionID {
		t.Fatalf("two plain processes share a connection id: %+v", b)
	}
	if b.Transport.State != "plain" || b.Transport.Reason != "" {
		t.Fatalf("an unrecorded cause must publish plain without one: %+v", b.Transport)
	}
	d.PaneClosed("pane-2")
	// THE FIRST PANE'S CONNECTION SURVIVED the second pane's departure: a shared
	// id is what made this fail before.
	if !d.AdoptPlainSession("pane-1", "session-a", "instance-1", "", d.PaneLifetime("pane-1")) {
		t.Fatal("the first pane's process was lost when the second left")
	}
	if got := out.last(); got.ConnectionID != "plain:session-a" {
		t.Fatalf("the first pane's process = %+v", got)
	}
}

// TestALateAdoptionCannotReplaceTheShellAPaneAlreadyShows is item 3 of the
// review (nocx-btsii): a re-adoption of the OLD session that finishes after a
// new open adopted the pane must change nothing — not the binding, not the
// cache, not the epoch a renderer replays.
func TestALateAdoptionCannotReplaceTheShellAPaneAlreadyShows(t *testing.T) {
	d, out := newDriver(t)

	// WHAT THE READOPT CAPTURED: nothing bound yet.
	captured := d.PaneLifetime("pane-1")

	// THE NEW OPEN WINS THE PANE AND ADOPTS ITS SHELL.
	if !d.AdoptPlainSession("pane-1", "session-b", "instance-1", hostconn.PlainReasonTypedOption, captured) {
		t.Fatal("the new open's adoption was refused")
	}
	live := out.last()

	// THE OLD ATTEMPT FINISHES NOW, still holding the capture from before.
	if d.AdoptPlainSession("pane-1", "session-a", "instance-1", "", captured) {
		t.Fatal("a late adoption replaced the shell the pane already shows")
	}
	if got := out.last(); got.ConnectionID != live.ConnectionID || got.SessionID != "session-b" ||
		got.ConnectionEpoch != live.ConnectionEpoch || got.Transport.Reason != live.Transport.Reason {
		t.Fatalf("a refused adoption still published: %+v", got)
	}

	// AND A PANE A NEWER OPEN HAS BOUND IS NOT THE READOPT'S EITHER, even when
	// the generation the capture saw is still the pane's: an open that has
	// bound the pane and not yet shown a shell is in the middle of showing one,
	// and a durable row's re-adoption would take the pane away from it.
	bound := d.PaneLifetime("pane-1")
	d.Bind("pane-1", "conn-a")
	if _, err := d.RebindReadopt("", "pane-1", "conn-b", "session-b", bound, true); !errors.Is(err, panedriver.ErrStaleEpoch) {
		t.Fatal("a readopt bound over an open that had taken the pane")
	}
	if d.AdoptPlainSession("pane-1", "session-b", "instance-1", "", bound) {
		t.Fatal("a readopt adopted over an open that had taken the pane")
	}
	if d.MarkTransportUnverified("pane-1", "session-b", "instance-1", bound) {
		t.Fatal("an unverified note took a pane an open had bound")
	}
}

// TestATransportNobodyCouldConfirmIsPublishedRatherThanNothing is the second
// half of the review's blocker (nocx-btsii): a live ordinary SSH shell whose
// rebind failed keeps its process and gets an honest observation — `unknown`,
// with the helper axis unavailable for a reason nobody can press — instead of an
// empty one that leaves the head claiming a dial forever.
//
// AN AUTHORITATIVE FACT WINS: the same pane already described as plain is not
// overwritten by a later unverified note.
func TestATransportNobodyCouldConfirmIsPublishedRatherThanNothing(t *testing.T) {
	d, out := newDriver(t)
	if !d.MarkTransportUnverified("pane-1", "session-a", "instance-1", 0) {
		t.Fatal("a live shell with an unconfirmed transport was not published")
	}
	got := out.last()
	if got.ConnectionID != "unverified:session-a" || got.SessionID != "session-a" || got.PaneID != "pane-1" {
		t.Fatalf("unconfirmed shell named %+v", got)
	}
	if got.Transport.State != "unknown" || got.Quality != nil || got.Reconnect != nil ||
		got.ShellFailure != nil || got.Attempt.Shown != panedriver.ShownNone {
		t.Fatalf("unconfirmed shell claimed more than the shell: %+v", got)
	}
	if got.Helper.State != panedriver.HelperUnavailable || got.Helper.Reason != "transport-unverified" ||
		got.Helper.Action != panedriver.HelperActionNone {
		t.Fatalf("unconfirmed shell's helper axis = %+v", got.Helper)
	}

	// THE OWNER HAS SINCE ANSWERED for this same pane and session: the note
	// cannot pull it back to unknown.
	if !d.AdoptPlainSession("pane-1", "session-a", "instance-1", hostconn.PlainReasonTypedOption, d.PaneLifetime("pane-1")) {
		t.Fatal("the authoritative plain fact was refused")
	}
	authoritative := out.last()
	if d.MarkTransportUnverified("pane-1", "session-a", "instance-1", d.PaneLifetime("pane-1")) {
		t.Fatal("an unverified note overwrote the authoritative fact")
	}
	if got := out.last(); got.Transport.State != "plain" || got.ConnectionID != "plain:session-a" ||
		got.ConnectionEpoch != authoritative.ConnectionEpoch {
		t.Fatalf("an authoritative fact was overwritten by an unverified note: %+v", got)
	}
}

func TestReadoptRecoveryCannotBindAfterThePaneMoves(t *testing.T) {
	t.Run("shell exited", func(t *testing.T) {
		d, out := newDriver(t)
		done := make(chan struct{})
		d.RecoverReadoptTransport("pane-1", "session-a", "instance-1", 0, done,
			func(context.Context, uint64) error { return errors.New("helper unavailable") })
		if got := out.last(); got.Transport.State != proto.ConnectionReconnecting {
			t.Fatalf("expected recovery to start, got %+v", got)
		}
		close(done)
		waittest.WaitFor(t, "the exited shell's final connection state", func() bool {
			got := out.last()
			return got.SessionID == "session-a" && got.Transport.State == proto.ConnectionFailed &&
				got.Transport.Cause == panedriver.CauseReadoptBind && got.Reconnect == nil
		})
		if err := d.RequestReopen(t.Context(), "pane-1", out.last().ConnectionEpoch); !errors.Is(err, panedriver.ErrNoOffer) {
			t.Fatalf("Reconnect for an exited shell = %v, want no offer", err)
		}
	})

	for _, action := range []struct {
		name string
		move func(*panedriver.Driver)
	}{
		{"closed", func(d *panedriver.Driver) { d.PaneClosed("pane-1") }},
		{"replaced", func(d *panedriver.Driver) { d.Bind("pane-1", "conn-new") }},
	} {
		t.Run(action.name, func(t *testing.T) {
			d, out := newDriver(t)
			d.SetRetryBackoff(func(int) time.Duration { return 0 })
			started := make(chan context.Context, 1)
			answer := make(chan struct{})
			result := make(chan error, 1)
			d.RecoverReadoptTransport("pane-1", "session-a", "instance-1", 0, t.Context().Done(),
				func(ctx context.Context, lifetime uint64) error {
					started <- ctx
					select {
					case <-answer:
					case <-t.Context().Done():
						return t.Context().Err()
					}
					_, err := d.RebindReadopt("", "pane-1", "conn-old", "session-a", lifetime, true)
					result <- err
					return err
				})
			var attempt context.Context
			select {
			case attempt = <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("SSH binding recovery did not start")
			}
			action.move(d)
			if !errors.Is(attempt.Err(), context.Canceled) {
				t.Fatalf("superseded recovery was not cancelled: %v", attempt.Err())
			}
			before := out.last()
			close(answer)
			select {
			case err := <-result:
				if !errors.Is(err, panedriver.ErrStaleEpoch) {
					t.Fatalf("late recovery bind = %v, want a stale lifetime", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("late recovery did not return")
			}
			if after := out.last(); after.ConnectionEpoch != before.ConnectionEpoch {
				t.Fatalf("a superseded recovery published another observation: %+v", after)
			}
		})
	}
}

func TestReadoptReconnectDisappearsIfTheShellExitsAfterRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, out := newDriver(t)
		t.Cleanup(func() { d.PaneClosed("pane-1") })
		d.SetRetryBackoff(func(int) time.Duration { return 0 })

		done := make(chan struct{})
		finishShell := sync.OnceFunc(func() { close(done) })
		defer finishShell()
		d.RecoverReadoptTransport("pane-1", "session-a", "instance-1", 0, done,
			func(context.Context, uint64) error { return errors.New("helper unavailable") })

		// Wait for the retry loop to finish its last attempt and either return
		// or park. Seeing the offer alone would leave its exit handler racing.
		synctest.Wait()
		offered := out.last()
		if offered.Transport.State != proto.ConnectionFailed || offered.Transport.Cause != panedriver.CauseReadoptBind ||
			offered.Reconnect == nil {
			t.Fatalf("exhausted recovery did not offer Reconnect: %+v", offered)
		}

		finishShell()
		synctest.Wait()
		got := out.last()
		if got.SessionID != offered.SessionID || got.ConnectionEpoch <= offered.ConnectionEpoch ||
			got.Transport.State != proto.ConnectionFailed || got.Transport.Cause != panedriver.CauseReadoptBind ||
			got.Reconnect != nil {
			t.Fatalf("shell exit did not publish a newer failure without Reconnect: %+v", got)
		}
	})
}

func TestReadoptRequiresATransportObservation(t *testing.T) {
	d, out := newDriver(t)
	if _, err := d.RebindReadopt("", "pane-1", "connection-named", "session-a", 0, true); !errors.Is(err, panedriver.ErrUnconfirmedTransport) {
		t.Fatalf("bind without an SSH observation = %v", err)
	}
	if len(out.all()) != 0 {
		t.Fatalf("naming a connection published a transport: %+v", out.last())
	}
}

// TestALateAdoptionCannotTakeAPaneBoundAndClosedSinceTheCapture is the race the
// review named (nocx-btsii, item 3 of the contract): the capture answered "this
// pane has never been bound", a new open then bound it, the pane was closed
// again, and the late result arrives.
//
// A GENERATION CANNOT ANSWER THIS. Unbind removes the pane, so after the open
// the pane is ABSENT — exactly the state a cold start is, and exactly what the
// capture recorded. A capture that only said "generation zero" therefore let a
// durable row's shell be published onto a pane whose binding belonged to an open
// the person had already closed, with the epoch and the session id of a shell
// nothing was showing. The capture is the binding's LIFETIME token, which
// outlives the binding and is minted by every write that gives the pane one.
func TestALateAdoptionCannotTakeAPaneBoundAndClosedSinceTheCapture(t *testing.T) {
	d, out := newDriver(t)

	// NOTHING HAS EVER OCCUPIED THIS PANE, and the readopt captures that.
	captured := d.PaneLifetime("pane-1")
	if captured != 0 {
		t.Fatalf("a pane nobody bound has lifetime %d", captured)
	}

	// A NEW OPEN TAKES THE PANE AND THE PANE GOES AWAY AGAIN.
	d.Bind("pane-1", "conn-a")
	d.PaneClosed("pane-1")
	if d.PaneLifetime("pane-1") == captured {
		t.Fatal("a pane that was bound and closed still looks untouched")
	}
	before := len(out.all())

	// THE LATE RESULT, holding the capture from before the open.
	if _, err := d.RebindReadopt("", "pane-1", "conn-b", "session-a", captured, true); !errors.Is(err, panedriver.ErrStaleEpoch) {
		t.Fatal("a readopt bound a shell into a pane an open had taken and closed")
	}
	if d.AdoptPlainSession("pane-1", "session-a", "instance-1", hostconn.PlainReasonTypedOption, captured) {
		t.Fatal("a plain adoption took a pane an open had taken and closed")
	}
	if d.MarkTransportUnverified("pane-1", "session-a", "instance-1", captured) {
		t.Fatal("an unverified note described a pane an open had taken and closed")
	}
	if after := len(out.all()); after != before {
		t.Fatalf("a refused late result published %d observations", after-before)
	}
	if id, ok := d.ConnectionID("pane-1"); ok {
		t.Fatalf("a refused late result bound the pane to %q", id)
	}

	// THE TWO WRITES THAT MUST STILL WORK. A cold start on a pane nothing has
	// ever touched is this fence's ordinary case, and a re-adoption of the
	// shell the pane already shows must keep republishing it.
	if !d.AdoptPlainSession("pane-2", "session-b", "instance-1", hostconn.PlainReasonIdentityAgent, d.PaneLifetime("pane-2")) {
		t.Fatal("a cold start on a pane nobody had bound was refused")
	}
	if !d.AdoptPlainSession("pane-2", "session-b", "instance-1", hostconn.PlainReasonIdentityAgent, d.PaneLifetime("pane-2")) {
		t.Fatal("republishing the shell the pane already shows was refused")
	}

	// AND A PANE THE RENDERER RE-OPENS UNDER THE SAME ID IS A NEW EPISODE: the
	// open binds it, selects the plain route, and its own adoption is the one
	// that lands — with its own canonical id.
	reopened := d.Bind("pane-1", "conn-c")
	if !d.SelectPlain("pane-1", reopened, hostconn.PlainReasonTypedOption) {
		t.Fatal("the re-opened pane refused system SSH")
	}
	id, selected, ok := d.PlainBinding("pane-1", reopened)
	if !ok {
		t.Fatal("the re-opened pane has no plain binding")
	}
	d.AdoptSession("pane-1", id, "session-c", "instance-1", selected)
	if got := out.last(); got.ConnectionID != "plain:session-c" || got.SessionID != "session-c" {
		t.Fatalf("the re-opened pane's adoption = %+v", got)
	}
}

// TestAForeignInstanceCannotAdoptThisCoordinatorsPane is the identity half of the
// fence where the boundary carries it (AD-7): one driver is one backend
// incarnation, so an identity minted by another one is not this pane's shell,
// however the pane looks.
func TestAForeignInstanceCannotAdoptThisCoordinatorsPane(t *testing.T) {
	d, out := newDriver(t)
	if d.AdoptPlainSession("pane-1", "session-a", "instance-2", hostconn.PlainReasonTypedOption, 0) {
		t.Fatal("an identity from another backend instance was adopted")
	}
	if len(out.all()) != 0 {
		t.Fatalf("a refused adoption published %d observations", len(out.all()))
	}
	if !d.AdoptPlainSession("pane-1", "session-a", "instance-1", hostconn.PlainReasonTypedOption, 0) {
		t.Fatal("the current instance's own shell was refused")
	}
	// A LATE NOTE FROM THE OLD INCARNATION may not pull a confirmed fact back.
	if d.MarkTransportUnverified("pane-1", "session-a", "instance-2", d.PaneLifetime("pane-1")) {
		t.Fatal("an unverified note from another backend instance was published")
	}
	if got := out.last(); got.Transport.State != "plain" || got.InstanceID != "instance-1" {
		t.Fatalf("the confirmed fact was overwritten: %+v", got)
	}
}

// TestDroppingConnectionPausesServingHelperImmediately prevents a transient
// {reconnecting, serving} snapshot while ApplyFrom runs before the far helper
// registry finishes folding the same disconnect event.
func TestDroppingConnectionPausesServingHelperImmediately(t *testing.T) {
	d, out := newDriver(t)
	source := newFakeHelper()
	d.SetHelperSource(source)

	apply(d, connected(1, 0))
	d.Bind("pane-1", "conn-a")
	source.put("conn-a", panedriver.Helper{State: panedriver.HelperServing, Action: panedriver.HelperActionNone})

	apply(d, reconnecting(2, 1, "lost-link"))
	got := out.last()
	if got.Transport.State != proto.ConnectionReconnecting {
		t.Fatalf("transport state = %q, want reconnecting", got.Transport.State)
	}
	if got.Helper.State != panedriver.HelperPaused || got.Helper.Reason != "connection" {
		t.Fatalf("helper on disconnect = %+v, want paused(connection)", got.Helper)
	}

	// Paired case: an unavailable host choice stays unavailable when the link drops.
	source.put("conn-b", panedriver.Helper{
		State:  panedriver.HelperUnavailable,
		Reason: "mode-raw",
		Action: panedriver.HelperActionHostSettings,
	})
	d.ApplyFrom("", proto.ConnectionStateEvent{ConnectionID: "conn-b", Seq: 1, State: proto.ConnectionConnected})
	d.Bind("pane-2", "conn-b")
	d.ApplyFrom("", proto.ConnectionStateEvent{ConnectionID: "conn-b", Seq: 2, State: proto.ConnectionReconnecting, Attempt: 1})
	raw := out.last()
	if raw.Helper.State != panedriver.HelperUnavailable || raw.Helper.Reason != "mode-raw" {
		t.Fatalf("raw helper on disconnect = %+v, want unavailable(mode-raw)", raw.Helper)
	}
}
