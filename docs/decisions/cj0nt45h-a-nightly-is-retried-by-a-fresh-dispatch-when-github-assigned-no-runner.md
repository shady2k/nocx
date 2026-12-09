# ADR-cj0nt45h — A Nightly is retried by a fresh dispatch when GitHub never assigned a runner

Date: 2026-12-09

Status: Accepted (DevOPS decision, 2026-12-09, `ALX-3344`, `nocx-vh2hr.1.36`; taken while
implementing the sub-issue the team lead split off `ALX-3341`, under
`docs/agents/nightly.md`'s existing rule that publication is recovered by a fresh dispatch)

- **Does not change:** [ADR-0097](0097-trunk-based-releases-with-a-nightly-channel.md)'s
  "build once a day, only if `main` moved". A retry is the same night's build, dispatched
  again because it never got a machine; it is not a second build of a second night's work,
  and it cannot publish anything the plan would not have published when it was first
  attempted.

Two nightlies in a row never reached users. On 2026-12-08 run `48080423529` had
`build / build-macos` cancelled after a fifteen-minute queue with zero steps, and on
2026-12-07 run `47829109951` lost `build / sign-darwin-helpers` the same way. Both jobs
carried GitHub's own check-run annotation — _"The job was not acquired by Runner of type
hosted even after multiple attempts"_ — and both had `steps: []` and `runner_id: 0`. Since
those legs are the only producers of the macOS payload and the signed helpers, `sign`,
`publish`, `prove-linux` and `prove-macos` were all **skipped**, and the channel waited for
the next cron, a day later.

So the unavailable resource was GitHub's macOS capacity, not the product. The decision here
is the recovery for exactly that case, and the boundary of it.

**A job that was never given a runner is retried; nothing else is.** The retry job
(`retry-runner-shortage` in `nightly.yml`) reads the run's own record: the jobs endpoint for
what each job's conclusion was, and each cancelled job's check-run annotations for WHY it
was cancelled. Only a cancellation carrying the "not acquired by Runner" sentence is
retried. That sentence is what separates a queue from everything else that produces a
cancellation, so a build that ran and failed stays red on its first occurrence, a job a
person cancelled is not undone, and a run that carries a shortage _and_ a real failure is
not re-dispatched to spend a second night's macOS queue on the same defect. Every cancellation in
the run has to be the queue's, not merely one of them: `build / build-macos` and
`build / build-linux` are independent jobs, so GitHub can drop the first for want of a runner while
a person stops the second, and a retry would undo that person's decision. The same rule covers an
annotation that could not be read — the record cannot tell that cancellation from a person's. A run whose
`publish` job already succeeded is not re-dispatched either: the loss there is a proof, and a
second build of the same night is not how a proof is recovered (`proof-only` is). The decision
lives in `scripts/nightly-runner-retry.mjs` and is tested against the two runs' own records,
including the annotation text — the predicate is GitHub's, not ours.

**By a fresh dispatch, and not by "rerun failed jobs".** `docs/agents/nightly.md` already
refuses that recovery for a failed publication, because the run attempt and the dated tag
are part of the signed provenance. The same reason decides this case from the other side:
`release-build.yml`'s `validate` job stamps the build instant, the build number and the
dated tag _before_ the legs that were lost, so re-running only those legs would publish
bytes whose signed `build.builtAt` names a minute at which those bytes were not built. A
dispatch runs `prepare` and `validate` again, so the identity of the published build stays
true. The alternative — a rerun that reuses `validate`'s output — is cheaper by one Linux
build and one plan, and it is refused for the same reason a release is never a promotion of
an unverified build.

**What bounds it.** The re-dispatch carries its own depth as a workflow input
(`retry-depth`), three retries at most, after which the run fails naming the reason rather
than publishing nothing quietly. A dispatched Nightly that carries no positive depth never
re-dispatches itself, so a manual `dry-run`/`linux-only`/`proof-only` dispatch is inert and a
chain cannot start from a missing input. Rehearsals and Linux-only iterations are not
retried at all: they publish nothing, so a queue costs them nothing.

The alternatives were worse. Waiting for the next cron is what the two lost nights were.
Turning the leg into a `continue-on-error` step would publish a nightly with no macOS
payload, which is a broken channel rather than a late one. Retrying on any `cancelled`
conclusion would undo a person's Cancel. And an unbounded retry loop would burn the macOS
queue all day on a shortage that may be hours long.

The cost is stated plainly: a retry publishes later than the schedule and, in a long
shortage, up to three retries still fail — the channel then waits for the cron, and the run
is red with the syntax "GitHub assigned no hosted runner to this Nightly on every retry
attempt". That red is honest: no build failed, and the message says so rather than letting a
missing publication look like a green night.
