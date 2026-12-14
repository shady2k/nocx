# ADR-ywk3pv0w — EffectPolicy authorizes privileged panel commands

**Status:** Proposed (2026-12-14, ALX-4058, `nocx-panel-sudo-effect-policy-8c2sm`)

**Extends:** ADR-ag529qer and ADR-hwb0xwz0, under AD-1, AD-4, and AD-8.

## Context

The signed v7 panel used a separate list of privileged argv tied to named applets. The list
excluded the shell invocation that backs up root's crontab before replacing it and made the
bridge a second authority for effects alongside the shared permission policy.

## Decision

`panel.exec` uses the `server-panel` principal and its existing EffectPolicy for both
argv and shell lines. The bridge carries a single `privilege: "root"` marker. The executor
checks the original shell source with the shared raw command floor and checks the parsed
inner invocation with the same floor used for other commands. If the source cannot be
read by the invocation parser, it refuses the operation before approval.

The protected panel floor checks every canonical word for shell and interpreter
names. It strips grouping punctuation, takes the first whitespace-delimited
field and matches the case-folded basename against `sh`, `bash`, `dash`, `ash`,
`ksh`, `zsh`, `fish`, `csh`, `tcsh`, `eval`, `exec`, `source`, `su` and
`runuser`. It also refuses the dot builtin in command position. A match refuses
the operation before confirmation and helper dispatch. This rule can refuse a
word used as data. It checks interpreter names visible to the canonical parser.
Stdin remains available to clients that take data directly, such as crontab
and the editor's root-save command.

Protected invocations use the delegate effect and ask every time, including when a
matching permit is saved. The approval presents the complete invocation. Each approval
can mint a single host-bound grant covering the operation, actual sudo argv, and the
SHA-256 of stdin. The helper consumes the grant before starting sudo. As specified in
ADR-hwb0xwz0, sudo may complete without asking for a password if host policy permits it.
When it requests a password, the existing nocx askpass relay supplies the answer.

The davish panel adapter submits its `UseRoot.Run` requests through the authenticated
bridge. Its `State` allows the applet to submit to nocx for a decision. Database
`Root.Prepare` requires a split between the elevated database client and the user's
archive I/O and returns `CMD_NEEDS_ROOT` pending ALX-4062.

## Consequences

The signed pair uses bridge v8 and the coordinator uses helper ABI 58 and protocol 113.
The component floor is `1.16.2-panel.10`. The panel and helper must speak the updated
wire versions before the new privilege marker can be used.
