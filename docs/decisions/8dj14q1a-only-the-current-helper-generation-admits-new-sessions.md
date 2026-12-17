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

The existing machine-specific `GenerationLockDir` scopes new-session admission
to the target host and OS account. Local and SSH entry points both consult the
selection on that host. It names one endpoint identified by the content hash of
its executable. An exact release build identity associates that release's local
and deployable artifacts even when their content hashes differ. The identity
comes from the release supplying the artifact because signed helper bytes can
be reused across releases.

The SSH-capable local helper serves both `Spawn` and `SpawnSSH`. Within a
release, a ready local helper can take over from a deployable helper. On an
SSH-only host the deployable helper remains the owner. Where an SSH-capable
helper is selected, a deployable candidate leaves it selected even when the
candidate is from a newer release. The caller can report that a suitable
artifact is needed before switching generations.

A candidate initializes, binds its endpoint, and publishes while holding the
exclusive generation lock. A failed bind or a write that fails before
publication leaves the previous selection intact. The selection survives daemon
exit and ordinary startup may restart the selected artifact. A superseded
artifact cannot use ordinary startup to reclaim admission.

Both spawn handlers hold a shared lock from checking admission until the spawn
registers its session or fails. After publication an older helper answers new
spawn requests with the existing `draining` refusal, including over already
open connections. The caller can resolve again after an explicit refusal
before creation. A timeout leaves the creation outcome unknown. Local open,
SSH open, and Duplicate resolve the selected endpoint for each new session.
Attach recovers through the original session owner, including after a
connection is lost. Previous helpers retain their shells until close or expiry.

A verified updater rollback can request a compare-and-swap from the exact
expected selection to the restored artifact. The candidate must be ready
before publication. The updater completes admission before clearing its
exchange journal or opening the first tab. Repeating the same confirmed
transaction is idempotent. A transaction that observes another selection
leaves it in place. Failed verification or publication preserves the journal
for recovery. Starting an old executable or reaching its socket by itself
cannot authorize a rollback.

Already running helpers shipped without admission checks keep their original
behavior until they exit. During that first transition a legacy client with an
open connection can still create shells on such a helper. Existing sessions
continue normally. The protocol stays at 59 and session inventory stays with
each daemon.

## Integration pending

ALX-4521 supplies selection, publication, and server admission on the target
host. ALX-4512 owns connecting the local and SSH coordinators and Duplicate to
that selection, preserving the session owner for Attach, and carrying the
verified updater decision into startup. The durable record format and journal
handoff remain proposed pending coordinator agreement. The server and bridge
tests exercise both artifact start orders and explicit rollback admission.
The integrated tests need to exercise the normal client entry points and the
verified bundle exchange before the first tab.
