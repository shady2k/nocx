import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  DELAY_HOURS,
  DISPATCH_INPUTS,
  dispatchBody,
  decide,
  dispatchNightly,
  logLine,
  mapRun,
  readRuns,
  readSlot,
  slotFor,
  writeHeartbeat,
} from './nightly-schedule-guard.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const script = join(here, 'nightly-schedule-guard.mjs')
const workflow = readFileSync(join(here, '..', '..', '.github', 'workflows', 'nightly.yml'), 'utf8')

// THE REAL RECORDS, NOT INVENTED ONES (nocx-vh2hr.1.37). The three delayed
// scheduled runs and the manual night of 2026-12-09 are trimmed from
// `GET /repos/shady2k/nocx/actions/workflows/nightly.yml/runs`, the endpoint the
// guard itself reads.
const delayed = (id, created_at, conclusion = 'failure') => ({
  id,
  event: 'schedule',
  status: 'completed',
  conclusion,
  created_at,
  html_url: `https://github.com/shady2k/nocx/actions/runs/${id}`,
})
const rawRuns = [
  delayed(48080423529, '2026-12-08T14:21:21Z'),
  {
    id: 48019723971,
    event: 'workflow_dispatch',
    status: 'completed',
    conclusion: 'success',
    created_at: '2026-12-08T08:27:20Z',
    html_url: 'https://github.com/shady2k/nocx/actions/runs/48019723971',
  },
  delayed(47829109951, '2026-12-07T13:18:22Z'),
  {
    id: 48303613905,
    event: 'workflow_dispatch',
    status: 'completed',
    conclusion: 'success',
    created_at: '2026-12-09T12:38:04Z',
    html_url: 'https://github.com/shady2k/nocx/actions/runs/48303613905',
  },
]

// The decision reads the guard's own shape; the fixture files keep GitHub's, so
// the CLI tests exercise the mapping a real run list goes through.
const realRuns = rawRuns.map(mapRun)

const slot = readSlot(workflow)
const at = (iso) => new Date(iso)

test('the slot is the workflow cron, not a number copied beside it', () => {
  // The proof the guard watches the first instant the schedule names: 03:17Z,
  // from `17 3,9,15,21 * * *` in the file it dispatches.
  assert.equal(slot.hour, 3)
  assert.deepEqual(slot.hours, [3, 9, 15, 21])
  assert.equal(slot.minute, 17)
  assert.equal(slot.cron, '17 3,9,15,21 * * *')
})

test('a cron this guard cannot name fails rather than watching nothing', () => {
  const step = workflow.replace("- cron: '17 3,9,15,21 * * *'", "- cron: '*/30 * * * *'")
  assert.throws(() => readSlot(step), /not a fixed daily instant/)
  const two = workflow.replace(
    "- cron: '17 3,9,15,21 * * *'",
    "- cron: '17 3 * * *'\n    - cron: '17 15 * * *'",
  )
  assert.throws(() => readSlot(two), /carries 2 cron schedules/)
  const missing = workflow.replace("- cron: '17 3,9,15,21 * * *'", '')
  assert.throws(() => readSlot(missing), /carries 0 cron schedules/)
  const weekly = workflow.replace("- cron: '17 3,9,15,21 * * *'", "- cron: '17 3 * * 1'")
  assert.throws(() => readSlot(weekly), /not a fixed daily instant/)
  const badHour = workflow.replace("- cron: '17 3,9,15,21 * * *'", "- cron: '17 3,24 * * *'")
  assert.throws(() => readSlot(badHour), /not a valid instant of the day/)
  const emptyHour = workflow.replace("- cron: '17 3,9,15,21 * * *'", "- cron: '17 3,,9 * * *'")
  assert.throws(() => readSlot(emptyHour), /not a fixed daily instant/)
})

test('the slot is the UTC instant of the cron on the day of the clock', () => {
  assert.equal(slotFor(slot, at('2026-12-09T12:38:04Z')).toISOString(), '2026-12-09T03:17:00.000Z')
  // An instant that is already the next day in Moscow is still the same UTC day.
  assert.equal(slotFor(slot, at('2026-12-09T23:30:00Z')).toISOString(), '2026-12-09T03:17:00.000Z')
  assert.equal(slotFor(slot, at('2026-12-09T01:00:00Z')).toISOString(), '2026-12-09T03:17:00.000Z')
  assert.equal(DELAY_HOURS, 12)
})

test('a scheduled run GitHub delayed by eleven hours is the day, not a gap', () => {
  // 2026-12-08 is the worst delay measured (11h04m). At the moment the guard is
  // allowed to act, the run is there and nothing may be dispatched.
  const decided = decide({ now: at('2026-12-08T15:30:00Z'), slot, runs: realRuns })
  assert.equal(decided.action, 'present')
  assert.equal(decided.run.id, 48080423529)
})

test('any state of the day run counts, and a failed one is not retried here', () => {
  for (const state of [
    { status: 'queued', conclusion: null },
    { status: 'in_progress', conclusion: null },
    { status: 'completed', conclusion: 'success' },
    { status: 'completed', conclusion: 'failure' },
    { status: 'completed', conclusion: 'cancelled' },
  ]) {
    const run = mapRun({ ...delayed(7, '2026-12-09T09:00:00Z'), ...state })
    const decided = decide({ now: at('2026-12-09T16:00:00Z'), slot, runs: [run] })
    assert.equal(decided.action, 'present', `${state.status}/${state.conclusion}`)
    assert.match(logLine({ now: at('2026-12-09T16:00:00Z'), result: decided }), /nothing to do$/)
  }
})

test('a manual night fills the gap too: racing a person is worse than the gap', () => {
  const decided = decide({ now: at('2026-12-09T18:00:00Z'), slot, runs: realRuns })
  assert.equal(decided.action, 'present')
  assert.equal(decided.run.id, 48303613905)
  assert.equal(decided.run.event, 'workflow_dispatch')
})

test('before the window closes the guard waits, at the deadline it acts', () => {
  const deadline = at('2026-12-09T15:17:00Z')
  assert.equal(decide({ now: at('2026-12-09T15:16:59Z'), slot, runs: [] }).action, 'wait')
  assert.equal(decide({ now: deadline, slot, runs: [] }).action, 'dispatch')
  assert.equal(decide({ now: at('2026-12-09T20:00:00Z'), slot, runs: [] }).action, 'dispatch')
})

test('yesterday’s run is not today’s, and a broken timestamp proves nothing', () => {
  const yesterday = [mapRun(delayed(48080423529, '2026-12-08T14:21:21Z'))]
  assert.equal(
    decide({ now: at('2026-12-09T16:00:00Z'), slot, runs: yesterday }).action,
    'dispatch',
  )
  assert.equal(
    decide({
      now: at('2026-12-09T16:00:00Z'),
      slot,
      runs: [mapRun({ ...delayed(1, ''), created_at: 'not an instant' })],
    }).action,
    'dispatch',
  )
})

test('the dispatch asks for the real night, and the depth that lets it retry itself', () => {
  assert.deepEqual(dispatchBody(), {
    ref: 'main',
    inputs: { 'dry-run': 'false', 'linux-only': 'false', 'retry-depth': '1' },
  })
  assert.deepEqual(Object.keys(DISPATCH_INPUTS), ['dry-run', 'linux-only', 'retry-depth'])
})

const fetching = (responses) => {
  const calls = []
  const fetchImpl = async (url, options = {}) => {
    calls.push({ url, options })
    const next = responses.shift()
    if (!next) throw new Error(`unexpected request ${url}`)
    return {
      ok: next.status < 400,
      status: next.status,
      json: async () => next.body,
      text: async () => JSON.stringify(next.body ?? ''),
    }
  }
  return { calls, fetchImpl }
}

test('the run list is read with the bot token and reduced to what is decided on', async () => {
  const { calls, fetchImpl } = fetching([{ status: 200, body: { workflow_runs: rawRuns } }])
  const runs = await readRuns({ repo: 'shady2k/nocx', token: 'ghs_token', fetchImpl })
  assert.equal(calls.length, 1)
  assert.match(
    calls[0].url,
    /^https:\/\/api\.github\.com\/repos\/shady2k\/nocx\/actions\/workflows\/nightly\.yml\/runs\?per_page=100$/,
  )
  assert.equal(calls[0].options.headers.Authorization, 'Bearer ghs_token')
  assert.equal(runs[0].createdAt, '2026-12-08T14:21:21Z')
  assert.equal(runs[0].conclusion, 'failure')
})

test('a failed read is an error, never a night without a run', async () => {
  const { fetchImpl } = fetching([{ status: 403, body: 'Resource not accessible' }])
  await assert.rejects(readRuns({ repo: 'shady2k/nocx', token: 'bad', fetchImpl }), /answered 403/)
})

test('the dispatch is the POST the workflow documents, and its run id is read back', async () => {
  const { calls, fetchImpl } = fetching([
    { status: 204 },
    { status: 200, body: { workflow_runs: [] } },
    {
      status: 200,
      body: {
        workflow_runs: [
          {
            id: 49000000001,
            event: 'workflow_dispatch',
            status: 'queued',
            conclusion: null,
            created_at: '2026-12-09T18:00:01Z',
            html_url: 'https://github.com/shady2k/nocx/actions/runs/49000000001',
          },
        ],
      },
    },
  ])
  const dispatched = await dispatchNightly({
    repo: 'shady2k/nocx',
    token: 'ghs_token',
    fetchImpl,
    since: at('2026-12-09T18:00:00Z'),
    sleep: async () => {},
  })
  assert.equal(dispatched.id, 49000000001)
  assert.equal(
    calls[0].url,
    'https://api.github.com/repos/shady2k/nocx/actions/workflows/nightly.yml/dispatches',
  )
  assert.equal(calls[0].options.method, 'POST')
  assert.deepEqual(JSON.parse(calls[0].options.body), {
    ref: 'main',
    inputs: { 'dry-run': 'false', 'linux-only': 'false', 'retry-depth': '1' },
  })
  assert.equal(calls[0].options.headers.Authorization, 'Bearer ghs_token')
  assert.match(calls[1].url, /event=workflow_dispatch/)
})

test('a dispatch whose run id never appears is reported, not retried into a second night', async () => {
  const { calls, fetchImpl } = fetching([
    { status: 204 },
    { status: 200, body: { workflow_runs: rawRuns } },
    { status: 200, body: { workflow_runs: rawRuns } },
  ])
  const dispatched = await dispatchNightly({
    repo: 'shady2k/nocx',
    token: 'ghs_token',
    fetchImpl,
    since: at('2026-12-09T18:00:00Z'),
    sleep: async () => {},
    attempts: 2,
  })
  assert.equal(dispatched, null)
  assert.equal(calls.filter((call) => call.options.method === 'POST').length, 1)
  const line = logLine({
    now: at('2026-12-09T18:00:00Z'),
    result: decide({ now: at('2026-12-09T18:00:00Z'), slot, runs: [] }),
    dispatched,
  })
  assert.match(
    line,
    /dispatched Nightly \(dry-run=false linux-only=false retry-depth=1\) as run unknown$/,
  )
})

test('the line says which run filled the night, and the dry run says it did not', () => {
  const result = decide({ now: at('2026-12-09T18:00:00Z'), slot, runs: [] })
  const filled = logLine({
    now: at('2026-12-09T18:00:00Z'),
    result,
    dispatched: {
      id: 49000000001,
      htmlUrl: 'https://github.com/shady2k/nocx/actions/runs/49000000001',
    },
  })
  assert.equal(
    filled,
    'nightly-guard: 2026-12-09T18:00:00.000Z slot=2026-12-09T03:17:00.000Z deadline=2026-12-09T15:17:00.000Z no Nightly run since the slot and the window closed at 2026-12-09T15:17:00.000Z; dispatched Nightly (dry-run=false linux-only=false retry-depth=1) as run 49000000001 https://github.com/shady2k/nocx/actions/runs/49000000001',
  )
  const rehearsal = logLine({
    now: at('2026-12-09T18:00:00Z'),
    result,
    dispatched: null,
    dryRun: true,
  })
  assert.match(
    rehearsal,
    /would dispatch Nightly \(dry-run=false linux-only=false retry-depth=1\)$/,
  )
})

// THE CLI, which is what the timer runs: the proof of both arms goes through it.
const scratch = () => mkdtempSync(join(tmpdir(), 'nocx-guard-'))
const writeRuns = (dir, runs) => {
  const path = join(dir, 'runs.json')
  writeFileSync(path, JSON.stringify({ total_count: runs.length, workflow_runs: runs }), 'utf8')
  return path
}

const guard = (args, env = {}) =>
  spawnSync(process.execPath, [script, ...args], {
    encoding: 'utf8',
    env: { PATH: process.env.PATH, ...env },
  })

test('a day whose run GitHub started leaves the guard silent, and needs no token to say so', () => {
  const dir = scratch()
  const runs = writeRuns(dir, rawRuns)
  const result = guard(['--now', '2026-12-08T15:30:00Z', '--runs-file', runs], {
    NOCX_GUARD_STATE_DIR: join(dir, 'state'),
    NOCX_GUARD_TOKEN_FILE: join(dir, 'no-such-token'),
  })
  assert.equal(result.status, 0, result.stderr)
  assert.equal(result.stdout.trim().split('\n').length, 1, 'one line per guard run')
  assert.match(
    result.stdout,
    /run 48080423529 \(schedule, completed\/failure\) started 2026-12-08T14:21:21Z/,
  )
  assert.match(result.stdout, /nothing to do\n$/)
  const heartbeat = JSON.parse(readFileSync(join(dir, 'state', 'nightly-guard.json'), 'utf8'))
  assert.equal(heartbeat.action, 'present')
  assert.equal(heartbeat.dryRun, false)
})

test('a gap rehearsed through the CLI dispatches nothing in a dry run and says what it would', () => {
  const dir = scratch()
  const runs = writeRuns(dir, [])
  const result = guard(['--dry-run', '--now', '2026-12-09T16:00:00Z', '--runs-file', runs], {
    NOCX_GUARD_STATE_DIR: join(dir, 'state'),
    NOCX_GUARD_TOKEN_FILE: join(dir, 'no-such-token'),
  })
  assert.equal(result.status, 0, result.stderr)
  assert.match(result.stdout, /would dispatch Nightly/)
  const heartbeat = JSON.parse(readFileSync(join(dir, 'state', 'nightly-guard.json'), 'utf8'))
  assert.equal(heartbeat.action, 'would-dispatch')
})

test('a gap with no bot token is a loud failure, not a silent night', () => {
  const dir = scratch()
  const runs = writeRuns(dir, [])
  const result = guard(['--now', '2026-12-09T16:00:00Z', '--runs-file', runs], {
    NOCX_GUARD_STATE_DIR: join(dir, 'state'),
    NOCX_GUARD_TOKEN_FILE: join(dir, 'no-such-token'),
  })
  assert.equal(result.status, 1)
  assert.equal(result.stdout, '')
  assert.match(
    result.stderr,
    /cannot read the bot token at .*no-such-token.*never falls back to a personal token/,
  )
  const heartbeat = JSON.parse(readFileSync(join(dir, 'state', 'nightly-guard.json'), 'utf8'))
  assert.equal(heartbeat.action, 'failed')
})

test('the guard refuses a clock and a workflow it cannot read', () => {
  const dir = scratch()
  const runs = writeRuns(dir, [])
  const badNow = guard(['--now', 'yesterday', '--runs-file', runs], {
    NOCX_GUARD_STATE_DIR: join(dir, 'state'),
  })
  assert.equal(badNow.status, 1)
  assert.match(badNow.stderr, /--now is not an instant/)
  const stepWorkflow = join(dir, 'nightly.yml')
  writeFileSync(
    stepWorkflow,
    workflow.replace("- cron: '17 3,9,15,21 * * *'", "- cron: '*/10 * * * *'"),
  )
  const badCron = guard(['--runs-file', runs], {
    NOCX_GUARD_STATE_DIR: join(dir, 'state'),
    NOCX_GUARD_WORKFLOW: stepWorkflow,
  })
  assert.equal(badCron.status, 1)
  assert.match(badCron.stderr, /not a fixed daily instant/)
})

test('the heartbeat is the guard’s sign of life, and --status reads it', () => {
  const dir = scratch()
  const path = writeHeartbeat(dir, { checkedAt: '2026-12-09T18:00:00.000Z', action: 'present' })
  assert.equal(path, join(dir, 'nightly-guard.json'))
  assert.match(readFileSync(path, 'utf8'), /"action": "present"/)
  const status = guard(['--status'], { NOCX_GUARD_STATE_DIR: dir })
  assert.equal(status.status, 0, status.stderr)
  assert.match(status.stdout, /"checkedAt": "2026-12-09T18:00:00.000Z"/)
  const never = guard(['--status'], { NOCX_GUARD_STATE_DIR: join(dir, 'never') })
  assert.equal(never.status, 1)
  assert.match(never.stderr, /this guard has not run on this machine/)
})
