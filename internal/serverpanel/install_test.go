package serverpanel

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/shady2k/nocx/internal/update"
)

// The install surface, as the panel sees it: one at a time, and a build with no
// channel says so instead of starting a download that cannot work.

type blockingInstaller struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingInstaller) Install(ctx context.Context) (string, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return "1.2.3", nil
}

func TestComponentInstallIsOneAtATime(t *testing.T) {
	blocking := &blockingInstaller{started: make(chan struct{}), release: make(chan struct{})}
	install := &ComponentInstall{Installer: blocking}

	done := make(chan error, 1)
	go func() {
		_, err := install.Install(context.Background())
		done <- err
	}()
	<-blocking.started

	// The second request is refused, not queued and not started: a second
	// download would stage a directory that races the first for one version.
	if _, err := install.Install(context.Background()); !errors.Is(err, update.ErrInstallInProgress) {
		t.Fatalf("a concurrent install answered %v, want ErrInstallInProgress", err)
	}
	if !install.Installing() {
		t.Fatal("the running install is not reported as running")
	}

	close(blocking.release)
	if err := <-done; err != nil {
		t.Fatalf("the first install failed: %v", err)
	}
	// The refusal above was about the moment, not a latch: the next request runs.
	blocking.release = make(chan struct{})
	close(blocking.release)
	if _, err := install.Install(context.Background()); err != nil {
		t.Fatalf("the install after the first finished was refused: %v", err)
	}
}

func TestComponentInstallWithoutAnInstallerNamesTheMissingChannel(t *testing.T) {
	if _, err := (&ComponentInstall{}).Install(context.Background()); !errors.Is(err, ErrNoInstaller) {
		t.Fatalf("an install with no channel answered %v, want ErrNoInstaller", err)
	}
	if _, err := (*ComponentInstall)(nil).Install(context.Background()); !errors.Is(err, ErrNoInstaller) {
		t.Fatalf("a nil install answered %v, want ErrNoInstaller", err)
	}
}
