#!/usr/bin/env node
// A NIGHTLY GITHUB NEVER STARTED PUBLISHES NOTHING, AND NOBODY NOTICES
// (nocx-vh2hr.1.37). The other half of a missed night is already covered:
// `retry-runner-shortage` re-dispatches a run that started and lost a hosted
// runner (nocx-vh2hr.1.36, ADR-cj0nt45h). That job cannot help when there is no
// run at all, and on 2026-12-09 that is exactly what happened: `nightly.yml` is
// `state: active` with `cron: '17 3 * * *'` on `main`, and GitHub started
// nothing for the slot. The owner found out only when he wanted the update.
//
// GitHub documents this behaviour: scheduled workflows are delayed under load
// and dropped on low-activity repositories. Measured on this repository, the
// delay is not minutes but HOURS — 2026-12-06 11:50Z, 12-07 13:18Z and 12-08
// 14:21Z for their own 03:17Z slots, i.e. 8h33m, 10h01m and 11h04m. So a guard
// cannot ask at the slot ("is today's run here?") — at 03:17Z the answer is
// always no. It asks after the window the delay has ever taken, and only then
// does it act.
//
// WHAT IS WATCHED, EXACTLY: the night's Nightly run of this workflow, by its
// `created_at`, since the slot the workflow's own cron names. ANY state counts
// — `queued`, `in_progress`, `success`, `failure`, `cancelled` — because the
// point is to fill a gap GitHub left, not to judge the run that filled it. A
// failed run is `retry-runner-shortage`'s to recover, and a cancelled one is a
// person's decision; in both cases a second dispatch would be a second build of
// the same night, which docs/agents/nightly.md refuses (the dated tag is part
// of the signed provenance).
//
// WHY THE SLOT IS READ FROM THE WORKFLOW AND NOT WRITTEN HERE. The slot is the
// cron in `.github/workflows/nightly.yml`. A number copied into this file would
// be a second owner of one fact: the day the cron moves, the guard goes on
// watching yesterday's instant and either dispatches a duplicate or misses the
// gap entirely, silently. So the cron is parsed from the workflow the guard
// dispatches, and anything but one fixed daily instant fails the guard loudly.
//
// WHY A DISPATCH AND NOT A DIFFERENT CRON. ADR-0097 and docs/agents/nightly.md
// keep the daily schedule and the fresh-dispatch recovery; this adds the one
// caller GitHub was supposed to be. The dispatch carries inputs a person would
// give a real night — `dry-run=false`, `linux-only=false` — and `retry-depth=1`,
// because a dispatched Nightly never re-dispatches itself without a positive
// depth (ADR-cj0nt45h), and a night lost to a missing runner on the guard's own
// dispatch would otherwise be lost twice.
import { mkdirSync, readFileSync, renameSync, writeFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

// The window the delay has ever taken, rounded up: 11h04m measured on
// 2026-12-08. The guard acts only after `slot + 12h`, so a scheduled run that
// GitHub merely delayed is never duplicated; a run that appears later than 12h
// is treated as gone, which is the failure this guard exists to catch.
export const DELAY_HOURS = 12

export const WORKFLOW = 'nightly.yml'
export const WORKFLOW_FILE = `.github/workflows/${WORKFLOW}`

// The inputs a person gives a real night, plus the depth that lets the
// dispatched run recover itself from a runner GitHub never assigned.
export const DISPATCH_INPUTS = Object.freeze({
  'dry-run': 'false',
  'linux-only': 'false',
  'retry-depth': '1',
})

export const DEFAULT_REPO = 'shady2k/nocx'
// The bot's installation token, republished by `gh-app-token-refresh` every 45
// minutes. The guard reads it per run and holds no credential of its own; no
// personal token is involved.
export const DEFAULT_TOKEN_FILE = '/run/gh-app-token/token'
export const DEFAULT_API = 'https://api.github.com'

// The one repository this guard belongs to; overridable so a test or a
// rehearsal never needs the real one.
export const rootOf = (scriptPath) => resolve(dirname(scriptPath), '..', '..')

// THE SLOT IS THE WORKFLOW'S OWN CRON, parsed rather than copied: a second
// number for one instant is a second answer waiting to disagree. Every shape
// but one fixed daily instant (`M H * * *`) fails closed, because the guard
// cannot name the slot it watches otherwise, and a guard that watches nothing
// is worse than no guard: it would report "no run since the slot" every hour
// and dispatch on every one of them.
export function readSlot(workflow) {
  const crons = [...workflow.matchAll(/^\s*-\s*cron:\s*['"]?([^'"]+?)['"]?\s*$/gm)].map((match) =>
    match[1].trim(),
  )
  if (crons.length !== 1)
    throw new Error(
      `nightly.yml carries ${crons.length} cron schedules; this guard watches exactly one, so it cannot decide which instant the day's run belongs to`,
    )
  const [cron] = crons
  const fields = cron.split(/\s+/)
  const [minute, hour, day, month, weekday] = fields
  if (fields.length !== 5 || day !== '*' || month !== '*' || weekday !== '*')
    throw new Error(
      `the nightly cron "${cron}" is not a fixed daily instant; the guard cannot name the slot it watches`,
    )
  if (!/^\d{1,2}$/.test(minute) || !/^\d{1,2}(?:,\d{1,2})*$/.test(hour))
    throw new Error(
      `the nightly cron "${cron}" is not a fixed daily instant; the guard cannot name the slot it watches`,
    )
  const hours = hour.split(',').map(Number)
  if (hours.some((h) => h > 23) || Number(minute) > 59)
    throw new Error(`the nightly cron "${cron}" is not a valid instant of the day`)
  const sortedHours = [...new Set(hours)].sort((a, b) => a - b)
  return { hour: sortedHours[0], hours: sortedHours, minute: Number(minute), cron }
}

// The day's slot in UTC, at the instant the cron names.
export function slotFor(slot, now) {
  return new Date(
    Date.UTC(
      now.getUTCFullYear(),
      now.getUTCMonth(),
      now.getUTCDate(),
      slot.hour,
      slot.minute,
      0,
      0,
    ),
  )
}

export const deadlineFor = (slotInstant) =>
  new Date(slotInstant.getTime() + DELAY_HOURS * 60 * 60 * 1000)

// GitHub's run list, reduced to the fields this decision reads. The API's field
// names stay in one place so the decision below is about runs, not JSON.
export const mapRun = (run) => ({
  id: run.id,
  event: run.event,
  status: run.status,
  conclusion: run.conclusion ?? null,
  createdAt: run.created_at,
  htmlUrl: run.html_url,
})

const timeOf = (run) => Date.parse(run.createdAt)
export const since = (runs, instant) =>
  runs.filter((run) => Number.isFinite(timeOf(run)) && timeOf(run) >= instant.getTime())

// A run that has not happened yet is not the day's run: a rehearsal of a past
// day substitutes the clock, and the run list it reads is today's.
export const until = (runs, instant) =>
  runs.filter((run) => Number.isFinite(timeOf(run)) && timeOf(run) <= instant.getTime())

// THE WHOLE DECISION, as one function, so both arms are testable without a
// token: a day's run present → nothing; the window still open → nothing; no run
// after the window → dispatch. `runs` is already the workflow's own list (the
// endpoint is scoped to `nightly.yml`), so any event counts: a person's manual
// night fills the gap just as well as GitHub's cron, and racing one is worse
// than the gap.
export function decide({ now, slot, runs = [] }) {
  const slotInstant = slotFor(slot, now)
  const deadline = deadlineFor(slotInstant)
  const dayRuns = until(since(runs, slotInstant), now).sort((a, b) => timeOf(b) - timeOf(a))
  if (dayRuns.length > 0)
    return {
      action: 'present',
      slot: slotInstant,
      deadline,
      run: dayRuns[0],
      reason: `run ${dayRuns[0].id} (${dayRuns[0].event}, ${dayRuns[0].status}${
        dayRuns[0].conclusion ? `/${dayRuns[0].conclusion}` : ''
      }) started ${dayRuns[0].createdAt} is since the slot`,
    }
  if (now.getTime() < deadline.getTime())
    return {
      action: 'wait',
      slot: slotInstant,
      deadline,
      reason: `no run since the slot, and GitHub has until ${deadline.toISOString()} to start one`,
    }
  return {
    action: 'dispatch',
    slot: slotInstant,
    deadline,
    reason: `no Nightly run since the slot and the window closed at ${deadline.toISOString()}`,
  }
}

export const dispatchBody = () => ({ ref: 'main', inputs: { ...DISPATCH_INPUTS } })

// ONE LINE PER RUN, and one only: the journal of a guard that says nothing is
// indistinguishable from a guard that stopped working, and a line that omits
// the id of the run it started leaves the reader to guess which run the night
// became.
export function logLine({ now, result, dispatched, dryRun = false }) {
  const head = `nightly-guard: ${now.toISOString()} slot=${result.slot.toISOString()} deadline=${result.deadline.toISOString()}`
  if (result.action !== 'dispatch') return `${head} ${result.reason}; nothing to do`
  const inputs = Object.entries(DISPATCH_INPUTS)
    .map(([key, value]) => `${key}=${value}`)
    .join(' ')
  if (dryRun) return `${head} ${result.reason}; would dispatch Nightly (${inputs})`
  return `${head} ${result.reason}; dispatched Nightly (${inputs}) as run ${
    dispatched ? `${dispatched.id}${dispatched.htmlUrl ? ` ${dispatched.htmlUrl}` : ''}` : 'unknown'
  }`
}

const fail = (message) => {
  throw new Error(message)
}

const apiHeaders = (token, body) => ({
  Accept: 'application/vnd.github+json',
  Authorization: `Bearer ${token}`,
  'X-GitHub-Api-Version': '2022-11-28',
  'User-Agent': 'nocx-nightly-guard',
  ...(body ? { 'Content-Type': 'application/json' } : {}),
})

async function github(path, { token, api, fetchImpl, method = 'GET', body }) {
  const response = await fetchImpl(`${api}${path}`, {
    method,
    headers: apiHeaders(token, body),
    ...(body ? { body: JSON.stringify(body) } : {}),
  })
  if (!response.ok)
    fail(`${method} ${path} answered ${response.status}: ${(await response.text()).slice(0, 500)}`)
  if (response.status === 204) return null
  return response.json()
}

// The workflow's own runs, the newest page of them. The page is filtered here
// rather than by GitHub's `created` query: a query whose syntax silently
// matches nothing looks exactly like a night GitHub skipped, and that mistake
// would cost a duplicate dispatch.
export async function readRuns({ repo, token, api = DEFAULT_API, fetchImpl = fetch } = {}) {
  const body = await github(`/repos/${repo}/actions/workflows/${WORKFLOW}/runs?per_page=100`, {
    token,
    api,
    fetchImpl,
  })
  return (body?.workflow_runs ?? []).map(mapRun)
}

// GitHub answers a dispatch with 204 and no run id, so the id is read back from
// the run list. It is the newest `workflow_dispatch` created at or after the
// dispatch instant; if it cannot be found the publication is still under way
// and only the log line is poorer, so that is reported rather than failed.
//
// `since` is the REAL instant the dispatch happened, and never the clock the
// decision was made with: a rehearsal substitutes `--now`, and reading the id
// against that instant found nothing on the first live run of this guard — the
// simulated 18:00Z is later than the run GitHub created at 15:01Z, so a real
// dispatch logged `run unknown`. Code and clock are two different facts.
export async function dispatchNightly({
  repo,
  token,
  api = DEFAULT_API,
  fetchImpl = fetch,
  since = new Date(),
  sleep = (ms) => new Promise((done) => setTimeout(done, ms)),
  attempts = 10,
} = {}) {
  const dispatchedAt = new Date(since.getTime() - 5000)
  await github(`/repos/${repo}/actions/workflows/${WORKFLOW}/dispatches`, {
    token,
    api,
    fetchImpl,
    method: 'POST',
    body: dispatchBody(),
  })
  for (let attempt = 0; attempt < attempts; attempt += 1) {
    if (attempt > 0) await sleep(3000)
    const body = await github(
      `/repos/${repo}/actions/workflows/${WORKFLOW}/runs?event=workflow_dispatch&per_page=10`,
      { token, api, fetchImpl },
    )
    const found = (body?.workflow_runs ?? [])
      .map(mapRun)
      .find((run) => Number.isFinite(timeOf(run)) && timeOf(run) >= dispatchedAt.getTime())
    if (found) return found
  }
  return null
}

// The heartbeat: a guard that has not run is a fact a person must be able to
// read without waiting for the next silence to be explained. Written after
// every run, including the ones that did nothing.
export function writeHeartbeat(dir, record) {
  mkdirSync(dir, { recursive: true })
  const path = join(dir, 'nightly-guard.json')
  const temporary = `${path}.tmp`
  writeFileSync(temporary, `${JSON.stringify(record, null, 2)}\n`, 'utf8')
  renameSync(temporary, path)
  return path
}

export const stateDir = (env = process.env) =>
  env.NOCX_GUARD_STATE_DIR ||
  join(env.XDG_STATE_HOME || join(env.HOME || homedir(), '.local/state'), 'nocx')

const readToken = (path) => {
  let token
  try {
    token = readFileSync(path, 'utf8').trim()
  } catch (error) {
    fail(
      `cannot read the bot token at ${path} (${error.code}); the guard never falls back to a personal token`,
    )
  }
  if (!token) fail(`the bot token at ${path} is empty`)
  return token
}

const parseNow = (value) => {
  if (!value) return new Date()
  const parsed = new Date(value)
  if (Number.isNaN(parsed.getTime())) fail(`--now is not an instant: ${value}`)
  return parsed
}

// The runs a rehearsal or a proof substitutes for the day's real list: the
// decision is exercised on an input a test controls, while the dispatch it
// causes is the real one. Accepts the API's own shape so a fixture can be a
// trimmed real record.
export const runsFromFile = (path) => {
  const body = JSON.parse(readFileSync(path, 'utf8'))
  const runs = Array.isArray(body) ? body : body.workflow_runs
  if (!Array.isArray(runs)) fail(`${path} carries no run list`)
  return runs.map(mapRun)
}

const USAGE = `usage: nightly-schedule-guard.mjs [run] [--dry-run] [--now <instant>] [--runs-file <path>]
       nightly-schedule-guard.mjs --status

  run            decide from GitHub's own run list and dispatch the Nightly when the
                 day's run never started (default)
  --dry-run      decide and log, never dispatch
  --now <iso>    decide as if this instant were now (a rehearsal of a past day)
  --runs-file    substitute the run list, so a gap can be proven without waiting
                 for one; the dispatch stays real
  --status       print the heartbeat of the last check on this machine`

export async function main({
  argv = process.argv.slice(2),
  env = process.env,
  fetchImpl = fetch,
  sleep,
  stdout = (line) => console.log(line),
  stderr = (line) => console.error(line),
  scriptPath = fileURLToPath(import.meta.url),
} = {}) {
  if (argv.includes('--help') || argv.includes('-h')) {
    stdout(USAGE)
    return 0
  }
  const dir = stateDir(env)
  if (argv.includes('--status')) {
    try {
      stdout(readFileSync(join(dir, 'nightly-guard.json'), 'utf8').trim())
      return 0
    } catch (error) {
      stderr(
        `nightly-guard: no heartbeat at ${join(dir, 'nightly-guard.json')} (${error.code}); this guard has not run on this machine`,
      )
      return 1
    }
  }

  const dryRun = argv.includes('--dry-run')
  const value = (flag) => {
    const index = argv.indexOf(flag)
    return index === -1 ? undefined : argv[index + 1]
  }
  const now = parseNow(value('--now'))
  const workflowPath = env.NOCX_GUARD_WORKFLOW || join(rootOf(scriptPath), WORKFLOW_FILE)
  const slot = readSlot(readFileSync(workflowPath, 'utf8'))
  const repo = env.NOCX_GUARD_REPO || DEFAULT_REPO
  const api = env.NOCX_GUARD_API || DEFAULT_API

  let result
  let dispatched = null
  try {
    const substituted = value('--runs-file')
    const runs = substituted
      ? runsFromFile(substituted)
      : await readRuns({
          repo,
          token: readToken(env.NOCX_GUARD_TOKEN_FILE || DEFAULT_TOKEN_FILE),
          api,
          fetchImpl,
        })
    result = decide({ now, slot, runs })
    if (result.action === 'dispatch' && !dryRun)
      dispatched = await dispatchNightly({
        repo,
        token: readToken(env.NOCX_GUARD_TOKEN_FILE || DEFAULT_TOKEN_FILE),
        api,
        fetchImpl,
        ...(sleep ? { sleep } : {}),
      })
  } catch (error) {
    stderr(`nightly-guard: ${now.toISOString()} failed: ${error.message}`)
    try {
      writeHeartbeat(dir, {
        checkedAt: now.toISOString(),
        action: 'failed',
        error: error.message,
      })
    } catch (heartbeatError) {
      stderr(`nightly-guard: heartbeat not written: ${heartbeatError.message}`)
    }
    return 1
  }

  stdout(logLine({ now, result, dispatched, dryRun }))
  try {
    writeHeartbeat(dir, {
      checkedAt: now.toISOString(),
      slot: result.slot.toISOString(),
      deadline: result.deadline.toISOString(),
      action: dryRun && result.action === 'dispatch' ? 'would-dispatch' : result.action,
      run: result.run
        ? {
            id: result.run.id,
            event: result.run.event,
            status: result.run.status,
            conclusion: result.run.conclusion,
            createdAt: result.run.createdAt,
          }
        : null,
      dispatched: dispatched ? { id: dispatched.id, htmlUrl: dispatched.htmlUrl } : null,
      dryRun,
    })
  } catch (error) {
    stderr(`nightly-guard: heartbeat not written: ${error.message}`)
  }
  return 0
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href)
  process.exitCode = await main()
