import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import config from '../eslint.ui-kit.config.js'
import { checkPageGate } from './check-page-gate.mjs'
import { PAGE_GATE_RULE_IDS } from './pane-page-rules.mjs'

describe('the mandatory UI Kit lint pass', () => {
  it('runs the production rules outside the inline-configurable pass', () => {
    const pkg = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'))
    expect(pkg.scripts.lint).toContain('npm run lint:static')
    expect(pkg.scripts['lint:static']).toContain(
      'eslint --config eslint.ui-kit.config.js --no-inline-config src --max-warnings 0',
    )
    expect(config[0].linterOptions.noInlineConfig).toBe(true)
    expect(config[0].rules).toEqual(
      Object.fromEntries(PAGE_GATE_RULE_IDS.map((id) => [id, 'error'])),
    )
  })

  it('matches every fixture and its exact diagnostics', { timeout: 120_000 }, () => {
    expect(checkPageGate()).toEqual([])
  })

  it.each(PAGE_GATE_RULE_IDS)(
    'fails its fixtures when %s is disabled',
    { timeout: 120_000 },
    (rule) => {
      const problems = checkPageGate({ disabledRule: rule }).join('\n')
      expect(problems).toContain('missing: ' + rule + ':')
      if (rule === 'nocx/pane-page-root') {
        expect(problems).toContain(
          'pane-render-content-outside-seam.tsx: contract violated — missing: nocx/pane-page-root:renderContentOutsideSeam',
        )
      }
    },
  )
})
