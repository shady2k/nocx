// node --test .githooks/backlog-gate/adapter.test.mjs
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { execFileSync, spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { basename, join } from 'node:path'

import { contextualReady, landed, normalize, readExport } from './adapter.mjs'

const row = (comments, status = 'in_progress') => ({
  id: 'nocx-a',
  title: 'A',
  issue_type: 'task',
  status,
  created_at: '2026-09-26T10:00:00Z',
  updated_at: '2026-09-26T10:00:00Z',
  comments,
})

test('a native submitted status takes its record from the latest submitted comment', () => {
  const [issue] = normalize([
    row(
      [
        { id: 1, author: 'c', text: 'submitted: old111 -- go build', created_at: 't1' },
        { id: 2, author: 'c', text: 'implemented: nope -- not this kind', created_at: 't2' },
        { id: 3, author: 'c', text: 'submitted: abc123 -- go vet', created_at: 't3' },
      ],
      'submitted',
    ),
  ])
  assert.equal(issue.status, 'submitted')
  assert.deepEqual(issue.delivery, { revision: 'abc123', evidence: 'go vet' })
  assert.equal(issue.integration, undefined)
})

test('a native implemented status takes its record from the latest implemented comment', () => {
  const [issue] = normalize([
    row(
      [{ id: 1, author: 'c', text: 'implemented: def456 -- go test ./x', created_at: 't1' }],
      'implemented',
    ),
  ])
  assert.equal(issue.status, 'implemented')
  assert.deepEqual(issue.integration, { revision: 'def456', evidence: 'go test ./x' })
})

test('a native status with no usable record still reaches the gate, with an empty record', () => {
  // The gate's *-without-evidence check reports it; dropping the status would hide it.
  const [bare] = normalize([row([], 'implemented')])
  assert.equal(bare.status, 'implemented')
  assert.deepEqual(bare.integration, { revision: '', evidence: '' })
  const [half] = normalize([
    row([{ id: 1, author: 'c', text: 'submitted: abc123', created_at: 't1' }], 'submitted'),
  ])
  assert.deepEqual(half.delivery, { revision: '', evidence: '' })
})

test('in_progress is active whatever marker comments it carries', () => {
  // A reopen is a status change now; a leftover marker is history, not status.
  const [issue] = normalize([
    row([{ id: 1, author: 'c', text: 'implemented: abc123 -- go vet', created_at: 't1' }]),
  ])
  assert.equal(issue.status, 'active')
  assert.equal(issue.integration, undefined)
  assert.equal(issue.delivery, undefined)
})

const nativeIssue = (id, type, status, parent = null, extras = {}) => ({
  id,
  title: id,
  issue_type: type,
  status,
  description: '',
  acceptance_criteria: '',
  dependencies: parent ? [{ type: 'parent-child', depends_on_id: parent }] : [],
  comments: [],
  ...extras,
})

function checkout() {
  const path = mkdtempSync(join(tmpdir(), 'adapter-checkout-'))
  execFileSync('git', ['init', '-q', path])
  execFileSync('git', ['-C', path, 'config', 'user.email', 'adapter-test@example.invalid'])
  execFileSync('git', ['-C', path, 'config', 'user.name', 'Adapter Test'])
  writeFileSync(join(path, 'proof'), 'proof\n')
  execFileSync('git', ['-C', path, 'add', 'proof'])
  execFileSync('git', ['-C', path, 'commit', '-qm', 'proof'])
  return {
    path,
    revision: execFileSync('git', ['-C', path, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim(),
  }
}

test('the gate sees native epic criteria without accepting an empty criterion', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'adapter-criterion-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const config = join(dir, 'config.json')
  writeFileSync(config, JSON.stringify({ strength: 'report' }))
  const issues = normalize([
    {
      ...nativeIssue('valid', 'epic', 'open'),
      updated_at: '2026-09-28T00:00:00Z',
      acceptance_criteria: 'The owner can safely claim the next ready task.',
    },
    {
      ...nativeIssue('empty', 'epic', 'open'),
      updated_at: '2026-09-28T00:00:00Z',
      acceptance_criteria: '   ',
    },
  ])
  const checked = spawnSync(
    process.execPath,
    [fileURLToPath(new URL('./check.mjs', import.meta.url)), '--config', config, '--json', '-'],
    { input: JSON.stringify({ issues }), encoding: 'utf8' },
  )
  assert.equal(checked.status, 0, checked.stderr)
  const result = JSON.parse(checked.stdout).results.find(
    ({ id }) => id === 'epic-without-criterion',
  )
  assert.deepEqual(
    result.violations.map(({ id }) => id),
    ['empty'],
  )
})

test('contextual readiness requires implemented evidence and checkout ancestry, and honors stage acceptance', (t) => {
  const repo = checkout()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  const rows = [
    nativeIssue('feature', 'epic', 'open'),
    nativeIssue('feature.1', 'epic', 'open', 'feature', {
      comments: [{ id: 1, text: `accepted: ${repo.revision} -- reviewed checks`, created_at: '1' }],
    }),
    nativeIssue('feature.2', 'epic', 'open', 'feature'),
    nativeIssue('feature.1.impl', 'task', 'implemented', 'feature.1', {
      comments: [
        { id: 2, text: `implemented: ${repo.revision} -- related checks`, created_at: '2' },
      ],
    }),
    nativeIssue('feature.2.same', 'task', 'implemented', 'feature.2', {
      comments: [
        { id: 3, text: `implemented: ${repo.revision} -- related checks`, created_at: '3' },
      ],
    }),
    nativeIssue('feature.2.ready', 'task', 'open', 'feature.2', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'feature.2' },
        { type: 'blocks', depends_on_id: 'feature.1.impl' },
      ],
    }),
    nativeIssue('feature.2.same-ready', 'task', 'open', 'feature.2', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'feature.2' },
        { type: 'blocks', depends_on_id: 'feature.2.same' },
      ],
    }),
    nativeIssue('feature.2.held', 'task', 'open', 'feature.2', { assignee: 'agent' }),
    nativeIssue('feature.3', 'epic', 'open', 'feature'),
    nativeIssue('feature.3.impl', 'task', 'implemented', 'feature.3', {
      comments: [{ id: 5, text: `implemented: ${repo.revision} -- checks`, created_at: '5' }],
    }),
    nativeIssue('feature.2.unaccepted-stage', 'task', 'open', 'feature.2', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'feature.2' },
        { type: 'blocks', depends_on_id: 'feature.3.impl' },
      ],
    }),
    nativeIssue('feature.2.active-prereq', 'task', 'open', 'feature.2', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'feature.2' },
        { type: 'blocks', depends_on_id: 'feature.1.active' },
      ],
    }),
    nativeIssue('feature.1.active', 'task', 'in_progress', 'feature.1'),
    nativeIssue('feature.2.deferred-prereq', 'task', 'deferred', 'feature.2'),
    nativeIssue('feature.2.submitted', 'task', 'submitted', 'feature.2'),
    nativeIssue('other', 'epic', 'open'),
    nativeIssue('other.1', 'epic', 'open', 'other'),
    nativeIssue('other.1.impl', 'task', 'implemented', 'other.1', {
      comments: [{ id: 4, text: `implemented: ${repo.revision} -- checks`, created_at: '4' }],
    }),
    nativeIssue('feature.2.other-feature', 'task', 'open', 'feature.2', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'feature.2' },
        { type: 'blocks', depends_on_id: 'other.1.impl' },
      ],
    }),
  ]
  assert.deepEqual(contextualReady(rows, 'feature.2', repo.path), [
    'feature.2.ready',
    'feature.2.same-ready',
  ])
  assert.throws(() => contextualReady(rows, 'feature', repo.path), /not a stage epic/)
})

test('earlier-stage acceptance requires an accepted revision in the checkout', (t) => {
  const repo = checkout()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  const rows = [
    nativeIssue('f', 'epic', 'open'),
    nativeIssue('f.1', 'epic', 'open', 'f'),
    nativeIssue('f.2', 'epic', 'open', 'f'),
    nativeIssue('f.1.done', 'task', 'implemented', 'f.1', {
      comments: [
        { id: 1, text: `implemented: ${repo.revision} -- related checks`, created_at: '1' },
      ],
    }),
    nativeIssue('f.2.todo', 'task', 'open', 'f.2', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'f.2' },
        { type: 'blocks', depends_on_id: 'f.1.done' },
      ],
    }),
  ]
  assert.deepEqual(contextualReady(rows, 'f.2', repo.path), [])
  rows[1].comments = [
    { id: 2, text: 'accepted: missing-revision -- reviewed checks', created_at: '2' },
  ]
  assert.deepEqual(contextualReady(rows, 'f.2', repo.path), [])
})

test('stage acceptance covers the prerequisite revision, not an id ordering or an older merge', (t) => {
  const repo = checkout()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  execFileSync('git', [
    '-C',
    repo.path,
    'commit',
    '--allow-empty',
    '-qm',
    'integrated prerequisite',
  ])
  const integrated = execFileSync('git', ['-C', repo.path, 'rev-parse', 'HEAD'], {
    encoding: 'utf8',
  }).trim()
  const rows = [
    nativeIssue('f', 'epic', 'open'),
    nativeIssue('f.z', 'epic', 'open', 'f', {
      comments: [{ id: 1, text: `accepted: ${repo.revision} -- stage checks`, created_at: '1' }],
    }),
    nativeIssue('f.a', 'epic', 'open', 'f'),
    nativeIssue('f.z.done', 'task', 'implemented', 'f.z', {
      comments: [{ id: 2, text: `implemented: ${integrated} -- related checks`, created_at: '2' }],
    }),
    nativeIssue('f.a.todo', 'task', 'open', 'f.a', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'f.a' },
        { type: 'blocks', depends_on_id: 'f.z.done' },
      ],
    }),
  ]
  assert.deepEqual(contextualReady(rows, 'f.a', repo.path), [])
  rows[1].comments[0].text = `accepted: ${integrated} -- stage checks`
  assert.deepEqual(contextualReady(rows, 'f.a', repo.path), ['f.a.todo'])
  rows[1].comments.push({ id: 3, text: 'accepted: damaged', created_at: '3' })
  assert.deepEqual(contextualReady(rows, 'f.a', repo.path), [])
})

test('missing dependency and cycle refuse contextual readiness', (t) => {
  const repo = checkout()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  const feature = nativeIssue('f', 'epic', 'open')
  const stage = nativeIssue('f.1', 'epic', 'open', 'f')
  const candidate = nativeIssue('f.1.a', 'task', 'open', 'f.1', {
    dependencies: [
      { type: 'parent-child', depends_on_id: 'f.1' },
      { type: 'blocks', depends_on_id: 'absent' },
    ],
  })
  assert.throws(
    () => contextualReady([feature, stage, candidate], 'f.1', repo.path),
    /missing prerequisite absent/,
  )
  candidate.dependencies[1].depends_on_id = 'f.1.b'
  const cycle = nativeIssue('f.1.b', 'task', 'open', 'f.1', {
    dependencies: [
      { type: 'parent-child', depends_on_id: 'f.1' },
      { type: 'blocks', depends_on_id: 'f.1.a' },
    ],
  })
  assert.throws(
    () => contextualReady([feature, stage, candidate, cycle], 'f.1', repo.path),
    /cycle/,
  )
})

test('nested deferred, closed and blocked groups exclude their leaves but not independent work', (t) => {
  const repo = checkout()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  const rows = [
    nativeIssue('f', 'epic', 'open'),
    nativeIssue('f.stage', 'epic', 'open', 'f'),
    nativeIssue('f.group', 'epic', 'deferred', 'f.stage'),
    nativeIssue('f.child', 'task', 'open', 'f.group'),
    nativeIssue('f.independent', 'task', 'open', 'f.stage'),
    nativeIssue('blocker', 'task', 'open'),
  ]
  for (const status of ['deferred', 'closed']) {
    rows[2].status = status
    assert.deepEqual(contextualReady(rows, 'f.stage', repo.path), ['f.independent'])
  }
  rows[2].status = 'open'
  rows[2].dependencies.push({ type: 'blocks', depends_on_id: 'blocker' })
  assert.deepEqual(contextualReady(rows, 'f.stage', repo.path), ['f.independent'])
  rows[5].status = 'closed'
  assert.deepEqual(contextualReady(rows, 'f.stage', repo.path), ['f.child', 'f.independent'])
})

test('same-stage consumers require the integrated revision in their checkout', (t) => {
  const repo = checkout()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  const git = (...args) =>
    execFileSync('git', ['-C', repo.path, ...args], { encoding: 'utf8' }).trim()
  const unmerged = git(
    'commit-tree',
    git('rev-parse', 'HEAD^{tree}'),
    '-p',
    repo.revision,
    '-m',
    'not in this checkout',
  )
  const rows = [
    nativeIssue('f', 'epic', 'open'),
    nativeIssue('f.stage', 'epic', 'open', 'f'),
    nativeIssue('f.producer', 'task', 'implemented', 'f.stage', {
      comments: [{ id: 1, text: `implemented: ${unmerged} -- related checks`, created_at: '1' }],
    }),
    nativeIssue('f.consumer', 'task', 'open', 'f.stage', {
      dependencies: [
        { type: 'parent-child', depends_on_id: 'f.stage' },
        { type: 'blocks', depends_on_id: 'f.producer' },
      ],
    }),
    nativeIssue('f.independent', 'task', 'open', 'f.stage'),
  ]
  assert.deepEqual(contextualReady(rows, 'f.stage', repo.path), ['f.independent'])
  git('update-ref', 'HEAD', unmerged)
  assert.deepEqual(contextualReady(rows, 'f.stage', repo.path), ['f.consumer', 'f.independent'])
})

function mainLine() {
  const path = mkdtempSync(join(tmpdir(), 'adapter-landed-'))
  const git = (...args) => execFileSync('git', ['-C', path, ...args], { encoding: 'utf8' }).trim()
  git('init', '-q', '-b', 'main')
  git('config', 'user.email', 'adapter-test@example.invalid')
  git('config', 'user.name', 'Adapter Test')
  const commit = (message) => {
    git('commit', '-q', '--allow-empty', '-m', message)
    return git('rev-parse', 'HEAD')
  }
  return { path, git, commit }
}

test('landed lists the main-line commits that name a task, read by the commit check parser', (t) => {
  const repo = mainLine()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  repo.commit('chore: the first commit names nothing')
  const delivered = repo.commit(
    'fix(ui): deliver it (nocx-a) (nocx-b)\n\nrefers to (nocx-c) in the body',
  )
  repo.git('switch', '-q', '-c', 'feature')
  const branch = repo.commit('fix(ui): still on a branch (nocx-d)')
  // The branch's own commit is not on the main line, whichever side is judged.
  assert.deepEqual(landed('HEAD', repo.path), [{ id: delivered, taskIds: ['nocx-a', 'nocx-b'] }])
  assert.deepEqual(landed(branch, repo.path), landed(delivered, repo.path))
  // Once it reaches main, it has landed.
  repo.git('switch', '-q', 'main')
  repo.git('merge', '-q', '--ff-only', 'feature')
  assert.deepEqual(
    landed('HEAD', repo.path).map(({ id }) => id),
    [branch, delivered],
  )
})

test('landed refuses a checkout with no main line instead of reporting nothing landed', (t) => {
  const repo = mainLine()
  t.after(() => rmSync(repo.path, { recursive: true, force: true }))
  repo.commit('chore: on main (nocx-a)')
  repo.git('branch', '-m', 'main', 'trunk')
  assert.throws(() => landed('HEAD', repo.path), /no main line/)
})

test('the gate reports an open leaf a landed commit names, and clears once it closes', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'adapter-merged-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const config = join(dir, 'config.json')
  writeFileSync(config, JSON.stringify({ strength: 'report' }))
  const gate = (status) => {
    const backlog = {
      issues: normalize([
        { ...nativeIssue('nocx-a', 'task', status), updated_at: new Date().toISOString() },
      ]),
      landed: [{ id: 'abc1234', taskIds: ['nocx-a'] }],
    }
    const checked = spawnSync(
      process.execPath,
      [fileURLToPath(new URL('./check.mjs', import.meta.url)), '--config', config, '--json', '-'],
      { input: JSON.stringify(backlog), encoding: 'utf8' },
    )
    assert.equal(checked.status, 0, checked.stderr)
    return JSON.parse(checked.stdout).results.find(({ id }) => id === 'merged-but-open').violations
  }
  assert.deepEqual(
    gate('open').map(({ id, note }) => [id, note]),
    [['nocx-a', 'still open, and the commit abc1234 on the main line names it']],
  )
  assert.deepEqual(gate('closed'), [])
})

// A checkout in the shape the mechanism leaves it: a store worktree parked at
// the machine's state directory, a recording written there and committed, and
// refs/tracker/state at the commit the store was created from. That ref is the
// one the mechanism never advances, and it is what this fixture's `published`
// variant moves instead, for the clone that fetched it (CI).
function trackerCheckout(t, { published = false } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'adapter-tracker-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const code = join(root, 'code')
  mkdirSync(code)
  const git = (...args) => execFileSync('git', ['-C', code, ...args], { encoding: 'utf8' }).trim()
  git('init', '-q', '-b', 'main')
  git('config', 'user.email', 'adapter-test@example.invalid')
  git('config', 'user.name', 'Adapter Test')
  writeFileSync(join(code, 'proof'), 'proof\n')
  git('add', 'proof')
  git('commit', '-qm', 'chore: proof (nocx-a)')
  const revision = git('rev-parse', 'HEAD')
  // The gate's own files are in the checkout, as in the real one: readExport
  // takes that as "the tracker store, not a JSONL file in the tree".
  mkdirSync(join(code, '.githooks'))
  symlinkSync(fileURLToPath(new URL('.', import.meta.url)), join(code, '.githooks/backlog-gate'))

  const stateDir = join(root, 'state')
  mkdirSync(stateDir)
  const store = join(stateDir, basename(code), 'tracker')
  const issues = `${JSON.stringify({
    id: 'nocx-a',
    title: 'A',
    status: 'closed',
    issue_type: 'task',
    created_at: '2026-10-31T00:00:00Z',
    updated_at: '2026-10-31T00:00:00Z',
  })}\n`
  let recorded
  const storeGit = (...args) =>
    execFileSync('git', ['-C', store, ...args], { encoding: 'utf8' }).trim()
  git('worktree', 'add', '-q', '--detach', store, revision)
  mkdirSync(join(store, '.beads'), { recursive: true })
  writeFileSync(join(store, '.beads/issues.jsonl'), issues)
  storeGit('add', '.beads/issues.jsonl')
  storeGit('commit', '-qm', 'tracker store: the state at the revision')
  const stateCommit = storeGit('rev-parse', 'HEAD')
  // The recording names the store commit and the digest of the state it
  // exports; the mechanism verifies the digest on every read.
  const digest = `sha256:${createHash('sha256')
    .update(`=== .beads/issues.jsonl\n${issues}`)
    .digest('hex')}`
  mkdirSync(join(store, '.tracker-sync/recordings'), { recursive: true })
  writeFileSync(
    join(store, '.tracker-sync/recordings', `${revision}.jsonl`),
    `${JSON.stringify({ format: 'tracker-sync-recording/1', store: stateCommit, digest }, null, 2)}\n`,
  )
  storeGit('add', '.tracker-sync/recordings')
  storeGit('commit', '-qm', 'tracker store: record the revision')
  recorded = storeGit('rev-parse', 'HEAD')
  // The mechanism leaves refs/tracker/state where it created the store, and a
  // clone that fetched the ref has it at the published commit instead.
  git('update-ref', 'refs/tracker/state', published ? recorded : stateCommit)
  // A clone that never connected has no store at all, which is CI.
  if (published) execFileSync('git', ['-C', code, 'worktree', 'remove', '--force', store])
  return { code, revision, stateDir }
}

function inCheckout(fixture, stateDir, run) {
  const cwd = process.cwd()
  const before = process.env.XDG_STATE_HOME
  try {
    process.chdir(fixture.code)
    process.env.XDG_STATE_HOME = stateDir
    return run()
  } finally {
    process.chdir(cwd)
    if (before === undefined) delete process.env.XDG_STATE_HOME
    else process.env.XDG_STATE_HOME = before
  }
}

test('a recorded revision is read from the store when refs/tracker/state is stale', (t) => {
  const fixture = trackerCheckout(t)
  // The defect: the mechanism writes refs/tracker/state once, then commits the
  // recording on the store worktree's HEAD and only ever publishes it. A push
  // of a freshly recorded commit met "path ... does not exist in refs/tracker/state".
  assert.notEqual(
    spawnSync('git', [
      '-C',
      fixture.code,
      'cat-file',
      '-e',
      `refs/tracker/state:.tracker-sync/recordings/${fixture.revision}.jsonl`,
    ]).status,
    0,
  )
  const issues = inCheckout(fixture, fixture.stateDir, () => readExport(fixture.revision))
  assert.deepEqual(
    issues.map((issue) => issue.id),
    ['nocx-a'],
  )
})

test('a clone with no store reads the recording from the published ref it fetched', (t) => {
  // CI: connect-tracker-ci.sh fetches refs/tracker/state and never connects a
  // store, so the published ref is the only state there.
  const fixture = trackerCheckout(t, { published: true })
  const empty = join(fixture.stateDir)
  rmSync(empty, { recursive: true, force: true })
  const issues = inCheckout(fixture, empty, () => readExport(fixture.revision))
  assert.deepEqual(
    issues.map((issue) => issue.id),
    ['nocx-a'],
  )
})

test('a revision with no recording is refused, never read from a later state', (t) => {
  const fixture = trackerCheckout(t)
  const later = execFileSync(
    'git',
    ['-C', fixture.code, 'commit', '--allow-empty', '-qm', 'chore: later (nocx-a)'],
    {
      encoding: 'utf8',
    },
  )
  assert.equal(later, '')
  const unrecorded = execFileSync('git', ['-C', fixture.code, 'rev-parse', 'HEAD'], {
    encoding: 'utf8',
  }).trim()
  assert.throws(
    () => inCheckout(fixture, fixture.stateDir, () => readExport(unrecorded)),
    /no recording for .*: the store never recorded that revision/,
  )
})

test('a clone with no store names the missing recording and the recovery that works (nocx-ce1og)', (t) => {
  // CI: the store import succeeded and the ref was fetched, but the pull
  // request's head was committed where no tracker is connected, so the ref
  // holds no recording of it. "run connect first" would send the reader to a
  // step that already passed, and "record that revision from a connected
  // copy" to a command that refuses as soon as the branch has moved on.
  const fixture = trackerCheckout(t, { published: true })
  execFileSync(
    'git',
    ['-C', fixture.code, 'commit', '--allow-empty', '-qm', 'chore: unrecorded (nocx-a)'],
    { encoding: 'utf8' },
  )
  const unrecorded = execFileSync('git', ['-C', fixture.code, 'rev-parse', 'HEAD'], {
    encoding: 'utf8',
  }).trim()
  const empty = join(fixture.stateDir)
  rmSync(empty, { recursive: true, force: true })
  assert.throws(
    () => inCheckout(fixture, empty, () => readExport(unrecorded)),
    (error) => {
      assert.match(error.message, /there is no store at/)
      assert.ok(
        error.message.includes(`refs/tracker/state holds no recording of ${unrecorded}`),
        error.message,
      )
      // The recovery offered has to be one that can work. A record run writes
      // only its own checkout's HEAD, and this revision's state was never
      // captured, so the way back is a fresh revision whose hook records it -
      // never a command that refuses on the next machine.
      assert.ok(error.message.includes('make a new commit (or amend this one)'), error.message)
      assert.ok(
        error.message.includes(`sync, if another machine has already recorded ${unrecorded}`),
        error.message,
      )
      assert.ok(!error.message.includes('record --recipe'), error.message)
      assert.ok(!error.message.includes('record --revision'), error.message)
      return true
    },
  )
})
