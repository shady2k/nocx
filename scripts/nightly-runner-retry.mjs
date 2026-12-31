#!/usr/bin/env node
// A Nightly that GitHub never gave a hosted runner is not a failed build
// (nocx-vh2hr.1.36). On 2026-12-07 and 2026-12-08 the schedule reached `build`,
// built and signed the Linux-side helpers, and then died with the macOS job
// cancelled before its first step: run 47829109951 lost
// `build / sign-darwin-helpers`, run 48080423529 lost `build / build-macos`,
// both with `steps: []` and `runner_id: 0`, and both carrying GitHub's own
// annotation "The job was not acquired by Runner of type hosted even after
// multiple attempts" (read off those runs' check-run annotations). Everything
// downstream was skipped, so a queue hiccup cost the whole night and the next
// attempt was a day away.
//
// WHAT THIS DECIDES, AND WHAT IT REFUSES. The retry is the narrowest one that
// can help: ONLY a cancellation that GitHub itself explains as a runner that
// was never assigned. A job that ran and failed is never retried — a broken
// build must stay red on its first occurrence. A run cancelled by a person
// carries no such annotation, so a human "Cancel" is not undone. And a run with
// an annotation AND a real failure is not retried either: re-dispatching it
// would spend a second night's macOS queue on the same defect. A run whose
// `publish` job already succeeded is not retried: that leg's loss is a proof,
// and `prepare` would find main unmoved since the release it just made.
//
// HOW THE RECOVERY HAPPENS, AND WHY NOT "rerun failed jobs". docs/agents/nightly.md
// records that a failed publication is recovered by a fresh dispatch, because
// the run attempt and the dated tag are part of the signed provenance. The same
// reason decides this case from the other side: re-running the cancelled jobs
// of a run whose `validate` already stamped a build instant would rebuild the
// payload under the PREVIOUS attempt's build number, publishing bytes whose
// signed `build.builtAt` is a time the bytes were not built. A fresh dispatch
// stamps and plans again, so the identity of the published build is true. The
// dispatch carries its own retry depth as an input, which is what bounds the
// chain: three re-dispatches and then the run fails with the reason, and a
// dispatched Nightly never re-dispatches itself without a positive depth — so a
// missing input cannot start an unbounded chain of runs.
import { execFileSync } from 'node:child_process'
import { pathToFileURL } from 'node:url'

// GitHub's own sentence, as its check-run annotation carries it (read off runs
// 48080423529 and 47829109951). Matched on the fragment that names the cause,
// not on the whole line, so a trailing rewording does not silently retire the
// retry; `not acquired by Runner` is what distinguishes a queue that never
// reached us from anything a failed build says.
export const SHORTAGE_MESSAGE = /not acquired by runner/i

// Three re-dispatches: the same night can spend up to four acquisitions of a
// macOS runner before the channel waits for the cron. Each failed attempt costs
// only `prepare` and the Linux helper build, because a runner that never
// arrived runs no step of the leg that needed it.
export const MAX_RETRIES = 3

const fail = (message) => {
  throw new Error(message)
}

const isTrue = (value) => String(value ?? '').toLowerCase() === 'true'

// A run is worth re-dispatching only when it would publish: on the schedule, or
// on a dispatch that asked for a real build of both platforms. A rehearsal
// (`dry-run`), a Linux-only iteration and `proof-only` publish nothing, so a
// runner shortage there is the operator's to notice.
export function publishes({ event, dryRun, linuxOnly, proofOnly }) {
  if (event === 'schedule') return true
  return !isTrue(dryRun) && !isTrue(linuxOnly) && !isTrue(proofOnly)
}

const annotationsOf = (annotations, job) =>
  (annotations?.[job.id] ?? []).map((a) => a.message ?? '')

export const isRunnerShortage = (job, annotations) =>
  job.conclusion === 'cancelled' &&
  annotationsOf(annotations, job).some((m) => SHORTAGE_MESSAGE.test(m))

// A conclusion that means the workflow itself was broken, and that a second
// attempt would meet again unchanged. `cancelled` and `skipped` are absent on
// purpose: the first is the case being decided, the second is what a real
// failure leaves behind.
const REAL_FAILURES = new Set(['failure', 'timed_out', 'startup_failure'])
// `retry-runner-shortage` reports `unpromotable` and `exhausted` by exiting 1.
// Reading a completed attempt back during `rebuild-same-sha` must not mistake
// that diagnostic verdict for a real build or proof failure.
const RETRY_JOB_NAME = 'retry-runner-shortage'

export function retryPlan({
  jobs = [],
  annotations = {},
  event,
  dryRun,
  linuxOnly,
  proofOnly,
  depth,
  maxRetries = MAX_RETRIES,
}) {
  const names = (list) => list.map((job) => job.name)
  if (!publishes({ event, dryRun, linuxOnly, proofOnly }))
    return {
      action: 'none',
      reason: 'this run publishes nothing, so a missing runner costs no publication',
    }

  const failed = jobs.filter(
    (job) => job.name !== RETRY_JOB_NAME && REAL_FAILURES.has(job.conclusion),
  )
  if (failed.length > 0)
    return {
      action: 'none',
      reason: `the run has a real failure (${names(failed).join(', ')}); re-dispatching would not change it`,
    }

  const shortages = jobs.filter((job) => isRunnerShortage(job, annotations))
  if (shortages.length === 0)
    return { action: 'none', reason: 'no job was cancelled for want of a hosted runner' }

  // EVERY cancellation has to be the queue's, or none is retried. A shortage and
  // a person's Cancel can sit in the same run — `build / build-macos` and
  // `build / build-linux` are independent jobs, so GitHub can drop the first for
  // want of a runner while a person stops the second — and a run whose
  // annotation could not be read is in the same position, because this cannot
  // tell its cancellation from that one. Undoing one cancellation while acting
  // on another is not a decision a queue should make.
  const unexplained = jobs.filter(
    (job) => job.conclusion === 'cancelled' && !isRunnerShortage(job, annotations),
  )
  if (unexplained.length > 0)
    return {
      action: 'none',
      reason: `${names(unexplained).join(', ')} was cancelled without naming a missing runner, so this run is a person's decision or an unreadable one`,
      jobs: names(shortages),
    }

  // A run that published has nothing for a re-dispatch to publish automatically:
  // `prepare` would find `main` unmoved since the release it just made, and
  // auto-publishing a second dated build of the same SHA would prune older
  // nightlies without operator approval (ADR-cj0nt45h). Yet exiting quietly
  // with `action: 'none'` leaves a tag that `release.yml` refuses to promote
  // (promotion requires the original run id, run attempt and conclusion
  // `success`). Signal `unpromotable` so the retry job fails loudly and names
  // the explicit `rebuild-same-sha=true` recovery command.
  if (jobs.some((job) => job.name === 'publish' && job.conclusion === 'success'))
    return {
      action: 'unpromotable',
      reason:
        `this run already published, but ${names(shortages).join(', ')} was cancelled without a hosted runner; ` +
        'release.yml refuses to promote it — recover with a fresh full build on the same SHA using rebuild-same-sha=true',
      jobs: names(shortages),
    }

  const attempt = Number.isInteger(depth) ? depth : 0
  if (event !== 'schedule' && attempt < 1)
    return {
      action: 'none',
      reason: 'a dispatched Nightly does not re-dispatch itself without a retry depth',
      jobs: names(shortages),
    }
  if (attempt >= maxRetries)
    return {
      action: 'exhausted',
      reason: `GitHub assigned no hosted runner on ${attempt} retry attempt(s); the budget is ${maxRetries}`,
      jobs: names(shortages),
    }

  return {
    action: 'retry',
    reason: `no hosted runner was assigned to ${names(shortages).join(', ')}`,
    jobs: names(shortages),
    nextDepth: attempt + 1,
  }
}

// THE RUN'S OWN RECORD IS THE ONLY EVIDENCE. The jobs endpoint says which job
// ended how; only the check-run annotations say WHY it was cancelled, and that
// sentence is what separates GitHub's queue from a person's Cancel. Both are
// read here, through an injected `api` so the decision above is testable
// without a token.
export function readRunRecord({ runId, runAttempt, repo, api = defaultApi }) {
  const jobsPath = runAttempt
    ? `repos/${repo}/actions/runs/${runId}/attempts/${runAttempt}/jobs?per_page=100`
    : `repos/${repo}/actions/runs/${runId}/jobs?per_page=100`
  const jobs = pageJobs(api(jobsPath))
  const annotations = {}
  for (const job of jobs.filter((candidate) => candidate.conclusion === 'cancelled')) {
    try {
      annotations[job.id] = pageItems(api(`repos/${repo}/check-runs/${job.id}/annotations`))
    } catch (error) {
      // Fail CLOSED: a cancellation whose reason cannot be read is not retried,
      // and the line says so rather than leaving the retry silently dead.
      console.error(
        `nightly-runner-retry: cannot read the annotations of ${job.name}: ${error.message}`,
      )
      annotations[job.id] = []
    }
  }
  return { jobs, annotations }
}

// `gh api --paginate --slurp` hands back the PAGES, never the items: a list
// endpoint answers `[[item, ...]]`, and the jobs endpoint answers
// `[{ total_count, jobs: [...] }]`. Mistaking the second for an item array reads
// as a run with no jobs at all — silently, which is how this was found — so each
// shape is unwrapped in one place and the tests feed both as gh prints them.
const defaultApi = (path) =>
  JSON.parse(execFileSync('gh', ['api', path, '--paginate', '--slurp'], { encoding: 'utf8' }))
export const pageItems = (pages) => pages.flatMap((page) => (Array.isArray(page) ? page : []))
export const pageJobs = (pages) => pages.flatMap((page) => page.jobs ?? [])

export function plan({ env = process.env, api = defaultApi }) {
  const runId = env.RUN_ID
  const repo = env.GH_REPO
  if (!runId || !repo) fail('RUN_ID and GH_REPO are required')
  const record = readRunRecord({ runId, repo, api })
  const depth =
    env.RETRY_DEPTH === undefined || env.RETRY_DEPTH === '' ? 0 : Number(env.RETRY_DEPTH)
  if (!Number.isInteger(depth) || depth < 0)
    fail(`RETRY_DEPTH is not a whole number: ${env.RETRY_DEPTH}`)
  const maxRetries =
    env.MAX_RETRIES === undefined || env.MAX_RETRIES === '' ? MAX_RETRIES : Number(env.MAX_RETRIES)
  if (!Number.isInteger(maxRetries) || maxRetries < 0)
    fail(`MAX_RETRIES is not a whole number: ${env.MAX_RETRIES}`)
  return retryPlan({
    jobs: record.jobs,
    annotations: record.annotations,
    event: env.GITHUB_EVENT_NAME,
    dryRun: env.DRY_RUN,
    linuxOnly: env.LINUX_ONLY,
    proofOnly: env.PROOF_ONLY,
    depth,
    maxRetries,
  })
}

// The fields the workflow appends to $GITHUB_OUTPUT. Kept apart from the
// printing so a test can pin the exact shape a reader receives: a sentence here
// would break the output file rather than annotate it.
export const fields = (result) => [
  `retry=${result.action === 'retry'}`,
  `exhausted=${result.action === 'exhausted'}`,
  `unpromotable=${result.action === 'unpromotable'}`,
  `next_depth=${result.nextDepth ?? ''}`,
]

function main() {
  const [mode] = process.argv.slice(2)
  if (mode !== 'plan') fail('usage: nightly-runner-retry.mjs plan')
  const result = plan({})
  // The account goes to stderr, the fields to stdout: the workflow appends
  // stdout to $GITHUB_OUTPUT, where a sentence would break the file.
  console.error(`nightly-runner-retry: ${result.action}: ${result.reason}`)
  for (const line of fields(result)) console.log(line)
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main()
