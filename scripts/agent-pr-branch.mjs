#!/usr/bin/env node
// Publish this agent run's work as a clean branch, without touching HEAD.
//
// A Multica run's branch begins with the platform's own commit —
// `chore(agent): baseline — the task worktree started here` — which carries no
// work and names no task, so `pre-push` refuses any push that introduces it
// (scripts/agent-baseline.mjs says what that cost). The run's branch therefore
// stays a delivery scratch: what becomes a pull request is a second ref, built
// from the commits this run made and nothing else.
//
//   node scripts/agent-pr-branch.mjs <branch> [--base origin/main] [--remote origin] [--dry-run]
//
// What it does, and why each part is the way it is:
//
//   * HEAD is never moved, and the index and working tree are never read or
//     written — the platform tracks the run's branch, and rewriting it, rebasing
//     it or checking out another branch breaks that contract. The branch is
//     built with `git commit-tree` from the objects already in the store, so
//     nothing has to be checked out anywhere.
//   * The new commits sit on THE COMMIT THE RUN STARTED FROM, not on today's
//     `origin/main`. Replaying onto a moved base with the old trees is a silent
//     revert of everything main gained since the run began — exactly the failure
//     this repository has paid for before. The base must be an ancestor of
//     `origin/main`, and then a pull request shows this run's diff and nothing
//     else.
//   * Only the platform baseline is dropped: leading commits, each matching the
//     subject AND carrying an empty tree (scripts/agent-baseline.mjs). A commit
//     that changes something is never dropped, whatever its subject.
//   * A merge in the work is refused rather than flattened: the replay writes
//     one commit per commit, and a merge would come out as a different history
//     with the same tree — someone who merged main into the run must decide.
//   * The push is `--force-with-lease` against the ref's advertised tip, because
//     a re-run after review legitimately replaces the branch — never silently
//     over somebody else's update.
//
// The last thing it does before pushing is prove the published tree equals the
// tree HEAD holds. If the replay produced anything else, it refuses: a branch
// that is not what was tested must not reach a pull request.
import { execFileSync, spawnSync } from 'node:child_process'
import { isPlatformBaseline } from './agent-baseline.mjs'

const USAGE =
  'usage: node scripts/agent-pr-branch.mjs <branch> [--base origin/main] [--remote origin] [--dry-run]'

function die(status, said) {
  console.error(`agent-pr-branch: ${said}`)
  process.exit(status)
}

function git(args, { input, env } = {}) {
  const result = spawnSync('git', args, {
    encoding: 'utf8',
    input,
    env: env ? { ...process.env, ...env } : process.env,
    maxBuffer: 1 << 28,
  })
  if (result.error) die(2, `git is not usable: ${result.error.message}`)
  if (result.status !== 0)
    die(
      2,
      `git ${args.join(' ')} failed: ${(result.stderr || '').trim() || `exit ${result.status}`}`,
    )
  return result.stdout.trim()
}

const out = (...args) => {
  const result = spawnSync('git', args, { encoding: 'utf8', maxBuffer: 1 << 28 })
  return result
}

function parse(argv) {
  const flags = {}
  const positional = []
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i]
    if (a === '--dry-run') flags.dryRun = true
    else if (a === '--base' || a === '--remote') {
      if (!argv[i + 1]) die(2, `${a} needs a value\n${USAGE}`)
      flags[a.slice(2)] = argv[++i]
    } else if (a.startsWith('-')) die(2, `unknown option ${a}\n${USAGE}`)
    else positional.push(a)
  }
  if (positional.length !== 1) die(2, USAGE)
  return { branch: positional[0], flags }
}

const revParse = (rev) => git(['rev-parse', '--verify', `${rev}^{commit}`])
const parentsOf = (sha) => git(['rev-list', '--parents', '-n', '1', sha]).split(/\s+/).slice(1)
const treeOf = (sha) => git(['rev-parse', `${sha}^{tree}`])
const subjectOf = (sha) => git(['log', '-1', '--format=%s', sha])
const shortSubject = (sha) => `${sha.slice(0, 10)} ${subjectOf(sha)}`

/** Replay one commit on top of another, keeping its tree, message and dates. */
function replayed(sha, parent) {
  const [author, email, date, committer, committerEmail, committerDate] = git([
    'log',
    '-1',
    '--format=%an%x00%ae%x00%aI%x00%cn%x00%ce%x00%cI',
    sha,
  ]).split('\0')
  const message = execFileSync('git', ['log', '-1', '--format=%B', sha], {
    encoding: 'utf8',
    maxBuffer: 1 << 28,
  })
  return git(['commit-tree', treeOf(sha), '-p', parent, '-F', '-'], {
    input: message,
    env: {
      GIT_AUTHOR_NAME: author,
      GIT_AUTHOR_EMAIL: email,
      GIT_AUTHOR_DATE: date,
      GIT_COMMITTER_NAME: committer,
      GIT_COMMITTER_EMAIL: committerEmail,
      GIT_COMMITTER_DATE: committerDate,
    },
  })
}

function main() {
  const { branch, flags } = parse(process.argv.slice(2))
  if (spawnSync('git', ['check-ref-format', '--branch', branch]).status !== 0)
    die(2, `${JSON.stringify(branch)} is not a branch name`)
  if (branch === 'main') die(1, 'refusing to publish onto main: run the pull request from a branch')

  const remote = flags.remote || 'origin'
  const baseRev = flags.base || 'origin/main'
  const base = revParse(baseRev)
  const head = revParse('HEAD')
  const nothing = `HEAD is ${baseRev} or a commit it already holds; there is no work to publish`

  const listed = out('rev-list', '--reverse', `${base}..${head}`)
  if (listed.status !== 0) die(2, `${base}..HEAD cannot be read: ${listed.stderr.trim()}`)
  const commits = listed.stdout.split('\n').filter(Boolean)
  if (!commits.length) die(1, nothing)

  // The platform's baseline, while it is what the branch begins with. Anything
  // later in the branch is the worker's own and is never dropped.
  const baselineOf = (sha) => {
    const parents = parentsOf(sha)
    return isPlatformBaseline({
      subject: subjectOf(sha),
      parents,
      tree: treeOf(sha),
      parentTree: parents.length === 1 ? treeOf(parents[0]) : '',
    })
  }
  let dropped = 0
  while (dropped < commits.length && baselineOf(commits[dropped])) dropped++

  // A baseline further down means the range begins with a base that main does
  // not hold: the run did not start from main. Re-basing somebody else's branch
  // is not this script's call, and pushing the branch as it stands would carry
  // the baseline into the pull request the gate then refuses.
  const stray = commits.slice(dropped).find(baselineOf)
  if (stray)
    die(
      1,
      `the platform baseline is not at the bottom of the branch (${shortSubject(stray)}): the run ` +
        `did not start from ${baseRev}. Publish it through the coordinator, which decides how a ` +
        'branch built on somebody else’s base lands',
    )

  const start = dropped ? parentsOf(commits[dropped - 1])[0] : null
  const keep = commits.slice(dropped)
  if (!keep.length) die(1, `the branch holds nothing but the platform baseline: ${nothing}`)

  let tip
  if (!dropped) {
    // Already clean: the branch is what it is, and rewriting it would only
    // change ids for no reason.
    tip = head
  } else {
    for (const sha of keep) {
      const parents = parentsOf(sha)
      if (parents.length > 1)
        die(
          1,
          `${shortSubject(sha)} is a merge. Replaying it would flatten the history into a ` +
            'different commit with the same tree; rebase the run onto main first, or ask the ' +
            'coordinator to publish it',
        )
    }
    tip = start
    for (const sha of keep) tip = replayed(sha, tip)
  }

  if (treeOf(tip) !== treeOf(head))
    die(
      1,
      `the published tree (${treeOf(tip)}) is not the tree HEAD holds (${treeOf(head)}); ` +
        'refusing to publish something that was not what was tested',
    )

  const kept = git(['log', '--reverse', '--format=%h %s', `${start || base}..${tip}`])
    .split('\n')
    .filter(Boolean)

  console.log(`agent-pr-branch: ${branch}`)
  if (dropped) {
    for (const sha of commits.slice(0, dropped)) console.log(`  dropped  ${shortSubject(sha)}`)
    console.log(`  on       ${start.slice(0, 10)} ${subjectOf(start)}`)
  }
  for (const line of kept) console.log(`  carries  ${line}`)

  if (flags.dryRun) {
    console.log(`agent-pr-branch: dry run — nothing was pushed; tip ${tip}`)
    return
  }

  const advertised = out('ls-remote', '--heads', remote, `refs/heads/${branch}`)
  if (advertised.status !== 0)
    die(2, `${remote} cannot be asked for refs/heads/${branch}: ${advertised.stderr.trim()}`)
  const held = advertised.stdout.trim().split('\n').filter(Boolean)[0]?.split(/\t/)[0] ?? null

  const push = ['push']
  if (held) push.push(`--force-with-lease=refs/heads/${branch}:${held}`)
  push.push(remote, `${tip}:refs/heads/${branch}`)
  const pushed = spawnSync('git', push, { stdio: 'inherit' })
  if (pushed.status === 2)
    die(2, 'the pre-push check refused this push; fix what it printed rather than bypassing it')
  if (pushed.status !== 0) die(pushed.status ?? 1, `the push to ${remote} failed`)

  console.log(`agent-pr-branch: pushed ${tip.slice(0, 10)} to ${remote} as ${branch}`)
  console.log(`agent-pr-branch: open the pull request with`)
  console.log(`  gh pr create --base main --head ${branch} --title "<subject>" --body-file <body>`)
}

main()
