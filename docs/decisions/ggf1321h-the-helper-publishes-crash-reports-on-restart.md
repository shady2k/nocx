# ADR-ggf1321h — The helper publishes crash reports on restart

- **Status:** Accepted (owner decision, ALX-4517; recorded in ALX-4632; supersedes ADR-z48fqnay after the v0.10.4 promotable nightly cut)
- **Date:** 2026-12-19
- **Reads:** AD-8 and [ADR-8dj14q1a](8dj14q1a-only-the-current-helper-generation-admits-new-sessions.md)

## Context

`nocx-helper serve` currently supplies `debug.SetCrashOutput` with a pipe and
starts a `receive-crash-report` child to drain it. This separates the stack
from rotation of `helper.log`, but costs a resident process per serving
generation and can lose output if the pipe fills. The owner approved removing
that child and applying the 1 MiB cap at publication, not during the crash.
A process-wide file-size limit is not a substitute: it would also constrain
unrelated helper writes.

## Decision

On each local or remote `serve` start, open a fresh, empty, uniquely named
`0600` staging file in the helper's private directory and pass it to Go's
`debug.SetCrashOutput`. Do not start a child. Keep the staging file separate
from `helper.log` and its rotation. Preserve the PID and generation in the
published diagnostic, but do not use a PID or a generation name as proof of
ownership or liveness.

Use the existing filesystem locking primitives. Hold an exclusive lock on
each staging file from before it becomes eligible for scanning until after
crash output is disabled on normal exit, or until the process exits. Ensure
creation and lock acquisition cannot race with another startup's scan.
Serialize recovery under the separate crash-publication lock, not the inode
that is replaced. Examine only owned staging entries; skip entries whose
lock cannot be acquired, including files from live older generations. Hold
candidate locks through selection and cleanup. On normal exit disable crash
output before removing that instance's empty file; never replace or clear
`helper.crash.log` as part of shutdown.

On startup, select the freshest nonempty staging file of an exited process
(by last write time, with a deterministic tie-break). Publish to the single
`~/.nocx/helper.crash.log` path, reusing the existing same-directory atomic
replacement pattern: write and sync a separate `0600` file before renaming
it over the published report. For input larger than 1 MiB, retain the head
with the panic reason and the tail; count the truncation marker and metadata
against the 1 MiB limit. Bound reads as well as the published output. Only
then remove the consumed file and older eligible tails; cleanup must not
let an older leftover replace a newer published report on a later start.
If publication fails, keep both the preceding published report and the
candidate for retry. With no eligible nonempty file, leave the published
report alone. Report failures through the existing contextual logger.

Even in a crash loop there is at most one published report, `0600` and at
most 1 MiB. This is not a directory-wide bound: a raw staging file can
exceed 1 MiB until recovery, and locked files from live helpers are not
reclaimed. A stack written successfully remains on disk after process exit,
but the canonical report is updated only on the next successful startup.
This does not promise a report for failures that cannot emit a Go stack or
when the filesystem cannot accept the write.

Remove the `receive-crash-report` command, launch and reaping paths in the
same implementation change; no compatibility command or alternate receiver.
Carry forward ADR-z48fqnay's bounded `helper.log` writer, legacy-inode
handling and logging levels unchanged. `bridge` remains the sole SSH
transport; helper protocol 59 and generation admission are unchanged.
Neither the v0.10.4 charter nor the nightly contents change. Merge this ADR
and the later implementation only after the promotable v0.10.4 nightly cut
(ALX-4490).

## Constraints and checks

- **Recovery and retention.** On the built helper binary, trigger a real
  panic, restart, and verify the stack is published. Repeat with a distinct
  panic and oversized stack: verify it replaces the first report, includes
  the new reason and tail, and is the only published report, mode `0600`, at
  most 1,048,576 bytes. Verify that the temporary file itself can be larger.
- **Normal exit and concurrent generations.** Verify a clean exit removes
  only that helper's empty staging file and leaves the prior report unchanged.
  Run parallel generations against one disposable home and crash one: check
  that recovery publishes the exited helper's report without consuming or
  removing any live generation's staging file. Crash the surviving helper
  afterward and verify its own report can still be recovered.
- **Atomicity and AD-8.** Exercise a failed publish followed by retry through
  the existing filesystem seam: the previous report and pending candidate
  survive failure. Keep initialization in the helper composition path; do
  not introduce another logging service or public entry point.
- **Retirement.** Add a deterministic static CI ratchet that rejects
  reintroducing `receive-crash-report` in production command dispatch or
  launch code, with a fixture proving that reintroduction fails the gate.
  Verify on the built binary that `serve` does not spawn a crash receiver.
