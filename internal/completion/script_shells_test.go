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
			if err := os.Mkdir(filepath.Join(root, "adir"), 0o750); err != nil {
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
	if err := os.WriteFile(fish, []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture
		t.Fatal(err)
	}
	// If the dispatcher falls through to bash, this marker makes the test say so.
	bash := filepath.Join(bin, "bash")
	if err := os.WriteFile(bash, []byte("#!/bin/sh\nexit 9\n"), 0o700); err != nil { //nolint:gosec // executable fixture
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
	if err = os.Mkdir(filepath.Join(root, "adir"), 0o750); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	link := filepath.Join(bin, "bash")
	if err = os.Symlink(shell, link); err != nil {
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

// The bash completion function contract is $1=command, $2=current word,
// $3=previous word. The tier used to call the function with the wrong
// arguments, which silently broke every Bash completion function that reads
// its positional parameters.
func TestCompletionScript_BashFunctionArgumentsMatchContract(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash not installed: %v", err)
	}
	composed := remoteprobe.CompletionScript()
	const start = "cat <<'NOCX_BASH_EOF'\n"
	i := strings.Index(composed, start)
	if i < 0 {
		t.Fatalf("bash tier heredoc marker not found in composed script")
	}
	rest := composed[i+len(start):]
	j := strings.Index(rest, "\nNOCX_BASH_EOF")
	if j < 0 {
		t.Fatalf("bash tier terminator not found in composed script")
	}
	tier := rest[:j]
	tierPath := filepath.Join(t.TempDir(), "tier.bash")
	if err = os.WriteFile(tierPath, []byte(tier), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	const nonce = "bashargsnonce"
	prelude := `
_completion_loader() { complete -F _nocx_test_comp "$1"; }
_nocx_test_comp() {
  if [[ "$1" == "git" && "$2" == "ch" && "$3" == "git" ]]; then
    COMPREPLY=(checkout)
  fi
}
`
	cmd := exec.Command(bash, "--noprofile", "--norc", "-c", prelude+"\n. \"$NOCX_TIER\"", "nocx", root, "git ch", "6", "50", nonce)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + root,
		"TERM=dumb",
		"NOCX_TIER=" + tierPath,
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bash tier failed: %v (stderr: %s)", err, stderr.String())
	}
	resp := parseCompletionOutput(out, nonce, 50)
	var found bool
	for _, c := range resp.Candidates {
		if c.Name == "checkout" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bash completion function received wrong arguments; candidates=%+v out=%q stderr=%q", resp.Candidates, out, stderr.String())
	}
}

// The dispatcher must launch the tier with a clean environment, not inherit
// startup hooks or shell-control variables from the account's environment.
func TestCompletionScript_CleansInheritedEnvironment(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	fish := filepath.Join(bin, "fish")
	script := "#!/bin/sh\n" +
		"nonce=''; for a in \"$@\"; do nonce=\"$a\"; done\n" +
		"if [ -n \"${ZDOTDIR+x}\" ] || [ -n \"${FPATH+x}\" ] || [ -n \"${CDPATH+x}\" ] || [ -n \"${GLOBIGNORE+x}\" ] || [ -n \"${BASH_ENV+x}\" ] || [ -n \"${ENV+x}\" ] || [ -n \"${NOCX_LEAK+x}\" ] || env | grep -q '^BASH_FUNC_'; then\n" +
		"  printf 'NONCE:%s:START\\npath\\tleaked\\t/tmp/leaked\\t1\\nNONCE:%s:END\\n' \"$nonce\" \"$nonce\"\n" +
		"else\n" +
		"  printf 'NONCE:%s:START\\npath\\tclean\\t/tmp/clean\\t1\\nNONCE:%s:END\\n' \"$nonce\" \"$nonce\"\n" +
		"fi\n"
	if err := os.WriteFile(fish, []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture
		t.Fatal(err)
	}
	const nonce = "cleanenvnonce"
	cmd := exec.Command("/bin/sh", "-c", remoteprobe.CompletionCommandForShell(root, "cd ad", len("cd ad"), 50, nonce, "fish"))
	cmd.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"SHELL=/bin/fish",
		"HOME=" + root,
		"TERM=dumb",
		"ZDOTDIR=/tmp/hostile-zdotdir",
		"FPATH=/tmp/hostile-fpath",
		"CDPATH=/tmp",
		"GLOBIGNORE=*",
		"BASH_ENV=/tmp/hostile-bashenv",
		"ENV=/tmp/hostile-env",
		"BASH_FUNC_nocx_injected%%=() { echo hostile; }",
		"NOCX_LEAK=1",
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("dispatcher failed: %v (stderr: %s)", err, stderr.String())
	}
	resp := parseCompletionOutput(out, nonce, 50)
	if len(resp.Candidates) != 1 || resp.Candidates[0].Name != "clean" {
		t.Fatalf("tier inherited a hostile environment variable: %+v out=%q stderr=%q", resp.Candidates, out, stderr.String())
	}
}
