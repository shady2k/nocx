# ADR-z48fqnay — The helper keeps crash reports across log rotation

- **Status:** Accepted (ALX-2945, `nocx-myakl`)
- **Date:** 2026-12-05
- **Reads:** AD-8, D22 and D26 of the remote helper design, and
  [ADR-0104](0104-a-version-change-replaces-the-coordinator-and-keeps-its-helper-sessions.md)

## Context

Several generations of the local or remote helper write to one `~/.nocx/helper.log`.
The installed macOS helper grew that file to 1.55 GB. Go also duplicates the log
descriptor to emit a panic or a SIGQUIT stack dump. A rotation by any generation
can leave that duplicate on the previous inode.

## Decision

The daemon uses the common file writer. It cuts `helper.log` above 8 MiB and
keeps about 1 MiB of recent complete lines. The request dispatcher logs routine
`session.ack` and `session.intent` entries at DEBUG and keeps their trace and
correlation IDs. Refusals remain at WARN. The bridge continues to use stderr
for diagnostics and stdout for the wire.

The runtime writes additional crash output to a nonblocking pipe. A receiver
from the same executable drains the pipe through EOF and then atomically
replaces `helper.crash.log` with at most 1 MiB. The report includes the
helper's PID and generation. An idle receiver exits on EOF without touching
the report. On normal helper shutdown the runtime closes its duplicate and
the helper gives the receiver one second to exit before sending a kill.
Nonblocking writes let the helper exit if the pipe fills or the receiver
fails. In that case the report can be incomplete or absent. Go also writes
to stderr, which a detached daemon commonly sends to `/dev/null`.

Before allowing the first rotation, the helper preserves the original inode
under `helper.legacy.log` using a hard link. Already running generations
can keep writing to that inode through their original descriptors. The helper
records the transition under a lock so restarts can rotate the new file and
leave the archive alone. It falls back to stderr when a conflicting archive
prevents it from protecting the original inode. The legacy inode can still
grow until the old processes exit. The operator can remove the archive once
all holders have exited. A rollback that starts older binaries restores
their unbounded logging policy.
