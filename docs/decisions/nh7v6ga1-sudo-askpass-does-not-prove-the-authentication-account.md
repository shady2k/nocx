# ADR-nh7v6ga1 — Sudo askpass does not prove the authentication account

- **Status:** Accepted (ALX-3101; clarifies, does not supersede ADR-07f6fdxw)
- **Date:** 2026-12-07
- **Related:** [ADR-07f6fdxw](07f6fdxw-sudo-passwords-have-a-separate-vault-kind.md), [ADR-hwb0xwz0](hwb0xwz0-remote-askpass-is-an-explicit-invocation.md), [AD-6](../architecture.md#architectural-decisions).

## Context

PR [#1001](https://github.com/shady2k/nocx/pull/1001) delivered the protected manual remote `sudo -A` prompt. On system sudo (ALX-3084), the askpass process ran as the invoking user under both `!rootpw` and `rootpw`. The UID identifies the invoker, not the account sudo authenticates. [Sudoers selects the authentication account](https://github.com/sudo-project/sudo/blob/main/plugins/sudoers/check.c#L38-L76) independently; [askpass receives the prompt text](https://github.com/sudo-project/sudo/blob/main/src/tgetpass.c#L299-L329), not a structured account identity. A password rejected by sudo has already been released to sudo.

## Decision

For the existing remote askpass path, show the host and command, mark the authentication account unverified, and accept a manual answer on the existing one-use ticket. Do not look up or read a saved candidate. Do not infer an account from the SSH login, UID, prompt text, or terminal output. No change to the Vault binding or dialog contract is needed.

An endpoint declaration in a profile, secret record, or dialog can describe an expectation, not verify a live challenge: sudo policy can change independently. `sudo -l` is a different operation with its own authentication rules (`listpw`); an unqualified listing need not reflect command-specific defaults. Even if a command-specific listing succeeds, it does not attest to the active challenge or bind its result to that challenge. Do not add a probe or a parser for listing output.

## Consequences

People type the password for every actual challenge on this path; a cached or password-free invocation still opens no dialog. Revisit saved confirmation only if a trusted, structured source from the active sudo policy can identify the authentication account for the exact live request on the verified SSH route, before candidate lookup. Reuse the existing dialog and Vault binding, and revalidate the request and the exact secret revision on approval before release. A controlled fixture proves only its own policy; the negative case must prove that an unknown or different account does not offer the original candidate or read its material.

This record describes the security boundary and does not change the `v0.10` release acceptance criteria.
