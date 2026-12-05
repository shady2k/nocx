import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { gunzipSync, gzipSync } from 'node:zlib'
import { lookupHash, platformOfArtifact } from './helper-hashes.mjs'

const variants = ['deploy', 'local']
const platforms = { 'darwin-amd64': 'x86_64', 'darwin-arm64': 'arm64' }
const sha = /^[a-f0-9]{64}$/
const nightlyWorkflow = '.github/workflows/nightly.yml'
const maxBuffer = 128 * 1024 * 1024

export function sha256(bytes) {
  return createHash('sha256').update(bytes).digest('hex')
}

export function artifactName({ variant, platform, certificate, unsigned }) {
  if (
    !variants.includes(variant) ||
    !Object.hasOwn(platforms, platform) ||
    !/^[0-9A-F]{40}$/.test(certificate) ||
    !sha.test(unsigned)
  ) {
    throw new Error('invalid Darwin helper reuse key')
  }
  return `darwin-helper-v1-${variant}-${platform}-${certificate}-${unsigned}`
}

function checkedRecord(record, key) {
  if (
    !record ||
    !sha.test(record.signed) ||
    !Object.entries(key).every(([field, value]) => record[field] === value)
  ) {
    throw new Error(`invalid reuse record for ${key.variant}/${key.platform}`)
  }
  return record
}

export function prepareHelper({
  variant,
  platform,
  certificate,
  expected,
  unsigned,
  restore,
  sign,
  verify,
}) {
  const key = { variant, platform, certificate, unsigned: sha256(unsigned) }
  if (key.unsigned !== expected) {
    throw new Error(`${variant}/${platform}: unsigned SHA-256 ${key.unsigned} != ${expected}`)
  }
  const prior = restore(key)
  let signed
  if (prior) {
    const record = checkedRecord(prior.record, key)
    signed = prior.signed
    if (sha256(signed) !== record.signed) {
      throw new Error(`${variant}/${platform}: restored signed SHA-256 does not match its record`)
    }
  } else {
    signed = sign(unsigned)
  }
  verify(signed)
  return { signed, record: { ...key, signed: sha256(signed) }, reused: Boolean(prior) }
}

function sameRepositoryRun(source, repositoryId, currentRun) {
  return (
    Number.isSafeInteger(source?.id) &&
    source.id !== currentRun &&
    source.repository_id === repositoryId &&
    source.head_repository_id === repositoryId &&
    source.head_branch === 'main'
  )
}

export function trustedArtifact(artifact, run, repositoryId, currentRun) {
  const source = artifact.workflow_run
  return (
    artifact.expired === false &&
    sameRepositoryRun(source, repositoryId, currentRun) &&
    run.id === source.id &&
    run.repository?.id === repositoryId &&
    run.head_repository?.id === repositoryId &&
    run.head_branch === 'main' &&
    run.head_sha === source.head_sha &&
    run.status === 'completed' &&
    run.conclusion === 'success' &&
    run.path === nightlyWorkflow &&
    ['schedule', 'workflow_dispatch'].includes(run.event) &&
    Date.parse(artifact.created_at) >= Date.parse(run.run_started_at)
  )
}

function command(tool, args) {
  return execFileSync(tool, args, { maxBuffer })
}

function restoreFromActions({ key, work, repository, repositoryId, currentRun, runs }) {
  const name = artifactName(key)
  const api = (endpoint, ...flags) =>
    command('gh', ['api', `repos/${repository}/${endpoint}`, ...flags])
  const pages = JSON.parse(
    api(
      'actions/artifacts',
      '-X',
      'GET',
      '-f',
      `name=${name}`,
      '-F',
      'per_page=100',
      '--paginate',
      '--slurp',
    ),
  )
  const artifacts = pages.flatMap((page) => page.artifacts).sort((a, b) => a.id - b.id)
  for (const artifact of artifacts) {
    if (
      artifact.expired ||
      artifact.name !== name ||
      !sameRepositoryRun(artifact.workflow_run, repositoryId, currentRun)
    )
      continue
    const id = artifact.workflow_run.id
    if (!runs.has(id)) runs.set(id, JSON.parse(api(`actions/runs/${id}`)))
    if (!trustedArtifact(artifact, runs.get(id), repositoryId, currentRun)) continue

    if (!Number.isSafeInteger(artifact.id)) throw new Error(`${name}: invalid artifact ID`)
    const archive = api(`actions/artifacts/${artifact.id}/zip`)
    if (artifact.digest !== `sha256:${sha256(archive)}`) {
      throw new Error(`${name}: Actions archive digest mismatch (artifact ${artifact.id})`)
    }
    const zip = join(work, 'prior.zip')
    writeFileSync(zip, archive)
    const files = command('unzip', ['-Z1', zip]).toString().trim().split('\n').sort()
    if (files.length !== 2 || files[0] !== 'helper' || files[1] !== 'record.json') {
      throw new Error(`${name}: unexpected files in Actions artifact ${artifact.id}`)
    }
    console.log(`Restoring ${name} from Actions run ${id}, artifact ${artifact.id}`)
    return {
      record: JSON.parse(command('unzip', ['-p', zip, 'record.json'])),
      signed: command('unzip', ['-p', zip, 'helper']),
    }
  }
}

export function sameSignedHashes(before, after) {
  return variants.flatMap((variant) =>
    Object.keys(platforms).map((platform) => {
      const path = `${variant}/${platform}`
      const left = before[path]
      const right = after[path]
      if (!left || !right) throw new Error(`${path}: missing provenance`)
      const key = { variant, platform, certificate: left.certificate, unsigned: left.unsigned }
      artifactName(key)
      checkedRecord(left, key)
      checkedRecord(right, key)
      if (left.signed !== right.signed) throw new Error(`${path}: signed SHA-256 differs`)
      return path
    }),
  )
}

function signDarwinHelpers() {
  const { SIGN_IDENTITY: certificate, GITHUB_REPOSITORY: repository, GITHUB_REF: ref } = process.env
  const repositoryId = Number(process.env.GITHUB_REPOSITORY_ID)
  const currentRun = Number(process.env.GITHUB_RUN_ID)
  const useActions = ref === 'refs/heads/main'
  const recordForNightly = useActions && process.env.RECORD_DARWIN_HELPERS === 'true'
  if (
    !/^[0-9A-F]{40}$/.test(certificate) ||
    (useActions &&
      (!repository || !Number.isSafeInteger(repositoryId) || !Number.isSafeInteger(currentRun)))
  ) {
    throw new Error('missing Darwin helper signing identity or Actions run identity')
  }
  const work = mkdtempSync(join(tmpdir(), 'nocx-sign-'))
  try {
    const verifier = join(work, 'check-helper-signature')
    const bin = join(work, 'nocx-helper')
    const runs = new Map()
    const records = {}
    command('go', ['build', '-o', verifier, './cmd/check-helper-signature'])
    for (const variant of variants) {
      const local = variant === 'local'
      const dir = join('internal/helper/deploy/artifacts/bin', local ? 'local' : '')
      const hashes = readFileSync(
        join('hashes/unsigned', local ? 'helper-local-hashes.txt' : 'helper-hashes.txt'),
        'utf8',
      )
      for (const arch of ['amd64', 'arm64']) {
        const gz = join(dir, `nocx-helper-darwin-${arch}.gz`)
        const platform = platformOfArtifact(gz)
        const result = prepareHelper({
          variant,
          platform,
          certificate,
          expected: lookupHash(hashes, platform),
          unsigned: gunzipSync(readFileSync(gz)),
          restore(key) {
            if (useActions)
              return restoreFromActions({ key, work, repository, repositoryId, currentRun, runs })
          },
          sign(bytes) {
            writeFileSync(bin, bytes, { mode: 0o700 })
            command('codesign', ['--force', '--sign', certificate, '-i', 'dev.nocx.helper', bin])
            return readFileSync(bin)
          },
          verify(bytes) {
            writeFileSync(bin, bytes, { mode: 0o700 })
            if (command('lipo', ['-archs', bin]).toString().trim() !== platforms[platform]) {
              throw new Error(`${variant}/${platform}: unexpected Mach-O architecture`)
            }
            process.stdout.write(command(verifier, ['-certificate-sha1', certificate, bin]))
          },
        })
        writeFileSync(gz, gzipSync(result.signed, { level: 9 }))
        const index = `${variant}/${platform}`
        records[index] = result.record
        console.log(`${index}: ${result.reused ? 'reused' : 'signed'} ${result.record.signed}`)
        if (recordForNightly) {
          const out = join('darwin-helper-reuse', variant, platform)
          mkdirSync(out, { recursive: true })
          writeFileSync(join(out, 'record.json'), JSON.stringify(result.record))
          writeFileSync(join(out, 'helper'), result.signed)
          writeFileSync(
            process.env.GITHUB_OUTPUT,
            `${variant}-${arch}=${artifactName(result.record)}\n`,
            { flag: 'a' },
          )
        }
      }
    }
    writeFileSync('darwin-helper-provenance.json', JSON.stringify(records, null, 2) + '\n')
  } finally {
    rmSync(work, { recursive: true, force: true })
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const args = process.argv.slice(2)
  try {
    if (args.length === 0) signDarwinHelpers()
    else if (args.length === 3 && args[0] === 'compare') {
      const [before, after] = args.slice(1).map((file) => JSON.parse(readFileSync(file, 'utf8')))
      for (const helper of sameSignedHashes(before, after))
        console.log(`${helper} ${before[helper].signed}`)
    } else throw new Error('usage: darwin-helper-reuse.mjs [compare <first.json> <second.json>]')
  } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}
