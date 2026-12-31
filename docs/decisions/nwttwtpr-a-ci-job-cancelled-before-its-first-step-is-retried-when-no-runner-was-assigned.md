# ADR-nwttwtpr — A CI job cancelled before its first step is retried when no runner was assigned

Date: 2026-12-23

Status: Accepted (ALX-5044, `nocx-cl16d`; extends ADR-cj0nt45h's runner-shortage rule to standalone CI; supersedes nothing)

A GitHub macOS runner shortage repeatedly cancelled `ci-mac` (and nightly's
macOS jobs) before the first step: the job ended `cancelled` with `steps: []`
and the check-run annotation _"The job was not acquired by Runner of type
hosted even after multiple attempts"_. On 2026-12-09, PR #1042 lost four
`ci-mac` jobs in one afternoon; on 2026-12-23, three cancellations happened
within two hours (`run 51313285336` on PR #1299, `run 51306881327` and
`run 51303160044` in Nightly). Every other job was green, the pull request
was blocked on a check whose log was empty, and a person had to re-run the job
by hand after the run completed. Nightly already answers this for its own
publication by re-dispatching a fresh run (ADR-cj0nt45h), but a pull request
has no equivalent.

**Only a job GitHub never started for want of a runner is retried.** The
companion workflow `.github/workflows/ci-runner-retry.yml` triggers on
`workflow_run: completed` for `CI` and reads that run's own record. The run
must itself be `completed`; for `pull_request` it must also still be current:
a newer run for the same repository and branch with another `head_sha` blocks
the retry, because re-running an older run would enter the pull request's
concurrency group and cancel the current run, and a freshness read that fails
is treated the same way. A job is eligible only when its conclusion is
`cancelled`, its `steps` array is empty, and its check-run annotations carry
GitHub's "not acquired by Runner" sentence. A job that ran and failed is never
re-run; a job cancelled after a step ran is not retried even if the annotation
is present; a person's Cancel and a concurrency cancellation carry no
missing-runner annotation, so they are not undone. Every cancellation in the
run must be the queue's: one unexplained cancellation blocks the retry, and an
annotation that cannot be read fails closed. A failed job beside an eligible
cancelled job is left alone — only the cancelled job is re-run, so a real
failure remains red and is not masked. At most one cancelled job is re-run for
one completed run: re-running a first job makes the run active, so a second
job rerun would be refused with 403; several zero-step cancellations are left
for a person instead.

**By re-running one specific cancelled job after the run completed, not by
re-running failed jobs.** GitHub refuses a job rerun while its run is still
active (403), which is why the recovery is a companion workflow triggered by
`workflow_run: completed`. It calls
`POST /repos/{owner}/{repo}/actions/jobs/{job_id}/rerun` for the single
cancelled job only. "Re-run failed jobs" is deliberately not used: it would
retry the jobs that failed a test, which this decision refuses, and would turn
a broken build green on a second attempt. The companion workflow checks out
the default branch rather than the triggering commit, because a `workflow_run`
workflow has write permissions and must never execute code from an untrusted
pull request. Runs triggered by `workflow_call` are left to their caller.

**The chain is bounded.** A single-job rerun increments `run_attempt`, so
`MAX_ATTEMPTS` is 2: the first attempt may be recovered once, and a retry
attempt that is again cancelled before its first step is not retried again.
The workflow fails with an error naming the cause when the budget is spent,
rather than sitting silently red or looping around a congested queue. The
decision lives in `scripts/ci-runner-retry.mjs` and its tests
`scripts/ci-runner-retry.test.mjs`, wired by `scripts/workflow-wiring.test.mjs`.

Waiting for a person to click "Re-run" is what the three 2026-12-23 incidents
already cost. Re-dispatching a fresh CI run for a pull request is not
available in the same shape as Nightly's dispatch, and re-running all failed
jobs would spend a second queue on a real test failure. Blocking a failed job's
retry with the annotation while retrying every zero-step cancellation without
one was rejected because it would undo a person's Cancel and re-run superseded
pull-request runs cancelled by concurrency.
