import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  artifactName,
  prepareHelper,
  sameSignedHashes,
  sha256,
  trustedArtifact,
} from './darwin-helper-reuse.mjs'

const unsigned = Buffer.from('unsigned test helper')
const signed = Buffer.from('previously signed test helper')
const identity = { variant: 'local', platform: 'darwin-arm64', certificate: 'A'.repeat(40) }
const expected = sha256(unsigned)
const record = { ...identity, unsigned: expected, signed: sha256(signed) }

function fixture({ prior, verifyError, ...options } = {}) {
  const calls = []
  const result = () =>
    prepareHelper({
      ...identity,
      expected,
      unsigned,
      ...options,
      restore(key) {
        calls.push(['restore', artifactName(key)])
        return prior
      },
      sign(bytes) {
        calls.push(['sign', bytes])
        return Buffer.from('fresh signature')
      },
      verify(bytes) {
        calls.push(['verify', bytes])
        if (verifyError) throw verifyError
      },
    })
  return { result, calls }
}

test('a matching record restores the exact signed bytes and revalidates them', () => {
  const { result, calls } = fixture({ prior: { record, signed } })
  assert.deepEqual(result(), { record, signed, reused: true })
  assert.deepEqual(calls, [
    ['restore', artifactName(record)],
    ['verify', signed],
  ])
})

test('a miss signs the verified input and checks the fresh signature', () => {
  const { result, calls } = fixture()
  const output = result()
  assert.equal(output.reused, false)
  assert.deepEqual(output.record, { ...record, signed: sha256(output.signed) })
  assert.deepEqual(calls, [
    ['restore', artifactName(record)],
    ['sign', unsigned],
    ['verify', output.signed],
  ])
})

test('every identity input has a separate artifact name', () => {
  const names = [
    record,
    { ...record, variant: 'deploy' },
    { ...record, platform: 'darwin-amd64' },
    { ...record, certificate: 'B'.repeat(40) },
    { ...record, unsigned: 'b'.repeat(64) },
  ].map(artifactName)
  assert.equal(new Set(names).size, names.length)
})

test('corrupted records and bytes never fall through to signing or packaging', () => {
  for (const key of ['unsigned', 'variant', 'platform', 'certificate', 'signed']) {
    const { result, calls } = fixture({ prior: { record: { ...record, [key]: 'wrong' }, signed } })
    assert.throws(result, /invalid reuse record/)
    assert.equal(calls.length, 1)
  }
  const corrupt = fixture({ prior: { record, signed: Buffer.from('tampered') } })
  assert.throws(corrupt.result, /signed SHA-256/)
  assert.equal(corrupt.calls.length, 1)

  const unsignedMismatch = fixture({ expected: '0'.repeat(64) })
  assert.throws(unsignedMismatch.result, /unsigned SHA-256/)
  assert.deepEqual(unsignedMismatch.calls, [])

  const unverified = fixture({
    prior: { record, signed },
    verifyError: new Error('invalid code signature or plist'),
  })
  assert.throws(unverified.result, /invalid code signature or plist/)
  assert.deepEqual(unverified.calls, [
    ['restore', artifactName(record)],
    ['verify', signed],
  ])
})

test('only successful main release runs from the same repository can supply bytes', () => {
  const run = {
    id: 11,
    event: 'workflow_dispatch',
    status: 'completed',
    conclusion: 'success',
    path: '.github/workflows/nightly.yml',
    head_branch: 'main',
    head_sha: 'a'.repeat(40),
    repository: { id: 42 },
    head_repository: { id: 42 },
    run_started_at: '2026-12-05T01:00:00Z',
  }
  const artifact = {
    id: 12,
    expired: false,
    created_at: '2026-12-05T01:10:00Z',
    workflow_run: {
      id: 11,
      head_repository_id: 42,
      repository_id: 42,
      head_branch: 'main',
      head_sha: run.head_sha,
    },
  }
  assert.equal(trustedArtifact(artifact, run, 42, 50), true)
  for (const override of [
    { path: '.github/workflows/ci.yml' },
    { path: '.github/workflows/release-build.yml' },
    { event: 'pull_request' },
    { conclusion: 'failure' },
    { head_repository: { id: 999 } },
    { head_branch: 'feature' },
    { run_started_at: '2026-12-05T01:15:00Z' },
  ]) {
    assert.equal(trustedArtifact(artifact, { ...run, ...override }, 42, 50), false)
  }
  assert.equal(trustedArtifact(artifact, run, 42, 11), false)
  assert.equal(trustedArtifact({ ...artifact, expired: true }, run, 42, 50), false)
})

test('comparison requires matching inputs and signed hashes for all four helpers', () => {
  const records = Object.fromEntries(
    ['deploy', 'local'].flatMap((variant) =>
      ['darwin-amd64', 'darwin-arm64'].map((platform) => [
        `${variant}/${platform}`,
        { ...record, variant, platform },
      ]),
    ),
  )
  assert.deepEqual(sameSignedHashes(records, structuredClone(records)), Object.keys(records))
  for (const field of ['unsigned', 'certificate', 'signed']) {
    const altered = structuredClone(records)
    altered['deploy/darwin-amd64'][field] =
      field === 'certificate' ? 'B'.repeat(40) : 'b'.repeat(64)
    assert.throws(() => sameSignedHashes(records, altered), /deploy\/darwin-amd64/)
  }
  const missing = structuredClone(records)
  delete missing['local/darwin-arm64']
  assert.throws(() => sameSignedHashes(records, missing), /local\/darwin-arm64/)
})
