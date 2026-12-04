//go:build !windows

package assistant

// The pager prefix is only worth anything if it is worth something in a real
// shell on a real terminal — where git decides to page — so this asserts the
// PREMISE it is built on (ALX-2867, nocx-lavcs):
//
//   - the command the model writes reaches the pager on a tty (the control),
//   - the command run_command.go hands the renderer does not (the change).
//
// Without the control the second half would pass on a machine where git never
// pages, which proves nothing. The pager is a stand-in script rather than
// `less`: what is being asserted is whether git INVOKES it, and a pager that
// read the terminal would make the test depend on a keypress nobody sends.

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/creack/pty"
)

// pagerWait is how long one command may take before the test calls it hung.
// It is not a timing assumption: `git diff` of one line finishes in
// milliseconds, and the pager stand-in exits by itself, so this bound is only
// ever reached by a pager that is waiting for a keypress.
const pagerWait = 30 * time.Second

func TestTheAgentGitCommandDoesNotReachAPager(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is not on PATH: %v", err)
	}
	env := pagerTestEnv(t)

	repo := t.TempDir()
	gitIn(t, env, repo, gitPath, "init", "-q")
	gitIn(t, env, repo, gitPath, "config", "user.email", "test@example.com")
	gitIn(t, env, repo, gitPath, "config", "user.name", "test")
	writePagerTestFile(t, filepath.Join(repo, "tracked"), "one\n")
	gitIn(t, env, repo, gitPath, "add", "tracked")
	gitIn(t, env, repo, gitPath, "commit", "-qm", "one")
	writePagerTestFile(t, filepath.Join(repo, "tracked"), "two\n")

	sentinel := filepath.Join(t.TempDir(), "pager-ran")
	pager := filepath.Join(t.TempDir(), "pager.sh")
	writePagerTestFile(t, pager, "#!/bin/sh\ntouch '"+sentinel+"'\ncat > /dev/null\n")
	if err := os.Chmod(pager, 0o700); err != nil { //nolint:gosec // executable fixture: git runs it as the pager
		t.Fatalf("chmod %s: %v", pager, err)
	}
	modelCommand := "git -c core.pager=" + pager + " diff"

	// THE CONTROL: the command as the model wrote it does reach the pager
	// here. If it does not, this machine cannot tell the two commands apart
	// and the assertion below would be vacuous.
	runInARealShell(t, env, repo, modelCommand)
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("git did not reach a pager for %q on a terminal (%v) — the control failed, so the test below would prove nothing", modelCommand, err)
	}
	if err := os.Remove(sentinel); err != nil {
		t.Fatalf("remove %s: %v", sentinel, err)
	}

	// THE CHANGE: the command the agent's run submits does not.
	agentCommand := runCommandForRenderer(parseCanonicalInvocation(modelCommand), modelCommand)
	if agentCommand == modelCommand {
		t.Fatalf("%q was not neutralised at all", modelCommand)
	}
	runInARealShell(t, env, repo, agentCommand)
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatalf("%q still reached the pager: an agent command waits for a keypress nobody sends", agentCommand)
	}
}

// pagerTestEnv isolates git from the developer's own configuration: the
// stand's global and system config are the machine's, and a `core.pager` set
// there would decide this test instead of the code.
func pagerTestEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	return append(os.Environ(),
		"HOME="+home,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"TERM=dumb",
	)
}

func gitIn(t *testing.T, env []string, dir, gitPath string, args ...string) {
	t.Helper()
	cmd := exec.Command(gitPath, args...)
	cmd.Dir = dir
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writePagerTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// runInARealShell runs one command line the way the pane does: a shell whose
// stdout is a TERMINAL, which is the only place git decides to page.
func runInARealShell(t *testing.T, env []string, dir, command string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	term, err := pty.Start(cmd)
	if err != nil {
		t.Fatalf("start %q on a terminal: %v", command, err)
	}
	defer func() { _ = term.Close() }()

	done := make(chan error, 1)
	go func() {
		_, _ = io.Copy(io.Discard, term)
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%q: %v", command, err)
		}
	case <-time.After(pagerWait):
		_ = cmd.Process.Kill()
		t.Fatalf("%q did not finish in %s — something in it is waiting for input", command, pagerWait)
	}
}
