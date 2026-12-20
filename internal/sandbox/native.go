//go:build linux || darwin

// Package sandbox exercises the native launch boundary against disposable
// fixtures. It does not authorize user-selected paths or production sessions.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Runner accepts a trusted probe directory with four distinct child directories.
// Only work, home and tmp are writable. The caller owns their lifetime.
type Runner interface {
	Run(ctx context.Context, root, script string, args ...string) error
}

type native struct{ launcher string }

func Native() Runner { return native{launcher: launcherPath} }

func (n native) Run(ctx context.Context, root, script string, args ...string) error {
	if !filepath.IsAbs(root) || root == "/" || filepath.Clean(root) != root {
		return errors.New("sandbox: invalid probe directory")
	}
	for _, name := range []string{"home", "tmp", "work", "input"} {
		path := filepath.Join(root, name)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved != path {
			return errors.New("sandbox: missing or aliased fixture")
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			return errors.New("sandbox: invalid fixture")
		}
	}
	argv := append(platformArgs(root), "/bin/sh", "-c", script, "sh")
	cmd := exec.CommandContext(ctx, n.launcher, append(argv, args...)...)
	cmd.Dir = filepath.Join(root, "work")
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "LANG=C",
		"HOME=" + filepath.Join(root, "home"),
		"TMPDIR=" + filepath.Join(root, "tmp"),
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("native sandbox probe: %w", err)
	}
	return nil
}
