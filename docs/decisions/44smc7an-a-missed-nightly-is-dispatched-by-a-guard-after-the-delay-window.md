# ADR-44smc7an — A Nightly GitHub never started is dispatched by a guard after the delay window

Date: 2026-12-09

Status: Accepted (DevOPS decision, 2026-12-09, `ALX-3401`, `nocx-vh2hr.1.37`; takes the
case [ADR-cj0nt45h](cj0nt45h-a-nightly-is-retried-by-a-fresh-dispatch-when-github-assigned-no-runner.md)
cannot reach, and inherits its recovery rule)

- **Does not change:** [ADR-0097](0097-trunk-based-releases-with-a-nightly-channel.md)'s
  "build once a day, only if `main` moved". The guard dispatches the same workflow a person
  would dispatch by hand; what gets published is still `prepare`'s decision, not the
  guard's.
- **Does not change:** ADR-cj0nt45h. A run that started and lost a hosted runner is still
  recovered by that run's own re-dispatch. The guard never retries a run that exists.

On 2026-12-09 nothing happened at all. `nightly.yml` is `state: active` with
`cron: '17 3 * * *'` on `main`, and GitHub started no run for that slot: the newest
`scheduled` run in the workflow's history was still 2026-12-08T14:21:21Z. The nightly of
09.12 exists only because a person dispatched it by hand at 12:38Z, and the owner would
otherwise have learned about the gap when he wanted the update.

The delay is not minutes. Measured on this repository, every scheduled run arrived hours
after its own 03:17Z slot: 2026-12-06 at 11:50Z (8h33m), 12-07 at 13:18Z (10h01m), 12-08 at
14:21Z (11h04m). GitHub documents both halves — scheduled workflows are delayed under load
and dropped on low-activity repositories — so the answer cannot be a different cron and
cannot be a check at the slot: at 03:17Z the answer is always "no run yet".

**The decision: a guard outside GitHub, on the machine that already holds the bot's token,
that asks once an hour whether the night's run happened and dispatches it when the delay
window has closed with nothing to show.** Concretely, `scripts/release/nightly-schedule-guard.mjs`
under a user systemd timer (`scripts/systemd/nocx-nightly-guard.{service,timer}`) on
`vm-agents`:

- **What it watches.** The Nightly run of this workflow, by `created_at`, since the slot the
  workflow's **own cron** names — read out of `.github/workflows/nightly.yml`, never copied
  into the script. One instant, one owner: the day the cron moves, the guard's slot moves
  with it, and a cron that is not a single fixed daily instant fails the guard rather than
  leaving it watching an instant nobody uses.
- **When it acts.** Only after `slot + 12h`. Eleven hours of delay is what this repository
  has actually shown; twelve is that rounded up. Before the window closes the guard logs and
  does nothing, so a run GitHub merely delayed is never duplicated. After it, a run is
  either there or lost.
- **What it refuses.** Any run since the slot in any state — `queued`, `in_progress`,
  `success`, `failure`, `cancelled` — silences it. A failed run belongs to ADR-cj0nt45h's
  re-dispatch, a cancelled one is a person's decision, and a night a person filled by hand
  is already filled. The point is to fill a gap, not to judge or to race whoever else is
  working on the night.
- **What it dispatches.** The real night, with the inputs a person gives one:
  `dry-run=false`, `linux-only=false`, and `retry-depth=1` — the depth without which a
  dispatched Nightly never re-dispatches itself when GitHub assigns no runner
  (ADR-cj0nt45h), so a shortage on the guard's own attempt would cost the night twice.
- **With what credential.** `shady2k-dev-bot`'s installation token, read per run from
  `/run/gh-app-token/token` and never stored. A run it starts therefore carries
  `triggering_actor: shady2k-dev-bot[bot]`, which is also how anyone can tell a guard's
  night from a person's. No personal token is involved.
- **What a reader can see.** One line per check in the journal of the unit: the slot, the
  deadline, and either the run that is already there (id, event, state) or the id of the run
  it dispatched. Plus a heartbeat file (`~/.local/state/nocx/nightly-guard.json`, read with
  `--status`) written after every check, because a guard that says nothing is
  indistinguishable from a guard that has stopped, and the hourly line is only useful if
  the beat itself can be seen to have gone quiet.

**Why a systemd timer and not a GitHub `schedule`, a `cron` job in a workflow, or a Multica
autopilot.** A GitHub `schedule` is the mechanism that failed; a second one would be watched
by nothing. A scheduled job inside a workflow would only run if the workflow ran. A Multica
autopilot is a paid agent run whose decision would be made by a model from a log — the
project's rule is the other way round: a deterministic check where code can carry it, a text
rule only where it cannot. The timer is offline-deterministic, has no model in it, keeps no
credential of its own, and `Persistent=true` on a lingering user unit is what makes it
survive a reboot: a machine that was down at the hour the check was due runs it at the next
start instead of waiting a day. It also sits on the machine that already mints the bot's
token and already runs the other release errands, so no new secret is introduced anywhere.

**Why the script runs from the checkout rather than an installed copy.** The guard needs the
cron of the workflow it dispatches, and the two must be the same file. An installed copy
would be a second script that can disagree with `main`'s schedule and its own inputs, and it
would drift exactly when a release changes them. A missing checkout is a unit condition
skip, visible in `list-timers`, and a stale heartbeat is the case a skip cannot hide.

**Why it lives in `scripts/release/` and adds no workflow of its own.** That directory is
where `scripts/product-change.mjs` classifies supporting pipeline tooling, and `ci-pipeline`
already runs `node --test scripts/release/*.test.*` on every pull request with no job
condition on it — so the guard's fixture checks run on every pull request without an edit to
`ci.yml`, which the bot's installation token may not make (a GitHub App without the
`Workflows` permission cannot push a workflow file). The same classification keeps a change
to the guard from publishing a nightly of its own, which is the rule ADR-0097 set for the
release tooling.

The cost, stated plainly. A delay longer than twelve hours would be duplicated: the guard
would dispatch at `slot + 12h` and GitHub might start its own run afterwards, two builds of
one night queued on the `nocx-release` concurrency group. That is accepted because the
window is what the repository has measured with an hour to spare, because the second run's
`prepare` finds `main` unmoved if the first published, and because the alternative — waiting
indefinitely — is the failure this record exists for. A guard that cannot read its token,
cannot read the workflow, or gets a non-2xx answer from GitHub fails its unit loudly instead
of leaving the night unexplained, and its next hourly run tries again.
