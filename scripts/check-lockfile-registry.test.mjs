// node --test scripts/check-lockfile-registry.test.mjs
//
// The gate answers one question on a runner: can npm fetch every tarball this
// lockfile names? ALX-3842 is the measurement behind it — a lockfile resolved
// against the private Nexus made `ci-pipeline` fail in 1.4 minutes while eight
// `ci-e2e` legs ran on for 21–27 minutes each. So the tests below check both
// directions: a public lockfile passes (a gate that refuses everything is not a
// gate), and each shape that is unreachable from a runner is refused by name.
import test from 'node:test'
import assert from 'node:assert/strict'

import {
  checkLockfiles,
  hostOf,
  httpUrls,
  isPrivateHost,
  lockfileProblems,
  report,
  resolvedUrls,
} from './check-lockfile-registry.mjs'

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

test('a lockfile from the public registry passes', () => {
  const text = lockfile(
    'https://registry.npmjs.org/@types/node/-/node-24.0.0.tgz',
    'https://registry.npmjs.org/typescript/-/typescript-5.9.0.tgz',
  )
  assert.deepEqual(lockfileProblems(text), [])
})

test('the private Nexus is refused, wherever in the file it sits', () => {
  const text = lockfile(
    'https://artifacts.inside.shady2k.ru/repository/npm/@types/node/-/node-24.0.0.tgz',
  )
  const problems = lockfileProblems(text)
  assert.equal(problems.length, 1)
  assert.match(problems[0].reason, /artifacts\.inside\.shady2k\.ru/)
})

test('a private host outside `resolved` is refused too', () => {
  const text = JSON.stringify({
    lockfileVersion: 1,
    dependencies: { pkg: { version: '1.0.0', from: 'npm install pkg@http://nexus.lan/pkg' } },
  })
  const problems = lockfileProblems(text)
  assert.equal(problems.length, 1)
  assert.match(problems[0].reason, /nexus\.lan/)
})

test('a lockfile pointed at a mirror is refused, because a runner cannot see it', () => {
  const problems = lockfileProblems(
    lockfile('https://npm-mirror.example.com/@types/node/-/node-24.0.0.tgz'),
  )
  assert.equal(problems.length, 1)
  assert.match(problems[0].reason, /not a public source/)
})

test('a repository dependency passes: npm resolves those to git hosts', () => {
  for (const url of [
    'https://codeload.github.com/shady2k/nocx/tar.gz/abc123',
    'https://github.com/shady2k/something/archive/abc123.tar.gz',
  ]) {
    assert.deepEqual(lockfileProblems(lockfile(url)), [], url)
  }
})

test('the private-address predicate covers the shapes a workstation produces', () => {
  for (const host of [
    'localhost',
    '127.0.0.1',
    '10.1.2.3',
    '192.168.1.10',
    '172.20.0.1',
    '169.254.1.1',
    'nexus.internal',
    'npm.corp',
    'registry.local',
    'artifacts.inside.shady2k.ru',
    'shady2k.ru',
    '[::1]',
  ]) {
    assert.equal(isPrivateHost(host), true, host)
  }
  for (const host of ['registry.npmjs.org', 'github.com', 'codeload.github.com']) {
    assert.equal(isPrivateHost(host), false, host)
  }
})

test('URLs are read from both the resolved fields and the raw text', () => {
  const text = lockfile('https://registry.npmjs.org/a/-/a-1.0.0.tgz')
  assert.deepEqual(resolvedUrls(text), ['https://registry.npmjs.org/a/-/a-1.0.0.tgz'])
  assert.equal(hostOf('https://registry.npmjs.org/a/-/a-1.0.0.tgz'), 'registry.npmjs.org')
  assert.equal(hostOf('not a url'), '')
  assert.ok(httpUrls(text).length >= 1)
})

test('a missing lockfile is a finding, not a pass', () => {
  const failures = checkLockfiles('/nonexistent-nocx-root')
  assert.ok(failures.length > 0)
  assert.match(failures[0].reason, /missing/)
})

test('the report names the file, the URL and the fix', () => {
  assert.equal(report([]), null)
  const text = report([{ file: 'package-lock.json', url: 'https://nexus.lan/a.tgz', reason: 'x' }])
  assert.match(text, /package-lock\.json: https:\/\/nexus\.lan\/a\.tgz/)
  assert.match(text, /registry\.npmjs\.org/)
})
