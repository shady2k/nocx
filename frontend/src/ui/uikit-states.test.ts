import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

const STYLES_DIR = resolve(process.cwd(), 'src/styles/components')

function readComponentCss(name: string): string {
  return readFileSync(resolve(STYLES_DIR, name), 'utf8')
}

describe('UI Kit v0.12 interactive states and container geometry', () => {
  const interactiveSheets = [
    'button.css',
    'icon-button.css',
    'checkbox.css',
    'radio.css',
    'select.css',
    'text-field.css',
    'suggestion-field.css',
    'segmented-control.css',
  ]

  it.each(interactiveSheets)('%s defines explicit :focus-visible and :disabled rules', (file) => {
    const css = readComponentCss(file)
    expect(css).toMatch(/:focus-visible\s*\{/)
    expect(css).toMatch(/:disabled\b/)
  })

  it.each(['button.css', 'icon-button.css', 'checkbox.css', 'radio.css', 'select.css'])(
    '%s guards every :hover rule with :not(:disabled)',
    (file) => {
      const css = readComponentCss(file)
      const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '')
      const hoverLines = stripped
        .split('\n')
        .map((line) => line.trim())
        .filter((line) => line.includes(':hover'))
      expect(hoverLines.length).toBeGreaterThan(0)
      for (const line of hoverLines) {
        expect(line, `${file}: ${line}`).toContain(':hover:not(:disabled)')
      }
    },
  )

  it('uses semantic hover and container-scoped wrapping for RecordRow in both CollectionView and divided Stack', () => {
    const collectionCss = readComponentCss('collection-view.css')
    expect(collectionCss).not.toContain('color-mix(in srgb, white')
    expect(collectionCss).toContain('background: var(--color-surface-hover);')
    expect(collectionCss).toContain('container-type: inline-size;')
    expect(collectionCss).toContain('@container (max-width: 480px)')

    const stackCss = readComponentCss('stack.css')
    expect(stackCss).toContain('container-type: inline-size;')
  })

  it('distinguishes hovered and keyboard-active options in suggestion-field.css', () => {
    const css = readComponentCss('suggestion-field.css')
    expect(css).toContain(
      ".ui-suggestion-field__option:hover:not([aria-selected='true']) {\n  background: var(--color-surface-hover);\n}",
    )
    expect(css).toContain(
      ".ui-suggestion-field__option[aria-selected='true'] {\n  background: var(--color-surface-active);\n  box-shadow: inset 2px 0 0 var(--color-accent);\n}",
    )
  })

  it('uses a neutral chevron stroke visible on Graphite and Light themes in select.css', () => {
    const css = readComponentCss('select.css')
    expect(css).not.toContain('%23a9b1d6')
    expect(css).toContain('%23707b8b')
  })
})
