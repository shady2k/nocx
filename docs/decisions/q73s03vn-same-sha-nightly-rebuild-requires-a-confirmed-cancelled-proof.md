# ADR-q73s03vn — Same-SHA nightly rebuild requires a confirmed cancelled proof

Date: 2026-12-31

Status: Accepted (`ALX-5190`, Draft PR #1326; decision of the `nocx` project agent,
2026-12-31)

- **Extends, does not edit:** [ADR-0097](0097-trunk-based-releases-with-a-nightly-channel.md)
  and [ADR-cj0nt45h](cj0nt45h-a-nightly-is-retried-by-a-fresh-dispatch-when-github-assigned-no-runner.md).
- **Leaves unchanged:** `scripts/release/promotion.mjs` strictly requires
  `run.id === nightly.runId`, `run.run_attempt === nightly.runAttempt`, and
  `run.conclusion === 'success'`.

When a nightly run publishes a dated tag and then loses a proof job (`prove-macos` or
`prove-linux`) because GitHub never assigned a hosted runner, the tag is unpromotable by
`release.yml`. Automatic re-dispatch after `publish` remains forbidden by `ADR-cj0nt45h`;
instead, `retry-runner-shortage` fails loudly (`unpromotable=true`) and names the manual
recovery command with `rebuild-same-sha=true`.

An unrestricted `rebuild-same-sha` override would also rebuild an already-green, promotable
nightly on the same SHA, creating a new dated tag and moving the `nightly` alias onto a run
whose proof could itself fail or lose a runner.

**Decision.** `rebuild-same-sha=true` is a narrow recovery exception, not a general manual
rebuild switch:

1. `authorize()` rejects `rebuild-same-sha=true` off `main`, with `dry-run=true`, with
   `linux-only=true`, or with `proof-only=true`. The workflow enters `prepare` even when
   `proof-only=true` is paired with `rebuild-same-sha=true`, and guards both proof jobs
   against that pair so neither can pass on the old nightlies.
2. When `previous === sha`, `prepare()` requires the signed previous nightly's workflow run
   record (read via `readRunRecord` at `prev.runId` and `prev.runAttempt`) and allows the
   rebuild **only** when `retryPlan()` classifies that run as `unpromotable` (`publish`
   succeeded, at least one job was cancelled with GitHub's hosted-runner shortage annotation,
   no real failure, and no unexplained cancellation). An already-green run, a human
   cancellation, a real failure, or a missing run record is refused loudly.
3. When `previous !== sha`, the normal product predicate stays intact; if nothing product-shaped
   changed (or no release can be built), `prepare()` fails loudly instead of exiting green as
   a no-op.
4. `stageHelperStore` keeps requiring the checkpoint UTC minute to advance, so a recovery
   rebuild runs in a later UTC minute than the cancelled publication.
