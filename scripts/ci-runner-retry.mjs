#!/usr/bin/env node
// A CI job GitHub cancelled before its first step was never given a runner
// (nocx-cl16d). Measured on 2026-12-09, PR #1042, and again on 2026-12-23,
// runs 51313285336, 51306881327 and 51303160044: the job ended `cancelled` with
// `steps: []` after ~15 minutes, carried GitHub's annotation "The job was not
// acquired by Runner of type hosted even after multiple attempts", and every
// other job of the run was green or waiting on it. Nothing retried it, so the
// pull request waited an hour for a check whose log was empty.
//
// WHAT THIS RETRIES, AND WHAT IT REFUSES. The retry is the narrowest one that
// can help: ONLY a cancellation with no completed steps that GitHub itself
// explains as a runner never assigned to the job. A job that ran and failed is
// never retried — a broken build stays red on its first occurrence. A job
// cancelled after a step ran is not retried either, even if the annotation is
// present, and a person's Cancel carries no runner-shortage annotation, so a
// human decision is not undone. Every cancellation in the run has to be the
// queue's: if one cancelled job has steps or names no missing runner, none is
// retried, because this cannot tell that cancellation from a person's. A failed
// job beside a cancelled one is left alone: only the cancelled job is re-run,
// so its failure remains the run's result rather than being masked.
//
// HOW THE RECOVERY HAPPENS, AND WHY NOT "rerun failed jobs". GitHub refuses to
// re-run a job while its workflow run is still active (403), so a companion
// workflow triggers on `workflow_run: completed` and calls the single-job rerun
// endpoint after the run has finished. It never uses "re-run failed jobs":
// that would retry a job that failed a test, which this decision explicitly
// refuses. Re-running one cancelled job increments `run_attempt`, so the
// budget is one automatic retry (attempt 1 -> 2) and an exhausted attempt stops
// with a red reason instead of looping around the runner queue for ever.
import { execFileSync } from 'node:child_process'
import { pathToFileURL } from 'node:url'

// GitHub's own sentence, as its check-run annotation carries it (read off the
// runs named above). Matched on the fragment that names the cause, not on the
// whole line, so a trailing rewording does not silently retire the retry.
export const SHORTAGE_MESSAGE = /not acquired by runner/i

// One automatic retry: the first attempt may be recovered once, and the retry
// attempt is never retried again. A congested queue then costs one extra wait,
// not an unbounded chain of re-runs.
export const MAX_ATTEMPTS = 2

// Standalone CI runs only. A called workflow (release.yml -> ci.yml) belongs to
// its caller's run and its recovery is the release pipeline's decision, not a
// second workflow retrying pieces of the release behind its back.
export const STANDALONE_EVENTS = new Set(['pull_request', 'push', 'workflow_dispatch'])

const fail = (message) => {
  throw new Error(message)
}

const annotationsOf = (annotations, job) =>
  (annotations?.[job.id] ?? []).map((annotation) => annotation?.message ?? '')

// A job GitHub never started: its whole `steps` array is empty. An absent or
// non-empty array is not the shape, so this fails closed on an incomplete read.
export const cancelledBeforeFirstStep = (job) =>
  job.conclusion === 'cancelled' && Array.isArray(job.steps) && job.steps.length === 0

export const isRunnerShortage = (job, annotations) =>
  cancelledBeforeFirstStep(job) &&
  annotationsOf(annotations, job).some((message) => SHORTAGE_MESSAGE.test(message))

export function retryPlan({
  run = {},
  jobs = [],
  annotations = {},
  maxAttempts = MAX_ATTEMPTS,
  newerRun = null,
}) {
  const names = (list) => list.map((job) => job.name)
  if (!STANDALONE_EVENTS.has(run.event))
    return {
      action: 'none',
      reason: `a CI run triggered by ${run.event ?? 'an unknown event'} is not retried here`,
    }

  if (run.status !== 'completed')
    return {
      action: 'none',
      reason: `the CI run is not completed (status: ${run.status ?? 'unknown'})`,
    }

  if (run.event === 'pull_request' && newerRun)
    return {
      action: 'none',
      reason: newerRun.head_sha
        ? `a newer pull_request run ${newerRun.id} for commit ${newerRun.head_sha} supersedes this run`
        : (newerRun.reason ??
          'whether a newer pull_request run supersedes this run could not be verified'),
    }

  const cancelled = jobs.filter((job) => job.conclusion === 'cancelled')
  if (cancelled.length === 0) return { action: 'none', reason: 'no job was cancelled' }

  const shortages = cancelled.filter((job) => isRunnerShortage(job, annotations))
  const unexplained = cancelled.filter((job) => !isRunnerShortage(job, annotations))
  if (unexplained.length > 0)
    return {
      action: 'none',
      reason: `${names(unexplained).join(', ')} was cancelled after a step ran or without GitHub naming a missing runner`,
      jobs: names(shortages),
    }

  if (shortages.length > 1)
    return {
      action: 'none',
      reason: `${names(shortages).join(', ')} were all cancelled before their first step; only one cancelled job can be retried per run`,
      jobs: names(shortages),
    }

  const attempt = Number(run.run_attempt)
  if (!Number.isInteger(attempt) || attempt < 1)
    fail(`run_attempt is not a positive whole number: ${run.run_attempt}`)
  if (attempt >= maxAttempts)
    return {
      action: 'exhausted',
      reason: `GitHub cancelled ${names(shortages).join(', ')} before its first step on attempt ${attempt}; the retry budget is ${maxAttempts} attempt(s)`,
      jobs: names(shortages),
      jobIds: shortages.map((job) => job.id),
    }

  return {
    action: 'retry',
    reason: `GitHub cancelled ${names(shortages).join(', ')} before the first step without assigning a hosted runner`,
    jobs: names(shortages),
    jobIds: shortages.map((job) => job.id),
    nextAttempt: attempt + 1,
  }
}

// THE RUN'S OWN RECORD IS THE ONLY EVIDENCE. The jobs endpoint says which job
// ended how and whether any step ran; only the check-run annotations say WHY it
// was cancelled, and GitHub's sentence is what separates the queue from a
// person's Cancel. Both are read through an injected `api` so the decision
// above is testable without a token.
const defaultApi = (path, { paginate = false } = {}) =>
  JSON.parse(
    execFileSync('gh', ['api', path, ...(paginate ? ['--paginate', '--slurp'] : [])], {
      encoding: 'utf8',
    }),
  )

// `gh api --paginate --slurp` hands back the PAGES, never the items: a list
// endpoint answers `[item, ...]`, and the jobs endpoint answers
// `[{ total_count, jobs: [...] }]`. Unwrap each shape in one place.
export const pageItems = (pages) => pages.flatMap((page) => (Array.isArray(page) ? page : []))
export const pageJobs = (pages) => pages.flatMap((page) => page.jobs ?? [])

const isNewerRun = (candidate, run) => {
  const candidateId = Number(candidate.id)
  const runId = Number(run.id)
  if (Number.isFinite(candidateId) && Number.isFinite(runId) && candidateId !== runId)
    return candidateId > runId
  const candidateCreated = Date.parse(candidate.created_at)
  const runCreated = Date.parse(run.created_at)
  return Number.isFinite(candidateCreated) && Number.isFinite(runCreated)
    ? candidateCreated > runCreated
    : false
}

export const newerPullRequestRun = (run, workflowRuns) => {
  if (run.event !== 'pull_request') return null
  if (!Array.isArray(workflowRuns)) fail('the workflow runs response has no workflow_runs list')
  if (!run.id || !run.head_sha || !run.head_repository?.id)
    fail('the pull_request run record has no id, head_sha or head_repository.id')
  return (
    workflowRuns.find(
      (candidate) =>
        candidate &&
        candidate.id !== run.id &&
        candidate.head_sha !== run.head_sha &&
        candidate.head_repository?.id === run.head_repository.id &&
        isNewerRun(candidate, run),
    ) ?? null
  )
}

export function readRunRecord({ runId, repo, api = defaultApi }) {
  const run = api(`repos/${repo}/actions/runs/${runId}`)
  const jobs = pageJobs(
    api(`repos/${repo}/actions/runs/${runId}/jobs?per_page=100`, { paginate: true }),
  )
  const annotations = {}
  for (const job of jobs.filter((candidate) => cancelledBeforeFirstStep(candidate))) {
    try {
      annotations[job.id] = pageItems(
        api(`repos/${repo}/check-runs/${job.id}/annotations`, { paginate: true }),
      )
    } catch (error) {
      // Fail CLOSED: a cancellation whose reason cannot be read is not retried,
      // and the line says so rather than leaving the retry silently dead.
      console.error(`ci-runner-retry: cannot read the annotations of ${job.name}: ${error.message}`)
      annotations[job.id] = []
    }
  }

  let newerRun = null
  if (run.event === 'pull_request' && run.status === 'completed') {
    try {
      if (!run.workflow_id || !run.head_branch || !run.head_sha || !run.head_repository?.id)
        fail(
          'the pull_request run record has no workflow_id, head_branch, head_sha or head_repository.id',
        )
      const branch = encodeURIComponent(run.head_branch)
      const response = api(
        `repos/${repo}/actions/workflows/${run.workflow_id}/runs?branch=${branch}&event=pull_request&per_page=100`,
      )
      newerRun = newerPullRequestRun(run, response?.workflow_runs)
    } catch (error) {
      console.error(
        `ci-runner-retry: cannot verify whether pull_request run ${runId} is current: ${error.message}`,
      )
      newerRun = {
        id: null,
        head_sha: null,
        reason: 'whether a newer pull_request run supersedes this run could not be verified',
      }
    }
  }
  return { run, jobs, annotations, newerRun }
}

export function plan({ env = process.env, api = defaultApi } = {}) {
  const runId = env.RUN_ID
  const repo = env.GH_REPO
  if (!runId || !repo) fail('RUN_ID and GH_REPO are required')
  const maxAttempts =
    env.MAX_ATTEMPTS === undefined || env.MAX_ATTEMPTS === ''
      ? MAX_ATTEMPTS
      : Number(env.MAX_ATTEMPTS)
  if (!Number.isInteger(maxAttempts) || maxAttempts < 1)
    fail(`MAX_ATTEMPTS is not a positive whole number: ${env.MAX_ATTEMPTS}`)
  const record = readRunRecord({ runId, repo, api })
  return retryPlan({ ...record, maxAttempts })
}

const defaultRerun = ({ repo, jobId }) => {
  execFileSync('gh', ['api', '--method', 'POST', `repos/${repo}/actions/jobs/${jobId}/rerun`], {
    encoding: 'utf8',
  })
}

export function apply({
  env = process.env,
  api = defaultApi,
  rerun = defaultRerun,
  log = console.error,
} = {}) {
  const result = plan({ env, api })
  log(`ci-runner-retry: ${result.action}: ${result.reason}`)
  if (result.action === 'retry') {
    if (result.jobIds.length !== 1)
      fail(`refusing to re-run ${result.jobIds.length} jobs in one completed run`)
    const [jobId] = result.jobIds
    rerun({ repo: env.GH_REPO, jobId })
    log(`ci-runner-retry: re-running ${result.jobs[0]} (job ${jobId})`)
    return { ...result, exitCode: 0 }
  }
  return { ...result, exitCode: result.action === 'exhausted' ? 1 : 0 }
}

function main() {
  const [mode] = process.argv.slice(2)
  if (mode !== 'apply') fail('usage: ci-runner-retry.mjs apply')
  const result = apply({})
  if (result.action === 'exhausted') {
    console.error(
      `::error::${result.reason}. No test failed and nothing was masked; re-run the cancelled job by hand when the hosted runner queue has capacity.`,
    )
    process.exitCode = 1
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main()
