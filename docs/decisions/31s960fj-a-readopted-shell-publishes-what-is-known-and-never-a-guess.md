# ADR-31s960fj — A re-adopted shell publishes what is known, and never a guess

- **Status:** Accepted (2026-12-05, ALX-2897 / ALX-2882, bead `nocx-btsii`; the
  contract decision was taken in ALX-2896 before the implementation; protocol
  69 → 70)
- **Date:** 2026-12-05
- **Reads, does not change:** AD-1, AD-4, AD-6, AD-7, AD-9;
  [ADR-ba6xet1b](ba6xet1b-a-connection-fact-has-one-owner-and-a-check-keeps-it-that-way.md)
  — the backend stays the one owner of a connection fact, and this record only
  says what that owner publishes about a shell it took back
- **Enforced by:** `internal/panedriver` (the fence and the two publication
  paths), `contracts/pane.connection.schema.json` and the renderer's
  `parsePaneConnection`

## Context

A pane whose shell is the person's own `ssh` process is a connection too, and a
coordinator restart has no open order to publish it: the process was forked by a
coordinator that is gone and the daemon kept the PTY. A real report
(`v0.9.3-nightly.202612042130`, `nocx-btsii`) showed the shape of getting it
wrong twice.

The first fix published the process fact only when the durable route recorded
_why_ system `ssh` owned the pane, and hid the head above a live shell when it
did not. Rows the shipped nightly had already written recorded no cause — the
field did not exist when they were written — so the tab came back with a live
`htop` and no observation at all: `ConnectionHead` stayed on `Connecting` with
its spinner for the life of the tab. Hiding the head turned the spinner off and
left the pane with no status, which is the same absence with better manners.

Two more defects came out of the same review. Two restored plain tabs were both
named `plain:0` (the id was the generation the selection replaced, and a cold
start has none), so the second tab overwrote the first tab's reason, helper axis
and pane list, and a later bind of the second deleted a connection the first was
still riding. And an adoption that finished late could replace the binding of a
newer open — the write had no fence, so a slow attach could move a pane away from
the shell somebody was already using.

## Decision

**A re-adoption publishes the shell it took back, and never nothing.** The
daemon's launch record (`Launch.PlainSSH`) is what proves the process; the
durable route may or may not say why. So:

- `plain` carries its cause as an **optional** member. A row that recorded one
  republishes it; a row that recorded none publishes `Plain SSH` and no cause.
  The renderer states the absence instead of inventing one.
- A shell that is **alive while this backend could not confirm its transport** —
  an ordinary SSH pane whose rebind was refused — publishes
  `transport: {state: "unknown"}` with the helper axis `unavailable` /
  `transport-unverified` / no action. `connected` would be an invented success,
  `ended` an invented loss, and publishing nothing is the spinner this record
  exists to remove. A helper fact for the same session that is not `unknown`
  wins: the owner answered, and a later note may not lower it.
- A `plain` connection is named by **the session the daemon forked**
  (`plain:<sessionId>`), not by a generation. Two restored tabs are two
  processes and get two ids; a repeated recovery of the same shell keeps its id,
  so panels and the renderer that already know it are not renumbered. An
  unconfirmed shell uses `unverified:<sessionId>` and is never pooled, because
  nothing may ride a connection nobody described.
- **Every write a re-adoption makes is fenced by a capture taken before it does
  any work** — the token of the pane's binding _episode_, checked by the driver
  under its own lock, together with the session the pane already shows and the
  backend incarnation that minted it. A pane a newer open has bound is not the
  late attempt's, and its refusal publishes nothing. The token is not the
  generation, and that is the whole of its point: a pane an open bound and then
  closed is _absent_, which a generation reads as zero — the same answer as a
  pane nobody has ever touched. So the token outlives the binding, and a closed
  pane is not a cold start.

The renderer keeps no second model: it draws the four branches the contract now
admits, and a live shell takes input in `unknown` as it does in `connected` —
the process exists, and what is missing is a fact about what carries it, not the
shell.

**Protocol 69 → 70.** An older client refuses a `plain` notification with no
reason and any `unknown`, because its transport branch is closed — it falls back
to the states it knows, which is a missing observation rather than a wrong one;
the takeover that follows a rebuilt nightly is unaffected (ADR-kct3t8h6 compares
the build before the protocol). No helper protocol change, no RPC, no poll and no
timeout: one driver call per restored pane.

## Alternatives

**Hiding the head over a live shell** (what the first fix did) is not an answer:
it removes the spinner by removing the status, and a pane nobody can read is what
the owner reported. **A synthetic reason** — the first fix's other half, refusing
to publish without one — is worse: the reason is a closed set precisely so that a
surface may state it as fact, and a coordinator that guesses would describe the
route by which a pane reached a host it never resolved. **A new RPC or a
`pane.connection` re-request** would give the renderer a second way to ask a
question the backend already answers on its own path.

## What the next person inherits

The renderer's parser restates the schema branch by branch, so a state or a
helper reason added to the contract without it is dropped in the window while
every Go test passes. `unknown` is not a stage of a dial and carries none of its
fields; if a future surface wants to say more about a shell nobody confirmed, the
fact has to be found first, not the sentence.
