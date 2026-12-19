package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/transport"
)

// echoShell exercises actual bytes on the session plane without a host shell.
type echoShell struct {
	*idleProcess
	output chan []byte
}

func (p *echoShell) Write(b []byte) (int, error) {
	select {
	case p.output <- append([]byte(nil), b...):
		return len(b), nil
	case <-p.done:
		return 0, io.ErrClosedPipe
	}
}

func (p *echoShell) Read(b []byte) (int, error) {
	select {
	case msg := <-p.output:
		return copy(b, msg), nil
	case <-p.done:
		return 0, io.EOF
	}
}

type echoShellSpawner struct{ spawned atomic.Int32 }

func (s *echoShellSpawner) Spawn(req helpersession.SpawnRequest) (helpersession.Process, error) {
	pid := int(s.spawned.Add(1)) + 4000
	return &echoShell{idleProcess: &idleProcess{done: make(chan struct{}), pid: pid, id: req.SessionID}, output: make(chan []byte, 4)}, nil
}

func echoThroughSession(t *testing.T, s session.Session, msg string) {
	t.Helper()
	output := make(chan string, 1)
	var bytes []byte
	if err := s.StartOutput(t.Context(), func(b []byte) error {
		bytes = append(bytes, b...)
		if len(bytes) >= len(msg) {
			select {
			case output <- string(bytes):
			default:
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Write([]byte(msg)); err != nil || n != len(msg) {
		t.Fatalf("write echoed text: %d bytes, %v", n, err)
	}
	if got := awaitCarrierTest(t, output); got != msg {
		t.Fatalf("read %q, want %q", got, msg)
	}
}

func awaitCarrierTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for carrier test barrier")
	}
	var zero T
	return zero
}

func TestModeSwitchKeepsExistingFarShellAndClosesPanelLane(t *testing.T) {
	for _, mode := range []hostmode.Mode{hostmode.Script, hostmode.Raw} {
		t.Run(string(mode), func(t *testing.T) {
			stand, localSSH := alx895PaneStand(t)
			svc := helpersession.New(helpersession.Options{Generation: proto.GenerationID(syntheticArtifactHash), Spawner: &echoShellSpawner{}, Log: discardLogger(t)})
			t.Cleanup(svc.Close)
			provider := &fakeLaneProvider{owner: t.Name(), fingerprint: localSSH.fingerprint, peer: sharedHelperPeer(t, svc)}
			reg := newTestRegistry(t, provider, seedGrantedDocument(t, t.TempDir(), localSSH.fingerprint))
			stand.opener.modes = reg.modes
			stand.opener.paneConns = panedriver.New("shell-mode-switch", nil)
			// The stand's local ssh service names this connection for both opens.
			binding := serveFarShellFixture(t, reg, provider, proto.SSHDestination{Host: "host.example", Port: 22, User: "dev"})
			localSSH.connectionID = binding.connectionID
			panel, ok := reg.far.Serving(binding.connectionID)
			if !ok {
				t.Fatal("panel helper is not serving")
			}
			hosted := &hostedOpeners{local: stand.opener, remote: reg}
			open := func(pane string) (transport.HostedSessionOpen, string) {
				cfg := stand.sshConfig("helper", nil)
				cfg.ShellInput = true
				cfg.PaneID, cfg.Cols, cfg.Rows = pane, 80, 24
				opened, selected, err := hosted.OpenHosted(t.Context(), cfg, "")
				if err != nil || !selected || opened.Session == nil {
					t.Fatalf("open %s: selected=%v session=%v err=%v", pane, selected, opened.Session, err)
				}
				t.Cleanup(func() { _ = opened.Session.Close() })
				return opened, cfg.Remote.IntegrationMode
			}
			first, _ := open("before-switch")
			if first.HelperCommand == "" || provider.laneCount() != 1 {
				t.Fatal("first tab did not open its own far helper lane")
			}
			mustRecordHostMode(t, reg.modes, localSSH.fingerprint, mode)
			awaitCarrierTest(t, panel.Client().Done())
			next, nextMode := open("after-switch")
			if next.HelperCommand != "" || nextMode != string(mode) || provider.laneCount() != 1 {
				t.Fatalf("new tab used command %q, mode %q, after %d far shell dials", next.HelperCommand, nextMode, provider.laneCount())
			}
			echoThroughSession(t, first.Session, "old shell is still writable\r")
		})
	}
}

type attachReplyBarrier struct {
	*helpersession.Service
	armed      atomic.Bool
	reached    chan proto.AttachParams
	release    chan struct{}
	closeCalls atomic.Int32
}

func (b *attachReplyBarrier) Call(ctx context.Context, op string, params json.RawMessage) (any, error) {
	if op == proto.OpCloseSession {
		b.closeCalls.Add(1)
	}
	result, err := b.Service.Call(ctx, op, params)
	if op == proto.OpAttach && err == nil && b.armed.CompareAndSwap(true, false) {
		var p proto.AttachParams
		if parseErr := json.Unmarshal(params, &p); parseErr != nil {
			return nil, parseErr
		}
		b.reached <- p
		<-b.release
	}
	return result, err
}

func TestAttachDeadlineRollsBackOnlyAFreshShell(t *testing.T) {
	for _, claim := range []string{"", "claimed-shell"} {
		t.Run(map[bool]string{true: "fresh", false: "reused"}[claim == ""], func(t *testing.T) {
			spawner := &echoShellSpawner{}
			svc := helpersession.New(helpersession.Options{Generation: proto.GenerationID(syntheticArtifactHash), Spawner: spawner, Log: discardLogger(t)})
			t.Cleanup(svc.Close)
			barrier := &attachReplyBarrier{Service: svc, reached: make(chan proto.AttachParams, 1), release: make(chan struct{})}
			peer := func(in io.Reader, out io.Writer) int {
				h := host.New(in, out, syntheticArtifactHash, "instance-1", discardLogger(t))
				h.Register(barrier)
				release := svc.Bind(h)
				defer release()
				if err := h.Serve(context.Background()); err != nil {
					return 1
				}
				return 0
			}
			provider := &fakeLaneProvider{owner: t.Name(), peer: peer}
			co := newCoordinator(t, provider)
			var release sync.Once
			unblock := func() { release.Do(func() { close(barrier.release) }) }
			t.Cleanup(unblock)
			panel, _ := co.reg.far.Serving("conn")
			ctx := context.WithValue(t.Context(), sshPaneBindingKey{}, sshPaneBinding{connectionID: "conn"})
			open := func(claim string) (transport.HostedSessionOpen, bool, error) {
				cfg := remoteConfigFor()
				cfg.Cols, cfg.Rows = 80, 24
				return co.reg.OpenHosted(ctx, cfg, claim)
			}
			sibling, selected, siblingErr := open("")
			if siblingErr != nil || !selected || sibling.Session == nil {
				t.Fatalf("open sibling: %v, selected=%v", siblingErr, selected)
			}
			var original session.ID
			if claim != "" {
				first, selected, err := open(claim)
				if err != nil || !selected || first.Session == nil {
					t.Fatalf("seed claimed shell: %v, selected=%v", err, selected)
				}
				original = first.Session.ID()
				if err := co.sess.Close(original); err != nil {
					t.Fatal(err)
				}
				co.reg.SessionTransportLost(original)
				provider.awaitClosedPeers(t)
			}
			previous := farHelperAnswerTimeout
			farHelperAnswerTimeout = time.Second
			t.Cleanup(func() { farHelperAnswerTimeout = previous })
			barrier.armed.Store(true)
			failed := make(chan error, 1)
			go func() { _, _, err := open(claim); failed <- err }()
			parked := awaitCarrierTest(t, barrier.reached)
			if !parked.RequestWrite || (original != "" && string(original) != parked.Session.Session) {
				t.Fatalf("wrong Attach at barrier: %+v", parked)
			}
			if err := awaitCarrierTest(t, failed); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("failed Attach = %v", err)
			}
			unblock()
			provider.awaitClosedPeers(t)
			if provider.lane(provider.laneCount()-1).closeCount() != 1 {
				t.Fatal("failed Attach left its lane open")
			}
			entries, err := panel.Client().Sessions(t.Context())
			if err != nil {
				t.Fatalf("panel lane stopped working: %v", err)
			}
			live := make(map[string]client.SessionEntry)
			for _, e := range entries {
				if e.Exit == nil {
					live[e.HostSessionID.Session] = e
				}
			}
			if _, ok := live[string(sibling.Session.ID())]; !ok {
				t.Fatal("rollback ended a sibling shell")
			}
			if claim == "" {
				if _, ok := live[parked.Session.Session]; ok || barrier.closeCalls.Load() != 1 {
					t.Fatal("fresh shell survived or did not receive exactly one CloseSession")
				}
			} else {
				if _, ok := live[string(original)]; !ok || barrier.closeCalls.Load() != 0 {
					t.Fatal("reused shell was terminated")
				}
				// The failed attempt's writer must now be available to another lane.
				reopened, selected, err := open(claim)
				if err != nil || !selected || reopened.Session == nil || reopened.Session.ID() != original {
					t.Fatalf("reopen same claim: selected=%v result=%+v err=%v", selected, reopened, err)
				}
				echoThroughSession(t, reopened.Session, "claim writer recovered\r")
			}
			echoThroughSession(t, sibling.Session, "sibling writer still works\r")
		})
	}
}
