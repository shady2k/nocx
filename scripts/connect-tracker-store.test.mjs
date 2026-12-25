// node --test scripts/connect-tracker-store.test.mjs
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  chmodSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { basename, join } from 'node:path'
import { execFileSync, spawnSync } from 'node:child_process'

// A clone whose remote refuses its pushes is an ordinary clone: `make connect`
// has to leave it with working hooks and a readable tracker, and say plainly
// that it cannot publish (nocx-3n1ly). And a tracker ref the remote carries but
// this clone never received must stop connect, never become an empty store
// presented as the real one — the mechanism creates that empty store when its
// own fetch misses, and it is a set-owned file, so the guard lives here.
//
// The mechanism and br are stood in for, because what is under test is this
// script's own ordering and its ref guard. The ref is real git in a real bare
// remote, the state is a real commit, and the case that matters is real too: the
// ref is advertised while its objects cannot be transferred.

const REPO = new URL('..', import.meta.url).pathname
const ISSUES = '{"id":"nocx-aaa"}\n{"id":"nocx-bbb"}\n{"id":"nocx-ccc"}\n'

const git = (cwd, ...args) =>
  execFileSync('git', args, { cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] })

function shim(bin, name, lines) {
  writeFileSync(join(bin, name), `#!/bin/sh\n${lines.join('\n')}\n`)
  chmodSync(join(bin, name), 0o755)
}

/**
 * A bare remote and a clone of it, the tracker ref carrying ISSUES.
 * `breakObjects` deletes the blob that state names, so the ref is advertised
 * and the transfer fails — the shape a fetch that "did not land" has.
 */
function fixture(t, { breakObjects = false, trackerRef = true } = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'nocx-connect-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const origin = join(dir, 'origin.git')
  git(dir, 'init', '--bare', '-q', '--initial-branch=main', origin)
  const source = join(dir, 'source')
  mkdirSync(source)
  git(source, 'init', '-q', '--initial-branch=main')
  git(source, 'config', 'user.email', 'fixture@example.invalid')
  git(source, 'config', 'user.name', 'fixture')
  mkdirSync(join(source, '.beads'))
  writeFileSync(join(source, '.beads/issues.jsonl'), ISSUES)
  git(source, 'add', '.')
  git(source, 'commit', '-q', '-m', 'tracker store: the fixture state')
  git(source, 'remote', 'add', 'origin', origin)
  git(source, 'push', '-q', 'origin', 'HEAD:refs/heads/main')
  if (trackerRef) git(source, 'push', '-q', 'origin', 'HEAD:refs/tracker/state')
  if (breakObjects) {
    // A store commit the clone does not have, whose blob the remote cannot
    // transfer: the ref is advertised, the fetch fails.
    writeFileSync(join(source, '.beads/issues.jsonl'), `${ISSUES}{"id":"nocx-ddd"}\n`)
    git(source, 'commit', '-q', '-am', 'tracker store: a state the clone has not seen')
    git(source, 'push', '-q', 'origin', 'HEAD:refs/tracker/state')
  }

  const checkout = join(dir, 'checkout')
  // --no-local: a network clone transfers only what the refs reach, so a store
  // commit the branch does not name is genuinely absent here (nocx-3n1ly).
  git(dir, 'clone', '--no-local', '-q', origin, checkout)
  if (breakObjects) {
    const blob = git(source, 'rev-parse', 'HEAD:.beads/issues.jsonl').trim()
    rmSync(join(origin, 'objects', blob.slice(0, 2), blob.slice(2)), { force: true })
  }
  git(checkout, 'config', 'user.email', 'fixture@example.invalid')
  git(checkout, 'config', 'user.name', 'fixture')
  // The script installs the mechanism and links the project's hooks out of the
  // checkout, so the checkout carries this tree's hooks and the script itself.
  cpSync(join(REPO, '.githooks'), join(checkout, '.githooks'), { recursive: true })
  mkdirSync(join(checkout, 'scripts'))
  cpSync(join(REPO, 'scripts/tracker'), join(checkout, 'scripts/tracker'), { recursive: true })
  cpSync(
    join(REPO, 'scripts/connect-tracker-store.sh'),
    join(checkout, 'scripts/connect-tracker-store.sh'),
  )

  const state = join(dir, 'state')
  const bin = join(dir, 'bin')
  mkdirSync(state)
  mkdirSync(bin)
  const marker = join(dir, 'mechanism-calls')
  const store = join(state, 'nocx', 'tracker')
  shim(bin, 'node', [
    'case "$1" in',
    '  -e) exec "$REAL_NODE" "$@" ;;',
    'esac',
    'printf "%s\\n" "$2" >> "$MARKER"',
    'case "$2" in',
    '  connect)',
    '    [ "${FAKE_EMPTY_STORE:-0}" = 1 ] || { mkdir -p "$STORE_DIR/.beads"; printf "{\\"id\\":\\"nocx-aaa\\"}\\n{\\"id\\":\\"nocx-bbb\\"}\\n{\\"id\\":\\"nocx-ccc\\"}\\n" > "$STORE_DIR/.beads/issues.jsonl"; }',
    '    [ -z "$FAKE_CONNECT_TEXT" ] || printf "%s\\n" "$FAKE_CONNECT_TEXT"',
    '    exit "${FAKE_CONNECT_EXIT:-0}" ;;',
    '  pointer-install) printf "pointer-install %s\\n" "$PWD" >> "$MARKER" ;;',
    `  status) printf '%s' '{"store":"${store}"}' ;;`,
    '  publish)',
    '    [ -z "$FAKE_PUBLISH_TEXT" ] || printf "%s\\n" "$FAKE_PUBLISH_TEXT" >&2',
    '    exit "${FAKE_PUBLISH_EXIT:-0}" ;;',
    '  *) exit 0 ;;',
    'esac',
  ])
  // The tracker's own command: this script asks where the checkout's export is
  // and whether it is in step, and nothing else.
  shim(bin, 'br', [
    'case "$1" in',
    '  where) printf \'%s\' "{\\"jsonl_path\\":\\"$EXPORT\\",\\"path\\":\\"$STORE_SPEC\\"}" ;;',
    '  count) if [ -n "$COUNT_FILE" ] && [ -f "$COUNT_FILE" ]; then cat "$COUNT_FILE"; else printf \'{"count":%s}\' "${FAKE_COUNT:-3}"; fi ;;',
    '  sync) case "${2:-}" in --import-only) [ -n "$COUNT_FILE" ] && printf \'{"count":3}\' > "$COUNT_FILE" ;; esac; echo "tracker: in step" ;;',
    'esac',
  ])

  const run = (env = {}, cwd = checkout) => {
    rmSync(marker, { force: true })
    const result = spawnSync('bash', [join(cwd, 'scripts/connect-tracker-store.sh')], {
      cwd,
      encoding: 'utf8',
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        XDG_STATE_HOME: state,
        HOME: dir,
        REAL_NODE: process.execPath,
        MARKER: marker,
        STORE_DIR: store,
        EXPORT: join(store, '.beads', 'issues.jsonl'),
        STORE_SPEC: join(store, '.beads'),
        NOCX_TRACKER_MACHINE: 'fixture',
        ...env,
      },
    })
    return { ...result, said: `${result.stdout}${result.stderr}`, marker }
  }
  // The script keys the hooks folder by the checkout path, with git's own hash.
  const checkoutKey = execFileSync('git', ['hash-object', '--stdin'], {
    cwd: checkout,
    input: checkout,
    encoding: 'utf8',
  }).trim()
  const hooksRoot = join(state, basename(checkout), 'hooks')
  const hooks = join(hooksRoot, checkoutKey)
  return { dir, origin, checkout, state, store, hooksRoot, hooks, run }
}

const HOOKS = ['pre-commit', 'pre-merge-commit', 'pre-push']

test('a refused push leaves the hooks linked and says the clone cannot publish', (t) => {
  const f = fixture(t)
  const result = f.run({
    FAKE_PUBLISH_EXIT: '1',
    FAKE_PUBLISH_TEXT: 'remote: No anonymous write access.\nfatal: Authentication failed',
  })
  assert.equal(result.status, 0, result.said)
  assert.match(result.said, /cannot publish tracker state/)
  assert.match(result.said, /No anonymous write access/)
  for (const hook of HOOKS) assert.ok(existsSync(join(f.hooks, hook)), `${hook} is not linked`)
})

test('a tracker ref that did not arrive stops connect before any store exists', (t) => {
  const f = fixture(t, { breakObjects: true })
  const result = f.run()
  assert.notEqual(result.status, 0, result.said)
  assert.match(result.said, /refs\/tracker\/state/)
  // The mechanism would answer a fetch that missed by creating an empty store,
  // so it must not be asked at all.
  assert.equal(existsSync(result.marker), false, 'the mechanism ran and could make an empty store')
  assert.equal(existsSync(f.store), false, 'an empty store was created')
})

// The mechanism creates a store from the fetched ref and initializes an empty
// database; it imports only a store that already existed. The checkout's own
// import runs after this script, so a fresh store reads as empty when the count
// is first asked. Refusing there would reject every first connect as the empty
// store a missed fetch left behind, so the store's own state is imported before
// the count is read as that defect.
test('a fresh store is imported before its item count is read', (t) => {
  const f = fixture(t)
  const countFile = join(f.dir, 'count.json')
  writeFileSync(countFile, '{"count":0}')
  const result = f.run({ COUNT_FILE: countFile })
  assert.equal(result.status, 0, result.said)
  assert.equal(readFileSync(countFile, 'utf8'), '{"count":3}')
})

test('a remote with no tracker ref is a first connect, not a failure', (t) => {
  const f = fixture(t, { trackerRef: false })
  const result = f.run()
  assert.equal(result.status, 0, result.said)
  assert.match(result.said, /no refs\/tracker\/state yet/)
  for (const hook of HOOKS) assert.ok(existsSync(join(f.hooks, hook)), `${hook} is not linked`)
})

test('a store that holds no items although the ref carries them is refused by name', (t) => {
  const f = fixture(t)
  const result = f.run({ FAKE_EMPTY_STORE: '1', FAKE_COUNT: '0' })
  assert.notEqual(result.status, 0, result.said)
  assert.match(result.said, /3 issues/)
  assert.match(result.said, /refs\/tracker\/state/)
})

// The measured shape on a clone with no write access: the mechanism's own
// connect stops at the push it cannot make, before it points the checkout at
// the store. The project script has to finish that, not inherit the failure.
test('a connect that stopped at its push still leaves a connected clone', (t) => {
  const f = fixture(t)
  const result = f.run({
    FAKE_CONNECT_EXIT: '1',
    FAKE_CONNECT_TEXT: 'tracker-sync: the push failed: remote: No anonymous write access.',
    FAKE_PUBLISH_EXIT: '1',
    FAKE_PUBLISH_TEXT: 'remote: No anonymous write access.\nfatal: Authentication failed',
  })
  assert.equal(result.status, 0, result.said)
  assert.match(result.said, /connect stopped at its push/)
  assert.match(result.said, /cannot publish tracker state/)
  // The pointer was installed from the store, which is where the recipe keeps it.
  assert.match(readFileSync(result.marker, 'utf8'), new RegExp(`pointer-install ${f.store}`))
  // The record hooks are the mechanism's and follow its push, so the clone reports that its revisions are not recorded yet.
  assert.match(result.said, /could not install its record hooks/)
  for (const hook of HOOKS) assert.ok(existsSync(join(f.hooks, hook)), `${hook} is not linked`)
})

test('a publish that failed for any other reason is still a failed connect', (t) => {
  const f = fixture(t)
  const result = f.run({
    FAKE_PUBLISH_EXIT: '4',
    FAKE_PUBLISH_TEXT: 'tracker-sync: the remote is unreachable',
  })
  assert.notEqual(result.status, 0, result.said)
  assert.match(result.said, /unreachable/)
})

function brokenSymlinksUnder(root) {
  const broken = []
  if (!existsSync(root)) return broken
  const walk = (dir) => {
    for (const entry of readdirSync(dir)) {
      const full = join(dir, entry)
      const st = lstatSync(full)
      if (st.isSymbolicLink()) {
        if (!existsSync(full)) broken.push(full)
      } else if (st.isDirectory()) {
        walk(full)
      }
    }
  }
  walk(root)
  return broken
}

test('removing a connected worktree leaves zero broken links and commits from the main checkout still run the gate', (t) => {
  const f = fixture(t)
  const wt = join(f.dir, 'ephemeral-wt')
  git(f.checkout, 'worktree', 'add', '-q', '-b', 'tmp-branch', wt, 'HEAD')
  cpSync(join(f.checkout, '.githooks'), join(wt, '.githooks'), { recursive: true })
  mkdirSync(join(wt, 'scripts'), { recursive: true })
  cpSync(join(f.checkout, 'scripts/tracker'), join(wt, 'scripts/tracker'), { recursive: true })
  cpSync(
    join(f.checkout, 'scripts/connect-tracker-store.sh'),
    join(wt, 'scripts/connect-tracker-store.sh'),
  )

  const wtConnect = f.run({}, wt)
  assert.equal(wtConnect.status, 0, wtConnect.said)
  const wtHooksPath = git(wt, 'config', '--get', 'core.hooksPath').trim()
  assert.ok(existsSync(wtHooksPath), 'worktree hooksPath should exist')
  for (const hook of HOOKS) {
    assert.equal(
      lstatSync(join(wtHooksPath, hook)).isSymbolicLink(),
      false,
      `${hook} must not be a symlink to a disposable worktree`,
    )
  }

  // Remove the worktree completely.
  git(f.checkout, 'worktree', 'remove', '--force', wt)
  rmSync(wt, { recursive: true, force: true })
  assert.deepEqual(brokenSymlinksUnder(f.hooksRoot), [])

  // Replace main checkout's pre-commit with a sentinel gate that rejects commits.
  writeFileSync(
    join(f.checkout, '.githooks/pre-commit'),
    '#!/bin/sh\necho "sentinel-gate-ran" >&2\nexit 1\n',
  )
  chmodSync(join(f.checkout, '.githooks/pre-commit'), 0o755)

  // Even if main checkout points at the removed worktree's hooks directory, the
  // gate must still run rather than passing silently.
  git(f.checkout, 'config', 'core.hooksPath', wtHooksPath)
  writeFileSync(join(f.checkout, 'probe.txt'), 'hello\n')
  git(f.checkout, 'add', 'probe.txt')
  const commit = spawnSync('git', ['commit', '-m', 'probe commit'], {
    cwd: f.checkout,
    encoding: 'utf8',
  })
  assert.notEqual(commit.status, 0, 'commit must not bypass the gate silently')
  assert.match(`${commit.stdout}${commit.stderr}`, /sentinel-gate-ran/)
})

test('a missing hook target fails loudly instead of passing silently', (t) => {
  const f = fixture(t)
  const res = f.run()
  assert.equal(res.status, 0, res.said)

  // Remove the checkout's pre-commit target.
  rmSync(join(f.checkout, '.githooks/pre-commit'))
  writeFileSync(join(f.checkout, 'probe.txt'), 'hello\n')
  git(f.checkout, 'add', 'probe.txt')
  const commit = spawnSync('git', ['commit', '-m', 'probe commit'], {
    cwd: f.checkout,
    encoding: 'utf8',
  })
  assert.notEqual(commit.status, 0, 'commit with missing hook target must fail loudly')
  const out = `${commit.stdout}${commit.stderr}`
  assert.match(out, /\.githooks\/pre-commit/)
  assert.match(out, /make connect/)

  // Also when invoked outside any git working tree after the fallback checkout is gone.
  const outsideDir = mkdtempSync(join(tmpdir(), 'nocx-outside-'))
  t.after(() => rmSync(outsideDir, { recursive: true, force: true }))
  const outside = spawnSync(join(f.hooks, 'pre-commit'), [], {
    cwd: outsideDir,
    encoding: 'utf8',
  })
  assert.notEqual(
    outside.status,
    0,
    'hook invoked outside a worktree with missing fallback must fail',
  )
  assert.match(`${outside.stdout}${outside.stderr}`, /\.githooks\/pre-commit/)
})

test('rerun repairs legacy and dangling symlinks across every directory under hooks root', (t) => {
  const f = fixture(t)
  // Seed legacy top-level dangling symlinks and multiple stale worktree dirs
  // (both hash-named and non-hash-named), plus a custom non-managed hook.
  mkdirSync(f.hooksRoot, { recursive: true })
  for (const h of [...HOOKS, 'commit-msg']) {
    symlinkSync(`/nonexistent/legacy-wt/.githooks/${h}`, join(f.hooksRoot, h))
  }
  const staleHashDir = join(f.hooksRoot, '01834f5e65d95099af6b04f656b6395294dd05e3')
  const staleNamedDir = join(f.hooksRoot, 'alx-3891.NFgPGQ')
  const customDir = join(f.hooksRoot, 'custom-hooks-dir')
  for (const dir of [staleHashDir, staleNamedDir]) {
    mkdirSync(dir, { recursive: true })
    for (const h of [...HOOKS, 'commit-msg']) {
      symlinkSync(`/nonexistent/removed-wt/.githooks/${h}`, join(dir, h))
    }
  }
  mkdirSync(customDir, { recursive: true })
  writeFileSync(join(customDir, 'pre-commit'), '#!/bin/sh\necho custom-hook\n')
  chmodSync(join(customDir, 'pre-commit'), 0o755)

  const res = f.run()
  assert.equal(res.status, 0, res.said)

  // Zero broken symlinks anywhere under hooksRoot.
  assert.deepEqual(brokenSymlinksUnder(f.hooksRoot), [])

  // core.hooksPath points to a live directory with executable hooks.
  const hooksPath = git(f.checkout, 'config', '--get', 'core.hooksPath').trim()
  assert.equal(hooksPath, f.hooks)
  for (const dir of [f.hooksRoot, f.hooks, staleHashDir, staleNamedDir]) {
    for (const h of HOOKS) {
      const p = join(dir, h)
      assert.ok(existsSync(p), `${p} should exist after repair`)
      assert.equal(lstatSync(p).isSymbolicLink(), false, `${p} should be a wrapper, not a symlink`)
    }
    assert.equal(
      existsSync(join(dir, 'commit-msg')),
      false,
      `retired commit-msg in ${dir} should be removed`,
    )
    assert.equal(
      (() => {
        try {
          lstatSync(join(dir, 'commit-msg'))
          return true
        } catch {
          return false
        }
      })(),
      false,
      `retired commit-msg symlink in ${dir} should not remain`,
    )
  }

  // Custom non-managed hook in another directory must be preserved.
  assert.equal(readFileSync(join(customDir, 'pre-commit'), 'utf8'), '#!/bin/sh\necho custom-hook\n')
})

test('connect is idempotent on managed wrappers and still refuses custom hooks in the active directory', (t) => {
  const f = fixture(t)
  assert.equal(f.run().status, 0)
  // Second run must succeed cleanly over our own managed wrappers.
  const second = f.run()
  assert.equal(second.status, 0, second.said)

  // A user-authored regular hook without our marker must still be refused.
  writeFileSync(join(f.hooks, 'pre-commit'), '#!/bin/sh\necho hand-written\n')
  chmodSync(join(f.hooks, 'pre-commit'), 0o755)
  const third = f.run()
  assert.notEqual(third.status, 0, 'connect must refuse to overwrite an unmanaged hook')
  assert.match(third.said, /refusing to replace existing hook/)
})

test('connect refuses to overwrite user symlinks in the active directory and preserves them in sibling directories', (t) => {
  const f = fixture(t)
  mkdirSync(f.hooks, { recursive: true })

  // Live user symlink in active directory must be refused and left intact.
  const userScript = join(f.dir, 'user-pre-commit.sh')
  writeFileSync(userScript, '#!/bin/sh\necho user-check\n')
  chmodSync(userScript, 0o755)
  symlinkSync(userScript, join(f.hooks, 'pre-commit'))
  const liveRes = f.run()
  assert.notEqual(liveRes.status, 0, 'connect must refuse to replace a live user symlink')
  assert.match(liveRes.said, /refusing to replace existing hook/)
  assert.equal(lstatSync(join(f.hooks, 'pre-commit')).isSymbolicLink(), true)
  assert.equal(readlinkSync(join(f.hooks, 'pre-commit')), userScript)

  // Temporarily broken user symlink in active directory must also be refused and left intact.
  rmSync(join(f.hooks, 'pre-commit'))
  const offlinePush = '/nonexistent/offline-mount/user-pre-push'
  symlinkSync(offlinePush, join(f.hooks, 'pre-push'))
  const brokenRes = f.run()
  assert.notEqual(brokenRes.status, 0, 'connect must refuse to replace a broken user symlink')
  assert.match(brokenRes.said, /refusing to replace existing hook/)
  assert.equal(lstatSync(join(f.hooks, 'pre-push')).isSymbolicLink(), true)
  assert.equal(readlinkSync(join(f.hooks, 'pre-push')), offlinePush)

  // Clear the blocking user symlink; keep a broken user commit-msg symlink in active dir
  // plus both live and temporarily broken user symlinks in a sibling dir.
  rmSync(join(f.hooks, 'pre-push'))
  const offlineActiveCommitMsg = '/nonexistent/offline-mount/active-commit-msg'
  symlinkSync(offlineActiveCommitMsg, join(f.hooks, 'commit-msg'))

  const siblingDir = join(f.hooksRoot, 'user-sibling-dir')
  mkdirSync(siblingDir, { recursive: true })
  const siblingTargets = {
    'pre-commit': userScript,
    'pre-merge-commit': '/nonexistent/offline-mount/user-pre-merge',
    'pre-push': '/nonexistent/offline-mount/user-pre-push',
    'commit-msg': '/nonexistent/offline-mount/user-commit-msg',
  }
  for (const [hook, target] of Object.entries(siblingTargets)) {
    symlinkSync(target, join(siblingDir, hook))
  }

  // A legacy nocx symlink in the active directory must still migrate cleanly.
  symlinkSync('/nonexistent/old-wt/.githooks/pre-commit', join(f.hooks, 'pre-commit'))

  const okRes = f.run()
  assert.equal(okRes.status, 0, okRes.said)
  assert.equal(
    lstatSync(join(f.hooks, 'pre-commit')).isSymbolicLink(),
    false,
    'legacy nocx symlink in active directory should migrate to a wrapper',
  )
  assert.equal(lstatSync(join(f.hooks, 'commit-msg')).isSymbolicLink(), true)
  assert.equal(readlinkSync(join(f.hooks, 'commit-msg')), offlineActiveCommitMsg)

  for (const [hook, target] of Object.entries(siblingTargets)) {
    const p = join(siblingDir, hook)
    assert.equal(
      lstatSync(p).isSymbolicLink(),
      true,
      `user symlink ${hook} in sibling dir must not be replaced or deleted`,
    )
    assert.equal(readlinkSync(p), target)
  }
})

test('pre-push wrapper forwards stdin ref updates untouched', (t) => {
  const f = fixture(t)
  assert.equal(f.run().status, 0)
  const captured = join(f.dir, 'pre-push-stdin.txt')
  writeFileSync(
    join(f.checkout, '.githooks/pre-push'),
    `#!/bin/sh\ncat > ${JSON.stringify(captured)}\n`,
  )
  chmodSync(join(f.checkout, '.githooks/pre-push'), 0o755)

  const payload =
    'refs/heads/main 1111111111111111111111111111111111111111 refs/heads/main 2222222222222222222222222222222222222222\n'
  const res = spawnSync(join(f.hooks, 'pre-push'), ['origin', f.origin], {
    cwd: f.checkout,
    input: payload,
    encoding: 'utf8',
  })
  assert.equal(res.status, 0, `${res.stdout}${res.stderr}`)
  assert.equal(readFileSync(captured, 'utf8'), payload)
})
