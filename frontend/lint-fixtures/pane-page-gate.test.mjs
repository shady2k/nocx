import { describe, expect, it } from 'vitest'
import { readFileSync, readdirSync } from 'node:fs'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

/**
 * The pane-page gate's own test (nocx-e6kmg.2).
 *
 * gate.sh proves the rules fire on the fixtures; this file proves the two
 * things a green gate.sh cannot:
 *
 *  1. the manifest is COMPLETE — every fixture file in the directory is
 *     listed exactly once, so a fixture cannot silently stop being checked;
 *  2. PRODUCTION WIRES THE FRAGMENT — eslint.config.js carries
 *     `panePageBlocks` with the three rule ids as errors, scoped to src/**,
 *     so a weakened or dropped rule fails here even if nothing else does.
 */

import { checkPageGate } from './check-page-gate.mjs'
import { PAGE_GATE_RULE_IDS } from './pane-page-rules.mjs'

const here = fileURLToPath(new URL('.', import.meta.url))
const FIXTURE_DIR = resolve(here, 'page-gate-fixture')
const FRONTEND_DIR = resolve(here, '..')

const eslintModule = await import(resolve(FRONTEND_DIR, 'eslint.config.js'))
const productionConfig = eslintModule.default

describe('the fixture manifest is complete', () => {
  it('lists every fixture file exactly once, with an expect list', () => {
    const files = readdirSync(FIXTURE_DIR)
      .filter((f) => f.endsWith('.tsx'))
      .sort()
    expect(files.length).toBeGreaterThan(10)
    const manifest = JSON.parse(readFileSync(resolve(FIXTURE_DIR, 'manifest.json'), 'utf8'))
    expect(manifest.map((e) => e.file).sort()).toEqual(files)
    for (const entry of manifest) {
      expect(Array.isArray(entry.expect), `${entry.file} expects a list`).toBe(true)
      for (const e of entry.expect) {
        expect(PAGE_GATE_RULE_IDS).toContain(e.rule)
        expect(typeof e.messageId).toBe('string')
      }
    }
  })
})

describe('the gate is green on today’s fixtures', () => {
  // Building the project program is the test's whole cost — a timeout, not a
  // flake: it builds the same program the CLI builds.
  it('every fixture behaves exactly as its manifest entry says', { timeout: 120_000 }, () => {
    expect(checkPageGate()).toEqual([])
  })
})

describe('the production config carries the tested fragment', () => {
  it('wires panePageBlocks with all three rules as errors over src/**', () => {
    const blocks = eslintModule.panePageBlocks
    expect(Array.isArray(blocks)).toBe(true)
    const block = blocks.find(
      (b) => Array.isArray(b.files) && b.files.includes('src/**/*.{ts,tsx}'),
    )
    expect(block).toBeDefined()
    expect(block.rules).toMatchObject({
      'nocx/pane-page-root': 'error',
      'nocx/no-self-made-header': 'error',
      'nocx/no-page-gate-disable': 'error',
    })
    // The root rule asks the checker: the block must carry a project, or
    // every src file would fail closed instead of being checked.
    expect(block.languageOptions?.parserOptions?.project).toBeTruthy()
    // A test double renders whatever the test under it needs — no pane
    // ships from a test.
    expect(block.ignores).toContain('**/*.test.{ts,tsx}')
  })

  it('the default config spreads the fragment', () => {
    const rules = productionConfig.flatMap((block) => Object.keys(block.rules ?? {}))
    for (const id of PAGE_GATE_RULE_IDS) {
      expect(rules).toContain(id)
    }
  })
})
