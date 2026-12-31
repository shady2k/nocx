import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  MAX_ATTEMPTS,
  apply,
  cancelledBeforeFirstStep,
  isRunnerShortage,
  pageItems,
  pageJobs,
  plan,
  newerPullRequestRun,
  readRunRecord,
  retryPlan,
} from './ci-runner-retry.mjs'

const script = join(dirname(fileURLToPath(import.meta.url)), 'ci-runner-retry.mjs')

// THE REAL SHAPE, NOT AN INVENTED ONE. Trimmed from run 51313285336 (PR #1299,
// 2026-12-23): ci-mac ended cancelled with steps: [] after ~15 minutes, and
// GitHub attached this annotation to its check run. The jobs endpoint fields
// this decision reads and the annotation text are the same as run 50799225517.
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

const run51313285336 = {
  run: {
    id: 51313285336,
    event: 'pull_request',
    status: 'completed',
    run_attempt: 1,
    workflow_id: 777,
    head_branch: 'alx-5044',
    head_sha: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
    head_repository: { id: 42 },
    created_at: '2026-12-23T10:00:00Z',
  },
  jobs: [
    { id: 147500000001, name: 'changes', conclusion: 'success', steps: [{}] },
    { id: 147500000002, name: 'ci-pipeline', conclusion: 'success', steps: [{}] },
    { id: 147500000003, name: 'ci-mac', conclusion: 'cancelled', steps: [] },
    { id: 147500000004, name: 'ci-backend', conclusion: 'success', steps: [{}] },
    { id: 147500000005, name: 'ci-e2e / chromium / 1', conclusion: 'success', steps: [{}] },
  ],
  annotations: { 147500000003: shortage(NOT_ACQUIRED) },
}

const pullRequest = {
  id: 51313285336,
  event: 'pull_request',
  status: 'completed',
  run_attempt: 1,
  workflow_id: 777,
  head_branch: 'alx-5044',
  head_sha: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
  head_repository: { id: 42 },
  created_at: '2026-12-23T10:00:00Z',
}

test('a ci-mac job cancelled before its first step is retried once', () => {
  const result = retryPlan(run51313285336)
  assert.equal(result.action, 'retry')
  assert.deepEqual(result.jobs, ['ci-mac'])
  assert.deepEqual(result.jobIds, [147500000003])
  assert.equal(result.nextAttempt, 2)
  assert.match(result.reason, /cancelled ci-mac before the first step/)
})

test('a job cancelled after a failing step is not retried', () => {
  const result = retryPlan({
    run: pullRequest,
    jobs: [
      {
        id: 1,
        name: 'ci-mac',
        conclusion: 'cancelled',
        steps: [{ name: 'Run macOS tests', conclusion: 'failure' }],
      },
    ],
    annotations: { 1: shortage(NOT_ACQUIRED) },
  })
  assert.equal(result.action, 'none')
  assert.match(
    result.reason,
    /cancelled after a step ran or without GitHub naming a missing runner/,
  )
})

test('a real failure stays red and only the cancelled job is retried', () => {
  const result = retryPlan({
    run: pullRequest,
    jobs: [
      { id: 1, name: 'ci-backend', conclusion: 'failure', steps: [{ name: 'go test' }] },
      { id: 2, name: 'ci-mac', conclusion: 'cancelled', steps: [] },
    ],
    annotations: { 2: shortage(NOT_ACQUIRED) },
  })
  assert.equal(result.action, 'retry')
  assert.deepEqual(result.jobs, ['ci-mac'])
  assert.deepEqual(result.jobIds, [2])
})

test('only a failure is not retried at all', () => {
  const result = retryPlan({
    run: pullRequest,
    jobs: [{ id: 1, name: 'ci-mac', conclusion: 'failure', steps: [{ name: 'go test' }] }],
    annotations: {},
  })
  assert.equal(result.action, 'none')
  assert.match(result.reason, /no job was cancelled/)
})

test('a zero-step cancellation without a runner annotation is not retried', () => {
  // A person's Cancel and a concurrency cancellation both leave no runner
  // annotation, and undoing either would rerun a check somebody stopped.
  for (const annotations of [
    {},
    { 1: shortage('Canceling since a higher priority waiting request exists') },
  ]) {
    const result = retryPlan({
      run: pullRequest,
      jobs: [{ id: 1, name: 'ci-mac', conclusion: 'cancelled', steps: [] }],
      annotations,
    })
    assert.equal(result.action, 'none', JSON.stringify(annotations))
    assert.match(result.reason, /without GitHub naming a missing runner/)
  }
})

test('one unexplained cancellation blocks retrying a runner-shortage cancellation beside it', () => {
  const result = retryPlan({
    run: pullRequest,
    jobs: [
      { id: 1, name: 'ci-mac', conclusion: 'cancelled', steps: [] },
      { id: 2, name: 'ci-linux', conclusion: 'cancelled', steps: [{ name: 'dash' }] },
    ],
    annotations: { 1: shortage(NOT_ACQUIRED) },
  })
  assert.equal(result.action, 'none')
  assert.match(result.reason, /ci-linux was cancelled after a step ran/)
})

test('the retry budget allows one automatic retry and then stops', () => {
  const first = retryPlan({ ...run51313285336, run: { ...pullRequest, run_attempt: 1 } })
  assert.equal(first.action, 'retry')
  assert.equal(first.nextAttempt, 2)

  const last = retryPlan({
    ...run51313285336,
    run: { ...pullRequest, run_attempt: MAX_ATTEMPTS },
  })
  assert.equal(last.action, 'exhausted')
  assert.deepEqual(last.jobIds, [147500000003])
  assert.match(last.reason, new RegExp(`the retry budget is ${MAX_ATTEMPTS} attempt`))
})

test('a called workflow is left to its caller', () => {
  const result = retryPlan({
    ...run51313285336,
    run: { event: 'workflow_call', run_attempt: 1 },
  })
  assert.equal(result.action, 'none')
  assert.match(result.reason, /triggered by workflow_call is not retried here/)
})

test('the shape is what decides, and the annotation is what separates a queue from a person', () => {
  const job = { id: 7, name: 'ci-mac', conclusion: 'cancelled', steps: [] }
  assert.equal(cancelledBeforeFirstStep(job), true)
  assert.equal(cancelledBeforeFirstStep({ ...job, steps: [{}] }), false)
  assert.equal(cancelledBeforeFirstStep({ ...job, steps: undefined }), false)
  assert.equal(cancelledBeforeFirstStep({ ...job, conclusion: 'success' }), false)
  assert.equal(isRunnerShortage(job, {}), false)
  assert.equal(isRunnerShortage(job, { 7: shortage('cancelled by user') }), false)
  assert.equal(isRunnerShortage(job, { 7: shortage(NOT_ACQUIRED) }), true)
  assert.equal(isRunnerShortage({ ...job, steps: [{}] }, { 7: shortage(NOT_ACQUIRED) }), false)
})

test('an unfinished run is not retried', () => {
  const result = retryPlan({
    ...run51313285336,
    run: { ...run51313285336.run, status: 'in_progress' },
  })
  assert.equal(result.action, 'none')
  assert.match(result.reason, /not completed \(status: in_progress\)/)
})

test('a pull_request run superseded by a newer commit is not retried', () => {
  const newer = {
    id: 51313285337,
    event: 'pull_request',
    status: 'in_progress',
    workflow_id: 777,
    head_branch: 'alx-5044',
    head_sha: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
    head_repository: { id: 42 },
    created_at: '2026-12-23T10:05:00Z',
  }
  const older = {
    ...newer,
    id: 51313285335,
    head_sha: 'cccccccccccccccccccccccccccccccccccccccc',
    created_at: '2026-12-23T09:55:00Z',
  }
  assert.equal(newerPullRequestRun(run51313285336.run, [older, run51313285336.run]), null)

  const api = (path) => {
    if (path.endsWith('/actions/runs/51313285336')) return run51313285336.run
    if (path.includes('/jobs?'))
      return [{ total_count: run51313285336.jobs.length, jobs: run51313285336.jobs }]
    if (path.includes('/check-runs/')) return [shortage(NOT_ACQUIRED)]
    if (path.includes('/actions/workflows/'))
      return { workflow_runs: [newer, run51313285336.run, older] }
    throw new Error(`unexpected path ${path}`)
  }
  const record = readRunRecord({ runId: 51313285336, repo: 'shady2k/nocx', api })
  assert.equal(record.newerRun.id, newer.id)
  const result = retryPlan(record)
  assert.equal(result.action, 'none')
  assert.match(result.reason, /newer pull_request run 51313285337/)
})

test('a pull_request run whose freshness cannot be read is not retried', () => {
  const api = (path) => {
    if (path.endsWith('/actions/runs/51313285336')) return run51313285336.run
    if (path.includes('/jobs?')) return [{ jobs: run51313285336.jobs }]
    if (path.includes('/check-runs/')) return [shortage(NOT_ACQUIRED)]
    if (path.includes('/actions/workflows/')) throw new Error('503')
    throw new Error(`unexpected path ${path}`)
  }
  const record = readRunRecord({ runId: 51313285336, repo: 'shady2k/nocx', api })
  assert.equal(record.newerRun.id, null)
  const result = retryPlan(record)
  assert.equal(result.action, 'none')
  assert.match(result.reason, /could not be verified/)
})

test('several zero-step cancellations are left for a person instead of re-running two jobs', () => {
  const result = retryPlan({
    run: pullRequest,
    jobs: [
      { id: 1, name: 'ci-mac', conclusion: 'cancelled', steps: [] },
      { id: 2, name: 'ci-linux', conclusion: 'cancelled', steps: [] },
    ],
    annotations: { 1: shortage(NOT_ACQUIRED), 2: shortage(NOT_ACQUIRED) },
  })
  assert.equal(result.action, 'none')
  assert.deepEqual(result.jobs, ['ci-mac', 'ci-linux'])
  assert.match(result.reason, /only one cancelled job can be retried per run/)
})

test('an absent run_attempt fails closed instead of assuming attempt 1', () => {
  assert.throws(
    () =>
      retryPlan({
        ...run51313285336,
        run: { ...run51313285336.run, run_attempt: undefined },
      }),
    /run_attempt is not a positive whole number/,
  )
})

test('the run record reads annotations for zero-step cancelled jobs only, and fails closed', () => {
  const asked = []
  const api = (path, options) => {
    asked.push({ path, paginate: options?.paginate === true })
    if (path.includes('/jobs?') && options?.paginate)
      return [{ total_count: run51313285336.jobs.length, jobs: run51313285336.jobs }]
    if (path.includes('/check-runs/147500000003/annotations') && options?.paginate)
      return [shortage(NOT_ACQUIRED)]
    if (path.includes('/actions/workflows/') && path.includes('/runs?'))
      return { workflow_runs: [] }
    if (path.endsWith('/actions/runs/51313285336')) return run51313285336.run
    throw new Error(`unexpected path ${path}`)
  }
  const record = readRunRecord({ runId: 51313285336, repo: 'shady2k/nocx', api })
  assert.deepEqual(
    asked.map((entry) => entry.path),
    [
      'repos/shady2k/nocx/actions/runs/51313285336',
      'repos/shady2k/nocx/actions/runs/51313285336/jobs?per_page=100',
      'repos/shady2k/nocx/check-runs/147500000003/annotations',
      'repos/shady2k/nocx/actions/workflows/777/runs?branch=alx-5044&event=pull_request&per_page=100',
    ],
  )
  assert.equal(retryPlan(record).action, 'retry')

  const annotationCalls = []
  const unreadable = readRunRecord({
    runId: 51313285336,
    repo: 'shady2k/nocx',
    api: (path) => {
      if (path.endsWith('/actions/runs/51313285336')) return run51313285336.run
      if (path.includes('/jobs?')) return [{ jobs: run51313285336.jobs }]
      if (path.includes('/actions/workflows/')) return { workflow_runs: [] }
      annotationCalls.push(path)
      throw new Error('403')
    },
  })
  assert.ok(unreadable.jobs.length > 0, 'the mock fed no jobs, so annotations were never asked')
  assert.equal(annotationCalls.length, 1)
  assert.deepEqual(unreadable.annotations[147500000003], [])
  assert.equal(retryPlan(unreadable).action, 'none')
})

test('the pages gh prints are unwrapped into jobs and annotations', () => {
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
  assert.deepEqual(pageItems([[{ message: 'a' }], [{ message: 'b' }]]), [
    { message: 'a' },
    { message: 'b' },
  ])
})

test('plan reads the workflow environment and refuses unreadable settings', () => {
  const api = (path) => {
    if (path.endsWith('/actions/runs/51313285336')) return run51313285336.run
    if (path.includes('/jobs?')) return [{ jobs: run51313285336.jobs }]
    if (path.includes('/actions/workflows/')) return { workflow_runs: [] }
    return [shortage(NOT_ACQUIRED)]
  }
  const env = { RUN_ID: '51313285336', GH_REPO: 'shady2k/nocx' }
  assert.equal(plan({ env, api }).action, 'retry')
  assert.equal(plan({ env: { ...env, MAX_ATTEMPTS: '1' }, api }).action, 'exhausted')
  assert.throws(
    () => plan({ env: { ...env, MAX_ATTEMPTS: 'two' }, api }),
    /MAX_ATTEMPTS is not a positive whole number/,
  )
  assert.throws(
    () => plan({ env: { ...env, MAX_ATTEMPTS: '0' }, api }),
    /MAX_ATTEMPTS is not a positive whole number/,
  )
  assert.throws(() => plan({ env: { ...env, RUN_ID: '' }, api }), /RUN_ID and GH_REPO are required/)
})

test('apply re-runs only the cancelled job ids it decided to retry', () => {
  const rerun = []
  const logs = []
  const api = (path) => {
    if (path.endsWith('/actions/runs/51313285336')) return run51313285336.run
    if (path.includes('/jobs?')) return [{ jobs: run51313285336.jobs }]
    if (path.includes('/actions/workflows/')) return { workflow_runs: [] }
    return [shortage(NOT_ACQUIRED)]
  }
  const result = apply({
    env: { RUN_ID: '51313285336', GH_REPO: 'shady2k/nocx' },
    api,
    rerun: (request) => rerun.push(request),
    log: (...line) => logs.push(line.join(' ')),
  })
  assert.equal(result.action, 'retry')
  assert.equal(result.exitCode, 0)
  assert.deepEqual(rerun, [{ repo: 'shady2k/nocx', jobId: 147500000003 }])
  assert.match(logs.join('\n'), /re-running ci-mac \(job 147500000003\)/)
})

test('apply stops without re-running when the retry budget is spent', () => {
  const rerun = []
  const result = apply({
    env: { RUN_ID: '51313285336', GH_REPO: 'shady2k/nocx', MAX_ATTEMPTS: '1' },
    api: (path) => {
      if (path.endsWith('/actions/runs/51313285336')) return run51313285336.run
      if (path.includes('/jobs?')) return [{ jobs: run51313285336.jobs }]
      if (path.includes('/actions/workflows/')) return { workflow_runs: [] }
      return [shortage(NOT_ACQUIRED)]
    },
    rerun: (request) => rerun.push(request),
    log: () => {},
  })
  assert.equal(result.action, 'exhausted')
  assert.equal(result.exitCode, 1)
  assert.deepEqual(rerun, [])
})

test('the command requires apply and prints its usage', () => {
  const usage = spawnSync(process.execPath, [script], { encoding: 'utf8' })
  assert.notEqual(usage.status, 0)
  assert.match(usage.stderr, /usage: ci-runner-retry\.mjs apply/)
  assert.equal(usage.stdout, '')
})
