// @vitest-environment jsdom
/**
 * The stacked rail's contract, guarded (ADR-m9yxpbh4, nocx-vuhkm).
 *
 * At the narrow breakpoint the page body becomes a column, and the rail's
 * `flex` basis stops being a width and becomes a HEIGHT. The rail's content is
 * a navigation list that grows with the catalogue, and a flex item's automatic
 * minimum size is that content — so a rail declared `overflow-y: visible` with
 * no bound is as tall as its list. On the shipped nightly at the app's own
 * minimum window (640×844) Settings' 21 section rows measured ~780px, the rail
 * took the whole body, and the content below it opened at 0px: every section
 * of every Settings page, on both themes, unreachable.
 *
 * ── What keeps the class from coming back ──
 * jsdom computes no layout, so no DOM assertion here can go red when the CSS
 * loses its bound. This test therefore reads the real stylesheet — the same
 * reason `contained-page.scroll-chain.test.tsx` and `match-contrast.test.ts`
 * read theirs — and asserts the three things that make the stacked rail
 * bounded rather than a second pane:
 *
 *  1. THE BOUND — the narrow block gives the rail a `max-height` that is a
 *     share of the body (under 100%), so the content always keeps the rest.
 *  2. THE SCROLL — the rail scrolls its own list (`overflow-y: auto`) and its
 *     automatic minimum size is switched off (`min-height: 0`). Either one
 *     missing puts the list's height back in charge.
 *  3. THE AXIS — a surface may size the rail's width, but a surface rule that
 *     sizes it by `flex` (or by a block-axis size) applies in the WIDE layout
 *     only, because in the column layout that basis is a height and re-creates
 *     the defect from the other side. Surface and component stylesheets are
 *     read from disk, so a new surface is covered without being remembered.
 *
 * A real browser still owns the proof that the resolved chain scrolls and that
 * the content has height below the rail — that lives in
 * `e2e/scroll-ownership.spec.ts`, `e2e/settings-scroll.spec.ts` and
 * `e2e/proof-matrix.spec.ts`.
 */
import { readFileSync, readdirSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, it, expect } from 'vitest'

const dirname =
  (import.meta as { dirname?: string }).dirname ?? resolve(new URL('.', import.meta.url).pathname)

/** `frontend/src` — this file lives in `ui/`. */
const SRC_ROOT = resolve(dirname, '..')

const src = (p: string): string => readFileSync(resolve(SRC_ROOT, p), 'utf8')

interface ParsedRule {
  /** The `@media` conditions this rule sits inside, outermost first, with
   *  `@media` and whitespace stripped. Empty for a top-level rule. */
  queries: string[]
  selectors: string[]
  body: string
}

/**
 * Rules with the media conditions they live under. Comments are dropped first,
 * so a comment that mentions a declaration (this codebase has several) cannot
 * be read as one. At-rules other than `@media` (`@supports`, `@font-face`) are
 * walked into with the conditions unchanged: a declaration under them is still
 * a declaration, and these files use none on the rail.
 */
function parseRules(css: string, queries: string[] = []): ParsedRule[] {
  const source = css.replace(/\/\*[\s\S]*?\*\//g, '')
  const rules: ParsedRule[] = []
  let head = ''
  let i = 0
  while (i < source.length) {
    const ch = source[i]
    if (ch !== '{') {
      if (ch === '}') head = ''
      else head += ch
      i++
      continue
    }
    let depth = 1
    let j = i + 1
    while (j < source.length && depth > 0) {
      if (source[j] === '{') depth++
      else if (source[j] === '}') depth--
      j++
    }
    const inner = source.slice(i + 1, j - 1)
    const selector = head.trim()
    if (selector.startsWith('@media')) {
      const query = selector.slice('@media'.length).replace(/\s+/g, ' ').trim()
      rules.push(...parseRules(inner, [...queries, query]))
    } else if (selector.startsWith('@')) {
      rules.push(...parseRules(inner, queries))
    } else {
      rules.push({ queries, selectors: selector.split(',').map((s) => s.trim()), body: inner })
    }
    head = ''
    i = j
  }
  return rules
}

/** One declaration's value from a rule body, or null. */
function declaration(body: string, property: string): string | null {
  const m = body.match(new RegExp(`(?:^|;)\\s*${property}\\s*:\\s*([^;]+)`, 'i'))
  return m ? m[1].trim() : null
}

const NARROW = '(max-width: 640px)'

function isNarrow(rule: ParsedRule): boolean {
  return rule.queries.some((q) => q === NARROW)
}

/** A rule selects the element itself when it names `.ui-page__rail` bare (a
 *  compound selector like `.ui-settings .ui-page__rail` is a rule about that
 *  surface's rail, handled separately). */
function selects(rule: ParsedRule, className: string): boolean {
  return rule.selectors.some((s) => s === `.${className}`)
}

/** The narrow block's declarations for one class, later rules winning, as the
 *  cascade resolves them. */
function narrowDeclarations(rules: ParsedRule[], className: string): Map<string, string> {
  const out = new Map<string, string>()
  for (const rule of rules) {
    if (!isNarrow(rule) || !selects(rule, className)) continue
    for (const part of rule.body.split(';')) {
      const [property, ...rest] = part.split(':')
      if (property && rest.length > 0) out.set(property.trim().toLowerCase(), rest.join(':').trim())
    }
  }
  return out
}

const BASE_RULES = parseRules(src('styles/base.css'))

/** Every stylesheet under the surface and component directories, named so a
 *  failure says which file holds the offending rule. */
function kitConsumerStylesheets(): { file: string; rules: ParsedRule[] }[] {
  const dirs = ['styles/surfaces', 'styles/components']
  return dirs.flatMap((dir) =>
    readdirSync(resolve(SRC_ROOT, dir))
      .filter((name) => name.endsWith('.css'))
      .sort()
      .map((name) => ({ file: `${dir}/${name}`, rules: parseRules(src(`${dir}/${name}`)) })),
  )
}

describe('the stacked rail at the narrow breakpoint', () => {
  it('is bounded to a share of the body, so it cannot take the page', () => {
    const rail = narrowDeclarations(BASE_RULES, 'ui-page__rail')
    const maxHeight = rail.get('max-height')

    expect(maxHeight, 'the stacked rail declares no max-height').toBeTruthy()
    // A share, not the whole: at 100% the rail is the pane again and the
    // content is back to 0px. 45% is the shipped value; the assertion is the
    // invariant behind it, not the number.
    const percent = Number(maxHeight!.match(/^(\d+(?:\.\d+)?)%$/)?.[1] ?? NaN)
    expect(Number.isFinite(percent), `max-height: ${maxHeight} is not a percentage`).toBe(true)
    expect(percent).toBeGreaterThan(0)
    expect(percent).toBeLessThanOrEqual(60)
  })

  it('scrolls its own list instead of painting it over the content', () => {
    const rail = narrowDeclarations(BASE_RULES, 'ui-page__rail')
    expect(rail.get('overflow-y')).toBe('auto')
  })

  it('switches off the automatic minimum size, which would make the bound advisory', () => {
    const rail = narrowDeclarations(BASE_RULES, 'ui-page__rail')
    expect(rail.get('min-height')).toBe('0')
  })

  it('keeps its height the kit’s decision: it does not shrink with the content', () => {
    const rail = narrowDeclarations(BASE_RULES, 'ui-page__rail')
    const flex = rail.get('flex') ?? ''
    const shrink = rail.get('flex-shrink') ?? flex.split(/\s+/)[1]
    expect(shrink, 'the stacked rail shrinks, so the bound is not the size it gets').toBe('0')
  })

  it('stacks above the content, which is the layout this bound belongs to', () => {
    expect(narrowDeclarations(BASE_RULES, 'ui-page__body').get('flex-direction')).toBe('column')
  })

  it('leaves the content scroller the rest of the body', () => {
    // The rail's counterpart in the column: it grows into what the rail did
    // not take, and may shrink to the bound the content itself declared.
    const scroller = BASE_RULES.filter(
      (rule) => rule.queries.length === 0 && selects(rule, 'ui-page__scroll'),
    )
    const body = scroller.map((rule) => rule.body).join(';')
    expect(declaration(body, 'flex')).toBe('1 1 auto')
    expect(declaration(body, 'min-height')).toBe('0')
  })
})

describe('a surface that sizes the rail', () => {
  it('sizes it in the wide layout only, where a flex basis is a width', () => {
    // The block-axis algebra: in the narrow column layout the rail's main axis
    // is the block axis, so `flex: 0 0 clamp(200px, 18vw, 260px)` sized a
    // WIDTH everywhere except the one layout it silently sized as a height.
    const offenders: string[] = []
    for (const { file, rules } of kitConsumerStylesheets()) {
      for (const rule of rules) {
        if (!rule.selectors.some((s) => s.includes('.ui-page__rail'))) continue
        const sizesTheBlockAxis =
          declaration(rule.body, 'flex') !== null ||
          declaration(rule.body, 'flex-basis') !== null ||
          declaration(rule.body, 'height') !== null ||
          declaration(rule.body, 'max-height') !== null ||
          declaration(rule.body, 'min-height') !== null
        if (!sizesTheBlockAxis) continue
        const wideOnly = rule.queries.some((q) => {
          const min = q.match(/^\(min-width:\s*(\d+)px\)$/)
          return min !== null && Number(min[1]) > 640
        })
        if (!wideOnly) {
          offenders.push(
            `${file}: ${rule.selectors.join(', ')} (${rule.queries.join(' and ') || 'no media query'})`,
          )
        }
      }
    }
    expect(offenders).toEqual([])
  })
})
