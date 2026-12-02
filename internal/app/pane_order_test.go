package app

// A hung or broken remote integration still gives the person a plain shell
// (design §5.2, C2/Q7, nocx-oalo1.8.3).
//
// THE COMPOSITION IS THE PRODUCT'S. The opener is the one the composition root
// builds, this machine's helper is a real host protocol over a real endpoint
// socket, and the spawned shell is the helper's own session service. Only two
// facts are the test's: the spawner behind the daemon (the same scripted one
// every hosted-pane test uses, so nothing dials) and the clock the order reads —
// which is how "three seconds" is asserted without a three-second sleep.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperhost "github.com/shady2k/nocx/internal/helper/host"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
)

// orderConnectionService is this machine's ssh service with the one op an open
// with a pane id asks before it spawns: name the connection the pane rides. The
// ssh service's own tests own everything else it does.
type orderConnectionService struct{}

func (*orderConnectionService) Name() string  { return proto.ServiceSSH }
func (*orderConnectionService) Ops() []string { return []string{proto.OpConnection} }

func (*orderConnectionService) ParamsSchema(op string) *helperhost.Schema {
	if op == proto.OpConnection {
		return helperhost.SchemaFor(proto.ConnectionParams{})
	}
	return nil
}

func (*orderConnectionService) Call(context.Context, string, json.RawMessage) (any, error) {
	return proto.ConnectionResult{ConnectionID: "conn-order-1"}, nil
}

// orderRecordingSpawner is the scripted spawner with one addition: every byte a
// spawned shell is sent is put on a channel, so "the plain shell accepts input"
// is asserted at the far end of the helper's own wire rather than at the
// session's write queue.
type orderRecordingSpawner struct {
	*scriptedSpawner
	writes chan string
}

var _ helpersession.SSHSpawner = (*orderRecordingSpawner)(nil)

func (s *orderRecordingSpawner) SpawnSSH(ctx context.Context, req helpersession.SSHSpawnRequest) (helpersession.Process, error) {
	proc, err := s.scriptedSpawner.SpawnSSH(ctx, req)
	if err != nil {
		return nil, err
	}
	return &orderRecordingProcess{Process: proc, writes: s.writes}, nil
}

type orderRecordingProcess struct {
	helpersession.Process
	writes chan string
}

func (p *orderRecordingProcess) Write(b []byte) (int, error) {
	p.writes <- string(b)
	return p.Process.Write(b)
}

// TestABrokenRemoteIntegrationStillShowsAPlainShellThatTakesInput is DONE WHEN
// item 2: the integrated attempt never reaches prompt_ready, the pause expires
// on the injected clock, and the pane is shown the plain shell that follows.
func TestABrokenRemoteIntegrationStillShowsAPlainShellThatTakesInput(t *testing.T) {
	home := storagetest.IsolateWithHome(t)
	gen := fakeArtifacts{payload: syntheticPayload}.hash()
	spawner := &orderRecordingSpawner{scriptedSpawner: &scriptedSpawner{}, writes: make(chan string, 8)}
	daemon := startLocalEndpointWith(t, endpoint.Dir(home), gen, spawner, spawner.scriptedSpawner, &orderConnectionService{})

	productLog := log.NewSlogAdapter(discardLogger(t))
	reg := session.New(productLog, &reachPTYFactory{stub: pty.NewStub(productLog)})
	rc, err := ssh.NewReal(productLog)
	if err != nil {
		t.Fatalf("ssh.NewReal: %v", err)
	}
	driver := panedriver.New("test-instance", productLog)
	stand := &paneStand{
		daemon: daemon,
		opener: &localHelperOpener{
			log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
			registry: reg,
			dir:      endpoint.Dir(home),
			installed: helperlocal.Installed{
				Binary:     "/nonexistent/nocx-helper",
				Generation: proto.GenerationID(gen),
			},
			sshTargets: rc,
			// THE PRODUCT'S OWN COMPOSITION, with the two seams a test may
			// state: a lifecycle kernel for the integrated attempt to prove
			// itself with, and a clock that does not sleep.
			kernel:     lifecyclepub.New(lifecycle.New(lifecycle.Options{})),
			paneConns:  driver,
			orderClock: hostconntest.New(),
			orderPause: panedriver.DefaultOpenPause,
		},
	}
	clock, ok := stand.opener.orderClock.(*hostconntest.Clock)
	if !ok {
		t.Fatalf("the stand's order clock is %T, want *hostconntest.Clock: the pause is moved by the test, never by a sleep", stand.opener.orderClock)
	}
	var snapMu sync.Mutex
	var snapshots []panedriver.Snapshot
	driver.SetPublisher(func(s panedriver.Snapshot) {
		snapMu.Lock()
		snapshots = append(snapshots, s)
		snapMu.Unlock()
	})

	cfg := stand.sshConfig("script", nil)
	cfg.PaneID = "pane-order-1"

	type answer struct {
		opened transport.HostedSessionOpen
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		opened, selected, err := stand.opener.OpenHosted(context.Background(), cfg, "")
		if !selected {
			answered <- answer{err: errors.New("this machine's opener declined its own destination")}
			return
		}
		answered <- answer{opened: opened, err: err}
	}()

	// THE INTEGRATED ATTEMPT IS OPENED, and it never proves itself: the
	// scripted shell speaks no lifecycle protocol.
	waittest.WaitFor(t, "the integrated attempt to be spawned", func() bool {
		return len(spawner.sshSpawns()) == 1
	})
	// No second shell before the pause is spent. Read on the daemon's own
	// request log, which is the fact the order produces.
	if got := len(spawner.sshSpawns()); got != 1 {
		t.Fatalf("%d spawns before the pause, want only the integrated attempt", got)
	}
	clock.Advance(panedriver.DefaultOpenPause)

	var got answer
	select {
	case got = <-answered:
	case <-time.After(30 * time.Second):
		t.Fatal("the open never answered after the fallback")
	}
	if got.err != nil {
		t.Fatalf("opening the pane: %v", got.err)
	}

	spawns := spawner.sshSpawns()
	if len(spawns) != 2 {
		t.Fatalf("%d spawns, want the integrated attempt and the plain shell: %+v", len(spawns), spawns)
	}
	if spawns[0].Mode != proto.SSHMode("script") {
		t.Fatalf("the first spawn's mode = %q, want script", spawns[0].Mode)
	}
	if spawns[0].Lifecycle == nil {
		t.Fatal("the integrated attempt carried no lifecycle launch")
	}
	if spawns[1].Mode != proto.SSHMode("raw") {
		t.Fatalf("the second spawn's mode = %q, want raw", spawns[1].Mode)
	}
	if spawns[1].Lifecycle != nil {
		t.Fatal("the plain shell carried a lifecycle launch")
	}
	if string(got.opened.Session.ID()) != spawns[1].SessionID {
		t.Fatalf("the pane was shown session %q, want the plain shell %q", got.opened.Session.ID(), spawns[1].SessionID)
	}

	// INPUT REACHES THE SHOWN SHELL, at the far end of the helper's wire.
	if _, err := got.opened.Session.Write([]byte("x")); err != nil {
		t.Fatalf("writing to the plain shell: %v", err)
	}
	select {
	case written := <-spawner.writes:
		if written != "x" {
			t.Fatalf("the plain shell received %q, want %q", written, "x")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the plain shell never received the keystroke")
	}

	// THE PANE WAS TOLD WHICH WAY IT WAS SHOWN, and what became of the attempt.
	snapMu.Lock()
	snaps := append([]panedriver.Snapshot(nil), snapshots...)
	snapMu.Unlock()
	var sawPlainTrying, sawPlainSession bool
	for _, s := range snaps {
		if s.PaneID != cfg.PaneID {
			continue
		}
		if s.Attempt == (panedriver.Attempt{Shown: panedriver.ShownPlain, Candidate: panedriver.CandidateTrying}) {
			sawPlainTrying = true
		}
		if s.SessionID == spawns[1].SessionID {
			sawPlainSession = true
		}
	}
	if !sawPlainTrying {
		t.Fatalf("no observation said plain was shown with the integrated attempt still trying: %+v", snaps)
	}
	if !sawPlainSession {
		t.Fatalf("no observation named the plain shell as the pane's session: %+v", snaps)
	}

	// The pane's own teardown ends everything this test opened: the shown
	// shell detaches, the pane leaving cancels the order, and the hidden
	// attempt is closed with it.
	if err := got.opened.Session.Close(); err != nil {
		t.Fatalf("closing the shown shell: %v", err)
	}
	driver.PaneClosed(cfg.PaneID)
	waittest.WaitFor(t, "the hidden integrated attempt to be closed with the pane", func() bool {
		_, err := reg.Get(session.ID(spawns[0].SessionID))
		return err != nil
	})
}

// TestAProofSilencesAFailureThatArrivesWithIt is the ordered shell's own rule:
// a leg that proved itself and then lost its domain is the shown shell's
// integration, never a candidate that failed, and the order reads both
// channels in one select.
func TestAProofSilencesAFailureThatArrivesWithIt(t *testing.T) {
	proved := newOrderedShell()
	proved.proved()
	proved.failedWith(errors.New("the domain was lost after the proof"))
	select {
	case err := <-proved.Failed():
		t.Fatalf("a candidate kept a failure recorded after its proof: %v", err)
	default:
	}

	unproven := newOrderedShell()
	unproven.failedWith(errors.New("the domain was lost before the proof"))
	select {
	case err := <-unproven.Failed():
		if err == nil {
			t.Fatal("the candidate's failure was recorded as nil")
		}
	default:
		t.Fatal("a candidate that never proved itself dropped its failure")
	}
}
