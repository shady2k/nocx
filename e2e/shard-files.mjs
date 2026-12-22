#!/usr/bin/env node
import { spawnSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const root = join(here, '..')
const manifest = JSON.parse(readFileSync(join(here, 'shard-duration-seconds.json'), 'utf8'))

export const DEFAULT_SHARD_COUNT = 4
export const MAX_CHANGED_SPEC_REPEATS = 3
export const REPEAT_BUDGET_SECONDS = 40 * 60

/** Match scripts/repeat-changed-specs.mjs when estimating repeat count for a shard. */
export function repeatCountForSeconds(seconds) {
  if (seconds === 0) return MAX_CHANGED_SPEC_REPEATS
  return Math.min(MAX_CHANGED_SPEC_REPEATS, Math.floor(REPEAT_BUDGET_SECONDS / seconds))
}

export function assertShardCount(shardCount) {
  if (!Number.isInteger(shardCount) || shardCount < 1)
    throw new Error(`shard count must be a positive integer, received ${shardCount}`)
}

export function assertShardNumber(shardNumber, shardCount) {
  if (!Number.isInteger(shardNumber) || shardNumber < 1 || shardNumber > shardCount)
    throw new Error(`shard must be between 1 and ${shardCount}, received ${shardNumber}`)
}

export function planShards(
  project,
  files,
  measured,
  caseCounts = {},
  shardCount = DEFAULT_SHARD_COUNT,
  changedSpecs = [],
) {
  if (!['chromium', 'webkit'].includes(project))
    throw new Error(`unknown browser project: ${project}`)
  assertShardCount(shardCount)
  if (new Set(files).size !== files.length)
    throw new Error('duplicate spec file in collected tests')
  const priorCases = measured.case_counts ?? {}
  const totalPriorCases = Object.values(priorCases).reduce((total, count) => total + count, 0)
  const meanSecondsPerCase = totalPriorCases
    ? Object.values(measured.seconds).reduce((total, seconds) => total + seconds, 0) /
      totalPriorCases
    : 0
  const estimates = []
  const durations = {}
  for (const file of files) {
    const currentCases = caseCounts[file] ?? 0
    const oldSeconds = measured.seconds[file]
    const oldCases = priorCases[file] ?? 0
    if (oldSeconds > 0 && oldCases > 0 && currentCases === oldCases) {
      durations[file] = oldSeconds
    } else if (oldSeconds === undefined || oldCases === 0) {
      durations[file] = currentCases * meanSecondsPerCase
      estimates.push({ file, seconds: durations[file], reason: 'no measured spec duration' })
    } else if (currentCases !== oldCases) {
      durations[file] = (oldSeconds * currentCases) / oldCases
      estimates.push({
        file,
        seconds: durations[file],
        reason: `case count changed ${oldCases} → ${currentCases}`,
      })
    } else {
      durations[file] = oldSeconds
    }
  }
  // Chromium repeats run after the ordinary shard on the same runner, sharing
  // the repeat script's measured budget so estimates match what will run.
  // For changed specs, compare the net change in specs keeping at least one
  // repeat, then the net change in total spec-repeat runs, before total time.
  // Comparing only the candidate shard's next repeat count let a spec that
  // drops a shard from 1 repeat to 0 tie with an already-over-budget shard and
  // wipe out repeats earned by specs already assigned there.
  const repeatedFiles = new Set(project === 'chromium' ? changedSpecs : [])
  const estimatedCost = (file) =>
    durations[file] * (1 + (repeatedFiles.has(file) ? repeatCountForSeconds(durations[file]) : 0))
  const shards = Array.from({ length: shardCount }, () => ({
    files: [],
    seconds: 0,
    repeatSeconds: 0,
    cases: 0,
  }))
  const changedSeconds = Array(shardCount).fill(0)
  const changedCounts = Array(shardCount).fill(0)
  const projected = (index, file) => {
    const duration = durations[file]
    const isRepeated = repeatedFiles.has(file)
    const prevChanged = changedSeconds[index]
    const prevCount = changedCounts[index]
    const prevRepeats = repeatCountForSeconds(prevChanged)
    const nextChanged = prevChanged + (isRepeated ? duration : 0)
    const nextCount = prevCount + (isRepeated ? 1 : 0)
    const nextRepeats = repeatCountForSeconds(nextChanged)
    const prevRepeatedSpecs = prevRepeats > 0 ? prevCount : 0
    const nextRepeatedSpecs = nextRepeats > 0 ? nextCount : 0
    return {
      deltaRepeatedSpecs: nextRepeatedSpecs - prevRepeatedSpecs,
      deltaSpecRepeats: nextCount * nextRepeats - prevCount * prevRepeats,
      total: shards[index].seconds + duration + nextChanged * nextRepeats,
    }
  }
  for (const file of [...files].sort(
    (a, b) => estimatedCost(b) - estimatedCost(a) || a.localeCompare(b),
  )) {
    const isRepeated = repeatedFiles.has(file)
    let bestIndex = 0
    let best = projected(0, file)
    for (let index = 1; index < shardCount; index++) {
      const candidate = projected(index, file)
      const isBetter =
        isRepeated && candidate.deltaRepeatedSpecs !== best.deltaRepeatedSpecs
          ? candidate.deltaRepeatedSpecs > best.deltaRepeatedSpecs
          : isRepeated && candidate.deltaSpecRepeats !== best.deltaSpecRepeats
            ? candidate.deltaSpecRepeats > best.deltaSpecRepeats
            : candidate.total < best.total
      if (isBetter) {
        bestIndex = index
        best = candidate
      }
    }
    const shard = shards[bestIndex]
    shard.files.push(file)
    shard.seconds += durations[file]
    if (isRepeated) {
      changedSeconds[bestIndex] += durations[file]
      changedCounts[bestIndex] += 1
    }
    shard.repeatSeconds =
      changedSeconds[bestIndex] * repeatCountForSeconds(changedSeconds[bestIndex])
    shard.cases += caseCounts[file] ?? 0
  }
  return { project, shards, durations, estimates }
}

export function assertCoverage(files, expectedCases, shards) {
  const assignedFiles = shards.flatMap((shard) => shard.files)
  if (
    assignedFiles.length !== files.length ||
    new Set(assignedFiles).size !== files.length ||
    files.some((file) => !assignedFiles.includes(file))
  ) {
    throw new Error('shard lists do not cover each collected spec file exactly once')
  }
  if (shards.reduce((total, shard) => total + shard.cases, 0) !== expectedCases) {
    throw new Error('shard lists do not cover each collected test case exactly once')
  }
}

function collectSpecFiles(suites, parent = '') {
  const out = []
  for (const suite of suites ?? []) {
    const file = suite.file || parent
    if (suite.specs?.length) {
      for (const spec of suite.specs) {
        const specFile = spec.file || file
        if (!specFile) throw new Error(`Playwright listed a test without a file: ${spec.title}`)
        out.push({ id: spec.id, file: `e2e/${specFile}`, tests: spec.tests ?? [] })
      }
    }
    out.push(...collectSpecFiles(suite.suites, file))
  }
  return out
}

function playwrightListing(project) {
  const result = spawnSync(
    'npx',
    ['playwright', 'test', '--list', '--project', project, '--reporter=json'],
    {
      cwd: root,
      encoding: 'utf8',
      maxBuffer: 64 * 1024 * 1024,
    },
  )
  if (result.error) throw result.error
  if (result.status !== 0)
    throw new Error(`Playwright listing exited ${result.status}: ${result.stderr}`)
  // Playwright's JSON reporter writes JSON to stdout, while Node's test runner
  // summaries from test files may also appear there. Keep the complete JSON object.
  const start = result.stdout.indexOf('{')
  const end = result.stdout.lastIndexOf('}')
  if (start < 0 || end < start)
    throw new Error(`Playwright listing emitted no JSON: ${result.stdout}${result.stderr}`)
  const report = JSON.parse(result.stdout.slice(start, end + 1))
  if (report.errors?.length)
    throw new Error(`Playwright listing failed: ${JSON.stringify(report.errors)}`)
  return collectSpecFiles(report.suites)
}

function run(project, shardNumber, planOnly = false, shardCount = DEFAULT_SHARD_COUNT) {
  assertShardCount(shardCount)
  assertShardNumber(shardNumber, shardCount)
  const specs = playwrightListing(project)
  const files = [...new Set(specs.map((spec) => spec.file))].sort()
  const counts = Object.fromEntries(
    files.map((file) => [file, specs.filter((spec) => spec.file === file).length]),
  )
  const projectManifest = manifest.projects[project]
  if (!projectManifest) throw new Error(`no measured timings for ${project}`)
  const changedSpecs = (process.env.NOCX_E2E_CHANGED_SPECS ?? '').split(/\s+/).filter(Boolean)
  const plan = planShards(project, files, projectManifest, counts, shardCount, changedSpecs)
  const expectedCases = specs.length
  assertCoverage(files, expectedCases, plan.shards)
  const selected = plan.shards[shardNumber - 1]
  const sourceRuns = manifest.source_runs.map((run) => run.run_id).join(', ')
  console.log(
    `Duration plan (${sourceRuns}): ${plan.shards.map((shard, index) => `${index + 1}=${shard.cases} tests/${(shard.seconds / 60).toFixed(1)} estimated min`).join(', ')}`,
  )
  if (project === 'chromium' && changedSpecs.length) {
    console.log(
      `Estimated changed-spec repeat work (spec-minutes): ${plan.shards.map((shard, index) => `${index + 1}=${(shard.repeatSeconds / 60).toFixed(1)}`).join(', ')}`,
    )
  }
  if (plan.estimates.length) {
    const names = plan.estimates.map(({ file, reason }) => `${file} (${reason})`).join(', ')
    console.log(`Timing estimates for unmeasured or changed files: ${names}`)
  }
  console.log(
    `Coverage verified: ${plan.shards.reduce((n, shard) => n + shard.cases, 0)} test cases across ${files.length} spec files; each assigned once.`,
  )
  if (planOnly) return
  if (selected.files.length === 0) {
    throw new Error(
      `shard ${shardNumber} of ${shardCount} has no spec files; refusing to run Playwright without a selection`,
    )
  }
  const reportFile = join(root, 'test-results', `playwright-${project}-${shardNumber}.json`)
  const result = spawnSync(
    'npx',
    [
      'playwright',
      'test',
      ...selected.files.slice().sort(),
      '--project',
      project,
      '--reporter=line,json',
    ],
    {
      cwd: root,
      stdio: 'inherit',
      env: { ...process.env, PLAYWRIGHT_JSON_OUTPUT_NAME: reportFile },
    },
  )
  if (result.error) throw result.error
  process.exitCode = result.status ?? 1
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  const args = process.argv.slice(2)
  const planOnly = args.includes('--plan')
  const actualArgs = args.filter((arg) => arg !== '--plan')
  const known = new Set(['--project', '--shard', '--total'])
  const values = {}
  let malformed = actualArgs.length % 2 !== 0
  for (let index = 0; !malformed && index < actualArgs.length; index += 2) {
    const flag = actualArgs[index]
    if (!known.has(flag) || values[flag] !== undefined) malformed = true
    else values[flag] = actualArgs[index + 1]
  }
  if (malformed || values['--project'] === undefined || values['--shard'] === undefined) {
    console.error(
      'Usage: node e2e/shard-files.mjs --project chromium|webkit --shard <1..N> [--total <N>] [--plan]',
    )
    process.exitCode = 2
  } else {
    const total =
      values['--total'] ?? (process.env.NOCX_E2E_SHARD_TOTAL || String(DEFAULT_SHARD_COUNT))
    try {
      run(values['--project'], Number(values['--shard']), planOnly, Number(total))
    } catch (error) {
      console.error(error instanceof Error ? error.message : error)
      process.exitCode = 1
    }
  }
}
