#!/usr/bin/env node
// Deterministic, non-LLM pull request merge gate (nocx-dc935, nocx-sasr4).
//
// Closes two measured merge-gate bypasses on `main`:
//   * nocx-dc935 (PR #1161): merged without an independent approving review
//     event on the final head commit.
//   * nocx-sasr4 (PR #1061): merged with `mergeable_state: unknown` while CI
//     checks were still queued (and `ci-e2e (webkit, 2)` later failed).
//
// This script lives under `scripts/release/` because `ci-pipeline` runs
// `node --test scripts/release/*.test.*` on every pull request without needing
// a `.github/workflows/ci.yml` edit (the bot App lacks `workflows` permission,
// `nocx-vh2hr.1.38`), matching `scripts/release/nightly-schedule-guard.mjs`.
//
// Usage:
//   node scripts/release/merge-gate.mjs --pr <n> [--repo owner/name]
//   node scripts/release/merge-gate.mjs --merge --pr <n> --allowed-merger <login> [--method squash|merge|rebase] [--delete-branch]
//   node scripts/release/merge-gate.mjs --audit --pr <n> [--repo owner/name] [--allowed-merger <login>]
//   node scripts/release/merge-gate.mjs --fixture <path> [--audit] [--format json|text]
//
// Exit codes: 0 allow (and merged when --merge), 1 refuse, 2 usage or API error.
// Note: client-side --allowed-merger checks cannot replace server-side GitHub
// rulesets (Option 2 + Option 1) when an actor already holds write access to main.
import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { githubClient } from './promotion-github.mjs'

export const DEFAULT_REQUIRED_CHECKS = Object.freeze(['changes', 'ci-pipeline'])
const ALLOWED_MODES = new Set(['check', 'merge', 'audit'])
const ALLOWED_METHODS = new Set(['squash', 'merge', 'rebase'])
const ALLOWED_CHECK_CONCLUSIONS = new Set(['success', 'skipped', 'neutral'])
const ALLOWED_WORKFLOW_CONCLUSIONS = new Set(['success', 'skipped', 'neutral'])
const DECISIVE_REVIEW_STATES = new Set(['APPROVED', 'CHANGES_REQUESTED', 'DISMISSED'])
const PUSH_ACTIVITY_TYPES = new Set(['push', 'force_push', 'branch_creation'])

const USAGE = `Usage: node scripts/release/merge-gate.mjs [options]

Modes:
  --pr <number>            Check a live pull request before merging (default mode)
  --merge                  With --pr, run \`gh pr merge --match-head-commit <sha>\` only if allowed
                           and the authenticated GitHub viewer is independent and in --allowed-merger
  --audit                  Verify an already-merged pull request (checks timestamps <= merged_at
                           and merged_by independence)
  --fixture <path>         Evaluate a JSON fixture instead of calling GitHub (cannot use --merge)

Options:
  --repo <owner/name>      GitHub repository (defaults to \`gh repo view\`)
  --required <name>        Required check context that must conclude success (repeatable;
                           defaults to: ${DEFAULT_REQUIRED_CHECKS.join(', ')})
  --min-approvals <n>      Minimum distinct APPROVED reviewers on head SHA (default: 1)
  --allowed-merger <login> Identity permitted to run --merge or appear as merged_by (repeatable;
                           required for --merge; client-side guard only, not a ruleset substitute)
  --exclude-actor <login>  Additional actor forbidden from approving or merging (repeatable)
  --method <mode>          Merge method for --merge: squash, merge, or rebase (default: squash)
  --delete-branch          Pass --delete-branch to \`gh pr merge\`
  --format <text|json>     Output format (default: text)
  -h, --help               Show this help text

Examples:
  node scripts/release/merge-gate.mjs --pr 1284 --repo shady2k/nocx
  node scripts/release/merge-gate.mjs --merge --pr 1284 --allowed-merger coordinator-bot[bot] --method squash --delete-branch
  node scripts/release/merge-gate.mjs --audit --pr 1061 --repo shady2k/nocx --format json
`

const lower = (value) => (typeof value === 'string' ? value.trim().toLowerCase() : '')

const parseTime = (value) => {
  if (typeof value !== 'string' || !value.trim()) return Number.NaN
  return Date.parse(value)
}

function compareByIdThenTime(a, b, timeFields) {
  const idA = Number(a?.id)
  const idB = Number(b?.id)
  if (Number.isFinite(idA) && Number.isFinite(idB) && idA !== idB) return idA - idB
  const timeOf = (item) => {
    for (const field of timeFields) {
      const parsed = parseTime(item?.[field])
      if (Number.isFinite(parsed)) return parsed
    }
    return 0
  }
  return timeOf(a) - timeOf(b)
}

function latestByKey(items, keyFn, timeFields) {
  const latest = new Map()
  for (const item of items) {
    const key = keyFn(item)
    if (!key) continue
    const prev = latest.get(key)
    if (!prev || compareByIdThenTime(prev, item, timeFields) <= 0) latest.set(key, item)
  }
  return latest
}

function compareReviews(a, b) {
  const timeA = parseTime(a?.submitted_at)
  const timeB = parseTime(b?.submitted_at)
  if (Number.isFinite(timeA) && Number.isFinite(timeB) && timeA !== timeB) return timeA - timeB
  return compareByIdThenTime(a, b, ['submitted_at'])
}

function checkEvidenceTime(item, fields, mergedAt) {
  let sawField = false
  for (const field of fields) {
    const raw = item?.[field]
    if (typeof raw !== 'string' || !raw.trim()) continue
    sawField = true
    const parsed = parseTime(raw)
    if (!Number.isFinite(parsed) || parsed > mergedAt) return { ok: false, raw }
  }
  if (!sawField) return { ok: false, raw: 'missing' }
  return { ok: true, raw: '' }
}

function comparePushCandidates(a, b) {
  const aHasTime = Number.isFinite(a.time)
  const bHasTime = Number.isFinite(b.time)
  if (aHasTime && bHasTime && a.time !== b.time) return a.time - b.time
  if (aHasTime !== bHasTime) return aHasTime ? 1 : -1
  if (Number.isFinite(a.id) && Number.isFinite(b.id) && a.id !== b.id) return a.id - b.id
  return 0
}

export function extractLastPushActor(timeline, headSha, activity = []) {
  if (typeof headSha !== 'string' || !headSha) return ''
  const candidates = []
  if (Array.isArray(timeline)) {
    for (const event of timeline) {
      if (event?.event !== 'head_ref_force_pushed') continue
      const sha = event.commit_id || event.sha || ''
      const actor = typeof event.actor?.login === 'string' ? event.actor.login.trim() : ''
      if (sha !== headSha || !actor) continue
      candidates.push({ actor, time: parseTime(event.created_at), id: Number(event.id) })
    }
  }
  if (Array.isArray(activity)) {
    for (const entry of activity) {
      if (!PUSH_ACTIVITY_TYPES.has(lower(entry?.activity_type))) continue
      const sha = typeof entry?.after === 'string' ? entry.after.trim() : ''
      const actor = typeof entry?.actor?.login === 'string' ? entry.actor.login.trim() : ''
      if (sha !== headSha || !actor) continue
      candidates.push({ actor, time: parseTime(entry.timestamp), id: Number(entry.id) })
    }
  }
  let best = null
  for (const candidate of candidates) {
    if (!best || comparePushCandidates(best, candidate) <= 0) best = candidate
  }
  return best ? best.actor : ''
}

function validatePR(pr, mode, reasons) {
  if (!pr || typeof pr !== 'object') {
    reasons.push('missing or invalid pull request payload')
    return null
  }
  const headSha = typeof pr.head?.sha === 'string' ? pr.head.sha.trim() : ''
  const author = typeof pr.user?.login === 'string' ? pr.user.login.trim() : ''
  const state = lower(pr.state)
  if (!Number.isInteger(pr.number) || pr.number <= 0) reasons.push('invalid pull request number')
  if (!headSha) reasons.push('missing pull request head.sha')
  if (!author) reasons.push('missing pull request user.login')
  if (typeof pr.draft !== 'boolean') reasons.push('missing pull request draft flag')
  if (pr.draft === true) reasons.push('pull request is still a draft')

  if (mode === 'audit') {
    if (pr.merged !== true) reasons.push('audit mode requires a merged pull request')
    if (!Number.isFinite(parseTime(pr.merged_at))) reasons.push('missing pull request merged_at')
  } else {
    if (state !== 'open' || pr.merged === true)
      reasons.push(`pull request is not open for merge (state: ${pr.state ?? 'missing'})`)
    const mergeState = lower(pr.mergeable_state ?? pr.mergeStateStatus)
    if (mergeState !== 'clean')
      reasons.push(
        `mergeable_state is ${mergeState || 'missing'}, expected clean (not unknown/blocked/behind/unstable)`,
      )
  }
  return { headSha, author, mergedAt: mode === 'audit' ? parseTime(pr.merged_at) : Number.NaN }
}

function evaluateReviews({ reviews, headSha, excluded, minApprovals, mergedAt, audit, reasons }) {
  if (!Array.isArray(reviews)) {
    reasons.push('missing or invalid reviews list')
    return []
  }
  const sorted = [...reviews].sort(compareReviews)
  const latestByReviewer = new Map()
  for (const review of sorted) {
    const login = typeof review?.user?.login === 'string' ? review.user.login.trim() : ''
    const state = typeof review?.state === 'string' ? review.state.trim().toUpperCase() : ''
    if (!login || !DECISIVE_REVIEW_STATES.has(state)) continue
    if (audit && Number.isFinite(mergedAt)) {
      const submittedAt = parseTime(review.submitted_at)
      if (!Number.isFinite(submittedAt) || submittedAt > mergedAt) {
        if (state === 'APPROVED')
          reasons.push(`approval by ${login} was submitted after merge or has no timestamp`)
        continue
      }
    }
    latestByReviewer.set(lower(login), {
      login,
      state,
      commitId: typeof review.commit_id === 'string' ? review.commit_id.trim() : '',
    })
  }

  const approvers = []
  let staleCount = 0
  let selfCount = 0
  for (const [key, entry] of latestByReviewer) {
    if (entry.state === 'CHANGES_REQUESTED') {
      reasons.push(`active CHANGES_REQUESTED review by ${entry.login}`)
      continue
    }
    if (entry.state !== 'APPROVED') continue
    if (excluded.has(key)) {
      selfCount++
      reasons.push(`approval by ${entry.login} is not independent (author/last pusher/excluded)`)
      continue
    }
    if (!headSha || entry.commitId !== headSha) {
      staleCount++
      continue
    }
    approvers.push(entry.login)
  }

  if (approvers.length < minApprovals) {
    const detail = staleCount > 0 ? ` (${staleCount} stale approval(s) on older commit(s))` : ''
    const suffix = selfCount > 0 ? ` (${selfCount} non-independent approval(s) ignored)` : ''
    reasons.push(
      `no approving review event (APPROVED) on head ${headSha || '<missing>'}: got ${approvers.length}, need ${minApprovals}${detail}${suffix}`,
    )
  }
  return approvers
}

function evaluateChecks({
  checkRuns,
  commitStatus,
  workflowRuns,
  requiredChecks,
  mergedAt,
  audit,
  reasons,
}) {
  if (!Array.isArray(checkRuns)) {
    reasons.push('missing or invalid checkRuns list')
    return
  }
  if (checkRuns.length === 0) reasons.push('no check runs reported for pull request head')

  const latestChecks = latestByKey(checkRuns, (run) => run?.name?.trim(), [
    'started_at',
    'completed_at',
  ])
  const latestStatuses = new Map()
  if (audit && commitStatus == null) {
    reasons.push('missing commitStatus payload for audit')
  } else if (commitStatus != null) {
    if (typeof commitStatus !== 'object' || !Array.isArray(commitStatus.statuses)) {
      reasons.push('invalid commitStatus payload')
    } else {
      if (
        Number.isFinite(commitStatus.total_count) &&
        commitStatus.total_count > commitStatus.statuses.length
      ) {
        reasons.push(
          `incomplete commitStatus payload (${commitStatus.statuses.length}/${commitStatus.total_count} statuses)`,
        )
      }
      for (const [key, value] of latestByKey(commitStatus.statuses, (s) => s?.context?.trim(), [
        'updated_at',
        'created_at',
      ])) {
        latestStatuses.set(key, value)
      }
    }
  }

  const requiredSet = new Set(requiredChecks)
  for (const name of requiredSet) {
    const check = latestChecks.get(name)
    const status = latestStatuses.get(name)
    if (!check && !status) {
      reasons.push(`missing required check: ${name}`)
      continue
    }
    if (check && lower(check.status) === 'completed' && lower(check.conclusion) !== 'success') {
      reasons.push(
        `required check "${name}" must succeed (got conclusion: ${check.conclusion ?? 'null'})`,
      )
    }
  }

  for (const [name, check] of latestChecks) {
    const status = lower(check.status)
    const conclusion = lower(check.conclusion)
    if (status !== 'completed') {
      reasons.push(`check "${name}" is not completed (status: ${status || 'missing'})`)
      continue
    }
    if (!requiredSet.has(name) && !ALLOWED_CHECK_CONCLUSIONS.has(conclusion)) {
      reasons.push(`check "${name}" failed (conclusion: ${conclusion || 'null'})`)
      continue
    }
    if (audit && Number.isFinite(mergedAt)) {
      const completedAt = parseTime(check.completed_at)
      if (!Number.isFinite(completedAt) || completedAt > mergedAt)
        reasons.push(`check "${name}" completed after merge (${check.completed_at ?? 'missing'})`)
    }
  }

  for (const [context, status] of latestStatuses) {
    const state = lower(status.state)
    if (state !== 'success') {
      reasons.push(`commit status "${context}" is not success (state: ${state || 'missing'})`)
      continue
    }
    if (audit && Number.isFinite(mergedAt)) {
      const check = checkEvidenceTime(status, ['updated_at', 'created_at'], mergedAt)
      if (!check.ok) {
        reasons.push(
          `commit status "${context}" was recorded after merge or has no timestamp (${check.raw})`,
        )
      }
    }
  }

  if (workflowRuns === undefined) {
    if (audit) reasons.push('missing workflowRuns list for audit')
    return
  }
  if (!Array.isArray(workflowRuns)) {
    reasons.push('invalid workflowRuns list')
    return
  }
  const prRuns = workflowRuns.filter((run) => !run?.event || lower(run.event) === 'pull_request')
  if (prRuns.length === 0) {
    reasons.push('no pull_request workflow run found for pull request head')
    return
  }
  const latestRuns = latestByKey(
    prRuns,
    (run) => String(run?.workflow_id ?? run?.name ?? '').trim(),
    ['created_at', 'updated_at'],
  )
  for (const [key, run] of latestRuns) {
    const label = run.name || key
    const status = lower(run.status)
    const conclusion = lower(run.conclusion)
    if (status !== 'completed') {
      reasons.push(`workflow run "${label}" is not completed (status: ${status || 'missing'})`)
    } else if (!ALLOWED_WORKFLOW_CONCLUSIONS.has(conclusion)) {
      reasons.push(`workflow run "${label}" failed (conclusion: ${conclusion || 'null'})`)
    } else if (audit && Number.isFinite(mergedAt)) {
      const check = checkEvidenceTime(run, ['updated_at', 'completed_at'], mergedAt)
      if (!check.ok) {
        reasons.push(
          `workflow run "${label}" completed after merge or has no timestamp (${check.raw})`,
        )
      }
    }
  }
}

function evaluateMergerAuthority({ mode, pr, mergerActor, allowedMergers, excluded, reasons }) {
  const allowedList = Array.isArray(allowedMergers)
    ? allowedMergers.map((login) => (typeof login === 'string' ? login.trim() : ''))
    : null
  if (!allowedList || allowedList.some((login) => !login)) {
    reasons.push('invalid allowedMergers list')
    return ''
  }
  const allowedSet = new Set(allowedList.map(lower))
  if (mode === 'audit') {
    const mergedBy = typeof pr?.merged_by?.login === 'string' ? pr.merged_by.login.trim() : ''
    if (!mergedBy) {
      reasons.push('missing pull request merged_by for audit')
      return ''
    }
    if (excluded.has(lower(mergedBy))) {
      reasons.push(`merged_by actor "${mergedBy}" is not independent (author/last pusher/excluded)`)
    }
    if (allowedSet.size > 0 && !allowedSet.has(lower(mergedBy))) {
      reasons.push(
        `merged_by actor "${mergedBy}" is not in allowed mergers (${allowedList.join(', ')})`,
      )
    }
    return mergedBy
  }
  if (mode !== 'merge' && allowedSet.size === 0) return ''
  const actor = typeof mergerActor === 'string' ? mergerActor.trim() : ''
  if (!actor) {
    reasons.push('cannot verify merger identity from GitHub viewer')
    return ''
  }
  if (excluded.has(lower(actor))) {
    reasons.push(`merger actor "${actor}" cannot merge its own PR (author/last pusher/excluded)`)
  }
  if (allowedSet.size === 0) {
    reasons.push(
      `no --allowed-merger identity configured for --merge (refusing to merge as ${actor})`,
    )
  } else if (!allowedSet.has(lower(actor))) {
    reasons.push(`merger actor "${actor}" is not in allowed mergers (${allowedList.join(', ')})`)
  }
  return actor
}

export function evaluateMerge({
  pr,
  reviews,
  checkRuns,
  commitStatus = null,
  workflowRuns,
  requiredChecks = DEFAULT_REQUIRED_CHECKS,
  minApprovals = 1,
  lastPushActor = '',
  excludeActors = [],
  mergerActor = '',
  allowedMergers = [],
  mode = 'check',
}) {
  const reasons = []
  if (!ALLOWED_MODES.has(mode)) reasons.push(`invalid mode: ${String(mode)}`)
  const audit = mode === 'audit'
  if (!Number.isInteger(minApprovals) || minApprovals < 1)
    reasons.push(`invalid minApprovals: ${String(minApprovals)}`)
  if (
    !Array.isArray(requiredChecks) ||
    requiredChecks.some((name) => typeof name !== 'string' || !name.trim())
  )
    reasons.push('invalid requiredChecks list')

  const meta = validatePR(pr, mode, reasons)
  const resolvedLastPushActor = typeof lastPushActor === 'string' ? lastPushActor.trim() : ''
  if (!resolvedLastPushActor) {
    reasons.push(
      `last push actor for head ${meta?.headSha || '<missing>'} could not be verified from GitHub activity/timeline`,
    )
  }
  const excluded = new Set([
    lower(meta?.author),
    lower(resolvedLastPushActor),
    ...(Array.isArray(excludeActors) ? excludeActors.map(lower) : []),
  ])
  excluded.delete('')

  const resolvedMergerActor = evaluateMergerAuthority({
    mode,
    pr,
    mergerActor,
    allowedMergers,
    excluded,
    reasons,
  })
  const approvers = evaluateReviews({
    reviews,
    headSha: meta?.headSha ?? '',
    excluded,
    minApprovals: Number.isInteger(minApprovals) && minApprovals >= 1 ? minApprovals : 1,
    mergedAt: meta?.mergedAt ?? Number.NaN,
    audit,
    reasons,
  })
  evaluateChecks({
    checkRuns,
    commitStatus,
    workflowRuns,
    requiredChecks: Array.isArray(requiredChecks) ? requiredChecks : DEFAULT_REQUIRED_CHECKS,
    mergedAt: meta?.mergedAt ?? Number.NaN,
    audit,
    reasons,
  })

  return {
    allow: reasons.length === 0,
    mode,
    pr: pr?.number ?? null,
    headSha: meta?.headSha ?? '',
    approvers,
    mergerActor: resolvedMergerActor,
    requiredChecks: Array.isArray(requiredChecks) ? [...requiredChecks] : [],
    reasons,
  }
}

export function runMergeCommand({
  repo,
  prNumber,
  method = 'squash',
  deleteBranch = false,
  decision,
  gh = (args) => execFileSync('gh', args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }),
}) {
  if (!ALLOWED_METHODS.has(method)) throw new Error(`unsupported merge method: ${method}`)
  if (!decision?.allow) return decision
  if (!decision.headSha) throw new Error('cannot merge without a verified headSha')
  if (decision.mode !== 'merge' || !decision.mergerActor) {
    throw new Error(
      'runMergeCommand requires a merge-authorized decision (mode=merge with verified mergerActor)',
    )
  }
  const args = [
    'pr',
    'merge',
    String(prNumber),
    '--repo',
    repo,
    '--match-head-commit',
    decision.headSha,
    `--${method}`,
  ]
  if (deleteBranch) args.push('--delete-branch')
  gh(args)
  return decision
}

function fetchViewerLogin(github) {
  // REST GET /user returns 403 for GitHub App installation tokens, whereas GraphQL viewer works.
  const payload = JSON.parse(github.gh(['api', 'graphql', '-f', 'query={ viewer { login } }']))
  return typeof payload?.data?.viewer?.login === 'string' ? payload.data.viewer.login.trim() : ''
}

function fetchSnapshot(github, repo, prNumber, { resolveViewer = false } = {}) {
  const pr = github.api(`repos/${repo}/pulls/${prNumber}`)
  const headSha = pr?.head?.sha
  if (typeof headSha !== 'string' || !headSha.trim())
    throw new Error(`PR #${prNumber} is missing head.sha`)
  const reviews = github.pages(`repos/${repo}/pulls/${prNumber}/reviews`)
  const checkRuns = github.pages(`repos/${repo}/commits/${headSha}/check-runs`, 'check_runs')
  const commitStatus = github.api(`repos/${repo}/commits/${headSha}/status`)
  const workflowRuns = github.pages(
    `repos/${repo}/actions/runs?event=pull_request&head_sha=${headSha}`,
    'workflow_runs',
  )
  const timeline = github.pages(`repos/${repo}/issues/${prNumber}/timeline`)
  let activity = []
  const headRepo = typeof pr.head?.repo?.full_name === 'string' ? pr.head.repo.full_name.trim() : ''
  const headRef = typeof pr.head?.ref === 'string' ? pr.head.ref.trim() : ''
  if (headRepo && headRef) {
    const encodedRef = headRef.split('/').map(encodeURIComponent).join('/')
    const response = github.api(
      `repos/${headRepo}/activity?ref=refs/heads/${encodedRef}&direction=desc&per_page=100`,
    )
    if (!Array.isArray(response))
      throw new Error(`invalid GitHub activity list for ${headRepo}:${headRef}`)
    activity = response
  }
  return {
    pr,
    reviews,
    checkRuns,
    commitStatus,
    workflowRuns,
    lastPushActor: extractLastPushActor(timeline, headSha, activity),
    mergerActor: resolveViewer ? fetchViewerLogin(github) : '',
  }
}

function parseArgs(argv) {
  const opts = {
    mode: 'check',
    merge: false,
    repo: '',
    pr: null,
    fixture: '',
    required: [],
    minApprovals: 1,
    allowedMergers: [],
    excludeActors: [],
    method: 'squash',
    deleteBranch: false,
    format: 'text',
    help: false,
  }
  const valueOf = (i, flag) => {
    const val = argv[i + 1]
    if (val === undefined) throw new Error(`${flag} requires a value`)
    return val
  }
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]
    if (arg === '-h' || arg === '--help') opts.help = true
    else if (arg === '--merge') opts.merge = true
    else if (arg === '--audit') opts.mode = 'audit'
    else if (arg === '--delete-branch') opts.deleteBranch = true
    else if (arg === '--pr') opts.pr = Number(valueOf(i++, arg))
    else if (arg === '--repo') opts.repo = valueOf(i++, arg).trim()
    else if (arg === '--fixture') opts.fixture = valueOf(i++, arg)
    else if (arg === '--required') opts.required.push(valueOf(i++, arg).trim())
    else if (arg === '--min-approvals') opts.minApprovals = Number(valueOf(i++, arg))
    else if (arg === '--allowed-merger') opts.allowedMergers.push(valueOf(i++, arg).trim())
    else if (arg === '--exclude-actor') opts.excludeActors.push(valueOf(i++, arg).trim())
    else if (arg === '--method') opts.method = valueOf(i++, arg).trim()
    else if (arg === '--format') opts.format = valueOf(i++, arg).trim()
    else throw new Error(`unknown option: ${arg}`)
  }
  if (opts.help) return opts
  if (opts.merge && opts.mode === 'audit') throw new Error('--merge and --audit cannot be combined')
  if (opts.merge && opts.fixture) throw new Error('--merge cannot be used with --fixture')
  if (!ALLOWED_METHODS.has(opts.method)) throw new Error(`invalid --method: ${opts.method}`)
  if (opts.format !== 'text' && opts.format !== 'json')
    throw new Error(`invalid --format: ${opts.format}`)
  if (!Number.isInteger(opts.minApprovals) || opts.minApprovals < 1)
    throw new Error('--min-approvals must be an integer >= 1')
  if (!opts.fixture && (!Number.isInteger(opts.pr) || opts.pr <= 0))
    throw new Error('pass --pr <positive integer> or --fixture <path>')
  if (opts.fixture && opts.pr !== null) throw new Error('--pr and --fixture cannot be combined')
  if (opts.required.some((name) => !name)) throw new Error('--required cannot be empty')
  if (opts.allowedMergers.some((login) => !login))
    throw new Error('--allowed-merger cannot be empty')
  return opts
}

function formatDecision(decision, format) {
  if (format === 'json') return `${JSON.stringify(decision, null, 2)}\n`
  const head = decision.headSha ? decision.headSha.slice(0, 12) : '<missing>'
  const header = `merge-gate: ${decision.allow ? 'ALLOW' : 'REFUSE'} PR #${decision.pr ?? '?'} (${head}, mode=${decision.mode})`
  if (decision.allow) {
    const mergerLine = decision.mergerActor ? `\n  merger: ${decision.mergerActor}` : ''
    return `${header}\n  approvers: ${decision.approvers.join(', ')}${mergerLine}\n`
  }
  return `${header}\n${decision.reasons.map((reason) => `  - ${reason}`).join('\n')}\n`
}

export function main(argv = process.argv.slice(2)) {
  let opts
  try {
    opts = parseArgs(argv)
  } catch (error) {
    process.stderr.write(`merge-gate: ${error.message}\n`)
    return 2
  }
  if (opts.help) {
    process.stdout.write(USAGE)
    return 0
  }

  const mode = opts.merge ? 'merge' : opts.mode
  let snapshot
  let repo = opts.repo
  let github
  try {
    if (opts.fixture) {
      snapshot = JSON.parse(readFileSync(opts.fixture, 'utf8'))
    } else {
      github = githubClient()
      if (!repo)
        repo = github
          .gh(['repo', 'view', '--json', 'nameWithOwner', '--jq', '.nameWithOwner'])
          .trim()
      if (!/^[^/\s]+\/[^/\s]+$/.test(repo)) throw new Error(`invalid repository: ${repo}`)
      const resolveViewer = mode === 'merge' || (mode === 'check' && opts.allowedMergers.length > 0)
      snapshot = fetchSnapshot(github, repo, opts.pr, { resolveViewer })
    }
  } catch (error) {
    process.stderr.write(`merge-gate: ${error.message}\n`)
    return 2
  }

  const decision = evaluateMerge({
    ...snapshot,
    requiredChecks: opts.required.length > 0 ? opts.required : DEFAULT_REQUIRED_CHECKS,
    minApprovals: opts.minApprovals,
    allowedMergers: opts.allowedMergers.length > 0 ? opts.allowedMergers : snapshot.allowedMergers,
    excludeActors: opts.excludeActors,
    mode,
  })

  if (opts.merge && decision.allow) {
    try {
      runMergeCommand({
        repo,
        prNumber: opts.pr,
        method: opts.method,
        deleteBranch: opts.deleteBranch,
        decision,
        gh: github.gh,
      })
    } catch (error) {
      process.stderr.write(`merge-gate: merge failed: ${error.message}\n`)
      return 2
    }
  }

  process.stdout.write(formatDecision(decision, opts.format))
  return decision.allow ? 0 : 1
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  process.exitCode = main()
}
