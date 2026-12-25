package remoteprobe

import (
	_ "embed"
	"fmt"
	"path"
	"strings"
)

// # The probes, one family at a time
//
// Each family below is one question nocx asks a remote host. The command that
// answers it is here, fixed, and carries no caller-supplied shell text — what a
// caller supplies arrives as an ARGUMENT to a fixed script (the completion
// probe) or is not supplied at all.

// UnameCommand answers the platform probe (D20): the kernel and machine in one
// line, which the caller maps onto Go's GOOS/GOARCH vocabulary.
const UnameCommand = "uname -s -m"

// HomeCommand answers "where is this account's home". It is asked over a shell
// because there is no portable other way, and it is a fixed command because the
// question is fixed — the caller trims the answer and refuses an empty one.
const HomeCommand = "echo $HOME"

// HomeFallbackCommand is the second half of the same question, and it exists for
// the host whose shell answers nothing: $HOME unset is not "no home directory",
// and `~` still is one.
//
// It is a SEPARATE command rather than one compound script on purpose. The far
// side's login shell is somebody else's (a tcsh account is a real case here),
// and `h=$HOME; [ -n "$h" ] || ...` would be a syntax error there while `echo
// $HOME` and `cd ~ && pwd` are not.
const HomeFallbackCommand = "cd ~ && pwd"

// HomeCommands is the home probe: the commands to run IN ORDER, stopping at the
// first answer that is not empty.
//
// It is a list here so that the order and the membership have one owner: the
// helper, the script-mode carrier path and the typed mux path all ask the same
// question, and three copies of "try this, then that" is the drift this package
// exists to prevent. An implementation trims each answer; an empty result from
// the last command means the question could not be answered.
var HomeCommands = []string{HomeCommand, HomeFallbackCommand}

// CommandNamesPhase names which half of the PATH enumeration to run. They are
// two commands and not one with a flag: the cheap half runs once per session to
// invalidate the cache, the expensive half runs once per target and is shared,
// and a single command with a mode would have to be bounded by the slower
// half's deadline.
type CommandNamesPhase string

const (
	// CommandNamesProbe is the cheap invalidation probe.
	CommandNamesProbe CommandNamesPhase = "probe"
	// CommandNamesScan is the full enumeration of executable names on PATH.
	CommandNamesScan CommandNamesPhase = "scan"
)

// UnstampedToken is what the invalidation probe emits for a PATH directory it
// could not stamp with any rung of its ladder. It is exported because the
// PARSER must recognise the same word: two of them compare equal forever, which
// is why an entry built from them may never be called current.
const UnstampedToken = "unstamped"

// parseCommandNamesScript is the cheap per-session invalidation probe: who the
// far side thinks we are, what shell family the session belongs to, the
// effective PATH, and one stamp per PATH directory.
//
// The stamp ladder exists because there is no portable stat, and it is SELECTED
// ONCE and then used for every directory — the same shape the port ladder uses,
// and for the same reason: five rungs tried per directory would turn the cheap
// half into 160 process spawns on the host where the first rung fails, which is
// exactly the host least able to afford them.
//
// The rungs, in order: GNU coreutils with nanosecond mtime, GNU with second
// mtime, BSD/macOS with fractional mtime, BSD with second mtime, and finally an
// `ls -ld` line. Sub-second precision leads because a second-granular stamp
// cannot see two changes inside one second. Nothing parses a time out of any
// rung; only equality is ever asked.
//
// The directory count is bounded here as well as in the caller: a PATH with 200
// entries must not turn the cheap half into the expensive one.
const parseCommandNamesScript = `
nonce=$1
printf 'NOCX_CN %s BEGIN\n' "$nonce"
printf 'V 1\n'
printf 'U %s\n' "$(id -un 2>/dev/null || printf '%s' "${USER:-unknown}")"
printf 'F %s\n' "${SHELL##*/}"
printf 'P %s\n' "$PATH"
IFS=:
set -f
set -- $PATH
IFS=' '
set +f
st=""
for c in "stat -c %.9Y" "stat -c %Y" "stat -f %Fm" "stat -f %m" "ls -ld"; do
  if $c / >/dev/null 2>&1; then st="$c"; break; fi
done
n=0
for d in "$@"; do
  [ -n "$d" ] || d=.
  n=$((n+1))
  [ "$n" -le 32 ] || break
  if [ ! -e "$d" ]; then
    s=absent
  elif [ -z "$st" ]; then
    s=unstamped
  else
    s=$($st "$d" 2>/dev/null) || s=unstamped
    [ -n "$s" ] || s=unstamped
  fi
  printf 'D %s\n' "$d"
  printf 'S %s\n' "$s"
done
printf 'NOCX_CN %s END\n' "$nonce"
`

// scanCommandNamesScript is the expensive half: every executable name on the
// PATH.
//
// This is the work the whole enumeration exists to run once: a stat per
// candidate file across up to 32 directories. The directory bound matches the
// probe's exactly — a name found in a directory the probe never stamps could
// never be invalidated, so the two halves enumerate the same set of directories
// or the cache makes a promise it cannot keep.
const scanCommandNamesScript = `
nonce=$1
printf 'NOCX_CN %s BEGIN\n' "$nonce"
IFS=:
set -f
set -- $PATH
IFS=' '
set +f
n=0
for d in "$@"; do
  [ -n "$d" ] || d=.
  n=$((n+1))
  [ "$n" -le 32 ] || break
  [ -d "$d" ] || continue
  for f in "$d"/*; do
    [ -x "$f" ] || continue
    [ -d "$f" ] && continue
    printf 'N %s\n' "${f##*/}"
  done
done
printf 'NOCX_CN %s END\n' "$nonce"
`

// CommandNamesBegin and CommandNamesEnd spell the markers the two enumeration
// scripts frame their output with. They are here, beside the scripts, so the
// parser that looks for a marker and the script that prints it cannot disagree;
// the nonce makes the frame unique per invocation.
func CommandNamesBegin(nonce string) string { return "NOCX_CN " + nonce + " BEGIN" }
func CommandNamesEnd(nonce string) string   { return "NOCX_CN " + nonce + " END" }

// CommandNamesCommand composes one enumeration command. The nonce is the frame
// marker AND the delimiter's tail, so a delimiter cannot collide with the
// script's own text.
func CommandNamesCommand(phase CommandNamesPhase, nonce string) (string, bool) {
	var script string
	switch phase {
	case CommandNamesProbe:
		script = parseCommandNamesScript
	case CommandNamesScan:
		script = scanCommandNamesScript
	default:
		return "", false
	}
	// POSIX `sh`, never bash: it runs on whatever the far side has, and the one
	// bash-specific thing this package's own shell tier wanted — `compgen -c` —
	// is exactly the enumeration being replaced.
	return heredoc("sh -s "+nonce, "NOCXCN_"+nonce, script), true
}

//go:embed scripts/nocx_complete.bash
var completionBashScript string

//go:embed scripts/nocx_complete.zsh
var completionZshScript string

//go:embed scripts/nocx_complete.fish
var completionFishScript string

//go:embed scripts/nocx_complete.sh
var completionDispatchTemplate string

var completionScript = buildCompletionScript()

func buildCompletionScript() string {
	s := completionDispatchTemplate
	s = strings.Replace(s, "@@NOCX_BASH_SCRIPT@@", strings.TrimSuffix(completionBashScript, "\n"), 1)
	s = strings.Replace(s, "@@NOCX_ZSH_SCRIPT@@", strings.TrimSuffix(completionZshScript, "\n"), 1)
	s = strings.Replace(s, "@@NOCX_FISH_SCRIPT@@", strings.TrimSuffix(completionFishScript, "\n"), 1)
	return s
}

// CompletionScript returns the fixed dispatcher script with the native tiers.
// It is exported for the portability checks that inspect the bytes a host
// receives; production code composes it through CompletionCommand.
func CompletionScript() string { return completionScript }

// CompletionCommand composes the completion probe's command.
//
// cwd and line are the user's, and they are the reason this command is composed
// from a fixed script rather than trusted: both arrive as QUOTED ARGUMENTS to
// the script, which is a data question, and neither can become shell syntax.
//
// The script is delivered through `printf %s '<script>' | sh -s -- <args>`,
// NOT a heredoc: the far side's login shell parses this command, and fish
// rejects `<<` in a `-c` command ("Expected a string, but found a redirection").
// Piping a single-quoted script to POSIX sh was verified under bash, zsh and
// fish and keeps the arguments in the same position for every login shell.
func CompletionCommand(cwd, line string, pos, limit int, nonce string) string {
	return CompletionCommandForShell(cwd, line, pos, limit, nonce, "")
}

// CompletionCommandForShell composes the completion probe with an optional
// shell hint ("bash", "zsh" or "fish") for the local tier, whose target shell
// is known without guessing from the process tree.
func CompletionCommandForShell(cwd, line string, pos, limit int, nonce, shellHint string) string {
	args := fmt.Sprintf("sh -s -- %s %s %d %d %s",
		ShellQuote(cwd), ShellQuote(line), pos, limit, ShellQuote(nonce))
	if shellHint != "" {
		args += " " + ShellQuote(shellHint)
	}
	return "printf %s " + ShellQuote(completionScript) + " | " + args
}

// InflateCommand composes the one command that decompresses a file on the far
// host, in place (nocx-evj4b.1.3).
//
// gzip IS THE CHOICE because it is what a host is overwhelmingly likely to have
// — GNU gzip, BSD gzip, busybox's applet and macOS's own all accept `-d --` —
// and because `-d` writes the file ITSELF: there is no shell redirection, so no
// `sh` is required, and the decompressed bytes never travel back over the link
// (the reason a "read stdout and write it over SFTP" shape was rejected: on a
// remote host that reads 15.3 MB over the link and writes it back).
//
// The path is the caller's, and it is QUOTED here for the reason
// CompletionCommand's arguments are: it is data, and it cannot become shell
// syntax. An unusable path answers "" and the caller does not run it.
//
// A HOST WITHOUT gzip IS NOT AN ERROR THIS COMMAND CAN HIDE: the remote shell
// answers 127, the caller sees a non-zero status, and the install falls back to
// sending the decompressed artifact — the plain upload that was the only path
// before this existed. Nothing about an install may REQUIRE a tool.
// InflateAvailableCommand asks whether the host can decompress at all: `command
// -v gzip` exits 0 when it can and 1 when it cannot.
//
// IT IS ASKED BEFORE THE UPLOAD, and that ordering is the whole point of a
// separate question: learning that gzip is absent AFTER sending the compressed
// bytes would pay both uploads — ~6 MB and then 19 MB — where the plain upload
// alone is 19 MB. One command costs a round trip and saves a wasted transfer on
// exactly the hosts that fall back (nocx-evj4b.1.3).
const InflateAvailableCommand = "command -v gzip"

// InflateCommand is the availability probe spelled as the one command above when
// p is empty: one op, one question either way.
func InflateProbe() string { return InflateAvailableCommand }

func InflateCommand(p string) string {
	if !UsableInflatePath(p) {
		return ""
	}
	return "gzip -d -- " + ShellQuote(p)
}

// UsableInflatePath reports whether a path may be handed to InflateCommand: an
// absolute, clean path to a `.gz` file, with no character that has to be trusted
// to a remote shell even after quoting. It is conservative on purpose — the
// caller derives the path from the install directory's own layout
// (deploy's temp name), so nothing legitimate is excluded.
func UsableInflatePath(p string) bool {
	if len(p) < 4 || !strings.HasSuffix(p, ".gz") || !strings.HasPrefix(p, "/") {
		return false
	}
	if path.Clean(p) != p {
		return false
	}
	return !strings.ContainsAny(p, "\x00\n\r")
}

// CompletionStart and CompletionEnd spell the markers the completion script
// frames its answer with, for the reason the enumeration's do.
func CompletionStart(nonce string) string { return "NONCE:" + nonce + ":START" }
func CompletionEnd(nonce string) string   { return "NONCE:" + nonce + ":END" }
