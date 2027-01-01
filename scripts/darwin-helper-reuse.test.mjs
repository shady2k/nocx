import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { gunzipSync } from 'node:zlib'
import { prepareHelper, sameSignedHashes } from './darwin-helper-reuse.mjs'
import {
  blobName,
  encodeIndex,
  helperKey,
  indexFile,
  loadHelperStore,
  sha256,
  stageHelperStore,
} from './darwin-helper-store.mjs'

const unsigned = Buffer.from('unsigned test helper')
const signed = Buffer.from('previously signed test helper')
const identity = { variant: 'local', platform: 'darwin-arm64', certificate: 'A'.repeat(40) }
const expected = sha256(unsigned)
const record = { ...identity, unsigned: expected, signed: sha256(signed), size: signed.length }

function fixture({ prior, verifyError, ...options } = {}) {
  const calls = []
  const result = () =>
    prepareHelper({
      ...identity,
      expected,
      unsigned,
      ...options,
      restore(key) {
        calls.push(['restore', helperKey(key)])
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
    ['restore', helperKey(record)],
    ['verify', signed],
  ])
})

test('a miss signs the verified input and checks the fresh signature', () => {
  const { result, calls } = fixture()
  const output = result()
  assert.equal(output.reused, false)
  assert.deepEqual(output.record, {
    ...record,
    signed: sha256(output.signed),
    size: output.signed.length,
  })
  assert.deepEqual(calls, [
    ['restore', helperKey(record)],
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
  ].map(helperKey)
  assert.equal(new Set(names).size, names.length)
})

test('corrupted records and bytes never fall through to signing or packaging', () => {
  for (const key of ['unsigned', 'variant', 'platform', 'certificate', 'signed']) {
    const { result, calls } = fixture({ prior: { record: { ...record, [key]: 'wrong' }, signed } })
    assert.throws(result, /invalid (reuse record|Darwin helper key)|stored signed SHA-256/)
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
    ['restore', helperKey(record)],
    ['verify', signed],
  ])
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

function releaseFixture() {
  const sha = 'a'.repeat(40)
  const baseline = 'v0.9.3-nightly.202612050800'
  const assets = new Map()
  const shards = new Map([['darwin-helper-store', assets]])
  const history = new Map()
  const releases = []
  let hasServiceTag = false
  let writes = 0

  function dated(tag, index) {
    const provenance = {
      schema: 1,
      tag,
      sha,
      runId: '12',
      runAttempt: '1',
      artifacts: index ? [{ name: indexFile, sha256: sha256(index), size: index.length }] : [],
    }
    const bytes = Buffer.from(JSON.stringify(provenance))
    releases.push({
      tag_name: tag,
      prerelease: true,
      draft: false,
      published_at: String(releases.length).padStart(4, '0'),
    })
    history.set(tag, { provenance, bytes, index })
    return bytes
  }
  dated(baseline)
  const io = {
    releases: () => releases,
    assets: (id) => [...shards.get(id).keys()].map((name) => ({ name })),
    provenance: (tag) => history.get(tag),
    tagCommit: () => sha,
    onMain: () => true,
    ancestor: () => true,
    storeTagExists: (tag = 'darwin-helper-store') => tag === 'darwin-helper-store' && hasServiceTag,
    download(tag, name) {
      const bytes = shards.has(tag) ? shards.get(tag).get(name) : history.get(tag)?.index
      if (!bytes) throw new Error('missing fixture asset ' + name)
      return bytes
    },
    initialize(_sha, tag = 'darwin-helper-store') {
      writes += 1
      if (tag === 'darwin-helper-store') hasServiceTag = true
      else shards.set(tag, new Map())
      releases.push({ tag_name: tag, prerelease: true, draft: false, id: tag })
    },
    upload(name, bytes, tag = 'darwin-helper-store') {
      const target = shards.get(tag)
      assert.ok(!target.has(name), 'publishing replaces a store asset')
      writes += 1
      target.set(name, bytes)
    },
    removeCheckpoint(name) {
      assert.match(name, /^index-/)
      assert.ok(assets.delete(name))
      writes += 1
    },
  }
  return {
    io,
    sha,
    assets,
    shards,
    releases,
    dated,
    writes: () => writes,
    state: (initialize = false) => loadHelperStore(io, { initialize, sha }),
  }
}

test('initialization is explicit and a prior service tag cannot bootstrap again', () => {
  const f = releaseFixture()
  assert.throws(() => f.state(), /check initialization/)
  assert.equal(f.state(true).records.size, 0)
  f.io.storeTagExists = () => true
  assert.throws(() => f.state(true), /check initialization/)
  assert.equal(f.writes(), 0)
})

test('the store bounds checkpoints, rolls over and resumes the original interrupted release', () => {
  const f = releaseFixture()
  const second = Buffer.from('second signed helper')
  const nextRecord = {
    ...record,
    unsigned: sha256(Buffer.from('changed source')),
    signed: sha256(second),
    size: second.length,
  }
  function stage(hour, additions, { publish = true, initial = false } = {}) {
    const tag = 'v0.9.3-nightly.20261205' + hour
    const previous = f.state(initial)
    const index = encodeIndex(previous, additions)
    const signedInventory = Buffer.from(
      JSON.stringify({
        schema: 1,
        tag,
        sha: f.sha,
        runId: '12',
        runAttempt: '1',
        artifacts: [{ name: indexFile, sha256: sha256(index), size: index.length }],
      }),
    )
    stageHelperStore(f.io, previous, {
      index,
      signedInventory,
      sha: f.sha,
      tag,
      write: true,
      shardLimit: 1,
      blob: (name) => (name === blobName(record) ? signed : second),
    })
    if (publish) f.dated(tag, index)
    return { tag, index }
  }
  stage('0900', [record], { initial: true })
  stage('1000', [record])
  stage('1100', [record])
  assert.equal(f.assets.size, 3, 'one blob and the two newest checkpoints')
  assert.equal(f.shards.size, 1, 'unchanged Nightlies need no new blob storage')

  const upload = f.io.upload
  f.io.upload = (name, bytes, tag) => {
    if (name.startsWith('index-')) throw new Error('interrupted before checkpoint')
    upload(name, bytes, tag)
  }
  assert.throws(() => stage('1200', [nextRecord]), /interrupted before checkpoint/)
  assert.deepEqual(f.state().restore(record).signed, signed)
  assert.equal(f.state().restore(nextRecord), undefined)
  f.io.upload = upload
  const pending = stage('1200', [nextRecord], { publish: false })
  assert.equal(f.assets.size, 3)
  assert.equal(f.shards.size, 2, 'one new blob rolls over before filling the release')
  assert.throws(() => f.state(), /checkpoint disagree/)
  assert.throws(() => stage('1300', [record]), /checkpoint disagree/)
  f.dated(pending.tag, pending.index)
  assert.deepEqual(f.state().restore(record).signed, signed)
  assert.deepEqual(f.state().restore(nextRecord).signed, second)
  stage('1300', [nextRecord])
  assert.equal(f.assets.size, 3)
  assert.equal(f.shards.size, 2)
})

function exerciseRetention({ rows, changedUnsigned, sign, verify }) {
  const f = releaseFixture()
  let signatures = 0
  const run = (rows, state) =>
    rows.map((entry) =>
      prepareHelper({
        ...entry,
        expected: sha256(entry.unsigned),
        restore: state.restore,
        sign(bytes) {
          signatures += 1
          return sign(bytes, signatures)
        },
        verify: (bytes) => verify(bytes, entry),
      }),
    )
  function publish(state, result, stamp, write = true) {
    const tag = 'v0.9.3-nightly.20261205' + stamp
    const index = encodeIndex(
      state,
      result.map(({ record }) => record),
    )
    const inventory = {
      schema: 1,
      tag,
      sha: f.sha,
      runId: '12',
      runAttempt: '1',
      artifacts: [{ name: indexFile, sha256: sha256(index), size: index.length }],
    }
    stageHelperStore(f.io, state, {
      index,
      signedInventory: Buffer.from(JSON.stringify(inventory)),
      sha: f.sha,
      tag,
      write,
      blob: (name) => result.find(({ record }) => blobName(record) === name).signed,
    })
    if (write) f.dated(tag, index)
    return tag
  }

  const initial = f.state(true)
  const a = run(rows, initial)
  publish(initial, a, '0900', false)
  assert.equal(f.writes(), 0, 'dry run must not create or write a service release')
  assert.equal(signatures, 4)
  const aTag = publish(initial, a, '0900')
  const aState = f.state()
  assert.throws(() => f.state(true), /check initialization/)
  const changed = rows.map((entry, i) => (i ? entry : { ...entry, unsigned: changedUnsigned }))
  const b = run(changed, aState)
  assert.equal(signatures, 5)
  assert.deepEqual(
    b.map(({ reused }) => reused),
    [false, true, true, true],
  )
  publish(aState, b, '1000')
  f.releases.splice(
    f.releases.findIndex(({ tag_name }) => tag_name === aTag),
    1,
  )
  assert.equal(f.state().records.size, 5)
  assert.deepEqual(
    run(rows, f.state()).map(({ signed }) => signed),
    a.map(({ signed }) => signed),
  )
  assert.equal(signatures, 5)

  const missingName = blobName(a[0].record)
  f.assets.delete(missingName)
  assert.throws(() => f.state(), /stored Darwin helper is missing/)
  f.assets.set(missingName, Buffer.from('corrupt'))
  const known = f.state()
  assert.throws(() => known.restore(a[0].record), /stored signed SHA-256/)
  assert.equal(signatures, 5)
  f.releases.pop()
  assert.throws(() => f.state(), /ambiguous|checkpoint disagree/)
  return a.map(({ record }) => record)
}

const helperVariants = ['deploy', 'local']
const helperPlatforms = ['darwin-amd64', 'darwin-arm64']

test(
  'native packaged server proves helper bytes and rejects an older amd64 slice',
  { skip: !process.env.NOCX_DARWIN_PACKAGE_CURRENT },
  (t) => {
    assert.equal(process.platform, 'darwin')
    const work = mkdtempSync(join(tmpdir(), 'nocx-packaged-helpers-'))
    t.after(() => rmSync(work, { recursive: true, force: true }))
    const provenance = process.env.NOCX_DARWIN_PACKAGE_PROVENANCE
    const records = JSON.parse(readFileSync(provenance, 'utf8'))
    const run = (mode, ...args) =>
      execFileSync(
        process.execPath,
        ['scripts/darwin-helper-reuse.mjs', mode, provenance, ...args],
        {
          encoding: 'utf8',
          stdio: ['ignore', 'pipe', 'pipe'],
        },
      ).trim()
    const unpack = (archive, name) => {
      const dir = join(work, name)
      execFileSync('ditto', ['-x', '-k', archive, dir])
      return join(dir, 'nocx.app')
    }
    const current = unpack(process.env.NOCX_DARWIN_PACKAGE_CURRENT, 'current')
    const older = unpack(process.env.NOCX_DARWIN_PACKAGE_OLDER, 'older')
    const expected = (variant) =>
      helperPlatforms.map((platform) => platform + ' ' + records[variant + '/' + platform].signed)
    for (const platform of helperPlatforms) {
      const archive = readFileSync(
        'internal/helper/deploy/artifacts/bin/local/nocx-helper-' + platform + '.gz',
      )
      assert.equal(sha256(gunzipSync(archive)), records['local/' + platform].signed)
    }
    const local = run('verify-local', current)
    const deploy = run('verify-deploy', process.env.NOCX_DARWIN_PACKAGE_DEPLOY, '0.0.0')
    assert.deepEqual(local.split('\n'), expected('local'))
    assert.deepEqual(deploy.split('\n'), expected('deploy'))
    assert.throws(
      () => run('verify-local', older),
      (error) =>
        /local\/darwin-amd64\/.*: stored signed SHA-256 or size does not match/.test(error.stderr),
    )
    t.diagnostic('local from packaged server:\n' + local)
    t.diagnostic('deploy assets staged for publication:\n' + deploy)
    t.diagnostic('packaged server with a stale amd64 slice rejected with current checkout hashes')
  },
)

test('A to B and back uses the original four byte pairs after dated A is pruned', () => {
  exerciseRetention({
    rows: helperVariants.flatMap((variant) =>
      helperPlatforms.map((platform) => ({
        variant,
        platform,
        certificate: identity.certificate,
        unsigned: Buffer.from(variant + '/' + platform),
      })),
    ),
    changedUnsigned: Buffer.from('new input'),
    sign: (bytes, count) => Buffer.concat([bytes, Buffer.from('signature ' + count)]),
    verify: (bytes) => assert.ok(bytes.includes('signature')),
  })
})

test(
  'native retention uses the exact four signed Mach-O files',
  {
    skip: process.env.NOCX_DARWIN_FIXTURE_A ? false : 'requires isolated macOS signing fixtures',
  },
  (t) => {
    assert.equal(process.platform, 'darwin')
    const certificate = process.env.SIGN_IDENTITY
    assert.match(certificate ?? '', /^[A-F0-9]{40}$/)
    const work = mkdtempSync(join(tmpdir(), 'nocx-native-helper-store-'))
    t.after(() => rmSync(work, { recursive: true, force: true }))
    const checked = join(work, 'check-helper-signature')
    const bin = join(work, 'nocx-helper')
    execFileSync('go', ['build', '-o', checked, './cmd/check-helper-signature'])
    const readHelper = (root, variant, platform) =>
      gunzipSync(
        readFileSync(
          join(root, variant === 'local' ? 'local' : '', 'nocx-helper-' + platform + '.gz'),
        ),
      )
    const records = exerciseRetention({
      rows: helperVariants.flatMap((variant) =>
        helperPlatforms.map((platform) => ({
          variant,
          platform,
          certificate,
          unsigned: readHelper(process.env.NOCX_DARWIN_FIXTURE_A, variant, platform),
        })),
      ),
      changedUnsigned: readHelper(process.env.NOCX_DARWIN_FIXTURE_B, 'deploy', 'darwin-amd64'),
      sign(bytes) {
        writeFileSync(bin, bytes, { mode: 0o700 })
        execFileSync('codesign', ['--force', '--sign', certificate, '-i', 'dev.nocx.helper', bin])
        return readFileSync(bin)
      },
      verify(bytes, { platform }) {
        writeFileSync(bin, bytes, { mode: 0o700 })
        const arch = execFileSync('lipo', ['-archs', bin], { encoding: 'utf8' }).trim()
        assert.equal(arch, platform === 'darwin-amd64' ? 'x86_64' : 'arm64')
        execFileSync(checked, ['-certificate-sha1', certificate, bin])
      },
    })
    for (const record of records)
      t.diagnostic(`${record.variant}/${record.platform} ${record.signed}`)
  },
)

test('publication cannot remove an old input even if all new payloads are valid', () => {
  const previous = { digest: 'b'.repeat(64), records: new Map([[helperKey(record), record]]) }
  const index = Buffer.from(JSON.stringify({ schema: 1, parent: previous.digest, records: [] }))
  assert.throws(
    () => stageHelperStore({}, previous, { index, write: false }),
    /record changed or disappeared/,
  )
})

test('same-SHA rebuild advances the helper checkpoint in a later UTC minute and refuses the same minute', () => {
  const f = releaseFixture()
  function stage(stamp, { initial = false } = {}) {
    const tag = 'v0.9.3-nightly.20261222' + stamp
    const previous = f.state(initial)
    const index = encodeIndex(previous, [record])
    const signedInventory = Buffer.from(
      JSON.stringify({
        schema: 1,
        tag,
        sha: f.sha,
        runId: '12',
        runAttempt: '1',
        artifacts: [{ name: indexFile, sha256: sha256(index), size: index.length }],
      }),
    )
    stageHelperStore(f.io, previous, {
      index,
      signedInventory,
      sha: f.sha,
      tag,
      write: true,
      blob: () => signed,
    })
    f.dated(tag, index)
  }
  stage('0946', { initial: true })
  assert.throws(() => stage('0946'), /must advance the dated Nightly.*next UTC minute/)
  stage('0947')
  assert.deepEqual(f.state().restore(record).signed, signed)
})
