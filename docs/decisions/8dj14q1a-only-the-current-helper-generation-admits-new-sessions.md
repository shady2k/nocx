# ADR-8dj14q1a — Only the current helper generation admits new sessions

- **Status:** Proposed (ALX-4520, ALX-4521, `nocx-single-active-helper-generation-oecxc`)
- **Date:** 2026-12-17
- **Related:** ADR-0104, AD-6, AD-7, AD-8

## Context

App upgrades leave each live shell with the helper that owns its PTY.
Previously, a coordinator with an open connection could also ask that older
helper to start another shell. `StopDaemon` refused when sessions were active,
which correctly protected the old shells but left new-session admission open.

## Decision

The helper account's existing machine-specific lock directory holds an ordered
record of activated generations. After startup initialization, the candidate
binds its endpoint and publishes its generation while holding the exclusive
lock. Binding or writing before publication can fail without advancing the
record. A second process that loses the endpoint keeps the existing selection.
The current generation can restart. The record also prevents a previously
superseded executable from making itself current by starting again.

Both spawn handlers hold a shared lock from the current-generation check until
the existing spawn operation finishes. Publication therefore waits for an
already admitted spawn to register its session or fail. Once publication
commits, an older generation answers new spawn requests with the existing
`draining` refusal even over an open channel. This applies to a Unix socket
and to the same socket reached over a bridge. Ending an attachment, a session,
or a filesystem write continues to use its existing owner and lifecycle.

A failure before publication leaves the previous generation current. After
publication the new generation remains selected if its daemon exits, so a
restart of that generation can serve new sessions again. Previous generations
continue to serve their existing sessions until their final close or expiry.
A binary that was shipped before this change applies its original admission
behavior until its process exits. The check adds no protocol operation or
version and keeps session inventory in its existing owner.

## Open constraints

The local and deployable artifacts of a single release have different content
hashes and both can be used on the same host and account. The Linux probe showed
that the deployable artifact can take admission from the local artifact while
the local coordinator still routes its new panes to the local executable. A
raw hash is insufficient to settle that routing decision.

The window opens its initial pane before it certifies an update. A restart with
the previous coordinator and artifact can therefore follow a helper activation.
The Linux rollback probe found that a fresh coordinator using the previous
artifact could no longer open a pane. Restoring a coordinator needs a supported
way to select the current helper again, with a transition distinct from a stale
client opening another connection. Both constraints are pending review before
this decision can be accepted.
