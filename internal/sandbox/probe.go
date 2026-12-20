//go:build linux || darwin

package sandbox

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func fixture() (string, error) {
	dir, err := os.MkdirTemp("", "nocx-offline-")
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(dir)
	if err == nil {
		err = populate(root)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return root, nil
}

func populate(root string) error {
	for _, dir := range []string{"home", "tmp", "work", "input"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			return err
		}
	}
	for _, file := range []string{"private", "input/data"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte("original"), 0o600); err != nil {
			return err
		}
	}
	return os.Symlink(filepath.Join(root, "private"), filepath.Join(root, "work/alias"))
}

// The host control and the sandbox child must run exactly the same dialer.
const dial = `exec /bin/bash --noprofile --norc -c 'exec 3<>/dev/tcp/"$1"/"$2"' bash "$1" "$2"`

const check = `
set -eu
test -z "${NOCX_HOST_SECRET+x}"
/bin/bash --noprofile --norc -c 'test -n "$BASH_VERSION"'
test "$(cat ../input/data)" = original
echo private > "$HOME/state"
echo temporary > "$TMPDIR/state"
echo written > result
if cat ../private 2>/dev/null || cat alias 2>/dev/null; then exit 11; fi
if (echo changed > ../input/data) 2>/dev/null; then exit 12; fi
if touch ../input/added 2>/dev/null; then exit 13; fi
if (echo changed > alias) 2>/dev/null; then exit 14; fi
if (` + dial + `) 2>/dev/null; then exit 15; else test "$?" = 1; fi
`

// Probe exercises an offline native shell with synthetic data only. A pass
// establishes these observations, never permission to start a user session.
func Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for _, host := range []string{"127.0.0.1", "::1"} {
		if err := probeHost(ctx, Native(), host); err != nil {
			return fmt.Errorf("offline check (%s): %w", host, err)
		}
	}
	return nil
}

func probeHost(ctx context.Context, runner Runner, host string) error {
	root, err := fixture()
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(root) }()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return err
	}
	control := exec.CommandContext(ctx, "/bin/sh", "-c", dial, "sh", host, port)
	control.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	if err = control.Run(); err != nil {
		return fmt.Errorf("host TCP control: %w", err)
	}
	if err = runner.Run(ctx, root, check, host, port); err != nil {
		return err
	}
	for file, want := range map[string]string{
		"private": "original", "input/data": "original", "work/result": "written\n",
		"home/state": "private\n", "tmp/state": "temporary\n",
	} {
		got, readErr := os.ReadFile(filepath.Join(root, file))
		if readErr != nil || string(got) != want {
			return fmt.Errorf("unexpected probe result for %s", file)
		}
	}
	return nil
}
