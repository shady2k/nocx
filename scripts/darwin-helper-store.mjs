// Nightly authenticates the index. The service release keeps blobs and a
// publication marker so a missing latest dated release cannot look like a miss.
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { datedNightlyTags, HELPER_STORE_TAG, releaseKeys, verifyFile } from './publish-nightly.mjs'

export const indexFile = 'darwin-helper-index.json'
// THE NAME AND ITS SHARDS ARE publish-nightly.mjs's (HELPER_STORE_TAG): every
// tag reachable from a nightly is classified there, and a second spelling here
// is how the store's own tag came to be called "unreadable" by the next
// Nightly (2026-12-05).
const storeTag = HELPER_STORE_TAG
// GitHub permits 1,000 assets per release. Leave room for both checkpoints
// on the first release and rotate blob uploads before reaching the limit.
const blobLimit = 950
const digest = /^[a-f0-9]{64}$/
const markerPattern = /^index-(\d{12})-[a-f0-9]{64}\.json$/
const blobPattern = /^helper-[a-f0-9]{64}$/

function shardTag(number) {
  return number === 0 ? storeTag : storeTag + '-' + String(number).padStart(6, '0')
}

function locateAssets(io, services) {
  const locations = new Map()
  const counts = []
  const markers = []
  for (const [number, service] of services.entries()) {
    const { tag_name: tag, id } = service
    if (tag !== shardTag(number) || !service.prerelease || service.draft) {
      throw new Error('ambiguous Darwin helper service releases')
    }
    counts[number] = 0
    for (const { name } of io.assets(id)) {
      if (number === 0 && markerPattern.test(name)) {
        markers.push(name)
      } else if (blobPattern.test(name) && !locations.has(name)) {
        locations.set(name, tag)
        counts[number] += 1
      } else {
        throw new Error(`${tag}: unexpected or duplicate Darwin helper asset ${name}`)
      }
    }
  }
  markers.sort()
  return { locations, counts, markers }
}

export function sha256(bytes) {
  return createHash('sha256').update(bytes).digest('hex')
}

export function helperKey({ variant, platform, certificate, unsigned }) {
  if (
    !['deploy', 'local'].includes(variant) ||
    !['darwin-amd64', 'darwin-arm64'].includes(platform) ||
    !/^[0-9A-F]{40}$/.test(certificate) ||
    !digest.test(unsigned)
  ) {
    throw new Error('invalid Darwin helper key')
  }
  return `${variant}/${platform}/${certificate}/${unsigned}`
}

export function blobName(record) {
  if (!digest.test(record.signed)) throw new Error('invalid signed Darwin helper SHA-256')
  return `helper-${record.signed}`
}

export function verifyBlob(record, bytes) {
  if (
    !Number.isSafeInteger(record.size) ||
    record.size <= 0 ||
    bytes.length !== record.size ||
    sha256(bytes) !== record.signed
  ) {
    throw new Error(`${helperKey(record)}: stored signed SHA-256 or size does not match`)
  }
  return bytes
}

function parseIndex(bytes) {
  const index = JSON.parse(bytes)
  if (
    index.schema !== 1 ||
    (index.parent !== null && !digest.test(index.parent)) ||
    !Array.isArray(index.records)
  )
    throw new Error('invalid Darwin helper index')
  const records = new Map()
  for (const entry of index.records) {
    const key = helperKey(entry)
    blobName(entry)
    if (records.has(key) || !Number.isSafeInteger(entry.size) || entry.size <= 0) {
      throw new Error(`${key}: duplicate or invalid Darwin helper record`)
    }
    records.set(key, entry)
  }
  return { parent: index.parent, records }
}

function newEntries(previous, next) {
  for (const [key, entry] of previous.records) {
    const found = next.get(key)
    if (!found || found.signed !== entry.signed || found.size !== entry.size) {
      throw new Error(`${key}: published Darwin helper record changed or disappeared`)
    }
  }
  return [...next].filter(([key]) => !previous.records.has(key)).map(([, record]) => record)
}

function marker(tag, bytes) {
  const build = /-nightly\.(\d{12})$/.exec(tag)?.[1]
  if (!build) throw new Error(`invalid dated Nightly checkpoint tag ${tag}`)
  return `index-${build}-${sha256(bytes)}.json`
}

export function encodeIndex(previous, records) {
  const next = new Map(previous.records)
  for (const record of records) next.set(helperKey(record), record)
  newEntries(previous, next)
  return Buffer.from(
    JSON.stringify(
      {
        schema: 1,
        parent: previous.digest,
        records: [...next.keys()].sort().map((key) => next.get(key)),
      },
      null,
      2,
    ) + '\n',
  )
}

export function loadHelperStore(io, { initialize, sha }) {
  const releases = io.releases()
  const services = releases
    .filter(({ tag_name }) => tag_name === storeTag || tag_name.startsWith(storeTag + '-'))
    .sort((a, b) => a.tag_name.localeCompare(b.tag_name))
  const [latest, ...older] = datedNightlyTags(releases)
  if (!latest) throw new Error('Darwin helper storage requires a published dated Nightly')
  const { provenance, bytes } = io.provenance(latest.tag_name)
  if (
    provenance.schema !== 1 ||
    provenance.tag !== latest.tag_name ||
    !/^[a-f0-9]{40}$/.test(provenance.sha) ||
    !/^[1-9][0-9]*$/.test(provenance.runId) ||
    !/^[1-9][0-9]*$/.test(provenance.runAttempt) ||
    io.tagCommit(latest.tag_name) !== provenance.sha ||
    !io.onMain(provenance.sha) ||
    !io.ancestor(provenance.sha, sha)
  ) {
    throw new Error('dated Nightly does not match its signed Darwin helper provenance on main')
  }
  const matches = provenance.artifacts.filter(({ name }) => name === indexFile)
  if (!services.length && !matches.length && initialize && !io.storeTagExists()) {
    for (const release of older) {
      if (
        io.provenance(release.tag_name).provenance.artifacts.some(({ name }) => name === indexFile)
      ) {
        throw new Error('an older dated Nightly records an initialized Darwin helper store')
      }
    }
    return {
      digest: null,
      records: new Map(),
      locations: new Map(),
      counts: [],
      markers: [],
      restore: () => undefined,
    }
  }
  if (initialize || !services.length || matches.length !== 1) {
    throw new Error(
      'missing or ambiguous Darwin helper index and service release (check initialization)',
    )
  }
  const [entry] = matches
  const { locations, counts, markers } = locateAssets(io, services)
  const expectedMarker = marker(latest.tag_name, bytes)
  const checkpoint = markers.at(-1)
  if (
    checkpoint !== expectedMarker ||
    markers.filter((name) => name.startsWith(expectedMarker.slice(0, 19))).length !== 1
  ) {
    throw new Error('latest dated Nightly and Darwin helper service checkpoint disagree')
  }
  const index = io.download(latest.tag_name, indexFile)
  if (index.length !== entry.size || sha256(index) !== entry.sha256) {
    throw new Error('Darwin helper index differs from signed Nightly inventory')
  }
  const { records } = parseIndex(index)
  for (const record of records.values()) {
    if (!locations.has(blobName(record)))
      throw new Error(`${helperKey(record)}: stored Darwin helper is missing`)
  }
  return {
    digest: sha256(index),
    records,
    locations,
    counts,
    markers,
    restore(key) {
      const record = records.get(helperKey(key))
      if (record) {
        const name = blobName(record)
        return { record, signed: verifyBlob(record, io.download(locations.get(name), name)) }
      }
    },
  }
}

export function stageHelperStore(
  io,
  previous,
  { index, signedInventory, sha, tag, blob, write, shardLimit = blobLimit },
) {
  const next = parseIndex(index)
  if (next.parent !== previous.digest)
    throw new Error('Darwin helper index changed during the build')
  const additions = newEntries(previous, next.records)
  const payloads = new Map()
  for (const record of additions) {
    const name = blobName(record)
    payloads.set(name, verifyBlob(record, payloads.get(name) ?? blob(name)))
  }
  const name = marker(tag, signedInventory)
  const current = previous.markers.at(-1)
  if (current && name.slice(0, 19) <= current.slice(0, 19)) {
    throw new Error(
      'Darwin helper checkpoint must advance the dated Nightly (wait for the next UTC minute before rebuilding)',
    )
  }
  if (!write) return
  // Only discard checkpoints older than the authenticated current Nightly.
  // Keep that checkpoint until the next dated release has actually committed.
  for (const old of previous.markers.slice(0, -1)) io.removeCheckpoint(old)
  let shard = Math.max(0, previous.counts.length - 1)
  let used = previous.counts[shard] ?? 0
  if (previous.digest === null) io.initialize(sha, shardTag(0))
  const locations = new Map(previous.locations)
  for (const record of additions) {
    const blobAsset = blobName(record)
    if (!locations.has(blobAsset)) {
      if (used >= shardLimit) {
        shard += 1
        const nextTag = shardTag(shard)
        if (io.storeTagExists(nextTag)) throw new Error(`${nextTag}: service tag has no release`)
        io.initialize(sha, nextTag)
        used = 0
      }
      const target = shardTag(shard)
      io.upload(blobAsset, payloads.get(blobAsset), target)
      locations.set(blobAsset, target)
      used += 1
    }
    verifyBlob(record, io.download(locations.get(blobAsset), blobAsset))
  }
  io.upload(name, signedInventory, storeTag)
  if (!io.download(storeTag, name).equals(signedInventory)) {
    throw new Error('uploaded Darwin helper checkpoint differs from signed Nightly inventory')
  }
}

export function githubHelperStore(work) {
  const gh = (args) => execFileSync('gh', args, { maxBuffer: 128 * 1024 * 1024 })
  const get = (path) => JSON.parse(gh(['api', `repos/{owner}/{repo}/${path}`]))
  const list = (path) =>
    JSON.parse(
      gh(['api', '--paginate', '--slurp', `repos/{owner}/{repo}/${path}?per_page=100`]),
    ).flat()
  function download(tag, name) {
    gh(['release', 'download', tag, '--pattern', name, '--dir', work, '--clobber'])
    return readFileSync(join(work, name))
  }
  function tagCommit(tag) {
    let { object } = get(`git/ref/tags/${tag}`)
    if (object.type === 'tag') ({ object } = get(`git/tags/${object.sha}`))
    if (object.type !== 'commit') throw new Error(`${tag} does not point to a commit`)
    return object.sha
  }
  function ancestor(base, head) {
    const comparison = get(`compare/${base}...${head}?per_page=1`)
    return (
      ['ahead', 'identical'].includes(comparison.status) &&
      comparison.merge_base_commit.sha === base
    )
  }
  return {
    releases: () => list('releases'),
    assets: (id) => list(`releases/${id}/assets`),
    storeTagExists: (tag = storeTag) =>
      get(`git/matching-refs/tags/${tag}`).some(({ ref }) => ref === `refs/tags/${tag}`),
    tagCommit,
    ancestor,
    onMain: (sha) => ancestor(sha, 'main'),
    download,
    provenance(tag) {
      const bytes = download(tag, 'nightly.json')
      download(tag, 'nightly.json.sig')
      return {
        bytes,
        provenance: verifyFile(work, 'nightly.json', releaseKeys('internal/update/keyring.go')),
      }
    },
    initialize(sha, tag) {
      gh([
        'release',
        'create',
        tag,
        '--prerelease',
        '--latest=false',
        '--target',
        sha,
        '--title',
        'Darwin helper store',
        '--notes',
        'Content-addressed signed Darwin helpers for Nightly.',
      ])
    },
    upload(name, bytes, tag) {
      const path = join(work, 'upload', name)
      mkdirSync(join(work, 'upload'), { recursive: true })
      writeFileSync(path, bytes)
      gh(['release', 'upload', tag, path])
    },
    removeCheckpoint(name) {
      gh(['release', 'delete-asset', storeTag, name, '--yes'])
    },
  }
}
