import test from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import process from 'node:process'
import { URL, fileURLToPath } from 'node:url'

const check = fileURLToPath(new URL('check.mjs', import.meta.url))
const source = 'internal/assistant/effect.go'
const refusal = `package assistant
func decide(inv Invocation) Decision {
  if inv.Disqualified {
    return EffectDenial{Decision: content.DecisionRefuse}
  }
  return policy.ExplainInvocation(effect, inv)
}
`
const sharedPolicy = `package assistant
func decide(inv Invocation) Decision {
  return policy.ExplainInvocation(effect, inv)
}
`

test('positive and negative ast-grep fixtures match their expected verdicts', () => {
  const result = spawnSync(process.execPath, [check, '--fixtures'], { encoding: 'utf8' })
  assert.equal(result.status, 0, result.stderr)
  assert.equal(result.stdout + result.stderr, '')
})

test('the local check reads the proposed commit and CI reads the candidate tree', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'nocx-invariant-fixture-'))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  const git = (...args) => execFileSync('git', args, { cwd })
  const run = (...args) => spawnSync(process.execPath, [check, ...args], { encoding: 'utf8', cwd })
  git('init', '--quiet')
  mkdirSync(join(cwd, 'internal/assistant'), { recursive: true })
  writeFileSync(join(cwd, source), refusal)
  git('add', '--', source)
  writeFileSync(join(cwd, source), sharedPolicy)

  const staged = run('--staged')
  assert.notEqual(staged.status, 0)
  assert.match(staged.stderr, /panel-policy-before-refusal/)
  assert.match(staged.stderr, /return the verdict from ExplainInvocation/)

  const working = run()
  assert.equal(working.status, 0, working.stderr)
  assert.equal(working.stdout + working.stderr, '')

  writeFileSync(join(cwd, source), refusal)
  const candidate = run()
  assert.notEqual(candidate.status, 0)
  assert.match(candidate.stderr, /panel-policy-before-refusal/)
})

const internalRegistry = 'https://artifacts.inside.shady2k.ru/repository/npm/'
const publicRegistry = 'https://registry.npmjs.org/'
const lockWith = (registry) => `{
  "name": "fixture",
  "lockfileVersion": 3,
  "packages": {
    "node_modules/detect-libc": {
      "version": "2.1.2",
      "resolved": "${registry}detect-libc/-/detect-libc-2.1.2.tgz",
      "integrity": "sha512-0ZtX9WZt3R2k8o0m0v6Qb0l1q1C1b0u0k0y0f0X0a0W0c0d0e0f0g0h0i0j0k0l0m0n0o0p0q0r0s0t0u0v0w0x0y0z0A0B0C0D0E0F0G0H0I0J0K0L0M0N0O0P0Q0R0S0T0U0V0W0X0Y0Z0a0b0c0d0e0f0g0h0i0j0k0l0m0n0o0p0q0r0s0t0u0v0w0x0y0z0=="
    }
  }
}
`

// A lock file is not source the analyzer can speak about, so the fixture repo
// carries a clean assistant package as well: without it a broken lock check
// would still fail on the missing scan path and the negative case below would
// pass for the wrong reason.
function lockRepo(t, registry) {
  const cwd = mkdtempSync(join(tmpdir(), 'nocx-invariant-lock-'))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  const git = (...args) => execFileSync('git', args, { cwd })
  const run = (...args) => spawnSync(process.execPath, [check, ...args], { encoding: 'utf8', cwd })
  git('init', '--quiet')
  mkdirSync(join(cwd, 'internal/assistant'), { recursive: true })
  writeFileSync(join(cwd, source), sharedPolicy)
  writeFileSync(join(cwd, 'package-lock.json'), lockWith(registry))
  return { cwd, git, run }
}

test('a lock file may only resolve packages from the public registry', (t) => {
  const { git, run } = lockRepo(t, publicRegistry)
  git('add', '--', source, 'package-lock.json')
  for (const args of [[], ['--staged']]) {
    const result = run(...args)
    assert.equal(result.status, 0, result.stderr)
    assert.equal(result.stdout + result.stderr, '')
  }
})

test('a lock file resolving through an internal registry refuses with the repair', (t) => {
  const { git, run } = lockRepo(t, internalRegistry)
  git('add', '--', source, 'package-lock.json')

  for (const args of [[], ['--staged']]) {
    const result = run(...args)
    assert.notEqual(result.status, 0, 'the internal registry went unnoticed')
    assert.match(result.stderr, /artifacts\.inside\.shady2k\.ru/)
    assert.match(result.stderr, /https:\/\/registry\.npmjs\.org\/<path>/)
    assert.match(result.stderr, /ENOTFOUND/)
    assert.match(result.stderr, /integrity/)
  }
})

test('a frontend lock file is judged by the same rule', (t) => {
  const { cwd, git, run } = lockRepo(t, publicRegistry)
  mkdirSync(join(cwd, 'frontend'), { recursive: true })
  writeFileSync(join(cwd, 'frontend/package-lock.json'), lockWith(internalRegistry))
  git('add', '--', source, 'package-lock.json', 'frontend/package-lock.json')
  const result = run()
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /frontend\/package-lock\.json/)
})

test('the staged lock file is judged, not the working tree copy', (t) => {
  const { cwd, git, run } = lockRepo(t, internalRegistry)
  git('add', '--', source, 'package-lock.json')
  writeFileSync(join(cwd, 'package-lock.json'), lockWith(publicRegistry))

  const staged = run('--staged')
  assert.notEqual(staged.status, 0, 'the working tree copy hid the staged one')
  assert.match(staged.stderr, /artifacts\.inside\.shady2k\.ru/)
  assert.equal(run().status, 0)
})
