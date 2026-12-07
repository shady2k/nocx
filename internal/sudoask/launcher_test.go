package sudoask_test

import (
	"errors"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/sudoask"
)

func TestUnclaimedLauncherExpiresAndRevokesItsTicket(t *testing.T) {
	f := newFixture(t, nil)
	expired := make(chan struct{})
	ticket, err := f.b.Open(sudoask.Plan{
		Attempt: "attempt-expiring", Responder: "conn-A",
		Arguments:         []string{"id"},
		AuthorizeLaunch:   func(int, <-chan struct{}) bool { return true },
		LaunchDeadline:    time.Now(),
		OnLaunchAbandoned: func() { close(expired) },
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-expired:
	case <-time.After(5 * time.Second):
		t.Fatal("the unclaimed launcher did not expire")
	}
	select {
	case <-ticket.Done():
	default:
		t.Fatal("the expiry callback ran before revocation")
	}
	if got := ticket.Outcome(); got.Reason != sudoask.ReasonExpired || got.Delivered != 0 {
		t.Fatalf("outcome = %+v, want an expired ticket that released nothing", got)
	}
	assertDirEmpty(t, f.dir)
}

func TestDisconnectRetiresAnUnclaimedLauncher(t *testing.T) {
	f := newFixture(t, nil)
	abandoned := make(chan struct{})
	_, err := f.b.Open(sudoask.Plan{
		Attempt: "attempt-disconnect", Responder: "conn-A",
		Arguments:         []string{"id"},
		AuthorizeLaunch:   func(int, <-chan struct{}) bool { return true },
		OnLaunchAbandoned: func() { close(abandoned) },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.b.RevokeResponder("conn-A", sudoask.ReasonDisconnected)
	select {
	case <-abandoned:
	case <-time.After(5 * time.Second):
		t.Fatal("disconnect did not report the abandoned launcher")
	}
	assertDirEmpty(t, f.dir)
}

func TestLauncherReleasesOnlyTheAuthorizedArgumentsOnce(t *testing.T) {
	f := newFixture(t, nil)
	var authorized atomic.Bool
	ticket, err := f.b.Open(sudoask.Plan{
		Attempt: "attempt-1", Responder: "conn-A",
		Host: "local", Account: "alice", Command: "sudo printf '%s' 'a b'",
		Arguments:      []string{"printf", "%s", "a b"},
		LaunchDeadline: time.Now().Add(time.Minute),
		AuthorizeLaunch: func(pid int, _ <-chan struct{}) bool {
			return pid == os.Getpid() && authorized.Load()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	launch := func() ([]string, error) {
		return sudoask.LaunchArguments(t.Context(), ticket.LaunchPath, coordinator.SystemPeerCredentials{}, coordinator.SelfUID())
	}
	if _, launchErr := launch(); !errors.Is(launchErr, sudoask.ErrRefused) {
		t.Fatalf("unauthorized launch: %v", launchErr)
	}
	authorized.Store(true)
	arguments, err := launch()
	if err != nil || !reflect.DeepEqual(arguments, []string{"printf", "%s", "a b"}) {
		t.Fatalf("authorized arguments: %q, %v", arguments, err)
	}
	if _, err := launch(); !errors.Is(err, sudoask.ErrRefused) {
		t.Fatalf("second launch: %v", err)
	}
	ticket.Close()
	assertDirEmpty(t, f.dir)
}
