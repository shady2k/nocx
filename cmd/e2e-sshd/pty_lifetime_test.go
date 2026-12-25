package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/waittest"
	gossh "golang.org/x/crypto/ssh"
)

func TestChannelCloseEndsForegroundJobWithoutClosingConnection(t *testing.T) {
	addr, hostKey, signer := startFixture(t)
	client := dial(t, addr, hostKey, signer)
	sess, sessionErr := client.NewSession()
	if sessionErr != nil {
		t.Fatal(sessionErr)
	}
	t.Cleanup(func() { _ = sess.Close() })
	stdin, stdinErr := sess.StdinPipe()
	if stdinErr != nil {
		t.Fatal(stdinErr)
	}
	stdout, stdoutErr := sess.StdoutPipe()
	if stdoutErr != nil {
		t.Fatal(stdoutErr)
	}
	if err := sess.RequestPty("xterm", 24, 80, gossh.TerminalModes{}); err != nil {
		t.Fatal(err)
	}
	if err := sess.Start("exec bash --noprofile --norc -i"); err != nil {
		t.Fatal(err)
	}
	// The split marker cannot be mistaken for the PTY's echo of our input.
	if _, err := io.WriteString(stdin, `sh -c 'echo NOCXJOB=""$$; exec sleep 100000'`+"\n"); err != nil {
		t.Fatal(err)
	}
	observed := make(chan int, 1)
	go func() {
		scan := bufio.NewScanner(stdout)
		for scan.Scan() {
			if _, text, ok := strings.Cut(scan.Text(), "NOCXJOB="); ok {
				pid, err := strconv.Atoi(text)
				if err != nil {
					continue
				}
				observed <- pid
				_, _ = io.Copy(io.Discard, stdout)
				return
			}
		}
		close(observed)
	}()
	var pid int
	select {
	case pid = <-observed:
		if pid <= 0 {
			t.Fatal("no foreground job PID in terminal output")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("foreground job did not start")
	}
	jobExited := false
	t.Cleanup(func() {
		if !jobExited {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	if err := stdin.Close(); err != nil {
		t.Fatalf("half-close input: %v", err)
	}
	// A reply to another request on this channel proves the server processed
	// the preceding EOF. EOF alone must not hang up a terminal.
	size := gossh.Marshal(struct{ Cols, Rows, Width, Height uint32 }{Cols: 90, Rows: 24})
	if ok, err := sess.SendRequest("window-change", true, size); !ok || err != nil {
		t.Fatalf("window-change after input EOF: accepted=%v err=%v", ok, err)
	}
	if foregroundJobExited(t, pid) {
		t.Fatal("foreground job ended after only input EOF")
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("close session channel: %v", err)
	}
	waittest.WaitFor(t, "the remote foreground job to exit", func() bool {
		return foregroundJobExited(t, pid)
	})
	jobExited = true
	sibling, err := client.NewSession()
	if err != nil {
		t.Fatalf("closing the shell also closed its SSH connection: %v", err)
	}
	_ = sibling.Close()
}

func foregroundJobExited(t *testing.T, pid int) bool {
	t.Helper()
	if err := syscall.Kill(pid, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return true
		}
		t.Fatalf("checking remote job %d: %v", pid, err)
	}
	if runtime.GOOS != "linux" {
		return false
	}
	// An exited job may still have a PID if the runner doesn't reap orphans.
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	exited, err := foregroundStatExited(stat, err)
	if err != nil {
		t.Fatalf("reading the state of remote job %d: %v", pid, err)
	}
	return exited
}

func foregroundStatExited(stat []byte, err error) (bool, error) {
	// Linux reports ENOENT if the job was reaped before open and can
	// report ESRCH if it was reaped between open and read.
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	text := string(stat)
	return strings.HasPrefix(text[strings.LastIndexByte(text, ')')+1:], " Z "), nil
}

func TestForegroundStatExited(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stat    string
		readErr error
		exited  bool
		wantErr error
	}{
		{"running", "42 (job) R 1", nil, false, nil},
		{"zombie", "42 (job) Z 1", nil, true, nil},
		{"reaped before open", "", syscall.ENOENT, true, nil},
		{"reaped during read", "", syscall.ESRCH, true, nil},
		{"permission denied", "", syscall.EACCES, false, syscall.EACCES},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.readErr != nil {
				err = &os.PathError{Op: "read", Path: "/proc/42/stat", Err: tc.readErr}
			}
			got, err := foregroundStatExited([]byte(tc.stat), err)
			if got != tc.exited || !errors.Is(err, tc.wantErr) {
				t.Fatalf("exited=%v err=%v; want %v, %v", got, err, tc.exited, tc.wantErr)
			}
		})
	}
}
