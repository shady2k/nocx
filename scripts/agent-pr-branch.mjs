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
//   * HEAD is never moved, and the run's index and working tree are never read
//     or written: the platform tracks the run's branch, and rewriting it,
//     rebasing it or checking out another branch there breaks that contract. The
//     clean commits are cut in a TEMPORARY linked worktree, removed afterwards.
//   * They are cut by `git cherry-pick` and not by `git commit-tree`, and that is
//     not a matter of taste: the tracker store records a revision only when a
//     connected checkout WATCHES it being cut (the post-commit hook), and
//     `pre-push` reads the link check against that recording. A commit written
//     straight into the object store has no recording, and every push of it is
//     refused — measured on this very branch, 2026-12-09, with commit-tree's
//     "no recording for <sha>" (nocx-qo2d5). A temporary worktree shares the
//     repository's hooks, so its cherry-picks are recorded like any other commit.
//   * The new commits sit on THE COMMIT THE RUN STARTED FROM, which is the
//     parent of the first commit being dropped — not on today's `origin/main`.
//     Replaying onto a moved base with the old trees would be a silent revert of
//     everything main gained since the run began.
//   * Only the platform baseline is dropped: leading commits, each matching the
//     subject AND carrying an empty tree (scripts/agent-baseline.mjs). A commit
//     that changes something is never dropped, whatever its subject.
//   * A baseline that is NOT empty is refused, and the paths it carries are
//     printed. The platform writes that commit over whatever the checkout had
//     uncommitted, so a run started from a dirty directory begins with a commit
//     nobody wrote — measured 2026-12-13 (ALX-3920): 161 files behind one
//     commit of real work, and the branch was reported ready for a pull request
//     that must never be opened (nocx-84p7u). Dropping it would drop that work
//     into nothing; publishing it publishes what nobody decided to change. So
//     the publisher neither drops nor publishes it: it names it and stops.
//   * A merge in the work is refused rather than flattened: the replay writes
//     one commit per commit, and a merge would come out as a different history
//     with the same tree — someone who merged main into the run must decide.
//   * The push is `--force-with-lease` against what THIS checkout last saw of
//     the ref (`refs/remotes/<remote>/<branch>`), because a re-run after review
//     legitimately replaces the branch — never silently over somebody else's
//     update. Asking the remote for its tip and leasing on that answer would be
//     `--force` with a round trip in the middle: it overwrites a commit pushed a
//     moment ago without ever having seen it.
//
// THE CUT IS TRIED AGAIN WHEN THE STORE LOCK TOOK THE RECORDING, AND ONLY THEN.
// `record` is bounded: with six task worktrees committing at once it gives up
// while another process holds the store lock, and the revision stays unrecorded
// for ever — a recording is written once and never repaired. A retry cannot buy
// a recording for the revision that lost one, so the retry CUTS AGAIN, and the
// gate is the judge of whether it worked. Any other refusal from `pre-push` is
// printed as it came and is not retried: the retry is for a lock, not for a
// verdict.
//
// The last thing it does before pushing is prove the published tree equals the
// tree HEAD holds. If the replay produced anything else, it refuses: a branch
// that is not what was tested must not reach a pull request.
import { spawnSync } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { isPlatformBaseline, BASELINE_SUBJECT } from './agent-baseline.mjs'

const USAGE =
  'usage: node scripts/agent-pr-branch.mjs <branch> [--base origin/main] [--remote origin] [--dry-run]'

// A revision that lost the store lock cannot be repaired, only replaced. Three
// cuts, with a widening pause, cover a lock held by a concurrent commit.
const CUT_ATTEMPTS = 3

// `pre-push` failed because the tracker has no state for the revision pushed —
// only that. The phrases `tracker-sync` and the adapter print when a revision was
// never captured are the list below. A tracker that cannot be READ at all — no
// `make connect`, no `br`, a broken recipe path, a damaged export — prints "the
// tracker could not be read" for any of them, and no amount of cutting again
// repairs that: it must stop at once.
const LOST_RECORDING =
  /no recording for|was never recorded|was never captured|timed out at commit time/

function die(status, said) {
  console.error(`agent-pr-branch: ${said}`)
  process.exit(status)
}

function tryGit(args, options = {}) {
  return spawnSync('git', args, { encoding: 'utf8', maxBuffer: 1 << 28, ...options })
}

function git(args, options) {
  const result = tryGit(args, options)
  if (result.error) die(2, `git is not usable: ${result.error.message}`)
  if (result.status !== 0)
    die(
      2,
      `git ${args.join(' ')} failed: ${(result.stderr || '').trim() || `exit ${result.status}`}`,
    )
  return result.stdout.trim()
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

const revParse = (rev, where = null) =>
  git([...(where ? ['-C', where] : []), 'rev-parse', '--verify', `${rev}^{commit}`])
const parentsOf = (sha) => git(['rev-list', '--parents', '-n', '1', sha]).split(/\s+/).slice(1)
const treeOf = (sha) => git(['rev-parse', `${sha}^{tree}`])
const subjectOf = (sha) => git(['log', '-1', '--format=%s', sha])
const shortSubject = (sha) => `${sha.slice(0, 10)} ${subjectOf(sha)}`
const said = (result) => `${result.stdout || ''}${result.stderr || ''}`.trim()

/** The paths a commit changes against its parent, deletions included. */
const changedPaths = (from, to) =>
  git(['diff', '--name-only', '--no-renames', '-z', from, to]).split('\0').filter(Boolean)

// How many carried paths a refusal prints before it says how many are left. A
// baseline swept up 161 files once (ALX-3920); a wall of them pushes the reason
// off the screen, and the reason is what the reader has to act on.
const PATHS_SHOWN = 25

/** Everything the group of commits below `start` looks like, for one publish. */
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

  const listed = tryGit(['rev-list', '--reverse', `${base}..${head}`])
  if (listed.status !== 0)
    die(2, `${baseRev}..HEAD cannot be read: ${(listed.stderr || '').trim()}`)
  const commits = listed.stdout.split('\n').filter(Boolean)
  if (!commits.length) die(1, nothing)

  // The platform's baseline, while it is what the branch begins with.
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

  // EVERY commit of the range from here down is examined for the platform's
  // baseline, not only the one that leads it. A leading non-empty baseline used
  // to be the only shape refused, so [side-commit, dirty-baseline, fix-commit]
  // was published as the run's work: `dropped` stayed 0, the check read
  // commits[0], and the search for a stray baseline compares TREES, which a
  // commit carrying files does not match. The subject is what both shapes have
  // in common, so the subject is the scan; the tree then decides which of the
  // two refusals is the true one, and the dirty one comes first because it is
  // the one that can name the paths nobody in this run changed.
  const baselines = commits.slice(dropped).filter((sha) => BASELINE_SUBJECT.test(subjectOf(sha)))
  const carrying = baselines.find((sha) => {
    const parent = parentsOf(sha)[0]
    return parent ? changedPaths(parent, sha).length > 0 : false
  })
  // A commit with the baseline's subject that is NOT empty: the platform wrote
  // its baseline over a checkout that was not clean, so the commit carries files
  // nothing in this run committed. Refused here, before anything is cut or
  // pushed, and by path — the failure this replaces was a branch that differed
  // from main by 161 files behind one commit of work (ALX-3920, nocx-84p7u).
  if (carrying) {
    const parent = parentsOf(carrying)[0]
    const carried = changedPaths(parent, carrying)
    const more = carried.length - PATHS_SHOWN
    // Where it sits changes what the reader has to do about it: a baseline that
    // is not the first commit means the range contains the base it was written
    // over, so the run began somewhere other than baseRev altogether.
    const position =
      carrying === commits[dropped]
        ? ''
        : `\nIt is commit ${commits.indexOf(carrying) + 1} of the ${commits.length} in ` +
          `${baseRev}..HEAD, so the base commit it was written over is inside the range too.\n`
    die(
      1,
      `the baseline commit ${shortSubject(carrying)} carries ${carried.length} change(s) that ` +
        'no commit of this run made. The platform writes that commit over whatever the ' +
        'checkout had uncommitted, so publishing it would hand the pull request files nobody ' +
        'decided to change. Nothing was pushed.\n' +
        `${carried
          .slice(0, PATHS_SHOWN)
          .map((path) => `  ${path}`)
          .join('\n')}\n` +
        (more > 0 ? `  … and ${more} more (git diff --name-only ${parent} ${carrying})\n` : '') +
        position +
        `A run cannot be published from a base like this: start it from a clean checkout of ` +
        `${baseRev} (nocx-gb4ie owns the stale-base half), or, when the paths above are the ` +
        "run's own work, put them in a commit on a branch cut from " +
        `${baseRev} and publish that one.`,
    )
  }

  // A baseline further down, and empty — an empty one at the bottom was dropped
  // above — means the range begins with a base that main does not hold: the run
  // did not start from main. Re-basing somebody else's branch is not this
  // script's call, and pushing the branch as it stands would carry the baseline
  // into the pull request the gate then refuses.
  if (baselines.length)
    die(
      1,
      `the platform baseline is not at the bottom of the branch (${shortSubject(baselines[0])}): the run ` +
        `did not start from ${baseRev}. Publish it through the coordinator, which decides how a ` +
        'branch built on somebody else’s base lands',
    )

  // The parent of the FIRST commit being dropped — the commit the run started
  // from. The parent of the last one is a baseline for any run that begins with
  // more than one, and replaying onto it leaves the earlier baseline in the
  // published branch.
  const start = dropped ? parentsOf(commits[0])[0] : null
  const keep = commits.slice(dropped)
  if (!keep.length) die(1, `the branch holds nothing but the platform baseline: ${nothing}`)

  for (const sha of keep)
    if (parentsOf(sha).length > 1)
      die(
        1,
        `${shortSubject(sha)} is a merge. Replaying it would flatten the history into a ` +
          'different commit with the same tree; rebase the run onto main first, or ask the ' +
          'coordinator to publish it',
      )

  if (flags.dryRun) {
    console.log(`agent-pr-branch: ${branch}`)
    for (const sha of commits.slice(0, dropped)) console.log(`  dropped  ${shortSubject(sha)}`)
    if (start) console.log(`  on       ${start.slice(0, 10)} ${subjectOf(start)}`)
    for (const sha of keep) console.log(`  carries  ${sha.slice(0, 10)} ${subjectOf(sha)}`)
    console.log('agent-pr-branch: dry run — nothing was cut and nothing was pushed')
    return
  }

  // A branch this run already published is replaced, deliberately; one somebody
  // else moved since is not. The lease names what this checkout last saw, never
  // what the remote answers now: `ls-remote` immediately before the push would
  // lease on the colleague's commit and then overwrite it, which is `--force`
  // wearing a lease. A branch this checkout has never fetched is expected to be
  // ABSENT, so publishing over somebody else's branch fails until it is fetched.
  const seen = tryGit(['rev-parse', '--verify', '--quiet', `refs/remotes/${remote}/${branch}`])
  const expected = seen.status === 0 ? seen.stdout.trim() : ''
  const pushArgs = ['push', `--force-with-lease=refs/heads/${branch}:${expected}`]
  const push = (tip, dir) =>
    tryGit([...(dir ? ['-C', dir] : []), ...pushArgs, remote, `${tip}:refs/heads/${branch}`], {
      encoding: 'utf8',
    })

  let temp = null
  const removeWorktree = (dir) => {
    tryGit(['worktree', 'remove', '--force', dir])
    rmSync(dir, { recursive: true, force: true })
  }
  // A cut leaves a worktree behind on every failure path too: `process.exit`
  // skips `finally`, so the removal is hung on the exit event.
  process.on('exit', () => {
    if (temp) removeWorktree(temp)
  })

  let tip = head
  if (dropped) {
    let last = ''
    for (let attempt = 1; attempt <= CUT_ATTEMPTS && !temp; attempt++) {
      temp = cutInWorktree(start, keep)
      tip = revParse('HEAD', temp)
      if (treeOf(tip) !== treeOf(head))
        die(
          1,
          `the replay ended on tree ${treeOf(tip)}, not the tree HEAD holds (${treeOf(head)}); ` +
            'nothing was pushed',
        )
      const pushed = push(tip, temp)
      if (pushed.status === 0) break
      last = said(pushed)
      removeWorktree(temp)
      temp = null
      if (!LOST_RECORDING.test(last)) {
        process.stdout.write(last ? `${last}\n` : '')
        die(
          1,
          /stale info/.test(last)
            ? `refs/heads/${branch} on ${remote} holds commits this checkout has never seen, ` +
                'so the lease refused the push: fetch that branch and read it before ' +
                'publishing over it'
            : `the push to ${remote} failed: what is printed above is why — fix that, not by ` +
                'bypassing the gate',
        )
      }
      if (attempt === CUT_ATTEMPTS)
        die(
          1,
          `the store lock took the recording of ${CUT_ATTEMPTS} cuts, so nothing was pushed. ` +
            `The last refusal: ${last}`,
        )
      // The lock gave the recording away: a fresh cut is a fresh revision, and
      // only a fresh revision can be recorded. Nothing else is retried.
      spawnSync('sleep', [String(attempt * 5)])
    }
    if (temp) removeWorktree(temp)
    temp = null
  } else {
    const pushed = push(tip, null)
    if (pushed.status !== 0)
      die(
        1,
        LOST_RECORDING.test(said(pushed))
          ? 'the tracker never recorded this run’s own commit, and without a baseline to drop ' +
              'there is nothing to re-cut: make another commit and run this again. ' +
              `What the gate said: ${said(pushed)}`
          : `the push to ${remote} failed: ${said(pushed)}`,
      )
  }

  console.log(`agent-pr-branch: ${branch}`)
  for (const sha of commits.slice(0, dropped)) console.log(`  dropped  ${shortSubject(sha)}`)
  if (start) console.log(`  on       ${start.slice(0, 10)} ${subjectOf(start)}`)
  for (const line of git(['log', '--reverse', '--format=%h %s', `${start || base}..${tip}`]).split(
    '\n',
  ))
    if (line) console.log(`  carries  ${line}`)
  console.log(`agent-pr-branch: pushed ${tip.slice(0, 10)} to ${remote} as ${branch}`)
  console.log('agent-pr-branch: open the pull request with')
  console.log(`  gh pr create --base main --head ${branch} --title "<subject>" --body-file <body>`)
}

/**
 * Cut the kept commits on top of `start` in a throwaway linked worktree, and
 * return the directory it lives in. The worktree is what makes each new revision
 * RECORDED: the tracker store records a revision only when a connected checkout
 * watches it being cut, and `pre-push` reads the link check against that
 * recording. A commit written with `git commit-tree` has none, and its push is
 * refused with "no recording" (nocx-qo2d5) — which is why this is a worktree and
 * a cherry-pick, and not a tree object.
 */
function cutInWorktree(start, keep) {
  const dir = mkdtempSync(join(tmpdir(), 'nocx-pr-branch-'))
  const added = tryGit(['worktree', 'add', '--detach', '--quiet', dir, start])
  if (added.status !== 0) {
    rmSync(dir, { recursive: true, force: true })
    die(
      2,
      `a temporary worktree at ${start.slice(0, 10)} could not be created: ` +
        `${(added.stderr || '').trim() || 'no output'}`,
    )
  }
  for (const sha of keep) {
    const picked = tryGit(['-C', dir, 'cherry-pick', '--keep-redundant-commits', '--quiet', sha])
    if (picked.status !== 0) {
      tryGit(['worktree', 'remove', '--force', dir])
      rmSync(dir, { recursive: true, force: true })
      die(
        1,
        `cherry-pick of ${shortSubject(sha)} failed in the temporary worktree: ` +
          `${(picked.stderr || '').trim() || 'no output'}. Nothing was pushed`,
      )
    }
  }
  return dir
}

main()
