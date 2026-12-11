package app

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sync"

	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
)

// helperPruner reuses the install/uninstall admission barriers without
// touching live channels or changing the machine's consent.
type helperPruner struct {
	far      *farhelper.Registry
	reg      *helperRegistry
	over     *sshOverHelper
	probes   *helperProbes
	installs *consent.InstallStore
}

func (p helperPruner) PruneHelpers(ctx context.Context, route transport.HelperUninstallRoute, fingerprint, selected string) (int, int, error) {
	if err := p.reg.reserveHelperClose(fingerprint); err != nil {
		return 0, 0, err
	}
	defer p.reg.FinishHelpersFor(fingerprint)
	if _, err := p.far.FreezeFor(ctx, fingerprint); err != nil {
		return 0, 0, err
	}
	defer p.far.FinishFor(fingerprint, true)

	target, err := sshTargetFor(ctx, p.over.resolve.ResolveTarget, route.Host, route.Options...)
	if err != nil {
		return 0, 0, err
	}
	conn, err := p.over.openInstallFor(ctx, proto.OpenChannelParams{
		HostKeyFingerprint: fingerprint,
		Destination:        ssh.WireDestination(target),
		Kind:               proto.ChannelSFTP,
	})
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = conn.Close() }()
	home, err := conn.Home()
	if err != nil {
		return 0, 0, err
	}

	keep, err := p.currentInstall(fingerprint, home, selected)
	if err != nil {
		return 0, 0, err
	}
	fs := installFS{conn}
	info, err := fs.Lstat(keep)
	if err != nil {
		return 0, 0, fmt.Errorf("check current helper installation: %w", err)
	}

	if !info.IsDir() {
		return 0, 0, errors.New("current helper installation is not a directory")
	}

	retirement, closeLease := p.retirement(route.Host, target, fingerprint, false)
	defer closeLease()
	result, err := deploy.Prune(ctx, fs, home, path.Base(keep), &retirement, func(dir string) error {
		return p.installs.Remove(fingerprint, dir)
	})
	return result.Removed, result.Busy, err
}

// UninstallHelper removes the whole helper install tree from a host, and it
// cannot delete a generation a daemon executes from (D25, D14). The channel
// closer this handler runs first knows only THIS coordinator's sessions; the
// generation hold is what covers a daemon nobody here ever saw, so every
// generation that takes a hold is retired under it before a byte is removed,
// and a live one refuses the removal instead (deploy.ErrGenerationHeld).
//
// The probe lease that performs the retirement is acquired lazily, on the
// first generation that holds one: a tree of legacy generations needs no
// capability at all, and asking for one would start a daemon it does not need.
func (p helperPruner) UninstallHelper(ctx context.Context, host string, opts ...ssh.ConnectOption) (bool, error) {
	conn, err := p.over.HelperInstallConn(ctx, host, opts...)
	if err != nil {
		return false, fmt.Errorf("ssh: helper uninstall %s: %w", host, err)
	}
	defer func() { _ = conn.Close() }()
	fingerprint := hostKeyPinFromOptions(opts)
	target, err := sshTargetFor(ctx, p.over.resolve.ResolveTarget, host, opts...)
	if err != nil {
		return false, err
	}
	retirement, closeLease := p.retirement(host, target, fingerprint, true)
	defer closeLease()
	removed, err := ssh.UninstallHelperTree(ctx, conn, &retirement)
	if errors.Is(err, deploy.ErrGenerationHeld) {
		return false, fmt.Errorf("%w: %w", transport.ErrHelperRunning, err)
	}
	return removed, err
}

// retirement is the capability both removal paths share: a generation is held
// either by a session this machine's registry still numbers or by the
// exclusive lock its daemon holds on the host, and the second is the one that
// answers for a daemon belonging to somebody else.
//
// stopDaemons separates the two callers. Clean old must never end a daemon it
// finds busy — its answer is "busy" and the generation stays. The removal of
// the whole tree is the one action that may: it is about to delete the
// directory the daemon executes from, and a daemon that never owned a session
// would otherwise hold the generation's lock for its whole idle bound and make
// a healthy host answer "a helper is still running".
func (p helperPruner) retirement(host string, target ssh.DialTarget, fingerprint string, stopDaemons bool) (deploy.Retirement, func()) {
	held := make(map[string]bool)
	for _, carrier := range p.reg.helpersOn(fingerprint) {
		held[carrier.f.install.machine().Dir] = true
	}
	var (
		lease     *helperProbeLease
		leaseOnce sync.Once
		leaseErr  error
	)
	release := func() {
		if lease != nil {
			_ = lease.Close()
		}
	}
	retirement := deploy.Retirement{
		Held: func(dir string) bool { return held[dir] },
		RenameHeld: func(ctx context.Context, dir, tombstone string) (bool, error) {
			leaseOnce.Do(func() {
				lease, leaseErr = p.probes.acquireResolved(ctx, host, target, fingerprint)
			})
			if leaseErr != nil {
				return false, leaseErr
			}
			return lease.retireGeneration(ctx, dir, tombstone)
		},
	}
	if stopDaemons {
		retirement.Stop = func(ctx context.Context, dir string) error {
			return p.stopGeneration(ctx, target, fingerprint, dir)
		}
	}
	return retirement, release
}

// stopGeneration ends the daemon serving one generation, and returns
// errSessionsActive when it still holds sessions.
//
// It asks the daemon rather than the coordinator's registry, and that is the
// point: the generation may belong to another coordinator sharing this home,
// which this machine has no record of. A bridge to a generation whose binary is
// that generation's own starts one when nothing is serving, and that is
// acceptable here — the daemon asked to end is exactly the one this removal is
// about, and a generation nobody is serving is one the retirement takes
// straight away.
func (p helperPruner) stopGeneration(ctx context.Context, target ssh.DialTarget, fingerprint, dir string) error {
	generation, err := deploy.GenerationOf(dir)
	if err != nil {
		return err
	}
	dial := &farHelperDial{over: p.over, log: p.over.log}
	peer, err := dial.Dial(ctx, farhelper.Target{
		HostKeyFingerprint: fingerprint,
		Destination:        ssh.WireDestination(target),
	}, farhelper.Installed{Dir: dir, Generation: generation})
	if err != nil {
		return fmt.Errorf("reach the helper of %s: %w", dir, err)
	}
	stopErr := peer.StopDaemon(ctx)
	_ = peer.Close()
	if stopErr != nil {
		var refusal *helperclient.RefusalError
		if errors.As(stopErr, &refusal) && refusal.Code == proto.ErrCodeSessionsActive {
			return fmt.Errorf("%w: %s", errSessionsActive, dir)
		}
		return fmt.Errorf("stop the helper of %s: %w", dir, stopErr)
	}
	// The daemon agreed and is on its way out; the removal's own retirement
	// waits for the hold it is about to release (deploy.Retirement's settled
	// retry), because polling the endpoint here would START the daemon this
	// call just ended.
	return nil
}

// errSessionsActive names the refusal the removal reports: the daemon still
// holds work, and ending it is the person's decision (D14).
var errSessionsActive = errors.New("the helper still holds sessions")

func (p helperPruner) currentInstall(fingerprint, home, selected string) (string, error) {
	root := path.Join(home, ".nocx", deploy.HelperRootName)
	if !deploy.IsGenerationDir(selected) || path.Dir(selected) != root {
		return "", errors.New("selected helper does not belong to this account's install directory")
	}
	newest, ok := p.installs.LatestForRoot(fingerprint, root)
	if !ok || newest.Path != selected {
		return "", errors.New("current helper installation changed; refresh Remote footprint")
	}
	return newest.Path, nil
}
