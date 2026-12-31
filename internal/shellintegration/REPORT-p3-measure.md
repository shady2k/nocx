# P3 publisher measurement

This report records the fixed publish footprint measured by `TestMeasuredMaximumIsStill`
in `publisher_measure_test.go`. The test measures production bundle bytes written through
the filesystem seam and counts calls across publish paths.

## Current maximum

- Maximum filesystem-seam calls per publish: **63**.
- Maximum bytes written per publish: **94,280**.
- Measured worst path: replacement plus sweep, with the launch carrier absent.
- Fault position used for the reported worst case: `remove#4`.

The 2026-10-16 measurement is 518 bytes below the previous 86,535-byte maximum. The
reduction comes from removing the redundant one-time waiting-question text from the bash
and zsh shell wrappers (nocx-xn63t.4.2). The filesystem-call maximum did not change.

The later 2026-10-16 measurement is 980 bytes above that 86,017-byte figure. The growth
comes from the bash and zsh wrappers installing their Ctrl+C trap for the whole agent
enrolment instead of only the wait for a question, and from closing an interval a cancel
lands on after admission (nocx-xn63t.6.29). The filesystem-call maximum did not change.

The 2026-10-18 measurement is 64 bytes above that 86,997-byte figure, at 87,061. The growth
is the launch state a spawned worker's tool surface needs: the shell records the
`tool_surface` classification beside `local`, clears it with the rest of the launch state,
and stages the private MCP config on it. Both wrappers carry it, so both moved
(nocx-xn63t.6.49). The filesystem-call maximum did not change.

The later 2026-10-19 measurement is **700 bytes above** that 87,203-byte figure, at **87,903**.
The growth is the zsh tier's new delivery (nocx-1ebrs.8): the typed `. /dev/fd/3` bootstrap is
gone, and a transient `ZDOTDIR` phase now runs before any user code - it reads the two bearer
values off descriptor 3 and closes it, moves the lifecycle descriptor to zsh's first free
descriptor above 10, and replays the three phase files from the user's own. That is the
deliberate trade: a bootstrap no user startup file can break, and a line the person never sees.
The filesystem-call maximum did not change.

The 2026-10-19 measurement is 142 bytes above that 87,061-byte figure, at 87,203. The growth
is the cancel trap moving into one helper the launch resolution and the enrolment are both
run under, so an interrupt during the resolution is the cancel too instead of an aborted
wrapper with no sentence (nocx-xn63t.6.30). Both wrappers carry the helper; what they lose is
each enrol's own copy of the trap dance, which is why the move is smaller than the helper.
The filesystem-call maximum did not change.

Keep these values in sync with `measuredMaxPublishCalls` and `measuredMaxPublishBytes` in
`publisher_measure_test.go`. Update this report and both constants whenever the measured
maximum changes.

The 2026-10-20 measurement is **299 bytes above** that 87,903-byte figure, at **88,202**,
and it moves with the launch carrier's new terminal outcome rather than with a generation
script's growth: the bootstrap's markers now travel in a private OSC instead of as lines of
text (nocx-1ebrs.22), which is one printf in the carrier, and `extdebug` moved out of bash's
startup and into the first prompt with the guards that keep the move inert under a person's
`set -e` (nocx-1ebrs.23), which is a function and two guards in each wrapper. The
filesystem-call maximum did not change.

The 2026-10-24 measurement is **10 bytes above** that 88,202-byte figure, at **88,212**.
The shared Bash rcfile template now reserves the pre-startup tool-token reader slot
(nocx-1ebrs.21). Its empty remote form adds a newline, which is escaped in the launch
carrier and measured again when that carrier is published. The local bearer itself
never enters the published text. The identical measurement on `origin/main` before
this change remains 88,202 bytes, and the filesystem-call maximum remains 63.

The 2026-10-25 CI measurement (run `40186714654`, job `121149032510`,
`TestMeasuredMaximumIsStill`) is **1,718 bytes above** 88,212, at **89,930**.
The growth is the Bash/zsh same-owner lifecycle guard and Bash's idempotent
hook captures (nocx-5qa8h). The archive and client stack are unchanged. The
worst path and maximum of 63 filesystem calls are unchanged.

The next CI run (`40188458844`) measured the fork-send ownership guard at
**90,434 bytes**, still **63 calls**. That is the footprint of `6fafa80a9`,
not of the later in-band correction.

CI run `40189752017`, job `121158149486`, then measured the corrected scripts
at `bab4ae8eb`: **90,596 bytes**, still **63 calls**. This supersedes both
snapshots above: **+2,384 bytes** over v0.7.0's 88,212. All growth is shell
script code: the idempotence guard, ownership predicate, fork isolation and
in-band address lifetime correction. The archive and client stack are unchanged.
The worst path remains replacement plus sweep with the launch carrier absent,
at fault `remove#4`. All functional tests in that CI job passed; its only
failure was the stale measured-byte constant, updated with this report.

CI run `40226370660`, job `121268634002`, measured the final scripts at
`452281925`: **91,008 bytes**, still **63 calls**. This is **412 bytes above**
90,596. The growth is injected shell code (nocx-1kejz.2): startup reserves the
legacy loader latch, the sourced script records its own version, and Bash
parses its own quoted trap declarations instead of stripping quotes with text
replacement. The archive and client stack are unchanged. The worst path remains
replacement plus sweep with the launch carrier absent, at fault `remove#4`.
`TestInjectedBashStartupPreservesUserExitTrap` and all other functional tests
in this job passed; only the stale byte constant failed. This report and the
constant are updated together from that observed final-tree measurement.

The 2026-10-29 measurement on branch `fix/nocx-1ebrs-66-1-18-lane-diagnostics`
is **1,022 bytes above** that 91,008-byte figure, at **92,030**, and keeps the
**63**-call maximum. The growth is the Bash tier's prompt-hook probe
(nocx-1ebrs.66.1.18): a `PROMPT_COMMAND` element installed after ours runs
outside the prompt window, where the command-start latch is armed, so the
preexec wrapper now asks whether the line it is about to announce is one of
the prompt hooks and returns without spending the latch when it is. Only
`nocx.bash` moved; `nocx.zsh` and `nocx.posix` publish the same bytes, and the
worst path is unchanged. The source file grew by more than the measured
figure because the comment explaining the probe is stripped at publish time.

The 2026-10-30 measurement on branch `fix/ssh-zsh-eval-parse-error` is
**306 bytes above** that 92,030-byte figure, at **92,336**, and keeps the
**63**-call maximum. The growth is the grant-refusal guard (nocx-40rlu): the
Bash and zsh tiers' grant reader now matches the `bootstrap` field before
slicing it out, because a refused grant OMITS the field on the wire
(`bootstrap,omitempty`) and the unconditional slice handed the ssh branch the
whole frame to eval - the parse error that ate every typed ssh. Both tiers
carry the same guard; `nocx.posix` was already correct, and the worst path is
unchanged.

The zsh agent-launch cancel wait's MONITOR-off guard (nocx-6o5xe) measured
**92,357 bytes**, 21 above the 92,336 figure, and keeps the **63**-call
maximum. The growth is one published line, `unsetopt monitor`, in
`scripts/nocx.zsh`: with job control on, the terminal's foreground group
during the wait is the `sleep` child, and an interrupt in the gap after that
child exits reached no process, leaving the open-question wait (which has no
deadline) unended. The Bash tier already had its equivalent (`set +m`); only
the zsh tier moved, and the worst path is unchanged.

The 2026-11-05 measurement on branch `fix/nocx-atpw5-1-42-ctrlc-resolution` is
**592 bytes above** that 92,357-byte figure, at **92,949**, and keeps the
**63**-call maximum. The growth is the launch's cancel fact (nocx-atpw5.1.42):
the wrapper keeps one cancel fact for its whole resolution, because the
resolution and the enrolment each arm an INT trap and each arm resets its own
window flag — so an interrupt landing between the two windows was forgotten and
the agent started. Three published lines per script tier carry it: the trap
body sets the fact, the check after the enrolment prints the cancel sentence,
and `__nocx_agent_launch_exec` refuses to run the agent on it. `nocx.bash` and
`nocx.zsh` both moved; `nocx.posix` did not, and the worst path is unchanged.

The 2026-11-09 measurement on branch `fix/nocx-evj4b.1.5-mac-sshd` is **50 bytes
above** the 93,166-byte figure the test already asserted, at **93,216**, and
keeps the **63**-call maximum. (This bullet moves with it, 92,949 → 93,216: it
had been left one measurement behind, at the figure the zsh end-of-run hook
replaced.) The growth is the snapshot job's terminal handback: both script
tiers' background job now gives the terminal up before it runs — `</dev/null`
plus a subshell-level `2>/dev/null` in `scripts/nocx.bash` (22 bytes), and
`</dev/null >/dev/null 2>&1` on `scripts/nocx.zsh`'s job (28 bytes). A
background job inherits the shell's descriptors, the pty among them, and a job
still holding it after the shell exits keeps the SESSION alive, because sshd
ends a pty session by draining that pty. No file is added, removed or written
twice: the call count is unchanged.
The 2026-11-09 measurement on branch `fix/nocx-ouru5.1.11-ctrlc`, on a tree that
already carries the snapshot job's handback above, is **614 bytes above** that
93,216-byte figure, at **93,830**, and keeps the **63**-call maximum. The growth
is the interrupt's second witness (nocx-ouru5.1.11): a cancel window's wait no
longer trusts the INT trap to have run. bash defers a
trapped interrupt while a foreground child runs, and CI captured the trap's own
run being LOST — `bash: interrupt trap: line 2: unexpected EOF while looking for
matching ')'` — after which the launch's open-question wait, which has no
deadline, never ended: the pane showed `^C` and nothing else for as long as the
test watched. The wait's children now report the interrupt themselves (a child
killed by SIGINT is 130, recorded by `__nocx_agent_note_int` after every
`sleep 1`, after the probe, and after the frame read). `nocx.bash` moved by the
helper, its three call sites and the flag that scopes them; `nocx.zsh` did not
(its wait polls with the `zselect` builtin and starts no child whose death could
be read), `nocx.posix` has no launch window, and the worst path is unchanged.

The 2026-11-16 measurement on branch `fix/nocx-a62cl-6-5`, on the tree above, is
**121 bytes above** that 93,830-byte figure, at **93,951**, and keeps the
**63**-call maximum. The growth is the lifecycle handshake's wait in
`nocx.bash` (nocx-a62cl.6.5): its bound is now elapsed seconds from bash's own
`$SECONDS` counter rather than ten rounds of a forked `sleep`, and it polls in
50 ms slices for the first second and 250 ms after that, so a frame written late
is noticed as soon as it arrives; the length prefix of an incoming frame is read
by a single `od -An -tx1 -N4` instead of a `dd | od | tr` pipeline, which removes
two forks, and their silence, from the path between `hello` and `prompt_ready`.
The zsh tier polls with `zselect` and starts no child; `nocx.posix` has no
launch window. The worst path remains replacement plus sweep with the launch
carrier absent, at fault `remove#4`.

The same day the length prefix went back to `dd bs=1 count=4 | od` (**93,965**,
+14): `od -N4` reads through stdio, so on a socket it consumed the frame's body
with its header, and on macOS a nested bash child under fish sent `hello` and
never `prompt_ready` (ci-mac, PR #831). The elapsed-time wait is kept; the
63-call maximum is unchanged.

The 2026-11-20 measurement (nocx-pd55v) is **398 bytes above** that
93,965-byte figure, at **94,363**, and keeps the **63**-call maximum. The growth
is the cancelled launch that used to enrol anyway: the branch that cancels an
admitted enrolment withdraws the interval that enrolment opened instead of
leaving it live until the session's output ends, and that withdrawal has a copy
in each script. It is **199 bytes in `nocx.bash`** (41,930 -> 42,129) and **199
in `nocx.zsh`** (34,460 -> 34,659) — per-file figures from TestMeasureBundleBytes
on this tree and on `01e36c206`, and 199 is what the comment stripper leaves of
the block: the `if (( __rc == 0 ))`, the withdrawal frame, the read of its answer
and the `fi`. The comments beside it are prose and never publish. The other half
of the fix — the check of the interrupt recorded while the resolution's answer
was read, which is what sends a launch into that branch at all — adds **nothing**
to these bytes: it lives in the launch-setup block, and a published script does
not carry that block's local form at all, because `agents.go` substitutes the
published form (a plain local/valid/ticket assignment) for the same marker. Two
tiers pay for the withdrawal; no published tier pays for the guard.

The script version moved **71 -> 72** with the same fix, and that is not a byte
move: `version` is embedded in the delivered scripts at the same width, and the
bundle's own size is unchanged at **94,363** with **63** calls, re-measured on
the 72 tree. What the bump buys is arrival. A bundle publishes under its version
plus a digest of its agent set, and a host reconnected to with the same agents
enabled answered `already-installed` to a 71 bundle — the generation matched, so
the publisher wrote nothing and the host kept a wrapper that enrols a cancelled
launch. Nothing in the measurement can see that, because the bytes the
measurement publishes are the bytes a re-publish of the same generation never
sends. The worst path is still replacement plus sweep with the launch carrier
absent, at fault `remove#4`.

The second 2026-11-20 measurement (nocx-pd55v, the re-review) is **216 bytes
below** that 94,363-byte figure, at **94,147**, and keeps the **63**-call
maximum. The block the version above delivers called two helpers that
publication strips — the ticket release and the launch-state clear both live in
the stripped launch helpers — so the branch a host reaches answered
`command not found` into the person's remote shell, twice, at the one moment
this delivery exists for. That teardown is the resolution's: a published
wrapper carries no ticket to release and no state to clear. It is a statement
marker now, like the setup block's, so a published script carries no call at
all: **108 bytes removed from each** of `nocx.bash` (42,129 -> 42,021) and
`nocx.zsh` (34,659 -> 34,551), per-file figures from TestMeasureBundleBytes on
this tree and on `715816ee4`. Both tiers lose the same three lines — the cancel
in the cancelled-enrolment branch, the clear below it and the clear on the
agent's return — because both carry the same wrapper. The local pane's bytes
are unchanged: a marker renders the statement for one delivery and nothing for
the other, so the pane a person sits in front of pays neither way. The worst
path is still replacement plus sweep with the launch carrier absent, at fault
`remove#4`.

The 2026-12-08 measurement (nocx-zsh-nested-sudo-loses-stderr-qylu6) is **50
bytes above** that 94,147-byte figure, at **94,197**, and keeps the **63**-call
maximum. Both tiers moved: `nocx.bash` 42,021 -> 42,066 and `nocx.zsh` 34,551
-> 34,556, the bundle's own files on this tree. The five bytes in `nocx.zsh` are
its staged-descriptor close running inside a group,
`{ exec {__nocx_boot_fd}<&-; } 2>/dev/null`, because a commandless `exec`'s own
redirection belongs to the shell for good — the parent's stderr stayed on
`/dev/null` after an integrated sudo returned, and every later command inherited
it. The forty-five in `nocx.bash` are a close the bash tier never had:
`eval "exec ${__nocx_boot_fd}<&-"` after the launch, so the parent's copy of the
staged rcfile descriptor no longer survives the launch. Comments are stripped at
publish, so neither number is a comment. The worst path is still replacement
plus sweep with the launch carrier absent, at fault `remove#4`.

On 2026-12-19 (`nocx-rbuer`), the interrupt-safe prompt writer in `nocx.zsh`,
including the snapshot hello, added 83 published bytes.
`TestMeasuredMaximumIsStill` measured **94,280**
bytes and **63** filesystem calls on the same replacement and sweep path,
with the launch carrier absent and the fault at `remove#4`.
