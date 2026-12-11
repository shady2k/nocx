//go:build nocx_local_ssh

package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	gossh "golang.org/x/crypto/ssh"
)

type c9Installer struct {
	found     chan struct{}
	calls     atomic.Int32
	allowed   atomic.Bool
	premature atomic.Bool
}

func (i *c9Installer) Find(context.Context, farhelper.Target, farhelper.Platform) (farhelper.Installed, bool, error) {
	close(i.found)
	return farhelper.Installed{}, false, nil
}

func (i *c9Installer) Install(context.Context, farhelper.Target, farhelper.Platform, farhelper.InstallProgress) (farhelper.Installed, error) {
	if !i.allowed.Load() {
		i.premature.Store(true)
	}
	i.calls.Add(1)
	return farhelper.Installed{}, errors.New("fixture stops after observing the install")
}

func awaitC9[T any](t *testing.T, ctx context.Context, what string, ch <-chan T) T {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-ctx.Done():
		t.Fatalf("waiting for %s: %v", what, ctx.Err())
		var zero T
		return zero
	}
}

// C9 drives the production consumer with connection events off the local
// helper wire. A warm connection already has a probe lease when OpenHosted
// sends the shell request, so acquiring the shell reference does not dial.
func TestFarHelperInstallWaitsForLiveSSHChannelAndHealthyQuality(t *testing.T) {
	for _, tc := range []struct {
		name string
		slow bool
	}{{"normal", false}, {"slow", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			clock := hostconntest.New()
			shellRequested, confirmShell := make(chan struct{}), make(chan struct{})
			keepalives := make(chan *gossh.Request, 2)
			srv := startPasswordSSHServer(t)
			srv.mu.Lock()
			srv.supervisorClock = clock
			srv.beforeShellReply = func() {
				close(shellRequested)
				select {
				case <-confirmShell:
				case <-ctx.Done():
				}
			}
			srv.onGlobalRequest = func(req *gossh.Request) {
				if req.Type != "keepalive@openssh.com" || !req.WantReply {
					_ = req.Reply(false, nil)
					return
				}
				select {
				case keepalives <- req:
				case <-ctx.Done():
				}
			}
			srv.mu.Unlock()
			secrets := &askRecorder{value: openPasswordFixturePassword}
			logger := discardLogger(t)
			driver := panedriver.New("c9", log.NewSlogAdapter(logger))
			connections := newFarHelperConnections()
			stand := startFilesStandWith(t, srv, secrets, helperConnectionEvents(driver, connections))
			stand.opener.paneConns = driver
			stand.opener.farConnections = connections
			stand.opener.modes = stand.modes
			consents, _ := testConsentStoresFor(t, gossh.FingerprintSHA256(srv.hostSigner.PublicKey()))
			installer := &c9Installer{found: make(chan struct{})}
			over := &sshOverHelper{local: stand.opener}
			far := farhelper.New(farhelper.Config{
				Connections: connections, Modes: stand.modes, Consents: consents,
				Probe: &farHelperProbe{local: stand.opener}, Install: installer,
				Dial: &farHelperDial{over: over, log: logger}, Log: log.NewSlogAdapter(logger),
			})
			t.Cleanup(far.Close)
			settled := make(chan farhelper.Status, 4)
			t.Cleanup(far.Watch(func(_ string, status farhelper.Status) {
				if status.Reason == farhelper.ReasonInstallFailed {
					settled <- status
				}
			}))
			observations := make(chan farhelper.Connection, 32)
			t.Cleanup(connections.Watch(func(c farhelper.Connection) {
				select {
				case observations <- c:
				default:
				}
			}))
			waitConnection := func(what string, matches func(farhelper.Connection) bool) farhelper.Connection {
				t.Helper()
				for {
					c := awaitC9(t, ctx, what, observations)
					if matches(c) {
						return c
					}
				}
			}
			cfg := paneConfig(srv, secrets, "pane-c9")
			target, err := stand.opener.resolveTarget(ctx, cfg.Host, session.SSHOptionsFromConfig(cfg.Remote)...)
			if err != nil {
				t.Fatal(err)
			}
			// Subscribe the actual callback and warm this destination before the
			// pane opens. The lease also keeps the same link through pane close.
			warm, err := stand.opener.holdConnection(ctx, target, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = warm.Close() })
			// A new coordinator would learn a link held by another consumer from
			// the table. Live observations carry the ID but not the destination.
			if err := connections.Sync(ctx, stand.opener.client, nil); err != nil {
				t.Fatal(err)
			}
			start := waitConnection("a connected warm link", func(c farhelper.Connection) bool { return c.State == hostconn.Connected })
			if tc.slow {
				clock.Advance(hostconn.ProbeInterval)
				probe := awaitC9(t, ctx, "the supervisor's SSH keepalive", keepalives)
				clock.Advance(hostconn.SlowRoundTripEnter)
				if err := probe.Reply(false, nil); err != nil {
					t.Fatal(err)
				}
				waitConnection("slow quality from the real probe", func(c farhelper.Connection) bool { return c.Slow })
			}
			seam := openSeamOver(t, stand)
			seam.hosted.remote.consent = consents
			seam.hosted.remote.far = far
			type result struct {
				session  session.Session
				selected bool
				err      error
			}
			opened := make(chan result, 1)
			go func() {
				out, selected, err := seam.hosted.OpenHosted(ctx, cfg, "claim-c9")
				opened <- result{out.Session, selected, err}
			}()
			select {
			case <-shellRequested:
			case out := <-opened:
				t.Fatalf("open returned before the shell request: %+v", out)
			case <-ctx.Done():
				t.Fatal("the SSH server did not receive a shell request")
			}
			// Change the saved host mode while the raw open is already in flight.
			// The shell keeps the method it started with; the registry now has
			// consent and permission to consider installing on this connection.
			recordFixtureMode(t, stand, srv, hostmode.Helper)
			awaitC9(t, ctx, "the background Find to answer not found", installer.found)
			if n := installer.calls.Load(); n != 0 {
				t.Fatalf("install calls before Shell confirmation = %d, want 0", n)
			}
			if !tc.slow {
				installer.allowed.Store(true)
			}
			close(confirmShell)
			confirmed := waitConnection("accepted Shell reported on the wire", func(c farhelper.Connection) bool {
				return c.Generation == start.Generation && c.ShellReady
			})
			if confirmed.Slow != tc.slow {
				t.Fatalf("quality at Shell confirmation: slow = %v, want %v", confirmed.Slow, tc.slow)
			}
			out := awaitC9(t, ctx, "OpenHosted", opened)
			if out.err != nil || !out.selected || out.session == nil {
				t.Fatalf("open: %+v", out)
			}
			t.Cleanup(func() { _ = stand.registry.EndSession(out.session.ID()) })
			output := make(chan string, 8)
			if err := out.session.StartOutput(ctx, func(data []byte) error {
				select {
				case output <- string(data):
				case <-ctx.Done():
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			const marker = "c9-working-shell"
			if _, err := out.session.Write([]byte(marker + "\n")); err != nil {
				t.Fatal(err)
			}
			var echoed strings.Builder
			for !strings.Contains(echoed.String(), marker) {
				echoed.WriteString(awaitC9(t, ctx, "the hosted shell echo", output))
			}
			if tc.slow {
				if n := installer.calls.Load(); n != 0 {
					t.Fatalf("install calls with a slow working shell = %d, want 0", n)
				}
				clock.Advance(hostconn.ProbeInterval - hostconn.SlowRoundTripEnter)
				probe := awaitC9(t, ctx, "the recovery keepalive", keepalives)
				clock.Advance(hostconn.SlowRoundTripLeave)
				installer.allowed.Store(true)
				if err := probe.Reply(false, nil); err != nil {
					t.Fatal(err)
				}
				waitConnection("healthy quality on the same link", func(c farhelper.Connection) bool {
					return c.Generation == start.Generation && c.State == hostconn.Connected && c.ShellReady && !c.Slow
				})
			}
			awaitC9(t, ctx, "one background install", settled)
			if n := installer.calls.Load(); n != 1 {
				t.Fatalf("install calls after the shell and healthy quality = %d, want 1", n)
			}
			if installer.premature.Load() {
				t.Fatal("install started before the server was allowed to confirm Shell and healthy quality")
			}
			if err := stand.registry.EndSession(out.session.ID()); err != nil {
				t.Fatal(err)
			}
			waitConnection("shell close reported on the same warm link", func(c farhelper.Connection) bool {
				return c.Generation == start.Generation && c.Seq > confirmed.Seq && c.State == hostconn.Connected && !c.ShellReady
			})
			if n := srv.connCount(); n != 1 {
				t.Fatalf("used %d SSH connections, want the one warm connection", n)
			}
		})
	}
}
