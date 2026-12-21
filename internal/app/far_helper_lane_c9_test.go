//go:build nocx_local_ssh

package app

// C9 on a connection that carries a readopted remote-helper session.
//
// After an app update the new build's helper content hash is absent on the far
// host while an old helper is still serving a live shell; the coordinator
// readopts that shell over an `ssh.lane` exec channel on this machine's helper
// connection. No OpenShell runs on that link. The far-helper axis still has to
// leave `starting` and install the new build (or reach an honest install
// failure) — never wait forever for a plain shell that will not appear.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

type laneInstallSeams struct {
	t           *testing.T
	installed   farhelper.Installed
	installErr  error
	findCalls   atomic.Int32
	installCall atomic.Int32
	dialCalls   atomic.Int32
	peer        func(io.Reader, io.Writer) int
}

func (s *laneInstallSeams) Probe(context.Context, farhelper.Target) (farhelper.Platform, error) {
	return farhelper.Platform{GOOS: "linux", GOARCH: "amd64"}, nil
}

func (s *laneInstallSeams) Find(context.Context, farhelper.Target, farhelper.Platform) (farhelper.Installed, bool, error) {
	s.findCalls.Add(1)
	return farhelper.Installed{}, false, nil
}

func (s *laneInstallSeams) Install(context.Context, farhelper.Target, farhelper.Platform, farhelper.InstallProgress) (farhelper.Installed, error) {
	s.installCall.Add(1)
	if s.installErr != nil {
		return farhelper.Installed{}, s.installErr
	}
	return s.installed, nil
}

func (s *laneInstallSeams) Dial(ctx context.Context, _ farhelper.Target, _ farhelper.Installed) (*helperclient.Client, error) {
	s.dialCalls.Add(1)
	lane := newFakeLaneConn(s.t.Name(), s.peer)
	c, err := helperclient.Dial(ctx, helperclient.Config{
		Exec: lane, ExpectHash: s.installed.Generation, Log: discardLogger(s.t),
	})
	if err != nil {
		_ = lane.Close()
	}
	s.t.Cleanup(func() { _ = lane.Close(); <-lane.exited })
	return c, err
}

func TestALaneWithoutAPlainShellSatisfiesC9ForANewContentHash(t *testing.T) {
	for _, tc := range []struct {
		name       string
		installErr error
	}{
		{"new helper installs and serves", nil},
		{"failed install reaches an honest terminal state", errors.New("no space left on device")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			srv := startPasswordSSHServer(t)
			var bridgeExecs atomic.Int32
			srv.mu.Lock()
			srv.onHelperExec = func(_ string, ch gossh.Channel, req *gossh.Request) bool {
				bridgeExecs.Add(1)
				if req.WantReply {
					_ = req.Reply(true, nil)
				}
				// Hold the lane open while its caller keeps it, as a real
				// bridge does.
				go func() {
					buf := make([]byte, 1024)
					for {
						if _, err := ch.Read(buf); err != nil {
							return
						}
					}
				}()
				return true
			}
			srv.mu.Unlock()

			secrets := &askRecorder{value: openPasswordFixturePassword}
			logger := discardLogger(t)
			driver := panedriver.New("lane-c9", log.NewSlogAdapter(logger))
			connections := newFarHelperConnections()
			events := make(chan proto.ConnectionStateEvent, 64)
			stand := startFilesStandWith(t, srv, secrets, func(source string, ev proto.ConnectionStateEvent) {
				helperConnectionEvents(driver, connections)(source, ev)
				select {
				case events <- ev:
				default:
				}
			})
			stand.opener.paneConns = driver
			stand.opener.farConnections = connections
			stand.opener.modes = stand.modes
			recordFixtureMode(t, stand, srv, hostmode.Helper)
			fingerprint := gossh.FingerprintSHA256(srv.hostSigner.PublicKey())
			consents, _ := testConsentStoresFor(t, fingerprint)

			seams := &laneInstallSeams{
				t: t,
				installed: farhelper.Installed{
					Dir:        "/home/dev/.nocx/helper/" + syntheticArtifactHash,
					Generation: syntheticArtifactHash,
				},
				installErr: tc.installErr,
				peer:       helperPeerWithoutSession(t),
			}
			far := farhelper.New(farhelper.Config{
				Connections: connections, Modes: stand.modes, Consents: consents,
				Probe: seams, Install: seams, Dial: seams, Log: farHelperTestLogger(t),
			})
			t.Cleanup(far.Close)

			cfg := paneConfig(srv, secrets, "pane-lane-c9")
			target, err := stand.opener.resolveTarget(ctx, cfg.Host, session.SSHOptionsFromConfig(cfg.Remote)...)
			if err != nil {
				t.Fatal(err)
			}
			// The connection is dialled before any shell exists on it.
			warm, err := stand.opener.holdConnection(ctx, target, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = warm.Close() })
			if err := connections.Sync(ctx, stand.opener.client, nil); err != nil {
				t.Fatal(err)
			}
			waittest.WaitForDetail(t, "the absent new content hash to be looked for before a shell exists", func() string {
				return fmt.Sprintf("Find calls = %d", seams.findCalls.Load())
			}, func() bool { return seams.findCalls.Load() >= 1 })
			if got := seams.installCall.Load(); got != 0 {
				t.Fatalf("install calls before a shell or exec channel = %d, want 0 (C9)", got)
			}
			if status, ok := far.Axis(farConnectionID(t, connections)); !ok || status.State != farhelper.StateStarting {
				t.Fatalf("axis before the lane = %+v (known=%v), want starting while no shell exists", status, ok)
			}

			// The readopted remote-helper session rides an exec lane on this
			// connection; no OpenShell is ever called on it.
			lane, err := stand.opener.client.OpenLane(ctx, proto.LaneParams{
				Destination: ssh.WireDestination(target),
				Machine:     proto.Machine{Dir: "/home/dev/.nocx/helper"},
				Generation:  proto.GenerationID(syntheticArtifactHash),
			})
			if err != nil {
				t.Fatalf("open the lane the readopted remote session rides: %v", err)
			}
			t.Cleanup(func() { _ = lane.Close() })

			waittest.WaitForDetail(t, "the lane's exec channel to publish shellReady with no plain shell", func() string {
				return "connection events did not report shellReady"
			}, func() bool {
				for {
					select {
					case ev := <-events:
						if ev.State == proto.ConnectionConnected && ev.ShellReady {
							if ev.PlainShells != 0 {
								t.Fatalf("shellReady came from %d plain shells, want the exec lane alone", ev.PlainShells)
							}
							return true
						}
					default:
						return false
					}
				}
			})

			if tc.installErr == nil {
				waittest.WaitForDetail(t, "the far helper axis to reach serving after the lane", func() string {
					status, ok := far.Axis(farConnectionID(t, connections))
					return fmt.Sprintf("axis = %+v (known=%v)", status, ok)
				}, func() bool {
					status, ok := far.Axis(farConnectionID(t, connections))
					return ok && status.State == farhelper.StateServing
				})
				if got := seams.dialCalls.Load(); got != 1 {
					t.Fatalf("dial calls = %d, want 1", got)
				}
			} else {
				waittest.WaitForDetail(t, "the far helper axis to report install-failed after the lane", func() string {
					status, ok := far.Axis(farConnectionID(t, connections))
					return fmt.Sprintf("axis = %+v (known=%v)", status, ok)
				}, func() bool {
					status, ok := far.Axis(farConnectionID(t, connections))
					return ok && status.State == farhelper.StateUnavailable &&
						status.Reason == farhelper.ReasonInstallFailed && status.Action == farhelper.ActionNone
				})
				if got := seams.dialCalls.Load(); got != 0 {
					t.Fatalf("dial calls after a failed install = %d, want 0", got)
				}
			}
			if got := seams.installCall.Load(); got != 1 {
				t.Fatalf("install calls = %d, want exactly 1", got)
			}
			if got := bridgeExecs.Load(); got != 1 {
				t.Fatalf("bridge exec requests = %d, want the one lane", got)
			}
		})
	}
}

func farConnectionID(t *testing.T, connections *farHelperConnections) string {
	t.Helper()
	list := connections.List()
	if len(list) != 1 {
		t.Fatalf("far-helper connections = %+v, want one", list)
	}
	for _, c := range list {
		if c.State == hostconn.Connected || c.State == hostconn.Stalled || c.State == hostconn.Reconnecting {
			return c.ID
		}
	}
	t.Fatalf("far-helper connections = %+v, want one live", list)
	return ""
}
