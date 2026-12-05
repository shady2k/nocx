package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == crashReceiverCommand {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestServeCrashReportSurvivesPeerRotation(t *testing.T) {
	for _, tt := range []struct{ mode, cause string }{
		{"panic", "panic: intentional helper crash"},
		{"quit", "SIGQUIT: quit"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			home := t.TempDir()
			cmd, release, _ := startCrashFixture(t, home, tt.mode)
			pid := cmd.Process.Pid
			rotateServeLogInPeer(t, home)
			if tt.mode == "quit" {
				if err := cmd.Process.Signal(syscall.SIGQUIT); err != nil {
					t.Fatal(err)
				}
			} else {
				release()
			}
			waitForRuntimeExit(t, cmd)
			path := crashLogPath(home)
			waittest.WaitFor(t, "the receiver to publish the crash report", func() bool {
				_, err := os.Stat(path)
				return err == nil
			})
			assertPrivateLog(t, path)
			out := readServeLog(t, path)
			for _, want := range []string{
				fmt.Sprintf("nocx-helper crash pid=%d generation=gen-fixture\n", pid),
				tt.cause,
				"goroutine ",
				"TestServeCrashFixture",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("crash report is missing %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestServeLogPreservesAnOldHelpersPanicAfterRotation(t *testing.T) {
	home := t.TempDir()
	cmd, release, _ := startCrashFixture(t, home, "legacy")
	rotateServeLogInPeer(t, home)
	release()
	waitForRuntimeExit(t, cmd)
	out := readServeLog(t, filepath.Join(filepath.Dir(ServeLogPath(home)), legacyLogName))
	for _, want := range []string{"old helper wrote after rotation", "panic: intentional helper crash", "goroutine "} {
		if !strings.Contains(out, want) {
			t.Fatalf("legacy archive is missing %q", want)
		}
	}
}

func TestServeCrashReceiverDoesNotHangAnExitingHelper(t *testing.T) {
	for _, mode := range []string{"stalled", "dead"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			cmd, release, receiverPID := startCrashFixture(t, home, mode)
			if mode == "stalled" {
				// After a crash this stopped reader is an orphan. The test
				// owns the exact PID and releases it even on failure.
				t.Cleanup(func() { _ = syscall.Kill(receiverPID, syscall.SIGKILL) })
			}
			release()
			waitForRuntimeExit(t, cmd)
		})
	}
}

func TestServeCrashReceiverStopsWithTheHelper(t *testing.T) {
	for _, mode := range []string{"normal", "stalled-shutdown"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			cmd, release, _ := startCrashFixture(t, home, mode)
			release()
			if err := cmd.Wait(); err != nil {
				t.Fatalf("normal helper shutdown: %v", err)
			}
			if _, err := os.Stat(crashLogPath(home)); !os.IsNotExist(err) {
				t.Fatalf("a normal helper shutdown created a crash report: %v", err)
			}
		})
	}
}

func TestServeCrashReceiverDrainsAndBoundsTheReport(t *testing.T) {
	home := t.TempDir()
	_, file := openServeLog(home, "gen")
	if file == nil {
		t.Fatal("no log file opened")
	}
	defer func() { _ = file.Close() }()
	path := crashLogPath(home)
	in := strings.NewReader("start of crash\n" + strings.Repeat("x", 3*maxCrashReportBytes))
	if err := receiveCrashReport(in, path, "41", "gen"); err != nil {
		t.Fatal(err)
	}
	if in.Len() != 0 {
		t.Fatalf("the report reader left %d bytes in the stream", in.Len())
	}
	out := readServeLog(t, path)
	if len(out) != maxCrashReportBytes ||
		!strings.HasPrefix(out, "nocx-helper crash pid=41 generation=gen\nstart of crash\n") ||
		!strings.HasSuffix(out, crashTruncation) {
		t.Fatalf("report size = %d, expected a bounded report with its header and truncation marker", len(out))
	}

	// Refuse the fixed temporary path without touching the last report.
	tmp := path + ".tmp"
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp+"/blocking-file", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], crashReceiverCommand, path, "42", "next") //nolint:gosec // test binary itself
	cmd.Stdin = strings.NewReader("new crash report")
	stderr, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(stderr, []byte("level=WARN")) {
		t.Fatalf("receiver failure: %v, output %q", err, stderr)
	}
	if got := readServeLog(t, path); got != out {
		t.Fatal("a failed replacement changed the previous report")
	}
}

func TestServeCrashReceiverStartupFailureWarns(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	ctx := nocxlog.WithLogger(t.Context(), nocxlog.NewSlogAdapter(logger))
	home := t.TempDir()
	if receiver := startCrashReceiver(ctx, home+"/missing-helper", home, "gen"); receiver != nil {
		receiver.stop(ctx)
		t.Fatal("started the receiver with an unavailable executable")
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "stderr only") {
		t.Fatalf("unavailable receiver was not reported: %q", got)
	}
}

func TestServeCrashFixture(t *testing.T) {
	home := os.Getenv("NOCX_CRASH_FIXTURE_DIR")
	if home == "" {
		return
	}
	mode := os.Getenv("NOCX_CRASH_FIXTURE_MODE")
	if mode == "rotate" {
		appendOversizedServeLog(t, ServeLogPath(home), "rotated by peer\n")
		_, file := openServeLog(home, "peer")
		if file == nil {
			t.Fatal("peer could not open the shared log")
		}
		defer func() { _ = file.Close() }()
		return
	}
	if mode == "legacy" {
		startLegacyCrashFixture(t, home)
		return
	}

	_, file := openServeLog(home, "gen-fixture")
	if file == nil {
		t.Fatal("helper could not open the shared log")
	}
	defer func() { _ = file.Close() }()
	ctx := t.Context()
	receiver := startCrashReceiver(ctx, os.Args[0], home, "gen-fixture")
	if receiver == nil {
		t.Fatal("helper could not start its crash receiver")
	}
	switch mode {
	case "stalled", "stalled-shutdown":
		if err := receiver.process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
	case "dead":
		if err := receiver.process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-receiver.done
	}
	crashFixtureReady(t, receiver.process.Pid)
	switch mode {
	case "normal", "stalled-shutdown":
		receiver.stop(ctx)
		select {
		case <-receiver.done:
			// Wait completed and reaped the child.
		case <-time.After(5 * time.Second):
			t.Fatal("helper shutdown left its crash receiver running")
		}
	case "stalled":
		panic("intentional helper crash " + strings.Repeat("x", 2*maxCrashReportBytes))
	default:
		panic("intentional helper crash")
	}
}

func startLegacyCrashFixture(t *testing.T, home string) {
	t.Helper()
	path := ServeLogPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // temporary test log
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	if err := debug.SetCrashOutput(fd, debug.CrashOptions{}); err != nil {
		t.Fatal(err)
	}
	crashFixtureReady(t, 0)
	if _, err := fd.WriteString("old helper wrote after rotation\n"); err != nil {
		t.Fatal(err)
	}
	panic("intentional helper crash")
}

func crashFixtureReady(t *testing.T, receiverPID int) {
	t.Helper()
	if _, err := fmt.Fprintln(os.Stdout, receiverPID); err != nil {
		t.Fatal(err)
	}
	// The subprocess has no signal handler for SIGQUIT. Its parent can
	// trigger a panic by writing here or leave it blocked and signal it.
	var gate [1]byte
	if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil {
		t.Fatal(err)
	}
}

func newCrashFixture(t *testing.T, home, mode string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServeCrashFixture$") //nolint:gosec // test binary itself
	cmd.Env = append(os.Environ(), "NOCX_CRASH_FIXTURE_DIR="+home, "NOCX_CRASH_FIXTURE_MODE="+mode,
		"NOCX_LOG_LEVEL=info", "GOTRACEBACK=single")
	return cmd
}

func startCrashFixture(t *testing.T, home, mode string) (*exec.Cmd, func(), int) {
	t.Helper()
	cmd := newCrashFixture(t, home, mode)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if startErr := cmd.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	ready, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("helper did not register crash output: %v", err)
	}
	receiverPID, err := strconv.Atoi(strings.TrimSpace(ready))
	if err != nil {
		t.Fatalf("invalid receiver PID %q: %v", ready, err)
	}
	release := func() {
		t.Helper()
		if _, err := io.WriteString(in, "x"); err != nil {
			t.Fatal(err)
		}
	}
	return cmd, release, receiverPID
}

func rotateServeLogInPeer(t *testing.T, home string) {
	t.Helper()
	path := ServeLogPath(home)
	before := assertPrivateLog(t, path)
	if out, err := newCrashFixture(t, home, "rotate").CombinedOutput(); err != nil {
		t.Fatalf("peer rotation: %v\n%s", err, out)
	}
	assertTrimmedServeLog(t, path, "rotated by peer\n")
	if os.SameFile(before, assertPrivateLog(t, path)) {
		t.Fatal("the peer did not replace the log inode")
	}
}

func waitForRuntimeExit(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("helper did not exit through the Go runtime: %v", err)
	}
}
