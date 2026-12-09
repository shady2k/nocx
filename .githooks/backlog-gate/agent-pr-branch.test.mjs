// node --test .githooks/backlog-gate/agent-pr-branch.test.mjs
//
// The publisher of an agent run's work as a clean branch (ALX-3370): what it
// drops, what it refuses, and what it must never do to the run's own worktree.
// Each test builds a real repository with a real bare remote, because the
// question is what ends up on the remote after a real push — a fixture that
// stubs git would only confirm the script's own model of it.
import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { isPlatformBaseline } from '../../scripts/agent-baseline.mjs'

const ROOT = join(dirname(fileURLToPath(import.meta.url)), '..', '..')
const SCRIPT = join(ROOT, 'scripts', 'agent-pr-branch.mjs')
const BASELINE = 'chore(agent): baseline — the task worktree started here'

function git(cwd, args) {
  const result = spawnSync('git', args, {
    cwd,
    encoding: 'utf8',
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: 'Worker',
      GIT_AUTHOR_EMAIL: 'worker@example.invalid',
      GIT_COMMITTER_NAME: 'Worker',
      GIT_COMMITTER_EMAIL: 'worker@example.invalid',
    },
  })
  assert.equal(result.status, 0, `git ${args.join(' ')} failed:\n${result.stderr}`)
  return result.stdout.trim()
}

function publish(cwd, ...args) {
  return spawnSync(process.execPath, [SCRIPT, ...args], { cwd, encoding: 'utf8' })
}

function commit(work, message, files = {}) {
  for (const [name, body] of Object.entries(files)) writeFileSync(join(work, name), body)
  git(work, ['add', '--all'])
  git(work, ['commit', '-q', '-m', message])
  return git(work, ['rev-parse', 'HEAD'])
}

/** A checkout on `main`, pushed to a bare remote, with no hooks of its own. */
function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), 'nocx-agent-branch-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const origin = join(root, 'origin.git')
  git(root, ['init', '--bare', '-q', origin])
  const work = join(root, 'work')
  mkdirSync(work)
  git(work, ['init', '-q', '-b', 'main'])
  // The hooks are the repository's answer to a push, not this script's; the
  // tests here must not inherit whichever ones the machine happens to install.
  const noHooks = join(root, 'no-hooks')
  mkdirSync(noHooks)
  git(work, ['config', 'core.hooksPath', noHooks])
  // The identity belongs to the test repository, not to the environment that ran
  // the test: CI has no global `user.name`/`user.email`, and the publisher cuts
  // its commits in a linked worktree of its own, which reads this repository
  // config and never the environment `git()` handed to the test's own commits.
  git(work, ['config', 'user.name', 'Worker'])
  git(work, ['config', 'user.email', 'worker@example.invalid'])
  writeFileSync(join(work, 'README.md'), 'start\n')
  commit(work, 'docs: the first line (nocx-aaaaa)')
  git(work, ['remote', 'add', 'origin', origin])
  git(work, ['push', '-q', '-u', 'origin', 'main'])
  return { origin, work, root }
}

const onRemote = (origin, branch, format) => git(origin, ['log', `--format=${format}`, branch])

test('the platform baseline is dropped and the work keeps its own history', (t) => {
  const { origin, work } = fixture(t)
  const start = git(work, ['rev-parse', 'main'])
  git(work, ['checkout', '-q', '-b', 'agent/agent/alx-1'])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])
  commit(work, 'feat: the first half (nocx-aaaaa)', { 'a.txt': 'a\n' })
  commit(work, 'fix: the second half (nocx-aaaaa)', { 'b.txt': 'b\n' })
  const head = git(work, ['rev-parse', 'HEAD'])
  const tree = git(work, ['rev-parse', 'HEAD^{tree}'])

  const result = publish(work, 'alx-1-clean')
  assert.equal(result.status, 0, `${result.stdout}\n${result.stderr}`)

  assert.deepEqual(
    onRemote(origin, 'alx-1-clean', '%s').split('\n'),
    [
      'fix: the second half (nocx-aaaaa)',
      'feat: the first half (nocx-aaaaa)',
      'docs: the first line (nocx-aaaaa)',
    ],
    'the published branch is the run start plus the two commits the run made',
  )
  assert.equal(git(origin, ['rev-parse', 'alx-1-clean~2']), start, 'the base is the run start')
  assert.equal(
    git(origin, ['rev-parse', 'alx-1-clean^{tree}']),
    tree,
    'the tip carries what HEAD carries',
  )

  // The run's own worktree is untouched: the platform tracks that branch.
  assert.equal(git(work, ['rev-parse', 'HEAD']), head)
  assert.equal(git(work, ['rev-parse', '--abbrev-ref', 'HEAD']), 'agent/agent/alx-1')
  assert.equal(git(work, ['status', '--porcelain']), '')
  // The worktree was the means of cutting the commits, not something to keep:
  // `git worktree list` is read by people and by other gates.
  assert.equal(
    git(work, ['worktree', 'list', '--porcelain'])
      .split('\n')
      .filter((line) => line.startsWith('worktree ')).length,
    1,
    'the temporary worktree is left behind',
  )
})

test('a branch with no baseline is published exactly as it stands', (t) => {
  const { origin, work } = fixture(t)
  git(work, ['checkout', '-q', '-b', 'alx-2-clean'])
  const head = commit(work, 'feat: nothing to drop here (nocx-aaaaa)', { 'a.txt': 'a\n' })

  const result = publish(work, 'alx-2-pr')
  assert.equal(result.status, 0, `${result.stdout}\n${result.stderr}`)
  assert.equal(git(origin, ['rev-parse', 'alx-2-pr']), head, 'no commit was rewritten')
})

test('a commit with the baseline subject that changes something is not dropped', (t) => {
  const { origin, work } = fixture(t)
  git(work, ['checkout', '-q', '-b', 'alx-3'])
  const head = commit(work, BASELINE, { 'real.txt': 'this is work\n' })

  const result = publish(work, 'alx-3-pr')
  assert.equal(result.status, 0, `${result.stdout}\n${result.stderr}`)
  assert.equal(git(origin, ['rev-parse', 'alx-3-pr']), head)
})

test('a merge in the work is refused rather than flattened', (t) => {
  const { origin, work } = fixture(t)
  git(work, ['checkout', '-q', '-b', 'alx-4'])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])
  commit(work, 'feat: a commit under the merge (nocx-aaaaa)', { 'a.txt': 'a\n' })
  git(work, ['checkout', '-q', 'main'])
  commit(work, 'docs: main moved on (nocx-aaaaa)', { 'main.txt': 'main\n' })
  git(work, ['checkout', '-q', 'alx-4'])
  git(work, ['merge', '-q', '--no-ff', '-m', 'merge main into the run', 'main'])

  const result = publish(work, 'alx-4-pr')
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /is a merge/)
  assert.equal(git(origin, ['branch', '--list', 'alx-4-pr']), '', 'nothing was pushed')
})

test('a run that did not start from main is refused', (t) => {
  const { origin, work } = fixture(t)
  git(work, ['checkout', '-q', '-b', 'somebody-elses-branch'])
  commit(work, 'feat: a base that main has never seen (nocx-aaaaa)', { 'side.txt': 'side\n' })
  // A run told to start from that branch begins with the baseline on ITS tip,
  // which is exactly the shape the publisher must not quietly re-base onto main.
  git(work, ['checkout', '-q', '-b', 'alx-5'])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])
  commit(work, 'feat: the work (nocx-aaaaa)', { 'a.txt': 'a\n' })

  const result = publish(work, 'alx-5-pr')
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /the platform baseline is not at the bottom of the branch/)
  assert.equal(git(origin, ['branch', '--list', 'alx-5-pr']), '')
})

test('a branch holding only the baseline has nothing to publish', (t) => {
  const { origin, work } = fixture(t)
  git(work, ['checkout', '-q', '-b', 'alx-6'])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])

  const result = publish(work, 'alx-6-pr')
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /nothing but the platform baseline/)
  assert.equal(git(origin, ['branch', '--list', 'alx-6-pr']), '')
})

test('a re-run after review replaces the branch it already published', (t) => {
  const { origin, work } = fixture(t)
  git(work, ['checkout', '-q', '-b', 'alx-7'])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])
  commit(work, 'feat: the reviewed change (nocx-aaaaa)', { 'a.txt': 'a\n' })
  assert.equal(publish(work, 'alx-7-pr').status, 0)
  const first = git(origin, ['rev-parse', 'alx-7-pr'])

  commit(work, 'fix: what the review found (nocx-aaaaa)', { 'a.txt': 'fixed\n' })
  const second = publish(work, 'alx-7-pr')
  assert.equal(second.status, 0, `${second.stdout}\n${second.stderr}`)
  assert.notEqual(git(origin, ['rev-parse', 'alx-7-pr']), first)
  assert.equal(
    onRemote(origin, 'alx-7-pr', '%s').split('\n')[0],
    'fix: what the review found (nocx-aaaaa)',
  )
})

test('the rule is the subject and the empty tree together', () => {
  const subject = BASELINE
  const commit = {
    subject,
    parents: ['a'.repeat(40)],
    tree: 'b'.repeat(40),
    parentTree: 'b'.repeat(40),
  }
  assert.equal(isPlatformBaseline(commit), true)
  assert.equal(
    isPlatformBaseline({ ...commit, parentTree: 'c'.repeat(40) }),
    false,
    'work is not dropped',
  )
  assert.equal(
    isPlatformBaseline({ ...commit, subject: 'chore(agent): baseline the branch' }),
    true,
  )
  assert.equal(isPlatformBaseline({ ...commit, subject: 'chore(agent): baselines' }), false)
  assert.equal(isPlatformBaseline({ ...commit, parents: ['a', 'b'] }), false, 'a merge is not it')
})
