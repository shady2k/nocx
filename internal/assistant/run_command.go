package assistant

import (
	"context"
	"strings"

	"github.com/shady2k/nocx/internal/content"
)

// What an agent's command BECOMES before it reaches the person's shell
// (ALX-2867, nocx-lavcs).
//
// An agent command is submitted through the person's own lane (design §4.1):
// the renderer pastes it at the prompt exactly as a person would type it and
// the same shell — the same terminal — runs it. That is the whole point of
// the tool, and it is why the two decisions here are deliberately narrow.
// They change what ONE agent command is before it is sent, and they change
// nothing about the shell it runs in, nothing about how the command is
// delivered (the renderer's paste and Enter are untouched), and nothing
// about a command the person types themselves.
//
// TWO QUESTIONS, ONE ANSWER EACH, both read off the SAME canonical parse the
// effect classification and the policy already read (parseCanonicalInvocation):
//
//   - MAY this command run at all? A recognized invocation whose whole shape
//     is "stop and wait for keystrokes at the terminal" cannot be carried by
//     an agent: nothing will ever answer it, so the run would sit there until
//     the lease's wall clock killed it, and the model would learn nothing
//     about why. It is refused BEFORE any request leaves for the renderer —
//     no paste, no Enter, no block that would then have to be explained. The
//     kernel asks this first, in unsupportedInteraction, where a refusal is
//     the call's result and the turn carries on.
//
//   - HOW does it run? A recognized `git` invocation gets its pager turned
//     off for that one execution. `git diff` on a terminal hands the screen
//     to `less` and waits for a keypress; a person presses `q`, a model has
//     no keys (GitHub #536: nine minutes at a pager prompt). runCommandForRenderer
//     is where that happens, and it is the command the renderer receives —
//     so the block shows what actually ran.
//
// WHAT IS NOT CLAIMED. Both rules are recognition, not enforcement of a
// sandbox. They read the canonical parse of one command line, which splits
// unquoted shell operators and drops nothing else, so a shape it cannot read
// (`!inv.Parsed`) is left exactly as the model wrote it: no refusal and no
// prefix, because a claim we cannot check is worse than the wait we could
// have prevented. The same goes for forms the parse reads but these rules do
// not recognize — `sudo` behind a wrapper (`env sudo`, `nice sudo`), `sudo`
// inside a quoted shell string (`bash -c 'sudo ...'`), a command whose first
// word is an environment assignment (`FOO=bar git diff`), and a compound line
// (`cd repo && git diff`). Those are LIMITS of this change, not gaps in a
// guarantee: nothing here says an unrecognized command cannot stop and wait.
// Some of them cannot even be made safe without modelling the shell, which
// AD-6 keeps out of this side.

// sudoProgram is the one program whose interactive form is refused, spelled
// as the parse reports it (a path-prefixed `/usr/bin/sudo` is the same
// program — allowListProgram takes the base name for exactly this reading).
// Its case is folded below, because macOS's APFS runs `SUDO` as /usr/bin/sudo.
const sudoProgram = "sudo"

// recognizedProgram answers "is this word the program we mean" for both rules
// in this file. Case is folded the way denyListProgram folds it, because both
// decisions are deny-list shaped: a false match can only refuse a command that
// was going to wait at a prompt, or take a pager away from a program that is
// not git. A false MISS is the expensive one — on a case-insensitive
// filesystem `SUDO` and `GIT` reach the very binaries these rules exist for,
// and the run waits until the lease's clock kills it.
func recognizedProgram(program string) string {
	return strings.ToLower(allowListProgram(program))
}

// sudoNonInteractiveFlags is the WHOLE set of spellings recognized as "this
// sudo will not ask": sudo's own `-n` and its long form. Anything else — a
// short cluster such as `-nE`, `-S` reading a password from stdin, `-A`
// summoning an askpass program — is NOT recognized, because sudo's own option
// grammar decides what a cluster means (`-un` is `-u n`, not `-u -n`) and
// being wrong in the permissive direction here hangs the run. The refusal
// names the accepted form, so the model can comply instead of guessing.
var sudoNonInteractiveFlags = map[string]struct{}{
	"-n":                {},
	"--non-interactive": {},
}

// interactiveCommandRefusal names the recognized commands an agent cannot
// run, in a clause the refusal sentence carries. It answers about EVERY
// parsed subcommand: `cd /tmp && sudo -v` stops at the same prompt as
// `sudo -v`, and a rule that only read the first one would let it through.
func interactiveCommandRefusal(inv content.Invocation) (string, bool) {
	if !inv.Parsed {
		// An unread command is not a recognized one. Claiming otherwise here
		// would refuse shapes we never looked at.
		return "", false
	}
	for _, words := range inv.Commands {
		if len(words) == 0 || recognizedProgram(words[0]) != sudoProgram {
			continue
		}
		if sudoIsNonInteractive(words[1:]) {
			continue
		}
		// A finished sentence, because refusalResult appends its own sentence
		// after this clause (every floor reason ends in a full stop).
		return "sudo stops at a password prompt, and an agent command cannot answer one.", true
	}
	return "", false
}

// sudoIsNonInteractive reads sudo's OWN flags, and stops at the first word
// that is not one: everything from there on is the command sudo runs, whose
// arguments are not sudo's. `sudo vi -n file` must not be read as the flag —
// and the strict half of that reading is deliberate: an option's argument
// (`sudo -u root -n ls`) is not an option either, so that spelling is refused
// and the accepted one is `sudo -n -u root ls`. Refusing a working spelling
// costs a retry the message names; accepting a broken one costs the whole
// lease.
func sudoIsNonInteractive(args []string) bool {
	for _, word := range args {
		if word == "--" {
			// Sudo's own options end here; nothing after it can be the flag.
			return false
		}
		if !isFlagWord(word) {
			return false
		}
		if _, ok := sudoNonInteractiveFlags[word]; ok {
			return true
		}
	}
	return false
}

// isFlagWord is the shape test sudoIsNonInteractive stops at: a word that
// begins with a dash and is longer than it. A bare `-` is an argument.
func isFlagWord(word string) bool {
	return len(word) > 1 && word[0] == '-'
}

// gitPagerNeutralPrefix turns off the pager for ONE command's execution.
//
// `env GIT_PAGER=cat` rather than a bare `GIT_PAGER=cat` assignment, and the
// difference is the shell: an assignment prefix is bash/zsh/fish syntax and
// a hard error in csh/tcsh, which a pane can be running (the unknown-shell
// tier). `env` is POSIX, works in every shell nocx launches, execs the
// command in place (so the exit status and the process group the run lease
// signals are the command's own), and leaves the person's environment
// untouched because it sets the variable for that single execution only.
// GIT_PAGER takes precedence over `core.pager`, including a `-c core.pager=…`
// on the same command line, which is why one prefix covers the git invocations
// that configure their own pager too.
const gitPagerNeutralPrefix = "env GIT_PAGER=cat "

// runCommandForRenderer is the command the renderer is asked to submit: the
// model's own text, unchanged, unless it is exactly one recognized `git`
// invocation — then the pager is neutralised ahead of it.
//
// ONE SUBCOMMAND, and that is the boundary rather than an oversight. A
// prefix applies to the first word of the line, so on `cd repo && git diff`
// it would be read by `cd` — a POSIX special builtin, whose assignment
// PERSISTS in the shell of `dash`, which is precisely the "the person's shell
// environment is unchanged" this must not break. On `git diff | head` the
// first word is git, but the parse reports two subcommands and telling those
// two shapes apart is a shell model this side does not own. A compound line
// is therefore left exactly as the model wrote it: unprefixed, unbroken, and
// not claimed.
func runCommandForRenderer(inv content.Invocation, command string) string {
	if !inv.Parsed || len(inv.Commands) != 1 || len(inv.Commands[0]) == 0 {
		return command
	}
	if recognizedProgram(inv.Commands[0][0]) != "git" {
		return command
	}
	return gitPagerNeutralPrefix + command
}

// unsupportedInteraction is the kernel's first PreCall: a recognized command
// an agent cannot carry is refused before the policy asks the person, before
// any capability is constructed and before anything reaches the renderer. It
// is a PreCall and not a Guard so that the person is never asked to approve a
// command that can never run — a question whose yes the refusal would
// overturn is the lie the policy's own floor check exists to remove.
//
// A Deny with no Cause is an ANSWER: the pipeline hands the sentence back as
// the call's result and the turn continues, which is what a model that
// reached for `sudo` needs — a fact to work around, not a dead run.
type sudoCommandPolicy interface {
	SupportsProtectedSudo(sessionID, command string) bool
}

type unsupportedInteraction struct {
	requester RendererRequester
	sessionID string
}

// RequiresSudoPassword reports the same recognized interactive sudo form
// the policy floor refuses when protected local execution is unavailable.
func RequiresSudoPassword(command string) bool {
	_, required := interactiveCommandRefusal(parseCanonicalInvocation(command))
	return required
}

// LocalSudoArguments is intentionally limited to one literal executable.
// The canonical parser owns the quoting. Forms whose sudo result would
// differ from the shell's result continue to be refused.
func LocalSudoArguments(command string) (arguments []string, quietStderr bool) {
	arguments, quietStderr = literalSudoArguments(command, false)
	return arguments, quietStderr
}

// IsRemoteSudoCommand recognizes a literal command that opts in to askpass.
func IsRemoteSudoCommand(command string) bool {
	arguments, _ := literalSudoArguments(command, true)
	return len(arguments) != 0
}

func literalSudoArguments(command string, askpass bool) (arguments []string, quietStderr bool) {
	trimmed := strings.TrimSpace(command)
	if base, ok := strings.CutSuffix(trimmed, " 2>/dev/null"); ok {
		trimmed, quietStderr = base, true
	}
	if strings.ContainsAny(trimmed, "\\\"$`\u0000\r\n;|&<>*?[]{}()~#!") {
		return nil, false
	}
	inv := parseCanonicalInvocation(trimmed)
	if !inv.Parsed || len(inv.Commands) != 1 || len(inv.Commands[0]) < 2 {
		return nil, false
	}
	words := inv.Commands[0]
	if words[0] != "sudo" && words[0] != "/usr/bin/sudo" {
		return nil, false
	}
	arguments = words[1:]
	if askpass {
		if len(arguments) < 2 || arguments[0] != "-A" {
			return nil, false
		}
		arguments = arguments[1:]
	}
	if arguments[0] == "" || strings.HasPrefix(arguments[0], "-") || strings.Contains(arguments[0], "=") {
		return nil, false
	}
	return arguments, quietStderr
}

func (u unsupportedInteraction) Decide(_ context.Context, call Call) Decision {
	decl := call.Declaration()
	if decl.CommandArg == "" {
		return Allow{}
	}
	reason, refused := interactiveCommandRefusal(call.Invocation())
	if !refused {
		return Allow{}
	}
	if decl.Name == "session.run" {
		policy, wired := u.requester.(sudoCommandPolicy)
		command, _ := call.Arguments()[decl.CommandArg].(string)
		if wired && policy.SupportsProtectedSudo(u.sessionID, command) {
			return Allow{}
		}
		if argv, _ := LocalSudoArguments(command); len(argv) != 0 {
			reason = "sudo stops at a password prompt, and protected password entry is unavailable for this session."
		}
	}
	return Deny{Reason: refusalResult(decl.Name, RefusedByFloor, "", reason) + unsupportedInteractionAdvice}
}

// unsupportedInteractionAdvice is what the model can do instead. It names the
// one form that is available and the person's own hands, because the two
// honest next steps are "ask sudo not to ask" and "ask the person".
const unsupportedInteractionAdvice = " Only the non-interactive form is available to an agent (sudo -n, which fails immediately instead of asking), or ask the person to run this themselves."
