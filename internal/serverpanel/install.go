package serverpanel

// The install the panel offers when there is nothing to launch.
//
// # One install at a time, and never two answers to "is it installing"
//
// Two downloads would stage two directories and race for one version
// directory; the loser's bytes are verified work thrown away, and the winner's
// activation could be superseded by a second rename a moment later. So a second
// request while one is running is refused with update.ErrInstallInProgress
// rather than started — idempotent by refusal, not by luck.
//
// # The install belongs to the tab that asked for it
//
// The context comes from the request that started it, so closing the tab (or
// the session, or the window) cancels the download and removes the staging
// directory. A download that outlived its tab would be work nobody asked for
// any more, and the person's answer would arrive in a panel that no longer
// exists.

import (
	"context"
	"sync"

	"github.com/shady2k/nocx/internal/update"
)

// InstallProgress is one report of an install in flight: the phase, and the
// bytes that phase has behind it. It is internal/update's own type because that
// package is the one measuring — a second shape here would be two answers to
// "how far", and the notification that carries it to the panel would have to
// choose which one to trust.
type InstallProgress = update.InstallProgress

// The phase names, re-exported for the same reason: the transport speaks this
// package's vocabulary and not the installer's internals.
type InstallProgressPhase = update.InstallPhase

const (
	// ProgressPhaseDownloading is bytes arriving.
	ProgressPhaseDownloading = update.PhaseDownloading
	// ProgressPhaseVerifying is the checks over the bytes that arrived.
	ProgressPhaseVerifying = update.PhaseVerifying
)

// Installer is what the panel needs from a component install: the version it
// activated, or why it could not. internal/update.ComponentInstaller is the
// production implementation; a test answers without a network.
//
// The progress callback is the request's, not the installer's: one install runs
// at a time and the panel that asked owns the numbers (see the file header on
// why a second request is refused rather than queued).
type Installer interface {
	Install(ctx context.Context, progress func(InstallProgress)) (version string, err error)
}

// ComponentInstall serialises installs for one application process.
type ComponentInstall struct {
	Installer Installer

	mu       sync.Mutex
	inFlight bool
}

// ErrNoInstaller is the refusal of a build that has no delivery channel at all
// (ALX-3202): the panel offers no download, so nothing can ask for one.
var ErrNoInstaller = update.ErrNoComponentChannel

// Install runs one install, or refuses while another is running.
func (c *ComponentInstall) Install(ctx context.Context, progress func(InstallProgress)) (string, error) {
	if c == nil || c.Installer == nil {
		return "", ErrNoInstaller
	}
	c.mu.Lock()
	if c.inFlight {
		c.mu.Unlock()
		return "", update.ErrInstallInProgress
	}
	c.inFlight = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.inFlight = false
		c.mu.Unlock()
	}()
	return c.Installer.Install(ctx, progress)
}
