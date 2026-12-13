// node --test scripts/agent-pr-branch.test.mjs
//
// The publisher of an agent run's work as a clean branch (ALX-3370): what it
// drops, what it refuses, and what it must never do to the run's own worktree.
// Each test builds a real repository with a real bare remote, because the
// question is what ends up on the remote after a real push — a fixture that
// stubs git would only confirm the script's own model of it.
import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { isPlatformBaseline } from './agent-baseline.mjs'

const SCRIPT = fileURLToPath(new URL('./agent-pr-branch.mjs', import.meta.url))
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

/**
 * Give the fixture repository a hook of its own. The publisher's push and its
 * `cherry-pick` both run inside the repository, so this is the one lever that
 * makes the gate refuse, drift, or answer as a broken tracker would.
 */
function hook(root, work, name, body) {
  const dir = join(root, `hooks-${name}-${Math.random().toString(16).slice(2)}`)
  mkdirSync(dir)
  writeFileSync(join(dir, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 })
  git(work, ['config', 'core.hooksPath', dir])
  return dir
}

/** A run's branch: one baseline, then one commit of real work. */
function runBranch(work, branch, subject = 'feat: the work of this run (nocx-aaaaa)') {
  git(work, ['checkout', '-q', '-b', branch])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])
  return commit(work, subject, { 'a.txt': 'a\n' })
}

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

test('a baseline commit that carries work is refused by path, never dropped and never published', (t) => {
  const { origin, work } = fixture(t)
  git(work, ['checkout', '-q', '-b', 'alx-3'])
  commit(work, BASELINE, { 'real.txt': 'this is work\n' })

  const result = publish(work, 'alx-3-pr')

  assert.notEqual(result.status, 0, 'a commit carrying a file is not the platform baseline')
  assert.match(result.stderr, /carries 1 change\(s\) that no commit of this run made/)
  assert.match(result.stderr, /real\.txt/, 'the refusal names the path it carries')
  assert.equal(git(origin, ['branch', '--list', 'alx-3-pr']), '', 'nothing was pushed')
})

test('a run started from a dirty checkout is refused, and its baseline named by path', (t) => {
  const { origin, work } = fixture(t)
  // ALX-3920's shape: the platform baseline swept up the local directory's
  // uncommitted work, and one commit of real work sat on top of it. Neither the
  // baseline nor the branch may be published as if that work were the run's.
  git(work, ['checkout', '-q', '-b', 'agent/agent/alx-stale'])
  const swept = {}
  for (let i = 0; i < 30; i++) swept[`swept-${i}.txt`] = `${i}\n`
  commit(work, BASELINE, swept)
  commit(work, 'fix: the one change of this run (nocx-aaaaa)', { 'fix.txt': 'fixed\n' })

  const result = publish(work, 'alx-stale-pr')

  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /carries 30 change\(s\)/)
  assert.match(result.stderr, /swept-0\.txt/)
  assert.match(result.stderr, /and 5 more/, 'a long list says how much it did not print')
  assert.equal(git(origin, ['branch', '--list', 'alx-stale-pr']), '', 'nothing was pushed')
})

test('a dirty baseline further down the range is refused, not published', (t) => {
  const { origin, work } = fixture(t)
  // The shape the first refusal missed: a base main has never seen, then the
  // platform's baseline written over a checkout that was not clean, then the
  // run's own commit. Scanning only the commit that LEADS the range, and
  // looking for a stray baseline by emptiness, published all three as the run's
  // work — the swept-up file included.
  git(work, ['checkout', '-q', '-b', 'somebody-elses-branch'])
  commit(work, 'feat: a base that main has never seen (nocx-aaaaa)', { 'side.txt': 'side\n' })
  commit(work, BASELINE, { 'swept.txt': 'nobody in this run wrote this\n' })
  commit(work, 'fix: the one change of this run (nocx-aaaaa)', { 'fix.txt': 'fixed\n' })

  const result = publish(work, 'alx-9-pr')

  assert.notEqual(result.status, 0, 'a baseline carrying a file is not the platform baseline')
  assert.match(result.stderr, /carries 1 change\(s\) that no commit of this run made/)
  assert.match(result.stderr, /swept\.txt/, 'the refusal names the path it carries')
  assert.match(result.stderr, /commit 2 of the 3/, 'and says where in the range it sits')
  assert.equal(git(origin, ['branch', '--list', 'alx-9-pr']), '', 'nothing was pushed')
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

test('a run that begins with more than one baseline starts the branch before the first', (t) => {
  const { origin, work } = fixture(t)
  const start = git(work, ['rev-parse', 'main'])
  git(work, ['checkout', '-q', '-b', 'agent/agent/alx-8'])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])
  git(work, ['commit', '-q', '--allow-empty', '-m', BASELINE])
  commit(work, 'feat: the work under two baselines (nocx-aaaaa)', { 'a.txt': 'a\n' })

  const result = publish(work, 'alx-8-pr')
  assert.equal(result.status, 0, `${result.stdout}\n${result.stderr}`)

  assert.equal(
    git(origin, ['rev-parse', 'alx-8-pr~1']),
    start,
    'the base is the commit the run started from, not the second baseline',
  )
  assert.deepEqual(
    onRemote(origin, 'alx-8-pr', '%s').split('\n'),
    ['feat: the work under two baselines (nocx-aaaaa)', 'docs: the first line (nocx-aaaaa)'],
    'both baselines are gone, and neither is left at the bottom of the branch',
  )
})

test('a branch somebody else moved is refused rather than overwritten', (t) => {
  const { origin, work, root } = fixture(t)
  runBranch(work, 'agent/agent/alx-9')
  assert.equal(publish(work, 'alx-9-pr').status, 0)

  // A colleague pushes into the same branch after this checkout last looked at
  // it. Leasing on a fresh `ls-remote` answer would take their commit as the
  // thing to replace; leasing on what this checkout saw refuses it.
  const colleague = join(root, 'colleague')
  git(root, ['clone', '-q', origin, colleague])
  git(colleague, ['config', 'user.name', 'Colleague'])
  git(colleague, ['config', 'user.email', 'colleague@example.invalid'])
  git(colleague, ['checkout', '-q', 'alx-9-pr'])
  writeFileSync(join(colleague, 'theirs.txt'), 'theirs\n')
  git(colleague, ['add', 'theirs.txt'])
  git(colleague, ['commit', '-q', '-m', 'fix: the colleague change (nocx-bbbbb)'])
  git(colleague, ['push', '-q', 'origin', 'alx-9-pr'])
  const theirs = git(colleague, ['rev-parse', 'HEAD'])

  commit(work, 'fix: what the review found (nocx-aaaaa)', { 'a.txt': 'fixed\n' })
  const result = publish(work, 'alx-9-pr')

  assert.notEqual(result.status, 0, 'a branch this checkout never fetched is not replaced')
  assert.match(result.stderr, /fetch that branch and read it/)
  assert.equal(
    git(origin, ['rev-parse', 'alx-9-pr']),
    theirs,
    'the colleague’s commit is still on the remote',
  )
})

test('a tracker that cannot be read is not cut again', (t) => {
  const { origin, work, root } = fixture(t)
  runBranch(work, 'agent/agent/alx-10')
  const attempts = join(root, 'hook-attempts')
  hook(
    root,
    work,
    'pre-push',
    `printf x >> "${attempts}"\n` +
      'echo "  the tracker could not be read: run make connect" >&2\n' +
      'exit 2',
  )

  const result = publish(work, 'alx-10-pr')

  assert.notEqual(result.status, 0)
  assert.equal(
    readFileSync(attempts, 'utf8'),
    'x',
    'a tracker that cannot be read is cut once, not three times: cutting again cannot repair it',
  )
  assert.doesNotMatch(result.stderr, /took the recording of/)
  assert.match(result.stderr, /the push to origin failed/)
  assert.equal(git(origin, ['branch', '--list', 'alx-10-pr']), '', 'nothing was pushed')
})

test('a lost recording is cut again, and exhausting the cuts says what happened', (t) => {
  const { origin, work, root } = fixture(t)
  runBranch(work, 'agent/agent/alx-11')
  const attempts = join(root, 'hook-attempts')
  hook(
    root,
    work,
    'pre-push',
    `printf x >> "${attempts}"\n` +
      'echo "  abc1234567 the work: no recording for this revision in the tracker store" >&2\n' +
      'exit 1',
  )

  const result = publish(work, 'alx-11-pr')

  assert.notEqual(result.status, 0)
  assert.equal(
    readFileSync(attempts, 'utf8'),
    'xxx',
    'a recording is lost per revision, so the cut is made again — and only for that',
  )
  assert.match(result.stderr, /store lock took the recording of 3 cuts/)
  assert.equal(git(origin, ['branch', '--list', 'alx-11-pr']), '', 'nothing was pushed')
})

test('a cut that ends on a different tree from HEAD is refused, and pushed nowhere', (t) => {
  const { origin, work, root } = fixture(t)
  runBranch(work, 'agent/agent/alx-12')
  // A commit the cut itself makes is exactly the shape the guard exists for: the
  // replay ends on a tree HEAD does not hold, and nothing may be pushed.
  hook(
    root,
    work,
    'post-commit',
    [
      'git_dir=$(git rev-parse --absolute-git-dir)',
      '[ -e "$git_dir/drifted" ] && exit 0',
      'touch "$git_dir/drifted"',
      'echo drift >> drift.txt',
      'git add drift.txt',
      'git commit -q -m "chore: drift (nocx-aaaaa)"',
    ].join('\n'),
  )

  const result = publish(work, 'alx-12-pr')

  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /the replay ended on tree/)
  assert.equal(git(origin, ['branch', '--list', 'alx-12-pr']), '', 'nothing was pushed')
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
