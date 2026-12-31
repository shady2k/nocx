package shellintegration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestZshPromptSurvivesInterruptedCwdWrite(t *testing.T) {
	shell := startupShellFor(t, ShellZsh)
	withEtcFixture(t)
	home := startupFixtureHome(t, ShellZsh)
	publishCarrierInto(t, home)
	writeFixtureFile(t, filepath.Join(home, ".zlogin"), "HOST=fixture.example\ncd /\n")
	so := filepath.Join(home, "interrupt.so")
	cc := exec.Command("cc", "-shared", "-fPIC", "-o", so, "testdata/interrupt-osc7.c", "-ldl")
	if out, err := cc.CombinedOutput(); err != nil {
		t.Fatalf("build OSC 7 injector: %v: %s", err, out)
	}
	t.Setenv("LD_PRELOAD", so)
	trace := filepath.Join(home, "interrupts")
	t.Setenv("NOCX_TEST_INTERRUPTS", trace)
	out := runStartupSession(t, home, shell, "exit")
	if got, err := os.ReadFile(trace); err != nil || string(got) != "HELLO-EINTR\nOSC7-EINTR\n" {
		t.Fatalf("injected interruptions: %q, %v", got, err)
	}
	if strings.Count(out, "\x1b]636;H;") != 1 || strings.Contains(out, "write error") ||
		strings.Count(out, "\x1b]7;file://fixture/\a") != 1 || !strings.Contains(out, fixturePrompt+promptReady+"\a") {
		t.Fatalf("want recovered hello and cwd writes and the visible prompt ending in OSC 133 B; got %q", out)
	}
}
