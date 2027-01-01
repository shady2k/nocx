#!/usr/bin/env node
// Validate every byte before any remote mutation. The workflow supplies inputs;
// this module owns the moved/no-op decision and publication ordering.
import { readFileSync, readdirSync, writeFileSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { basename, join } from 'node:path'
import { createHash, createPublicKey, verify } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { pathToFileURL } from 'node:url'
import { touchesProduct } from './product-change.mjs'

const fail = (message) => {
  throw new Error(message)
}

/**
 * The open milestone names no FUTURE release: there is none (between two
 * milestones), or the patch milestone's own release is already published (the
 * state a promotion leaves behind). Both are administrative states the release
 * process itself creates, not a broken tree, so `prepare` answers "nothing to
 * publish" instead of failing the scheduled Nightly (nocx-267w4, ADR-xb6w0sjt).
 * The version the milestone named travels with the invocation, so `prepare` can
 * still hold the channel backwards guard over a no-op (ALX-3082).
 * Everything
 * else this module refuses — an unreadable label, a label the gate does not
 * register, a release newer than the open line, a channel that would move
 * backwards — still throws as before.
 */
export class NoReleaseToBuild extends Error {
  /**
   * `version` is the release the milestone named, `null` when the milestone
   * itself is absent and therefore names none.
   */
  constructor(message, version = null) {
    super(message)
    this.name = 'NoReleaseToBuild'
    this.version = version
  }
}
const hash = (bytes) => createHash('sha256').update(bytes).digest('hex')

// THE DARWIN HELPER STORE'S RELEASE TAGS, and they are this module's business
// because every tag reachable from a nightly's revision is read by nextVersion
// below, which refuses one it cannot classify. The store (ADR-8rqfq7r7's
// follow-up, scripts/darwin-helper-store.mjs) publishes a prerelease per shard
// and they point at main commits, so they are reachable: measured 2026-12-05,
// the first scheduled Nightly after the store's initialization failed in
// `prepare` with "unreadable release tag darwin-helper-store", which blocks the
// whole channel rather than one build. The name lives HERE so the store and
// this reader cannot spell it differently.
export const HELPER_STORE_TAG = 'darwin-helper-store'
const HELPER_STORE_SHARD = new RegExp(`^${HELPER_STORE_TAG}-[0-9]{6}$`)

/** True for the helper store's release tags: the first shard and its rotations. */
export function isHelperStoreTag(name) {
  return name === HELPER_STORE_TAG || HELPER_STORE_SHARD.test(name)
}
export function readHelperProtocol() {
  const source = readFileSync(
    new URL('../internal/helper/proto/version.go', import.meta.url),
    'utf8',
  )
  const protocol = source.match(/^const Version = "([1-9][0-9]*)"$/m)?.[1]
  if (protocol === undefined) fail('could not read the helper protocol from version.go')
  return protocol
}

export const PANEL_LATEST_MANIFEST_URL =
  'https://github.com/shady2k/davish/releases/download/panel-latest/manifest.json'

/**
 * Read `serverpanel.MinimumComponent` from Go source so the release gate and
 * the runtime cache share one floor (ALX-4081).
 */
function readSourceFile(relPath, sha) {
  if (sha) return execFileSync('git', ['show', `${sha}:${relPath}`], { encoding: 'utf8' })
  return readFileSync(new URL(`../${relPath}`, import.meta.url), 'utf8')
}

export function readMinimumComponent(sha = null) {
  const source = readSourceFile('internal/serverpanel/component.go', sha)
  const match = source.match(/^const MinimumComponent = "([^"]*)"$/m)
  if (!match) fail('could not read MinimumComponent from internal/serverpanel/component.go')
  return match[1]
}

/**
 * Read `bridgeVersion` from `internal/serverpanel/bridge.go` so the release
 * gate checks the exact panel protocol this build authenticates (ALX-4081).
 */
export function readComponentProtocol(sha = null) {
  const source = readSourceFile('internal/serverpanel/bridge.go', sha)
  const match = source.match(/^\tbridgeVersion\s*=\s*"([^"]+)"$/m)
  if (!match) fail('could not read bridgeVersion from internal/serverpanel/bridge.go')
  return match[1]
}

function componentVersionSegments(version) {
  return String(version)
    .trim()
    .split(/[^0-9A-Za-z]+/)
    .filter(Boolean)
}

/**
 * JS mirror of `componentAtLeast` in `internal/serverpanel/component.go`:
 * segment-wise comparison where digit runs compare numerically, text runs
 * compare lexicographically, and a number sorts after text at the same slot.
 */
export function componentAtLeast(have, want) {
  const h = componentVersionSegments(have)
  const w = componentVersionSegments(want)
  const isNum = (s) => /^[0-9]+$/.test(s)
  for (let i = 0; i < h.length && i < w.length; i++) {
    const a = h[i]
    const b = w[i]
    if (a === b) continue
    const aNum = isNum(a)
    const bNum = isNum(b)
    if (aNum && bNum) return BigInt(a) > BigInt(b)
    if (aNum) return true
    if (bNum) return false
    return a > b
  }
  return h.length >= w.length
}

/**
 * Refuse publishing a live `nightly` whose `MinimumComponent` exceeds what the
 * `panel-latest` channel currently serves (ALX-4081).
 */
export function assertPanelChannelCompatible({
  channelVersion,
  channelProtocol,
  minimumComponent = readMinimumComponent(),
  componentProtocol = readComponentProtocol(),
  channelUrl = PANEL_LATEST_MANIFEST_URL,
}) {
  if (!minimumComponent)
    return { compatible: true, minimumComponent: '', channelVersion: null, componentProtocol: null }
  if (typeof channelVersion !== 'string' || !channelVersion.trim())
    fail(
      `panel-latest manifest at ${channelUrl} is missing a version; refusing to publish nightly requiring ${minimumComponent}`,
    )
  const version = channelVersion.trim()
  if (!componentAtLeast(version, minimumComponent))
    fail(
      `panel-latest serves ${version}, which is older than MinimumComponent ${minimumComponent}; refusing to update live nightly tag`,
    )
  if (componentProtocol) {
    const protocol = typeof channelProtocol === 'string' ? channelProtocol : ''
    if (protocol !== componentProtocol)
      fail(
        `panel-latest serves protocol ${JSON.stringify(protocol || null)}, which does not match required ${componentProtocol}; refusing to update live nightly tag`,
      )
  }
  return {
    compatible: true,
    minimumComponent,
    channelVersion: version,
    componentProtocol: componentProtocol || null,
  }
}

export async function checkPanelChannel({
  sha = null,
  minimumComponent = readMinimumComponent(sha),
  componentProtocol = readComponentProtocol(sha),
  channelUrl = PANEL_LATEST_MANIFEST_URL,
  fetchImpl = fetch,
} = {}) {
  if (!minimumComponent)
    return { compatible: true, minimumComponent: '', channelVersion: null, componentProtocol: null }
  const response = await fetchImpl(channelUrl, {
    headers: { Accept: 'application/json' },
    redirect: 'follow',
  })
  if (!response.ok)
    fail(
      `could not read panel-latest manifest at ${channelUrl}: HTTP ${response.status}; refusing to update live nightly tag`,
    )
  const manifest = await response.json()
  return assertPanelChannelCompatible({
    channelVersion: manifest?.version,
    channelProtocol: manifest?.componentProtocol,
    minimumComponent,
    componentProtocol,
    channelUrl,
  })
}

export function releaseKeys(path) {
  const text = readFileSync(path, 'utf8')
  const block = text.match(/var releaseKeys = \[\]string\{([\s\S]*?)\n\}/)?.[1]
  const keys = [...(block ?? '').matchAll(/"([A-Za-z0-9+/]{43}=)"/g)].map((m) => m[1])
  if (!keys.length) fail('release keyring is empty')
  return keys
}
export function verifyFile(dir, name, keys) {
  const body = readFileSync(join(dir, name))
  const encoded = readFileSync(join(dir, `${name}.sig`), 'utf8').trim()
  if (!/^[A-Za-z0-9+/]{86}==$/.test(encoded)) fail(`${name} signature is malformed`)
  const signature = Buffer.from(encoded, 'base64')
  const valid = keys.some((key) =>
    verify(
      null,
      body,
      createPublicKey({
        key: Buffer.concat([
          Buffer.from('302a300506032b6570032100', 'hex'),
          Buffer.from(key, 'base64'),
        ]),
        format: 'der',
        type: 'spki',
      }),
      signature,
    ),
  )
  if (!valid) fail(`${name} signature does not verify against the declared keyring`)
  return JSON.parse(body)
}
export function authorize({ ref, dryRun, linuxOnly }) {
  if (!dryRun && ref !== 'refs/heads/main') fail('publication requires main')
  if (!dryRun && linuxOnly) fail('publication requires both platforms')
  return { publish: !dryRun }
}
const STABLE_TAG = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/
/** A version without its `v`: MAJOR.MINOR.PATCH with no leading zeros. */
const VERSION = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/
/**
 * One milestone label in the backlog gate's config: `v<major>-<minor>`, or
 * `v<major>-<minor>-<patch>` for a patch milestone, which names the exact patch
 * its nightlies build towards (`v0-9-1` is 0.9.1).
 */
const MILESTONE = /^v(0|[1-9]\d*)-(0|[1-9]\d*)(?:-(0|[1-9]\d*))?$/
/**
 * A dated nightly tag is `v<version>-nightly.<build>` (nocx-vh2hr.1.17) or the
 * older `nightly-<date>-<run>`. Both are dated copies, neither is a release, and
 * a rule that reads tags has to recognise both: the old ones are still published
 * and are what the first run under the new scheme prunes.
 */
const DATED_NIGHTLY =
  /^(?:nightly-\d{8}-\d+|v(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)-nightly\.\d{12})$/
/** The newest three dated nightlies: this build, the one the update proof
 * updates FROM, and one spare (nocx-vh2hr.1.17, the owner's decision). */
const DATED_NIGHTLIES_KEPT = 3

/** True for a dated nightly tag in either spelling. Never true for `nightly`. */
export function isDatedNightly(name) {
  return typeof name === 'string' && DATED_NIGHTLY.test(name)
}

/**
 * The number one build instant carries: its UTC date and minute, `YYYYMMDDHHMM`
 * (nocx-vh2hr.1.5). internal/version.BuildNumberOf owns this rule for the
 * binary, the About panel and the update notice, and the tag must carry the same
 * number those show, so this is that derivation and not a second one. An
 * instant that is not canonical UTC-second RFC 3339 answers "" — the number is
 * absent rather than invented, exactly as the Go function answers.
 */
export function buildNumberOf(builtAt) {
  if (typeof builtAt !== 'string' || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/.test(builtAt))
    return ''
  const instant = new Date(builtAt)
  if (
    !Number.isFinite(instant.getTime()) ||
    instant.toISOString() !== `${builtAt.slice(0, -1)}.000Z`
  )
    return ''
  const pad = (value) => String(value).padStart(2, '0')
  return (
    String(instant.getUTCFullYear()) +
    pad(instant.getUTCMonth() + 1) +
    pad(instant.getUTCDate()) +
    pad(instant.getUTCHours()) +
    pad(instant.getUTCMinutes())
  )
}

/**
 * One numeric part of a version or a label, refused when a double has already
 * stopped representing it exactly: `9007199254740993` reads back as
 * `9007199254740992`, so comparing that as a number compares a version nobody
 * wrote. The version is a release input, not an approximation.
 */
function exactInteger(part, what) {
  const number = Number(part)
  if (!Number.isSafeInteger(number))
    fail(`${what} ${part} is not an exactly representable version number`)
  return number
}

/** The three parts of a `MAJOR.MINOR.PATCH`, or a failure naming `what` it was. */
export function versionParts(value, what = 'version') {
  const match = typeof value === 'string' ? VERSION.exec(value) : null
  if (!match) fail(`${what} ${JSON.stringify(value) ?? 'undefined'} is not MAJOR.MINOR.PATCH`)
  return match.slice(1, 4).map((part) => exactInteger(part, what))
}

/** -1, 0 or 1 as `a` is below, equal to or above `b`; both MAJOR.MINOR.PATCH. */
export function compareVersions(a, b) {
  const left = versionParts(a, 'version')
  const right = versionParts(b, 'comparison version')
  for (const [index, part] of left.entries())
    if (part !== right[index]) return part < right[index] ? -1 : 1
  return 0
}

/** The immutable dated tag for one build. */
export function nightlyTag(version, build) {
  if (!/^\d+\.\d+\.\d+$/.test(String(version)))
    fail(`nightly version ${version} is not MAJOR.MINOR.PATCH`)
  if (!/^\d{12}$/.test(String(build)))
    fail(`nightly build number ${build} is not the UTC build minute YYYYMMDDHHMM`)
  return `v${version}-nightly.${build}`
}

/** The release title a person reads in the releases list. */
export function nightlyTitle(version, build) {
  return `nocx ${version} nightly · build ${build}`
}

const USER_CHANGES_HEADING = '## What changes for you'
const NOCX_URL = 'https://github.com/shady2k/nocx'
const pullLink = (number) => `([#${number}](${NOCX_URL}/pull/${number}))`
const commitLink = (sha) => `([\`${sha.slice(0, 7)}\`](${NOCX_URL}/commit/${sha}))`

/**
 * The bullets of a pull request's `## What changes for you` section, which is
 * what a person opening a nightly reads. The heading is matched exactly — no
 * other level and no other suffix — and the section ends at the next `## `
 * heading or at the end of the body. Only `- ` bullets survive. GitHub stores
 * form bodies with CRLF, so both line endings read the same way. A missing,
 * empty or bullet-less section is an empty list: the caller treats it as no
 * section rather than inventing one.
 */
export function parseWhatChangesForYou(body) {
  if (typeof body !== 'string' || body === '') return []
  const lines = body.replace(/\r\n/g, '\n').split('\n')
  const start = lines.findIndex((line) => line === USER_CHANGES_HEADING)
  if (start === -1) return []
  const bullets = []
  for (const line of lines.slice(start + 1)) {
    if (/^## /.test(line)) break
    if (!line.startsWith('- ')) continue
    const bullet = line.slice(2).trim()
    if (bullet) bullets.push(bullet)
  }
  return bullets
}

/**
 * One first-parent commit as the nightly carries it from the plan to
 * publication: the sha, the subject kept for a commit with no pull request,
 * and, when GitHub resolved one, its number, title and already-parsed bullets.
 * The body is deliberately absent. A job output and an environment variable
 * are bounded — 1 MB for the output and 128 KiB for one environment string on
 * Linux — and the notes never read the body again after the bullets are out.
 */
export function nightlyCommit({ sha, subject, pull }) {
  if (!pull) return { sha, subject, pull: null }
  return {
    sha,
    subject,
    pull: {
      number: pull.number,
      title: pull.title,
      bullets: parseWhatChangesForYou(pull.body),
    },
  }
}

/**
 * Release notes for one dated build. `commits` is the first-parent history
 * since the previous nightly, newest first, each entry shaped by
 * `nightlyCommit`. A pull request that carries user-facing bullets supplies
 * them verbatim, each linked to that pull request; a pull request without one,
 * and a commit with no pull request, is listed under a collapsed "Technical
 * changes" group instead. This function owns all the wording and links and
 * knows nothing about git or GitHub, so the same data renders the same notes
 * in a test.
 */
export function releaseNotes({ version, build, sha, previous, commits = [] }) {
  const header = `\`nocx ${version}\` nightly, build ${build}, from main at ${sha}.`
  if (!previous)
    return `${header}\n\nThis is the first dated nightly on the channel: there is no build to compare with.`
  const changes = []
  const technical = []
  const seenPulls = new Set()
  for (const commit of commits) {
    const pull = commit.pull
    if (!pull) {
      technical.push(`- ${commit.subject} ${commitLink(commit.sha)}`)
      continue
    }
    // A pull request reached by several first-parent commits is one change,
    // not as many as the commits that carry it.
    if (seenPulls.has(pull.number)) continue
    seenPulls.add(pull.number)
    const bullets = pull.bullets ?? []
    if (bullets.length)
      for (const bullet of bullets) changes.push(`- ${bullet} ${pullLink(pull.number)}`)
    else technical.push(`- ${pull.title} ${pullLink(pull.number)}`)
  }
  const blocks = [header, `Changes since ${previous}:`]
  if (changes.length) blocks.push(['## What changed', '', ...changes].join('\n'))
  else blocks.push('This build has only technical changes.')
  if (technical.length)
    blocks.push(
      [
        '<details>',
        '<summary>Technical changes</summary>',
        '',
        ...technical,
        '',
        '</details>',
      ].join('\n'),
    )
  return blocks.join('\n\n')
}

/**
 * The dated nightlies in `releases`, newest first by publication. Drafts and
 * everything that is not a dated nightly — stable releases, the moving
 * `nightly` alias — are excluded here, which is why no caller prunes by hand.
 */
export function datedNightlyTags(releases) {
  if (!Array.isArray(releases)) fail('releases must be the release list gh api printed')
  return releases
    .filter(
      (release) =>
        release && isDatedNightly(release.tag_name) && release.prerelease && !release.draft,
    )
    .sort((a, b) => String(b.published_at).localeCompare(String(a.published_at)))
}

/**
 * The version a nightly embeds: the open milestone's line and the next patch on
 * it (nocx-as4ky.1, superseding ADR-79b6cy61's version source).
 *
 * `milestone` is the `currentMilestone` label from
 * `scripts/tracker/milestones.json` and it owns MAJOR.MINOR: the milestone a
 * nightly belongs to is the version it carries, so a nightly of `v0-9` reads
 * 0.9.x even before 0.9.0 exists. `tags` is every tag this revision can reach,
 * as `git tag --list --merged` prints them, and it owns PATCH: the next patch
 * after the highest STABLE tag on that same line, `0` when the line has no
 * stable tag yet.
 *
 * A label with a third part is a PATCH MILESTONE (`v0-9-1`, ADR-b9thqpb8): the
 * release it builds towards is named outright, 0.9.1, rather than read as "the
 * next patch after the newest tag". A patch milestone is opened to ship one
 * patch and every nightly of it stamps that same number, including the ones
 * built after the previous patch released. The tags stay a guard instead of a
 * source, and the two refusals are different states (ALX-3080): a reachable
 * stable release EXACTLY AT the target means the milestone has already shipped,
 * which is the administrative window `prepare` answers as "nothing to publish";
 * a release STRICTLY NEWER than the target is a milestone the channel has
 * already passed (a rolled-back or stale `currentMilestone`), a defect in the
 * config, and fails the plan closed. Collapsing the two would let a milestone
 * one patch behind the newest release publish a nightly nobody can promote.
 *
 * `git describe` is not used: its "nearest tag" is a different policy, and it
 * walks toward a commit rather than answering "which release is the newest".
 *
 * The nightly's own tags are excluded by name — both spellings, moving and
 * dated — and every other tag must be a stable `vX.Y.Z`, so a release tag the
 * version is read from cannot be one this function guesses about. A tag like
 * `v0.9.0-nightly.202611021101` is therefore skipped by the dated rule and never
 * mistaken for a release: it sorts above the stable tags of the same line in a
 * plain version sort, and counting it would name a version no stable release
 * will ever carry.
 *
 * A reachable stable tag outside the open line fails rather than answering a
 * lower version: the release a nightly cannot reach back past is a bug in the
 * milestone, not a version to publish under.
 *
 * `milestoneLabels` is the milestone registry from the same config. A label
 * that parses but is not in it (`v0-99`) is a typo, not a milestone, and the
 * gate already refuses such a `currentMilestone`, so this rule holds the release
 * side to the same list instead of inventing a line nobody opened.
 */
export function nextVersion(tags, milestone, milestoneLabels) {
  if (!Array.isArray(tags)) fail('tags must be the tag names reachable from the nightly revision')
  // No open milestone is a state, not a typo: between two milestones the
  // release line has no successor yet, so there is nothing to build towards.
  // Only an ABSENT value is that state (ALX-3080): a `currentMilestone` that is
  // present but not a string — `123`, `true`, `{}`, `[]` — is a broken config,
  // and reading it as "nothing open" would skip the Nightly every day while the
  // gate goes on refusing the same value.
  if (milestone === undefined || milestone === null || milestone === '')
    throw new NoReleaseToBuild(
      `no open milestone: a nightly's version comes from the milestone it belongs to, so there is no release to build towards`,
    )
  if (typeof milestone !== 'string')
    fail(
      `open milestone ${JSON.stringify(milestone)} is not a version label like v0-9: a nightly's version comes from the milestone it belongs to, so no milestone is no version`,
    )
  const label = MILESTONE.exec(milestone)
  if (!label)
    fail(
      `open milestone ${JSON.stringify(milestone)} is not a version label like v0-9: a nightly's version comes from the milestone it belongs to, so no milestone is no version`,
    )
  const [major, minor] = label
    .slice(1, 3)
    .map((part) => exactInteger(part, `open milestone ${milestone}`))
  const target =
    label[3] === undefined ? null : exactInteger(label[3], `open milestone ${milestone}`)
  if (!Array.isArray(milestoneLabels) || !milestoneLabels.includes(milestone))
    fail(
      `open milestone ${milestone} is not one of the milestone labels in scripts/tracker/milestones.json: an unregistered label cannot name a release line`,
    )
  const stable = []
  for (const name of tags) {
    if (typeof name !== 'string' || name === '') continue
    if (isDatedNightly(name) || name === 'nightly' || isHelperStoreTag(name)) continue
    const match = STABLE_TAG.exec(name)
    if (!match)
      fail(
        `unreadable release tag ${name}: the nightly version comes from stable tags, so an unknown tag cannot be skipped`,
      )
    stable.push({
      name,
      parts: match.slice(1, 4).map((part) => exactInteger(part, `release tag ${name}`)),
    })
  }
  if (target !== null) {
    const version = `${major}.${minor}.${target}`
    // THE WHOLE TAG LIST IS READ BEFORE ANY ANSWER (ALX-3082). A tag list is
    // lexicographic, not ordered by version, and the milestone's own release
    // sits in it beside everything published after it: `git tag --list
    // --merged` on the day after v0.9.1 returns ['v0.9.0','v0.9.1','v0.9.2']
    // once v0.9.2 shipped. Answering the exact match on sight swallowed the
    // strictly newer release behind it and turned a rolled-back
    // `currentMilestone` into a green no-op.
    let released = null
    for (const { name, parts } of stable) {
      const newer =
        parts[0] > major ||
        (parts[0] === major && (parts[1] > minor || (parts[1] === minor && parts[2] > target)))
      // A release the milestone has already passed is not the administrative
      // window: the channel is ahead of the label, so no nightly of it can
      // ever be promoted. This is a defect in the config and wins over it.
      if (newer)
        fail(
          `release tag ${name} is newer than the open patch milestone ${milestone}: a nightly of that milestone cannot name a lower version`,
        )
      // The milestone's own release, exactly: the administrative window a
      // promotion leaves behind, and `prepare` answers it as nothing to publish.
      if (parts[0] === major && parts[1] === minor && parts[2] === target) released = name
    }
    if (released !== null)
      throw new NoReleaseToBuild(
        `release tag ${released} shows patch milestone ${milestone} is already released: a patch milestone names its own release ${version}, so once that release is published the milestone has no version to build`,
        version,
      )
    return version
  }
  let patch = null
  for (const { name, parts } of stable) {
    if (parts[0] !== major || parts[1] !== minor) {
      if (parts[0] > major || (parts[0] === major && parts[1] > minor))
        fail(
          `release tag ${name} is newer than the open milestone ${milestone}: a nightly of that milestone cannot name a lower version`,
        )
      continue
    }
    if (patch === null || parts[2] > patch) patch = parts[2]
  }
  if (patch === null) return `${major}.${minor}.0`
  const next = patch + 1
  if (!Number.isSafeInteger(next))
    fail(
      `release tag v${major}.${minor}.${patch} cannot be advanced: patch ${patch} has no exactly representable successor`,
    )
  return `${major}.${minor}.${next}`
}

export function prepare({
  sha,
  previous,
  previousVersion = null,
  files,
  tags,
  milestone,
  milestoneLabels,
}) {
  if (!/^[a-f0-9]{40}$/.test(sha)) fail('sha must be a full main revision')
  let version
  try {
    version = nextVersion(tags, milestone, milestoneLabels)
  } catch (error) {
    // No future release to name is a no-op, not a failure: the scheduled
    // Nightly runs every day, and the window between a patch release and the
    // next milestone opening is created by the release itself (nocx-267w4).
    // The reason travels with the answer, so the plan log says why this build
    // publishes nothing; the misconfigurations below are NOT caught here and
    // keep failing the job.
    if (!(error instanceof NoReleaseToBuild)) throw error
    // A no-op is still refused when it would move the channel backwards
    // (ALX-3082): a `currentMilestone` rolled back onto an already-released
    // patch milestone names that release, and publishing below what a person
    // has installed is the same defect here as it is in the version branch.
    // An absent milestone names no version at all, so there is nothing to
    // compare and nothing to publish below.
    if (error.version !== null && previousVersion !== null) {
      versionParts(previousVersion, 'previous nightly version')
      if (compareVersions(error.version, previousVersion) < 0)
        fail(
          `nightly version ${error.version} is lower than the last published nightly ${previousVersion}: a nightly cannot move the channel backwards`,
        )
    }
    return {
      moved: false,
      sha,
      version: '',
      previous: previous ?? null,
      reason: error.message,
    }
  }
  // The last published nightly's version is the floor of the channel. Rolling
  // `currentMilestone` back from `v0-9` to `v0-8` after 0.9.0 shipped would
  // otherwise publish 0.8.2 as newer than a build a person already installed;
  // the channel moves forwards or fails, and an operator fixes the milestone.
  if (previousVersion !== null) {
    versionParts(previousVersion, 'previous nightly version')
    if (compareVersions(version, previousVersion) < 0)
      fail(
        `nightly version ${version} is lower than the last published nightly ${previousVersion}: a nightly cannot move the channel backwards`,
      )
  }
  if (previous && previous !== sha && files.length === 0)
    fail('empty diff between different main revisions')
  // A version that moved is a publishable change even when the diff carries no
  // product file: 0.8.2 -> 0.9.0 is what the update notice says, and the tree
  // that opens a line is documentation and config only.
  // THE RELEASE NOTES OF THE VERSION THIS BUILD WOULD PUBLISH ARE THE SAME KIND
  // OF CHANGE (nocx-nr71z). A stable promotion refuses a candidate whose own
  // commit has no `docs/release-notes/v<version>.md` and no README status line
  // naming it (ADR-gvnw2nv8), so a version whose notes merge after its last
  // product change has no candidate to promote and no way to build one: the
  // two checks would contradict each other for the whole release. Measured
  // 2026-12-06 on v0.9.4 — `df4eebd6f` released, `5712fa6d7` its notes, a
  // documentation-only diff, and two green Nightly runs that answered
  // `moved:false`. Only the notes file counts, at the version this plan names:
  // another version's notes and the README line alone stay service files.
  // ADR-fn39pxmz records the decision and what it leaves unchanged.
  const notes = `docs/release-notes/v${version}.md`
  // No tag here: the tag numbers the build's own signed instant
  // (buildNumberOf), and that instant is chosen by the build job, so naming it
  // before the build would be a second, guessed answer to the same question.
  return {
    moved:
      previous !== sha &&
      (!previous ||
        touchesProduct(files) ||
        (previousVersion !== null && compareVersions(version, previousVersion) > 0) ||
        files.includes(notes)),
    sha,
    version,
    previous: previous ?? null,
  }
}
export function attest(input) {
  const { dir, sha, version, tag, runId, runAttempt } = input
  const artifacts = readdirSync(dir, { withFileTypes: true })
    .map((entry) => {
      const path = join(dir, entry.name)
      if (entry.isDirectory()) fail(`${path} is a directory, not an artifact`)
      if (!entry.isFile()) fail(`${path} is not a regular file artifact`)
      return entry.name
    })
    .filter((name) => !['nightly.json', 'nightly.json.sig'].includes(name))
    .sort()
    .map((name) => {
      const bytes = readFileSync(join(dir, name))
      return { name, sha256: hash(bytes), size: bytes.length }
    })
  return { schema: 1, sha, version, tag, runId, runAttempt, artifacts }
}
// This is deliberately an adapter for the build identity's object/string
// schema, not a general JSON Schema validator. The contract owns its key set
// and patterns; publication adds only equality with the packaged descriptors.
// Refuse new constraints until this adapter knows how to enforce them.
function validateBuildIdentity(value, schema, path = 'manifest.build') {
  const keywords = {
    object: ['type', 'properties', 'required', 'additionalProperties'],
    string: ['type', 'pattern', 'format'],
  }[schema?.type]
  if (!keywords || Object.keys(schema).some((key) => !keywords.includes(key)))
    fail(`${path} schema has unsupported identity constraints`)
  if (schema.type === 'object') {
    const properties = schema.properties
    if (
      !properties ||
      schema.additionalProperties !== false ||
      !Array.isArray(schema.required) ||
      Object.keys(properties).some((key) => !schema.required.includes(key)) ||
      schema.required.some((key) => !Object.hasOwn(properties, key))
    )
      fail(`${path} schema must require every identity property and forbid extras`)
    if (value === null || typeof value !== 'object' || Array.isArray(value))
      fail(`${path} must be an object`)
    for (const key of schema.required) {
      if (!Object.hasOwn(value, key)) fail(`${path}.${key} is required`)
    }
    for (const key of Object.keys(value)) {
      if (!Object.hasOwn(properties, key)) fail(`${path}.${key} is not allowed`)
    }
    for (const [key, property] of Object.entries(properties))
      validateBuildIdentity(value[key], property, `${path}.${key}`)
    return
  }
  if (schema.pattern !== undefined && typeof schema.pattern !== 'string')
    fail(`${path} schema has an unsupported pattern`)
  if (schema.format !== undefined && schema.format !== 'date-time')
    fail(`${path} schema has an unsupported format`)
  if (typeof value !== 'string') fail(`${path} must be a string`)
  if (schema.pattern !== undefined && !new RegExp(schema.pattern).test(value))
    fail(`${path} does not match the identity contract`)
  if (schema.format === 'date-time') {
    // Date.parse normalizes nonexistent days. Round-tripping rejects those as
    // well as fractional seconds, offsets and missing zones: this identity is
    // the exact UTC-second value stamped into internal/version.Date.
    const parsed = new Date(value)
    if (!Number.isFinite(parsed.getTime()) || parsed.toISOString() !== `${value.slice(0, -1)}.000Z`)
      fail(`${path} must be a valid canonical UTC timestamp`)
  }
}

export function verifyReleaseAsset(dir, name, entry) {
  const body = readFileSync(join(dir, name))
  if (body.length !== entry.size || hash(body) !== entry.sha256)
    fail(`${name} hash/size differs from manifest`)
}

export function decide(input) {
  if (input.moved === false) return { published: false }
  if (input.moved !== true) fail('moved must be explicitly true or false')
  const { dir, version, sha, tag, keyring } = input
  if (!/^[a-f0-9]{40}$/.test(sha) || !isDatedNightly(tag)) fail('invalid nightly identity')
  const manifest = verifyFile(dir, 'manifest.json', keyring)
  const contract = JSON.parse(
    readFileSync(new URL('../contracts/update/manifest.schema.json', import.meta.url), 'utf8'),
  )
  validateBuildIdentity(manifest.build, contract.properties?.build)
  if (manifest.helperProtocol !== readHelperProtocol())
    fail('manifest.helperProtocol differs from the build source')
  if (manifest.build.commit !== sha) fail('manifest.build.commit differs from declared revision')
  if (manifest.version !== version) fail('manifest.version differs from declared version')
  for (const platform of ['darwin', 'linux']) {
    if (manifest.artifacts.filter((a) => a.os === platform).length !== 1)
      fail(`manifest.artifacts missing/duplicate ${platform}`)
  }
  for (const entry of [...manifest.artifacts, ...(manifest.helpers ?? [])]) {
    const url = new URL(entry.url)
    const name = basename(url.pathname)
    if (entry.url !== `https://github.com/shady2k/nocx/releases/download/${tag}/${name}`)
      fail(`${name} URL is not the immutable nightly URL`)
    verifyReleaseAsset(dir, name, entry)
  }
  // Reports are generated by executing the PACKAGED executables, not source
  // assertions. The signed provenance binds each report to these archive bytes.
  for (const platform of ['darwin', 'linux']) {
    const report = JSON.parse(readFileSync(join(dir, `verified-${platform}.json`), 'utf8'))
    const artifact = manifest.artifacts.find((a) => a.os === platform)
    if (
      report.archive?.name !== basename(new URL(artifact.url).pathname) ||
      report.archive?.sha256 !== artifact.sha256
    )
      fail(`verified-${platform}.archive differs from manifest`)
    for (const [field, want] of Object.entries({ version, commit: sha })) {
      if (report[field] !== want) fail(`verified-${platform}.${field} differs from declared value`)
    }
    for (const executable of ['nocx', 'nocx-server']) {
      const about = report.executables?.[executable]?.about
      if (about?.Version !== version)
        fail(`${platform}.${executable}.About.Version differs from declared value`)
      if (about?.Commit !== sha)
        fail(`${platform}.${executable}.About.Commit differs from declared value`)
      if (about?.Date !== manifest.build.builtAt)
        fail(`${platform}.${executable}.About.Date differs from manifest.build.builtAt`)
      if (!about?.Wails || /unknown|my company|my product/i.test(about.Wails))
        fail(`${platform}.${executable}.About.Wails is a placeholder`)
    }
    if (
      platform === 'darwin' &&
      report.identity?.CFBundleIdentifier !== report.declaredIdentity?.CFBundleIdentifier
    )
      fail('darwin.CFBundleIdentifier differs from declared value')
    if (!report.updater?.signature || !report.updater?.sha256 || !report.updater?.manifest?.version)
      fail(`${platform}.updater has no live verified manifest evidence`)
  }
  // THE TAG NUMBERS THE BUILD (nocx-vh2hr.1.17): its suffix is the number About
  // and the update notice show, which is the UTC minute of the SIGNED build
  // instant. The title names that number too, so a tag, a title and a build
  // cannot disagree about which build a person is looking at.
  const build = buildNumberOf(manifest.build.builtAt)
  const expected = nightlyTag(version, build)
  if (tag !== expected)
    fail(`nightly tag ${tag} does not number this build: the signed build time gives ${expected}`)
  for (const name of [
    `nocx-${version}-darwin-universal.dmg`,
    ...['linux-amd64', 'linux-arm64', 'darwin-amd64', 'darwin-arm64'].map(
      (p) => `nocx-helper-${version}-${p}`,
    ),
  ]) {
    if (!readFileSync(join(dir, name)).length) fail(`${name} is empty`)
  }
  const provenance = verifyFile(dir, 'nightly.json', keyring)
  for (const [field, want] of Object.entries({
    sha,
    version,
    tag,
    runId: input.runId,
    runAttempt: input.runAttempt,
  })) {
    if (provenance[field] !== want) fail(`nightly.${field} differs from declared value`)
  }
  if (JSON.stringify(provenance) !== JSON.stringify(attest(input)))
    fail('nightly.artifacts differ from signed provenance')
  return {
    published: true,
    tag,
    version,
    build,
    title: nightlyTitle(version, build),
    notes: releaseNotes({
      version,
      build,
      sha,
      previous: input.previous ?? null,
      commits: input.commits ?? [],
    }),
    files: readdirSync(dir)
      .sort()
      .map((name) => join(dir, name)),
  }
}
async function pointAlias(run, sha) {
  const refs = JSON.parse(
    await run(['api', 'repos/{owner}/{repo}/git/matching-refs/tags/nightly']),
  ).flat()
  if (refs.some((ref) => ref.ref === 'refs/tags/nightly'))
    await run([
      'api',
      '--method',
      'PATCH',
      'repos/{owner}/{repo}/git/refs/tags/nightly',
      '-f',
      `sha=${sha}`,
      '-F',
      'force=true',
    ])
  else
    await run([
      'api',
      '--method',
      'POST',
      'repos/{owner}/{repo}/git/refs',
      '-f',
      'ref=refs/tags/nightly',
      '-f',
      `sha=${sha}`,
    ])
}
export async function publish(
  input,
  run = (args) =>
    execFileSync('gh', args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'] }),
) {
  const plan = decide(input)
  if (!plan.published) return plan
  const notes = plan.notes
  await input.beforeDated?.()
  // Dated copy first. If it fails, the existing moving nightly stays untouched.
  await run([
    'release',
    'create',
    plan.tag,
    '--target',
    input.sha,
    '--prerelease',
    '--latest=false',
    '--title',
    plan.title,
    '--notes',
    notes,
    ...plan.files,
  ])
  // GitHub cannot atomically replace a release's assets. Preserve the old
  // alias locally and restore it on any failed replacement; immutable copies
  // remain available even if GitHub also refuses the recovery request.
  const releases = JSON.parse(
    await run(['api', '--paginate', '--slurp', 'repos/{owner}/{repo}/releases?per_page=100']),
  ).flat()
  const prior = releases.find((r) => r.tag_name === 'nightly' && !r.draft)
  const backup = mkdtempSync(join(tmpdir(), 'nocx-nightly-'))
  try {
    let oldFiles = []
    let oldProvenance
    if (prior) {
      await run(['release', 'download', 'nightly', '--dir', backup])
      oldProvenance = verifyFile(backup, 'nightly.json', input.keyring)
      oldFiles = readdirSync(backup).map((name) => join(backup, name))
    }
    // Check panel-latest (version AND componentProtocol) immediately before
    // deleting or replacing the live `nightly` release, outside the restore
    // catch so an incompatible channel leaves the live alias untouched.
    await (input.checkPanelChannel ?? checkPanelChannel)({ sha: input.sha })
    try {
      if (prior) await run(['release', 'delete', 'nightly', '--yes'])
      await pointAlias(run, input.sha)
      await run([
        'release',
        'create',
        'nightly',
        '--target',
        input.sha,
        '--prerelease',
        '--latest=false',
        '--title',
        'Nightly',
        '--notes',
        notes,
        ...plan.files,
      ])
    } catch (cause) {
      // The failed create can leave a draft/tag. Inspect rather than hiding an
      // API failure behind a catch-all "not found".
      const partial = JSON.parse(
        await run(['api', '--paginate', '--slurp', 'repos/{owner}/{repo}/releases?per_page=100']),
      ).flat()
      if (partial.some((r) => r.tag_name === 'nightly'))
        await run(['release', 'delete', 'nightly', '--yes'])
      if (prior) await pointAlias(run, oldProvenance.sha)
      if (prior)
        await run([
          'release',
          'create',
          'nightly',
          '--target',
          oldProvenance.sha,
          '--prerelease',
          '--latest=false',
          '--title',
          prior.name || 'Nightly',
          '--notes',
          prior.body || '',
          ...oldFiles,
        ])
      throw new Error(
        `nightly alias publication failed; ${prior ? 'previous signed nightly restored' : 'no previous nightly'}: ${cause.message}`,
        { cause },
      )
    }
  } finally {
    rmSync(backup, { recursive: true, force: true })
  }
  // PRUNE TO THE NEWEST THREE DATED NIGHTLIES (nocx-vh2hr.1.17): this build,
  // the one the update proof updates FROM, and one spare. The list was fetched
  // before this build existed, so the new tag leads it explicitly; the filter
  // admits both tag spellings and nothing else, which is what keeps the stable
  // releases and the moving 'Nightly' alias out of it by construction. The
  // proof's previous build is therefore always the second entry and is never a
  // candidate for deletion.
  const ordered = [...new Set([plan.tag, ...datedNightlyTags(releases).map((r) => r.tag_name)])]
  for (const old of ordered.slice(DATED_NIGHTLIES_KEPT)) {
    await run(['release', 'delete', old, '--yes', '--cleanup-tag'])
  }
  return { published: true, tag: plan.tag, title: plan.title }
}
async function main() {
  const [mode, path] = process.argv.slice(2)
  if (mode === 'helper-protocol') {
    console.log(readHelperProtocol())
    return
  }
  if (mode === 'check-panel-channel') {
    console.log(JSON.stringify(await checkPanelChannel()))
    return
  }
  const input = JSON.parse(readFileSync(path, 'utf8'))
  if (mode === 'prepare') console.log(JSON.stringify(prepare(input)))
  else if (mode === 'attest')
    writeFileSync(join(input.dir, 'nightly.json'), JSON.stringify(attest(input), null, 2) + '\n')
  else if (mode === 'publish') {
    if (input.moved) input.keyring = releaseKeys(input.keyringPath)
    console.log(JSON.stringify(await publish(input)))
  } else if (mode === 'dated-tags') {
    // The workflow's one reader of "which published nightlies exist": newest
    // first, `<tag>\t<published_at>` per line, both tag spellings, drafts out.
    for (const release of datedNightlyTags(JSON.parse(readFileSync(path, 'utf8')).flat()))
      console.log(`${release.tag_name}\t${release.published_at}`)
  } else
    fail(
      'usage: publish-nightly.mjs helper-protocol | check-panel-channel | prepare|attest|publish|dated-tags input.json',
    )
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href)
  main().catch((error) => {
    console.error(`publish-nightly: ${error.message}`)
    process.exitCode = 1
  })
