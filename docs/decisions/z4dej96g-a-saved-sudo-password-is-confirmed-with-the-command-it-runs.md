# ADR-z4dej96g — A saved sudo password is offered for confirmation, not inferred from an account

- **Status:** Accepted (owner's decision, 2026-12-07, `ALX-3131`; implemented in `ALX-3134`; supersedes ADR-nh7v6ga1 and the lookup key of ADR-07f6fdxw)
- **Date:** 2026-12-07
- **Related:** [ADR-07f6fdxw](07f6fdxw-sudo-passwords-have-a-separate-vault-kind.md), [ADR-hwb0xwz0](hwb0xwz0-remote-askpass-is-an-explicit-invocation.md), [ADR-tjxv83z6](tjxv83z6-a-sudo-password-travels-one-host-owned-ticket-and-the-boundary-is-the-uid.md), [ADR-0032](0032-the-vault-raises-its-own-unlock.md), [AD-6](../architecture.md#architectural-decisions).

## Context

ADR-nh7v6ga1 recorded that the remote `askpass` helper cannot prove which account
`sudo` is authenticating: the helper's UID identifies the **invoker**, and
sudoers chooses the authentication account independently of it. From that it
refused any saved candidate on the remote path and asked for a manual password
on every challenge. `PR #1001` shipped exactly that: the Vault could store a
`sudo-password` row bound to an endpoint and an account (`ADR-07f6fdxw`), and
nothing on the remote path ever looked one up.

The consequence was a fixture in the shipped product: a person who saved a sudo
password for a host typed it again on every `sudo`, into a field nocx had just
made safe — while the whole point of the stored row was that they would not
have to. The owner decided on 2026-12-07 (`ALX-3131`) that the demand for proof
of the authentication account is withdrawn, and that the unknown account is
answered by **the person**, not by the backend.

## Decision

The remote sudo card offers a saved sudo password for confirmation, in three
branches:

1. **No saved sudo password for the live endpoint** — the card is the manual
   field, exactly as `PR #1001` left it.
2. **A saved sudo password exists** — the card shows the command that will run,
   the host, and the account the stored row was bound to, and offers
   **Use saved password** beside **Enter password manually**. Nothing is
   submitted by the card's appearance: the material is released only by the
   person's answer.
3. **The saved password does not work** — the same sudo challenge comes back as
   a manual field, with no second offer of the same secret, on the same
   command attempt and with no second launch.

The lookup key changes from `(endpoint, account, kind)` to the **live endpoint**
plus a uniqueness rule: a row is offered only when exactly one `sudo-password`
row is bound to the host and port the helper ticket was opened on. The account
in that row is shown as the expectation being confirmed — never as a derived
fact. Two rows for one endpoint mean two accounts, and choosing between them
would be exactly the inference ADR-nh7v6ga1 forbade, so nothing is offered and
the card asks for manual input. A row is still bound to its account at the
Vault write boundary, and rotation still invalidates an earlier approval
(ADR-07f6fdxw); what changes is only how a live challenge finds a row.

The proof ADR-nh7v6ga1 asked for is not replaced by a weaker one. It is
replaced by a different question: the person confirms **the command, the host
and the account the row was stored for**, before any material moves. If the row
was saved for another account or another policy now applies, sudo rejects it and
branch 3 follows.

Three mechanisms make branch 3 true rather than aspirational:

- **Only the first challenge of a ticket carries the offer.** A ticket is one
  command attempt (ADR-tjxv83z6). sudo asking a second time on it is sudo
  refusing what it was given.
- **A refused revision is remembered** for the life of the coordinator, keyed by
  the secret's revision. It is offered again only after rotation produces a new
  revision. The set is bounded, and forgetting an entry can cost one
  unnecessary confirmation — never a wrong answer.
- **A release that fails** (sealed Vault, deleted or rotated row) re-presents the
  same challenge as a manual field. The failure is not silently swallowed and
  the card never falls back to a different secret.

The material still crosses exactly one boundary: Vault → coordinator → the
one-use ticket of the `askpass` process that asked (ADR-hwb0xwz0). It never
enters the renderer, the answer frame, the PTY, scrollback, history, the model's
context, or a log. The renderer's answer is a confirmation (`outcome: "saved"`)
and carries no bytes; the backend reads the exact revision it offered, after the
answer, and never before it (ADR-0032).

The local protected prompt is unchanged: it already knows the account, and this
record is about the remote card whose account is not knowable.

## Consequences

A saved sudo password now works on a remote host, and the account mismatch that
ADR-nh7v6ga1 could not resolve becomes a visible, answerable question instead of
a refusal to offer anything. The negative cases stay hard and tested: a login
password is never a sudo candidate, an endpoint with two rows offers nothing, a
card cannot confirm a row it did not carry, and the secret appears in no
terminal stream, log or model request.

The remote sudo surface gains a field on `session.sudoPasswordRequested` and an
answer outcome on `session.sudoPasswordResolved.params`, so the coordinator
protocol moves (v81). The control that a stored password is one attempt rather
than a standing authorization is unchanged: every challenge asks again.

What this record does not license is inferring an account anywhere. If a future
surface can obtain a structured, trustworthy authentication account for the live
challenge, that row may be preselected; until then the person is the authority,
and the card says so.
