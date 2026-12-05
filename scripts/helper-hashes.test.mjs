// node --test scripts/helper-hashes.test.mjs
//
// The helper hash files have one format — `<goos>-<goarch> <sha256>` — written
// by three release jobs and read by a fourth. The reader spelled the platform
// `darwin/<arch>`, which matches no line, so every scheduled nightly from
// 2026-11-02 stopped in the signing job before it signed anything
// (nocx-vh2hr.1.18). The tests run the workflow's real writers and signer
// against one fixture and fail while their hash keys disagree.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { gunzipSync, gzipSync } from 'node:zlib'
import { sameSignedHashes } from './darwin-helper-reuse.mjs'
import { lookupHash } from './helper-hashes.mjs'

const WORKFLOW = readFileSync(
  new URL('../.github/workflows/release-build.yml', import.meta.url),
  'utf8',
)

// The run blocks of the steps with this name, dedented. The release logic
// lives in YAML, so the test executes the YAML's own shell rather than a copy.
// Both build jobs carry a step of the same name, so every match is returned.
function stepRuns(name) {
  const lines = WORKFLOW.split('\n')
  const starts = []
  lines.forEach((line, i) => {
    if (line.trim() === `- name: ${name}`) starts.push(i)
  })
  assert.ok(starts.length > 0, `the workflow has no step named ${name}`)
  return starts.map((start) => {
    const runAt = lines.findIndex((line, i) => i > start && line.trim() === 'run: |')
    assert.notEqual(runAt, -1, `${name} has no run block`)
    const indent = lines[runAt].search(/\S/)
    const block = []
    for (let i = runAt + 1; i < lines.length; i++) {
      const line = lines[i]
      if (line.trim() !== '' && line.search(/\S/) <= indent) break
      block.push(line)
    }
    const width = Math.min(...block.filter((line) => line.trim()).map((line) => line.search(/\S/)))
    return block.map((line) => (line.trim() ? line.slice(width) : '')).join('\n')
  })
}

function stepRun(name) {
  return stepRuns(name)[0]
}

const LOCAL = {
  'darwin-amd64': 'darwin amd64 helper bytes',
  'darwin-arm64': 'darwin arm64 helper bytes',
  'linux-amd64': 'linux amd64 helper bytes',
}
const REMOTE = {
  'linux-amd64': 'remote linux amd64 helper bytes',
  'linux-arm64': 'remote linux arm64 helper bytes',
  'darwin-amd64': 'remote darwin amd64 helper bytes',
  'darwin-arm64': 'remote darwin arm64 helper bytes',
}

const sha256 = (text) => createHash('sha256').update(text).digest('hex')

// A checkout-shaped directory with the helper artifacts every writer reads.
// The signing step also runs `scripts/helper-hashes.mjs`, so the one owner is
// copied in beside them.
function fixture() {
  const dir = mkdtempSync(join(tmpdir(), 'nocx-helper-hashes-'))
  const local = join(dir, 'internal/helper/deploy/artifacts/bin/local')
  const remote = join(dir, 'internal/helper/deploy/artifacts/bin')
  mkdirSync(local, { recursive: true })
  mkdirSync(remote, { recursive: true })
  mkdirSync(join(dir, 'scripts'), { recursive: true })
  copyFileSync(
    new URL('./helper-hashes.mjs', import.meta.url),
    join(dir, 'scripts/helper-hashes.mjs'),
  )
  for (const [platform, bytes] of Object.entries(LOCAL))
    writeFileSync(join(local, `nocx-helper-${platform}.gz`), gzipSync(Buffer.from(bytes)))
  for (const [platform, bytes] of Object.entries(REMOTE))
    writeFileSync(join(remote, `nocx-helper-${platform}.gz`), gzipSync(Buffer.from(bytes)))
  return dir
}

function run(block, dir) {
  return execFileSync('bash', ['-c', block], {
    cwd: dir,
    env: { ...process.env, RUNNER_TEMP: dir, VERSION: '0.0.0' },
    encoding: 'utf8',
  })
}

// THE THREE WRITERS AND THE ONE LOOKUP, EXECUTED. The signing job's file is
// later diffed against both build jobs' embedded lists, so format and order
// are part of the contract, not incidental.
test('every writer produces the one file the signing lookup reads', () => {
  const writers = [
    [
      'helpers job',
      stepRun('Hash the local helpers the build jobs must have embedded'),
      'helper-local-hashes.txt',
    ],
    [
      'signing job',
      stepRun('Hash the signed helpers the build jobs must embed'),
      'helper-local-hashes-signed.txt',
    ],
    [
      'macOS build job',
      stepRuns('Hash the helper bytes this job embedded')[0],
      'embedded-local-hashes.txt',
    ],
    [
      'Linux build job',
      stepRuns('Hash the helper bytes this job embedded')[1],
      'embedded-local-hashes.txt',
    ],
  ]
  const produced = []
  for (const [label, step, file] of writers) {
    const dir = fixture()
    run(step, dir)
    const text = readFileSync(join(dir, file), 'utf8')
    produced.push([label, text])
    for (const [platform, bytes] of Object.entries(LOCAL)) {
      assert.equal(
        lookupHash(text, platform),
        sha256(bytes),
        `${label} wrote no ${platform} line the lookup can read:\n${text}`,
      )
    }
  }
  for (const [label, text] of produced.slice(1))
    assert.equal(text, produced[0][1], `${label} and the helpers job disagree on format or order`)
})

// Execute the release's signing command against its own hash writers. Only the
// Apple tools and the Actions API are replaced in this Linux fixture.
test('the signing step uses the writer key and preserves all four signed files on a hit', (t) => {
  const signing = WORKFLOW.match(/^\s*run: (node scripts\/darwin-helper-reuse\.mjs)$/m)?.[1]
  assert.ok(signing, 'the release job must run the signing command')
  const archiveDir = mkdtempSync(join(tmpdir(), 'nocx-signed-action-artifacts-'))
  t.after(() => rmSync(archiveDir, { recursive: true, force: true }))
  const artifacts = []
  const source = {
    id: 11,
    repository_id: 42,
    head_repository_id: 42,
    head_branch: 'main',
    head_sha: 'a'.repeat(40),
  }
  const producer = {
    id: source.id,
    head_branch: 'main',
    head_sha: source.head_sha,
    repository: { id: 42 },
    head_repository: { id: 42 },
    path: '.github/workflows/nightly.yml',
    status: 'completed',
    conclusion: 'success',
    event: 'workflow_dispatch',
    run_started_at: '2026-12-05T00:00:00Z',
  }
  writeFileSync(join(archiveDir, 'run.json'), JSON.stringify(producer))

  function build(runID, { changed = false, corrupted = false } = {}) {
    const dir = fixture()
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    copyFileSync(
      new URL('./darwin-helper-reuse.mjs', import.meta.url),
      join(dir, 'scripts/darwin-helper-reuse.mjs'),
    )
    const helpers = join(dir, 'internal/helper/deploy/artifacts/bin')
    const firstHelper = join(helpers, 'nocx-helper-darwin-amd64.gz')
    if (changed) writeFileSync(firstHelper, gzipSync(Buffer.from('changed darwin amd64 helper')))
    const initial = readFileSync(firstHelper)
    for (const [step, file] of [
      ['Hash the deployable helpers the signing job signs', 'helper-hashes.txt'],
      ['Hash the local helpers the build jobs must have embedded', 'helper-local-hashes.txt'],
    ]) {
      run(stepRun(step), dir)
      mkdirSync(join(dir, 'hashes/unsigned'), { recursive: true })
      renameSync(join(dir, file), join(dir, 'hashes/unsigned', file))
    }

    const bin = join(dir, 'tools')
    mkdirSync(bin)
    const tools = {
      go: '#!/bin/sh\nprintf "%s\\n" "#!/bin/sh" "test \\"\\$1\\" = -certificate-sha1" > "$3"\nchmod +x "$3"\n',
      codesign: '#!/bin/sh\nprintf " [signed in run %s]" "$GITHUB_RUN_ID" >> "$6"\n',
      lipo: '#!/bin/sh\nif grep -q amd64 "$2"; then echo x86_64; else echo arm64; fi\n',
      gh: [
        '#!/usr/bin/env node',
        'const fs = require("node:fs"), p = require("node:path"), c = require("node:crypto");',
        'const root = process.env.FAKE_ACTIONS, route = process.argv[3];',
        'const load = file => JSON.parse(fs.readFileSync(p.join(root, file)));',
        'if (route.endsWith("/actions/artifacts")) {',
        '  const name = process.argv.find(arg => arg.startsWith("name=")).slice(5);',
        '  const artifacts = load("artifacts.json").filter(a => a.name === name).map(a => ({',
        '    ...a, digest: "sha256:" + c.createHash("sha256").update(fs.readFileSync(p.join(root, a.id + ".zip"))).digest("hex"),',
        '  }));',
        '  process.stdout.write(JSON.stringify([{ artifacts }]));',
        '} else if (route.endsWith("/actions/runs/11")) process.stdout.write(JSON.stringify(load("run.json")));',
        'else if (route.endsWith("/zip")) process.stdout.write(fs.readFileSync(p.join(root, route.split("/").at(-2) + ".zip")));',
        'else throw Error(route);',
      ].join('\n'),
    }
    for (const [name, script] of Object.entries(tools))
      writeFileSync(join(bin, name), script, { mode: 0o700 })
    writeFileSync(join(archiveDir, 'artifacts.json'), JSON.stringify(artifacts))
    const command = () =>
      execFileSync('bash', ['-c', signing], {
        cwd: dir,
        encoding: 'utf8',
        stdio: 'pipe',
        env: {
          ...process.env,
          PATH: bin + ':' + process.env.PATH,
          FAKE_ACTIONS: archiveDir,
          SIGN_IDENTITY: 'A'.repeat(40),
          GITHUB_REPOSITORY: 'owner/repo',
          GITHUB_REPOSITORY_ID: '42',
          GITHUB_RUN_ID: String(runID),
          GITHUB_OUTPUT: join(dir, 'outputs'),
          GITHUB_REF: 'refs/heads/main',
          RECORD_DARWIN_HELPERS: 'true',
        },
      })
    if (corrupted) {
      assert.throws(command, /restored signed SHA-256 does not match/)
      assert.deepEqual(readFileSync(firstHelper), initial, 'a corrupt hit must never be packaged')
      assert.equal(existsSync(join(dir, 'outputs')), false)
      return
    }
    const output = command()
    const provenance = JSON.parse(readFileSync(join(dir, 'darwin-helper-provenance.json'), 'utf8'))
    for (const record of Object.values(provenance)) {
      const path = join(
        helpers,
        record.variant === 'local' ? 'local' : '',
        'nocx-helper-' + record.platform + '.gz',
      )
      assert.equal(sha256(gunzipSync(readFileSync(path))), record.signed)
    }
    return { dir, output, provenance }
  }

  const first = build(11)
  assert.equal((first.output.match(/: signed /g) ?? []).length, 4)
  const helperPaths = Object.keys(first.provenance)
  const pack = (archive, cwd) =>
    execFileSync('python3', ['-m', 'zipfile', '-c', archive, 'helper', 'record.json'], { cwd })
  for (const [index, helper] of helperPaths.entries()) {
    const cwd = join(first.dir, 'darwin-helper-reuse', helper)
    const id = 100 + index
    pack(join(archiveDir, id + '.zip'), cwd)
    const output = readFileSync(join(first.dir, 'outputs'), 'utf8').trim().split('\n')[index]
    artifacts.push({
      id,
      name: output.split('=')[1],
      expired: false,
      created_at: '2026-12-05T00:01:00Z',
      workflow_run: source,
    })
  }
  const second = build(12)
  assert.equal((second.output.match(/: reused /g) ?? []).length, 4)
  assert.deepEqual(sameSignedHashes(first.provenance, second.provenance), helperPaths)

  const mixed = build(13, { changed: true })
  assert.equal((mixed.output.match(/: reused /g) ?? []).length, 3)
  assert.match(mixed.output, /deploy\/darwin-amd64: signed /)
  assert.notEqual(mixed.provenance[helperPaths[0]].signed, first.provenance[helperPaths[0]].signed)

  const broken = join(first.dir, 'darwin-helper-reuse', helperPaths[0])
  writeFileSync(join(broken, 'helper'), 'corrupt payload')
  const badArchive = join(archiveDir, artifacts[0].id + '.zip')
  rmSync(badArchive)
  pack(badArchive, broken)
  build(14, { corrupted: true })
})
