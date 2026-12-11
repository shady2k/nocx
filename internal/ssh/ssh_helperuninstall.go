package ssh

// The helper-uninstall capability (remote-helper design D25): the way back
// out of an installed helper. It is the removal half of the same lease the
// installer uses — the write-capable SFTP stream — and it removes the WHOLE
// ~/.nocx/helper tree: every version and any directory an interrupted install
// left incomplete, which is exactly the kind a user cannot otherwise get rid
// of. Nothing else under the home is touched (the shell bundle's files belong
// to the publisher).
//
// D25's ordering is the CALLER's contract, stated here because the whole
// point of the rule is that no helper may be running out of a directory
// being deleted: the composition root closes every live helper channel on
// the machine BEFORE this capability runs.
//
// # It removes; it does not dial, since nocx-50w7p.3
//
// The function takes a lease rather than a host and options. A dial here was
// the coordinator opening its own ssh connection, which the owner's invariant
// ends (plan §1-§3): the lease is handed in by the caller that acquired it
// from this machine's helper, so the two halves of one capability are one
// path and not two.

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path"

	"github.com/shady2k/nocx/internal/helper/deploy"
)

// helperUninstallFS adapts a HelperInstallConn to the deploy package's
// RemoteFS seam: the same shape, with each package's own File type name.
// Create is the one method whose return type differs; the rest pass
// through, and Uninstall never reaches Create in practice.
type helperUninstallFS struct{ conn HelperInstallConn }

func (a helperUninstallFS) Lstat(p string) (iofs.FileInfo, error) { return a.conn.Lstat(p) }
func (a helperUninstallFS) Mkdir(p string, m os.FileMode) error   { return a.conn.Mkdir(p, m) }

func (a helperUninstallFS) Create(p string, m os.FileMode) (deploy.File, error) {
	f, err := a.conn.Create(p, m)
	if err != nil {
		return nil, err
	}
	return uninstallFile{f}, nil
}

func (a helperUninstallFS) SyncDir(p string) error                    { return a.conn.SyncDir(p) }
func (a helperUninstallFS) Rename(s, d string) error                  { return a.conn.Rename(s, d) }
func (a helperUninstallFS) Remove(p string) error                     { return a.conn.Remove(p) }
func (a helperUninstallFS) ReadDir(p string) ([]iofs.FileInfo, error) { return a.conn.ReadDir(p) }
func (a helperUninstallFS) ReadFile(p string) ([]byte, error)         { return a.conn.ReadFile(p) }
func (a helperUninstallFS) Chmod(p string, m os.FileMode) error       { return a.conn.Chmod(p, m) }
func (a helperUninstallFS) Sync(p string) error                       { return a.conn.Sync(p) }

// uninstallFile promotes the lease's File (io.Writer + Sync + Close) to
// deploy.File.
type uninstallFile struct{ File }

var _ deploy.File = uninstallFile{}

// UninstallHelperTree removes the helper install tree over an already-acquired
// lease (remote-helper design D25): the whole ~/.nocx/helper tree, including
// directories left incomplete by interrupted installs. removed reports whether
// a helper tree existed at all: a host with nothing installed uninstalls
// cleanly — a no-op that succeeds — so a user clicking remove twice never sees
// a failure.
//
// The caller closes its own live helper channels BEFORE calling (D25), and that
// is half the rule rather than the whole of it: it knows only the sessions of
// THIS coordinator, while a daemon belonging to another one sharing the same
// $HOME is executing from a directory this call is about to delete. The
// retirement the caller hands in is the other half — every generation a daemon
// can execute is retired under the exclusive kernel lock that daemon holds, so
// a live generation makes the removal REFUSE (deploy.ErrGenerationHeld) instead
// of taking the directory its sessions need to reconnect.
func UninstallHelperTree(ctx context.Context, conn HelperInstallConn, retirement *deploy.Retirement) (removed bool, err error) {
	home, err := conn.Home()
	if err != nil {
		return false, fmt.Errorf("ssh: helper uninstall: remote home: %w", err)
	}
	root := path.Join(home, ".nocx", deploy.HelperRootName)
	if _, err := conn.Lstat(root); err != nil {
		if errors.Is(err, iofs.ErrNotExist) {
			return false, nil // nothing installed — a clean no-op
		}
		return false, fmt.Errorf("ssh: helper uninstall: %w", err)
	}
	if _, err := deploy.Uninstall(ctx, helperUninstallFS{conn}, home, retirement); err != nil {
		return false, fmt.Errorf("ssh: helper uninstall: %w", err)
	}
	return true, nil
}
