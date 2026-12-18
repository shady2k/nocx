# ADR-8dj14q1a — Only the current helper generation admits new sessions

- **Status:** Accepted (ALX-4520, ALX-4521, `nocx-single-active-helper-generation-oecxc`)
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

One document in that directory records the choice:

- `current` is the chosen helper hash, the release's `BuildIdentity`, and
  whether the helper supports `SpawnSSH`.
- `previous` contains one full record per displaced owner. It excludes the
  current owner and rejected candidates.
- `rollback` identifies the active update journal's `TxID` and the exact
  expected and restored helper hashes.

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

Before exchanging bundles back, the updater records the rollback phase and
both helper identities in the update journal. It verifies the install and swap
bundle IDs as New/Old before the exchange and Old/New afterward. Reconcile
processes this phase before any cleanup based on `OldBundleID`. If the bundles
are already exchanged, Reconcile continues without a second exchange.

The updater prepares the restored endpoint with spawn admission still held by
the current owner. It verifies the restored endpoint's readiness and confirms
the choice under the same exclusive generation lock used by activation. A
successful rollback swaps the restored and current records and records the
transaction. A repeat succeeds only when `TxID`, the expected and restored
hashes, and the restored current owner match, and the restored endpoint passes
readiness again. A different selection is left in place. The updater removes
the journal and opens the first tab only after confirmation. On failure the
journal remains for recovery and new opens are refused. Ordinary startup of a
superseded artifact cannot reclaim admission.

If the expected and restored releases ship identical helper bytes, the updater
verifies the release identity and endpoint readiness, keeps the process, and
does not call `Restore` with equal hashes. Integration tests cover this case,
an interruption after the bundle exchange, and an interruption after selection
publication.

Already running helpers shipped without admission checks keep their original
behavior until they exit. During that first transition a legacy client with an
open connection can still create shells on such a helper. Existing sessions
continue normally. The protocol stays at 59 and session inventory stays with
each daemon.

## Implementation ownership

ALX-4521 supplies selection, publication, and server admission on the target
host. ALX-4522 connects the normal local, SSH and Duplicate entry points to
that selection, preserves the existing session owner on Attach, and carries
the verified updater decision into startup.
