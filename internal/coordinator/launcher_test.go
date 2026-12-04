package coordinator_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/update"
)

// --- the child daemon --------------------------------------------------
//
// The spawn tests need a REAL detached process that really serves the
// discovery socket, and building cmd/nocx-server from a test would make the
// unit suite depend on a compiler run. So the daemon these tests raise is
// this test binary itself, re-executed with a marker in its environment —
// the shape coordinator_test.go already uses for the two-process lock test.
//
// The marker is read in TestMain rather than selected with -test.run,
// because the launcher spawns with NO arguments and that is the property
// under test: a spawn that needed an argument to say what to be could not
// have proved it.
const (
	childMarkerEnv = "NOCX_COORD_CHILD"
	childDirEnv    = "NOCX_COORD_CHILD_DIR"
	// childReportEnv names a file the child writes what it saw in its own
	// environment into, which is how the launcher's environment cleaning is
	// asserted from the outside rather than from the command it built.
	childReportEnv = "NOCX_COORD_CHILD_REPORT"
	// childRefuseEnv makes the child exit immediately with a status, so the
	// "spawned and then died" path has something real to observe.
	childRefuseEnv = "NOCX_COORD_CHILD_EXIT"
)

func TestMain(m *testing.M) {
	if os.Getenv(childMarkerEnv) != "1" {
		os.Exit(m.Run())
	}
	os.Exit(runChildDaemon())
}

// runChildDaemon is the spawned process: it records what reached its
// environment, serves the discovery socket for the directory it was told,
// and waits to be stopped.
func runChildDaemon() int {
	if report := os.Getenv(childReportEnv); report != "" {
		seen := fmt.Sprintf("NOCX_WS_ADDR=%q\nNOCX_NO_SYSTEM_KEYSTORE=%q\nARGS=%q\nPGID=%d\n",
			os.Getenv("NOCX_WS_ADDR"), os.Getenv("NOCX_NO_SYSTEM_KEYSTORE"),
			strings.Join(os.Args[1:], " "), syscall.Getpgrp())
		if err := os.WriteFile(report, []byte(seen), 0o600); err != nil {
			return 9
		}
	}
	if code := os.Getenv(childRefuseEnv); code != "" {
		// A daemon that refuses to start — the shape `nocx-server` has when
		// another one already holds the directory (exit 3).
		if code == "3" {
			return 3
		}
		return 1
	}
	s, err := coordinator.NewServer(coordinator.Config{
		Dir:     os.Getenv(childDirEnv),
		Build:   coordinator.Build{Version: testVersion, Commit: testCommit},
		Backend: fakeBackend{addr: testAddr, token: testToken},
		Peers:   coordinator.SystemPeerCredentials{},
		Owner:   coordinator.SystemPathOwner{},
		SelfUID: coordinator.SelfUID(),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		return 4
	}
	if err := s.Start(); err != nil {
		if errors.Is(err, coordinator.ErrAlreadyRunning) {
			return 3
		}
		return 5
	}
	defer func() { _ = s.Close() }()
	sig := make(chan os.Signal, 1)
	notifyStop(sig)
	<-sig
	return 0
}

// --- doubles -------------------------------------------------------------

// scriptedDiscoverer answers a queue of results, so a test can say "absent,
// then absent, then here" without waiting on a real process.
type scriptedDiscoverer struct {
	mu      sync.Mutex
	replies []reply
	calls   int
}

type reply struct {
	sighting coordinator.Sighting
	err      error
}

func (d *scriptedDiscoverer) Hello(context.Context) (coordinator.Sighting, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if len(d.replies) == 0 {
		return coordinator.Sighting{}, coordinator.ErrNoCoordinator
	}
	r := d.replies[0]
	if len(d.replies) > 1 {
		d.replies = d.replies[1:]
	}
	return r.sighting, r.err
}

// countingSpawner records how many daemons were raised. The body is
// supplied by the test, so one double covers "spawn works", "spawn fails"
// and "spawn does nothing at all".
type countingSpawner struct {
	mu    sync.Mutex
	count int
	body  func() (coordinator.Spawned, error)
}

func (s *countingSpawner) Spawn(context.Context) (coordinator.Spawned, error) {
	s.mu.Lock()
	s.count++
	s.mu.Unlock()
	if s.body == nil {
		return coordinator.Spawned{PID: 4321, Command: "double"}, nil
	}
	return s.body()
}

func (s *countingSpawner) spawns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

// recordingStopper is the seam the version refusal kills through.
type recordingStopper struct {
	mu      sync.Mutex
	stopped []coordinator.Sighting
	err     error
}

func (s *recordingStopper) Stop(_ context.Context, sighting coordinator.Sighting) error {
	s.mu.Lock()
	s.stopped = append(s.stopped, sighting)
	s.mu.Unlock()
	return s.err
}

func (s *recordingStopper) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.stopped)
}

// recordingAnnouncer is the surfacing seam: what a person is told, as
// opposed to what the log recorded.
type recordingAnnouncer struct {
	mu      sync.Mutex
	notices []coordinator.Notice
}

func (a *recordingAnnouncer) Announce(n coordinator.Notice) {
	a.mu.Lock()
	a.notices = append(a.notices, n)
	a.mu.Unlock()
}

func (a *recordingAnnouncer) all() []coordinator.Notice {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]coordinator.Notice(nil), a.notices...)
}

// --- helpers -------------------------------------------------------------

func selfIdentity() coordinator.ClientIdentity {
	return coordinator.ClientIdentity{
		Version:  testVersion,
		Commit:   testCommit,
		Protocol: coordinator.ProtocolVersion,
	}
}

func newLauncher(t *testing.T, cfg coordinator.LauncherConfig) *coordinator.Launcher {
	t.Helper()
	if cfg.Self == (coordinator.ClientIdentity{}) {
		cfg.Self = selfIdentity()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Announcer == nil {
		cfg.Announcer = &recordingAnnouncer{}
	}
	l, err := coordinator.NewLauncher(cfg)
	if err != nil {
		t.Fatalf("NewLauncher: %v", err)
	}
	return l
}

// realSpawner raises the child daemon described at the top of this file.
func realSpawner(t *testing.T, dir string) *trackingSpawner {
	t.Helper()
	t.Setenv(childMarkerEnv, "1")
	t.Setenv(childDirEnv, dir)
	sp := coordinator.NewExecSpawner(coordinator.ExecSpawnerConfig{
		Path:   os.Args[0],
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return &trackingSpawner{t: t, inner: sp}
}

// trackingSpawner stops every daemon a test raised, so no test leaves a
// process behind holding a lock on a directory that is about to be removed.
type trackingSpawner struct {
	t     *testing.T
	inner coordinator.Spawner
	mu    sync.Mutex
	count int
}

func (s *trackingSpawner) Spawn(ctx context.Context) (coordinator.Spawned, error) {
	sp, err := s.inner.Spawn(ctx)
	s.mu.Lock()
	s.count++
	s.mu.Unlock()
	if err == nil && sp.PID > 0 {
		pid := sp.PID
		s.t.Cleanup(func() {
			if p, e := os.FindProcess(pid); e == nil {
				_ = p.Signal(syscall.SIGTERM)
			}
		})
	}
	return sp, err
}

func (s *trackingSpawner) spawns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

// --- 1. a cold start raises exactly one daemon and reaches it ------------

func TestColdStartRaisesOneDaemonAndReachesIt(t *testing.T) {
	dir := shortDir(t)
	spawner := realSpawner(t, dir)
	client := newRealClient(t, dir)

	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:       dir,
		Client:    client,
		Spawner:   spawner,
		Stopper:   &recordingStopper{},
		Announcer: &recordingAnnouncer{},
	})

	got, err := l.Launch(context.Background())
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if !got.Spawned {
		t.Error("Launch did not report that it raised the daemon")
	}
	if got.Hello.WSAddress != testAddr {
		t.Errorf("ws address = %q, want %q", got.Hello.WSAddress, testAddr)
	}
	if got.Hello.WSToken != testToken {
		t.Errorf("ws token = %q, want the minted %q", got.Hello.WSToken, testToken)
	}
	if n := spawner.spawns(); n != 1 {
		t.Errorf("spawned %d daemons, want exactly 1", n)
	}

	// And a second launcher against the same directory raises none: the
	// first one is already answering.
	second := newLauncher(t, coordinator.LauncherConfig{
		Dir:     dir,
		Client:  newRealClient(t, dir),
		Spawner: &countingSpawner{},
		Stopper: &recordingStopper{},
	})
	again, err := second.Launch(context.Background())
	if err != nil {
		t.Fatalf("second Launch: %v", err)
	}
	if again.Spawned {
		t.Error("the second launcher raised a daemon over a live one")
	}
}

// --- 2. two launchers racing raise exactly one daemon --------------------

func TestTwoLaunchersRacingRaiseExactlyOneDaemon(t *testing.T) {
	dir := shortDir(t)
	spawner := realSpawner(t, dir)

	const launchers = 4
	results := make([]coordinator.Launch, launchers)
	errs := make([]error, launchers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range launchers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := newLauncher(t, coordinator.LauncherConfig{
				Dir:     dir,
				Client:  newRealClient(t, dir),
				Spawner: spawner,
				Stopper: &recordingStopper{},
			})
			<-start
			results[i], errs[i] = l.Launch(context.Background())
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("launcher %d: %v", i, err)
		}
		if results[i].Hello.WSToken != testToken {
			t.Errorf("launcher %d got token %q, want %q", i, results[i].Hello.WSToken, testToken)
		}
	}
	if n := spawner.spawns(); n != 1 {
		t.Errorf("%d daemons were raised, want exactly 1", n)
	}
}

// --- 3. a spawn that never becomes ready is reported, and does not hang --

func TestASpawnThatNeverBecomesReadyIsReported(t *testing.T) {
	dir := shortDir(t)
	spawner := &countingSpawner{body: func() (coordinator.Spawned, error) {
		// Started, and never serves anything.
		return coordinator.Spawned{PID: 12345, Command: "/opt/nocx/nocx-server"}, nil
	}}
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:          dir,
		Client:       &scriptedDiscoverer{},
		Spawner:      spawner,
		Stopper:      &recordingStopper{},
		ReadyTimeout: 150 * time.Millisecond,
		PollInterval: 10 * time.Millisecond,
	})

	done := make(chan error, 1)
	go func() {
		_, err := l.Launch(context.Background())
		done <- err
	}()

	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Launch hung on a daemon that never became ready")
	}
	if err == nil {
		t.Fatal("Launch reported success for a daemon that never answered")
	}
	for _, want := range []string{"/opt/nocx/nocx-server", filepath.Join(dir, "srv.sock"), "12345"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not name %q: %v", want, err)
		}
	}
}

func TestASpawnThatDiesBeforeAnsweringReportsItsExit(t *testing.T) {
	dir := shortDir(t)
	t.Setenv(childRefuseEnv, "3")
	spawner := realSpawner(t, dir)
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:          dir,
		Client:       newRealClient(t, dir),
		Spawner:      spawner,
		Stopper:      &recordingStopper{},
		ReadyTimeout: 10 * time.Second,
		PollInterval: 10 * time.Millisecond,
	})

	_, err := l.Launch(context.Background())
	if err == nil {
		t.Fatal("Launch reported success for a daemon that exited immediately")
	}
	if !strings.Contains(err.Error(), "exited") {
		t.Errorf("the failure does not say the daemon exited: %v", err)
	}
}

// --- 4 & 5. an incompatible coordinator is refused, replaced, and said ---

// Unstamped windows keep a compatible coordinator at the same version.
func TestAnUnstampedWindowKeepsTheRunningCoordinator(t *testing.T) {
	for name, running := range map[string]coordinator.Build{
		"a newer commit of the same version": {Version: testVersion, Commit: "0123456789abcdef"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := shortDir(t)
			live := coordinator.Sighting{
				PID: 777,
				Hello: coordinator.Hello{
					Build:     running,
					Protocol:  coordinator.ProtocolVersion,
					WSAddress: testAddr,
					WSToken:   testToken,
				},
			}
			// A spawner whose whole job is to fail: if the launcher
			// decides this coordinator must be replaced, raising a
			// second daemon beside a live one is the failure to
			// report, not something to paper over with a spawn.
			spawner := &countingSpawner{body: func() (coordinator.Spawned, error) {
				return coordinator.Spawned{}, errors.New("a second daemon was raised over a compatible one")
			}}
			stopper := &recordingStopper{}
			announcer := &recordingAnnouncer{}
			l := newLauncher(t, coordinator.LauncherConfig{
				Dir:       dir,
				Client:    &scriptedDiscoverer{replies: []reply{{sighting: live}}},
				Spawner:   spawner,
				Stopper:   stopper,
				Announcer: announcer,
			})

			got, err := l.Launch(context.Background())
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			if got.Spawned {
				t.Error("the launcher raised a daemon over a compatible one")
			}
			if got.Replaced || got.TakenOver {
				t.Error("the launcher stopped a coordinator it can use")
			}
			if got.Hello.WSToken != testToken || got.Hello.Build != running {
				t.Errorf("the launcher did not hand back the running coordinator: %+v", got.Hello)
			}
			if stopper.count() != 0 {
				t.Errorf("the running coordinator was stopped %d times", stopper.count())
			}
			if spawner.spawns() != 0 {
				t.Errorf("%d daemons raised beside a compatible one", spawner.spawns())
			}
			if notices := announcer.all(); len(notices) != 0 {
				t.Errorf("sessions were reported lost although none were: %+v", notices)
			}
		})
	}
}

func TestUnstampedWindowsReuseTheRealCoordinatorAcrossARestart(t *testing.T) {
	dir := shortDir(t)
	spawner := realSpawner(t, dir)

	before := newLauncher(t, coordinator.LauncherConfig{
		Dir:     dir,
		Client:  newRealClient(t, dir),
		Spawner: spawner,
		Stopper: &recordingStopper{},
	})
	first, err := before.Launch(context.Background())
	if err != nil {
		t.Fatalf("the window before the update: %v", err)
	}
	if !first.Spawned {
		t.Fatal("the window before the update raised no coordinator")
	}

	// The window after the update: same protocol, a newer commit. Its
	// client states the new identity too — the daemon ignores it, but a
	// fixture that lied about it would prove nothing about a restart.
	newer := coordinator.ClientIdentity{
		Version:  testVersion,
		Commit:   "0123456789abcdef",
		Protocol: coordinator.ProtocolVersion,
	}
	client, err := coordinator.NewClient(coordinator.ClientConfig{
		Socket: coordinator.SocketPathIn(dir),
		Self:   newer,
		Dialer: coordinator.SystemDialer{},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	stopper := &recordingStopper{}
	announcer := &recordingAnnouncer{}
	after := newLauncher(t, coordinator.LauncherConfig{
		Dir:    dir,
		Client: client,
		Spawner: &countingSpawner{body: func() (coordinator.Spawned, error) {
			return coordinator.Spawned{}, errors.New("a second daemon was raised over a compatible one")
		}},
		Stopper:   stopper,
		Announcer: announcer,
		Self:      newer,
	})

	second, err := after.Launch(context.Background())
	if err != nil {
		t.Fatalf("the restarted window: %v", err)
	}
	if second.Spawned || second.Replaced || second.TakenOver {
		t.Errorf("the restarted window spawned=%v replaced=%v; it must reuse the running coordinator",
			second.Spawned, second.Replaced)
	}
	if second.Hello.WSToken != first.Hello.WSToken || second.Hello.WSAddress != first.Hello.WSAddress {
		t.Errorf("the live session plane moved: before %s after %s",
			first.Hello.WSAddress, second.Hello.WSAddress)
	}
	if second.Hello.Build.Commit != testCommit {
		t.Errorf("the restarted window did not land on the old coordinator: %+v", second.Hello.Build)
	}
	if stopper.count() != 0 {
		t.Errorf("the running coordinator was stopped %d times", stopper.count())
	}
	if notices := announcer.all(); len(notices) != 0 {
		t.Errorf("sessions were reported lost although none were: %+v", notices)
	}
}

// A Version change is a takeover even with exactly the same protocol.
// Helpers are outside the launcher's stop interface; no session-loss notice
// can be emitted on this path, including its failure paths.
func TestAVersionChangeTakesOverWithoutASessionsLostNotice(t *testing.T) {
	for _, scenario := range []struct {
		version  string
		protocol int
	}{
		{"0.0.1", coordinator.ProtocolVersion},
		{"999.0.0", coordinator.ProtocolVersion},
		{"0.0.1", coordinator.ProtocolVersion - 1},
	} {
		t.Run(fmt.Sprintf("%s/protocol-%d", scenario.version, scenario.protocol), func(t *testing.T) {
			old := coordinator.Sighting{PID: 777, Hello: coordinator.Hello{
				Build:    coordinator.Build{Version: scenario.version, Commit: "old"},
				Protocol: scenario.protocol,
			}}
			fresh := coordinator.Sighting{Hello: coordinator.Hello{
				Build:    coordinator.Build{Version: testVersion, Commit: testCommit},
				Protocol: coordinator.ProtocolVersion, WSAddress: testAddr, WSToken: testToken,
			}}
			stopper := &recordingStopper{}
			announcer := &recordingAnnouncer{}
			spawner := &countingSpawner{body: func() (coordinator.Spawned, error) {
				if stopper.count() != 1 {
					t.Error("the current coordinator started before the old one stopped")
				}
				return coordinator.Spawned{PID: 778, Command: "current"}, nil
			}}
			l := newLauncher(t, coordinator.LauncherConfig{
				Dir: shortDir(t), Stopper: stopper, Announcer: announcer, Spawner: spawner,
				Client: &scriptedDiscoverer{replies: []reply{
					{sighting: old}, {err: coordinator.ErrNoCoordinator}, {sighting: fresh},
				}},
			})
			got, err := l.Launch(context.Background())
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			if !got.TakenOver || !got.Spawned || got.Replaced {
				t.Errorf("takeover result = %+v, want spawned takeover, not session-losing replacement", got)
			}
			if got.Hello.Build.Version != testVersion || spawner.spawns() != 1 || stopper.count() != 1 {
				t.Errorf("takeover did not select the current coordinator: %+v", got)
			}
			if notices := announcer.all(); len(notices) != 0 {
				t.Errorf("takeover must be silent, got notices %+v", notices)
			}
		})
	}
}

func TestSameVersionBuildChangeTakesOverOrKeepsTheVerifiedSurvivor(t *testing.T) {
	self := selfIdentity()
	self.BuiltAt = "2026-12-03T20:07:00Z"
	for _, tc := range []struct {
		name                                                string
		oldCommit, oldDate                                  string
		stopFails, samePeer, incompatible, staleReplacement bool
	}{
		{name: "commit", oldCommit: "older", oldDate: self.BuiltAt},
		{name: "build time", oldCommit: self.Commit, oldDate: "2026-12-03T08:56:00Z"},
		{name: "legacy peer", oldCommit: self.Commit, incompatible: true},
		{name: "held", oldCommit: "older", stopFails: true, samePeer: true},
		{name: "peer gone", oldCommit: "older", stopFails: true},
		{name: "peer incompatible", oldCommit: "older", stopFails: true, samePeer: true, incompatible: true},
		{name: "replacement still stale", oldCommit: "older", staleReplacement: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := coordinator.Sighting{PID: 777, Hello: coordinator.Hello{
				Build:    coordinator.Build{Version: self.Version, Commit: tc.oldCommit, BuiltAt: tc.oldDate},
				Protocol: self.Protocol, WSAddress: testAddr, WSToken: testToken,
			}}
			if tc.incompatible {
				old.Hello.Protocol--
			}
			fresh := old
			fresh.PID++
			fresh.Hello.Protocol = self.Protocol
			if !tc.staleReplacement {
				fresh.Hello.Build = coordinator.Build{Version: self.Version, Commit: self.Commit, BuiltAt: self.BuiltAt}
			}
			afterStop := reply{err: coordinator.ErrNoCoordinator}
			if tc.samePeer {
				afterStop = reply{sighting: old}
			}
			stopper := &recordingStopper{}
			if tc.stopFails {
				stopper.err = errors.New("stop refused")
			}
			announcer := &recordingAnnouncer{}
			spawner := &countingSpawner{}
			launcher := newLauncher(t, coordinator.LauncherConfig{
				Dir: shortDir(t), Self: self, Stopper: stopper, Spawner: spawner,
				Announcer: announcer, HoldOnStopFailure: true,
				Client: &scriptedDiscoverer{replies: []reply{{sighting: old}, afterStop, {sighting: fresh}}},
			})
			result, err := launcher.Launch(t.Context())
			switch {
			case tc.stopFails && tc.samePeer && !tc.incompatible:
				if err != nil || !result.Held || result.Hello != old.Hello {
					t.Fatalf("the surviving compatible peer should hold the update: %+v, %v", result, err)
				}
			case tc.stopFails || tc.staleReplacement:
				if err == nil {
					t.Fatalf("accepted an unverified or incompatible coordinator: %+v", result)
				}
			default:
				if err != nil || !result.TakenOver || result.Hello != fresh.Hello {
					t.Fatalf("expected takeover to the installed build: %+v, %v", result, err)
				}
			}
			if stopper.count() != 1 || len(announcer.all()) != 0 {
				t.Fatalf("takeover stopped %d coordinators and announced %+v", stopper.count(), announcer.all())
			}
			if tc.stopFails && spawner.spawns() != 0 {
				t.Fatal("spawned beside a coordinator whose stop failed")
			}
		})
	}
}

func TestAVersionTakeoverFailureDoesNotAnnounceSessionLoss(t *testing.T) {
	for _, failure := range []string{"stop", "spawn", "wrong version", "wrong protocol"} {
		t.Run(failure, func(t *testing.T) {
			old := coordinator.Sighting{PID: 777, Hello: coordinator.Hello{
				Build: coordinator.Build{Version: "old"}, Protocol: coordinator.ProtocolVersion,
			}}
			fresh := coordinator.Sighting{Hello: coordinator.Hello{
				Build: coordinator.Build{Version: testVersion}, Protocol: coordinator.ProtocolVersion,
			}}
			stopper := &recordingStopper{}
			spawner := &countingSpawner{}
			switch failure {
			case "stop":
				stopper.err = errors.New("stop refused")
			case "spawn":
				spawner.body = func() (coordinator.Spawned, error) {
					return coordinator.Spawned{}, errors.New("spawn refused")
				}
			case "wrong version":
				fresh.Hello.Build.Version = "still old"
			case "wrong protocol":
				fresh.Hello.Protocol++
			}
			announcer := &recordingAnnouncer{}
			l := newLauncher(t, coordinator.LauncherConfig{
				Dir: shortDir(t), Stopper: stopper, Spawner: spawner, Announcer: announcer,
				Client: &scriptedDiscoverer{replies: []reply{
					{sighting: old}, {err: coordinator.ErrNoCoordinator}, {sighting: fresh},
				}},
			})
			if _, err := l.Launch(context.Background()); err == nil {
				t.Fatal("takeover accepted a failed restart")
			}
			if failure == "stop" && spawner.spawns() != 0 {
				t.Fatal("spawned beside a coordinator whose stop failed")
			}
			if notices := announcer.all(); len(notices) != 0 {
				t.Errorf("failed takeover must not claim sessions ended: %+v", notices)
			}
		})
	}
}

func TestUpdateCanRecoverFromAProtocol65CoordinatorThatCannotStop(t *testing.T) {
	ctx, _ := logtest.New(t)
	installPath := applyPendingUpdate(t, "0.9.2", "0.9.3")
	probe := coordinator.NewLaunchProbe()
	updater := restartedWindow(installPath, "0.9.3", probe)
	if err := updater.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	dir := shortDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := coordinator.SocketPathIn(dir)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	// The protocol 65 response from the previous release's discovery encoder
	// has no builtAt. Send it over the real socket so peer identification and
	// the new client's decoder both take the production path.
	const response = `{"hello":{"build":{"version":"0.9.3","commit":"before"},"protocol":65,"wsAddress":"127.0.0.1:12345","wsToken":"test-token"}}` + "\n"
	served := make(chan struct{})
	go func() {
		defer close(served)
		for {
			conn, acceptErr := listener.AcceptUnix()
			if acceptErr != nil {
				return
			}
			_, _ = bufio.NewReader(conn).ReadString('\n')
			_, _ = io.WriteString(conn, response)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-served
	})
	stopper := &recordingStopper{err: syscall.EPERM}
	spawner := &countingSpawner{}
	announcer := &recordingAnnouncer{}
	launcher := newLauncher(t, coordinator.LauncherConfig{
		Dir: dir, Client: newRealClient(t, dir), Stopper: stopper, Spawner: spawner,
		Announcer: announcer, HoldOnStopFailure: true,
		Self: coordinator.ClientIdentity{
			Version: "0.9.3", Commit: "after", BuiltAt: "2026-12-04T02:00:00Z", Protocol: 66,
		},
	})
	launch, err := launcher.Launch(ctx)
	failure, ok := coordinator.AsLaunchFailure(err)
	if !ok || failure.Kind != coordinator.FailureUpdateRestartRequired || !errors.Is(err, syscall.EPERM) {
		t.Fatalf("launch error = %v, want restart recovery with the stop refusal", err)
	}
	if launch != (coordinator.Launch{}) || spawner.spawns() != 0 || len(announcer.all()) != 0 || stopper.count() != 1 {
		t.Fatal("the incompatible coordinator must stay outside the window, with no second daemon or session-loss notice")
	}
	if failure.BlockingBuild == nil || *failure.BlockingBuild != (coordinator.Build{Version: "0.9.3", Commit: "before"}) {
		t.Fatalf("blocking identity = %+v, want the protocol 65 daemon's build", failure.BlockingBuild)
	}
	if holdErr := updater.HoldForCoordinator(ctx, failure.BlockingBuild.Version); holdErr != nil {
		t.Fatal(holdErr)
	}
	for range 5 {
		if reconcileErr := updater.Reconcile(ctx); reconcileErr != nil {
			t.Fatal(reconcileErr)
		}
		if state := updater.State(ctx); !state.Pending || !state.HeldByOlderCoordinator {
			t.Fatalf("a blocked launch spent its rollback protection: %+v", state)
		}
	}
	journal := filepath.Join(filepath.Dir(installPath), "state", journalName)
	data, err := os.ReadFile(journal) //nolint:gosec // test install in t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		LaunchAttempts *int `json:"launchAttempts"`
	}
	if err := json.Unmarshal(data, &record); err != nil || record.LaunchAttempts == nil || *record.LaunchAttempts != 0 {
		t.Fatalf("the held journal must spend zero attempts, got %s, %v", data, err)
	}
	if err := updater.ReportHealthy(ctx); !errors.Is(err, update.ErrPairUnverifiable) {
		t.Fatalf("a blocked launch cannot make a health claim: %v", err)
	}
	assertJournalKept(t, installPath)
}

func TestAProtocolVersionMismatchIsRefusedReplacedAndSurfaced(t *testing.T) {
	dir := shortDir(t)
	old := coordinator.Sighting{
		PID: 777,
		Hello: coordinator.Hello{
			// The SAME build, so only the protocol can explain the refusal.
			Build:     coordinator.Build{Version: testVersion, Commit: testCommit},
			Protocol:  coordinator.ProtocolVersion + 1,
			WSAddress: "127.0.0.1:1",
			WSToken:   "old-token",
		},
	}
	fresh := coordinator.Sighting{Hello: coordinator.Hello{
		Build:     coordinator.Build{Version: testVersion, Commit: testCommit},
		Protocol:  coordinator.ProtocolVersion,
		WSAddress: testAddr,
		WSToken:   testToken,
	}}
	client := &scriptedDiscoverer{replies: []reply{
		{sighting: old},
		{err: coordinator.ErrNoCoordinator},
		{sighting: fresh},
	}}
	stopper := &recordingStopper{}
	announcer := &recordingAnnouncer{}
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:          dir,
		Client:       client,
		Spawner:      &countingSpawner{},
		Stopper:      stopper,
		Announcer:    announcer,
		ReadyTimeout: 2 * time.Second,
		PollInterval: 5 * time.Millisecond,
	})

	got, err := l.Launch(context.Background())
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if !got.Replaced {
		t.Error("Launch did not report that it replaced the coordinator")
	}
	if stopper.count() != 1 {
		t.Errorf("the old coordinator was stopped %d times, want 1", stopper.count())
	}
	notices := announcer.all()
	if len(notices) != 1 {
		t.Fatalf("%d notices surfaced, want 1", len(notices))
	}
	if !strings.Contains(notices[0].Message, "protocol") {
		t.Errorf("the notice does not name the protocol: %q", notices[0].Message)
	}
	if !strings.Contains(notices[0].Message, "may end") {
		t.Errorf("replacement notice claimed an outcome before recovery: %q", notices[0].Message)
	}
	if notices[0].RunningProtocol != coordinator.ProtocolVersion+1 {
		t.Errorf("notice running protocol = %d", notices[0].RunningProtocol)
	}
}

func TestAStopThatFailsIsReportedAndRaisesNoSecondDaemon(t *testing.T) {
	dir := shortDir(t)
	old := coordinator.Sighting{PID: 777, Hello: coordinator.Hello{
		Build:    coordinator.Build{Version: testVersion, Commit: testCommit},
		Protocol: coordinator.ProtocolVersion + 1,
	}}
	spawner := &countingSpawner{}
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:          dir,
		Client:       &scriptedDiscoverer{replies: []reply{{sighting: old}}},
		Spawner:      spawner,
		Stopper:      &recordingStopper{err: errors.New("no such process")},
		ReadyTimeout: time.Second,
		PollInterval: 5 * time.Millisecond,
	})

	_, err := l.Launch(context.Background())
	if err == nil {
		t.Fatal("Launch succeeded although the old coordinator could not be stopped")
	}
	if !strings.Contains(err.Error(), "no such process") {
		t.Errorf("the failure does not carry the cause: %v", err)
	}
	if spawner.spawns() != 0 {
		t.Errorf("%d daemons raised beside a coordinator that is still running", spawner.spawns())
	}
}

func TestAReplacementThatComesUpIncompatibleIsRefused(t *testing.T) {
	dir := shortDir(t)
	mismatched := coordinator.Sighting{Hello: coordinator.Hello{
		Build:    coordinator.Build{Version: testVersion, Commit: testCommit},
		Protocol: coordinator.ProtocolVersion + 1,
	}}
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir: dir,
		// Every answer speaks the wrong protocol: the replacement must
		// be refused rather than replaced again, forever.
		Client:       &scriptedDiscoverer{replies: []reply{{sighting: mismatched}}},
		Spawner:      &countingSpawner{},
		Stopper:      &recordingStopper{},
		ReadyTimeout: time.Second,
		PollInterval: 5 * time.Millisecond,
	})

	_, err := l.Launch(context.Background())
	if err == nil {
		t.Fatal("Launch accepted a replacement that is still incompatible")
	}
}

// --- 6. the spawned daemon inherits no launch override -------------------

func TestTheSpawnedDaemonDoesNotInheritTheWSAddressOverride(t *testing.T) {
	dir := shortDir(t)
	report := filepath.Join(t.TempDir(), "seen.txt")
	t.Setenv("NOCX_WS_ADDR", "0.0.0.0:9999")
	t.Setenv("NOCX_NO_SYSTEM_KEYSTORE", "1")
	t.Setenv(childReportEnv, report)
	spawner := realSpawner(t, dir)

	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:     dir,
		Client:  newRealClient(t, dir),
		Spawner: spawner,
		Stopper: &recordingStopper{},
	})
	if _, err := l.Launch(context.Background()); err != nil {
		t.Fatalf("Launch: %v", err)
	}

	seen, err := os.ReadFile(report) //nolint:gosec // a path this test made
	if err != nil {
		t.Fatalf("the spawned daemon wrote no report: %v", err)
	}
	if !strings.Contains(string(seen), `NOCX_WS_ADDR=""`) {
		t.Errorf("NOCX_WS_ADDR reached the daemon:\n%s", seen)
	}
	if !strings.Contains(string(seen), `NOCX_NO_SYSTEM_KEYSTORE=""`) {
		t.Errorf("NOCX_NO_SYSTEM_KEYSTORE reached the daemon:\n%s", seen)
	}
	// And nothing reached its argv either: a token must never be able to.
	if !strings.Contains(string(seen), `ARGS=""`) {
		t.Errorf("the daemon was spawned with arguments:\n%s", seen)
	}
	// Detached: setsid puts it in a session of its own, so its process
	// group is not ours and the window closing cannot take it down.
	if strings.Contains(string(seen), fmt.Sprintf("PGID=%d\n", syscall.Getpgrp())) {
		t.Errorf("the daemon shares this process group, so it is not detached:\n%s", seen)
	}
}

// --- the launcher never writes the token anywhere ------------------------

func TestTheLauncherLogsNoToken(t *testing.T) {
	dir := shortDir(t)
	handler := &capturingHandler{}
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir: dir,
		Client: &scriptedDiscoverer{replies: []reply{{sighting: coordinator.Sighting{
			Hello: coordinator.Hello{
				Build:     coordinator.Build{Version: testVersion, Commit: testCommit},
				Protocol:  coordinator.ProtocolVersion,
				WSAddress: testAddr,
				WSToken:   testToken,
			},
		}}}},
		Spawner: &countingSpawner{},
		Stopper: &recordingStopper{},
		Logger:  slog.New(handler),
	})
	if _, err := l.Launch(context.Background()); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	for _, line := range handler.all() {
		if strings.Contains(line, testToken) {
			t.Errorf("a log line carries the token: %s", line)
		}
	}
}

// --- configuration --------------------------------------------------------

func TestNewLauncherRefusesAnIncompleteConfiguration(t *testing.T) {
	base := func() coordinator.LauncherConfig {
		return coordinator.LauncherConfig{
			Dir:       "/tmp/nocx-run",
			Self:      selfIdentity(),
			Client:    &scriptedDiscoverer{},
			Spawner:   &countingSpawner{},
			Stopper:   &recordingStopper{},
			Announcer: &recordingAnnouncer{},
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
	}
	cases := map[string]func(*coordinator.LauncherConfig){
		"no directory":        func(c *coordinator.LauncherConfig) { c.Dir = "" },
		"relative directory":  func(c *coordinator.LauncherConfig) { c.Dir = "run" },
		"no client":           func(c *coordinator.LauncherConfig) { c.Client = nil },
		"no spawner":          func(c *coordinator.LauncherConfig) { c.Spawner = nil },
		"no stopper":          func(c *coordinator.LauncherConfig) { c.Stopper = nil },
		"no announcer":        func(c *coordinator.LauncherConfig) { c.Announcer = nil },
		"no logger":           func(c *coordinator.LauncherConfig) { c.Logger = nil },
		"no protocol version": func(c *coordinator.LauncherConfig) { c.Self.Protocol = 0 },
		"no build version":    func(c *coordinator.LauncherConfig) { c.Self.Version = "" },
	}
	for name, break_ := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base()
			break_(&cfg)
			if _, err := coordinator.NewLauncher(cfg); err == nil {
				t.Fatalf("NewLauncher accepted a configuration with %s", name)
			}
		})
	}
}

func TestARuntimeDirectoryThatCannotBeCreatedIsReported(t *testing.T) {
	// A regular file where the runtime directory must be: MkdirAll fails,
	// and the launcher has to say so rather than spawn into nowhere.
	base := t.TempDir()
	blocked := filepath.Join(base, "run")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	spawner := &countingSpawner{}
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:          blocked,
		Client:       &scriptedDiscoverer{},
		Spawner:      spawner,
		Stopper:      &recordingStopper{},
		ReadyTimeout: time.Second,
		PollInterval: 5 * time.Millisecond,
	})
	_, err := l.Launch(context.Background())
	if err == nil {
		t.Fatal("Launch succeeded with a file where the runtime directory belongs")
	}
	if !strings.Contains(err.Error(), blocked) {
		t.Errorf("the failure does not name the directory: %v", err)
	}
	if spawner.spawns() != 0 {
		t.Error("a daemon was spawned although the runtime directory was unusable")
	}
}

func TestASpawnerFailureIsReported(t *testing.T) {
	dir := shortDir(t)
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:    dir,
		Client: &scriptedDiscoverer{},
		Spawner: &countingSpawner{body: func() (coordinator.Spawned, error) {
			return coordinator.Spawned{}, errors.New("fork/exec: permission denied")
		}},
		Stopper:      &recordingStopper{},
		ReadyTimeout: time.Second,
		PollInterval: 5 * time.Millisecond,
	})
	_, err := l.Launch(context.Background())
	if err == nil {
		t.Fatal("Launch succeeded although the spawn failed")
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("the failure does not carry the cause: %v", err)
	}
}

func TestACancelledContextStopsTheWait(t *testing.T) {
	dir := shortDir(t)
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:          dir,
		Client:       &scriptedDiscoverer{},
		Spawner:      &countingSpawner{},
		Stopper:      &recordingStopper{},
		ReadyTimeout: time.Minute,
		PollInterval: 10 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	done := make(chan error, 1)
	go func() {
		_, err := l.Launch(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Launch reported success after its context was cancelled")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Launch ignored the cancelled context")
	}
}

func TestASpawnLockHeldByAnotherLauncherIsReported(t *testing.T) {
	// The loser of a spawn race waits for the winner, and the wait is
	// bounded: a launcher that crashed while holding the lock — or, as
	// here, one that holds it and never raises anything — must not keep
	// every later window blank forever.
	dir := shortDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lockPath := filepath.Join(dir, "spawn.lock")
	held, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // a path this test made
	if err != nil {
		t.Fatalf("open the lock: %v", err)
	}
	defer func() { _ = held.Close() }()
	if flockErr := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); flockErr != nil {
		t.Fatalf("hold the lock: %v", flockErr)
	}

	spawner := &countingSpawner{}
	l := newLauncher(t, coordinator.LauncherConfig{
		Dir:          dir,
		Client:       &scriptedDiscoverer{},
		Spawner:      spawner,
		Stopper:      &recordingStopper{},
		ReadyTimeout: 150 * time.Millisecond,
		PollInterval: 10 * time.Millisecond,
	})
	_, err = l.Launch(context.Background())
	if err == nil {
		t.Fatal("Launch succeeded although another launcher held the spawn lock")
	}
	if !strings.Contains(err.Error(), lockPath) {
		t.Errorf("the failure does not name the lock: %v", err)
	}
	if spawner.spawns() != 0 {
		t.Errorf("%d daemons raised without the spawn lock", spawner.spawns())
	}
}
