# ADR-a4t8x1pd — Read defaults and exact approvals share the invocation policy

- **Status:** accepted (owner decision, ALX-3863, 2026-12-12)
- **Date:** 2026-12-12
- **From:** ALX-3872, `nocx-e6kmg.36`
- **Supersedes:** ADR-ag529qer, limited to the default approval requirement for the reads below.

## Context

On a clean profile, opening Services or Docker produced a delegation question.
The shared classifier had no entry for their read forms, so incomplete effect
knowledge selected the most restrictive declared effect. The same default
applies to the assistant's session commands.

## Decision

1. The shared classifier recognizes specific read subcommands of `systemctl`,
   `docker` and `podman`, read forms of `journalctl`, and static command
   lookups. These forms and the fixed `/proc/uptime` read use an observe
   permit when the observe row has no explicit decision. An explicit row
   decision, invocation refusal, scope boundary or floor can narrow that
   permit. The command must have empty stdin. A `sh -c` wrapper can inherit
   the read classification of one simple static command from the same
   allowlist, with no shell redirection.
2. A single deterministic invocation with an unknown program can be approved
   once or saved as an exact invocation under ADR-0020. It carries the effect
   under which the operator approved it. A standing answer writes only to the
   originating principal's policy. The classifier remains the source of the
   effect, and incomplete effect knowledge gives no authority to generalize
   the rule.
3. Known mutating forms, opaque shell, compound shell lines, file redirections
   and nonempty stdin require an answer for each call. The floor continues to
   refuse protected calls before approval. An approval cannot change the floor.

## Consequences

Service lists and inspector reads pass through the common effect executor
without prompting on a clean profile. Docker runtime detection must submit
simple reads separately. The compound bootstrap script in panel.5 still asks.
A command that delivers the Monitor sampler over stdin also asks until the
native sampler replaces it. Ledger attribution and principal isolation follow
ADR-anntnxdj.
