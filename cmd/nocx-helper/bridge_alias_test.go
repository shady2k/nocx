package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/storage/storagetest"
)

func TestServeExecutableForBridgeUsesCanonicalInstalledBinary(t *testing.T) {
	gen := strings.Repeat("a", 64)
	managedDir := filepath.Dir(deploy.InstalledPath("/home/u", deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}, gen))
	resolvedDir := filepath.Dir(deploy.InstalledPath("/mnt/home/u", deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}, gen))

	if got, want := serveExecutableForBridge(
		deploy.InstalledBridge(resolvedDir),
		deploy.InstalledBridge(managedDir),
	), deploy.InstalledBinary(managedDir); got != want {
		t.Fatalf("managed serveExecutableForBridge = %q, want %q", got, want)
	}

	tmpDir := "/tmp/custom-helper"
	if got, want := serveExecutableForBridge(
		filepath.Join(tmpDir, "nocx-ssh-bridge"),
		"nocx-ssh-bridge",
	), deploy.InstalledBinary(tmpDir); got != want {
		t.Fatalf("unmanaged serveExecutableForBridge = %q, want %q", got, want)
	}

	if !isBridgeAliasName("/foo/bar/nocx-ssh-bridge") || isBridgeAliasName("/foo/bar/nocx-helper") {
		t.Fatal("isBridgeAliasName did not distinguish nocx-ssh-bridge from nocx-helper")
	}
}

func TestBridgeAliasDispatchAndColdDaemonServeName(t *testing.T) {
	buildDir := t.TempDir()
	builtBin := filepath.Join(buildDir, "nocx-helper")
	build := exec.Command("go", "build", "-o", builtBin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/nocx-helper: %v\n%s", err, out)
	}
	contentHash, err := hashFile(builtBin)
	if err != nil {
		t.Fatal(err)
	}

	home := storagetest.SocketDir(t)
	bin := deploy.InstalledPath(home, deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}, contentHash)
	genDir := filepath.Dir(bin)
	if mkdirErr := os.MkdirAll(genDir, 0o700); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	payload, err := os.ReadFile(builtBin) // #nosec G304 — compiled test output
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(bin, payload, 0o700); writeErr != nil { // #nosec G306 -- test executable binary
		t.Fatal(writeErr)
	}
	bridge := deploy.InstalledBridge(genDir)
	if linkErr := os.Link(bin, bridge); linkErr != nil {
		t.Fatal(linkErr)
	}
	bridgeHash, err := hashFile(bridge)
	if err != nil {
		t.Fatal(err)
	}
	if bridgeHash != contentHash {
		t.Fatalf("bridge hash %q != binary hash %q", bridgeHash, contentHash)
	}

	var daemonPIDs []int
	t.Cleanup(func() { stopDaemonsByPID(daemonPIDs, bin+" "+endpoint.ServeCommand) })

	t.Run("invalid-args-exit-2", func(t *testing.T) {
		for _, args := range [][]string{
			nil,
			{"-h"},
			{"--licenses"},
			{"serve"},
			{"bridge"},
			{"deadbeef"},
			{strings.Repeat("a", 63)},
			{strings.Repeat("A", 64)},
			{strings.Repeat("g", 64)},
			{"serve", "--release-commit", "abc"},
			{"mcp", "--socket", "/tmp/s"},
			{"gen1", "gen2"},
			{""},
		} {
			cmd := exec.Command(bridge, args...) // #nosec G204 — compiled test binary
			cmd.Env = append(os.Environ(), "HOME="+home)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
				t.Fatalf("args %q exited %v, want exit code 2 (stderr=%q)", args, err, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("args %q polluted stdout: %q", args, stdout.String())
			}
			if !strings.Contains(stderr.String(), "usage: nocx-ssh-bridge <generation>") {
				t.Fatalf("args %q stderr = %q, want usage", args, stderr.String())
			}
		}
	})

	t.Run("unserved-valid-generation-exits-43", func(t *testing.T) {
		other := strings.Repeat("f", 64)
		if other == contentHash {
			other = strings.Repeat("e", 64)
		}
		cmd := exec.Command(bridge, other) // #nosec G204 — compiled test binary
		cmd.Env = append(os.Environ(), "HOME="+home)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != endpoint.ExitNoEndpoint {
			t.Fatalf("unserved generation exited %v, want exit %d (stderr=%q)", err, endpoint.ExitNoEndpoint, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("unserved generation polluted stdout: %q", stdout.String())
		}
	})

	t.Run("cold-daemon-starts-as-nocx-helper-and-holds-generation", func(t *testing.T) {
		lane := newBridgeLane(t, bridge, home, contentHash)
		t.Cleanup(func() {
			if lane.cmd.Process != nil {
				if procs, perr := testProcessTree(lane.cmd.Process.Pid); perr == nil {
					for _, p := range procs {
						if p.pid != lane.cmd.Process.Pid {
							daemonPIDs = append(daemonPIDs, p.pid)
						}
					}
				}
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		c, err := client.Dial(ctx, client.Config{
			Exec:        lane,
			Command:     bridge + " " + contentHash,
			ExpectHash:  contentHash,
			SentinelTTL: 10 * time.Second,
		})
		if err != nil {
			t.Fatalf("Dial via nocx-ssh-bridge: %v", err)
		}
		defer func() { _ = c.Close() }()

		var sessions proto.SessionsResult
		if callErr := c.Call(ctx, proto.ServiceSession, proto.OpSessions, proto.SessionsParams{}, &sessions); callErr != nil {
			t.Fatalf("OpSessions: %v", callErr)
		}

		if lane.cmd.Process == nil {
			t.Fatal("bridge process missing PID")
		}
		procs, err := testProcessTree(lane.cmd.Process.Pid)
		if err != nil {
			t.Fatalf("inspect test process tree: %v", err)
		}
		wantDaemonArgs := bin + " " + endpoint.ServeCommand
		wantBridgeArgs := bridge + " " + contentHash
		var hasDaemon, hasBridge bool
		for _, p := range procs {
			switch p.args {
			case wantDaemonArgs:
				hasDaemon = true
				daemonPIDs = append(daemonPIDs, p.pid)
			case wantBridgeArgs:
				hasBridge = true
			}
		}
		if !hasDaemon {
			t.Fatalf("cold daemon did not start as canonical %q; test processes:\n%s", wantDaemonArgs, formatTestProcesses(procs))
		}
		if !hasBridge {
			t.Fatalf("bridge process missing %q; test processes:\n%s", wantBridgeArgs, formatTestProcesses(procs))
		}

		// Verify generation_hold.go accepted the cold-started daemon under lock.
		tombstone := filepath.Join(filepath.Dir(genDir), ".retired-"+filepath.Base(genDir)+"-0123456789abcdef")
		retireCmd := exec.Command(bin, deploy.RetireCommand, genDir, tombstone) // #nosec G204 — compiled test binary
		retireCmd.Env = append(os.Environ(), "HOME="+home)
		retireErr := retireCmd.Run()
		var exitErr *exec.ExitError
		if !errors.As(retireErr, &exitErr) || exitErr.ExitCode() != deploy.RetireBusy {
			t.Fatalf("retire while held = %v, want exit %d (RetireBusy)", retireErr, deploy.RetireBusy)
		}
	})

	t.Run("legacy-bridge-subcommand-still-reuses-daemon", func(t *testing.T) {
		lane := newBridgeLane(t, bin, home, endpoint.BridgeCommand, contentHash)
		t.Cleanup(func() {
			if lane.cmd.Process != nil {
				if procs, perr := testProcessTree(lane.cmd.Process.Pid); perr == nil {
					for _, p := range procs {
						if p.pid != lane.cmd.Process.Pid {
							daemonPIDs = append(daemonPIDs, p.pid)
						}
					}
				}
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		c, err := client.Dial(ctx, client.Config{
			Exec:        lane,
			Command:     bin + " " + endpoint.BridgeCommand + " " + contentHash,
			ExpectHash:  contentHash,
			SentinelTTL: 10 * time.Second,
		})
		if err != nil {
			t.Fatalf("Dial via legacy `nocx-helper bridge`: %v", err)
		}
		_ = c.Close()
	})
}

type bridgeLane struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.Reader
	stderr   io.Reader
	done     chan struct{}
	waitOnce sync.Once
	waitCode int
	waitErr  error
}

func newBridgeLane(t *testing.T, bin, home string, args ...string) *bridgeLane {
	t.Helper()
	cmd := exec.Command(bin, args...) // #nosec G204 — compiled test binary
	cmd.Env = append(os.Environ(), "HOME="+home)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	l := &bridgeLane{cmd: cmd, stdin: in, stdout: out, stderr: errPipe, done: make(chan struct{})}
	t.Cleanup(func() {
		if l.cmd.Process != nil {
			_ = l.cmd.Process.Kill()
			_, _ = l.Wait()
		}
	})
	return l
}

func (l *bridgeLane) Stdin() io.WriteCloser { return l.stdin }
func (l *bridgeLane) Stdout() io.Reader     { return l.stdout }
func (l *bridgeLane) Stderr() io.Reader     { return l.stderr }
func (l *bridgeLane) Start(string) error    { return l.cmd.Start() }
func (l *bridgeLane) Wait() (int, error) {
	l.waitOnce.Do(func() {
		err := l.cmd.Wait()
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			l.waitCode, l.waitErr = ee.ExitCode(), nil
		case err != nil:
			l.waitCode, l.waitErr = -1, err
		default:
			l.waitCode, l.waitErr = 0, nil
		}
		close(l.done)
	})
	return l.waitCode, l.waitErr
}
func (l *bridgeLane) Done() <-chan struct{} { return make(chan struct{}) }
func (l *bridgeLane) LostErr() error        { return nil }
func (l *bridgeLane) Close() error {
	_ = l.stdin.Close()
	if l.cmd.Process != nil {
		return l.cmd.Process.Kill()
	}
	return nil
}

type testProcess struct {
	pid  int
	args string
}

// testProcessTree returns rootPID and its descendants using numeric pid/ppid
// listing first, then querying args only for those test-owned PIDs so argv of
// unrelated processes on the host is never inspected or logged.
func testProcessTree(rootPID int) ([]testProcess, error) {
	out, err := exec.Command("ps", "-ax", "-o", "pid=,ppid=").Output()
	if err != nil {
		return nil, err
	}
	children := make(map[int][]int)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, perr := strconv.Atoi(fields[0])
		ppid, rerr := strconv.Atoi(fields[1])
		if perr != nil || rerr != nil || pid <= 0 {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}

	var tree []testProcess
	seen := map[int]bool{rootPID: true}
	queue := []int{rootPID}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		argsOut, aerr := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "args=").Output() // #nosec G204 — numeric PID from local process tree
		if aerr == nil {
			if args := strings.TrimSpace(string(argsOut)); args != "" {
				tree = append(tree, testProcess{pid: pid, args: args})
			}
		}
		for _, child := range children[pid] {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	return tree, nil
}

func formatTestProcesses(procs []testProcess) string {
	var b strings.Builder
	for _, p := range procs {
		b.WriteString(strconv.Itoa(p.pid))
		b.WriteByte(' ')
		b.WriteString(p.args)
		b.WriteByte('\n')
	}
	return b.String()
}

func stopDaemonsByPID(pids []int, wantArgs string) {
	seen := make(map[int]bool, len(pids))
	var active []int
	for _, pid := range pids {
		if pid <= 0 || seen[pid] {
			continue
		}
		seen[pid] = true
		out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "args=").Output() // #nosec G204 — numeric PID spawned by this test
		if err != nil || strings.TrimSpace(string(out)) != wantArgs {
			continue
		}
		if proc, ferr := os.FindProcess(pid); ferr == nil {
			_ = proc.Signal(syscall.SIGTERM)
			active = append(active, pid)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(active) > 0 && time.Now().Before(deadline) {
		var remaining []int
		for _, pid := range active {
			out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "args=").Output() // #nosec G204 — numeric PID spawned by this test
			if err == nil && strings.TrimSpace(string(out)) == wantArgs {
				remaining = append(remaining, pid)
			}
		}
		active = remaining
		if len(active) > 0 {
			time.Sleep(25 * time.Millisecond)
		}
	}
}
