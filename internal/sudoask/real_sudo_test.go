package sudoask_test

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/sudoask"
)

// The tests below drive the SYSTEM sudo, not a model of it (AGENTS.md: contracts
// are taken from the real thing). They need an account that is allowed to sudo
// with a password, so they are opt-in and meant for a disposable box:
//
//	NOCX_SUDOASK_REAL_SUDO=1 NOCX_SUDOASK_PW_FILE=/path/to/0600-file go test -run RealSudo
//
// Set NOCX_SUDOASK_REAL_HELPER to the absolute path of a built nocx-helper
// to test its production askpass entry point in place of the test executable.
//
// The password is read from a file and never put in an environment variable,
// because sudo's child inherits the environment and a leak check against a
// secret the harness itself handed over would prove nothing.
func realSudoPassword(t *testing.T) string {
	t.Helper()
	if os.Getenv("NOCX_SUDOASK_REAL_SUDO") != "1" {
		t.Skip("set NOCX_SUDOASK_REAL_SUDO=1 and NOCX_SUDOASK_PW_FILE to run against the system sudo")
	}
	raw, err := os.ReadFile(os.Getenv("NOCX_SUDOASK_PW_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

func newRealSudoFixture(t *testing.T) *fixture {
	t.Helper()
	if exe := os.Getenv("NOCX_SUDOASK_REAL_HELPER"); exe != "" {
		return newFixtureWithExecutable(t, nil, exe)
	}
	return newFixture(t, nil)
}

type sudoRun struct {
	out      string
	exitCode int
}

// runSudo starts `sudo -A -k id -u` with the ticket's entry point as the askpass
// and an environment that holds no secret.
func runSudo(t *testing.T, tk *sudoask.Ticket) sudoRun {
	t.Helper()
	cmd := exec.Command("sudo", "-A", "-k", "id", "-u")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "SUDO_ASKPASS=" + tk.AskpassPath, "LANG=C"}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return sudoRun{out.String(), code}
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("sudo did not finish")
		return sudoRun{}
	}
}

// answer plays the renderer: for each card it presents, the next scripted reply.
// A nil secret with submit=false is Cancel.
type reply struct {
	submit bool
	secret string
}

func answer(t *testing.T, f *fixture, replies ...reply) (ids <-chan string) {
	t.Helper()
	seen := make(chan string, 16)
	go func() {
		for _, r := range replies {
			p := <-f.rec.prompts
			seen <- p.RequestID
			_ = f.b.Resolve(p.RequestID, "conn-A", r.submit, []byte(r.secret))
		}
	}()
	return seen
}

func TestRealSudoRightPassword(t *testing.T) {
	pw := realSudoPassword(t)
	f := newRealSudoFixture(t)
	tk := f.open(t)
	ids := answer(t, f, reply{true, pw})
	r := runSudo(t, tk)
	if r.exitCode != 0 || strings.TrimSpace(r.out) != "0" {
		t.Fatalf("sudo: exit %d, output %q", r.exitCode, r.out)
	}
	<-ids
	got := tk.Close()
	if got.Prompts != 1 || got.Delivered != 1 {
		t.Fatalf("outcome %+v", got)
	}
	assertNoLeak(t, f, pw, r.out)
	assertDirEmpty(t, f.dir)
}

func TestRealSudoWrongPasswordIsANewCardEachTryThenFails(t *testing.T) {
	pw := realSudoPassword(t)
	f := newRealSudoFixture(t)
	tk := f.open(t)
	ids := answer(t, f, reply{true, "wrong-1"}, reply{true, "wrong-2"}, reply{true, "wrong-3"})
	r := runSudo(t, tk)
	if r.exitCode == 0 {
		t.Fatalf("a wrong password must not succeed: %q", r.out)
	}
	distinct := map[string]bool{}
	for i := 0; i < 3; i++ {
		distinct[<-ids] = true
	}
	if len(distinct) != 3 {
		t.Fatalf("each real retry must be a new request: %v", distinct)
	}
	if got := tk.Close(); got.Prompts != 3 || got.Delivered != 3 {
		t.Fatalf("outcome %+v", got)
	}
	assertNoLeak(t, f, pw, r.out)
}

func TestRealSudoWrongThenRight(t *testing.T) {
	pw := realSudoPassword(t)
	f := newRealSudoFixture(t)
	tk := f.open(t)
	answer(t, f, reply{true, "wrong-1"}, reply{true, pw})
	r := runSudo(t, tk)
	if r.exitCode != 0 || !strings.HasSuffix(strings.TrimSpace(r.out), "0") {
		t.Fatalf("sudo: exit %d, output %q", r.exitCode, r.out)
	}
	if got := tk.Close(); got.Prompts != 2 || got.Delivered != 2 {
		t.Fatalf("outcome %+v", got)
	}
	assertNoLeak(t, f, pw, r.out)
}

func TestRealSudoCancelEndsSudoWithoutAPassword(t *testing.T) {
	pw := realSudoPassword(t)
	f := newRealSudoFixture(t)
	tk := f.open(t)
	answer(t, f, reply{false, ""})
	start := time.Now()
	r := runSudo(t, tk)
	if r.exitCode == 0 {
		t.Fatalf("a cancelled sudo must not succeed: %q", r.out)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("cancel took %v: sudo was left waiting", time.Since(start))
	}
	if got := tk.Outcome(); got.Reason != sudoask.ReasonCancelled || got.Delivered != 0 || got.Prompts != 1 {
		t.Fatalf("outcome %+v", got)
	}
	assertNoLeak(t, f, pw, r.out)
	assertDirEmpty(t, f.dir)
}

func TestRealSudoStopWhileTheCardIsUp(t *testing.T) {
	pw := realSudoPassword(t)
	f := newRealSudoFixture(t)
	tk := f.open(t)
	go func() {
		p := <-f.rec.prompts
		revoked := f.b.Revoke("attempt-1", sudoask.ReasonStopped)
		// The person types after Stop landed: the answer reaches nobody.
		_ = f.b.Resolve(p.RequestID, "conn-A", true, []byte(pw))
		if len(revoked) != 1 || revoked[0].SecretReleased {
			t.Errorf("revoke: %+v", revoked)
		}
	}()
	r := runSudo(t, tk)
	if r.exitCode == 0 {
		t.Fatalf("a stopped sudo must not succeed: %q", r.out)
	}
	if got := tk.Outcome(); got.Reason != sudoask.ReasonStopped || got.Delivered != 0 {
		t.Fatalf("outcome %+v", got)
	}
	assertNoLeak(t, f, pw, r.out)
}

func TestRealSudoSuppressedStderrStillAsks(t *testing.T) {
	pw := realSudoPassword(t)
	f := newRealSudoFixture(t)
	tk := f.open(t)
	answer(t, f, reply{true, pw})
	cmd := exec.Command("sh", "-c", "sudo -A -k id -u 2>/dev/null | sort | head -1")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "SUDO_ASKPASS=" + tk.AskpassPath, "LANG=C"}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "0" {
		t.Fatalf("pipeline: %q, %v", out, err)
	}
	if got := tk.Close(); got.Delivered != 1 {
		t.Fatalf("outcome %+v", got)
	}
	assertNoLeak(t, f, pw, string(out))
}

// assertNoLeak is the leak interval for everything this process can observe:
// what sudo printed, what the presenter was told, and the ticket directory.
func assertNoLeak(t *testing.T, f *fixture, pw, sudoOutput string) {
	t.Helper()
	for _, guarded := range []string{"wrong-1", "wrong-2", "wrong-3", pw} {
		if strings.Contains(sudoOutput, guarded) {
			t.Fatalf("a password reached sudo's output")
		}
		if strings.Contains(f.rec.log(), guarded) {
			t.Fatalf("a password reached the presenter")
		}
	}
}
