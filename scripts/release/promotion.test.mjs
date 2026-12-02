import assert from 'node:assert/strict'
import { createHash, createPublicKey, sign, verify } from 'node:crypto'
import { mkdtempSync, readFileSync, writeFileSync, mkdirSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import {
  authorize,
  verifyCandidate,
  prepareStable,
  verifyFiles,
  updateCask,
  signingKey,
} from './promotion.mjs'

const sha = 'a'.repeat(40)
const digest = (body) => createHash('sha256').update(body).digest('hex')

// FIXED Ed25519 MATERIAL (nocx-atpw5.1.5). A fresh pair per run made this
// suite a lottery: a random base64 key holds "//" about one time in a hundred,
// and when the reader stripped comments before literals that key read as an
// EMPTY keyring — the once-seen ci-pipeline red on PR #579. The reader is
// fixed, but a test whose input is drawn cannot prove it stays fixed, and the
// draw is one more thing a runner can differ in. Both pairs below are seeds
// for the contract's own signingKey(), so the private half is derived exactly
// like production's and the public half is whatever that derivation says.
const RELEASE_SEED = 'RrPxO9g5jdFEU/r/RYD5mnx0JTv65EpicoELS/ob+Ao='
const SLASH_SEED = 'NyHCWVIbxvYr/Y0S5+X2fpc4WRbXFtCtSHM7Ub+FS4U='

// The contract's own derivation, with a refusal that names the runtime it got:
// a runner whose OpenSSL has no Ed25519 must say so here, not fail a signature
// check that reads like a bad key (nocx-atpw5.1.5).
function fixedKey(seed) {
  try {
    return signingKey(seed)
  } catch (error) {
    throw new Error(
      `node ${process.versions.node} links OpenSSL ${process.versions.openssl}; ` +
        `the release contract's Ed25519 is unavailable: ${error.message}`,
    )
  }
}

const privateKey = fixedKey(RELEASE_SEED)
const publicKey = createPublicKey(privateKey)
const keys = [publicKey]
const signature = (body) => sign(null, body, privateKey).toString('base64') + '\n'

function fixture(
  t,
  { tag = 'nightly-20261027-42', version = '0.8.0', previousVersion = '0.7.2' } = {},
) {
  const root = mkdtempSync(join(tmpdir(), 'nocx-promotion-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const source = join(root, 'source')
  mkdirSync(source)
  const prefix = `https://github.com/shady2k/nocx/releases/download/${tag}/`
  const payloads = [
    `nocx-${version}-darwin-universal.zip`,
    `nocx-${version}-darwin-universal.dmg`,
    `nocx-${version}-linux-amd64.AppImage`,
    ...['darwin-amd64', 'darwin-arm64', 'linux-amd64', 'linux-arm64'].map(
      (p) => `nocx-helper-${version}-${p}`,
    ),
  ]
  for (const name of payloads) writeFileSync(join(source, name), `tried nightly bytes: ${name}`)
  const describe = (name) => {
    const body = readFileSync(join(source, name))
    return { name, sha256: digest(body), size: body.length }
  }
  const entry = (name, os, arch, format) => {
    const { sha256, size } = describe(name)
    return { os, arch, ...(format ? { format } : {}), url: prefix + name, sha256, size }
  }
  const manifest = {
    version,
    helperProtocol: '25',
    released: '2026-10-27T00:00:00Z',
    notesUrl: `https://github.com/shady2k/nocx/releases/tag/${tag}`,
    artifacts: [
      entry(payloads[0], 'darwin', 'universal', 'zip'),
      entry(payloads[2], 'linux', 'amd64', 'AppImage'),
    ],
    helpers: payloads.slice(3).map((n) => {
      const [os, arch] = n.split('-').slice(-2)
      return entry(n, os, arch)
    }),
  }
  const manifestBody = Buffer.from(JSON.stringify(manifest))
  writeFileSync(join(source, 'manifest.json'), manifestBody)
  writeFileSync(join(source, 'manifest.json.sig'), signature(manifestBody))
  const nightly = {
    schema: 1,
    sha,
    version,
    tag,
    // The producer's own shape (publish-nightly.mjs): GitHub's env strings.
    runId: '42',
    runAttempt: '1',
    artifacts: [...payloads, 'manifest.json', 'manifest.json.sig'].map(describe),
  }
  const nightlyBody = Buffer.from(JSON.stringify(nightly))
  const input = {
    repo: 'shady2k/nocx',
    tag,
    sha,
    keys,
    nightlyBody,
    nightlySignature: signature(nightlyBody),
    manifestBody,
    manifestSignature: signature(manifestBody),
    release: { tag_name: tag, draft: false, prerelease: true },
    run: {
      id: 42,
      run_attempt: 1,
      head_sha: sha,
      head_branch: 'main',
      event: 'schedule',
      path: '.github/workflows/nightly.yml',
      status: 'completed',
      conclusion: 'success',
    },
    readme: `**Status:** \`v${version}\`, early release. See [notes](docs/release-notes/v${version}.md).`,
    notes: `# v${version}\nA release worth trying.`,
    previousVersion,
  }
  return { input, source, root, nightly, manifest, describe }
}

function resign(input, nightly) {
  input.nightlyBody = Buffer.from(JSON.stringify(nightly))
  input.nightlySignature = signature(input.nightlyBody)
}

test('only the owner on main who confirms trying this nightly may promote', () => {
  const good = {
    actor: 'shady2k',
    triggeringActor: 'shady2k',
    owner: 'shady2k',
    ref: 'refs/heads/main',
    tried: true,
  }
  assert.doesNotThrow(() => authorize(good))
  for (const change of [
    { actor: 'collaborator' },
    { triggeringActor: 'collaborator' },
    { ref: 'refs/heads/other' },
    { tried: false },
  ]) {
    assert.throws(() => authorize({ ...good, ...change }))
  }
})

// THE VERSION A NIGHTLY EMBEDS IS ALREADY NEXT (ADR-79b6cy61), so a
// candidate whose version is at or below the latest stable release describes
// bytes that exist under another name: promotion refuses it, never retags.
test('a candidate version that is already released, or lower, is refused before any byte is copied', (t) => {
  for (const previousVersion of ['0.8.0', '0.9.0']) {
    const { input } = fixture(t)
    input.previousVersion = previousVersion
    assert.throws(() => verifyCandidate(input), /not newer than stable v/)
  }
  // The boundary is strict: exactly one patch above the latest stable passes.
  const { input } = fixture(t)
  input.previousVersion = '0.7.2'
  assert.doesNotThrow(() => verifyCandidate(input))
})

test('a verified candidate promotes the exact payload bytes and signs the stable URL manifest', (t) => {
  const { input, source, root, nightly } = fixture(t)
  const candidate = verifyCandidate(input)
  const output = join(root, 'stable')
  const plan = prepareStable(candidate, source, output, privateKey, keys)
  verifyFiles(output, plan.assets)
  for (const file of nightly.artifacts.filter((a) => !a.name.startsWith('manifest.'))) {
    assert.deepEqual(readFileSync(join(source, file.name)), readFileSync(join(output, file.name)))
  }
  const stable = JSON.parse(readFileSync(join(output, 'manifest.json')))
  assert.equal(stable.version, '0.8.0')
  assert.equal(stable.helperProtocol, '25')
  assert.match(stable.artifacts[0].url, /\/download\/v0\.8\.0\//)
  assert.equal(plan.sha, sha)
  assert.equal(
    plan.macSHA256,
    digest(readFileSync(join(source, 'nocx-0.8.0-darwin-universal.zip'))),
  )
})

// THE MILESTONE'S NIGHTLY IS A PROMOTABLE CANDIDATE (nocx-as4ky.1). A nightly
// now carries its milestone's line — 0.9.0 while `v0-9` is open, after stable
// 0.8.1 — and promotion publishes that same version from the bytes it verified,
// all seven payloads included: the dmg, which no updater reads, and the four
// helpers travel unmodified like the zip and the AppImage.
test('a 0.9.0 nightly after 0.8.1 promotes v0.9.0 from byte-identical artifacts', (t) => {
  const tag = 'v0.9.0-nightly.202612011200'
  const { input, source, root, nightly } = fixture(t, {
    tag,
    version: '0.9.0',
    previousVersion: '0.8.1',
  })
  const candidate = verifyCandidate(input)
  assert.equal(candidate.version, '0.9.0')
  assert.equal(candidate.tag, tag)
  const output = join(root, 'stable')
  const plan = prepareStable(candidate, source, output, privateKey, keys)
  assert.equal(plan.tag, 'v0.9.0')
  const payloads = nightly.artifacts.filter((a) => !a.name.startsWith('manifest.'))
  assert.equal(payloads.length, 7)
  for (const pinned of payloads) {
    const staged = plan.assets.find((asset) => asset.name === pinned.name)
    assert.equal(staged?.sha256, pinned.sha256, pinned.name)
    assert.equal(staged?.size, pinned.size, pinned.name)
    assert.deepEqual(
      readFileSync(join(source, pinned.name)),
      readFileSync(join(output, pinned.name)),
      pinned.name,
    )
  }
  const stable = JSON.parse(readFileSync(join(output, 'manifest.json'), 'utf8'))
  assert.equal(stable.version, '0.9.0')
  assert.match(stable.notesUrl, /\/releases\/tag\/v0\.9\.0$/)
  for (const entry of [...stable.artifacts, ...stable.helpers])
    assert.match(entry.url, /\/releases\/download\/v0\.9\.0\//)
})

test('the signed run id and attempt are read in the form the producer signs them', (t) => {
  const { input } = fixture(t)
  assert.doesNotThrow(() => verifyCandidate(input))
  for (const [field, value] of [
    ['runId', 42],
    ['runId', '042'],
    ['runId', '4.2'],
    ['runId', ''],
    ['runId', 'x42'],
    ['runId', String(2 ** 60)],
    ['runAttempt', 1],
    ['runAttempt', '0'],
  ]) {
    const { input: changed, nightly } = fixture(t)
    nightly[field] = value
    resign(changed, nightly)
    assert.throws(() => verifyCandidate(changed), /nightly/i, `${field} ${JSON.stringify(value)}`)
  }
})

test('an unverified nightly and mismatched commit/run/attempt are refused', (t) => {
  for (const change of [
    { conclusion: 'failure' },
    { conclusion: null },
    { head_sha: 'c'.repeat(40) },
    { run_attempt: 2 },
    { path: '.github/workflows/other.yml' },
    { head_branch: 'feature' },
  ]) {
    const { input } = fixture(t)
    input.run = { ...input.run, ...change }
    assert.throws(() => verifyCandidate(input), /nightly/i)
  }
})

test('stale README refusal names v0.8.0; a version elsewhere or a wrong/missing notes link cannot satisfy it', (t) => {
  for (const readme of [
    '**Status:** `v0.7.2`.\nElsewhere: v0.8.0 [notes](docs/release-notes/v0.8.0.md)',
    '**Status:** `v0.8.0`. [notes](docs/release-notes/v0.7.2.md)',
    '**Status:** `v0.8.0`.',
    '**Status:** `v0.8.00`. [notes](docs/release-notes/v0.8.0.md)',
  ]) {
    const { input } = fixture(t)
    input.readme = readme
    assert.throws(() => verifyCandidate(input), /README.*v0\.8\.0/)
  }
  const { input } = fixture(t)
  input.notes = ''
  assert.throws(() => verifyCandidate(input), /v0\.8\.0/)
})

test('a rebuilt input or changed output digest is caught, including dmg which is not an updater payload', (t) => {
  for (const name of ['nocx-0.8.0-darwin-universal.dmg', 'nocx-0.8.0-linux-amd64.AppImage']) {
    const { input, source, root } = fixture(t)
    const candidate = verifyCandidate(input)
    const output = join(root, 'stable')
    const plan = prepareStable(candidate, source, output, privateKey, keys)
    writeFileSync(join(output, name), 'rebuilt output')
    assert.throws(() => verifyFiles(output, plan.assets), /digest|size/)
    writeFileSync(join(source, name), 'rebuilt input')
    assert.throws(
      () => prepareStable(candidate, source, join(root, 'other'), privateKey, keys),
      /digest|size/,
    )
  }
})

test('unsigned/tampered provenance and manifest, missing payloads and unsafe names/URLs fail closed', (t) => {
  for (const field of ['nightlySignature', 'manifestSignature']) {
    const { input } = fixture(t)
    input[field] = Buffer.alloc(64).toString('base64')
    assert.throws(() => verifyCandidate(input), /signature/)
  }
  for (const change of [
    (n) => {
      n.artifacts.pop()
    },
    (n) => {
      n.artifacts.push(n.artifacts[0])
    },
    (n) => {
      n.artifacts[0].name = '../escape'
    },
    (n) => {
      n.sha = 'c'.repeat(40)
    },
  ]) {
    const { input, nightly } = fixture(t)
    change(nightly)
    resign(input, nightly)
    assert.throws(() => verifyCandidate(input))
  }
  const { input, manifest, nightly } = fixture(t)
  manifest.artifacts[0].url = 'https://evil.example/a.zip'
  input.manifestBody = Buffer.from(JSON.stringify(manifest))
  input.manifestSignature = signature(input.manifestBody)
  nightly.artifacts.find((a) => a.name === 'manifest.json').sha256 = digest(input.manifestBody)
  nightly.artifacts.find((a) => a.name === 'manifest.json').size = input.manifestBody.length
  nightly.artifacts.find((a) => a.name === 'manifest.json.sig').sha256 = digest(
    input.manifestSignature,
  )
  resign(input, nightly)
  assert.throws(() => verifyCandidate(input), /URL/)
})

test('stable cask pins the promoted zip and preserves unrelated cask text; malformed templates refuse', () => {
  const text =
    'cask "nocx" do\n  version "0.7.2"\n  sha256 "' +
    'a'.repeat(64) +
    '"\n  auto_updates true\nend\n'
  const result = updateCask(text, '0.8.0', 'b'.repeat(64))
  assert.match(result, /version "0.8.0"/)
  assert.ok(result.includes('sha256 "' + 'b'.repeat(64) + '"'))
  assert.match(result, /auto_updates true/)
  assert.throws(() =>
    updateCask(text.replace(/sha256.*/, 'sha256 :no_check'), '0.8.0', 'b'.repeat(64)),
  )
})

test('a release key whose base64 holds "//" is read whole, beside a real comment', async () => {
  const { readKeyring } = await import('./promotion.mjs')
  // Base64 uses "/", and this seed's public half is FIXED with "//" in it, so
  // the case runs on every run rather than when the draw cooperates.
  const raw = createPublicKey(fixedKey(SLASH_SEED))
    .export({ format: 'der', type: 'spki' })
    .subarray(-32)
    .toString('base64')
  assert.ok(raw.includes('//'), 'the fixed slash key lost its "//"')
  const keys = readKeyring(
    `package update\nvar releaseKeys = []string{\n\t// a comment // with slashes\n\t"${raw}", // trailing\n}\n`,
  )
  assert.equal(keys.length, 1)
  assert.equal(
    keys[0].export({ format: 'der', type: 'spki' }).subarray(-32).toString('base64'),
    raw,
  )
})

test('the runner provides the Ed25519 primitive the release contract is written on', () => {
  // node:crypto is the only tool this file uses: no gpg, no ssh-keygen, no
  // openssl binary, no HOME and no tmpdir. Its Ed25519 is an OpenSSL
  // primitive, so a runner without it refuses HERE, naming the versions it
  // has, rather than inside a signature check that reads like a bad key.
  const [major, minor] = process.versions.openssl.split('.').map(Number)
  assert.ok(
    major > 1 || (major === 1 && minor >= 1),
    `node ${process.versions.node} links OpenSSL ${process.versions.openssl}; the release contract's Ed25519 needs 1.1.1 or newer`,
  )
  const body = Buffer.from('keyring capability probe\n')
  assert.equal(verify(null, body, publicKey, sign(null, body, privateKey)), true)
})

test('candidate keyring and seed interoperate with the raw detached Ed25519 contract', async () => {
  const { readKeyring, signingKey, verifySignature } = await import('./promotion.mjs')
  const rawPublic = publicKey
    .export({ format: 'der', type: 'spki' })
    .subarray(-32)
    .toString('base64')
  const rawSeed = privateKey
    .export({ format: 'der', type: 'pkcs8' })
    .subarray(-32)
    .toString('base64')
  const parsed = readKeyring(
    `package update\nvar releaseKeys = []string{\n // key from owner\n "${rawPublic}",\n}\n`,
  )
  const body = Buffer.from('exact manifest bytes\n')
  const sig = sign(null, body, signingKey(rawSeed)).toString('base64') + '\n'
  verifySignature(body, sig, parsed)
  assert.throws(() => verifySignature(Buffer.from('changed'), sig, parsed), /signature/)
  assert.throws(() => signingKey(''), /RELEASE_SIGNING_KEY/)
  assert.throws(() => readKeyring('var releaseKeys = []string{\n}\n'), /empty/)
})

test('README must have one status, published prerelease must be dated and version must advance', (t) => {
  for (const change of [
    (i) => {
      i.readme += '\n' + i.readme
    },
    (i) => {
      i.tag = 'nightly'
    },
    (i) => {
      i.release.draft = true
    },
    (i) => {
      i.release.prerelease = false
    },
    (i) => {
      i.previousVersion = '0.8.0'
    },
    (i) => {
      i.previousVersion = '0.9.0'
    },
  ]) {
    const { input } = fixture(t)
    change(input)
    assert.throws(() => verifyCandidate(input))
  }
})

// nocx-vh2hr.1.17 tags a build `v<version>-nightly.<build number>`. Promotion
// accepts both dated spellings — the old copies stay published until the
// pruner retires them — and still refuses the moving alias and a stable tag.
test('a build tagged with the new dated spelling is a promotable nightly', (t) => {
  const { input } = fixture(t, { tag: 'v0.8.0-nightly.202610270317' })
  const candidate = verifyCandidate(input)
  assert.equal(candidate.tag, 'v0.8.0-nightly.202610270317')
  assert.equal(candidate.nightly.tag, 'v0.8.0-nightly.202610270317')
  assert.equal(candidate.version, '0.8.0')
})

test('neither the moving alias nor a stable tag can name a promotion candidate', (t) => {
  for (const tag of ['nightly', 'v0.8.0', 'v0.8.0-nightly.2026', 'nightly-20261027']) {
    const { input } = fixture(t, { tag })
    assert.throws(() => verifyCandidate(input), /dated nightly/, tag)
  }
})

test('a missing download or an existing staging directory cannot become a promotion', (t) => {
  const { input, source, root } = fixture(t)
  const candidate = verifyCandidate(input)
  mkdirSync(join(root, 'exists'))
  assert.throws(
    () => prepareStable(candidate, source, join(root, 'exists'), privateKey, keys),
    /EEXIST/,
  )
  rmSync(join(source, 'nocx-0.8.0-darwin-universal.zip'))
  assert.throws(
    () => prepareStable(candidate, source, join(root, 'stable'), privateKey, keys),
    /ENOENT/,
  )
})

test('a substituted signing secret cannot sign a manifest clients of this nightly can verify', (t) => {
  const { input, source, root } = fixture(t)
  // A fixed DIFFERENT secret, not a fresh pair: the point is the key the
  // keyring does not hold, and a draw adds a runner input for nothing.
  const other = { privateKey: fixedKey(SLASH_SEED) }
  assert.throws(
    () =>
      prepareStable(verifyCandidate(input), source, join(root, 'stable'), other.privateKey, keys),
    /signature/,
  )
})

test('a signed manifest with wrong platform metadata is refused before stable re-signing', (t) => {
  for (const mutate of [
    (m) => {
      m.artifacts[0].os = 'linux'
    },
    (m) => {
      m.artifacts[1].arch = 'universal'
    },
    (m) => {
      m.helpers[0].format = 'zip'
    },
  ]) {
    const { input, nightly, manifest } = fixture(t)
    mutate(manifest)
    input.manifestBody = Buffer.from(JSON.stringify(manifest))
    input.manifestSignature = signature(input.manifestBody)
    for (const [name, body] of [
      ['manifest.json', input.manifestBody],
      ['manifest.json.sig', Buffer.from(input.manifestSignature)],
    ]) {
      Object.assign(
        nightly.artifacts.find((a) => a.name === name),
        { size: body.length, sha256: digest(body) },
      )
    }
    resign(input, nightly)
    assert.throws(() => verifyCandidate(input), /tuples/)
  }
})

// The moment that judges a saved job's quarantine (ADR-q0bqxcev). GitHub's job
// carries its own start; a job object without one falls back to the run, which
// is always there, rather than leaving the question unanswered.
