#!/usr/bin/env node
/**
 * CI gate for the static Fig completion subset (ALX-5537 / nocx-1dcz0).
 *
 * Verifies:
 *   1. Schema & provenance metadata (schemaVersion, source, pinned commit, MIT).
 *   2. Static-only allowlist (no unexpected keys, no executable/generator fields,
 *      flags start with '-', descriptions bounded in length).
 *   3. Starter set cap (1..100 commands).
 *   4. License/attribution file exists and names MIT + the pinned commit.
 *   5. Compressed size budget (gzip level 9 <= MAX_GZIP_BYTES).
 */
import { existsSync, readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { gzipSync } from 'node:zlib'

const MAX_COMMANDS = 100
const MAX_GZIP_BYTES = 128 * 1024 // 128 KiB gzip(9) budget; measured 79-CLI set is ~103.71 KiB
const MAX_DESCRIPTION_LENGTH = 160
const MAX_NAME_LENGTH = 64
const MAX_DEPTH = 2
const COMMIT_RE = /^[0-9a-f]{40}$/
const ALLOWED_NODE_KEYS = new Set(['description', 'options', 'subcommands'])
const ALLOWED_OPTION_KEYS = new Set(['names', 'description'])

function fail(msg) {
  console.error(`fig:check: ${msg}`)
  process.exit(1)
}

function isPlainObject(v) {
  return v !== null && typeof v === 'object' && !Array.isArray(v)
}

function validateOption(opt, path) {
  if (!isPlainObject(opt)) fail(`${path}: option must be an object`)
  for (const key of Object.keys(opt)) {
    if (!ALLOWED_OPTION_KEYS.has(key)) fail(`${path}: disallowed option key "${key}"`)
  }
  if (!Array.isArray(opt.names) || opt.names.length === 0) {
    fail(`${path}: option.names must be a non-empty array`)
  }
  for (const name of opt.names) {
    if (
      typeof name !== 'string' ||
      !name.startsWith('-') ||
      name.length < 2 ||
      name.length > MAX_NAME_LENGTH ||
      /\s/.test(name)
    ) {
      fail(`${path}: invalid flag name ${JSON.stringify(name)}`)
    }
  }
  if (opt.description !== undefined) {
    if (
      typeof opt.description !== 'string' ||
      opt.description.length === 0 ||
      opt.description.length > MAX_DESCRIPTION_LENGTH
    ) {
      fail(`${path}: invalid option description length`)
    }
  }
}

function validateNode(node, path, depth) {
  if (!isPlainObject(node)) fail(`${path}: node must be an object`)
  for (const key of Object.keys(node)) {
    if (!ALLOWED_NODE_KEYS.has(key)) fail(`${path}: disallowed key "${key}"`)
  }
  if (node.description !== undefined) {
    if (
      typeof node.description !== 'string' ||
      node.description.length === 0 ||
      node.description.length > MAX_DESCRIPTION_LENGTH
    ) {
      fail(`${path}: invalid description length`)
    }
  }
  if (node.options !== undefined) {
    if (!Array.isArray(node.options)) fail(`${path}: options must be an array`)
    node.options.forEach((opt, i) => validateOption(opt, `${path}.options[${i}]`))
  }
  if (node.subcommands !== undefined) {
    if (depth >= MAX_DEPTH) fail(`${path}: subcommands exceed max depth ${MAX_DEPTH}`)
    if (!isPlainObject(node.subcommands)) fail(`${path}: subcommands must be an object`)
    for (const [name, sub] of Object.entries(node.subcommands)) {
      if (!name || name.length > MAX_NAME_LENGTH || /\s/.test(name) || name.startsWith('-')) {
        fail(`${path}.subcommands: invalid name ${JSON.stringify(name)}`)
      }
      validateNode(sub, `${path}.subcommands.${name}`, depth + 1)
    }
  }
}

const scriptDir = dirname(fileURLToPath(import.meta.url))
const jsonPath = resolve(scriptDir, '../src/suggest/fig-specs.json')
const licensePath = resolve(scriptDir, '../src/suggest/fig-specs.LICENSE.txt')

if (!existsSync(jsonPath)) fail(`missing ${jsonPath}`)
if (!existsSync(licensePath)) fail(`missing ${licensePath}`)

const raw = readFileSync(jsonPath)
let data
try {
  data = JSON.parse(raw.toString('utf8'))
} catch (err) {
  fail(`invalid JSON: ${err.message}`)
}

if (!isPlainObject(data)) fail('root must be an object')
if (data.schemaVersion !== 1) fail(`expected schemaVersion 1, got ${data.schemaVersion}`)
if (data.source !== 'withfig/autocomplete') fail(`unexpected source ${JSON.stringify(data.source)}`)
if (typeof data.commit !== 'string' || !COMMIT_RE.test(data.commit)) {
  fail(`commit must be a 40-char hex SHA, got ${JSON.stringify(data.commit)}`)
}
if (data.license !== 'MIT') fail(`expected MIT license, got ${JSON.stringify(data.license)}`)
if (!isPlainObject(data.commands)) fail('commands must be an object')

const commandNames = Object.keys(data.commands)
if (commandNames.length === 0 || commandNames.length > MAX_COMMANDS) {
  fail(`expected 1..${MAX_COMMANDS} commands, got ${commandNames.length}`)
}
for (const name of commandNames) {
  validateNode(data.commands[name], `commands.${name}`, 0)
}

const licenseText = readFileSync(licensePath, 'utf8')
if (!licenseText.includes('MIT License')) fail('fig-specs.LICENSE.txt missing MIT License text')
if (!licenseText.includes(data.commit))
  fail(`fig-specs.LICENSE.txt missing pinned commit ${data.commit}`)

const gzBytes = gzipSync(raw, { level: 9 }).length
if (gzBytes > MAX_GZIP_BYTES) {
  fail(
    `compressed size ${gzBytes} B (${(gzBytes / 1024).toFixed(2)} KiB) exceeds budget ${MAX_GZIP_BYTES} B (${(MAX_GZIP_BYTES / 1024).toFixed(2)} KiB)`,
  )
}

console.log(
  `fig:check ok — ${commandNames.length} commands, commit ${data.commit.slice(0, 12)}, ` +
    `raw ${(raw.length / 1024).toFixed(2)} KiB, gzip(9) ${(gzBytes / 1024).toFixed(2)} KiB / ${(MAX_GZIP_BYTES / 1024).toFixed(0)} KiB budget`,
)
