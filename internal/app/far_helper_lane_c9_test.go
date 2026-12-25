//go:build nocx_local_ssh

package app

// C9 on a connection that carries a readopted remote-helper session.
//
// After an app update the new build's helper content hash is absent on the far
// host while an old helper is still serving a live shell; the coordinator
// readopts that shell through `internal/app`'s readopt pass over an `ssh.lane`
// exec channel on this machine's helper connection. No OpenShell runs on that
// link. The far-helper axis still has to leave `starting` and install the new
// build (or reach an honest install failure) — never wait forever for a plain
// shell that will not appear.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	helperhost "github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/panedriver"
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

// TestAReadoptedRemoteSessionSatisfiesC9ForANewContentHash drives the shipped
// readopt pass for a live session held by an OLD remote helper over an ssh
// exec lane on this machine's helper. The new build being installed has a
// different content hash, so the test also proves the restored pane is bound
// to the connection that carried the lane: the old helper's session and the
// new helper's content hash are not the same generation.
func TestAReadoptedRemoteSessionSatisfiesC9ForANewContentHash(t *testing.T) {
	for _, tc := range []struct {
		name       string
		installErr error
	}{
		{"new helper installs and serves", nil},
		{"failed install reaches an honest terminal state", errors.New("no space left on device")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			logger := discardLogger(t)
			oldHash := fakeArtifacts{payload: []byte("old remote helper generation")}.hash()
			if oldHash == syntheticArtifactHash {
				t.Fatal("old and new helper content hashes coincide")
			}

			// The old remote helper: one session service with a live session,
			// served on every exec lane the SSH host accepts for its generation.
			spawner := &scriptedSpawner{}
			oldSvc := helpersession.New(helpersession.Options{
				Generation: proto.GenerationID(oldHash), Spawner: spawner, Log: logger,
			})
			t.Cleanup(oldSvc.Close)
			spawnRaw, err := json.Marshal(proto.SpawnParams{Cwd: t.TempDir(), Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			spawnedRaw, err := oldSvc.Call(ctx, proto.OpSpawn, spawnRaw)
			if err != nil {
				t.Fatalf("spawn the old remote helper's live session: %v", err)
			}
			spawned, ok := spawnedRaw.(proto.SpawnResult)
			if !ok {
				t.Fatalf("old remote spawn answered %T, want proto.SpawnResult", spawnedRaw)
			}
			if spawned.Entry.Session.Generation != proto.GenerationID(oldHash) {
				t.Fatalf("old remote session generation = %s, want %s", spawned.Entry.Session.Generation, oldHash)
			}

			srv := startPasswordSSHServer(t)
			var shellRequests atomic.Int32
			srv.mu.Lock()
			srv.beforeShellReply = func() { shellRequests.Add(1) }
			var bridgeExecs atomic.Int32
			srv.onHelperExec = func(command string, ch gossh.Channel, req *gossh.Request) bool {
				if !strings.Contains(command, oldHash) {
					return false
				}
				bridgeExecs.Add(1)
				if req.WantReply {
					_ = req.Reply(true, nil)
				}
				h := helperhost.New(ch, ch, oldHash, "old-remote-helper", logger)
				h.Register(oldSvc)
				release := oldSvc.Bind(h)
				go func() {
					defer release()
					defer func() { _ = ch.Close() }()
					_ = h.Serve(context.Background())
				}()
				return true
			}
			srv.mu.Unlock()

			secrets := &askRecorder{value: openPasswordFixturePassword}
			fingerprint := gossh.FingerprintSHA256(srv.hostSigner.PublicKey())
			consents, _ := testConsentStoresFor(t, fingerprint)

			provider := &fakeLaneProvider{owner: t.Name(), peer: helperPeerWithoutSession(t)}
			second := newCoordinatorWithoutFar(t, provider)
			driver := panedriver.New(string(second.sess.InstanceID()), log.NewSlogAdapter(logger))
			snapshots := &helperAxisSnapshots{}
			driver.SetPublisher(snapshots.add)
			driver.SetRetryBackoff(func(int) time.Duration { return 0 })
			connections := newFarHelperConnections()
			stand := startFilesStandWith(t, srv, secrets, helperConnectionEvents(driver, connections))
			stand.opener.paneConns = driver
			stand.opener.farConnections = connections
			stand.opener.modes = stand.modes
			recordFixtureMode(t, stand, srv, hostmode.Helper)

			over, ok := stand.routes.viaLocal.(*sshOverHelper)
			if !ok {
				t.Fatal("SSH stand is missing the helper's authenticated lane provider")
			}
			second.reg.lanes = over
			second.reg.modes = stand.modes
			second.reg.consent = consents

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
				Probe: seams, Install: seams, Dial: seams, Log: log.NewSlogAdapter(logger),
			})
			t.Cleanup(far.Close)
			driver.SetHelperSource(paneHelperAxis{reg: far})

			cfg := paneConfig(srv, secrets, "pane-lane-c9")
			binding := content.PendingSession{
				SessionID: spawned.Entry.Session.Session,
				Host:      srv.addr, Account: filesFixtureUser,
				Generation: oldHash,
				PaneID:     cfg.PaneID, ProfileID: cfg.ProfileID,
				HelperCommand: "/home/dev/.nocx/helper/nocx-helper",
				Fingerprint:   fingerprint,
			}
			adopter := &stubAdopter{}
			pass := readoptFixture(t, second, &stubRoutes{host: srv.addr, cfg: cfg.Remote}, adopter)
			pass.local = stand.opener

			if inv, readoptErr := pass.Readopt(ctx, binding); readoptErr != nil || inv == nil {
				t.Fatalf("readopt the live remote session: inventory=%v err=%v", inv, readoptErr)
			}
			if adopted := adopter.adoptedIDs(); len(adopted) != 1 || string(adopted[0]) != binding.SessionID {
				t.Fatalf("readopted = %v, want exactly [%s] (%v)", adopted, binding.SessionID, adopter.failure())
			}
			if got := shellRequests.Load(); got != 0 {
				t.Fatalf("readopt opened %d interactive shell channels, want none", got)
			}
			if got := bridgeExecs.Load(); got != 1 {
				t.Fatalf("old-helper bridge execs = %d, want the one readopt lane", got)
			}

			wantState := panedriver.HelperServing
			wantReason := ""
			if tc.installErr != nil {
				wantState = panedriver.HelperUnavailable
				wantReason = string(farhelper.ReasonInstallFailed)
			}
			// THE RESTORED TAB'S OWN STATUS, not a side lookup: the pane the
			// readopt pass bound must publish the far-helper axis leaving
			// starting for serving (or the honest install-failed terminal
			// state). If readopt bound the tab to another connection, the axis
			// never reaches this pane and the wait fails.
			waittest.WaitForDetail(t, "the restored pane's helper axis to leave starting", func() string {
				return fmt.Sprintf("snapshots = %+v; install calls = %d, dial calls = %d",
					snapshots.any(), seams.installCall.Load(), seams.dialCalls.Load())
			}, func() bool {
				for _, snap := range snapshots.any() {
					if snap.SessionID != binding.SessionID {
						continue
					}
					if snap.Helper.State == wantState && snap.Helper.Reason == wantReason &&
						snap.Transport.State == proto.ConnectionConnected {
						return true
					}
				}
				return false
			})
			connectionID, bound := driver.SessionConnectionID(binding.PaneID, binding.SessionID)
			if !bound || connectionID == "" {
				t.Fatalf("restored pane connection = %q (bound=%v), want the readopted lane's connection", connectionID, bound)
			}
			if axis, known := far.Axis(connectionID); !known || axis.State != farhelper.State(wantState) || string(axis.Reason) != wantReason {
				t.Fatalf("far helper axis on %s = %+v (known=%v), want state %s reason %q", connectionID, axis, known, wantState, wantReason)
			}

			if tc.installErr == nil {
				if got := seams.dialCalls.Load(); got != 1 {
					t.Fatalf("dial calls = %d, want 1", got)
				}
			} else if got := seams.dialCalls.Load(); got != 0 {
				t.Fatalf("dial calls after a failed install = %d, want 0", got)
			}
			if got := seams.installCall.Load(); got != 1 {
				t.Fatalf("install calls = %d, want exactly 1", got)
			}
		})
	}
}
