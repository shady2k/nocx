package shellintegration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
)

const reasonRemoteCurrent = "remote-current"

// EnsureInstalledRemote publishes the integration bundle through an injected
// filesystem carrier. The composition root owns adapting SSH/SFTP to FS, so
// this package remains usable by the helper without linking an SSH client.
func (s *Impl) EnsureInstalledRemote(_ context.Context, fs FS, remoteHome string) error {
	if remoteHome == "" {
		return fmt.Errorf("shellintegration: remote home directory is empty")
	}
	return s.publishRemote(fs, remoteHome, "remote bundle published")
}

// UninstallRemote removes the committed integration bundle through an injected
// filesystem carrier. Only manifest-owned, unmodified files are removed;
// ~/.nocx and the launch carrier remain in place.
func (s *Impl) UninstallRemote(_ context.Context, fs FS, remoteHome string) (removed, conflicts []string, err error) {
	if remoteHome == "" {
		return nil, nil, fmt.Errorf("shellintegration: remote home directory is empty")
	}

	root := path.Join(remoteHome, dirName)
	res, err := NewPublisher(s.log, fs, root).Uninstall()
	if err != nil {
		return nil, nil, fmt.Errorf("shellintegration: remote uninstall: %w", err)
	}
	s.log.Info("shellintegration: remote bundle uninstalled",
		"root", root, "removed", res.Removed, "conflicts", res.Conflicts)
	return res.Removed, res.Conflicts, nil
}

// EnsureInstalledOverPipe publishes the bundle through the same FS seam as
// EnsureInstalledRemote. The caller adapts its already-open auxiliary channel
// to FS at the composition root.
func (s *Impl) EnsureInstalledOverPipe(_ context.Context, fs FS, remoteHome string) error {
	if remoteHome == "" {
		return fmt.Errorf("shellintegration: remote home directory is empty")
	}
	return s.publishRemote(fs, remoteHome, "remote bundle published over the multiplex master")
}

func (s *Impl) publishRemote(fs FS, remoteHome, event string) error {
	root := path.Join(remoteHome, dirName)
	publisher := NewPublisher(s.log, fs, root)
	res, err := publisher.publishBundle(launchBundle(s.agentNames()), (*Publisher).publishWithRemoteCheck)
	if err != nil {
		s.log.Info("remote bundle publish refused",
			"root", root, "error", err)
		return fmt.Errorf("shellintegration: remote publish: %w", err)
	}
	// Retirement is separate from manifest activation: an inert target cannot
	// create a mixed generation, and failure does not invalidate a committed
	// bundle. A fresh bounded attempt gives this fixed-size cleanup its own
	// deadline rather than inheriting time spent publishing the bundle.
	if res.Reason != reasonRemoteCurrent {
		if err := publisher.attempt().retireLegacyScripts(res.Generation); err != nil {
			return fmt.Errorf("shellintegration: retire legacy remote loader: %w", err)
		}
	}
	s.log.Info(event,
		"root", root, "version", res.Version, "generation", res.Generation,
		"published", res.Published, "reason", res.Reason)
	return nil
}

func (p *Publisher) publishWithRemoteCheck(bundle Bundle) (PublishResult, error) {
	if res, current := p.currentRemoteBundle(bundle); current {
		return res, nil
	}
	return p.publish(bundle)
}

// currentRemoteBundle recognizes an installed generation that needs neither
// publication nor cleanup. Every observation comes from this open's remote
// filesystem, so a change of connection, generation or on-disk state cannot
// reuse an earlier result. Any uncertainty goes through the locked publisher.
func (p *Publisher) currentRemoteBundle(bundle Bundle) (PublishResult, bool) {
	root, err := p.fs.Lstat(p.root)
	if err != nil || !root.IsDir() || root.Mode().Perm() != 0o700 {
		return PublishResult{}, false
	}

	// Use the root listing for the child types and legacy targets. Each
	// entry has lstat semantics, so checking it here also avoids following
	// symlinks into the staging directory or the carrier.
	children, err := p.fs.ReadDir(p.root)
	if err != nil {
		return PublishResult{}, false
	}
	var carrier fs.FileInfo
	var staging, generations bool
	for _, child := range children {
		name := child.Name()
		if _, legacy := scripts[name]; legacy || name == lockName {
			return PublishResult{}, false
		}
		switch name {
		case launchName:
			carrier = child
		case tmpName:
			staging = child.IsDir()
		case integrationDir:
			generations = child.IsDir()
		}
	}

	if !staging || !generations || carrier == nil || !carrier.Mode().IsRegular() || carrier.Mode().Perm() != 0o700 {
		return PublishResult{}, false
	}
	payload, hasCarrier := bundle.file(launchName)
	if !hasCarrier || carrier.Size() != int64(len(payload.Data)) {
		return PublishResult{}, false
	}
	carrierBytes, err := p.fs.ReadFile(p.join(launchName))
	if err != nil || !bytes.Equal(carrierBytes, payload.Data) {
		return PublishResult{}, false
	}

	tmp, err := p.fs.ReadDir(p.join(tmpName))
	if err != nil || len(tmp) != 0 {
		return PublishResult{}, false
	}
	entries, err := p.fs.ReadDir(p.join(integrationDir))
	if err != nil || len(entries) > 2 {
		return PublishResult{}, false
	}
	for _, entry := range entries {
		if entry.Name() == bundle.generation() && entry.IsDir() {
			// Read the activation pointer last. The launcher still proves
			// the hashes and modes of the active generation before sourcing it.
			installed, _, err := p.checkInstalled(bundle)
			if err == nil && installed.Reason == reasonAlreadyInstalled {
				// A writer may have arrived since we listed the root.
				if _, err := p.fs.Lstat(p.join(lockName)); !errors.Is(err, fs.ErrNotExist) {
					return PublishResult{}, false
				}
				installed.Reason = reasonRemoteCurrent
				return installed, true
			}
			break
		}
	}
	return PublishResult{}, false
}

// GetRemoteHome asks the remote host where the account's home is, through an
// injected seam. The composition root adapts a transport to that seam without
// exposing its concrete type here.
//
// The QUESTION is this function's and the COMMANDS are internal/remoteprobe's:
// the probe is one fixed command and the fallback is another, both spelled
// there, so this package neither composes shell text nor depends on which
// transport runs it.
func (s *Impl) GetRemoteHome(home RemoteHome) (string, error) {
	dir, err := home.Home()
	if err != nil {
		return "", fmt.Errorf("shellintegration: get remote home: %w", err)
	}
	if dir == "" {
		return "", fmt.Errorf("shellintegration: could not determine remote home")
	}
	return dir, nil
}
