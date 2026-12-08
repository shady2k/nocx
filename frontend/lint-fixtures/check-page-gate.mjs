#!/usr/bin/env node
/**
 * The pane-page gate's fixture runner (nocx-e6kmg.2).
 *
 * The gate's rules (lint-fixtures/pane-page-rules.mjs) need the TypeScript
 * checker: aliases, re-exports, intermediate classes and same-name symbols are
 * resolved by symbol, which no name-based check can answer. The fixture files
 * therefore exist nowhere on disk — the runner injects each fixture's text at
 * a virtual path inside a real project program (`src/__gate/pane-*.tsx` for
 * application code, `src/ui/__gate/ui-*.tsx` for kit wrappers) and lints it
 * through the SAME rule objects production wires in.
 *
 * `page-gate-fixture/manifest.json` is the contract: every fixture file must
 * appear exactly once, and every entry names the (rule, messageId) pairs that
 * must fire — negative fixtures name what must be caught, `ok-*` fixtures
 * name nothing and must stay silent. A fixture outside the manifest, or an
 * expectation that stops matching, is an error, not a pass: this is how a
 * weakened rule fails loudly instead of quietly.
 *
 * Output: one JSON line per message (for gate.sh to grep rule ids), then a
 * summary on stderr. Exit 1 when any expectation is violated.
 *
 * Invocation: node lint-fixtures/check-page-gate.mjs   (from frontend/)
 */

import { readFileSync, readdirSync, existsSync } from 'node:fs'
import { resolve, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import { Linter } from 'eslint'
import tseslint from 'typescript-eslint'
import ts from 'typescript'
import { panePageRules, PAGE_GATE_RULE_IDS } from './pane-page-rules.mjs'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const FRONTEND_DIR = resolve(__dirname, '..')
const FIXTURE_DIR = resolve(__dirname, 'page-gate-fixture')

/** Fixture file → the virtual path it is type-checked at. Application code
 *  lives at src/__gate/, kit wrappers inside src/ui/__gate/ — the pane rule
 *  recognises a wrapper by its declaration living under src/ui/, so the
 *  positive wrapper fixture must sit there. */
function virtualPathFor(name) {
  if (name.startsWith('ui-')) return `src/ui/__gate/${name}`
  return `src/__gate/${name}`
}

function buildProgram() {
  const configPath = resolve(FRONTEND_DIR, 'tsconfig.json')
  const read = ts.readConfigFile(configPath, (file) => ts.sys.readFile(file))
  if (read.error) {
    throw new Error(ts.flattenDiagnosticMessageText(read.error.messageText, '\n'))
  }
  const parsed = ts.parseJsonConfigFileContent(read.config, ts.sys, FRONTEND_DIR)

  const sources = new Map()
  for (const entry of readdirSync(FIXTURE_DIR)) {
    if (!/\.tsx$/.test(entry)) continue
    sources.set(
      resolve(FRONTEND_DIR, virtualPathFor(entry)),
      readFileSync(resolve(FIXTURE_DIR, entry), 'utf8'),
    )
  }

  const host = ts.createCompilerHost(parsed.options, true)
  const originalGetSourceFile = host.getSourceFile.bind(host)
  // One object per virtual file, EVER: the checker binds an import to the
  // module's source-file object, and a fresh createSourceFile per call makes
  // the import symbol resolve to a different instance than the program holds
  // — the alias answers 'unknown' and every cross-file resolution dies.
  const created = new Map()
  host.getSourceFile = (fileName, languageVersion, onError, shouldCreateNewSourceFile) => {
    const text = sources.get(resolve(fileName))
    if (text === undefined) {
      return originalGetSourceFile(fileName, languageVersion, onError, shouldCreateNewSourceFile)
    }
    const key = resolve(fileName)
    if (shouldCreateNewSourceFile || !created.has(key)) {
      created.set(key, ts.createSourceFile(fileName, text, languageVersion, true))
    }
    return created.get(key)
  }
  host.fileExists = (fileName) => sources.has(resolve(fileName)) || ts.sys.fileExists(fileName)
  host.readFile = (fileName) => sources.get(resolve(fileName)) ?? ts.sys.readFile(fileName)
  // Module resolution also asks whether the directory exists before it
  // probes a candidate inside it — and a directory that exists only
  // virtually must answer yes, or the import binds to 'unknown'.
  const virtualDirs = new Set([...sources.keys()].map((p) => resolve(p, '..')))
  const originalDirectoryExists = host.directoryExists?.bind(host)
  host.directoryExists = (dir) =>
    virtualDirs.has(resolve(dir)) ||
    (originalDirectoryExists ? originalDirectoryExists(dir) : ts.sys.directoryExists(dir))
  return ts.createProgram([...parsed.fileNames, ...sources.keys()], parsed.options, host)
}

const linter = new Linter({ configType: 'flat' })

function configFor(program) {
  return [
    {
      files: ['src/**/*.{ts,tsx}'],
      languageOptions: {
        parser: tseslint.parser,
        parserOptions: { programs: [program] },
      },
      plugins: { nocx: { rules: panePageRules } },
      rules: Object.fromEntries(PAGE_GATE_RULE_IDS.map((id) => [id, 'error'])),
    },
  ]
}

/** Lint one fixture's text at its virtual path. Returns LintMessage[]. */
export function lintFixture(program, name) {
  const source = readFileSync(resolve(FIXTURE_DIR, name), 'utf8')
  return linter.verify(source, configFor(program), {
    filename: resolve(FRONTEND_DIR, virtualPathFor(name)),
  })
}

/** The manifest's expectation for one fixture, checked against the messages.
 *  Returns a list of difference strings (empty = the fixture behaves exactly
 *  as its entry says). */
export function expectDifferences(messages, expectation) {
  const actual = messages
    .filter((m) => PAGE_GATE_RULE_IDS.includes(m.ruleId ?? ''))
    .map((m) => `${m.ruleId}:${m.messageId ?? ''}`)
    .sort()
  const expected = expectation.map((e) => `${e.rule}:${e.messageId ?? ''}`).sort()
  const diffs = []
  const count = (list) => {
    const map = new Map()
    for (const item of list) map.set(item, (map.get(item) ?? 0) + 1)
    return map
  }
  const got = count(actual)
  const want = count(expected)
  for (const [key, n] of got) {
    if ((want.get(key) ?? 0) < n) diffs.push(`unexpected: ${key} (${n}×)`)
  }
  for (const [key, n] of want) {
    if ((got.get(key) ?? 0) < n) diffs.push(`missing: ${key} (wanted ${n}×)`)
  }
  return diffs
}

/** The whole contract, checked: returns the list of problems (empty = green).
 *  The CLI and the vitest gate share this entry, so they cannot disagree. */
export function checkPageGate() {
  const problems = []
  const manifestPath = resolve(FIXTURE_DIR, 'manifest.json')
  if (!existsSync(manifestPath)) return ['page-gate-fixture/manifest.json is missing']
  const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'))
  const fixtureFiles = readdirSync(FIXTURE_DIR)
    .filter((f) => f.endsWith('.tsx'))
    .sort()
  const listed = new Set(manifest.map((e) => e.file))
  for (const file of fixtureFiles) {
    if (!listed.has(file)) problems.push(`${file} is not in the manifest`)
  }
  for (const entry of manifest) {
    if (!fixtureFiles.includes(entry.file)) problems.push(`${entry.file} listed but absent`)
    if (!Array.isArray(entry.expect)) problems.push(`${entry.file} has no expect list`)
  }
  if (problems.length > 0) return problems

  const program = buildProgram()
  for (const entry of manifest) {
    let messages
    try {
      messages = lintFixture(program, entry.file)
    } catch (error) {
      problems.push(`${entry.file}: lint failed before the rules ran: ${error.message}`)
      continue
    }
    if (messages.some((m) => m.fatal)) {
      problems.push(`${entry.file}: did not parse`)
      continue
    }
    const diffs = expectDifferences(messages, entry.expect)
    if (diffs.length > 0) problems.push(`${entry.file}: contract violated — ${diffs.join('; ')}`)
  }
  return problems
}

// ── CLI entry point ──────────────────────────────────────────────────────────

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const manifestPath = resolve(FIXTURE_DIR, 'manifest.json')
  if (!existsSync(manifestPath)) {
    console.error(
      'page-gate-fixture/manifest.json is missing — the fixture contract is the manifest',
    )
    process.exit(1)
  }
  const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'))

  const fixtureFiles = readdirSync(FIXTURE_DIR)
    .filter((f) => f.endsWith('.tsx'))
    .sort()
  const problems = []
  const listed = new Set(manifest.map((e) => e.file))
  for (const file of fixtureFiles) {
    if (!listed.has(file)) problems.push(`${file} is not in the manifest`)
  }
  for (const entry of manifest) {
    if (!fixtureFiles.includes(entry.file)) problems.push(`${entry.file} listed but absent`)
    if (!Array.isArray(entry.expect)) problems.push(`${entry.file} has no expect list`)
  }
  if (problems.length > 0) {
    for (const p of problems) console.error(`manifest: ${p}`)
    process.exit(1)
  }

  const program = buildProgram()
  let exit = 0
  for (const entry of manifest) {
    let messages
    try {
      messages = lintFixture(program, entry.file)
    } catch (error) {
      console.error(`${entry.file}: lint failed before the rules ran: ${error.message}`)
      exit = 1
      continue
    }
    const fatal = messages.find((m) => m.fatal)
    if (fatal) {
      console.error(`${entry.file}: did not parse: ${fatal.message}`)
      exit = 1
      continue
    }
    for (const message of messages) {
      console.log(
        JSON.stringify({
          file: entry.file,
          rule: message.ruleId,
          messageId: message.messageId ?? null,
          line: message.line,
        }),
      )
    }
    const diffs = expectDifferences(messages, entry.expect)
    if (diffs.length > 0) {
      exit = 1
      console.error(`${entry.file}: contract violated — ${diffs.join('; ')}`)
    }
  }

  if (exit === 0) {
    console.error(`pane-page gate fixtures: ${manifest.length} checked, all match their manifest`)
  }
  process.exit(exit)
}
