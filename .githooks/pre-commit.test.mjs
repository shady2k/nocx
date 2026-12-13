// node --test .githooks/pre-commit.test.mjs
//
// THE FRONTEND LOCK. One hook's frontend section is the largest memory spike
// this machine sees from a commit: the typed eslint over frontend/ and then a
// full `tsc --noEmit`. Two worktrees committing at once used to run both at the
// same time — 2.1 GB and 2.0 GB RSS measured 2026-10-26 on this shared 12 GB
// box, 707 MB left. What that costs is already on record in the hook itself
// (nocx-y6d9j): a gate child OOM-killed and reported as `FAIL: eslint
// (frontend)`, which reads the same as a real failure, and workers then
// committed with --no-verify.
//
// So the hook takes a machine-wide lock around those steps. These tests drive
// TWO hook processes — not two calls in one process, because the defect is
// between processes and a single process can only ever prove one of them runs.
// The toolchain is stubbed: what is under test is the hook's ordering, not
// eslint, and running two real typed lints is the very load being removed.
import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, writeFileSync, chmodSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { spawn, spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const HOOK = join(dirname(fileURLToPath(import.meta.url)), 'pre-commit')

// A stub for one node toolchain binary. Every step is appended to one shared
// log, so two hook processes can be ordered against each other by the log
// alone; O_APPEND appends of this size are atomic, which is what makes that
// ordering trustworthy. The frontend's typed eslint is the only step that
// sleeps or fails on request, because it is the only heavy one.
const STUB = `#!/bin/sh
set -u
who=\${NOCX_HOOK_TEST_WHO:-?}
log=\${NOCX_HOOK_TEST_LOG:?NOCX_HOOK_TEST_LOG}
prog=\${0##*/}
record() { printf '%s %s %s\\n' "$who" "$1" "\${2:-}" >>"$log"; }

run_step() {
    _step=$1
    record START "$_step"
    if [ "$_step" = frontend-eslint ]; then
        _sleep=\${NOCX_HOOK_TEST_ESLINT_SLEEP:-0}
        [ "$_sleep" = 0 ] || sleep "$_sleep"
        _fail=\${NOCX_HOOK_TEST_ESLINT_FAIL:-0}
        if [ "$_fail" != 0 ]; then
            printf 'fixture: 1 problem in the staged file\\n' >&2
            record END "$_step"
            exit "$_fail"
        fi
    fi
    if [ "$_step" = golangci-lint ]; then
        _fail=\${NOCX_HOOK_TEST_LINT_FAIL:-0}
        if [ "$_fail" != 0 ]; then
            [ -z "\${NOCX_HOOK_TEST_LINT_SAID:-}" ] || printf '%s\\n' "$NOCX_HOOK_TEST_LINT_SAID"
            record END "$_step"
            exit "$_fail"
        fi
    fi
    record END "$_step"
}

case "$prog" in
    golangci-lint)
        record ARGV "$prog $*"
        run_step golangci-lint ;;
    gofumpt|deadcode|govulncheck)
        run_step "$prog" ;;
    npx)
        case "\${1:-}" in
            eslint)
                record ARGV "$prog $*"
                run_step frontend-eslint ;;
            prettier) run_step prettier ;;
            *) run_step "npx-\${1:-}" ;;
        esac ;;
    npm)
        case "\${2:-}" in
            lint)
                case "$(pwd)" in
                    */frontend) run_step frontend-eslint ;;
                    *) run_step npm-lint ;;
                esac ;;
            *) run_step "npm-\${2:-}" ;;
        esac ;;
    *) run_step "$prog" ;;
esac
exit 0
`

function git(cwd, ...args) {
  const r = spawnSync(
    'git',
    [
      '-c',
      'user.email=hook-test@example.invalid',
      '-c',
      'user.name=hook test',
      '-c',
      'commit.gpgsign=false',
      '-c',
      'core.hooksPath=/dev/null',
      ...args,
    ],
    { cwd, encoding: 'utf8' },
  )
  assert.equal(r.status, 0, `git ${args.join(' ')} failed: ${r.stderr}`)
  return r.stdout
}

function write(path, text) {
  mkdirSync(dirname(path), { recursive: true })
  writeFileSync(path, text)
}

// One stand: the stub toolchain, the shared log, and the lock directory the
// hooks under test use instead of the machine's own. The lock path is a seam
// (NOCX_GATE_LOCK_DIR) so a test run never queues behind, or blocks, a real
// commit happening in another worktree at the same time.
function stand(t) {
  const root = mkdtempSync(join(tmpdir(), 'nocx-pre-commit-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const bin = join(root, 'bin')
  const log = join(root, 'steps.log')
  const lock = join(root, 'frontend.lock')
  mkdirSync(bin, { recursive: true })
  // `go` is NOT stubbed: it answers which packages ./... holds, which is the
  // rule under test — a stub would only confirm the hook's own model of it.
  for (const name of ['npx', 'npm', 'node', 'gofumpt', 'golangci-lint']) {
    const path = join(bin, name)
    writeFileSync(path, STUB)
    chmodSync(path, 0o755)
  }
  writeFileSync(log, '')
  // The hook prepends `$(go env GOPATH)/bin` to PATH, because the Go tools it
  // runs are installed there. Point GOPATH at the stand, so that prefix is an
  // empty directory and the stubs below stay in front — and give `go` a cache of
  // its own, since the fixtures are throwaway modules.
  const gopath = join(root, 'gopath')
  mkdirSync(join(gopath, 'bin'), { recursive: true })

  function repo(name, files) {
    const dir = join(root, name)
    mkdirSync(join(dir, 'node_modules'), { recursive: true })
    mkdirSync(join(dir, 'frontend', 'node_modules'), { recursive: true })
    git(dir, 'init', '-q')
    // A module, because the hook asks `go list` which packages ./... holds. The
    // real toolchain answers this; a stub would answer whatever the test said.
    write(join(dir, 'go.mod'), GO_MOD)
    for (const [rel, text] of Object.entries(files)) write(join(dir, rel), text)
    git(dir, 'add', '.')
    git(dir, 'commit', '-q', '-m', 'the tree the hook runs against')
    return dir
  }

  function stage(dir, rel, text) {
    write(join(dir, rel), text)
    git(dir, 'add', rel)
  }

  function remove(dir, rel) {
    git(dir, 'rm', '-q', rel)
  }

  function start(dir, who, extra = {}) {
    const child = spawn(HOOK, [], {
      cwd: dir,
      detached: true, // its own process group, so a test can interrupt the run
      stdio: ['ignore', 'pipe', 'pipe'],
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        GOPATH: gopath,
        NOCX_HOOK_TEST_LOG: log,
        NOCX_HOOK_TEST_WHO: who,
        NOCX_GATE_LOCK_DIR: lock,
        ...extra,
      },
    })
    let out = ''
    let err = ''
    child.stdout.on('data', (d) => (out += d))
    child.stderr.on('data', (d) => (err += d))
    const done = new Promise((resolve) =>
      child.on('exit', (code, signal) => resolve({ code, signal, out, err })),
    )
    // A failed assertion must not leave a hook running: the runner would wait
    // on its pipes, and one red test would hide every test after it.
    t.after(() => {
      try {
        process.kill(-child.pid, 'SIGKILL')
      } catch {
        // already gone, which is the ordinary case
      }
    })
    return { child, done, output: () => out + err }
  }

  return {
    root,
    bin,
    log,
    lock,
    repo,
    stage,
    remove,
    start,
    steps: () => readFileSync(log, 'utf8').trim().split('\n').filter(Boolean),
  }
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

// Wait for an observable state change — a line in the shared log — never for a
// duration. AGENTS.md: a test that needs a slow machine to pass is broken on a
// fast one too.
async function waitForLog(stand, line, timeoutMs = 60_000) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    if (stand.steps().includes(line)) return
    await sleep(20)
  }
  assert.fail(`never saw "${line}" in the hook's steps:\n${stand.steps().join('\n')}`)
}

const FE_SOURCE = 'export const answer = 42\n'
const FE_OTHER = 'export const other = 43\n'
// Every fixture is a module, because the hook asks `go list` — not a walk of the
// tree — which packages ./... holds.
const GO_MOD = 'module example.test/fixture\n\ngo 1.21\n'

test(
  'two hooks in two worktrees: the second waits, says whom for, and runs after the first',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-a', { 'frontend/src/a.ts': FE_SOURCE })
    const b = s.repo('worktree-b', { 'frontend/src/a.ts': FE_SOURCE })
    s.stage(a, 'frontend/src/about.ts', 'export const about = 1\n')
    s.stage(b, 'frontend/src/about.ts', 'export const about = 2\n')

    const first = s.start(a, 'a', { NOCX_HOOK_TEST_ESLINT_SLEEP: '1.2' })
    await waitForLog(s, 'a START frontend-eslint')
    const second = s.start(b, 'b')
    const [ra, rb] = await Promise.all([first.done, second.done])

    assert.equal(ra.code, 0, `the first hook should pass:\n${first.output()}`)
    assert.equal(rb.code, 0, `the second hook should pass:\n${second.output()}`)
    assert.match(rb.err, /WAIT:/, `the waiting hook must say it is waiting:\n${rb.err}`)
    assert.ok(
      rb.err.includes(a),
      `the waiting hook must name the worktree it waits for (${a}):\n${rb.err}`,
    )

    const steps = s.steps()
    const at = (line) => {
      const i = steps.indexOf(line)
      assert.notEqual(i, -1, `missing "${line}" in:\n${steps.join('\n')}`)
      return i
    }
    assert.ok(
      at('b START frontend-eslint') > at('a END frontend-eslint'),
      `the second hook's typed eslint began before the first finished — two typed lints at once:\n${steps.join('\n')}`,
    )
  },
)

test(
  'a gate failure releases the lock: the next commit runs straight away',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-a', { 'frontend/src/a.ts': FE_SOURCE })
    const b = s.repo('worktree-b', { 'frontend/src/a.ts': FE_SOURCE })
    s.stage(a, 'frontend/src/broken.ts', 'export const broken = 1\n')
    s.stage(b, 'frontend/src/about.ts', 'export const about = 2\n')

    const first = await s.start(a, 'a', { NOCX_HOOK_TEST_ESLINT_FAIL: '1' }).done
    assert.notEqual(first.code, 0, 'a lint failure must refuse the commit')
    assert.match(
      first.out,
      /FAIL: eslint \(frontend/,
      `the refusal must name the gate:\n${first.out}`,
    )

    const started = Date.now()
    const second = await s.start(b, 'b').done
    assert.equal(second.code, 0, `the next commit must not be blocked:\n${second.out}${second.err}`)
    assert.doesNotMatch(second.err, /WAIT:/, `the lock outlived the failure:\n${second.err}`)
    assert.ok(Date.now() - started < 20_000, 'the next commit waited for a lock nobody holds')
  },
)

test(
  'an interrupted hook releases the lock: the next commit is not stranded',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-a', { 'frontend/src/a.ts': FE_SOURCE })
    const b = s.repo('worktree-b', { 'frontend/src/a.ts': FE_SOURCE })
    s.stage(a, 'frontend/src/slow.ts', 'export const slow = 1\n')
    s.stage(b, 'frontend/src/about.ts', 'export const about = 2\n')

    const first = s.start(a, 'a', { NOCX_HOOK_TEST_ESLINT_SLEEP: '30' })
    await waitForLog(s, 'a START frontend-eslint')
    process.kill(-first.child.pid, 'SIGINT') // the whole group: Ctrl-C at a terminal
    const interrupted = await first.done
    assert.ok(
      interrupted.signal || interrupted.code !== 0,
      'the interrupted hook should not report success',
    )

    const started = Date.now()
    const second = await s.start(b, 'b').done
    assert.equal(
      second.code,
      0,
      `the next commit must not be stranded:\n${second.out}${second.err}`,
    )
    assert.ok(
      Date.now() - started < 20_000,
      'the next commit waited for a lock the interrupt still holds',
    )
  },
)

test(
  'the typed eslint runs over the staged files, and a commit with none staged says so',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-a', {
      'frontend/src/a.ts': FE_SOURCE,
      'frontend/src/b.ts': FE_OTHER,
      'frontend/src/styles/x.css': '.x { color: var(--color-background); }\n',
    })
    s.stage(a, 'frontend/src/a.ts', FE_SOURCE + '\n')
    s.stage(a, 'frontend/src/b.ts', FE_OTHER + '\n')

    const run = await s.start(a, 'a').done
    assert.equal(run.code, 0, `the hook should pass:\n${run.out}${run.err}`)
    const argv = s.steps().filter((l) => l.includes('ARGV'))
    assert.equal(argv.length, 1, `expected one eslint invocation, saw:\n${argv.join('\n')}`)
    assert.match(argv[0], /src\/a\.ts/)
    assert.match(argv[0], /src\/b\.ts/)
    assert.doesNotMatch(argv[0], /x\.css/, "a CSS file is not eslint's to lint")
    assert.doesNotMatch(argv[0], /\.\s*$/, 'the whole frontend was linted, not the staged files')

    // Nothing lintable staged: the typed eslint is not run, and the hook says so
    // rather than leaving a blank where a gate should be.
    const c = s.repo('worktree-c', {
      'frontend/src/styles/x.css': '.x { color: var(--color-text); }\n',
    })
    s.stage(
      c,
      'frontend/src/styles/x.css',
      '.x { color: var(--color-text); }\n.y { color: var(--color-background); }\n',
    )
    const cssOnly = await s.start(c, 'c').done
    assert.equal(cssOnly.code, 0, `the hook should pass:\n${cssOnly.out}${cssOnly.err}`)
    assert.doesNotMatch(s.steps().join('\n'), /c ARGV/, 'eslint was run with no file to lint')
    assert.match(cssOnly.out, /eslint \(frontend\) — nothing it owns is staged/)
  },
)

test(
  'a commit with no frontend change does not queue behind the frontend lock',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-a', { 'frontend/src/a.ts': FE_SOURCE })
    const docs = s.repo('worktree-docs', { 'docs/notes.md': '# notes\n' })
    s.stage(a, 'frontend/src/about.ts', 'export const about = 1\n')
    s.stage(docs, 'docs/notes.md', '# notes\n\nmore\n')

    const heavy = s.start(a, 'a', { NOCX_HOOK_TEST_ESLINT_SLEEP: '3' })
    await waitForLog(s, 'a START frontend-eslint')
    const light = await s.start(docs, 'docs').done
    assert.equal(light.code, 0, `the light commit should pass:\n${light.out}${light.err}`)
    assert.doesNotMatch(
      light.err,
      /WAIT:/,
      `a tracker or docs commit must not wait for a lint:\n${light.err}`,
    )
    await heavy.done

    // Ordering, not elapsed time: the docs commit's root eslint ran while the
    // heavy hook's typed eslint was still going, so it did not queue.
    const steps = s.steps()
    const at = (line) => {
      const i = steps.indexOf(line)
      assert.notEqual(i, -1, `missing "${line}" in:\n${steps.join('\n')}`)
      return i
    }
    assert.ok(
      at('docs END npm-lint') < at('a END frontend-eslint'),
      `the light commit finished after the heavy one, so it waited:\n${steps.join('\n')}`,
    )
  },
)

// --- the Go lint's scope, and what it says when it cannot lint at all -------
// The hook used to run `golangci-lint ./...` — the whole module — on every
// commit that touched Go, which on this machine meant minutes and gigabytes for
// code the author never opened, a package the linter cannot read at all
// (internal/emulator/ghostty needs `make vt-archives`), and the Go package
// inside node_modules/flatted. A run that dies at 143 prints nothing, so the
// author reads "the tree is bad" and commits with --no-verify (nocx-84p7u,
// nocx-7f8zp, nocx-9o5ln). These tests read the linter's ARGUMENTS, not only
// its exit code: "it passed" is not evidence that it checked the right thing.
const GO_PACKAGE = 'package one\n'
const GO_OTHER = 'package two\n'

test(
  'the Go lint runs over the staged package only, never over the module',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', {
      'internal/one/one.go': GO_PACKAGE,
      'internal/two/two.go': GO_OTHER,
      'main.go': 'package main\n',
    })
    s.stage(a, 'internal/one/one.go', 'package one\n\n// touched\n')

    const run = await s.start(a, 'go').done
    assert.equal(run.code, 0, `the hook should pass:\n${run.out}${run.err}`)
    const argv = s.steps().filter((line) => line.includes('ARGV golangci-lint'))
    assert.equal(argv.length, 1, `expected one linter run, saw:\n${argv.join('\n')}`)
    assert.match(argv[0], /internal\/one\b/, 'the staged package must be linted')
    assert.doesNotMatch(
      argv[0],
      /internal\/two/,
      'a package the commit did not touch is not linted',
    )
    assert.doesNotMatch(argv[0], /\.\.\./, 'the whole module was linted, not the staged package')
    assert.doesNotMatch(argv[0], /node_modules/, 'an npm dependency is not this repository’s code')
    assert.match(run.out, /golangci-lint \(1 package\(s\), staged Go files\)/)
  },
)

test(
  'a linter that cannot read its package says why in one line, and refuses the commit',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', { 'internal/one/one.go': GO_PACKAGE })
    s.stage(a, 'internal/one/one.go', 'package one\n\n// touched\n')

    const run = await s.start(a, 'go', {
      NOCX_HOOK_TEST_LINT_FAIL: '3',
      NOCX_HOOK_TEST_LINT_SAID:
        "Error: can't load package: internal/one: /work/bridge.h:34:10: fatal error: ghostty/vt.h: No such file or directory",
    }).done

    assert.notEqual(run.code, 0, 'a linter that could not read the package must refuse the commit')
    assert.match(
      run.out,
      /FAIL: golangci-lint could not read 1 package\(s\) \(staged Go files\): .*ghostty\/vt\.h/,
      `the refusal must name the reason in one line:\n${run.out}`,
    )
    assert.match(run.out, /Pre-commit hook FAILED/)
  },
)

test(
  'a linter killed by a signal is reported as one, and the hook exits 1 rather than 143',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', { 'internal/one/one.go': GO_PACKAGE })
    s.stage(a, 'internal/one/one.go', 'package one\n\n// touched\n')

    const run = await s.start(a, 'go', { NOCX_HOOK_TEST_LINT_FAIL: '143' }).done

    assert.equal(
      run.code,
      1,
      `the hook must answer for itself, not hand the signal's 143 to the committer:\n${run.out}`,
    )
    assert.match(
      run.out,
      /FAIL: golangci-lint could not read 1 package\(s\) \(staged Go files\): the run was killed by signal 15/,
      `a death must not be silent:\n${run.out}${run.err}`,
    )
  },
)

// The shapes a walk of `git ls-files -- '*.go'` cannot tell from a package of
// this module: a dot-directory, a nested module, testdata/, and the Go package
// an npm dependency ships. golangci-lint answers each with exit code 7 — `main
// module … does not contain package` — which is not a finding and cannot be
// fixed, so a go.mod-only commit used to fail deterministically (nocx-84p7u).
const TRAPS = {
  '.internal/spikes/a/a.go': 'package a\n',
  'third_party/libghostty-vt/linkprobe/go.mod': 'module example.test/linkprobe\n\ngo 1.21\n',
  'third_party/libghostty-vt/linkprobe/linkprobe.go': 'package linkprobe\n',
  'internal/app/testdata/leaseauthority/lease.go': 'package leaseauthority\n',
  'node_modules/flatted/golang/pkg/flatted/flatted.go': 'package flatted\n',
}

test(
  'a commit changing what applies to every package lints the module, and nothing outside it',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', {
      'main.go': 'package main\n',
      'internal/one/one.go': GO_PACKAGE,
      'internal/two/two.go': GO_OTHER,
      ...TRAPS,
    })
    // go.mod and the linter's own config speak about all packages at once, and
    // neither stages a .go file: the one case where the whole module is the
    // scope, and the case that used to reach outside it.
    s.stage(a, 'go.mod', `${GO_MOD}\n// changed\n`)
    s.stage(a, '.golangci.yml', 'version: "2"\n')

    const run = await s.start(a, 'go').done
    assert.equal(run.code, 0, `the hook should pass:\n${run.out}${run.err}`)
    const argv = s.steps().filter((line) => line.includes('ARGV golangci-lint'))
    assert.equal(argv.length, 1, `expected one linter run, saw:\n${argv.join('\n')}`)
    assert.match(argv[0], /internal\/one\b/, 'a package of the module is linted')
    assert.match(argv[0], /internal\/two\b/)
    for (const trap of ['.internal/spikes', 'testdata', 'third_party', 'node_modules'])
      assert.ok(
        !argv[0].includes(trap),
        `./... does not hold ${trap}, and golangci-lint answers it with exit code 7:\n${argv[0]}`,
      )
    assert.doesNotMatch(argv[0], /\.\.\./, 'the module is listed package by package')
    assert.match(run.out, /every package of the main module/)
  },
)

test(
  'a staged Go file outside the module is reported, not handed to the linter',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', {
      'main.go': 'package main\n',
      'internal/one/one.go': GO_PACKAGE,
      ...TRAPS,
    })
    s.stage(
      a,
      'internal/app/testdata/leaseauthority/lease.go',
      'package leaseauthority\n\n// touched\n',
    )

    const run = await s.start(a, 'go').done
    assert.equal(run.code, 0, `the hook should pass:\n${run.out}${run.err}`)
    assert.equal(
      s.steps().filter((line) => line.includes('ARGV golangci-lint')).length,
      0,
      'a testdata package was handed to the linter, which answers it with exit code 7',
    )
    assert.match(run.out, /nothing to lint \(no package left or reached by the staged Go file\)/)
    assert.match(run.err, /outside the main module/, 'the dropped directory is named, not hidden')
  },
)

test(
  'a linter answering "does not contain package" is reported as unreadable, not as a finding',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', {
      'main.go': 'package main\n',
      'internal/one/one.go': GO_PACKAGE,
    })
    s.stage(a, 'internal/one/one.go', 'package one\n\n// touched\n')

    const run = await s.start(a, 'go', {
      NOCX_HOOK_TEST_LINT_FAIL: '7',
      NOCX_HOOK_TEST_LINT_SAID:
        'Error: main module (example.test/fixture) does not contain package example.test/fixture/internal/one',
    }).done

    assert.notEqual(run.code, 0, 'the commit is refused')
    assert.match(
      run.out,
      /FAIL: golangci-lint could not read 1 package\(s\) \(staged Go files\): Error: main module .* does not contain package/,
      `exit code 7 is the tool being unable to read a package, not a finding:\n${run.out}`,
    )
  },
)

test(
  'a commit with nothing staged still answers for the module, and says so',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    // `git commit --amend` on a clean tree, and `--allow-empty`: no staged path
    // for the classification to read, so every language gate stays on.
    const a = s.repo('worktree-go', {
      'main.go': 'package main\n',
      'internal/one/one.go': GO_PACKAGE,
      'internal/two/two.go': GO_OTHER,
    })

    const run = await s.start(a, 'go').done
    assert.equal(run.code, 0, `the hook should pass:\n${run.out}${run.err}`)
    const argv = s.steps().filter((line) => line.includes('ARGV golangci-lint'))
    assert.equal(argv.length, 1, `expected one linter run, saw:\n${argv.join('\n')}`)
    assert.match(argv[0], /internal\/one\b/)
    assert.match(argv[0], /internal\/two\b/)
    assert.match(run.out, /every package of the main module/)
  },
)

test(
  'deleting a Go file of a package that keeps its others lints that package',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', {
      'main.go': 'package main\n',
      'internal/one/one.go': GO_PACKAGE,
      'internal/one/more.go': 'package one\n',
      'internal/two/two.go': GO_OTHER,
    })
    s.remove(a, 'internal/one/more.go')

    const run = await s.start(a, 'go').done
    assert.equal(run.code, 0, `the hook should pass:\n${run.out}${run.err}`)
    const argv = s.steps().filter((line) => line.includes('ARGV golangci-lint'))
    assert.equal(argv.length, 1, `expected one linter run, saw:\n${argv.join('\n')}`)
    assert.match(argv[0], /internal\/one\b/, 'the package whose file went is linted')
    assert.doesNotMatch(argv[0], /internal\/two/, 'the module is not dragged in by a deletion')
    assert.match(run.out, /golangci-lint \(1 package\(s\), staged Go files\)/)
  },
)

test(
  'deleting the last Go file of a directory lints nothing, and never the module',
  { timeout: 120_000 },
  async (t) => {
    const s = stand(t)
    const a = s.repo('worktree-go', {
      'main.go': 'package main\n',
      'internal/one/one.go': GO_PACKAGE,
      'internal/two/two.go': GO_OTHER,
    })
    s.remove(a, 'internal/one/one.go')

    const run = await s.start(a, 'go').done
    assert.equal(run.code, 0, `the hook should pass:\n${run.out}${run.err}`)
    assert.equal(
      s.steps().filter((line) => line.includes('ARGV golangci-lint')).length,
      0,
      'the commit staged a Go file, so the whole-module fallback is not its case',
    )
    assert.match(run.out, /nothing to lint \(no package left or reached by the staged Go file\)/)
    assert.doesNotMatch(run.out, /internal\/two/, 'a package the commit never touched was linted')
  },
)
