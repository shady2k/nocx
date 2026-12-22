import test from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { assertCoverage, planShards, repeatCountForSeconds } from '../e2e/shard-files.mjs'
import { buildDurationManifest, collectReport } from './refresh-e2e-shard-durations.mjs'

const planner = fileURLToPath(new URL('../e2e/shard-files.mjs', import.meta.url))

test('duration-balanced shard plan assigns each measured file exactly once', () => {
  const files = ['e2e/a.spec.ts', 'e2e/b.spec.ts', 'e2e/c.spec.ts', 'e2e/d.spec.ts']
  const measured = {
    seconds: {
      'e2e/a.spec.ts': 100,
      'e2e/b.spec.ts': 80,
      'e2e/c.spec.ts': 20,
      'e2e/d.spec.ts': 10,
    },
    case_counts: {
      'e2e/a.spec.ts': 10,
      'e2e/b.spec.ts': 8,
      'e2e/c.spec.ts': 2,
      'e2e/d.spec.ts': 1,
    },
  }
  const caseCounts = {
    'e2e/a.spec.ts': 10,
    'e2e/b.spec.ts': 8,
    'e2e/c.spec.ts': 2,
    'e2e/d.spec.ts': 1,
  }
  const plan = planShards('chromium', files, measured, caseCounts)

  assertCoverage(files, 21, plan.shards)
  assert.equal(new Set(plan.shards.flatMap((shard) => shard.files)).size, files.length)
  assert.ok(Math.abs(plan.shards[0].seconds - plan.shards[1].seconds) <= 20)
})

test('unmeasured and changed specs use estimates while removed manifest specs are ignored', () => {
  const files = ['e2e/new.spec.ts', 'e2e/changed.spec.ts', 'e2e/kept.spec.ts']
  const measured = {
    seconds: {
      'e2e/changed.spec.ts': 20,
      'e2e/kept.spec.ts': 10,
      'e2e/removed.spec.ts': 50,
    },
    case_counts: {
      'e2e/changed.spec.ts': 4,
      'e2e/kept.spec.ts': 2,
      'e2e/removed.spec.ts': 10,
    },
  }
  const caseCounts = { 'e2e/new.spec.ts': 3, 'e2e/changed.spec.ts': 6, 'e2e/kept.spec.ts': 2 }
  const plan = planShards('chromium', files, measured, caseCounts)
  assert.equal(plan.durations['e2e/new.spec.ts'], 15)
  assert.equal(plan.durations['e2e/changed.spec.ts'], 30)
  assert.deepEqual(plan.estimates.map(({ file }) => file).sort(), [
    'e2e/changed.spec.ts',
    'e2e/new.spec.ts',
  ])
  assertCoverage(files, 11, plan.shards)
})

test('the exact-coverage assertion rejects a duplicate assignment', () => {
  const files = ['e2e/a.spec.ts', 'e2e/b.spec.ts']
  const shards = [
    { files: ['e2e/a.spec.ts'], cases: 1 },
    { files: ['e2e/a.spec.ts', 'e2e/b.spec.ts'], cases: 2 },
  ]
  assert.throws(() => assertCoverage(files, 3, shards), /spec file exactly once/)
})

test('duration-balanced shard plan spreads the suite across four shards by default', () => {
  const durations = { a: 9, b: 8, c: 7, d: 6, e: 5, f: 4, g: 3, h: 2, i: 1, j: 1 }
  const files = Object.keys(durations).map((name) => `e2e/${name}.spec.ts`)
  const measured = {
    seconds: Object.fromEntries(files.map((file) => [file, durations[file.slice(4, 5)]])),
    case_counts: Object.fromEntries(files.map((file) => [file, durations[file.slice(4, 5)]])),
  }
  const caseCounts = { ...measured.case_counts }
  const plan = planShards('chromium', files, measured, caseCounts)

  assert.equal(plan.shards.length, 4)
  assertCoverage(files, 46, plan.shards)
  assert.equal(
    new Set(plan.shards.flatMap((shard) => shard.files)).size,
    files.length,
    'every spec file is assigned to exactly one shard',
  )
  const loads = plan.shards.map((shard) => shard.seconds)
  assert.ok(Math.max(...loads) - Math.min(...loads) <= 2, `shard loads are balanced: ${loads}`)
  for (const shard of plan.shards) assert.ok(shard.files.length > 0, 'no shard is empty')
})

test('duration-balanced shard plan still splits explicitly into two shards', () => {
  const files = ['e2e/a.spec.ts', 'e2e/b.spec.ts', 'e2e/c.spec.ts', 'e2e/d.spec.ts']
  const measured = {
    seconds: {
      'e2e/a.spec.ts': 100,
      'e2e/b.spec.ts': 80,
      'e2e/c.spec.ts': 20,
      'e2e/d.spec.ts': 10,
    },
    case_counts: {
      'e2e/a.spec.ts': 10,
      'e2e/b.spec.ts': 8,
      'e2e/c.spec.ts': 2,
      'e2e/d.spec.ts': 1,
    },
  }
  const caseCounts = { ...measured.case_counts }
  const plan = planShards('chromium', files, measured, caseCounts, 2)

  assert.equal(plan.shards.length, 2)
  assertCoverage(files, 21, plan.shards)
  assert.deepEqual(
    plan.shards.map((shard) => shard.files.length),
    [2, 2],
  )
})

test('Chromium balances changed-spec repeats without duplicating ordinary cases', () => {
  const files = ['e2e/a.spec.ts', 'e2e/b.spec.ts', 'e2e/c.spec.ts', 'e2e/d.spec.ts']
  const caseCounts = Object.fromEntries(files.map((file) => [file, 1]))
  const measured = {
    seconds: Object.fromEntries(files.map((file, i) => [file, 8 - i])),
    case_counts: caseCounts,
  }
  const changed = [files[0], files[3], files[3], 'e2e/absent.spec.ts']
  const plan = planShards('chromium', files, measured, caseCounts, 2, changed)

  assertCoverage(files, 4, plan.shards)
  assert.deepEqual(
    plan.shards.map(({ seconds, repeatSeconds }) => seconds + repeatSeconds),
    [32, 33],
  )
  assert.deepEqual(
    planShards('webkit', files, measured, caseCounts, 2, changed),
    planShards('webkit', files, measured, caseCounts, 2),
  )
})

test('planShards applies the repeat budget ceiling when changed specs exceed 800s', () => {
  const files = ['e2e/c1.spec.ts', 'e2e/c2.spec.ts', 'e2e/o1.spec.ts', 'e2e/o2.spec.ts']
  const caseCounts = Object.fromEntries(files.map((file) => [file, 1]))
  const measured = {
    seconds: {
      'e2e/c1.spec.ts': 900,
      'e2e/c2.spec.ts': 750,
      'e2e/o1.spec.ts': 590,
      'e2e/o2.spec.ts': 580,
    },
    case_counts: caseCounts,
  }
  const plan = planShards('chromium', files, measured, caseCounts, 2, [
    'e2e/c1.spec.ts',
    'e2e/c2.spec.ts',
  ])

  assertCoverage(files, 4, plan.shards)
  assert.deepEqual(
    plan.shards.map(({ seconds, repeatSeconds }) => seconds + repeatSeconds),
    [3580, 3290],
  )
  assert.equal(repeatCountForSeconds(0), 3)
  assert.equal(repeatCountForSeconds(800), 3)
  assert.equal(repeatCountForSeconds(800.001), 2)
  assert.equal(repeatCountForSeconds(1200), 2)
  assert.equal(repeatCountForSeconds(1200.001), 1)
  assert.equal(repeatCountForSeconds(2400), 1)
  assert.equal(repeatCountForSeconds(2400.001), 0)
})

test('planShards never trades away available repeats for a smaller projected total', () => {
  const files = ['e2e/c1.spec.ts', 'e2e/c2.spec.ts']
  const caseCounts = Object.fromEntries(files.map((file) => [file, 1]))
  const measured = {
    seconds: { 'e2e/c1.spec.ts': 1200, 'e2e/c2.spec.ts': 1250 },
    case_counts: caseCounts,
  }
  const plan = planShards('chromium', files, measured, caseCounts, 2, files)

  assertCoverage(files, 2, plan.shards)
  assert.deepEqual(
    plan.shards.map((shard) => shard.files),
    [['e2e/c1.spec.ts'], ['e2e/c2.spec.ts']],
  )
  assert.deepEqual(
    plan.shards.map(({ seconds }) => repeatCountForSeconds(seconds)),
    [2, 1],
  )
  assert.deepEqual(
    plan.shards.map(({ seconds, repeatSeconds }) => seconds + repeatSeconds),
    [3600, 2500],
  )

  const tied = planShards(
    'chromium',
    files,
    { seconds: { 'e2e/c1.spec.ts': 800, 'e2e/c2.spec.ts': 800 }, case_counts: caseCounts },
    caseCounts,
    2,
    files,
  )
  assert.deepEqual(
    tied.shards.map((shard) => shard.files),
    [['e2e/c1.spec.ts'], ['e2e/c2.spec.ts']],
  )
  assert.deepEqual(
    tied.shards.map(({ seconds }) => repeatCountForSeconds(seconds)),
    [3, 3],
  )
})

function summarizeChangedRepeats(shards, secondsByFile, changedFiles) {
  const changed = new Set(changedFiles)
  return shards.map((shard) => {
    const shardChanged = shard.files.filter((file) => changed.has(file))
    const changedSeconds = shardChanged.reduce((sum, file) => sum + secondsByFile[file], 0)
    const repeats = repeatCountForSeconds(changedSeconds)
    return {
      changedSeconds,
      repeats,
      repeatedSpecs: repeats > 0 ? shardChanged.length : 0,
      specRepeats: shardChanged.length * repeats,
      repeatSeconds: changedSeconds * repeats,
    }
  })
}

test('planShards preserves final-plan repeats when one spec exceeds the repeat budget', () => {
  const files = [
    'e2e/c1.spec.ts',
    'e2e/c2.spec.ts',
    'e2e/c3.spec.ts',
    'e2e/c4.spec.ts',
    'e2e/c5.spec.ts',
  ]
  const caseCounts = Object.fromEntries(files.map((file) => [file, 1]))
  const seconds = {
    'e2e/c1.spec.ts': 2700,
    'e2e/c2.spec.ts': 700,
    'e2e/c3.spec.ts': 650,
    'e2e/c4.spec.ts': 600,
    'e2e/c5.spec.ts': 550,
  }
  const plan = planShards(
    'chromium',
    files,
    { seconds, case_counts: caseCounts },
    caseCounts,
    2,
    files,
  )

  assertCoverage(files, 5, plan.shards)
  const summary = summarizeChangedRepeats(plan.shards, seconds, files)
  assert.deepEqual(
    plan.shards.map((shard) => shard.files),
    [
      ['e2e/c2.spec.ts', 'e2e/c3.spec.ts', 'e2e/c4.spec.ts'],
      ['e2e/c1.spec.ts', 'e2e/c5.spec.ts'],
    ],
  )
  assert.deepEqual(
    summary.map((item) => item.repeats),
    [1, 0],
  )
  assert.equal(
    summary.reduce((sum, item) => sum + item.repeatedSpecs, 0),
    3,
  )
  assert.equal(
    summary.reduce((sum, item) => sum + item.specRepeats, 0),
    3,
  )
  assert.deepEqual(
    plan.shards.map((shard) => shard.repeatSeconds),
    summary.map((item) => item.repeatSeconds),
  )
  assert.deepEqual(
    plan.shards.map(({ seconds: shardSeconds, repeatSeconds }) => shardSeconds + repeatSeconds),
    [3900, 3250],
  )

  const pairFiles = ['e2e/c1.spec.ts', 'e2e/c2.spec.ts']
  const pairCases = { 'e2e/c1.spec.ts': 1, 'e2e/c2.spec.ts': 1 }
  const pairSeconds = { 'e2e/c1.spec.ts': 2700, 'e2e/c2.spec.ts': 300 }
  const pairPlan = planShards(
    'chromium',
    pairFiles,
    { seconds: pairSeconds, case_counts: pairCases },
    pairCases,
    2,
    pairFiles,
  )
  assertCoverage(pairFiles, 2, pairPlan.shards)
  assert.deepEqual(
    pairPlan.shards.map((shard) => shard.files),
    [['e2e/c1.spec.ts'], ['e2e/c2.spec.ts']],
  )
  assert.deepEqual(
    summarizeChangedRepeats(pairPlan.shards, pairSeconds, pairFiles).map((item) => item.repeats),
    [0, 3],
  )
})

test('planShards keeps the higher-repeat shard when an extra spec must zero one shard', () => {
  const files = ['e2e/c1.spec.ts', 'e2e/c2.spec.ts', 'e2e/c3.spec.ts']
  const caseCounts = Object.fromEntries(files.map((file) => [file, 1]))
  const seconds = {
    'e2e/c1.spec.ts': 1300,
    'e2e/c2.spec.ts': 1300,
    'e2e/c3.spec.ts': 1200,
  }
  const plan = planShards(
    'chromium',
    files,
    { seconds, case_counts: caseCounts },
    caseCounts,
    2,
    files,
  )

  assertCoverage(files, 3, plan.shards)
  assert.deepEqual(
    plan.shards.map((shard) => shard.files),
    [['e2e/c3.spec.ts'], ['e2e/c1.spec.ts', 'e2e/c2.spec.ts']],
  )
  const summary = summarizeChangedRepeats(plan.shards, seconds, files)
  assert.deepEqual(
    summary.map((item) => item.repeats),
    [2, 0],
  )
  assert.equal(
    summary.reduce((sum, item) => sum + item.specRepeats, 0),
    2,
  )
})

test('four-shard assignment is deterministic, ties resolved by file name and lowest shard', () => {
  const files = ['e2e/z.spec.ts', 'e2e/a.spec.ts', 'e2e/m.spec.ts', 'e2e/b.spec.ts']
  const measured = {
    seconds: Object.fromEntries(files.map((file) => [file, 10])),
    case_counts: Object.fromEntries(files.map((file) => [file, 1])),
  }
  const plan = planShards('chromium', files, measured, measured.case_counts, 4)

  assert.deepEqual(
    plan.shards.map((shard) => shard.files),
    [['e2e/a.spec.ts'], ['e2e/b.spec.ts'], ['e2e/m.spec.ts'], ['e2e/z.spec.ts']],
  )
  assert.deepEqual(
    planShards('chromium', files, measured, measured.case_counts, 4),
    plan,
    'the same input produces the same plan',
  )
})

test('planShards rejects a shard count that is not a positive integer', () => {
  const files = ['e2e/a.spec.ts']
  const measured = { seconds: { 'e2e/a.spec.ts': 1 }, case_counts: { 'e2e/a.spec.ts': 1 } }
  for (const shardCount of [0, -1, 1.5, NaN]) {
    assert.throws(
      () => planShards('chromium', files, measured, measured.case_counts, shardCount),
      /shard count must be a positive integer/,
      `shardCount ${shardCount} is refused`,
    )
  }
})

test('the shard-files CLI refuses a shard outside the shard total', () => {
  const result = spawnSync(
    process.execPath,
    [planner, '--project', 'chromium', '--shard', '5', '--total', '4', '--plan'],
    { encoding: 'utf8' },
  )
  assert.equal(result.status, 1)
  assert.match(result.stderr, /shard must be between 1 and 4, received 5/)
})

test('the shard-files CLI refuses a shard total that is not a positive integer', () => {
  const result = spawnSync(
    process.execPath,
    [planner, '--project', 'chromium', '--shard', '1', '--total', '0', '--plan'],
    { encoding: 'utf8' },
  )
  assert.equal(result.status, 1)
  assert.match(result.stderr, /shard count must be a positive integer/)
})

test('duration-balanced shard plan is deterministic', () => {
  const files = ['e2e/a.spec.ts', 'e2e/b.spec.ts', 'e2e/c.spec.ts']
  const measured = {
    seconds: { 'e2e/a.spec.ts': 15, 'e2e/b.spec.ts': 10, 'e2e/c.spec.ts': 5 },
    case_counts: { 'e2e/a.spec.ts': 3, 'e2e/b.spec.ts': 2, 'e2e/c.spec.ts': 1 },
  }
  assert.deepEqual(planShards('chromium', files, measured), planShards('chromium', files, measured))
})

test('refresh script rebuilds per-browser durations from Playwright JSON reports', () => {
  const makeReport = (project, base, duration) => ({
    suites: [
      {
        file: `${base}.spec.ts`,
        specs: [
          {
            id: `${project}-${base}`,
            file: `${base}.spec.ts`,
            tests: [{ projectName: project, results: [{ duration }] }],
          },
        ],
      },
    ],
  })
  const manifest = buildDurationManifest(
    [
      { project: 'chromium', report: makeReport('chromium', 'a', 12500) },
      { project: 'chromium', report: makeReport('chromium', 'b', 500) },
      { project: 'webkit', report: makeReport('webkit', 'a', 22000) },
      { project: 'webkit', report: makeReport('webkit', 'b', 4000) },
    ],
    'run-123',
  )
  assert.equal(manifest.projects.chromium.seconds['e2e/a.spec.ts'], 12.5)
  assert.equal(manifest.projects.chromium.case_counts['e2e/a.spec.ts'], 1)
  assert.equal(manifest.projects.chromium.seconds['e2e/b.spec.ts'], 0.5)
  assert.equal(manifest.projects.webkit.seconds['e2e/a.spec.ts'], 22)
  assert.equal(manifest.projects.webkit.seconds['e2e/b.spec.ts'], 4)
  assert.equal(manifest.source_runs[0].run_id, 'run-123')
})

test('refresh script tolerates JSON report files whose result has not run yet', () => {
  const report = {
    suites: [
      {
        file: 'not-run.spec.ts',
        specs: [
          {
            id: 'not-run',
            file: 'not-run.spec.ts',
            tests: [{ projectName: 'chromium', results: [] }],
          },
        ],
      },
    ],
  }
  const collected = collectReport(report, 'chromium')
  assert.equal(collected.get('not-run').duration, 0)
})
