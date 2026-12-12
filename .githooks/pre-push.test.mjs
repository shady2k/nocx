import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { spawnSync } from 'node:child_process'

// Pushing code must not consult the tracker, even for an introduced commit.
test('a push that introduces a commit does not read the tracker', () => {
  const bin = mkdtempSync(join(tmpdir(), 'nocx-pre-push-'))
  const marker = join(bin, 'br-ran')
  try {
    const br = join(bin, 'br')
    writeFileSync(br, `#!/bin/sh\ntouch '${marker}'\nexit 1\n`)
    const chmod = spawnSync('chmod', ['+x', br])
    assert.equal(chmod.status, 0)
    const zero = '0'.repeat(40)
    const input = `HEAD ${'1'.repeat(40)} refs/heads/work ${zero}\n`
    const result = spawnSync(
      'sh',
      ['.githooks/pre-push', 'origin', 'https://example.invalid/repo.git'],
      {
        encoding: 'utf8',
        input,
        env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
      },
    )
    assert.equal(result.status, 0, `${result.stdout}\n${result.stderr}`)
    assert.doesNotMatch(result.stderr, /backlog comparison skipped|tracker status/)
    assert.equal(spawnSync('test', ['-e', marker]).status, 1, 'pre-push read the tracker')
  } finally {
    rmSync(bin, { recursive: true, force: true })
  }
})
