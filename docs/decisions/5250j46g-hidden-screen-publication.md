# ADR-5250j46g — Pace ordinary snapshots at the owning helper

- **Status:** Proposed
- **Date:** 2026-12-15
- **Bead:** `nocx-42exh`
- **Related:** AD-1, AD-6, AD-7, AD-10, ADR-0066, ADR-0073, ADR-0083

## Context

Skipping paints in a hidden tab still pays for the emulator snapshot, encoding
and transport. Dropping ingests instead would lose terminal replies, history
and observations. Returning the last encoded snapshot while a newer screen
is pending can leave a prompt-boundary offer repeatedly requesting a revision
the helper has not published.

## Decision

The pane reports visibility on attachment and on changes, independent of
keyboard focus. The coordinator orders reports per session and checks the
current subscriber before routing to the same owner as screen resend. There
is one subscriber slot per session. Displacement revokes the old window's
authority; a replacement reports its own visibility. Unknown demand starts
at full rate. A report is a scheduling hint, never an input or resize.

The helper ingests every byte. While hidden, ordinary publications share a
200 ms interval. One non-sliding timer reads the then-current screen even if
the program goes quiet. Reveal and explicit resend flush a pending snapshot
under the runtime lock without adding a revision. Geometry and prompt
boundaries bypass pacing. Synchronized output retains its own hold and
fail-open semantics. All frames still use the same ordered screen carrier.

## Consequences

Intermediate visual states may be absent in the background. A failed hint
leaves the previous cadence until another visibility report or attachment.
No timer runs for an idle screen and no queue of deferred snapshots is kept.
The window protocol moves to 115 and the helper ABI to 59.
