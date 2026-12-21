import test from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  DEFAULT_REQUIRED_CHECKS,
  evaluateMerge,
  extractLastPushActor,
  runMergeCommand,
} from './merge-gate.mjs'

const SCRIPT = resolve(fileURLToPath(new URL('./merge-gate.mjs', import.meta.url)))
const HEAD_SHA = '420a7f55160ad798f5dff9ed2407ced946f3393a'
const OLD_SHA = '3b01ab7c3b8058c129d5f7e0319cbf332440d448'

function basePR(overrides = {}) {
  return {
    number: 1300,
    state: 'open',
    merged: false,
    draft: false,
    mergeable_state: 'clean',
    merged_at: null,
    auto_merge: null,
    base: { ref: 'main' },
    head: { sha: HEAD_SHA },
    user: { login: 'shady2k-dev-bot[bot]' },
    ...overrides,
  }
}

function review(overrides = {}) {
  return {
    id: 100,
    user: { login: 'reviewer-bot[bot]' },
    state: 'APPROVED',
    commit_id: HEAD_SHA,
    submitted_at: '2026-12-21T08:00:00Z',
    ...overrides,
  }
}

function checkRun(overrides = {}) {
  return {
    id: 10,
    name: 'changes',
    status: 'completed',
    conclusion: 'success',
    started_at: '2026-12-21T07:50:00Z',
    completed_at: '2026-12-21T07:51:00Z',
    ...overrides,
  }
}

function workflowRun(overrides = {}) {
  return {
    id: 500,
    name: 'CI',
    workflow_id: 1,
    event: 'pull_request',
    status: 'completed',
    conclusion: 'success',
    created_at: '2026-12-21T07:49:00Z',
    updated_at: '2026-12-21T07:55:00Z',
    ...overrides,
  }
}

function greenInput(overrides = {}) {
  return {
    pr: basePR(),
    reviews: [review()],
    checkRuns: [
      checkRun({ id: 10, name: 'changes' }),
      checkRun({ id: 11, name: 'ci-pipeline', completed_at: '2026-12-21T07:53:00Z' }),
      checkRun({ id: 12, name: 'ci-e2e', conclusion: 'skipped' }),
    ],
    commitStatus: { state: 'pending', total_count: 0, statuses: [] },
    workflowRuns: [workflowRun()],
    requiredChecks: DEFAULT_REQUIRED_CHECKS,
    lastPushActor: 'shady2k-dev-bot[bot]',
    ...overrides,
  }
}

test('allows an open clean PR with a fresh independent APPROVED review and green checks', () => {
  const result = evaluateMerge(greenInput())
  assert.equal(result.allow, true)
  assert.deepEqual(result.reasons, [])
  assert.deepEqual(result.approvers, ['reviewer-bot[bot]'])
  assert.equal(result.headSha, HEAD_SHA)
})

test('refuses PR #1161 shape with green checks and no review events', () => {
  const result = evaluateMerge(greenInput({ reviews: [] }))
  assert.equal(result.allow, false)
  assert.ok(
    result.reasons.some((r) => /no approving review|approved/i.test(r)),
    `unexpected reasons: ${result.reasons.join('; ')}`,
  )
})

test('refuses a COMMENTED review even when its body says APPROVE', () => {
  const result = evaluateMerge(
    greenInput({
      reviews: [review({ state: 'COMMENTED', body: 'APPROVE LGTM' })],
    }),
  )
  assert.equal(result.allow, false)
  assert.ok(result.reasons.some((r) => /no approving review|APPROVED/i.test(r)))
})

test('refuses when another reviewer has an active CHANGES_REQUESTED even after COMMENTED', () => {
  const result = evaluateMerge(
    greenInput({
      reviews: [
        review({ id: 1, user: { login: 'alice' }, state: 'APPROVED', commit_id: HEAD_SHA }),
        review({
          id: 2,
          user: { login: 'bob' },
          state: 'CHANGES_REQUESTED',
          commit_id: OLD_SHA,
          submitted_at: '2026-12-21T07:55:00Z',
        }),
        review({
          id: 3,
          user: { login: 'bob' },
          state: 'COMMENTED',
          commit_id: HEAD_SHA,
          submitted_at: '2026-12-21T08:01:00Z',
        }),
      ],
    }),
  )
  assert.equal(result.allow, false)
  assert.ok(result.reasons.some((r) => /CHANGES_REQUESTED.*bob/i.test(r)))
})

test('allows when a reviewer clears CHANGES_REQUESTED with APPROVED on the current head', () => {
  const result = evaluateMerge(
    greenInput({
      reviews: [
        review({
          id: 1,
          user: { login: 'bob' },
          state: 'CHANGES_REQUESTED',
          commit_id: OLD_SHA,
          submitted_at: '2026-12-21T07:55:00Z',
        }),
        review({
          id: 2,
          user: { login: 'bob' },
          state: 'APPROVED',
          commit_id: HEAD_SHA,
          submitted_at: '2026-12-21T08:02:00Z',
        }),
      ],
    }),
  )
  assert.equal(result.allow, true)
})

test('refuses stale approvals pinned to an older commit', () => {
  const result = evaluateMerge(
    greenInput({
      reviews: [review({ commit_id: OLD_SHA })],
    }),
  )
  assert.equal(result.allow, false)
  assert.ok(result.reasons.some((r) => /stale|approved/i.test(r)))
})

test('refuses self-approval by PR author, last push actor, or excluded actor (case-insensitive)', () => {
  const byAuthor = evaluateMerge(
    greenInput({
      reviews: [review({ user: { login: 'SHADY2K-DEV-BOT[BOT]' } })],
    }),
  )
  assert.equal(byAuthor.allow, false)

  const byLastPusher = evaluateMerge(
    greenInput({
      lastPushActor: 'pusher-bot[bot]',
      reviews: [review({ user: { login: 'Pusher-Bot[bot]' } })],
    }),
  )
  assert.equal(byLastPusher.allow, false)

  const byExclude = evaluateMerge(
    greenInput({
      excludeActors: ['Reviewer-Bot[bot]'],
    }),
  )
  assert.equal(byExclude.allow, false)

  const unverifiedPusher = evaluateMerge(
    greenInput({
      lastPushActor: '',
    }),
  )
  assert.equal(unverifiedPusher.allow, false)
  assert.ok(
    unverifiedPusher.reasons.some((r) => /last push actor/i.test(r)),
    `unexpected reasons: ${unverifiedPusher.reasons.join('; ')}`,
  )
})

test('refuses a dismissed approval', () => {
  const result = evaluateMerge(
    greenInput({
      reviews: [
        review({ id: 1, state: 'APPROVED', submitted_at: '2026-12-21T08:00:00Z' }),
        review({ id: 2, state: 'DISMISSED', submitted_at: '2026-12-21T08:05:00Z' }),
      ],
    }),
  )
  assert.equal(result.allow, false)
})

test('refuses draft PRs and non-clean mergeable_state values', () => {
  const draft = evaluateMerge(greenInput({ pr: basePR({ draft: true }) }))
  assert.equal(draft.allow, false)
  assert.ok(draft.reasons.some((r) => /draft/i.test(r)))

  for (const mergeable_state of [
    'unknown',
    'blocked',
    'behind',
    'dirty',
    'unstable',
    'draft',
    null,
  ]) {
    const res = evaluateMerge(greenInput({ pr: basePR({ mergeable_state }) }))
    assert.equal(res.allow, false, `expected refuse for ${String(mergeable_state)}`)
    assert.ok(res.reasons.some((r) => /mergeable_state|merge state/i.test(r)))
  }
})

test('extracts lastPushActor from activity (push, force_push, branch_creation) and head_ref_force_pushed', () => {
  const timeline = [
    {
      event: 'head_ref_force_pushed',
      commit_id: OLD_SHA,
      actor: { login: 'old-pusher' },
      created_at: '2026-12-21T07:40:00Z',
    },
    { event: 'committed', sha: HEAD_SHA, author: { name: 'shady2k' } },
    {
      event: 'head_ref_force_pushed',
      sha: HEAD_SHA,
      actor: { login: 'shady2k-dev-bot[bot]' },
      created_at: '2026-12-21T07:45:00Z',
    },
  ]
  assert.equal(extractLastPushActor(timeline, HEAD_SHA), 'shady2k-dev-bot[bot]')
  assert.equal(extractLastPushActor(timeline, 'f'.repeat(40)), '')

  const normalPushActivity = [
    {
      id: 1,
      activity_type: 'branch_creation',
      actor: { login: 'shady2k-dev-bot[bot]' },
      after: OLD_SHA,
      timestamp: '2026-12-21T07:40:00Z',
    },
    {
      id: 2,
      activity_type: 'push',
      actor: { login: 'reviewer-bot[bot]' },
      after: HEAD_SHA,
      timestamp: '2026-12-21T07:48:00Z',
    },
    {
      id: 3,
      activity_type: 'branch_deletion',
      actor: { login: 'cleanup-bot[bot]' },
      after: '0'.repeat(40),
      timestamp: '2026-12-21T08:10:00Z',
    },
  ]
  const timelineWithoutForcePush = [
    { event: 'committed', sha: HEAD_SHA, actor: null, created_at: null },
  ]
  const normalPusher = extractLastPushActor(timelineWithoutForcePush, HEAD_SHA, normalPushActivity)
  assert.equal(normalPusher, 'reviewer-bot[bot]')

  // Self-approval after a normal push (not a force-push) must be refused.
  const selfAfterNormalPush = evaluateMerge(
    greenInput({
      lastPushActor: normalPusher,
      reviews: [review({ user: { login: 'reviewer-bot[bot]' } })],
    }),
  )
  assert.equal(selfAfterNormalPush.allow, false)
  assert.ok(selfAfterNormalPush.reasons.some((r) => /not independent/i.test(r)))

  // Branch creation matching headSha resolves the creator as lastPushActor.
  assert.equal(extractLastPushActor([], OLD_SHA, normalPushActivity), 'shady2k-dev-bot[bot]')

  // Newer force_push activity supersedes an older matching timeline event.
  const laterActivity = [
    {
      id: 4,
      activity_type: 'force_push',
      actor: { login: 'later-pusher[bot]' },
      after: HEAD_SHA,
      timestamp: '2026-12-21T07:50:00Z',
    },
  ]
  assert.equal(extractLastPushActor(timeline, HEAD_SHA, laterActivity), 'later-pusher[bot]')
})

test('merge mode enforces merger identity and allowlist independent of author and last pusher', () => {
  const noAllowlist = evaluateMerge(
    greenInput({
      mode: 'merge',
      mergerActor: 'coordinator-bot[bot]',
      allowedMergers: [],
    }),
  )
  assert.equal(noAllowlist.allow, false)
  assert.ok(noAllowlist.reasons.some((r) => /allowed.?merger/i.test(r)))

  const noIdentity = evaluateMerge(
    greenInput({
      mode: 'merge',
      mergerActor: '',
      allowedMergers: ['coordinator-bot[bot]'],
    }),
  )
  assert.equal(noIdentity.allow, false)
  assert.ok(noIdentity.reasons.some((r) => /merger identity/i.test(r)))

  // Worker opens PR, receives independent approval and green CI, tries to merge as self.
  const workerSelfMerge = evaluateMerge(
    greenInput({
      mode: 'merge',
      mergerActor: 'shady2k-dev-bot[bot]',
      allowedMergers: ['shady2k-dev-bot[bot]'],
    }),
  )
  assert.equal(workerSelfMerge.allow, false)
  assert.ok(
    workerSelfMerge.reasons.some((r) => /merger actor.*cannot merge|not independent/i.test(r)),
  )

  const notAllowlisted = evaluateMerge(
    greenInput({
      mode: 'merge',
      mergerActor: 'other-bot[bot]',
      allowedMergers: ['coordinator-bot[bot]'],
    }),
  )
  assert.equal(notAllowlisted.allow, false)
  assert.ok(notAllowlisted.reasons.some((r) => /not in allowed mergers/i.test(r)))

  const authorized = evaluateMerge(
    greenInput({
      mode: 'merge',
      mergerActor: 'Coordinator-Bot[bot]',
      allowedMergers: ['coordinator-bot[bot]'],
    }),
  )
  assert.equal(authorized.allow, true)
  assert.equal(authorized.mergerActor, 'Coordinator-Bot[bot]')
})

test('refuses PR #1061 shape with QUEUED/in_progress checks, missing checks, or failed checks', () => {
  const queued = evaluateMerge(
    greenInput({
      pr: basePR({ mergeable_state: 'unknown' }),
      checkRuns: [
        checkRun({
          id: 10,
          name: 'changes',
          status: 'queued',
          conclusion: null,
          completed_at: null,
        }),
        checkRun({
          id: 11,
          name: 'ci-pipeline',
          status: 'in_progress',
          conclusion: null,
          completed_at: null,
        }),
      ],
    }),
  )
  assert.equal(queued.allow, false)
  assert.ok(queued.reasons.some((r) => /changes.*queued/i.test(r)))
  assert.ok(queued.reasons.some((r) => /ci-pipeline.*in_progress/i.test(r)))

  assert.equal(evaluateMerge(greenInput({ checkRuns: [] })).allow, false)

  const missingRequired = evaluateMerge(
    greenInput({
      checkRuns: [checkRun({ id: 10, name: 'changes' })],
    }),
  )
  assert.equal(missingRequired.allow, false)
  assert.ok(missingRequired.reasons.some((r) => /missing required check.*ci-pipeline/i.test(r)))

  const skippedRequired = evaluateMerge(
    greenInput({
      checkRuns: [
        checkRun({ id: 10, name: 'changes', conclusion: 'success' }),
        checkRun({ id: 11, name: 'ci-pipeline', conclusion: 'skipped' }),
      ],
    }),
  )
  assert.equal(skippedRequired.allow, false)
  assert.ok(skippedRequired.reasons.some((r) => /ci-pipeline.*must succeed/i.test(r)))

  for (const conclusion of [
    'failure',
    'cancelled',
    'timed_out',
    'startup_failure',
    'action_required',
    null,
  ]) {
    const failed = evaluateMerge(
      greenInput({
        checkRuns: [
          checkRun({ id: 10, name: 'changes' }),
          checkRun({ id: 11, name: 'ci-pipeline' }),
          checkRun({ id: 12, name: 'ci-e2e (webkit, 2)', conclusion }),
        ],
      }),
    )
    assert.equal(failed.allow, false, `expected refuse for conclusion ${String(conclusion)}`)
  }
})

test('uses the latest check run per name so reruns fail closed while queued and pass once green', () => {
  const rerunQueued = evaluateMerge(
    greenInput({
      checkRuns: [
        checkRun({ id: 10, name: 'changes' }),
        checkRun({ id: 11, name: 'ci-pipeline' }),
        checkRun({
          id: 20,
          name: 'ci-e2e (webkit, 2)',
          status: 'completed',
          conclusion: 'success',
          started_at: '2026-12-21T07:50:00Z',
          completed_at: '2026-12-21T07:55:00Z',
        }),
        checkRun({
          id: 21,
          name: 'ci-e2e (webkit, 2)',
          status: 'queued',
          conclusion: null,
          started_at: '2026-12-21T07:56:00Z',
          completed_at: null,
        }),
      ],
    }),
  )
  assert.equal(rerunQueued.allow, false)

  const rerunPassed = evaluateMerge(
    greenInput({
      checkRuns: [
        checkRun({ id: 10, name: 'changes' }),
        checkRun({ id: 11, name: 'ci-pipeline' }),
        checkRun({
          id: 20,
          name: 'ci-e2e (webkit, 2)',
          status: 'completed',
          conclusion: 'failure',
          started_at: '2026-12-21T07:50:00Z',
          completed_at: '2026-12-21T07:55:00Z',
        }),
        checkRun({
          id: 21,
          name: 'ci-e2e (webkit, 2)',
          status: 'completed',
          conclusion: 'success',
          started_at: '2026-12-21T07:56:00Z',
          completed_at: '2026-12-21T08:00:00Z',
        }),
      ],
    }),
  )
  assert.equal(rerunPassed.allow, true)
})

test('refuses non-success legacy commit statuses and incomplete pull_request workflow runs', () => {
  const pendingStatus = evaluateMerge(
    greenInput({
      commitStatus: {
        state: 'pending',
        total_count: 1,
        statuses: [
          { id: 1, context: 'ext/gate', state: 'pending', updated_at: '2026-12-21T07:55:00Z' },
        ],
      },
    }),
  )
  assert.equal(pendingStatus.allow, false)

  const greenStatus = evaluateMerge(
    greenInput({
      commitStatus: {
        state: 'success',
        total_count: 1,
        statuses: [
          { id: 1, context: 'ext/gate', state: 'success', updated_at: '2026-12-21T07:55:00Z' },
        ],
      },
    }),
  )
  assert.equal(greenStatus.allow, true)

  const inProgressRun = evaluateMerge(
    greenInput({
      workflowRuns: [workflowRun({ status: 'in_progress', conclusion: null })],
    }),
  )
  assert.equal(inProgressRun.allow, false)
  assert.ok(inProgressRun.reasons.some((r) => /workflow run.*in_progress/i.test(r)))

  const noRuns = evaluateMerge(greenInput({ workflowRuns: [] }))
  assert.equal(noRuns.allow, false)
})

test('audit mode accepts properly reviewed green merged PRs and catches post-merge evidence', () => {
  const cleanMerged = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      allowedMergers: ['coordinator-bot[bot]'],
    }),
  )
  assert.equal(cleanMerged.allow, true)

  const selfMerged = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'shady2k-dev-bot[bot]' },
      }),
    }),
  )
  assert.equal(selfMerged.allow, false)
  assert.ok(selfMerged.reasons.some((r) => /merged_by/i.test(r)))

  const missingMergedBy = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
      }),
    }),
  )
  assert.equal(missingMergedBy.allow, false)
  assert.ok(missingMergedBy.reasons.some((r) => /merged_by/i.test(r)))

  const mergedTooEarly = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T07:52:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      reviews: [review({ submitted_at: '2026-12-21T07:51:00Z' })],
    }),
  )
  assert.equal(mergedTooEarly.allow, false)
  assert.ok(mergedTooEarly.reasons.some((r) => /after merge/i.test(r)))

  const approvedAfterMerge = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T07:59:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      reviews: [review({ submitted_at: '2026-12-21T08:00:00Z' })],
    }),
  )
  assert.equal(approvedAfterMerge.allow, false)
  assert.ok(approvedAfterMerge.reasons.some((r) => /after merge|no approving review/i.test(r)))

  const statusAfterMerge = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      commitStatus: {
        state: 'success',
        total_count: 1,
        statuses: [
          { id: 1, context: 'ext/gate', state: 'success', updated_at: '2026-12-21T08:11:00Z' },
        ],
      },
    }),
  )
  assert.equal(statusAfterMerge.allow, false)
  assert.ok(statusAfterMerge.reasons.some((r) => /commit status.*ext\/gate.*after merge/i.test(r)))

  const statusMissingTimestamp = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      commitStatus: {
        state: 'success',
        total_count: 1,
        statuses: [{ id: 1, context: 'ext/gate', state: 'success' }],
      },
    }),
  )
  assert.equal(statusMissingTimestamp.allow, false)
  assert.ok(statusMissingTimestamp.reasons.some((r) => /commit status.*timestamp/i.test(r)))

  const missingCommitStatus = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      commitStatus: null,
    }),
  )
  assert.equal(missingCommitStatus.allow, false)

  const truncatedCommitStatus = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      commitStatus: {
        state: 'success',
        total_count: 2,
        statuses: [
          { id: 1, context: 'ext/gate', state: 'success', updated_at: '2026-12-21T08:05:00Z' },
        ],
      },
    }),
  )
  assert.equal(truncatedCommitStatus.allow, false)

  const workflowAfterMerge = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      workflowRuns: [workflowRun({ updated_at: '2026-12-21T08:12:00Z' })],
    }),
  )
  assert.equal(workflowAfterMerge.allow, false)
  assert.ok(workflowAfterMerge.reasons.some((r) => /workflow run.*after merge/i.test(r)))

  const workflowMissingTimestamp = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      workflowRuns: [workflowRun({ updated_at: '' })],
    }),
  )
  assert.equal(workflowMissingTimestamp.allow, false)

  const missingWorkflowRuns = evaluateMerge(
    greenInput({
      mode: 'audit',
      pr: basePR({
        state: 'closed',
        merged: true,
        mergeable_state: 'unknown',
        merged_at: '2026-12-21T08:10:00Z',
        merged_by: { login: 'coordinator-bot[bot]' },
      }),
      workflowRuns: undefined,
    }),
  )
  assert.equal(missingWorkflowRuns.allow, false)
})

test('runMergeCommand refuses without invoking gh pr merge and pins --match-head-commit when allowed', () => {
  const calls = []
  const fakeGh = (args) => {
    calls.push(args)
    return ''
  }

  const denied = runMergeCommand({
    repo: 'shady2k/nocx',
    prNumber: 1300,
    method: 'squash',
    deleteBranch: true,
    decision: evaluateMerge(greenInput({ mode: 'merge', reviews: [] })),
    gh: fakeGh,
  })
  assert.equal(denied.allow, false)
  assert.equal(calls.length, 0)

  assert.throws(
    () =>
      runMergeCommand({
        repo: 'shady2k/nocx',
        prNumber: 1300,
        method: 'squash',
        deleteBranch: true,
        decision: evaluateMerge(greenInput()),
        gh: fakeGh,
      }),
    /mode=merge|merger/i,
  )
  assert.equal(calls.length, 0)

  const allowed = runMergeCommand({
    repo: 'shady2k/nocx',
    prNumber: 1300,
    method: 'squash',
    deleteBranch: true,
    decision: evaluateMerge(
      greenInput({
        mode: 'merge',
        mergerActor: 'coordinator-bot[bot]',
        allowedMergers: ['coordinator-bot[bot]'],
      }),
    ),
    gh: fakeGh,
  })
  assert.equal(allowed.allow, true)
  assert.equal(calls.length, 1)
  assert.deepEqual(calls[0], [
    'pr',
    'merge',
    '1300',
    '--repo',
    'shady2k/nocx',
    '--match-head-commit',
    HEAD_SHA,
    '--squash',
    '--delete-branch',
  ])
})

test('fails closed on missing or malformed inputs', () => {
  assert.equal(evaluateMerge({ ...greenInput(), reviews: null }).allow, false)
  assert.equal(evaluateMerge({ ...greenInput(), checkRuns: null }).allow, false)
  assert.equal(evaluateMerge({ ...greenInput(), pr: { number: 1 } }).allow, false)
})

test('CLI exposes --help and reports exit codes 0 (allow), 1 (refuse), and 2 (usage)', () => {
  const help = spawnSync(process.execPath, [SCRIPT, '--help'], { encoding: 'utf8' })
  assert.equal(help.status, 0)
  assert.match(help.stdout, /--pr/)
  assert.match(help.stdout, /--merge/)
  assert.match(help.stdout, /--audit/)
  assert.match(help.stdout, /--match-head-commit/)
  assert.match(help.stdout, /--allowed-merger/)

  const badArgs = spawnSync(process.execPath, [SCRIPT, '--min-approvals', '0', '--fixture', 'x'], {
    encoding: 'utf8',
  })
  assert.equal(badArgs.status, 2)

  const dir = mkdtempSync(join(tmpdir(), 'nocx-merge-gate-'))
  try {
    const passFile = join(dir, 'pass.json')
    const failFile = join(dir, 'fail.json')
    writeFileSync(passFile, JSON.stringify(greenInput()))
    writeFileSync(failFile, JSON.stringify(greenInput({ reviews: [] })))

    const pass = spawnSync(process.execPath, [SCRIPT, '--fixture', passFile, '--format', 'json'], {
      encoding: 'utf8',
    })
    assert.equal(pass.status, 0, pass.stderr)
    assert.equal(JSON.parse(pass.stdout).allow, true)

    const refuse = spawnSync(
      process.execPath,
      [SCRIPT, '--fixture', failFile, '--format', 'json'],
      { encoding: 'utf8' },
    )
    assert.equal(refuse.status, 1, refuse.stderr)
    assert.equal(JSON.parse(refuse.stdout).allow, false)
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})
