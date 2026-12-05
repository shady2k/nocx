package app

// The pane.connection a RESTORED system-ssh pane publishes (nocx-btsii).
//
// THE OWNER'S CASE IS THE ROW THAT RECORDS NO CAUSE. v0.9.3-nightly.202612042130
// keeps a durable session route for every pane it opens, and that nightly wrote
// none of why system ssh owns a plain pane — the field did not exist yet. A
// restart re-adopts the process (the daemon still holds it, htop still draws)
// and the old code answered `plain` with the empty reason it read, or refused to
// answer at all; either way the head above the shell had no observation and said
// "Connecting" for as long as the tab lived.
//
// The test drives the real binder over the real driver and reads the payload the
// composition root would put on the wire, judged against the contract the
// renderer's parser restates.

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
)

type plainPublishSink struct {
	mu   sync.Mutex
	list []panedriver.Snapshot
}

func (s *plainPublishSink) add(snap panedriver.Snapshot) {
	s.mu.Lock()
	s.list = append(s.list, snap)
	s.mu.Unlock()
}

func (s *plainPublishSink) last() panedriver.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.list[len(s.list)-1]
}

func (s *plainPublishSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.list)
}

func newPlainPublishOpener(t *testing.T) (*localHelperOpener, *plainPublishSink) {
	t.Helper()
	sink := &plainPublishSink{}
	driver := panedriver.New("instance-1", log.NewSlogAdapter(discardLogger(t)))
	driver.SetPublisher(sink.add)
	return &localHelperOpener{paneConns: driver, log: discardLogger(t)}, sink
}

func TestARestoredPlainShellWithNoRecordedCauseStillPublishesItsProcess(t *testing.T) {
	opener, sink := newPlainPublishOpener(t)
	// THE ROW THE NIGHTLY WROTE: a route back to the host, and no reason in it.
	route := content.SessionRoute{Host: "vm-agents", ProfileID: "ssh:custom:plain"}
	if err := opener.readoptPlainSession(t.Context(), session.Config{PaneID: "pane-1"},
		"session-1", "instance-1", route, 0); err != nil {
		t.Fatalf("a restored system ssh process with no recorded cause was refused: %v", err)
	}
	if sink.count() != 1 {
		t.Fatalf("published %d observations, want the one process fact", sink.count())
	}
	snap := sink.last()
	if snap.PaneID != "pane-1" || snap.SessionID != "session-1" || snap.ConnectionID != "plain:session-1" {
		t.Fatalf("re-adopted process named %+v", snap)
	}
	if snap.Transport.State != "plain" || snap.Transport.Reason != "" {
		t.Fatalf("transport = %+v, want plain with no invented cause", snap.Transport)
	}
	if snap.Helper.State != panedriver.HelperUnavailable || snap.Helper.Reason != "plain-ssh" ||
		snap.Helper.Action != panedriver.HelperActionNone {
		t.Fatalf("helper axis = %+v, want plain-ssh unavailable", snap.Helper)
	}
	// THE WIRE SHAPE THE RENDERER RECEIVES, judged against the contract. A
	// `plain` branch that still required a reason would drop this notification
	// in parsePaneConnection and leave the head on "Connecting" — the very
	// defect, one layer down.
	wire, err := json.Marshal(paneConnectionWire(snap))
	if err != nil {
		t.Fatal(err)
	}
	schema := loadAppContractSchema(t, "pane.connection.schema.json")
	validateAppContract(t, schema, wire, "restored plain shell without a cause")

	// THE RECORDED CAUSE IS STILL REPUBLISHED when the row has one: the absence
	// above is not a licence to forget what a newer row did record.
	opener, sink = newPlainPublishOpener(t)
	withCause := content.SessionRoute{Host: "vm-agents", PlainReason: "identity-agent"}
	if err := opener.readoptPlainSession(t.Context(), session.Config{PaneID: "pane-2"},
		"session-2", "instance-1", withCause, 0); err != nil {
		t.Fatal(err)
	}
	if got := sink.last(); got.Transport.Reason != "identity-agent" || got.ConnectionID != "plain:session-2" {
		t.Fatalf("recorded cause = %+v", got)
	}
}

// TestARestoredPlainShellIsNotBoundOverAPaneANewerOpenTook is the fence at the
// binder: the capture is taken before the asynchronous readopt, and a pane that
// has been bound since does not accept the late result.
func TestARestoredPlainShellIsNotBoundOverAPaneANewerOpenTook(t *testing.T) {
	opener, sink := newPlainPublishOpener(t)
	if err := opener.readoptPlainSession(t.Context(), session.Config{PaneID: "pane-1"},
		"session-1", "instance-1", content.SessionRoute{Host: "vm-agents"}, 0); err != nil {
		t.Fatal(err)
	}
	live := sink.last()

	// A NEW OPEN BOUND THE PANE WHILE THE OLD READOPT WAS STILL RUNNING, and
	// the late attempt arrives holding the capture it took before that open.
	opener.paneConnections().Bind("pane-1", "conn-new")
	taken := opener.paneConnections().PaneLifetime("pane-1")
	before := sink.count()
	if err := opener.readoptPlainSession(t.Context(), session.Config{PaneID: "pane-1"},
		"session-1", "instance-1", content.SessionRoute{Host: "vm-agents"}, 0); err == nil {
		t.Fatal("a late recovery bound the shell a newer open had taken")
	}
	if sink.count() != before {
		t.Fatalf("a refused recovery published %d observations", sink.count()-before)
	}
	if got := opener.paneConnections().PaneLifetime("pane-1"); got != taken {
		t.Fatalf("the newer open's binding was replaced: lifetime %d, want %d", got, taken)
	}
	_ = live
}
