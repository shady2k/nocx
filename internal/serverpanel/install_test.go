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

func (b *blockingInstaller) Install(_ context.Context, _ func(InstallProgress)) (string, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return "1.2.3", nil
}

func TestComponentInstallIsOneAtATime(t *testing.T) {
	blocking := &blockingInstaller{started: make(chan struct{}), release: make(chan struct{})}
	install := &ComponentInstall{Installer: blocking}

	done := make(chan error, 1)
	go func() {
		_, err := install.Install(context.Background(), nil)
		done <- err
	}()
	<-blocking.started

	// The second request is refused, not queued and not started: a second
	// download would stage a directory that races the first for one version.
	if _, err := install.Install(context.Background(), nil); !errors.Is(err, update.ErrInstallInProgress) {
		t.Fatalf("a concurrent install answered %v, want ErrInstallInProgress", err)
	}

	close(blocking.release)
	if err := <-done; err != nil {
		t.Fatalf("the first install failed: %v", err)
	}
	// The refusal above was about the moment, not a latch: the next request runs.
	blocking.release = make(chan struct{})
	close(blocking.release)
	if _, err := install.Install(context.Background(), nil); err != nil {
		t.Fatalf("the install after the first finished was refused: %v", err)
	}
}

// The progress callback belongs to the REQUEST, so the serialising wrapper
// must hand it to the installer untouched: a wrapper that swallowed it would
// leave the panel with a bar that never moves and no error to explain it.
type reportingInstaller struct{ frames []InstallProgress }

func (r *reportingInstaller) Install(_ context.Context, progress func(InstallProgress)) (string, error) {
	for _, f := range r.frames {
		if progress != nil {
			progress(f)
		}
	}
	return "1.2.3", nil
}

func TestComponentInstallForwardsTheRequestsProgress(t *testing.T) {
	frames := []InstallProgress{
		{Phase: ProgressPhaseDownloading, Done: 0, Total: 10},
		{Phase: ProgressPhaseVerifying, Done: 10, Total: 10},
	}
	install := &ComponentInstall{Installer: &reportingInstaller{frames: frames}}

	var got []InstallProgress
	if _, err := install.Install(context.Background(), func(p InstallProgress) { got = append(got, p) }); err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(got) != len(frames) {
		t.Fatalf("forwarded %d reports, want %d", len(got), len(frames))
	}
	for i := range frames {
		if got[i] != frames[i] {
			t.Fatalf("report %d is %+v, want %+v", i, got[i], frames[i])
		}
	}
}

func TestComponentInstallWithoutAnInstallerNamesTheMissingChannel(t *testing.T) {
	if _, err := (&ComponentInstall{}).Install(context.Background(), nil); !errors.Is(err, ErrNoInstaller) {
		t.Fatalf("an install with no channel answered %v, want ErrNoInstaller", err)
	}
	if _, err := (*ComponentInstall)(nil).Install(context.Background(), nil); !errors.Is(err, ErrNoInstaller) {
		t.Fatalf("a nil install answered %v, want ErrNoInstaller", err)
	}
}
