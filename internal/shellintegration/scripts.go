package shellintegration

import _ "embed"

// The embedded scripts are the AUTHORED forms, comments and all — the
// reasoning they carry is why the repo keeps them (nocx-z9s9.17). What ships
// is the stripped form: the remote host is sent the bootstrap payload on
// every launch and never reads a comment, and 62% of nocx.bash was measured
// to be prose. One strip at embed time means every carrier — the argv
// prelude, the Go publisher's bundle, the local install and the inband
// payload — ships the SAME bytes, so the manifest hashes, the publisher's
// byte-identity and the version digest all describe exactly what the far
// side receives.
//
//go:embed scripts/nocx.zsh
var zshScriptRaw string

//go:embed scripts/nocx.bash
var bashScriptRaw string

//go:embed scripts/nocx.posix
var posixScriptRaw string

//go:embed scripts/nocx.fish
var fishScriptRaw string

// The delivered scripts, rendered by the ONE generator (agents.go): the
// authored text with its agent-wrapper marker replaced by a block generated
// from the names, then comment-stripped. For the EMBEDDED pair the names are
// the ones THIS BUILD ships, because a helper-hosted shell has no profile to
// read — the helper is built without the release tag and must not guess the
// app directory (see nocx-t5e7d's report for that seam). A published bundle is
// rendered from the machine's own record instead, in launchBundle.
var (
	zshScript   = renderScript(zshScriptRaw, shippedAgentNames(), DeliveryLocal)
	bashScript  = renderScript(bashScriptRaw, shippedAgentNames(), DeliveryLocal)
	posixScript = stripShellComments(posixScriptRaw, ShellBash)
)

// version is the integration script version. Bump when scripts change;
// EnsureInstalled/EnsureInstalledRemote compare this against the installed
// VERSION file and rewrite scripts when they differ. nocx-6b3x: an edited
// script without a bump reaches no shell — every existing install keeps
// sourcing the copy installed the last time the number changed.
//
// 18: the shipped scripts are comment-stripped at embed time (nocx-z9s9.17)
// — same code, no prose — so every install rewrites to the smaller bytes.
//
// 19: the recovery seam (ADR-0024 decision 8) — a failed lifecycle send at a
// prompt boundary clears the active latch, restores a visible native prompt,
// and emits the one-shot recovery fence (nocx-u7uh.15).
//
// 20: __nocx_snapshot_wait_ms is declared once per shell, not once per
// source, so the rcfile's deliberate re-source over an installer-era install
// no longer errors (nocx-u7uh.22).
//
// 21: the handshake wait is a real poll (nocx-u7uh.10). `read -N 0` with a
// nonzero -t returns immediately on an open fd, so a kernel that accepted
// the connection but never answered left the shell blocked in dd with no
// prompt at all; the bounded wait now polls with `read -t 0 -N 0` and a
// sleep loop, and a silent peer times out with the native prompt visible
// (ADR-0024 decision 3/9).
//
// 22: nested environments (nocx-u7uh.11): the parent detects sudo/su/ssh in
// its preexec hook, requests a child domain (domain_request), reads the
// grant (the opaque bootstrap), suspends, and launches the child; the
// parent re-activates only after the child closes. extdebug is on so the
// DEBUG trap can skip the original command, the refresh poll hands the
// channel stream to the child (the §9 ownership interval), and a JSON
// decoder for the grant's bootstrap rides here.
//
// 23: the readiness passport is deleted (nocx-u7uh.11): no OSC 636 P, no
// NOCX_ENVIRONMENT_ID, no nocx_env= tagged marker — the environment
// identity now rides the authenticated lifecycle channel (ADR-0024), and
// the env-id machinery that fed the passport-era renderer is gone.
//
// 24: the zsh tier gets the nested-domain machinery (nocx-u7uh.28): a zsh
// parent entering sudo/su/ssh requests a child domain (domain_request),
// reads the grant, suspends, and launches the child — the bash tier's
// nocx-u7uh.11 flow ported. The interception mechanism differs (the
// accept-line widget replaces the DEBUG-trap skip — zsh's DEBUG trap
// cannot suppress a command), and the descriptor staging is zsh's own
// (exec {var}< <(...) — measured non-CLOEXEC, where bash's coproc/{var}
// are close-on-exec).
//
// 25: the zsh nested launch binds its commands' stdin to /dev/tty and runs
// the precmd chain at the widget's end (nocx-u7uh.28). zle executes a
// widget's commands with stdin at /dev/null (measured), which sent the
// child shell to EOF — bash's EOF behaviour displays `exit` and the child
// never established — and zle does not run the precmd hooks for a line a
// widget consumed, which delayed domain_activated past §9's boundary.
//
// 26: the hello declares max_frame 262144 rather than 65536 (nocx-beib).
// The kernel→shell direction carries the child domain's opaque bootstrap,
// which is a full remote launcher with the bundle embedded (~77 KiB and
// growing). At 64 KiB the grant frame was never written at all, and the
// parent shell sat out its grant timeout before running the user's ssh
// conventionally — the five silent seconds the owner reported. The Go side
// is lifecycle.MaxFrameBytes; the two are held together by
// lifecyclecodec's TestMaxFrameBytes_ShellsDeclareTheSameBound.
//
// 27: the same bound now guards the READER too (nocx-beib). v26 raised the
// advertised max_frame and left `__len <= 65536` in __nocx_lc_read_frame, so
// the shell rejected the ssh child's grant — a whole remote launcher, ~77
// KiB — before parsing it. read_grant failed instantly, the parent ran the
// user's ssh conventionally, and the only visible symptom was that blocks
// never appeared. Each script declares __nocx_lc_max_frame once and uses it
// in both places.
//
// 28: the grant frame is parsed with a shortest-match expansion (nocx-beib).
// `${frame##*"bootstrap":"}` walks every position of a ~78 KiB frame —
// measured 1.65 s per expansion against 1 ms — so the shell spent ten
// seconds between reading the child's grant and using it, and the tab sat
// still after the user typed `ssh host`. The first occurrence is also the
// correct one: the field name precedes its own value.
// 29: the bash-4-only staging constructs (`coproc NAME { }`, `exec {var}>&-`)
// are `eval`ed rather than written inline (nocx-cn86). A version guard cannot
// protect SYNTAX — bash parses a function body whole before running any of it
// — so macOS's bash 3.2 rejected the script at the `coproc` token and every
// shell on the platform this product ships to first came up with no
// integration at all.
// 57: the tool-surface argument is LOCAL only (nocx-t5e7d, the owner's
// decision of 2026-10-05). The wrapper block was already generated from the
// record at v56; what changed here is the second thing a delivery decides — a
// pane on this machine still points its agent at the tool surface, and a
// PUBLISHED generation carries agent names and no per-agent argument at all.
// The embedded pair's bytes are unchanged, so this version's digest is v56's;
// the bump is for the installs that hold GENERATION files, whose content moved.
//
// 56: the agent wrappers are GENERATED from the agent record (nocx-t5e7d).
// The bundle used to spell `claude() { __nocx_agent_run claude "$@"; }` by
// hand, so the agents nocx offered in a shell were a fact about this script.
// The block is now rendered from the enabled names, by the one generator both
// delivery paths go through (agents.go), and a bundle generated from a
// different name set is a different generation.
//
// 32: two decoding defects the nested launch died on (nocx-aupk). The zsh
// decoder built \NNN escapes without zero-padding, so a \uXXXX whose octal
// is short swallowed the next character when it was a digit — Go escapes >
// as \u003e, `>0` read as \760, and the byte became 0xF0. And the bash
// probe handed its descriptor to the helper by NUMBER, which a close-on-exec
// channel does not survive: select() on a descriptor that is not open is
// indistinguishable from "no data", so the probe reported empty forever on a
// channel with a frame waiting. It arrives on the helper's stdin now, by the
// same redirection dd uses.
//
// 31: the grant's JSON is decoded by the same helper (nocx-aupk). bash 3.2's
// ${var//pattern/replacement} is quadratic and this decodes a whole rcfile —
// measured 4655ms for 22 KiB against 8ms on bash 5, a factor of 580 — so a
// nested launch spent seconds decoding while the user watched a frozen
// terminal. Same cliff as nocx-beib, different string operation.
//
// 30: the readable-probe has one owner and a per-version answer
// (nocx-sw4p). `read -N` is bash 4.1+, so on macOS's 3.2 the probe could
// never succeed, the accept was never read and the channel never activated —
// a defect a parse check cannot see, because `-N` is an option and not
// syntax. bash 3.2 gets perl's select(); the descriptor and port are now
// pinned to digits, since the first of those is interpolated into a program.
// 33: the session nonce, the staging file and the hello are minted ONCE PER
// SHELL rather than once per source (nocx-cbtc). The launcher rcfile unsets
// __nocx_loaded and sources this script a second time on purpose — that is
// every local enhanced session — and the second pass announced a second
// hello with a fresh nonce. command-snapshot.ts keeps the FIRST hello by
// design (accepting a re-hello is the re-anchoring its forgery defence
// exists to prevent), so the snapshot, emitted from a prompt with the second
// nonce, failed the match and was discarded. The store stayed `unavailable`
// for the life of every such session and command completion never learned a
// single command name — the bash twin of nocx-qduc, and what
// completion.spec.ts:139 had been reporting all along.
// The latch is the shell's own pid, not the nonce's presence: "is the
// variable set" cannot tell a re-source from an INHERITED value, and those
// need opposite answers. A nonce that reached the environment (a user rc
// under `set -a`) would otherwise silence a legitimately new child shell for
// good — no hello, so no snapshot ever accepted — which is fail-closed, the
// wrong direction for this file. Both directions are pinned by tests, so
// neither can be satisfied by dropping the other.
//
// 34: an interrupt no longer announces nocx's own line as the user's command
// (nocx-678o). extdebug fires the DEBUG trap inside functions, and the
// wrapper suppresses that two ways — a command text starting `__nocx_`, and
// __nocx_in_prompt_command. `__nocx_prompt_command`'s status capture,
// `local __nocx_exit=$?`, satisfied NEITHER: it begins with `local`, and the
// flag went up four lines below it. One unguarded command per prompt cycle,
// invisible after a real command (the C latch is disarmed by then) and NOT
// after an interrupt, where nothing ran and __nocx_precmd armed the latch at
// the previous prompt. So Ctrl-C emitted an OSC 133 C and sent the kernel a
// start naming `local __nocx_exit=$?` with a complete carrying SIGINT's
// status. The capture is now a `__nocx_`-prefixed global, so its own text
// matches the skip, and the flag goes up on the line after it, so everything
// below is covered by the flag instead; `local` cannot come first because it
// would reset $?.
// 35: the ssh options the user typed reach the line that actually runs
// (nocx-c6z0). The detector NAMES -i, -o, -F, -J, -l, -e, -b, -c and -m —
// it accepts a line carrying them and skips each one's argument — and then
// sent only host, user and port, which is all composeSSHChildLine had to
// rebuild the line from. So `ssh -i ~/.ssh/prod -J bastion host` went out as
// a bare `ssh host`: the wrong key, no jump host, the default host-key
// policy. Silent in both directions, because the block a user sees shows the
// line they TYPED. The detector now collects the tokens it already
// recognises and sends them as `opts`; -p is excluded because it is modelled
// as the port, and -t because the composer adds its own and ssh reads a
// second one as -tt.
// 37: zsh emits the command-existence snapshot (nocx-qduc). nocx.zsh had the
// OSC 133 markers, OSC 7 and the whole authenticated channel, and no hello
// and no snapshot at all — so on a zsh session the frontend's snapshot store
// stayed `unavailable` for the life of the tab and the completion dropdown
// answered "Command names are still loading" forever. macOS's default login
// shell is zsh, which is where that matters. The protocol is the bash tier's
// unchanged — one hello before the first prompt, one snapshot under that
// nonce, the same escaping and the same caps — because the frontend has one
// parser and AD-8 wants one owner for the format; what differs is mechanism,
// and each difference is named where it is made: zsh keeps one parameter per
// command table (so the enumeration is their union), sorts and dedupes in the
// shell rather than through `sort -u`, sleeps with zsh/zselect rather than
// forking `sleep`, disowns with `&!`, and chains its cleanup onto the zshexit
// hook array instead of saving the user's EXIT trap.
// 38: the accept-line chain invokes a WIDGET rather than a function name
// (nocx-wwz0). `zle -lL accept-line` reports the function that implements the
// widget, and the interception called that name straight back through `zle`,
// which only works when a framework happens to have registered a widget of the
// same name. fast-syntax-highlighting, zsh-syntax-highlighting and
// zsh-autosuggestions do not — so on a machine with any of them, pressing
// Enter printed "No such widget `_zsh_highlight_widget_orig-…-accept-line'" and
// the command never ran. Latent until nocx-wwz0 gave the local tier a zsh to
// run at all, and then reproduced on the first real machine it met. The
// previous implementation is now registered under a name nocx owns, guarded
// against a completion widget, against our own function (the launcher's
// deliberate second source would chain to itself), and against an
// implementation that is not a callable function.
// 39: nested sudo is capability-gated before the authenticated parent is
// suspended. sudo implementations without --preserve-fds now run the user's
// original command conventionally instead of rejecting nocx's generated argv
// and consuming the command. BASHOPTS is scrubbed at the privileged child
// boundary so nocx's internal extdebug never makes the child attempt bashdb.
// 40: the snapshot carries the SESSION-LOCAL tables only — aliases,
// builtins, keywords and functions — and no longer the PATH executables
// (nocx-m8jwn.6, carrier design §8). The split is by whose truth it is: a
// function belongs to one shell and may never be cached for another, while
// the PATH set is identical for every session to the same host and is
// expensive to enumerate. That half is now computed once per host by
// internal/commandnames, shared across every tab, and invalidated on the
// mtime of each PATH directory — ten tabs in an hour used to mean ten full
// scans of thousands of files, and the 250 ms budget in front of them
// stopped the WAIT rather than the WORK. The name cap on this payload drops
// from 8192 to 4096 with it: the session-local half has its own bound and
// the shared half has another.
// 42: bash and zsh carry the ENROLMENT ACT (nocx-szb40.5, protocol doc §15).
// An agent wrapper — one today, `claude` — brackets the agent it runs with an
// agent_enrol/agent_withdraw pair on the authenticated channel, so the backend
// keeps a live screen for that pane between those two frames and for no longer.
// It lives in the script rather than in a launcher binary because the per-epoch
// capability is substituted into this file's text and never enters the
// environment (ADR-0024 decision 2): a child process can reach the descriptor
// and cannot authenticate on it. A refusal is printed in the pane and the agent
// still runs, unorchestrated.
// 44: the accept the shell waits for is identified by DOMAIN and EPOCH, not
// by the capability echoed back at it (nocx-aqz7o). The kernel no longer
// writes the bearer on the outbound direction at all, and it could not have
// stayed: that direction is the descriptor every descendant of the shell
// inherits, which is the one actor ADR-0024 made the capability mandatory
// for. Every installed copy must be rewritten — a shell still sourcing 43
// checks a `cap` field the kernel has stopped sending and never establishes.

// 47: preserve every user-supplied Claude argument before appending nocx's
// non-strict MCP configuration, so variadic parsing cannot consume prompts.
// 48: identify private launch leases with pid and start time, preserve the
// user's signal traps, and prove interruption cleans the launch directory.
// 50: a pending enrolment holds the agent until the question closes, and
// Ctrl+C cancels the launch (nocx-cyhfw). Every installed copy must be
// rewritten: a shell still sourcing 49 reads a pending answer as a refusal and
// starts the agent before the person has answered.
// 53: the agent's report drop reaches it through `env VAR=val CMD`, not a
// temporary `VAR=val command CMD` assignment (nocx-xn63t.6.1). Bash 3.2 —
// macOS's /bin/bash — drops that assignment before the traced command execs
// when this file's own DEBUG-trap preexec hook is installed: confirmed with
// `set -x` against the real 3.2 fixture, where the assignment and the exec
// appeared as two separate traced steps and the agent's own report drop
// stayed empty. Also names why an empty drop went unexplained at all: a
// failed `mktemp` for it used to be silent, unlike its sibling stage
// refusal. Every installed copy must be rewritten: a shell still sourcing
// 52 hands its agent no report path at all on 3.2, so no worker on macOS
// could ever declare what it produced.
// 54: the DECLARATION DROP is gone (ADR-0070, design §7). The wrapper used to
// open a private mktemp file, hand its path to the agent as NOCX_AGENT_REPORT,
// read the verdict the agent wrote there and send it as `agent_report` before
// the withdraw. nocx now records no outcome at all: a worker says what it has
// to say through the workers.report MCP tool, and what the pane shows reaches
// its coordinator as an observation, so the drop and its frame kind left the
// protocol together. Every installed copy must be rewritten, because a shell
// still sourcing 53 sends a frame (`agent_report`) the backend no longer
// knows, and spends the agent's launch on a rendezvous nobody reads.
// 55: both shells name every completion with the attempt id they minted at
// start (ADR-0077). The id is the block's identity across coordinators: a
// completion delivered again to a coordinator that never saw the start
// closes the block it belongs to, found by that id, rather than whatever the
// session happens to hold open. A shell still sourcing 54 sends unnamed
// completions, which a fresh coordinator can only resolve by that guess.
// 58: local agent wrappers resolve a saved record over the authenticated
// lifecycle channel and stage its command/arguments/environment as data; a
// shell still sourcing 57 treats the agent ID as the executable and cannot
// launch the saved configuration (nocx-h64wy).
// 61: Ctrl+C cancels an agent launch from the moment the enrolment is sent,
// not only once a question is known to be up; a shell still sourcing 60
// aborts the wrapper on an interrupt in that round trip, so the ticket is not
// cancelled and zsh reports status 2 (nocx-xn63t.6.29).
// 62: a launch that keeps its literal command still gets nocx's tool surface.
// The wrapper staged the private mcp.json and appended --mcp-config only when
// the answer said `local`, so a spawned worker — whose command is deliberately
// literal and whose pane is still on this machine — ran with no nocx tools at
// all and could not report to its coordinator (nocx-xn63t.6.49). A shell still
// sourcing 61 ignores the new `tool_surface` classification and leaves every
// spawned worker where it was.
// 63: Ctrl+C during the launch RESOLUTION is the cancel too (nocx-xn63t.6.30).
// 62 held the trap for the enrolment, but a local pane resolves what to launch
// first, and an interrupt in that earlier window still aborted the wrapper with
// no sentence and no cancelled ticket. The trap moved into one helper both waits
// are run under. A shell still sourcing 62 has the enrolment covered and that
// window uncovered.
// 64: extdebug is armed at the FIRST PROMPT rather than while bash reads its
// startup files (nocx-1ebrs.23). bash holds one flag behind that option, and an
// invocation with `-c` that finishes its startup files with the flag set calls
// start_debugger(): it loads bashdb, prints two complaint lines into the
// person's transcript when bashdb is not installed, and then CLEARS the flag —
// so the skip-the-original-command mechanism was off as well. The shell that
// met it was the login bash sshd starts with `-c` to run nocx's loader, whose
// profile sourced this file. Every installed copy must be rewritten: a shell
// still sourcing 63 arms extdebug during exactly that startup.
// 65: native helper-hosted Fish uses the existing lifecycle channel, with a
// protected native-startup adapter and Fish-specific generated launch hooks.
// 66: same-shell lifecycle re-sources retain the authenticated channel and
// sequence, and agents still run when the channel is unavailable (nocx-5qa8h).
// 67: injected startup reserves the legacy load latch; remote publication
// neutralises installer targets atomically rather than leaving a stale loader.
// 68: the Bash and zsh grant readers MATCH the bootstrap field before slicing
// it out — a refused grant omits the field on the wire (`bootstrap,omitempty`),
// and the unconditional slice handed the ssh branch the whole frame to eval
// (nocx-atpw5.1.15, the colleague's nocx-40rlu). Every installed copy must be
// rewritten: a shell still sourcing 67 parses the frame's JSON as shell source
// and never runs the typed ssh. 68 is also the bump that carries the agent-
// launch helper changes that reached these scripts on main without one, so an
// install holding 67 is rewritten once, for both.
// 69: the zsh agent-launch cancel wait turns MONITOR off for its duration, as
// the bash twin has since nocx-xn63t.6.29 (nocx-6o5xe). With it on, the
// terminal's foreground group is the wait's `sleep` child, and an interrupt in
// the gap after that child exits reached no process: the shell's trap never ran
// and the open-question wait, which has no deadline, never ended — the pane
// showed ^C and then nothing. A shell still sourcing 68 has the window.
// 70: zsh writes the render fence (and the completion it names) from its own
// precmd hook, which this file now forces to the FRONT of precmd_functions —
// right after the exit-status capture — instead of appending it. A precmd hook
// a framework registered before nocx's runs first, so its title used to reach
// the pty BEFORE the fence that closes the run, and the runtime read the
// shell's own title as the program's and cleared it when the command ended
// (nocx-ouru5.1.1). Every installed copy must be rewritten: a shell still
// sourcing 69 loses the title its prompt draws on every command.
// 71: the bash cancel wait reads the interrupt from its own children as well as
// from the INT trap (nocx-ouru5.1.11). The trap is deferred while a foreground
// child runs, and CI captured its run being lost outright — the pane printed
// `interrupt trap: line 2: unexpected EOF while looking for matching ')'` and
// the open-question wait, which has no deadline, never ended: ^C echoed, then
// nothing. A shell still sourcing 70 can be left inside a cancelled launch.
// 72: a launch cancelled as its resolution was read no longer enrols, and the
// branch that cancels an admitted enrolment withdraws the interval that
// enrolment opened (nocx-pd55v). Both shells carry the withdrawal; the check
// that sends a launch into that branch is the launch-setup block's, which a
// PUBLISHED script never carries — so a host only ever reaches the withdrawal,
// and that block must arrive. It would not have. A bundle publishes under a
// generation made of its script version plus a digest of its agent set, and
// that equality is what makes a re-publish free: a host already holding 71
// answered `already-installed` to this build's bytes for as long as they said
// 71 — same version, same agent set, so the same generation — and the publisher
// skipped the write, leaving the host the wrapper it had. It is the VERSION
// separating the two generations (v71-… -> v72-…) that publishes the new one,
// which is why the number moves here: 71 and 72 are the same width, so the
// token itself changes no byte. Every installed copy must be rewritten: a
// shell still sourcing 71 enrols a cancelled launch and leaves the interval it
// opened live until the session's output ends.
// 73: the zsh tier's staged-descriptor close stopped redirecting the PARENT
// shell's stderr, and the bash tier closes its copy at all
// (nocx-zsh-nested-sudo-loses-stderr-qylu6). A commandless `exec` applies its
// own redirections to the shell for good, so `exec {__nocx_boot_fd}<&- 2>/dev/null`
// left a pane's fd 2 on /dev/null after an integrated sudo returned — every
// later command's diagnostics went nowhere until the pane restarted. The zsh
// close now runs inside a group; bash, which never closed the descriptor the
// staged rcfile was read from, now does, so one pane's seventh nested launch
// is no longer unable to stage. A host kept 72 until this token moves, for the
// reason the entry above states: the generation is version plus agent set, so
// neither script change could reach a host still answering `already-installed`.
// 74: publish the interrupt-safe zsh prompt writer (nocx-rbuer). An installed
// v73 would still lose OSC 133 B on an interrupted cwd announcement.
const version = "74"

// ScriptVersion is the integration script version other packages may read.
// Command discovery puts it in its cache key (internal/commandnames): the
// scripts decide what the session-local half enumerates, so a name set
// computed under one version must never be served to a session running
// another.
func ScriptVersion() string { return version }

// promptModeEnvVar is the env var that selects the prompt mode.
const promptModeEnvVar = "NOCX_PROMPT_MODE"

// promptModeMarkerOnly is the marker-only prompt mode value.
const promptModeMarkerOnly = "marker-only"

// sessionIDEnvVar is the env var for the nocx session identifier.
const sessionIDEnvVar = "NOCX_SESSION_ID"

// dirName is the directory name inside the user's home.
const dirName = ".nocx"

// versionFile is the marker file written alongside the scripts.
const versionFile = "VERSION"

// activationEnvVar is the env var the shell rc gate checks.
const activationEnvVar = "NOCX_SHELL_INTEGRATION"

// SpawnActivationEnv is what an INTEGRATED shell must have in its process
// environment before any of its own startup files run (nocx-1ebrs.8).
//
// THE WINDOW IS THE WHOLE POINT, and it is not the export the rcfiles carry.
// Every rcfile template exports this variable, but a template runs at the
// .zshrc phase — AFTER ~/.zshenv and ~/.zprofile. A terminal WRAPPER of the
// Fig family installs a pre block in ~/.zprofile and a post block in ~/.zshrc,
// and its pre block RE-EXECS THE LOGIN SHELL inside a pty of its own, keeping
// descriptors 0-2 and nothing else. Users of those wrappers guard the block
// with `[[ -z $NOCX_SHELL_INTEGRATION ]]`, which is the convention a previous
// generation of this integration established — so with the variable absent
// from the spawned shell's ENVIRONMENT the guard is false, the wrapper
// re-execs the shell, and everything nocx handed that shell (a script on a
// descriptor, for the tiers that use one) is gone in the inner one.
//
// So the value is put in the spawn's environment, by whoever decided that this
// shell is integrated, and nowhere else: `pty`'s launcher-session scrub keeps
// it out of a plain shell, so "integrated" is a fact the launch states rather
// than one a shell inherits.
//
// TERM_PROGRAM is the same fact in the conventional spelling other tools read.
// It is set here for the same reason: a tool deciding whether to hijack the
// shell asks the terminal what it is, and until this line a nocx pane answered
// with whatever the daemon inherited.
func SpawnActivationEnv() []string {
	return []string{activationEnvVar + "=1", "TERM_PROGRAM=nocx"}
}

// gateLineZsh is appended to ~/.zshrc to load the integration.
const gateLineZsh = `# nocx terminal shell integration
[[ -n "$NOCX_SHELL_INTEGRATION" ]] && source "$HOME/.nocx/shell-integration.zsh"`

// gateLineBash is appended to ~/.bashrc to load the integration.
const gateLineBash = `# nocx terminal shell integration
[[ -n "$NOCX_SHELL_INTEGRATION" ]] && source "$HOME/.nocx/shell-integration.bash"`

// scripts maps installed filename → embedded script content. Every entry is
// installed locally by EnsureInstalled and retired on remote publication; adding one means
// deciding its markers (scriptMarkers) and bumping `version`, or existing
// installs never receive it.
var scripts = map[string]string{
	"shell-integration.zsh":   zshScript,
	"shell-integration.bash":  bashScript,
	"shell-integration.posix": posixScript,
}

// rcGate maps rc filename → gate line to append.
var rcGate = map[string]string{
	".zshrc":  gateLineZsh,
	".bashrc": gateLineBash,
}
