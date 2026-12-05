import { execFileSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { gunzipSync, gzipSync } from 'node:zlib'
import { lookupHash, platformOfArtifact } from './helper-hashes.mjs'
import { verifyReleaseAsset } from './publish-nightly.mjs'
import {
  blobName,
  encodeIndex,
  githubHelperStore,
  helperKey,
  indexFile,
  loadHelperStore,
  sha256,
  verifyBlob,
} from './darwin-helper-store.mjs'

const variants = ['deploy', 'local']
const platforms = { 'darwin-amd64': 'x86_64', 'darwin-arm64': 'arm64' }

function checkInput(key, expected) {
  helperKey(key)
  if (key.unsigned !== expected) {
    throw new Error(
      key.variant + '/' + key.platform + ': unsigned SHA-256 ' + key.unsigned + ' != ' + expected,
    )
  }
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
  checkInput(key, expected)
  const prior = restore(key)
  if (prior && helperKey(prior.record) !== helperKey(key)) throw new Error('invalid reuse record')
  const signed = prior ? verifyBlob(prior.record, prior.signed) : sign(unsigned)
  verify(signed)
  return {
    signed,
    reused: Boolean(prior),
    record: { ...key, signed: sha256(signed), size: signed.length },
  }
}

export function sameSignedHashes(before, after) {
  return variants.flatMap((variant) =>
    Object.keys(platforms).map((platform) => {
      const path = variant + '/' + platform
      const left = before[path]
      const right = after[path]
      if (!left || !right) throw new Error(path + ': missing provenance')
      if (
        left.variant !== variant ||
        left.platform !== platform ||
        helperKey(left) !== helperKey(right)
      ) {
        throw new Error(path + ': inputs differ')
      }
      blobName(left)
      if (left.signed !== right.signed || left.size !== right.size)
        throw new Error(path + ': signed SHA-256 or size differs')
      return path
    }),
  )
}

function command(tool, args) {
  return execFileSync(tool, args, { maxBuffer: 128 * 1024 * 1024 })
}

function verifyDarwinFile(verifier, certificate, platform, path) {
  if (command('lipo', ['-archs', path]).toString().trim() !== platforms[platform]) {
    throw new Error(path + ': unexpected Mach-O architecture')
  }
  command(verifier, ['-certificate-sha1', certificate, path])
}

function verifyShippedHelpers(variant, provenance, path, version) {
  const certificate = process.env.SIGN_IDENTITY
  if (!/^[0-9A-F]{40}$/.test(certificate)) throw new Error('missing Darwin helper signing identity')
  const records = JSON.parse(readFileSync(provenance, 'utf8'))
  const work = mkdtempSync(join(tmpdir(), 'nocx-verify-shipped-'))
  try {
    const verifier = join(work, 'check-helper-signature')
    command('go', ['build', '-o', verifier, './cmd/check-helper-signature'])
    for (const [platform, arch] of Object.entries(platforms)) {
      const key = variant + '/' + platform
      const record = records[key]
      if (
        record?.variant !== variant ||
        record.platform !== platform ||
        record.certificate !== certificate
      )
        throw new Error(key + ': missing or invalid signing provenance')
      let file
      if (variant === 'local') {
        file = join(work, 'nocx-helper-' + platform)
        const archive = execFileSync(
          '/usr/bin/arch',
          ['-' + arch, join(path, 'Contents/MacOS/nocx-server'), '--build-info'],
          {
            env: { ...process.env, NOCX_BUILD_INFO_LOCAL_HELPER: '1' },
            maxBuffer: 128 * 1024 * 1024,
            timeout: 30000,
          },
        )
        if (archive[0] !== 0x1f || archive[1] !== 0x8b)
          throw new Error(key + ': packaged nocx-server did not return an embedded local helper')
        const bytes = verifyBlob(record, gunzipSync(archive))
        writeFileSync(file, bytes, { mode: 0o700 })
      } else {
        const name = 'nocx-helper-' + version + '-' + platform
        verifyReleaseAsset(path, name, { sha256: record.signed, size: record.size })
        file = join(path, name)
      }
      verifyDarwinFile(verifier, certificate, platform, file)
      console.log(platform + ' ' + record.signed)
    }
  } finally {
    rmSync(work, { recursive: true, force: true })
  }
}

function signDarwinHelpers() {
  const certificate = process.env.SIGN_IDENTITY
  if (!/^[0-9A-F]{40}$/.test(certificate)) throw new Error('missing Darwin helper signing identity')
  const work = mkdtempSync(join(tmpdir(), 'nocx-sign-'))
  try {
    const verifier = join(work, 'check-helper-signature')
    const bin = join(work, 'nocx-helper')
    const durable = process.env.DARWIN_HELPER_STORE === 'true'
    const previous =
      durable &&
      loadHelperStore(githubHelperStore(work), {
        initialize: process.env.INIT_DARWIN_HELPER_STORE === 'true',
        sha: process.env.BUILD_SHA,
      })
    const records = {}
    const inputs = variants.flatMap((variant) => {
      const local = variant === 'local'
      const dir = join('internal/helper/deploy/artifacts/bin', local ? 'local' : '')
      const hashes = readFileSync(
        join('hashes/unsigned', local ? 'helper-local-hashes.txt' : 'helper-hashes.txt'),
        'utf8',
      )
      return Object.keys(platforms).map((target) => {
        const gz = join(dir, 'nocx-helper-' + target + '.gz')
        const platform = platformOfArtifact(gz)
        const expected = lookupHash(hashes, platform)
        const unsigned = gunzipSync(readFileSync(gz))
        const key = { variant, platform, certificate, unsigned: sha256(unsigned) }
        checkInput(key, expected)
        return {
          variant,
          platform,
          expected,
          unsigned,
          gz,
          known: !!previous && previous.records.has(helperKey(key)),
        }
      })
    })
    // Verify known bytes before signing new inputs, regardless of variant.
    inputs.sort((a, b) => Number(b.known) - Number(a.known))
    command('go', ['build', '-o', verifier, './cmd/check-helper-signature'])
    for (const { variant, platform, expected, unsigned, gz } of inputs) {
      const result = prepareHelper({
        variant,
        platform,
        certificate,
        expected,
        unsigned,
        restore: (key) => (previous ? previous.restore(key) : undefined),
        sign(bytes) {
          writeFileSync(bin, bytes, { mode: 0o700 })
          command('codesign', ['--force', '--sign', certificate, '-i', 'dev.nocx.helper', bin])
          return readFileSync(bin)
        },
        verify(bytes) {
          writeFileSync(bin, bytes, { mode: 0o700 })
          verifyDarwinFile(verifier, certificate, platform, bin)
        },
      })
      writeFileSync(gz, gzipSync(result.signed, { level: 9 }))
      const path = variant + '/' + platform
      records[path] = result.record
      console.log(path + ': ' + (result.reused ? 'reused ' : 'signed ') + result.record.signed)
      if (previous && !result.reused) {
        const dir = join('darwin-helper-store', 'blobs')
        mkdirSync(dir, { recursive: true })
        writeFileSync(join(dir, blobName(result.record)), result.signed)
      }
    }
    writeFileSync('darwin-helper-provenance.json', JSON.stringify(records, null, 2) + '\n')
    if (previous) {
      mkdirSync('darwin-helper-store', { recursive: true })
      writeFileSync(
        join('darwin-helper-store', indexFile),
        encodeIndex(previous, Object.values(records)),
      )
    }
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
    } else if (args.length === 3 && args[0] === 'verify-local') {
      verifyShippedHelpers('local', args[1], args[2])
    } else if (args.length === 4 && args[0] === 'verify-deploy') {
      verifyShippedHelpers('deploy', args[1], args[2], args[3])
    } else
      throw new Error(
        'expected compare <first.json> <second.json>, verify-local <provenance> <app>, or verify-deploy <provenance> <dir> <version>',
      )
  } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}
