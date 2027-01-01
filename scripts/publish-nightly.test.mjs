import { test } from 'node:test'
import { execFileSync, spawnSync } from 'node:child_process'
import assert from 'node:assert/strict'
import {
  mkdtempSync,
  writeFileSync,
  readFileSync,
  rmSync,
  cpSync,
  mkdirSync,
  readdirSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { generateKeyPairSync, sign, createHash } from 'node:crypto'
import {
  decide,
  publish,
  prepare,
  attest,
  authorize,
  nextVersion,
  compareVersions,
  buildNumberOf,
  datedNightlyTags,
  isDatedNightly,
  nightlyTag,
  nightlyTitle,
  nightlyCommit,
  parseWhatChangesForYou,
  releaseNotes,
  readHelperProtocol,
  readMinimumComponent,
  readComponentProtocol,
  componentAtLeast,
  assertPanelChannelCompatible,
  checkPanelChannel,
} from './publish-nightly.mjs'

const buildIdentity = { commit: 'a'.repeat(40), builtAt: '2026-10-27T03:17:00Z' }
// The tag's suffix is the signed build instant's UTC minute (nocx-vh2hr.1.17),
// so a fixture's tag is a function of its builtAt and never a free string.
const buildTag = 'v0.8.0-nightly.202610270317'

function writeSignedJSON(dir, name, value, privateKey) {
  const bytes = Buffer.from(JSON.stringify(value))
  writeFileSync(join(dir, name), bytes)
  writeFileSync(join(dir, `${name}.sig`), sign(null, bytes, privateKey).toString('base64'))
}

function sealProvenance({ dir, input, privateKey }) {
  writeSignedJSON(dir, 'nightly.json', attest(input), privateKey)
}

function changeManifest(candidate, change) {
  const manifest = JSON.parse(readFileSync(join(candidate.dir, 'manifest.json'), 'utf8'))
  change(manifest)
  writeSignedJSON(candidate.dir, 'manifest.json', manifest, candidate.privateKey)
  sealProvenance(candidate)
}

function changeReport(candidate, platform, change) {
  const path = join(candidate.dir, `verified-${platform}.json`)
  const report = JSON.parse(readFileSync(path, 'utf8'))
  change(report)
  writeFileSync(path, JSON.stringify(report))
  sealProvenance(candidate)
}

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'nightly-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const { publicKey, privateKey } = generateKeyPairSync('ed25519')
  const files = ['nocx-0.8.0-darwin-universal.zip', 'nocx-0.8.0-linux-amd64.AppImage']
  const artifacts = files.map((name, i) => {
    const data = Buffer.from(`built artifact ${i}`)
    writeFileSync(join(dir, name), data)
    return {
      os: i ? 'linux' : 'darwin',
      arch: i ? 'amd64' : 'universal',
      format: i ? 'AppImage' : 'zip',
      url: `https://github.com/shady2k/nocx/releases/download/${buildTag}/${name}`,
      sha256: createHash('sha256').update(data).digest('hex'),
      size: data.length,
    }
  })
  writeSignedJSON(
    dir,
    'manifest.json',
    {
      version: '0.8.0',
      helperProtocol: readHelperProtocol(),
      released: '2026-10-27T03:25:00Z',
      notesUrl: `https://github.com/shady2k/nocx/releases/tag/${buildTag}`,
      build: { ...buildIdentity },
      artifacts,
      helpers: [],
    },
    privateKey,
  )
  const input = {
    moved: true,
    sha: buildIdentity.commit,
    version: '0.8.0',
    tag: buildTag,
    previous: 'nightly-20261026-41',
    commits: [
      {
        sha: 'b'.repeat(40),
        subject: 'Merge pull request #41 from shady2k/update-url (nocx-x)',
        pull: {
          number: 41,
          title: 'Keep the update manifest URL immutable',
          bullets: [
            'The update check no longer loses the manifest URL.',
            'The update notice names the build you are running.',
          ],
        },
      },
      {
        sha: 'c'.repeat(40),
        subject: 'Merge pull request #42 from shady2k/tech (nocx-y)',
        pull: { number: 42, title: 'Refactor the nightly publisher', bullets: [] },
      },
    ],
    runId: '42',
    runAttempt: '1',
    dir,
    checkPanelChannel: async () => ({
      compatible: true,
      minimumComponent: '1.16.2-panel.10',
      channelVersion: '1.16.2-panel.10',
      componentProtocol: 'davish-panel-v8',
    }),
    keyring: [publicKey.export({ format: 'der', type: 'spki' }).subarray(-32).toString('base64')],
  }
  for (const [i, platform] of ['darwin', 'linux'].entries()) {
    const about = {
      Version: input.version,
      Commit: input.sha,
      Date: buildIdentity.builtAt,
      Wails: 'v3.0.0-beta.9',
    }
    writeFileSync(
      join(dir, `verified-${platform}.json`),
      JSON.stringify({
        version: input.version,
        commit: input.sha,
        archive: { name: files[i], sha256: artifacts[i].sha256 },
        identity: { CFBundleIdentifier: 'dev.nocx' },
        declaredIdentity: { CFBundleIdentifier: 'dev.nocx' },
        executables: { nocx: { about }, 'nocx-server': { about } },
        updater: {
          signature: 'fixture-signature',
          sha256: 'fixture-hash',
          manifest: { version: '0.7.2' },
        },
      }),
    )
  }
  for (const name of [
    'nocx-0.8.0-darwin-universal.dmg',
    ...['linux-amd64', 'linux-arm64', 'darwin-amd64', 'darwin-arm64'].map(
      (p) => `nocx-helper-0.8.0-${p}`,
    ),
  ])
    writeFileSync(join(dir, name), 'fixture payload')
  const candidate = { dir, input, privateKey }
  sealProvenance(candidate)
  return candidate
}

test('attest refuses a directory by name and still attests a clean artifact directory', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'nightly-attest-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const bytes = Buffer.from('built artifact')
  const name = 'nocx.AppImage'
  writeFileSync(join(dir, name), bytes)
  const input = { dir, sha: buildIdentity.commit, version: '0.8.0', tag: 'nightly-20261027-42' }
  const expected = {
    name,
    sha256: createHash('sha256').update(bytes).digest('hex'),
    size: bytes.length,
  }
  assert.deepEqual(attest(input).artifacts, [expected])
  const evidence = join(dir, 'appimage-verification')
  mkdirSync(evidence)
  assert.throws(() => attest(input), {
    message: `${evidence} is a directory, not an artifact`,
  })
  rmSync(evidence, { recursive: true })
  assert.deepEqual(attest(input).artifacts, [expected])
})

test('unchanged main publishes nothing, without artifacts or signing keys', async () => {
  const calls = []
  assert.deepEqual(await publish({ moved: false }, (...args) => calls.push(args)), {
    published: false,
  })
  assert.deepEqual(calls, [])
})
test('moved main publishes signed dated and moving prereleases, never a cask', async (t) => {
  const { input } = fixture(t)
  const calls = []
  await publish(input, (args) => {
    calls.push(args)
    return '[]'
  })
  assert.ok(calls.some((c) => c.includes(input.tag) && c.includes('--prerelease')))
  assert.ok(calls.some((c) => c.includes('nightly') && c.includes('--prerelease')))
  assert.ok(!JSON.stringify(calls).includes('homebrew'))
})
test('publication keeps build time distinct from the later manifest release time', (t) => {
  const candidate = fixture(t)
  const manifest = JSON.parse(readFileSync(join(candidate.dir, 'manifest.json'), 'utf8'))
  assert.notEqual(manifest.released, manifest.build.builtAt)
  assert.equal(decide(candidate.input).published, true)
})

const invalidBuildIdentities = [
  ['missing build', undefined],
  ['null build', null],
  ['array build', []],
  ['string build', 'not-an-object'],
  ['missing commit', { builtAt: buildIdentity.builtAt }],
  ['missing builtAt', { commit: buildIdentity.commit }],
  ['unknown field', { ...buildIdentity, extra: true }],
  ['non-string commit', { ...buildIdentity, commit: 42 }],
  ['short commit', { ...buildIdentity, commit: 'a'.repeat(39) }],
  ['non-hex commit', { ...buildIdentity, commit: 'g'.repeat(40) }],
  ['uppercase commit', { ...buildIdentity, commit: 'A'.repeat(40) }],
  ['non-string builtAt', { ...buildIdentity, builtAt: 42 }],
  ['empty builtAt', { ...buildIdentity, builtAt: '' }],
  ['date-only builtAt', { ...buildIdentity, builtAt: '2026-10-27' }],
  ['timezone-less builtAt', { ...buildIdentity, builtAt: '2026-10-27T03:17:00' }],
  ['invalid month', { ...buildIdentity, builtAt: '2026-13-27T03:17:00Z' }],
  ['nonexistent day', { ...buildIdentity, builtAt: '2026-02-30T03:17:00Z' }],
  ['invalid hour', { ...buildIdentity, builtAt: '2026-10-27T25:17:00Z' }],
]

for (const [label, build] of invalidBuildIdentities) {
  test(`signed manifest with ${label} refuses before any gh call`, async (t) => {
    const candidate = fixture(t)
    changeManifest(candidate, (manifest) => {
      if (build === undefined) delete manifest.build
      else manifest.build = build
    })
    const calls = []
    await assert.rejects(
      publish(candidate.input, (args) => {
        calls.push(args)
        return '[]'
      }),
      /build/i,
    )
    assert.deepEqual(calls, [])
  })
}

test('nightly publication requires the protocol declared by the build source', async (t) => {
  for (const helperProtocol of [undefined, 42, '9999']) {
    const candidate = fixture(t)
    changeManifest(candidate, (manifest) => {
      manifest.helperProtocol = helperProtocol
    })
    const calls = []
    await assert.rejects(
      publish(candidate.input, (args) => {
        calls.push(args)
        return '[]'
      }),
      /manifest.helperProtocol/,
    )
    assert.deepEqual(calls, [])
  }
})

test('signed manifest build.commit must match the declared candidate before any gh call', async (t) => {
  const candidate = fixture(t)
  changeManifest(candidate, (manifest) => {
    manifest.build.commit = 'b'.repeat(40)
  })
  const calls = []
  await assert.rejects(
    publish(candidate.input, (args) => {
      calls.push(args)
      return '[]'
    }),
    /build.commit/,
  )
  assert.deepEqual(calls, [])
})

for (const platform of ['darwin', 'linux']) {
  for (const executable of ['nocx', 'nocx-server']) {
    for (const [field, value] of [
      ['Date', '2026-10-26T03:17:00Z'],
      ['Date', undefined],
      ['Commit', 'b'.repeat(40)],
    ]) {
      test(`${platform}.${executable} ${field} ${value === undefined ? 'missing' : 'mismatch'} refuses before any gh call`, async (t) => {
        const candidate = fixture(t)
        changeReport(candidate, platform, (report) => {
          if (value === undefined) delete report.executables[executable].about[field]
          else report.executables[executable].about[field] = value
        })
        const calls = []
        await assert.rejects(
          publish(candidate.input, (args) => {
            calls.push(args)
            return '[]'
          }),
          (error) => {
            assert.ok(error.message.includes(`${platform}.${executable}.About.${field}`))
            return true
          },
        )
        assert.deepEqual(calls, [])
      })
    }
  }
}

test('a later signed build time cannot replace the original packaged identity', async (t) => {
  const candidate = fixture(t)
  changeManifest(candidate, (manifest) => {
    manifest.build.builtAt = manifest.released
  })
  const calls = []
  await assert.rejects(
    publish(candidate.input, (args) => {
      calls.push(args)
      return '[]'
    }),
    /About.Date/,
  )
  assert.deepEqual(calls, [])
})

test('missing or corrupt signature refuses before any publication', async (t) => {
  const { input, dir } = fixture(t)
  const calls = []
  writeFileSync(join(dir, 'manifest.json.sig'), 'broken')
  await assert.rejects(
    publish(input, (args) => calls.push(args)),
    /signature/,
  )
  assert.deepEqual(calls, [])
})
test('changed artifact refuses naming its filename before publication', (t) => {
  const { input, dir } = fixture(t)
  writeFileSync(join(dir, 'nocx-0.8.0-darwin-universal.zip'), 'corrupt')
  assert.throws(() => decide(input), /nocx-0.8.0-darwin-universal.zip/)
})
test('wrong stamped version refuses', (t) => {
  const { input } = fixture(t)
  assert.throws(() => decide({ ...input, version: '0.9.0' }), /version/)
})
// THE VERSION COMES FROM THE OPEN MILESTONE (nocx-as4ky.1). The milestone label
// carries the line a nightly belongs to — `v0-9` is `0.9` — and the patch is the
// next one after the highest stable tag on THAT line. The line's first nightly is
// therefore publishable before the release exists, which is what lets the owner
// try the milestone's work under the number the milestone names. The third
// argument is the gate's registry: a label that parses but was never registered
// is not a milestone.
const MILESTONES = ['v0-8', 'v0-9', 'v0-9-1', 'v0-9-2', 'v0-10']
test('nextVersion takes major.minor from the open milestone', () => {
  assert.equal(
    nextVersion(
      ['v0.7.2', 'v0.8.0', 'v0.8.1', 'nightly', 'nightly-20261027-42'],
      'v0-9',
      MILESTONES,
    ),
    '0.9.0',
  )
  assert.equal(nextVersion([], 'v0-9', MILESTONES), '0.9.0')
  // A dated nightly of the same line is not a release: it never advances the patch.
  assert.equal(
    nextVersion(['v0.8.1', 'v0.9.0-nightly.202612011200', 'nightly'], 'v0-9', MILESTONES),
    '0.9.0',
  )
})

test('nextVersion advances past the stable tags of the open line and no others', () => {
  assert.equal(nextVersion(['v0.8.1', 'v0.9.0'], 'v0-9', MILESTONES), '0.9.1')
  assert.equal(
    nextVersion(
      ['v0.9.2', 'v0.8.1', 'v0.9.0', 'v0.9.1', 'v0.9.3-nightly.202612051200'],
      'v0-9',
      MILESTONES,
    ),
    '0.9.3',
  )
  // Order of the tag list is not a policy, and another line's tags are not this
  // line's history: only 0.10.x advances a 0.10 nightly.
  assert.equal(nextVersion(['v0.9.9', 'v0.10.0'], 'v0-10', MILESTONES), '0.10.1')
})

// A PATCH MILESTONE NAMES ITS TARGET PATCH (nocx-ym4tv, ADR-b9thqpb8). `v0-9-1`
// is the line 0.9 whose release IS 0.9.1: a milestone label of three parts fixes
// the patch instead of deriving it from the tags, so the nightlies that open a
// patch milestone stamp its number before the release exists. The tags stop
// owning the patch here and become a guard: a reachable release at or above the
// target means the milestone has already shipped, and a nightly that stamped the
// same number again would be a build nobody can promote.
const PATCH_MILESTONE = 'v0-9-1'
test('a patch milestone names the patch its nightlies stamp', () => {
  assert.equal(nextVersion([], PATCH_MILESTONE, MILESTONES), '0.9.1')
  assert.equal(nextVersion(['v0.8.1', 'v0.9.0'], PATCH_MILESTONE, MILESTONES), '0.9.1')
  // The patch milestone's own dated nightly is not the release it builds towards.
  assert.equal(
    nextVersion(['v0.9.0', 'v0.9.1-nightly.202612020100', 'nightly'], PATCH_MILESTONE, MILESTONES),
    '0.9.1',
  )
  // The target patch is named by the milestone, never derived from tags: tags of
  // an older line cannot move it up or down.
  assert.equal(nextVersion(['v0.7.2', 'v0.8.1'], PATCH_MILESTONE, MILESTONES), '0.9.1')
  // `v0-8-3` is a label this repository already registers and it was refused as
  // an open milestone before this rule: it now names 0.8.3 the same way.
  const registered = [...MILESTONES, 'v0-8-3']
  assert.equal(nextVersion([], 'v0-8-3', registered), '0.8.3')
  assert.throws(() => nextVersion(['v0.8.3'], 'v0-8-3', registered), /already released/)
})

// A PATCH MILESTONE ALREADY RELEASED NAMES NO VERSION (nocx-267w4): the guard
// stays, and `prepare` — not the caller — turns it into "nothing to publish",
// because the scheduled Nightly meets this state every day between a release
// and the next milestone opening.
test('a patch milestone that is already released names no version to build', () => {
  assert.throws(() => nextVersion(['v0.9.1'], PATCH_MILESTONE, MILESTONES), /already released/)
  // A release below the target is the line the patch milestone follows.
  assert.equal(nextVersion(['v0.9.0'], 'v0-9-2', MILESTONES), '0.9.2')
})

// ONLY THE MILESTONE'S OWN RELEASE IS THE NO-OP (ALX-3080). A reachable release
// strictly newer than the patch milestone is a label the channel has already
// passed — a rolled-back or stale `currentMilestone` — and a nightly of it could
// never be promoted, so it fails the plan exactly as a newer minor line does.
// Reading it as "already released" would swallow the defect into a green no-op.
test('a release strictly newer than the patch milestone fails, it is not a no-op', () => {
  for (const tag of ['v0.9.2', 'v0.10.0', 'v0.9.10', 'v1.0.0']) {
    assert.throws(
      () => nextVersion([tag], PATCH_MILESTONE, MILESTONES),
      /newer than the open patch milestone/,
      tag,
    )
    // `prepare` does not catch it either: only `NoReleaseToBuild` is a no-op.
    assert.throws(
      () =>
        prepare({
          sha: 'a'.repeat(40),
          previous: 'b'.repeat(40),
          previousVersion: '0.9.1',
          files: ['main.go'],
          tags: [tag],
          milestone: PATCH_MILESTONE,
          milestoneLabels: MILESTONES,
        }),
      /newer than the open patch milestone/,
      tag,
    )
  }
  // The exact target stays the no-op even beside an older line's tag.
  assert.throws(
    () => nextVersion(['v0.9.1', 'v0.8.9'], PATCH_MILESTONE, MILESTONES),
    /already released/,
  )
})

// THE WHOLE TAG LIST IS READ BEFORE THE ANSWER (ALX-3082). `git tag --list
// --merged` is lexicographic, not ordered by version, so the milestone's own
// release sits in it beside everything published after it. Answering the exact
// match on sight swallowed the newer release behind it — measured on `main`
// after v0.9.6, where `v0.9.1` precedes `v0.9.2` in the same list.
test('a newer release behind the milestone own tag is not masked by it', () => {
  const lists = [
    ['v0.9.0', 'v0.9.1', 'v0.9.2'],
    ['v0.9.1', 'v0.9.10'],
    ['v0.9.1', 'v0.10.0'],
    ['v0.9.1', 'v1.0.0'],
    // The newer release does not have to come after it either.
    ['v1.0.0', 'v0.9.1'],
  ]
  for (const tags of lists) {
    assert.throws(
      () => nextVersion(tags, PATCH_MILESTONE, MILESTONES),
      /newer than the open patch milestone/,
      tags.join(','),
    )
    // And `prepare` answers the same way rather than a green no-op: nothing
    // about the defect is administrative.
    assert.throws(
      () =>
        prepare({
          sha: 'a'.repeat(40),
          previous: 'b'.repeat(40),
          previousVersion: '0.9.1',
          files: ['main.go'],
          tags,
          milestone: PATCH_MILESTONE,
          milestoneLabels: MILESTONES,
        }),
      /newer than the open patch milestone/,
      tags.join(','),
    )
  }
  // Only the exact target, and nothing above it, is the no-op.
  const idle = prepare({
    sha: 'a'.repeat(40),
    previous: 'b'.repeat(40),
    previousVersion: '0.9.1',
    files: ['main.go'],
    tags: ['v0.9.0', 'v0.9.1'],
    milestone: PATCH_MILESTONE,
    milestoneLabels: MILESTONES,
  })
  assert.equal(idle.moved, false)
  assert.match(idle.reason, /already released/)
})

test('the window between a release and the next milestone is a no-op, not a red job', () => {
  const base = {
    sha: 'a'.repeat(40),
    previous: 'b'.repeat(40),
    previousVersion: '0.9.1',
    milestone: PATCH_MILESTONE,
    milestoneLabels: MILESTONES,
    tags: ['v0.9.0', 'v0.9.1'],
    files: ['main.go'],
  }
  // The milestone that named this release is still the open one: the promotion
  // is understood, and there is no next number to stamp.
  const released = prepare(base)
  assert.equal(released.moved, false)
  assert.equal(released.version, '')
  assert.match(released.reason, /already released/)

  // No milestone at all is the same administrative state, and it names no
  // version either — the plan says so instead of failing the schedule.
  for (const milestone of [undefined, null, '']) {
    const idle = prepare({ ...base, milestone })
    assert.equal(idle.moved, false, String(milestone))
    assert.match(idle.reason, /no open milestone/)
  }

  // A label that is not a version, a label the gate does not register and a
  // release newer than the open line are defects in the config, not this
  // window: they keep failing the plan.
  assert.throws(() => prepare({ ...base, milestone: 'busy-terminal' }), /is not a version label/)
  assert.throws(
    () => prepare({ ...base, milestone: 'v0-99', tags: [] }),
    /not one of the milestone labels/,
  )
  assert.throws(
    () => prepare({ ...base, milestone: 'v0-8', tags: ['v0.9.0'] }),
    /newer than the open milestone/,
  )
})

// A NO-OP STILL MAY NOT MOVE THE CHANNEL BACKWARDS (ALX-3082). The patch
// milestone no-op named no version, so `prepare` accepted a `currentMilestone`
// rolled back onto an already-released patch even when a newer nightly was
// already published. The milestone names its release whether or not there is
// anything to build, so the same floor applies to it.
test('a no-op that would move the channel backwards fails, it does not publish nothing', () => {
  const labels = [...MILESTONES, 'v0-9-6']
  const base = {
    sha: 'a'.repeat(40),
    previous: 'b'.repeat(40),
    files: ['main.go'],
    milestoneLabels: labels,
  }
  // v0.9.6 is out and a 0.10 nightly was already published, then the milestone
  // was rolled back to v0-9-6 by mistake: 0.9.6 is below what is installed.
  assert.throws(
    () =>
      prepare({
        ...base,
        previousVersion: '0.10.0',
        tags: ['v0.9.5', 'v0.9.6'],
        milestone: 'v0-9-6',
      }),
    /cannot move the channel backwards/,
  )
  // The same rollback without a published successor is the ordinary window.
  const idle = prepare({
    ...base,
    previousVersion: '0.9.6',
    tags: ['v0.9.5', 'v0.9.6'],
    milestone: 'v0-9-6',
  })
  assert.equal(idle.moved, false)
  assert.match(idle.reason, /already released/)
  // An absent milestone names no version, so there is nothing to compare: the
  // channel floor is the version branch's business and this stays a no-op.
  const absent = prepare({ ...base, previousVersion: '0.10.0', tags: [], milestone: '' })
  assert.equal(absent.moved, false)
  assert.match(absent.reason, /no open milestone/)
})

test('a patch milestone is registered like any other, and its parts are exact', () => {
  assert.throws(
    () => nextVersion([], 'v0-9-1', ['v0-8', 'v0-9', 'v0-10']),
    /not one of the milestone labels/,
  )
  assert.throws(
    () => nextVersion([], 'v0-9-9007199254740993', ['v0-9-9007199254740993']),
    /not an exactly representable version number/,
  )
})

test('prepare derives a patch milestone version and publishes it as a moved version', () => {
  const plan = prepare({
    sha: 'a'.repeat(40),
    previous: 'b'.repeat(40),
    previousVersion: '0.9.0',
    files: ['docs/a.md'],
    tags: ['v0.9.0'],
    milestone: PATCH_MILESTONE,
    milestoneLabels: MILESTONES,
  })
  // The nightlies that open the patch milestone touch documentation only, and
  // the number a person sees moves 0.9.0 -> 0.9.1: a publishable build.
  assert.equal(plan.version, '0.9.1')
  assert.equal(plan.moved, true)
})

test('a missing open milestone is a no-op and a malformed one fails', () => {
  // The absent cases are `NoReleaseToBuild` — `prepare` answers nothing to
  // publish — and the rest are defects the plan keeps failing on. A value that
  // IS present but is not a string is such a defect, not an absent milestone
  // (ALX-3080): `123`, `true`, `{}`, `[]` would otherwise skip the Nightly for
  // ever while the gate refused the same `currentMilestone`.
  for (const milestone of [undefined, null, ''])
    assert.throws(() => nextVersion(['v0.8.1'], milestone, MILESTONES), /no open milestone/)
  for (const milestone of [123, 0, true, false, {}, [], ['v0-9']])
    assert.throws(
      () => nextVersion(['v0.8.1'], milestone, MILESTONES),
      /is not a version label/,
      JSON.stringify(milestone),
    )
  // `prepare` does not turn them into a no-op either: the whole point of the
  // distinction is that a malformed config keeps the job red (ALX-3082).
  for (const milestone of [123, 0, true, false, {}, [], ['v0-9']]) {
    let thrown = null
    assert.throws(
      () =>
        prepare({
          sha: 'a'.repeat(40),
          previous: 'b'.repeat(40),
          previousVersion: '0.8.1',
          files: ['main.go'],
          tags: ['v0.8.0'],
          milestone,
          milestoneLabels: MILESTONES,
        }),
      (error) => {
        thrown = error
        return /is not a version label/.test(error.message)
      },
      JSON.stringify(milestone),
    )
    assert.equal(thrown.name, 'Error', `${JSON.stringify(milestone)} must not be a no-op`)
  }
  for (const milestone of [
    'busy-terminal',
    'v0-8-03',
    'v0-9-1-2',
    '0.9',
    'v0.9',
    'v0-09',
    'v0-',
    9,
  ])
    assert.throws(
      () => nextVersion(['v0.8.1'], milestone, MILESTONES),
      /open milestone/,
      String(milestone),
    )
})

test('an open milestone the gate does not register is refused, like a typo', () => {
  // `v0-99` parses as a version label and is nobody's milestone: the config's
  // own list says which labels exist, exactly as check.mjs refuses an
  // unregistered `currentMilestone`.
  assert.throws(
    () => nextVersion(['v0.8.1'], 'v0-99', ['v0-8', 'v0-9']),
    /not one of the milestone labels/,
  )
  for (const labels of [undefined, null, 'v0-9', ['v0-8'], [9]])
    assert.throws(
      () => nextVersion(['v0.8.1'], 'v0-9', labels),
      /not one of the milestone labels/,
      JSON.stringify(labels),
    )
})

test('a version number too large for a double is refused, not rounded', () => {
  // 9007199254740993 reads back as 9007199254740992, and the patch after
  // MAX_SAFE_INTEGER is no longer itself. Both would compare as a version
  // nobody wrote, so both fail closed.
  assert.throws(
    () => nextVersion([], 'v9007199254740993-0', ['v9007199254740993-0']),
    /not an exactly representable version number/,
  )
  assert.throws(
    () => nextVersion(['v0.9.9007199254740991'], 'v0-9', MILESTONES),
    /no exactly representable successor/,
  )
  assert.throws(
    () => compareVersions('0.9.0', '0.9.9007199254740992'),
    /not an exactly representable version number/,
  )
  assert.throws(() => compareVersions('0.9', '0.9.0'), /is not MAJOR\.MINOR\.PATCH/)
})

test('version comparison orders by major, then minor, then patch', () => {
  assert.equal(compareVersions('0.9.0', '0.8.2'), 1)
  assert.equal(compareVersions('0.9.0', '0.9.0'), 0)
  assert.equal(compareVersions('0.10.0', '0.9.9'), 1)
  assert.equal(compareVersions('0.9.1', '0.9.10'), -1)
  assert.equal(compareVersions('1.0.0', '0.99.99'), 1)
})

test('a reachable release newer than the open milestone is refused, not downgraded', () => {
  assert.throws(() => nextVersion(['v0.10.0'], 'v0-9', MILESTONES), /newer than the open milestone/)
  assert.throws(() => nextVersion(['v1.0.0'], 'v0-9', MILESTONES), /newer than the open milestone/)
  assert.throws(
    () => nextVersion(['v0.9.1', 'v1.0.0'], 'v0-9', MILESTONES),
    /newer than the open milestone/,
  )
  // Missing or unreadable tags fail closed rather than picking a lower release.
  assert.throws(() => nextVersion(undefined, 'v0-9', MILESTONES), /tags must be the tag names/)
  assert.throws(
    () => nextVersion(['v0.8', 'v0.8.0'], 'v0-9', MILESTONES),
    /unreadable release tag v0\.8/,
  )
})

// THE SIGNED-HELPER STORE'S TAGS ARE READABLE TAGS (2026-12-05). The store
// publishes a prerelease per shard, they point at main commits, and
// `git tag --list --merged <sha>` hands every one of them to this rule — which
// refuses a tag it cannot classify, by design. Measured: the first scheduled
// Nightly after the store's initialization died in `prepare` with "unreadable
// release tag darwin-helper-store", so no nightly could publish at all rather
// than one build failing. The skip is exact: the store's own name and its
// six-digit shards, nothing that merely resembles them.
test('the signed-helper store tags are skipped, and near misses are not', () => {
  const tags = ['v0.8.1', 'v0.9.2', 'nightly', 'darwin-helper-store']
  assert.equal(nextVersion(tags, 'v0-9', MILESTONES), '0.9.3')
  assert.equal(
    nextVersion([...tags, 'darwin-helper-store-000001'], 'v0-9', MILESTONES),
    '0.9.3',
    'a rotated shard is the same kind of tag',
  )
  for (const near of ['darwin-helper-store-1', 'darwin-helper-store-x', 'darwin-helper-stor'])
    assert.throws(
      () => nextVersion([...tags, near], 'v0-9', MILESTONES),
      /unreadable release tag/,
      `${near} is not a store tag and must still fail closed`,
    )
})

// THE TAG AND THE TITLE NAME THE BUILD (nocx-vh2hr.1.17). The suffix is the
// UTC minute of the signed build instant — the same number internal/version
// stamps into the binary, macOS CFBundleVersion, and the update notice — so a
// reader can tell two nightlies of one version apart from the list alone.
test('a dated tag and its title carry the signed build number', () => {
  assert.equal(buildNumberOf('2026-11-02T11:01:00Z'), '202611021101')
  assert.equal(nightlyTag('0.8.1', '202611021101'), 'v0.8.1-nightly.202611021101')
  assert.equal(nightlyTitle('0.8.1', '202611021101'), 'nocx 0.8.1 nightly · build 202611021101')
  // Only a canonical UTC-second instant has a number; a guessed one does not.
  for (const instant of [
    'unknown',
    '',
    '2026-11-02',
    '2026-11-02T11:01:00',
    '2026-11-02T11:01:00.500Z',
  ])
    assert.equal(buildNumberOf(instant), '', instant)
  assert.throws(() => nightlyTag('0.8', '202611021101'), /MAJOR\.MINOR\.PATCH/)
  assert.throws(() => nightlyTag('0.8.1', '2026-11-02'), /build number/)
})

test('the tag must number the signed build time, not another build of the version', (t) => {
  const candidate = fixture(t)
  // The URLs and the tag travel together — the real builder takes both from one
  // variable — so the case that matters is a signed manifest for the 03:17Z
  // build offered under a tag that numbers 03:25Z.
  changeManifest(candidate, (manifest) => {
    const wrong = 'v0.8.0-nightly.202610270325'
    manifest.notesUrl = `https://github.com/shady2k/nocx/releases/tag/${wrong}`
    for (const artifact of manifest.artifacts)
      artifact.url = artifact.url.replace(candidate.input.tag, wrong)
  })
  assert.throws(
    () => decide({ ...candidate.input, tag: 'v0.8.0-nightly.202610270325' }),
    /does not number this build: the signed build time gives v0\.8\.0-nightly\.202610270317/,
  )
})

test('a publish titles the dated copy and the alias by the build, never by a run id', async (t) => {
  const { input } = fixture(t)
  const calls = []
  await publish(input, (args) => {
    calls.push(args)
    if (args[0] === 'api') return JSON.stringify([[]])
    return ''
  })
  const dated = calls.find((c) => c[0] === 'release' && c[1] === 'create' && c[2] === input.tag)
  assert.equal(dated[dated.indexOf('--title') + 1], 'nocx 0.8.0 nightly · build 202610270317')
  assert.ok(dated.includes('--prerelease') && dated.includes('--latest=false'))
  const alias = calls.find((c) => c[0] === 'release' && c[1] === 'create' && c[2] === 'nightly')
  assert.equal(alias[alias.indexOf('--title') + 1], 'Nightly')
  assert.ok(alias.includes('--latest=false'))
})

test('notes list what changed for a user, each bullet linked to its pull request', async (t) => {
  const { input } = fixture(t)
  const calls = []
  await publish(input, (args) => {
    calls.push(args)
    if (args[0] === 'api') return JSON.stringify([[]])
    return ''
  })
  const dated = calls.find((c) => c[0] === 'release' && c[1] === 'create' && c[2] === input.tag)
  const notes = dated[dated.indexOf('--notes') + 1]
  assert.match(notes, /^`nocx 0\.8\.0` nightly, build 202610270317, from main at a{40}\./)
  assert.match(notes, /Changes since nightly-20261026-41:/)
  assert.match(notes, /## What changed/)
  assert.match(
    notes,
    /- The update check no longer loses the manifest URL\. \(\[#41\]\(https:\/\/github\.com\/shady2k\/nocx\/pull\/41\)\)/,
  )
  assert.match(
    notes,
    /- The update notice names the build you are running\. \(\[#41\]\(https:\/\/github\.com\/shady2k\/nocx\/pull\/41\)\)/,
  )
  assert.match(notes, /<summary>Technical changes<\/summary>/)
  assert.match(
    notes,
    /- Refactor the nightly publisher \(\[#42\]\(https:\/\/github\.com\/shady2k\/nocx\/pull\/42\)\)/,
  )
  // A merge subject says which branch landed, not what changed, and never
  // reaches the notes when the pull request is known.
  assert.doesNotMatch(notes, /Merge pull request/)
  // The moving alias serves the same build and says the same thing.
  const alias = calls.find((c) => c[0] === 'release' && c[1] === 'create' && c[2] === 'nightly')
  assert.equal(alias[alias.indexOf('--notes') + 1], notes)
})

test('a carried commit keeps the parsed bullets and drops the body', () => {
  const entry = nightlyCommit({
    sha: 'a'.repeat(40),
    subject: 'Merge pull request #7 from shady2k/pty-fix',
    pull: {
      number: 7,
      title: 'Keep the terminal open',
      body: '## What changes for you\r\n\r\n- One user change.\r\n- Another user change.\r\n\r\n## Reviewer notes\r\n- not carried\r\n',
    },
  })
  assert.deepEqual(entry, {
    sha: 'a'.repeat(40),
    subject: 'Merge pull request #7 from shady2k/pty-fix',
    pull: {
      number: 7,
      title: 'Keep the terminal open',
      bullets: ['One user change.', 'Another user change.'],
    },
  })
  assert.equal(JSON.stringify(entry).includes('Reviewer notes'), false)
  assert.equal(nightlyCommit({ sha: 'b'.repeat(40), subject: 'chore: x', pull: null }).pull, null)
  // An empty section is no section, and its body does not travel either.
  assert.deepEqual(
    nightlyCommit({
      sha: 'c'.repeat(40),
      subject: 'Merge pull request #8 from x',
      pull: {
        number: 8,
        title: 'Empty section',
        body: '## What changes for you\n\n## Notes\n- internal\n',
      },
    }).pull.bullets,
    [],
  )
})

test('a range of 200 long-bodied pull requests carries less than 128 KiB', () => {
  const body = '## What changes for you\r\n\r\n- One user change.\r\n\r\n' + 'x'.repeat(100 * 1024)
  const entries = Array.from({ length: 200 }, (_, i) =>
    nightlyCommit({
      sha: String(i).padStart(40, '0'),
      subject: `Merge pull request #${i + 1} from branch`,
      pull: { number: i + 1, title: `Pull request ${i + 1}`, body },
    }),
  )
  const carried = JSON.stringify(entries)
  assert.ok(
    Buffer.byteLength(carried) < 128 * 1024,
    `carried payload is ${Buffer.byteLength(carried)} bytes`,
  )
  assert.equal(carried.includes('x'.repeat(1024)), false)
})

test('release notes name the build, the comparison point and what changed in plain words', () => {
  const notes = releaseNotes({
    version: '0.8.1',
    build: '202611021101',
    sha: 'a'.repeat(40),
    previous: 'v0.8.1-nightly.202611011830',
    commits: [
      {
        sha: 'b'.repeat(40),
        subject: 'Merge pull request #7 from shady2k/pty-fix',
        pull: {
          number: 7,
          title: 'Keep the terminal open',
          bullets: ['The terminal stays open when a program exits.'],
        },
      },
      { sha: 'd'.repeat(40), subject: 'fix(pty): keep the slave open', pull: null },
    ],
  })
  assert.equal(
    notes,
    [
      '`nocx 0.8.1` nightly, build 202611021101, from main at ' + 'a'.repeat(40) + '.',
      '',
      'Changes since v0.8.1-nightly.202611011830:',
      '',
      '## What changed',
      '',
      '- The terminal stays open when a program exits. ([#7](https://github.com/shady2k/nocx/pull/7))',
      '',
      '<details>',
      '<summary>Technical changes</summary>',
      '',
      '- fix(pty): keep the slave open ([`ddddddd`](https://github.com/shady2k/nocx/commit/' +
        'd'.repeat(40) +
        '))',
      '',
      '</details>',
    ].join('\n'),
  )
  assert.doesNotMatch(notes, /Merge pull request/)
})

test('the first nightly reads as today: no comparison, no empty sections', () => {
  assert.equal(
    releaseNotes({ version: '0.8.1', build: '202611021101', sha: 'a'.repeat(40), previous: null }),
    '`nocx 0.8.1` nightly, build 202611021101, from main at ' +
      'a'.repeat(40) +
      '.\n\nThis is the first dated nightly on the channel: there is no build to compare with.',
  )
})

test('the what-changes heading is exact, tolerates CRLF and stops at the next heading', () => {
  assert.deepEqual(
    parseWhatChangesForYou(
      'Intro\r\n\r\n## What changes for you\r\n\r\n- One user change.\r\n- Two user changes.\r\n\r\n## Reviewer notes\r\n- Not a user change.\r\n',
    ),
    ['One user change.', 'Two user changes.'],
  )
  // Heading matched exactly: another level, another suffix and a different
  // bullet marker are not the section.
  assert.deepEqual(parseWhatChangesForYou('### What changes for you\n\n- One\n'), [])
  assert.deepEqual(parseWhatChangesForYou('## What changes for you?\n\n- One\n'), [])
  assert.deepEqual(parseWhatChangesForYou('## What changes for you\n\n* One\n- Two\n'), ['Two'])
  assert.deepEqual(parseWhatChangesForYou('## What changes for you\n\n## Details\n- One\n'), [])
})

test('a pull request without bullets and a direct commit are technical changes', () => {
  const notes = releaseNotes({
    version: '0.8.1',
    build: '202611021101',
    sha: 'a'.repeat(40),
    previous: 'v0.8.1-nightly.202611011830',
    commits: [
      {
        sha: 'b'.repeat(40),
        subject: 'Merge pull request #8 from shady2k/tidy',
        pull: { number: 8, title: 'Tidy the workflow', bullets: [] },
      },
      {
        sha: 'c'.repeat(40),
        subject: 'Merge pull request #9 from shady2k/deps',
        pull: { number: 9, title: 'Drop an unused dependency', bullets: [] },
      },
      { sha: 'd'.repeat(40), subject: 'chore: refresh the lockfile', pull: null },
    ],
  })
  assert.match(notes, /This build has only technical changes\./)
  assert.doesNotMatch(notes, /## What changed/)
  assert.match(notes, /- Tidy the workflow \(\[#8\]/)
  assert.match(notes, /- Drop an unused dependency \(\[#9\]/)
  assert.match(notes, /- chore: refresh the lockfile \(\[`ddddddd`\]/)
  assert.doesNotMatch(notes, /Merge pull request/)
})

test('a pull request reached by several commits is listed once', () => {
  const pull = {
    number: 10,
    title: 'One change',
    bullets: ['One user change.'],
  }
  const notes = releaseNotes({
    version: '0.8.1',
    build: '202611021101',
    sha: 'a'.repeat(40),
    previous: 'v0.8.1-nightly.202611011830',
    commits: [
      { sha: 'b'.repeat(40), subject: 'Merge pull request #10 from a', pull },
      { sha: 'c'.repeat(40), subject: 'Merge pull request #10 from a again', pull },
    ],
  })
  assert.equal((notes.match(/One user change\./g) || []).length, 1)
  assert.equal((notes.match(/pull\/10/g) || []).length, 1)
})

test('notes for the first dated nightly say there is nothing to compare with', async (t) => {
  const { input } = fixture(t)
  const calls = []
  await publish({ ...input, previous: null, commits: [] }, (args) => {
    calls.push(args)
    if (args[0] === 'api') return JSON.stringify([[]])
    return ''
  })
  const dated = calls.find((c) => c[0] === 'release' && c[1] === 'create' && c[2] === input.tag)
  assert.match(dated[dated.indexOf('--notes') + 1], /first dated nightly/)
})

test('dated releases are read newest first in both spellings, drafts and stables excluded', () => {
  const releases = [
    {
      tag_name: 'nightly-20261025-40',
      prerelease: true,
      draft: false,
      published_at: '2026-10-25T03:20:00Z',
    },
    {
      tag_name: 'v0.8.1-nightly.202610270317',
      prerelease: true,
      draft: false,
      published_at: '2026-10-27T03:30:00Z',
    },
    {
      tag_name: 'nightly-20261026-41',
      prerelease: true,
      draft: true,
      published_at: '2026-10-26T03:20:00Z',
    },
    { tag_name: 'nightly', prerelease: true, draft: false, published_at: '2026-10-27T03:30:00Z' },
    { tag_name: 'v0.8.0', prerelease: false, draft: false, published_at: '2026-10-21T03:30:00Z' },
    {
      tag_name: 'not-a-nightly',
      prerelease: true,
      draft: false,
      published_at: '2026-10-24T03:30:00Z',
    },
  ]
  assert.deepEqual(
    datedNightlyTags(releases).map((r) => r.tag_name),
    ['v0.8.1-nightly.202610270317', 'nightly-20261025-40'],
  )
  assert.ok(isDatedNightly('v0.8.1-nightly.202610270317'))
  assert.ok(isDatedNightly('nightly-20261026-41'))
  assert.ok(!isDatedNightly('nightly'))
  assert.ok(!isDatedNightly('v0.8.0'))
})

test('nightly tags of any line are skipped, and a near-miss still fails', () => {
  // A nightly tag sorts above the stable tags of its minor in a plain version
  // sort; counting it would name a version no stable release will carry.
  assert.equal(nextVersion(['v0.8.0', 'v0.8.1-nightly.202610270317'], 'v0-9', MILESTONES), '0.9.0')
  assert.equal(
    nextVersion(['v0.8.1', 'v0.8.0', 'v0.9.0-nightly.202610270317'], 'v0-9', MILESTONES),
    '0.9.0',
  )
  // A near-miss is still unreadable: the dated rule is exact.
  assert.throws(
    () => nextVersion(['v0.9.0-nightly.2026'], 'v0-9', MILESTONES),
    /unreadable release tag/,
  )
})

test('prepare distinguishes moved, unchanged, and supporting-only commits', () => {
  const base = {
    sha: 'a'.repeat(40),
    previous: 'b'.repeat(40),
    milestone: 'v0-9',
    milestoneLabels: MILESTONES,
    tags: ['v0.8.0', 'nightly-20261027-42', 'v0.8.1-nightly.202610270317'],
  }
  assert.equal(prepare({ ...base, files: ['main.go'] }).moved, true)
  assert.equal(prepare({ ...base, previous: base.sha, files: [] }).moved, false)
  assert.equal(prepare({ ...base, files: ['docs/a.md', '.beads/issues.jsonl'] }).moved, false)
  assert.equal(prepare({ ...base, previous: null, files: [] }).moved, true)
  assert.throws(() => prepare({ ...base, files: [] }), /empty diff/)
})

// THE NIGHTLY THAT PUBLISHES A VERSION CARRIES THAT VERSION'S RELEASE TEXT
// (nocx-nr71z). A promotion refuses a candidate whose commit has no
// `docs/release-notes/v<version>.md` and no README status line naming it at
// that commit (ADR-gvnw2nv8); a predicate that refused to build for
// documentation alone left a version whose notes merge last unpromotable.
// Measured 2026-12-06: `v0.9.4` was released in `df4eebd6f`, its notes merged
// in `5712fa6d7`, and the diff between them is documentation only — two green
// Nightly runs answered `moved:false` and no candidate existed to promote.
test('prepare publishes the release notes of the version it would publish', () => {
  const base = {
    sha: 'a'.repeat(40),
    previous: 'b'.repeat(40),
    previousVersion: '0.9.1',
    milestone: PATCH_MILESTONE,
    milestoneLabels: MILESTONES,
    tags: ['v0.9.0'],
  }
  // The version does not move and nothing product-shaped changed, but the notes
  // of the version this build would publish arrived: that build has to exist,
  // or the promotion has no commit to read its release text from.
  assert.equal(
    prepare({
      ...base,
      files: ['README.md', 'docs/release-notes/v0.9.1.md'],
    }).moved,
    true,
  )
  // Notes of a version this build is not publishing are service files, and the
  // README status line alone is not the release's text: the notes file is the
  // signal, so a docs-only commit that changes neither stays a no-op.
  assert.equal(prepare({ ...base, files: ['docs/release-notes/v0.9.0.md'] }).moved, false)
  assert.equal(prepare({ ...base, files: ['README.md', 'docs/a.md'] }).moved, false)
})

// A VERSION BUMP IS A PUBLISHABLE CHANGE (nocx-as4ky.1). The nightlies that
// open a milestone change only documentation and config, yet the number a
// person sees in the update notice moves 0.8.2 -> 0.9.0; a plan that read
// "supporting files only" as nothing to do would never publish that build.
test('prepare publishes a version that moved even when no product file did', () => {
  const base = {
    sha: 'a'.repeat(40),
    previous: 'b'.repeat(40),
    milestone: 'v0-9',
    milestoneLabels: MILESTONES,
    tags: ['v0.8.0', 'v0.8.1'],
  }
  assert.equal(
    prepare({ ...base, previousVersion: '0.8.2', files: ['docs/a.md'] }).moved,
    true,
    'a plan that opens 0.9.0 in service files only is still a published build',
  )
  assert.equal(
    prepare({ ...base, previousVersion: '0.9.0', files: ['docs/a.md'] }).moved,
    false,
    'the same version over service files alone is not a build',
  )
  // No previous nightly is still a first build, whatever the diff says.
  assert.equal(prepare({ ...base, previous: null, previousVersion: null, files: [] }).moved, true)
})

test('prepare refuses a nightly of the channel below the last published one', () => {
  // currentMilestone moved back to v0-8 after 0.9.0 shipped: 0.8.2 is a
  // downgrade of the channel, not a build, and an operator fixes the milestone.
  assert.throws(
    () =>
      prepare({
        sha: 'a'.repeat(40),
        previous: 'b'.repeat(40),
        previousVersion: '0.9.0',
        files: ['main.go'],
        tags: ['v0.8.1'],
        milestone: 'v0-8',
        milestoneLabels: MILESTONES,
      }),
    /lower than the last published nightly 0\.9\.0/,
  )
  // A previous version in the wrong shape is refused before any comparison.
  for (const previousVersion of ['0.9', 'v0.9.0', '', '0.9.0-rc1']) {
    assert.throws(
      () =>
        prepare({
          sha: 'a'.repeat(40),
          previous: 'b'.repeat(40),
          previousVersion,
          files: ['main.go'],
          tags: [],
          milestone: 'v0-9',
          milestoneLabels: MILESTONES,
        }),
      /previous nightly version/,
      String(previousVersion),
    )
  }
})

test('prepare requires a registered open milestone, like the gate does', () => {
  for (const milestoneLabels of [undefined, null, 'v0-9', ['v0-8']])
    assert.throws(
      () =>
        prepare({
          sha: 'a'.repeat(40),
          previous: null,
          files: [],
          tags: [],
          milestone: 'v0-99',
          milestoneLabels,
        }),
      /not one of the milestone labels/,
      JSON.stringify(milestoneLabels),
    )
})
test('publication failure does not move nightly tag', async (t) => {
  const { input } = fixture(t)
  const calls = []
  await assert.rejects(
    publish(input, (args) => {
      calls.push(args)
      throw Error('upload failed')
    }),
    /upload failed/,
  )
  assert.equal(calls.length, 1)
})

test('a rejected helper store candidate does not create a dated Nightly', async (t) => {
  const { input } = fixture(t)
  input.beforeDated = () => {
    throw new Error('stored Darwin helper is missing')
  }
  await assert.rejects(
    publish(input, () => assert.fail('no release may be changed')),
    /stored Darwin helper is missing/,
  )
})

// Static wiring checks supplement, never replace, the executed decisions above.
test('prepare derives the version from the open milestone and the tags, not from VERSION', () => {
  const plan = prepare({
    sha: 'a'.repeat(40),
    previous: null,
    files: [],
    milestone: 'v0-9',
    milestoneLabels: MILESTONES,
    tags: ['v0.8.0'],
  })
  assert.equal(plan.version, '0.9.0')
  // A version handed in beside them is not a second source: the milestone and
  // the tags are.
  const after = prepare({
    sha: 'a'.repeat(40),
    previous: null,
    files: [],
    milestone: 'v0-8',
    milestoneLabels: MILESTONES,
    tags: ['v0.8.1', 'v0.8.0'],
    version: '0.0.0',
  })
  assert.equal(after.version, '0.8.2')
})

test('the nightly workflow reads the open milestone, its reachable tags, and no VERSION file', () => {
  const workflow = readFileSync(
    new URL('../.github/workflows/nightly.yml', import.meta.url),
    'utf8',
  )
  assert.match(
    workflow,
    /const milestoneConfig = JSON\.parse\(readFileSync\('scripts\/tracker\/milestones\.json', 'utf8'\)\)/,
  )
  assert.match(workflow, /git\(\['tag', '--list', '--merged', sha\]\)/)
  assert.match(workflow, /prepare\(\{[^}]*tags/s)
  assert.match(workflow, /prepare\(\{[^}]*milestone/s)
  // The plan passes the whole config: the open milestone owns MAJOR.MINOR and
  // the same config's registry says which labels are milestones at all.
  assert.match(workflow, /prepare\(\{[^}]*milestone: milestoneConfig\.currentMilestone/s)
  assert.match(workflow, /prepare\(\{[^}]*milestoneLabels: milestoneConfig\.milestoneLabels/s)
  assert.match(workflow, /prepare\(\{[^}]*previousVersion/s)
  // The last published nightly's version is read from ITS signed provenance,
  // beside the sha, and is the floor this plan must not go below.
  assert.match(
    workflow,
    /const prev = verifyFile\('previous-nightly', 'nightly\.json', releaseKeys\('internal\/update\/keyring\.go'\)\)/,
  )
  assert.match(workflow, /previousVersion = prev\.version/)
  assert.match(workflow, /fetch-tags: true/)
  assert.doesNotMatch(workflow, /readFileSync\('VERSION'/)
  // A dry run exercises the build path, but only for a plan that named a
  // version: forcing `moved` out of an empty version hands `release-build.yml`
  // a release called nothing (ALX-3080, ALX-3082).
  assert.match(
    workflow,
    /if \(process\.env\.DRY_RUN === 'true' && plan\.version\) plan\.moved = true;/,
  )
  assert.doesNotMatch(workflow, /if \(process\.env\.DRY_RUN === 'true'\) plan\.moved = true;/)
  // Nightly and promotion must not run at the same time: both are in one
  // concurrency group that queues rather than cancels.
  assert.match(workflow, /concurrency:\s*\n\s*group: nocx-release/)
  assert.match(workflow, /cancel-in-progress: false/)
  const release = readFileSync(new URL('../.github/workflows/release.yml', import.meta.url), 'utf8')
  assert.match(release, /concurrency:\s*\n\s*group: nocx-release/)
  assert.match(release, /cancel-in-progress: false/)
  assert.doesNotMatch(release, /promotion-github\.mjs bump/)
})

// THE WORKFLOW DOES NOT INVENT A SECOND ANSWER (nocx-vh2hr.1.17). The tag comes
// from the build that stamps the instant, the proofs read the module's own
// predicate, and nothing selects nightlies by a tag prefix written by hand.
test('the tag is made where the build instant is stamped, and the proofs read it from there', () => {
  const nightly = readFileSync(new URL('../.github/workflows/nightly.yml', import.meta.url), 'utf8')
  const build = readFileSync(
    new URL('../.github/workflows/release-build.yml', import.meta.url),
    'utf8',
  )
  // One instant, and the tag derived from it beside the number it numbers.
  assert.match(build, /build_number="\$\(date -u -d "\$build_date" \+%Y%m%d%H%M\)"/)
  assert.match(build, /tag="v\$\{VERSION\}-nightly\.\$\{build_number\}"/)
  assert.match(
    build,
    /^ {4}outputs:\n {6}tag:\n {8}description:[^\n]*\n {8}value: \$\{\{ jobs\.validate\.outputs\.tag \}\}$/m,
  )
  assert.doesNotMatch(build, /inputs\.release-tag/)
  // The nightly plan decides moved/version and never a tag.
  assert.doesNotMatch(nightly, /needs\.prepare\.outputs\.tag/)
  assert.match(nightly, /RELEASE_TAG: \$\{\{ needs\.build\.outputs\.tag \}\}/)
  assert.match(nightly, /PUBLISHED_TAG: \$\{\{ needs\.build\.outputs\.tag \}\}/)
  // Both proofs select the pair with the publication module, in both spellings.
  assert.equal((nightly.match(/node scripts\/publish-nightly\.mjs dated-tags/g) || []).length, 2)
  assert.doesNotMatch(nightly, /startswith\("nightly-"\)/)
  // The notes are the pull requests of the first-parent commits since the
  // previous nightly. A failed lookup is not caught, so the plan step fails
  // rather than publishing notes that silently lost a change.
  assert.match(nightly, /git\(\['log', '--first-parent', '--format=%H%x09%s'/s)
  assert.match(nightly, /commits=\$\{JSON\.stringify\(commits\)\}/)
  // A null previous is an empty output, never the string "null" a step would
  // read back as a tag.
  assert.match(nightly, /\$\{key\}=\$\{value \?\? ''\}/)
})

test('the plan resolves every commit to its pull request and fails when a lookup fails', () => {
  const nightly = readFileSync(new URL('../.github/workflows/nightly.yml', import.meta.url), 'utf8')
  // The plan step asks GitHub for the pull request of every first-parent
  // commit, and carries only the parsed bullets: a job output and an
  // environment variable are bounded, and the body is never read again.
  assert.match(
    nightly,
    /gh\(\['api', `repos\/\{owner\}\/\{repo\}\/commits\/\$\{commit\}\/pulls`\]\)/,
  )
  assert.match(
    nightly,
    /import \{[^}]*nightlyCommit[^}]*\} from '\.\/scripts\/publish-nightly\.mjs'/,
  )
  assert.match(
    nightly,
    /nightlyCommit\(\{ sha: commit, subject: subject\.join\('\\t'\), pull: pulls\[0\] \}\)/,
  )
  // execFileSync throws on a failed lookup and nothing catches it, so the
  // plan step fails instead of publishing notes with a change missing.
  const start = nightly.indexOf('- id: plan')
  const end = nightly.indexOf('\n          JS\n', start)
  assert.ok(start >= 0 && end > start, 'the plan step script must be present')
  const plan = nightly.slice(start, end)
  assert.doesNotMatch(plan, /catch/)
  // The raw body is passed to nightlyCommit and never shaped into the entry.
  assert.doesNotMatch(plan, /body: pull\.body/)
  // The job's token must be allowed to read pull requests, or every lookup
  // fails.
  const prepare = nightly.slice(nightly.indexOf('  prepare:'), nightly.indexOf('  build:'))
  assert.match(prepare, /pull-requests: read/)
})

test('the pull request template asks for the user-facing section', () => {
  const template = readFileSync(
    new URL('../.github/pull_request_template.md', import.meta.url),
    'utf8',
  )
  assert.match(template, /^## What changes for you$/m)
})

test('nightly workflow calls the shared build without CI or Homebrew and gates unchanged main', () => {
  const workflow = readFileSync(
    new URL('../.github/workflows/nightly.yml', import.meta.url),
    'utf8',
  )
  assert.match(workflow, /cron:/)
  assert.match(workflow, /if: needs.prepare.outputs.moved == 'true'/)
  assert.match(workflow, /uses: \.\/\.github\/workflows\/release-build.yml/)
  assert.doesNotMatch(workflow, /uses:.*ci.yml|HOMEBREW_TAP_TOKEN|Casks\//i)
  const build = readFileSync(
    new URL('../.github/workflows/release-build.yml', import.meta.url),
    'utf8',
  )
  assert.doesNotMatch(build, /uses:.*ci.yml/)
  assert.match(build, /scripts\/appimage\/verify-appimage.sh/)
  assert.match(build, /go run \.\/cmd\/manifest-sign -verify/)
})

test('deliberately broken About.Wails refuses naming field before any gh call', async (t) => {
  const { input, dir } = fixture(t)
  const calls = []
  const file = join(dir, 'verified-darwin.json')
  const report = JSON.parse(readFileSync(file, 'utf8'))
  report.executables.nocx.about.Wails = 'unknown'
  writeFileSync(file, JSON.stringify(report))
  await assert.rejects(
    publish(input, (args) => calls.push(args)),
    /About.Wails/,
  )
  assert.deepEqual(calls, [])
})
// THE NEWEST THREE DATED NIGHTLIES SURVIVE (nocx-vh2hr.1.17): this build, the
// previous one the update proof updates FROM, and one spare. The old
// nightly-<date>-<run> tags are in this list because they are what the first
// run under the new scheme has to retire.
test('retention keeps the three newest dated copies in both tag spellings', async (t) => {
  const { input } = fixture(t)
  const calls = []
  const releases = [
    { tag_name: 'nightly-20261026-41', prerelease: true, published_at: '2026-10-26T03:20:00Z' },
    { tag_name: 'nightly-20261025-40', prerelease: true, published_at: '2026-10-25T03:20:00Z' },
    { tag_name: 'nightly-20261024-39', prerelease: true, published_at: '2026-10-24T03:20:00Z' },
    { tag_name: 'nightly-20261023-38', prerelease: true, published_at: '2026-10-23T03:20:00Z' },
    {
      tag_name: 'v0.8.0-nightly.202610221830',
      prerelease: true,
      published_at: '2026-10-22T18:30:00Z',
    },
    { tag_name: 'nightly', prerelease: true, published_at: '2026-10-27T03:30:00Z' },
    { tag_name: 'v0.7.2', prerelease: false, published_at: '2026-10-20T03:30:00Z' },
    { tag_name: 'v0.8.0', prerelease: false, published_at: '2026-10-21T03:30:00Z' },
  ]
  await publish(input, (args) => {
    calls.push(args)
    if (args[0] === 'api') return JSON.stringify([releases])
    // The moving alias is replaced by the same publish; its backup is real.
    if (args[1] === 'download')
      cpSync(input.dir, args[args.indexOf('--dir') + 1], { recursive: true })
    return ''
  })
  const deleted = calls.filter((c) => c[1] === 'delete' && c[2] !== 'nightly').map((c) => c[2])
  // Kept: this build, 20261026-41 (the proof's previous) and 20261025-40.
  assert.deepEqual(deleted.sort(), [
    'nightly-20261023-38',
    'nightly-20261024-39',
    'v0.8.0-nightly.202610221830',
  ])
  // The proof's previous build is the second newest and is never deleted.
  assert.ok(!deleted.includes('nightly-20261026-41'))
})

test('a nightly that is the only dated copy deletes nothing', async (t) => {
  const { input } = fixture(t)
  const calls = []
  const releases = [
    { tag_name: 'v0.8.0', prerelease: false, published_at: '2026-10-21T03:30:00Z' },
    { tag_name: 'nightly', prerelease: true, published_at: '2026-10-27T03:30:00Z' },
  ]
  await publish(input, (args) => {
    calls.push(args)
    if (args[0] === 'api') return JSON.stringify([releases])
    if (args[1] === 'download')
      cpSync(input.dir, args[args.indexOf('--dir') + 1], { recursive: true })
    return ''
  })
  assert.deepEqual(
    calls.filter((c) => c[1] === 'delete' && c[2] !== 'nightly'),
    [],
  )
})

test('undeclared nightly.json-prefixed file is refused', (t) => {
  const { input, dir } = fixture(t)
  writeFileSync(join(dir, 'nightly.json.exe'), 'undeclared')
  assert.throws(() => decide(input), /nightly.artifacts/)
})
test('failed alias replacement restores the previous signed nightly', async (t) => {
  const { input, dir } = fixture(t)
  const calls = []
  const prior = { tag_name: 'nightly', name: 'Old Nightly', body: 'previous', draft: false }
  let creates = 0
  await assert.rejects(
    publish(input, (args) => {
      calls.push(args)
      if (args[0] === 'api') return JSON.stringify([[prior]])
      if (args[1] === 'download') {
        cpSync(dir, args[args.indexOf('--dir') + 1], { recursive: true })
        return ''
      }
      if (args[1] === 'create' && args[2] === 'nightly' && ++creates === 1)
        throw Error('GitHub upload failed')
      return ''
    }),
    /previous signed nightly restored/,
  )
  assert.equal(creates, 2)
  assert.equal(calls.at(-1)[2], 'nightly')
  assert.ok(calls.at(-1).includes('Old Nightly'))
})

test('landing page stamps stable tags only, not the newer nightly aliases', () => {
  const result = execFileSync('bash', ['scripts/latest-stable-tag.sh'], {
    input:
      'nightly\nnightly-20261027-42\nv0.8.1-nightly.202611021101\nv0.7.2\nv0.8.0-rc.1\nv0.6.1\nv0.10.0\n',
    encoding: 'utf8',
  })
  assert.equal(result.trim(), 'v0.10.0')
})
test('lost landing-page release and CTA markers refuse publication', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'nocx-site-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  cpSync('scripts', join(dir, 'scripts'), { recursive: true })
  cpSync('site', join(dir, 'site'), { recursive: true })
  const run = () => spawnSync('bash', [join(dir, 'scripts/check-site.sh')], { encoding: 'utf8' })
  assert.equal(run().status, 0)
  const page = join(dir, 'site/index.html')
  writeFileSync(
    page,
    readFileSync(page, 'utf8')
      .replaceAll('data-released', 'lost-released')
      .replaceAll('<span data-version>', '<span lost-version>'),
  )
  const result = run()
  assert.equal(result.status, 1)
  assert.match(result.stdout, /no <span data-released>/)
  assert.match(result.stdout, /no <span data-version>/)
})

test('partial alias delete failure still restores the old tag and signed release', async (t) => {
  const { input, dir } = fixture(t)
  const calls = []
  let removed = false
  const prior = { tag_name: 'nightly', name: 'Previous', draft: false }
  await assert.rejects(
    publish(input, (args) => {
      calls.push(args)
      if (args[0] === 'api' && args[1] === '--paginate')
        return JSON.stringify([[...(removed ? [] : [prior])]])
      if (args[0] === 'api') return '[]'
      if (args[1] === 'download') {
        cpSync(dir, args.at(-1), { recursive: true })
        return ''
      }
      if (args[1] === 'delete') {
        removed = true
        throw Error('response lost after deletion')
      }
      return ''
    }),
    /previous signed nightly restored/,
  )
  assert.ok(
    calls.some(
      (args) => args.includes('ref=refs/tags/nightly') && args.includes(`sha=${input.sha}`),
    ),
  )
  assert.ok(calls.at(-1).includes('Previous'))
})

test('new workflows admit branch dry runs and Linux-first iteration, never branch publication', () => {
  for (const name of ['nightly', 'release-build']) {
    const yaml = readFileSync(new URL(`../.github/workflows/${name}.yml`, import.meta.url), 'utf8')
    assert.match(yaml, /workflow_dispatch:/)
    assert.match(yaml, /dry-run:/)
    assert.match(yaml, /linux-only:/)
  }
  const yaml = readFileSync(new URL('../.github/workflows/nightly.yml', import.meta.url), 'utf8')
  assert.match(yaml, /authorize\(/)
})

test('branch publication is refused while branch Linux dry run is allowed', () => {
  assert.throws(
    () => authorize({ ref: 'refs/heads/feature', dryRun: false, linuxOnly: false }),
    /requires main/,
  )
  assert.throws(
    () => authorize({ ref: 'refs/heads/main', dryRun: false, linuxOnly: true }),
    /requires both platforms/,
  )
  assert.deepEqual(authorize({ ref: 'refs/heads/feature', dryRun: true, linuxOnly: true }), {
    publish: false,
  })
  assert.deepEqual(authorize({ ref: 'refs/heads/main', dryRun: false, linuxOnly: false }), {
    publish: true,
  })
})

for (const location of ['runner temp', 'sibling temp', 'caller override']) {
  test(`AppImage verification evidence uses ${location}, outside dist`, (t) => {
    const root = mkdtempSync(join(tmpdir(), 'appimage-evidence-'))
    t.after(() => rmSync(root, { recursive: true, force: true }))
    const dist = join(root, 'dist')
    const bin = join(root, 'bin')
    const runner = join(root, 'runner')
    for (const path of [dist, bin, runner]) mkdirSync(path)
    const appimage = join(dist, 'nocx.AppImage')
    writeFileSync(appimage, 'fixture artifact')
    // Stop at the container boundary. The real wrapper still owns path
    // selection, directory creation, mount arguments and its job-log output.
    writeFileSync(join(bin, 'docker'), '#!/bin/sh\nprintf "%s\n" "$@"\n', { mode: 0o755 })
    const env = { ...process.env, PATH: `${bin}:${process.env.PATH}` }
    delete env.RUNNER_TEMP
    delete env.NOCX_APPIMAGE_VERIFY_EVIDENCE
    if (location === 'runner temp') env.RUNNER_TEMP = runner
    if (location === 'caller override') {
      env.RUNNER_TEMP = runner
      env.NOCX_APPIMAGE_VERIFY_EVIDENCE = join(root, 'chosen')
    }
    const result = spawnSync('bash', ['scripts/appimage/verify-appimage.sh', appimage, 'none'], {
      encoding: 'utf8',
      env,
    })
    assert.equal(result.status, 0, result.stdout + result.stderr)
    assert.deepEqual(readdirSync(dist), ['nocx.AppImage'])
    const evidence = result.stdout.match(/^AppImage verification evidence: (.+)$/m)?.[1]
    assert.ok(evidence, 'the job log must name the evidence directory')
    assert.ok(result.stdout.includes(`${evidence}:/evidence`))
    if (location === 'runner temp') assert.equal(dirname(evidence), runner)
    if (location === 'sibling temp') assert.equal(dirname(evidence), root)
    if (location === 'caller override') assert.equal(evidence, env.NOCX_APPIMAGE_VERIFY_EVIDENCE)
  })
}

test('macOS DMG packaging passes an explicit -size derived from staging headroom', () => {
  const workflow = readFileSync(
    new URL('../.github/workflows/release-build.yml', import.meta.url),
    'utf8',
  )
  assert.match(
    workflow,
    /staging_kb="\$\(du -sk "\$staging" \| awk '\{print \$1\}'\)"/,
    'staging size must be measured from the assembled bundle before hdiutil create',
  )
  assert.match(
    workflow,
    /hdiutil create -volname "nocx" -srcfolder "\$staging" -size "\$\{dmg_size_mb\}m" -ov -format UDZO/,
    'hdiutil create must receive an explicit -size with headroom so /Volumes/nocx does not hit ENOSPC',
  )
})

test('readMinimumComponent reads the floor from internal/serverpanel/component.go', () => {
  const floor = readMinimumComponent()
  const goSource = readFileSync(
    new URL('../internal/serverpanel/component.go', import.meta.url),
    'utf8',
  )
  const want = goSource.match(/^const MinimumComponent = "([^"]*)"$/m)?.[1]
  assert.equal(floor, want)
})

test('componentAtLeast matches Go segment-wise ordering', () => {
  assert.equal(componentAtLeast('1.16.2-panel.10', '1.16.2-panel.10'), true)
  assert.equal(componentAtLeast('1.16.2-panel.11', '1.16.2-panel.10'), true)
  assert.equal(componentAtLeast('1.16.2-panel.9', '1.16.2-panel.10'), false)
  assert.equal(componentAtLeast('1.16.2-panel.7', '1.16.2-panel.9'), false)
  assert.equal(componentAtLeast('1.17.0-panel.1', '1.16.2-panel.10'), true)
  assert.equal(componentAtLeast('1.16.2-panel.10', '1.16.2-panel'), true)
  assert.equal(componentAtLeast('1.16.2-panel', '1.16.2-panel.10'), false)
})

test('assertPanelChannelCompatible accepts matching or newer panel-latest and rejects older, missing, or wrong protocol', () => {
  assert.deepEqual(
    assertPanelChannelCompatible({
      channelVersion: '1.16.2-panel.10',
      channelProtocol: 'davish-panel-v8',
      minimumComponent: '1.16.2-panel.10',
      componentProtocol: 'davish-panel-v8',
    }),
    {
      compatible: true,
      minimumComponent: '1.16.2-panel.10',
      channelVersion: '1.16.2-panel.10',
      componentProtocol: 'davish-panel-v8',
    },
  )
  assert.deepEqual(
    assertPanelChannelCompatible({
      channelVersion: '1.16.2-panel.12',
      channelProtocol: 'davish-panel-v8',
      minimumComponent: '1.16.2-panel.10',
      componentProtocol: 'davish-panel-v8',
    }),
    {
      compatible: true,
      minimumComponent: '1.16.2-panel.10',
      channelVersion: '1.16.2-panel.12',
      componentProtocol: 'davish-panel-v8',
    },
  )
  assert.throws(
    () =>
      assertPanelChannelCompatible({
        channelVersion: '1.16.2-panel.7',
        channelProtocol: 'davish-panel-v8',
        minimumComponent: '1.16.2-panel.9',
        componentProtocol: 'davish-panel-v8',
      }),
    /older than MinimumComponent 1\.16\.2-panel\.9/,
  )
  assert.throws(
    () =>
      assertPanelChannelCompatible({
        channelVersion: '1.16.2-panel.10',
        channelProtocol: 'davish-panel-v7',
        minimumComponent: '1.16.2-panel.10',
        componentProtocol: 'davish-panel-v8',
      }),
    /does not match required davish-panel-v8/,
  )
  assert.throws(
    () =>
      assertPanelChannelCompatible({
        channelVersion: '1.16.2-panel.10',
        channelProtocol: 'davish-panel-v8 ',
        minimumComponent: '1.16.2-panel.10',
        componentProtocol: 'davish-panel-v8',
      }),
    /does not match required davish-panel-v8/,
  )
  assert.throws(
    () =>
      assertPanelChannelCompatible({
        channelVersion: '',
        channelProtocol: 'davish-panel-v8',
        minimumComponent: '1.16.2-panel.9',
        componentProtocol: 'davish-panel-v8',
      }),
    /missing a version/,
  )
  assert.deepEqual(
    assertPanelChannelCompatible({
      channelVersion: '',
      channelProtocol: '',
      minimumComponent: '',
      componentProtocol: 'davish-panel-v8',
    }),
    { compatible: true, minimumComponent: '', channelVersion: null, componentProtocol: null },
  )
})

test('readComponentProtocol reads bridgeVersion from internal/serverpanel/bridge.go', () => {
  const protocol = readComponentProtocol()
  const goSource = readFileSync(
    new URL('../internal/serverpanel/bridge.go', import.meta.url),
    'utf8',
  )
  const want = goSource.match(/^\tbridgeVersion\s*=\s*"([^"]+)"$/m)?.[1]
  assert.equal(protocol, want)
})

test('checkPanelChannel fails closed on HTTP error, older version, and mismatched protocol', async () => {
  await assert.rejects(
    () =>
      checkPanelChannel({
        minimumComponent: '1.16.2-panel.10',
        componentProtocol: 'davish-panel-v8',
        channelUrl: 'https://example.invalid/manifest.json',
        fetchImpl: async () => ({ ok: false, status: 503 }),
      }),
    /HTTP 503/,
  )
  await assert.rejects(
    () =>
      checkPanelChannel({
        minimumComponent: '1.16.2-panel.10',
        componentProtocol: 'davish-panel-v8',
        channelUrl: 'https://example.invalid/manifest.json',
        fetchImpl: async () => ({
          ok: true,
          json: async () => ({ version: '1.16.2-panel.7', componentProtocol: 'davish-panel-v8' }),
        }),
      }),
    /older than MinimumComponent 1\.16\.2-panel\.10/,
  )
  await assert.rejects(
    () =>
      checkPanelChannel({
        minimumComponent: '1.16.2-panel.10',
        componentProtocol: 'davish-panel-v8',
        channelUrl: 'https://example.invalid/manifest.json',
        fetchImpl: async () => ({
          ok: true,
          json: async () => ({ version: '1.16.2-panel.10', componentProtocol: 'davish-panel-v7' }),
        }),
      }),
    /does not match required davish-panel-v8/,
  )
  const ok = await checkPanelChannel({
    minimumComponent: '1.16.2-panel.10',
    componentProtocol: 'davish-panel-v8',
    channelUrl: 'https://example.invalid/manifest.json',
    fetchImpl: async () => ({
      ok: true,
      json: async () => ({ version: '1.16.2-panel.10', componentProtocol: 'davish-panel-v8' }),
    }),
  })
  assert.equal(ok.compatible, true)
  assert.equal(ok.channelVersion, '1.16.2-panel.10')
  assert.equal(ok.componentProtocol, 'davish-panel-v8')
})

test('publish refuses to touch the live nightly alias when panel-latest protocol mismatches', async (t) => {
  const { input } = fixture(t)
  const calls = []
  await assert.rejects(
    () =>
      publish(
        {
          ...input,
          checkPanelChannel: () =>
            checkPanelChannel({
              minimumComponent: '1.16.2-panel.10',
              componentProtocol: 'davish-panel-v8',
              channelUrl: 'https://example.invalid/manifest.json',
              fetchImpl: async () => ({
                ok: true,
                json: async () => ({
                  version: '1.16.2-panel.10',
                  componentProtocol: 'davish-panel-v7',
                }),
              }),
            }),
        },
        (args) => {
          calls.push(args)
          if (args[0] === 'api' && args[3] === 'repos/{owner}/{repo}/releases?per_page=100')
            return JSON.stringify([])
          return ''
        },
      ),
    /does not match required davish-panel-v8/,
  )
  assert.equal(
    calls.some(
      (args) =>
        (args[0] === 'release' && args[1] === 'delete' && args[2] === 'nightly') ||
        (args[0] === 'release' && args[1] === 'create' && args[2] === 'nightly') ||
        args.some((arg) => String(arg).includes('refs/tags/nightly')),
    ),
    false,
    'live nightly tag and release must remain untouched when panel-latest is incompatible',
  )
})

test('nightly workflow checks panel-latest compatibility before publishing live nightly', () => {
  const workflow = readFileSync(
    new URL('../.github/workflows/nightly.yml', import.meta.url),
    'utf8',
  )
  assert.equal(
    (workflow.match(/await checkPanelChannel\(\)/g) || []).length,
    2,
    'both prepare and publish must check panel-latest compatibility before updating live nightly',
  )
})

test('publish passes the candidate sha to checkPanelChannel', async (t) => {
  const { input } = fixture(t)
  let seenSha = null
  await publish(
    {
      ...input,
      checkPanelChannel: async ({ sha } = {}) => {
        seenSha = sha
        return {
          compatible: true,
          minimumComponent: '1.16.2-panel.10',
          channelVersion: '1.16.2-panel.10',
          componentProtocol: 'davish-panel-v8',
        }
      },
    },
    (args) => {
      if (args[0] === 'api') return JSON.stringify([])
      return ''
    },
  )
  assert.equal(seenSha, input.sha)
})

test('readMinimumComponent and readComponentProtocol read from the requested git commit sha', () => {
  const sha = execFileSync('git', ['rev-parse', 'HEAD'], { encoding: 'utf8' }).trim()
  assert.equal(readMinimumComponent(sha), readMinimumComponent())
  assert.equal(readComponentProtocol(sha), readComponentProtocol())
  assert.throws(() => readMinimumComponent('0'.repeat(40)))
})
