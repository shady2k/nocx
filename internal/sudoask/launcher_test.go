package sudoask_test

import (
	"errors"
	"os"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/sudoask"
)

func TestLauncherReleasesOnlyTheAuthorizedArgumentsOnce(t *testing.T) {
	f := newFixture(t, nil)
	var authorized atomic.Bool
	ticket, err := f.b.Open(sudoask.Plan{
		Attempt: "attempt-1", Responder: "conn-A",
		Host: "local", Account: "alice", Command: "sudo printf '%s' 'a b'",
		Arguments: []string{"printf", "%s", "a b"},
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
