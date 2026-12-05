// Nightly authenticates the index. The service release keeps blobs and a
// publication marker so a missing latest dated release cannot look like a miss.
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { datedNightlyTags, releaseKeys, verifyFile } from './publish-nightly.mjs'

export const indexFile = 'darwin-helper-index.json'
const storeTag = 'darwin-helper-store'
const digest = /^[a-f0-9]{64}$/
const markerPattern = /^index-(\d{12})-[a-f0-9]{64}\.json$/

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
  const services = releases.filter(({ tag_name }) => tag_name === storeTag)
  if (services.length > 1 || services.some(({ prerelease, draft }) => !prerelease || draft)) {
    throw new Error('ambiguous Darwin helper service release')
  }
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
    return { digest: null, records: new Map(), assets: new Set(), restore: () => undefined }
  }
  if (initialize || services.length !== 1 || matches.length !== 1) {
    throw new Error(
      'missing or ambiguous Darwin helper index and service release (check initialization)',
    )
  }
  const [entry] = matches
  const assets = new Set(io.assets(services[0].id).map(({ name }) => name))
  const markers = [...assets].filter((name) => markerPattern.test(name)).sort()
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
    if (!assets.has(blobName(record)))
      throw new Error(`${helperKey(record)}: stored Darwin helper is missing`)
  }
  return {
    digest: sha256(index),
    records,
    assets,
    restore(key) {
      const record = records.get(helperKey(key))
      if (record)
        return { record, signed: verifyBlob(record, io.download(storeTag, blobName(record))) }
    },
  }
}

export function stageHelperStore(io, previous, { index, signedInventory, sha, tag, blob, write }) {
  const next = parseIndex(index)
  if (next.parent !== previous.digest)
    throw new Error('Darwin helper index changed during the build')
  const additions = newEntries(previous, next.records)
  const payloads = new Map()
  for (const record of additions) {
    const name = blobName(record)
    payloads.set(name, verifyBlob(record, payloads.get(name) ?? blob(name)))
  }
  if (!write) return
  if (previous.digest === null) io.initialize(sha)
  const assets = new Set(previous.assets)
  for (const record of additions) {
    const name = blobName(record)
    if (!assets.has(name)) {
      io.upload(name, payloads.get(name))
      assets.add(name)
    }
    verifyBlob(record, io.download(storeTag, name))
  }
  const name = marker(tag, signedInventory)
  io.upload(name, signedInventory)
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
    storeTagExists: () =>
      get(`git/matching-refs/tags/${storeTag}`).some(({ ref }) => ref === `refs/tags/${storeTag}`),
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
    initialize(sha) {
      gh([
        'release',
        'create',
        storeTag,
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
    upload(name, bytes) {
      const path = join(work, 'upload', name)
      mkdirSync(join(work, 'upload'), { recursive: true })
      writeFileSync(path, bytes)
      gh(['release', 'upload', storeTag, path])
    },
  }
}
