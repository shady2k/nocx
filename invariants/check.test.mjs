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

test('reintroducing receive-crash-report in production Go fails both staged and candidate checks', (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'nocx-invariant-crash-fixture-'))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  const git = (...args) => execFileSync('git', args, { cwd })
  const run = (...args) => spawnSync(process.execPath, [check, ...args], { encoding: 'utf8', cwd })
  git('init', '--quiet')
  mkdirSync(join(cwd, 'cmd/nocx-helper'), { recursive: true })

  const helperMain = 'cmd/nocx-helper/main.go'
  const cleanMain = `package main
func main() {}
`
  const dispatchReceiver = `package main
func dispatch(args []string) bool {
  return len(args) == 4 && args[0] == "receive-crash-report"
}
`
  const launchReceiver = `package main
func launch(exe string) {
  _ = execCommand(exe, "receive-crash-report")
}
`
  writeFileSync(join(cwd, helperMain), dispatchReceiver)
  git('add', '--', helperMain)
  writeFileSync(join(cwd, helperMain), cleanMain)

  const staged = run('--staged')
  assert.notEqual(staged.status, 0)
  assert.match(staged.stderr, /no-helper-crash-receiver/)

  const working = run()
  assert.equal(working.status, 0, working.stderr)
  assert.equal(working.stdout + working.stderr, '')

  writeFileSync(join(cwd, 'cmd/nocx-helper/crashlog.go'), launchReceiver)
  const candidate = run()
  assert.notEqual(candidate.status, 0)
  assert.match(candidate.stderr, /no-helper-crash-receiver/)
})
