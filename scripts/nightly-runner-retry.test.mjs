import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  MAX_RETRIES,
  fields,
  isRunnerShortage,
  pageJobs,
  plan,
  publishes,
  readRunRecord,
  retryPlan,
} from './nightly-runner-retry.mjs'

const script = join(dirname(fileURLToPath(import.meta.url)), 'nightly-runner-retry.mjs')

// THE REAL RECORDS, NOT INVENTED ONES. Both blocks are trimmed from the two runs
// that cost the channel a night (nocx-vh2hr.1.36): the jobs endpoint's fields
// that this decision reads, and the exact annotation GitHub attached.
//   gh api repos/shady2k/nocx/actions/runs/48080423529/jobs
//   gh api repos/shady2k/nocx/check-runs/147537284216/annotations
const shortage = (message) => [
  { annotation_level: 'failure', message },
  {
    annotation_level: 'notice',
    message:
      'Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times.',
  },
]
const NOT_ACQUIRED =
  'The job was not acquired by Runner of type hosted even after multiple attempts'

const run48080423529 = {
  jobs: [
    { id: 147526644388, name: 'prepare', conclusion: 'success', steps: [{}] },
    { id: 147526976879, name: 'build / validate', conclusion: 'success', steps: [{}] },
    { id: 147527026174, name: 'build / helpers', conclusion: 'success', steps: [{}] },
    { id: 147530645170, name: 'build / sign-darwin-helpers', conclusion: 'success', steps: [{}] },
    { id: 147537284216, name: 'build / build-macos', conclusion: 'cancelled', steps: [] },
    { id: 147537284240, name: 'build / build-linux', conclusion: 'success', steps: [{}] },
    { id: 147548332397, name: 'build / sign', conclusion: 'skipped', steps: [] },
    { id: 147548333574, name: 'publish', conclusion: 'skipped', steps: [] },
    { id: 147548335095, name: 'prove-linux', conclusion: 'skipped', steps: [] },
    { id: 147548335225, name: 'prove-macos', conclusion: 'skipped', steps: [] },
  ],
  annotations: { 147537284216: shortage(NOT_ACQUIRED) },
}

const run47829109951 = {
  jobs: [
    { id: 1, name: 'prepare', conclusion: 'success', steps: [{}] },
    { id: 2, name: 'build / helpers', conclusion: 'success', steps: [{}] },
    { id: 3, name: 'build / sign-darwin-helpers', conclusion: 'cancelled', steps: [] },
    { id: 4, name: 'build / build-macos', conclusion: 'skipped', steps: [] },
    { id: 5, name: 'build / build-linux', conclusion: 'skipped', steps: [] },
    { id: 6, name: 'publish', conclusion: 'skipped', steps: [] },
  ],
  annotations: { 3: shortage(NOT_ACQUIRED) },
}

const scheduled = { event: 'schedule', dryRun: '', linuxOnly: '', proofOnly: '' }

test('a scheduled run whose macOS leg was never given a runner is re-dispatched', () => {
  const plan = retryPlan({ ...run48080423529, ...scheduled, depth: 0 })
  assert.equal(plan.action, 'retry')
  assert.deepEqual(plan.jobs, ['build / build-macos'])
  assert.equal(plan.nextDepth, 1)
  // The log has to name the cause, not only the decision.
  assert.match(plan.reason, /no hosted runner was assigned to build \/ build-macos/)
})

test('a scheduled run whose helper signing job was never given a runner is re-dispatched', () => {
  const plan = retryPlan({ ...run47829109951, ...scheduled, depth: 0 })
  assert.equal(plan.action, 'retry')
  assert.deepEqual(plan.jobs, ['build / sign-darwin-helpers'])
})

test('a cancellation that names no runner blocks the retry, even beside a real shortage', () => {
  // `build / build-macos` and `build / build-linux` are independent jobs, so
  // GitHub can drop the first for want of a runner while a person stops the
  // second. Retrying on the first would undo the person's decision, and the
  // same is true when the second job's annotation could not be read — the
  // record then cannot tell one cancellation from the other.
  const jobs = [
    { id: 1, name: 'build / build-macos', conclusion: 'cancelled', steps: [] },
    { id: 2, name: 'build / build-linux', conclusion: 'cancelled', steps: [] },
    { id: 3, name: 'publish', conclusion: 'skipped', steps: [] },
  ]
  for (const annotations of [{ 1: shortage(NOT_ACQUIRED) }, { 1: shortage(NOT_ACQUIRED), 2: [] }]) {
    const plan = retryPlan({ jobs, annotations, ...scheduled, depth: 0 })
    assert.equal(plan.action, 'none', JSON.stringify(annotations))
    assert.match(plan.reason, /build \/ build-linux was cancelled without naming a missing runner/)
  }
})

test('a cancellation a person asked for is not a runner shortage', () => {
  // GitHub attaches no annotation to a job cancelled from the UI or the API,
  // so the run stays cancelled: undoing that would publish what somebody stopped.
  const jobs = [
    { id: 1, name: 'build / build-macos', conclusion: 'cancelled', steps: [] },
    { id: 2, name: 'publish', conclusion: 'skipped', steps: [] },
  ]
  const plan = retryPlan({ jobs, annotations: {}, ...scheduled, depth: 0 })
  assert.equal(plan.action, 'none')
  assert.match(plan.reason, /no job was cancelled for want of a hosted runner/)
})

test('a job that ran and failed is never retried, with or without a shortage beside it', () => {
  const broken = {
    jobs: [
      { id: 1, name: 'build / build-linux', conclusion: 'failure', steps: [{}] },
      { id: 2, name: 'publish', conclusion: 'skipped', steps: [] },
    ],
    annotations: {},
  }
  const alone = retryPlan({ ...broken, ...scheduled, depth: 0 })
  assert.equal(alone.action, 'none')
  assert.match(alone.reason, /real failure \(build \/ build-linux\)/)

  // Both at once is the case that would waste a second night's macOS queue.
  const mixed = retryPlan({
    jobs: [...broken.jobs, ...run48080423529.jobs],
    annotations: run48080423529.annotations,
    ...scheduled,
    depth: 0,
  })
  assert.equal(mixed.action, 'none')
  assert.match(mixed.reason, /real failure/)
})

test('a timeout is a failure, not a missing runner', () => {
  const plan = retryPlan({
    jobs: [{ id: 1, name: 'build / build-macos', conclusion: 'timed_out', steps: [{}] }],
    annotations: { 1: shortage(NOT_ACQUIRED) },
    ...scheduled,
    depth: 0,
  })
  assert.equal(plan.action, 'none')
})

test('only a run that would publish is re-dispatched', () => {
  const rehearsal = {
    event: 'workflow_dispatch',
    dryRun: 'true',
    linuxOnly: 'true',
    proofOnly: 'false',
  }
  const linuxOnly = {
    event: 'workflow_dispatch',
    dryRun: 'false',
    linuxOnly: 'true',
    proofOnly: 'false',
  }
  const proofOnly = {
    event: 'workflow_dispatch',
    dryRun: 'true',
    linuxOnly: 'false',
    proofOnly: 'true',
  }
  for (const inputs of [rehearsal, linuxOnly, proofOnly]) {
    const plan = retryPlan({ ...run48080423529, ...inputs, depth: 0 })
    assert.equal(plan.action, 'none', JSON.stringify(inputs))
  }
  assert.equal(publishes(scheduled), true)
  assert.equal(publishes({ event: 'workflow_dispatch', dryRun: 'false', linuxOnly: 'false' }), true)
})

test('a run that already published is not dispatched again, and fails loudly as unpromotable', () => {
  // main would be unmoved since the release it just made, and auto-publishing a
  // second dated build of the same SHA would prune older nightlies without
  // operator approval. Yet exiting 0 would hide a tag that release.yml refuses
  // to promote, so the job signals `unpromotable` and names rebuild-same-sha.
  const jobs = [
    { id: 1, name: 'build / build-macos', conclusion: 'success', steps: [{}] },
    { id: 2, name: 'publish', conclusion: 'success', steps: [{}] },
    { id: 3, name: 'prove-macos', conclusion: 'cancelled', steps: [] },
    // On a completed attempt read back by rebuild-same-sha, the diagnostic job
    // itself exited 1 after reporting unpromotable; it is not a real failure.
    { id: 4, name: 'retry-runner-shortage', conclusion: 'failure', steps: [{}] },
  ]
  const plan = retryPlan({
    jobs,
    annotations: { 3: shortage(NOT_ACQUIRED) },
    ...scheduled,
    depth: 0,
  })
  assert.equal(plan.action, 'unpromotable')
  assert.match(plan.reason, /already published/)
  assert.match(plan.reason, /prove-macos/)
  assert.match(plan.reason, /rebuild-same-sha=true/)
  assert.deepEqual(fields(plan), [
    'retry=false',
    'exhausted=false',
    'unpromotable=true',
    'next_depth=',
  ])
  // A real failure in another job beside retry-runner-shortage still blocks.
  const withRealFailure = retryPlan({
    jobs: [...jobs, { id: 5, name: 'prove-linux', conclusion: 'failure', steps: [{}] }],
    annotations: { 3: shortage(NOT_ACQUIRED) },
    ...scheduled,
    depth: 0,
  })
  assert.equal(withRealFailure.action, 'none')
  assert.match(withRealFailure.reason, /real failure \(prove-linux\)/)
})

test('the retry chain is bounded by the depth the dispatch carries', () => {
  // A dispatch that does not say how deep it is must not start a chain; that is
  // the guard that makes a missing input (or a manual publish dispatch) inert.
  const noDepth = retryPlan({
    ...run48080423529,
    event: 'workflow_dispatch',
    dryRun: 'false',
    linuxOnly: 'false',
    depth: 0,
  })
  assert.equal(noDepth.action, 'none')
  assert.match(noDepth.reason, /does not re-dispatch itself without a retry depth/)

  const firstRetry = retryPlan({
    ...run48080423529,
    event: 'workflow_dispatch',
    dryRun: 'false',
    linuxOnly: 'false',
    depth: 1,
  })
  assert.equal(firstRetry.action, 'retry')
  assert.equal(firstRetry.nextDepth, 2)

  const last = retryPlan({ ...run48080423529, ...scheduled, depth: MAX_RETRIES })
  assert.equal(last.action, 'exhausted')
  assert.match(last.reason, new RegExp(`the budget is ${MAX_RETRIES}`))
})

test('the shortage is recognised by the annotation, not by the job name or its emptiness', () => {
  const job = { id: 7, name: 'build / build-macos', conclusion: 'cancelled', steps: [] }
  assert.equal(isRunnerShortage(job, {}), false)
  assert.equal(isRunnerShortage(job, { 7: shortage('cancelled by user') }), false)
  assert.equal(isRunnerShortage(job, { 7: shortage(NOT_ACQUIRED) }), true)
  // A finished job with the annotation is not the case either: only the
  // cancellation is.
  assert.equal(
    isRunnerShortage({ ...job, conclusion: 'success' }, { 7: shortage(NOT_ACQUIRED) }),
    false,
  )
})

test('the run record reads annotations for cancelled jobs only, and fails closed', () => {
  const asked = []
  // The pages `gh api --paginate --slurp` prints: the jobs envelope for the
  // list of jobs, a bare array per page for a list endpoint. Feeding the items
  // instead is the mistake that read the real runs as having no jobs.
  const api = (path) => {
    asked.push(path)
    if (path.includes('/jobs?'))
      return [{ total_count: run48080423529.jobs.length, jobs: run48080423529.jobs }]
    if (path.includes('/check-runs/147537284216/annotations')) return [shortage(NOT_ACQUIRED)]
    throw new Error(`unexpected path ${path}`)
  }
  const record = readRunRecord({ runId: 48080423529, repo: 'shady2k/nocx', api })
  assert.deepEqual(asked, [
    'repos/shady2k/nocx/actions/runs/48080423529/jobs?per_page=100',
    'repos/shady2k/nocx/check-runs/147537284216/annotations',
  ])
  assert.equal(retryPlan({ ...record, ...scheduled, depth: 0 }).action, 'retry')

  // When runAttempt is provided, the reader queries that exact attempt's jobs.
  const attemptPaths = []
  readRunRecord({
    runId: 48080423529,
    runAttempt: 2,
    repo: 'shady2k/nocx',
    api: (path) => {
      attemptPaths.push(path)
      return path.includes('/jobs?') ? [{ total_count: 0, jobs: [] }] : [[]]
    },
  })
  assert.deepEqual(attemptPaths, [
    'repos/shady2k/nocx/actions/runs/48080423529/attempts/2/jobs?per_page=100',
  ])

  // An unreadable annotation is not a licence to retry: the decision needs the
  // reason, and "could not read it" is not the reason. The failure is asserted
  // through the call being MADE — a mock that never reaches the annotations
  // would let the try/catch be deleted while this stays green (the review of PR
  // #1034 measured exactly that: jobsLen 0, annotationCalls 0).
  const annotationCalls = []
  const unreadable = readRunRecord({
    runId: 48080423529,
    repo: 'shady2k/nocx',
    api: (path) => {
      if (path.includes('/jobs?'))
        return [{ total_count: run48080423529.jobs.length, jobs: run48080423529.jobs }]
      annotationCalls.push(path)
      throw new Error('403')
    },
  })
  assert.ok(
    unreadable.jobs.length > 0,
    'the mock fed no jobs, so nothing was asked of the annotations',
  )
  assert.equal(annotationCalls.length, 1, "the cancelled job's annotation was never requested")
  assert.deepEqual(unreadable.annotations[147537284216], [])
  assert.equal(retryPlan({ ...unreadable, ...scheduled, depth: 0 }).action, 'none')
})

// gh --paginate --slurp answers with pages, and the two endpoints this reads do
// not agree on what a page is. Found by running the decision against the real
// run 48080423529, which read as "no jobs" until the envelope was unwrapped.
test('the pages gh prints are unwrapped into jobs, not mistaken for them', () => {
  assert.deepEqual(pageJobs([{ total_count: 2, jobs: [{ id: 1 }, { id: 2 }] }]), [
    { id: 1 },
    { id: 2 },
  ])
  assert.deepEqual(
    pageJobs([
      { total_count: 1, jobs: [{ id: 1 }] },
      { total_count: 1, jobs: [{ id: 2 }] },
    ]),
    [{ id: 1 }, { id: 2 }],
  )
})

test('the plan reads the workflow environment and refuses an unreadable depth', () => {
  const api = (path) =>
    path.includes('/jobs?')
      ? [{ total_count: run48080423529.jobs.length, jobs: run48080423529.jobs }]
      : [shortage(NOT_ACQUIRED)]
  const env = {
    RUN_ID: '48080423529',
    GH_REPO: 'shady2k/nocx',
    GITHUB_EVENT_NAME: 'schedule',
    DRY_RUN: 'false',
    LINUX_ONLY: 'false',
    PROOF_ONLY: 'false',
    RETRY_DEPTH: '',
  }
  assert.equal(plan({ env, api }).action, 'retry')
  assert.equal(
    plan({ env: { ...env, MAX_RETRIES: '1', RETRY_DEPTH: '1' }, api }).action,
    'exhausted',
  )
  assert.throws(
    () => plan({ env: { ...env, RETRY_DEPTH: 'two' }, api }),
    /RETRY_DEPTH is not a whole number/,
  )
  assert.throws(
    () => plan({ env: { ...env, RETRY_DEPTH: '-1' }, api }),
    /RETRY_DEPTH is not a whole number/,
  )
  assert.throws(() => plan({ env: { ...env, RUN_ID: '' }, api }), /RUN_ID and GH_REPO are required/)
})

// The workflow appends stdout to $GITHUB_OUTPUT, so a sentence on stdout is a
// broken output file: the account belongs on stderr and the fields are the only
// thing a reader may append.
test('the command prints fields on stdout and its reasoning on stderr', () => {
  const result = retryPlan({ ...run48080423529, ...scheduled, depth: 0 })
  assert.deepEqual(fields(result), [
    'retry=true',
    'exhausted=false',
    'unpromotable=false',
    'next_depth=1',
  ])
  assert.deepEqual(fields({ action: 'exhausted', reason: 'x' }), [
    'retry=false',
    'exhausted=true',
    'unpromotable=false',
    'next_depth=',
  ])
  const usage = spawnSync(process.execPath, [script], { encoding: 'utf8' })
  assert.notEqual(usage.status, 0)
  assert.match(usage.stderr, /usage: nightly-runner-retry\.mjs plan/)
  assert.equal(usage.stdout, '')
})
