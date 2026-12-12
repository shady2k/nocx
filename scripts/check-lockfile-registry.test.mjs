// node --test scripts/check-lockfile-registry.test.mjs
//
// The gate answers one question on a runner: can npm fetch what this lockfile
// names? ALX-3842 is the measurement behind it — a lockfile resolved against the
// private Nexus made `ci-pipeline` fail in 1.4 minutes while eight `ci-e2e` legs
// ran on for 21–27 minutes each. So the tests below check both directions: a
// public lockfile passes (a gate that refuses everything is not a gate), and the
// private host is refused however it is spelled — which is the whole rule, not a
// list of blessed sources (ALX-3859: `PUBLIC_HOSTS` refused a public
// `registry.yarnpkg.com` tarball, and a regex over the raw text passed a Nexus
// written with escaped slashes).
import test from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

import {
  checkLockfiles,
  hostOf,
  isPrivateHost,
  lockfileProblems,
  lockfileUrls,
  reResolveCommand,
  report,
} from './check-lockfile-registry.mjs'

const ROOT = join(dirname(fileURLToPath(import.meta.url)), '..')
const SCRIPT = join(ROOT, 'scripts/check-lockfile-registry.mjs')

const lockfile = (...resolved) =>
  JSON.stringify(
    {
      lockfileVersion: 3,
      packages: Object.fromEntries(
        resolved.map((url, index) => [
          `node_modules/pkg-${index}`,
          { version: '1.0.0', resolved: url, integrity: 'sha512-x' },
        ]),
      ),
    },
    null,
    2,
  )

const PUBLIC = lockfile('https://registry.npmjs.org/@types/node/-/node-24.0.0.tgz')

/** A checkout holding the two lockfiles `npm ci` installs from. */
const checkout = (files = {}) => {
  const root = mkdtempSync(join(tmpdir(), 'lockfile-gate-'))
  const all = {
    'package-lock.json': PUBLIC,
    'frontend/package-lock.json': PUBLIC,
    ...files,
  }
  for (const [name, text] of Object.entries(all)) {
    mkdirSync(dirname(join(root, name)), { recursive: true })
    writeFileSync(join(root, name), text)
  }
  return root
}

const cli = (root, ...args) =>
  spawnSync(process.execPath, [SCRIPT, ...args], { cwd: root, encoding: 'utf8' })

test('a public lockfile passes, whichever public source it names', () => {
  for (const url of [
    'https://registry.npmjs.org/@types/node/-/node-24.0.0.tgz',
    'https://registry.yarnpkg.com/typescript/-/typescript-5.9.0.tgz',
    'https://codeload.github.com/shady2k/nocx/tar.gz/abc123',
    'https://github.com/shady2k/something/archive/abc123.tar.gz',
    'https://npm-mirror.example.com/@types/node/-/node-24.0.0.tgz',
  ]) {
    assert.deepEqual(lockfileProblems(lockfile(url)), [], url)
  }
})

test('the private host and its subdomains are refused, wherever they sit', () => {
  for (const url of [
    'https://inside.shady2k.ru/repository/npm/pkg/-/pkg-1.0.0.tgz',
    'https://artifacts.inside.shady2k.ru/repository/npm/pkg/-/pkg-1.0.0.tgz',
    'https://nexus.inside.shady2k.ru/pkg/-/pkg-1.0.0.tgz',
    'https://a.b.inside.shady2k.ru/pkg/-/pkg-1.0.0.tgz',
  ]) {
    const problems = lockfileProblems(lockfile(url))
    assert.equal(problems.length, 1, url)
    assert.match(problems[0].reason, /a GitHub runner cannot reach/)
  }
})

test('a private host outside `resolved` is refused too', () => {
  const text = JSON.stringify({
    lockfileVersion: 1,
    dependencies: {
      pkg: {
        version: '1.0.0',
        from: 'npm install pkg@https://nexus.inside.shady2k.ru/pkg/-/pkg-1.0.0.tgz',
        _resolved: 'https://artifacts.inside.shady2k.ru/pkg/-/pkg-1.0.0.tgz',
      },
    },
  })
  const problems = lockfileProblems(text)
  assert.equal(problems.length, 2)
  for (const problem of problems) assert.match(problem.url, /inside\.shady2k\.ru/)
})

test('the same address spelled with escaped slashes is refused the same', () => {
  const plain = lockfile('https://nexus.inside.shady2k.ru/pkg/-/pkg-1.0.0.tgz')
  // The spelling a tool emits when it escapes every slash: valid JSON, and the
  // same address once decoded. A regex over the source text read it differently.
  const escaped =
    '{"lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"1.0.0",' +
    '"resolved":"https:\\/\\/nexus.inside.shady2k.ru\\/pkg\\/-\\/pkg-1.0.0.tgz"}}}'
  assert.notEqual(plain, escaped)
  assert.deepEqual(lockfileProblems(escaped), lockfileProblems(plain))
  assert.equal(lockfileProblems(escaped).length, 1)
})

test('the domain is matched whole: a lookalike host is not the private one', () => {
  for (const host of ['inside.shady2k.ru', 'artifacts.inside.shady2k.ru', 'INSIDE.Shady2k.RU.']) {
    assert.equal(isPrivateHost(host), true, host)
  }
  for (const host of [
    'registry.npmjs.org',
    'shady2k.ru',
    'notinside.shady2k.ru',
    'inside.shady2k.ru.example.com',
    'example.com',
  ]) {
    assert.equal(isPrivateHost(host), false, host)
  }
})

test('URLs are read from every string field, decoded, once each', () => {
  const text = lockfile(
    'https://registry.npmjs.org/a/-/a-1.0.0.tgz',
    'https://registry.npmjs.org/a/-/a-1.0.0.tgz',
  )
  assert.deepEqual(lockfileUrls(JSON.parse(text)), ['https://registry.npmjs.org/a/-/a-1.0.0.tgz'])
  assert.equal(hostOf('https://registry.npmjs.org/a/-/a-1.0.0.tgz'), 'registry.npmjs.org')
  assert.equal(hostOf('not a url'), '')
})

test('a lockfile that is not JSON is a finding, not a pass', () => {
  const problems = lockfileProblems('{"packages": {"x": ')
  assert.equal(problems.length, 1)
  assert.match(problems[0].reason, /not valid JSON/)
})

test('a missing lockfile is a finding, not a pass', () => {
  const failures = checkLockfiles('/nonexistent-nocx-root')
  assert.ok(failures.length > 0)
  assert.match(failures[0].reason, /missing/)
})

test('the report names the file, the URL and the command that re-resolves it', () => {
  assert.equal(report([]), null)
  const text = report([
    { file: 'package-lock.json', url: 'https://nexus.inside.shady2k.ru/a.tgz', reason: 'x' },
    {
      file: 'frontend/package-lock.json',
      url: 'https://nexus.inside.shady2k.ru/b.tgz',
      reason: 'y',
    },
  ])
  assert.match(text, /package-lock\.json: https:\/\/nexus\.inside\.shady2k\.ru\/a\.tgz/)
  assert.match(text, /rm -rf node_modules package-lock\.json/)
  assert.match(text, /npm install --package-lock-only --registry=https:\/\/registry\.npmjs\.org/)
  assert.match(text, /\(cd frontend && rm -rf node_modules package-lock\.json/)
  assert.match(
    text,
    /node_modules\/\.package-lock\.json/,
    'the report must say why removing node_modules alone is not enough',
  )
  assert.match(text, /Read the diff before committing/)
})

test('the re-resolve command names the lockfile’s own directory', () => {
  assert.equal(
    reResolveCommand('package-lock.json'),
    'rm -rf node_modules package-lock.json && npm install --package-lock-only ' +
      '--registry=https://registry.npmjs.org',
  )
  assert.equal(
    reResolveCommand('frontend/package-lock.json'),
    '(cd frontend && rm -rf node_modules package-lock.json && npm install ' +
      '--package-lock-only --registry=https://registry.npmjs.org)',
  )
})

test('the CLI refuses the private host, in either slash spelling, and passes public', () => {
  const clean = cli(checkout())
  assert.equal(clean.status, 0, clean.stderr)
  assert.match(clean.stdout, /resolve from public sources/)

  const plain = checkout({ 'package-lock.json': lockfile('https://nexus.inside.shady2k.ru/p.tgz') })
  const refused = cli(plain)
  assert.equal(refused.status, 1)
  assert.match(refused.stderr, /nexus\.inside\.shady2k\.ru/)
  assert.match(refused.stderr, /registry\.npmjs\.org/)

  const escaped = checkout({
    'frontend/package-lock.json':
      '{"lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"1.0.0",' +
      '"resolved":"https:\\/\\/nexus.inside.shady2k.ru\\/p.tgz"}}}',
  })
  const alsoRefused = cli(escaped)
  assert.equal(alsoRefused.status, 1)
  assert.match(alsoRefused.stderr, /frontend\/package-lock\.json.*nexus\.inside\.shady2k\.ru/)
  assert.match(alsoRefused.stderr, /\(cd frontend && rm -rf node_modules package-lock\.json/)
})

test('the CLI refuses an argument it does not own', () => {
  const result = cli(checkout(), '--index')
  assert.equal(result.status, 2)
  assert.match(result.stderr, /unknown argument: --index/)
})

// ONE OWNER, and the merge on PR #1118 is why this exists (ALX-3878): the
// branch's `invariants/check.mjs` had grown its own lockfile rule with a
// one-host allowlist, and after `main` brought this script the two ran side by
// side and disagreed — a public `registry.yarnpkg.com` tarball passed here and
// was refused there, with the repair that `ALX-3867` removed. The duplicate was
// deleted; this keeps it deleted, because two rules for one question agree
// everywhere anyone looks and disagree where nobody does.
test('no second copy of the rule lives in invariants/', () => {
  const source = readFileSync(join(ROOT, 'invariants/check.mjs'), 'utf8')
  assert.doesNotMatch(
    source,
    /package-lock\.json/,
    "invariants/check.mjs reads lockfiles again: this script is the rule's only owner",
  )
})
