#!/usr/bin/env node
/**
 * Regenerate the Page-root checker's baseline (check-page-root.mjs).
 *
 * The baseline may only SHRINK: a violation that stops being reported is
 * removed, and a new one is not written without a reason — an unexplained
 * entry is the defect, whether it is old or new. `NOCX_BASELINE_UPDATE=1`
 * with the checker prints every violation without failing; this script then
 * records exactly those, keeping each existing entry's reason when the key
 * survives.
 */
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { scanTree, violationKey, SRC_DIR } from './check-page-root.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const BASELINE_PATH = resolve(here, 'page-root-baseline.json')

let previous = new Map()
try {
  for (const v of JSON.parse(readFileSync(BASELINE_PATH, 'utf8')).violations) {
    previous.set(violationKey(v), v)
  }
} catch {
  // No baseline yet — every violation is new
}

const violations = scanTree(SRC_DIR, resolve(here, '..'))
if (violations.length > previous.size) {
  const fresh = violations.filter((v) => !previous.has(violationKey(v)))
  console.error(
    `refusing to write a baseline that grows: ${fresh.length} new violation(s). Fix them first:\n` +
      fresh.map((v) => `  ${v.file}:${v.line} ${v.id} — ${v.reason}`).join('\n'),
  )
  process.exitCode = 1
} else {
  const kept = violations.map((v) => ({ ...v, why: previous.get(violationKey(v))?.why ?? '' }))
  writeFileSync(BASELINE_PATH, `${JSON.stringify({ violations: kept }, null, 2)}\n`)
  console.log(`page-root-baseline.json: ${kept.length} entr${kept.length === 1 ? 'y' : 'ies'}`)
}
