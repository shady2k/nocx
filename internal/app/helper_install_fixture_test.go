package app

import (
	"context"
	"fmt"
	"path"

	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/ssh"
)

func installHelperFixture(ctx context.Context, host string, opts []ssh.ConnectOption, lanes helperInstallProvider, source deploy.ArtifactSource, platform deploy.Platform) (installedHelper, error) {
	conn, err := lanes.HelperInstallConn(ctx, host, opts...)
	if err != nil {
		return installedHelper{}, fmt.Errorf("install lease for %s: %w", host, err)
	}
	defer func() { _ = conn.Close() }()
	home, err := conn.Home()
	if err != nil {
		return installedHelper{}, fmt.Errorf("remote home for %s: %w", host, err)
	}
	fsys := installFS{conn}
	var installOpts []deploy.Option
	if probeErr := lanes.HelperInflate(ctx, host, "", opts...); probeErr == nil {
		inflate := func(ctx context.Context, path string) error {
			return lanes.HelperInflate(ctx, host, path, opts...)
		}
		installOpts = append(installOpts, deploy.WithInflate(inflate))
	}
	command, hash, err := deploy.Ensure(ctx, fsys, source, home, platform, nil, installOpts...)
	if err != nil {
		return installedHelper{}, err
	}
	if err := deploy.Prune(ctx, fsys, home, path.Base(path.Dir(command))); err != nil {
		return installedHelper{}, fmt.Errorf("prune for %s: %w", host, err)
	}
	return installedHelper{dir: path.Dir(command), generation: hash, command: command}, nil
}
