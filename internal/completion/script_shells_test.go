package completion

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/remoteprobe"
)

// runScriptUnder executes the composed completion command under a login
// shell, the way an SSH exec channel does on a host whose account shell is
// that family. The dispatcher has no shell hint here, so it must detect the
// far shell from its parent process rather than assume bash.
func runScriptUnder(t *testing.T, shell, cwd, line string, pos int) []Candidate {
	t.Helper()
	bin, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("%s not installed: %v", shell, err)
	}
	const nonce = "shelltestnonce"
	// #nosec G204 -- the interpreter is resolved from PATH and the command is
	// the product's own composed probe against a fixture tree.
	cmd := exec.Command(bin, "-c", remoteprobe.CompletionCommand(cwd, line, pos, 50, nonce))
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + cwd,
		"TERM=dumb",
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s dispatcher failed: %v (stderr: %s)", shell, err, stderr.String())
	}
	return parseCompletionOutput(out, nonce, 50).Candidates
}

// One dispatcher answers path and command completion for all three native
// shells when the far account's login shell runs the probe.
func TestRemoteScript_DetectsEveryLoginShell(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "adir"), 0o755); err != nil {
				t.Fatal(err)
			}
			got := runScriptUnder(t, shell, root, "cd ad", len("cd ad"))
			var found bool
			for _, c := range got {
				if c.Name == "adir" && c.Source == "path" && c.IsDir && c.Path == filepath.Join(root, "adir") {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s path completion did not return adir: %+v", shell, got)
			}
		})
	}
}

// TestCompletionScript_ShellHintBeatsInheritedShell proves the local tier's
// Request.Shell hint wins over the coordinator's $SHELL: with SHELL=/bin/bash
// in the environment, hint=fish must launch the fish tier, not bash.
func TestCompletionScript_ShellHintBeatsInheritedShell(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	fish := filepath.Join(bin, "fish")
	script := "#!/bin/sh\n" +
		"nonce=''; cwd=''; seen=''\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$seen\" = nocx ]; then cwd=\"$a\"; fi\n" +
		"  if [ \"$a\" = nocx ]; then seen=nocx; fi\n" +
		"  nonce=\"$a\"\n" +
		"done\n" +
		"printf 'NONCE:%s:START\\n' \"$nonce\"\n" +
		"printf 'path\\tadir\\t%s/adir\\t1\\n' \"$cwd\"\n" +
		"printf 'NONCE:%s:END\\n' \"$nonce\"\n"
	if err := os.WriteFile(fish, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// If the dispatcher falls through to bash, this marker makes the test say so.
	bash := filepath.Join(bin, "bash")
	if err := os.WriteFile(bash, []byte("#!/bin/sh\nexit 9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const nonce = "hintnonce"
	cmd := exec.Command("/bin/sh", "-c", remoteprobe.CompletionCommandForShell(root, "cd ad", len("cd ad"), 50, nonce, "fish"))
	cmd.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"SHELL=/bin/bash",
		"HOME=" + root,
		"TERM=dumb",
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("dispatcher failed: %v (stderr: %s)", err, stderr.String())
	}
	resp := parseCompletionOutput(out, nonce, 50)
	if len(resp.Candidates) != 1 || resp.Candidates[0].Name != "adir" {
		t.Fatalf("hint=fish did not select the fish tier (SHELL=/bin/bash): %+v out=%q stderr=%q", resp.Candidates, out, stderr.String())
	}
}

// TestCompletionScript_MissingTierFallsBackToBash proves an unknown shell hint
// or missing zsh/fish binary still answers on the bash tier when bash exists.
func TestCompletionScript_MissingTierFallsBackToBash(t *testing.T) {
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash not installed: %v", err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	link := filepath.Join(bin, "bash")
	if err := os.Symlink(shell, link); err != nil {
		t.Fatal(err)
	}
	const nonce = "fallbacknonce"
	cmd := exec.Command("/bin/sh", "-c", remoteprobe.CompletionCommandForShell(root, "cd ad", len("cd ad"), 50, nonce, "fish"))
	cmd.Env = []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"SHELL=/bin/fish",
		"HOME=" + root,
		"TERM=dumb",
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("dispatcher failed: %v", err)
	}
	resp := parseCompletionOutput(out, nonce, 50)
	if len(resp.Candidates) == 0 || resp.Candidates[0].Name != "adir" {
		t.Fatalf("missing fish tier did not fall back to bash: %+v", resp.Candidates)
	}
	if !strings.Contains(string(out), "NONCE:"+nonce+":END") {
		t.Fatalf("fallback output not framed: %q", out)
	}
}
