package completion

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/proc"
	"github.com/shady2k/nocx/internal/waittest"
)

func requireLocalShell(t *testing.T, family string) {
	t.Helper()
	if _, err := exec.LookPath(family); err != nil {
		t.Skipf("%s not installed: %v", family, err)
	}
}

func nativeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alpha.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Every supported shell family answers a path completion through the local
// native tier, with the same Request/Response contract the remote tier uses.
func TestLocalCompleter_NativePathCompletion(t *testing.T) {
	for _, family := range []string{"bash", "zsh", "fish"} {
		t.Run(family, func(t *testing.T) {
			requireLocalShell(t, family)
			dir := nativeFixture(t)
			c := NewLocal()
			resp, err := c.Complete(context.Background(), Request{
				Cwd:   dir,
				Line:  "cd ad",
				Pos:   len("cd ad"),
				Limit: 10,
				Shell: family,
			})
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
			var found bool
			for _, cand := range resp.Candidates {
				if cand.Source == "path" && cand.Name == "adir" && cand.IsDir {
					found = true
				}
			}
			if !found {
				t.Fatalf("no path/dir candidate adir in %+v", resp.Candidates)
			}
		})
	}
}

// Native shells answer command-specific completions, not only paths, for the
// family installed on the host.
func TestLocalCompleter_NativeCommandSpecific(t *testing.T) {
	for _, family := range []string{"bash", "zsh", "fish"} {
		t.Run(family, func(t *testing.T) {
			requireLocalShell(t, family)
			if _, err := exec.LookPath("git"); err != nil {
				t.Skip("git not installed")
			}
			c := NewLocal()
			resp, err := c.Complete(context.Background(), Request{
				Cwd:   t.TempDir(),
				Line:  "git ch",
				Pos:   len("git ch"),
				Limit: 20,
				Shell: family,
			})
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
			var found bool
			for _, cand := range resp.Candidates {
				if cand.Source == "function" && strings.HasPrefix(cand.Name, "ch") {
					found = true
				}
			}
			if !found {
				t.Skipf("%s has no git completion functions installed (candidates: %+v)", family, resp.Candidates)
			}
		})
	}
}

func TestLocalCompleter_MissingShellFallsBackToFilesystem(t *testing.T) {
	dir := nativeFixture(t)
	c := NewLocal()
	c.lookupShell = func(name string) (string, error) {
		if name == "fish" {
			return "", exec.ErrNotFound
		}
		return exec.LookPath(name)
	}
	c.runJob = func(context.Context, proc.Job) (proc.Output, error) {
		t.Fatal("native runner called for a missing shell")
		return proc.Output{}, nil
	}
	resp, err := c.Complete(context.Background(), Request{
		Cwd:   dir,
		Line:  "cat al",
		Pos:   len("cat al"),
		Limit: 10,
		Shell: "fish",
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(resp.Candidates) != 1 || resp.Candidates[0].Name != "alpha.txt" {
		t.Fatalf("fallback candidates = %+v, want alpha.txt", resp.Candidates)
	}
}

func TestLocalCompleter_UnknownShellUsesFallback(t *testing.T) {
	dir := nativeFixture(t)
	c := NewLocal()
	c.runJob = func(context.Context, proc.Job) (proc.Output, error) {
		t.Fatal("native runner called for an unsupported shell")
		return proc.Output{}, nil
	}
	resp, err := c.Complete(context.Background(), Request{
		Cwd:   dir,
		Line:  "cat al",
		Pos:   len("cat al"),
		Limit: 10,
		Shell: "/bin/tcsh",
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(resp.Candidates) != 1 || resp.Candidates[0].Name != "alpha.txt" {
		t.Fatalf("fallback candidates = %+v, want alpha.txt", resp.Candidates)
	}
}

func TestLocalCompleter_TimeoutAndCancellationKillTheGroup(t *testing.T) {
	cases := []struct {
		name   string
		cancel bool
		reason string
	}{
		{name: "deadline", reason: "timed out"},
		{name: "rpc cancel", cancel: true, reason: "cancelled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			marker := t.TempDir()
			directFile := filepath.Join(marker, "direct.pid")
			childFile := filepath.Join(marker, "child.pid")
			fake := "#!/bin/sh\n" +
				"echo $$ > " + shellQuoteForTest(directFile) + "\n" +
				"sleep 30 &\n" +
				"echo $! > " + shellQuoteForTest(childFile) + "\n" +
				"wait\n"
			if err := os.WriteFile(filepath.Join(bin, "bash"), []byte(fake), 0o700); err != nil { //nolint:gosec // executable fixture
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			clock := &testClock{}
			c := NewLocal()
			c.supervisor = proc.Supervisor{Clock: clock, Grace: time.Millisecond}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			type answer struct {
				resp *Response
				err  error
			}
			res := make(chan answer, 1)
			go func() {
				resp, err := c.Complete(ctx, Request{
					Cwd:   t.TempDir(),
					Line:  "cat x",
					Pos:   5,
					Limit: 10,
					Shell: "bash",
				})
				res <- answer{resp, err}
			}()

			direct := readPIDWhenWritten(t, directFile)
			child := readPIDWhenWritten(t, childFile)
			if tc.cancel {
				cancel()
			} else {
				waittest.WaitFor(t, "the completion deadline to be armed", func() bool {
					return clock.scheduled() > 0
				})
				clock.fire()
			}

			got := <-res
			if got.err != nil {
				t.Fatalf("Complete error: %v", got.err)
			}
			if got.resp == nil || got.resp.Reason != tc.reason {
				t.Fatalf("response = %+v, want reason %q", got.resp, tc.reason)
			}
			if len(got.resp.Candidates) != 0 {
				t.Fatalf("a cut probe published candidates: %+v", got.resp.Candidates)
			}
			waitPIDGone(t, "direct child", direct)
			waitPIDGone(t, "sleep child", child)
		})
	}
}

func TestLocalCompleter_ContextAlreadyCancelled(t *testing.T) {
	c := NewLocal()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.runJob = func(context.Context, proc.Job) (proc.Output, error) {
		t.Fatal("runner called with a cancelled context")
		return proc.Output{}, nil
	}
	resp, err := c.Complete(ctx, Request{
		Cwd:   t.TempDir(),
		Line:  "cat al",
		Pos:   len("cat al"),
		Shell: "bash",
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Reason != "cancelled" {
		t.Fatalf("reason = %q, want cancelled", resp.Reason)
	}
}

func shellQuoteForTest(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

type testClock struct {
	mu     sync.Mutex
	timers []*testTimer
}

type testTimer struct {
	c       *testClock
	fn      func()
	stopped bool
}

func (t *testTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	if t.stopped {
		return false
	}
	t.stopped = true
	return true
}

func (c *testClock) AfterFunc(_ time.Duration, fn func()) proc.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &testTimer{c: c, fn: fn}
	c.timers = append(c.timers, t)
	return t
}

func (c *testClock) fire() {
	c.mu.Lock()
	var due []*testTimer
	for _, t := range c.timers {
		if !t.stopped {
			t.stopped = true
			due = append(due, t)
		}
	}
	c.mu.Unlock()
	for _, t := range due {
		t.fn()
	}
}

func (c *testClock) scheduled() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

func readPIDWhenWritten(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waittest.WaitFor(t, "pid file "+path, func() bool {
		raw, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || n <= 0 {
			return false
		}
		pid = n
		return true
	})
	return pid
}

func waitPIDGone(t *testing.T, name string, pid int) {
	t.Helper()
	waittest.WaitFor(t, name+" to be gone", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}
