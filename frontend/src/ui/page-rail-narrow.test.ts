// @vitest-environment node
// css-tree is loaded through createRequire because it has no type declarations
// (the `font-size-scale.test.ts` pattern); every call touches an untyped value,
// so no-unsafe-* is disabled at the file level.
/* eslint-disable @typescript-eslint/no-unsafe-assignment,
                      @typescript-eslint/no-unsafe-call,
                      @typescript-eslint/no-unsafe-member-access */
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
 * loses its bound. This test therefore reads the real stylesheets — the same
 * reason `contained-page.scroll-chain.test.tsx` and `match-contrast.test.ts`
 * read theirs — and asserts the three things that make the stacked rail
 * bounded rather than a second pane:
 *
 *  1. THE BOUND — the narrow block gives the rail a `max-height` that is a
 *     share of the body (45%, the number §6.2, the ADR and README state), so
 *     the content always keeps the rest.
 *  2. THE SCROLL — the rail scrolls its own list (`overflow-y: auto`) and its
 *     automatic minimum size is switched off (`min-height: 0`). Either one
 *     missing puts the list's height back in charge.
 *  3. THE AXIS — a surface may size the rail's width, but a surface rule that
 *     sizes it by `flex` (or by a block-axis size) applies in the WIDE layout
 *     only, because in the column layout that basis is a height and re-creates
 *     the defect from the other side. Surface and component stylesheets are
 *     read from disk, so a new surface is covered without being remembered.
 *
 * ── Why the AST and not a counter over the text ──
 * The first version walked braces, which counts a `{` inside a string
 * (`content: "{"`, which real stylesheets have) and would then read a
 * surface's wide-layout `flex` as if it sat in the narrow block — a gate that
 * goes green on the defect it exists for. `css-tree` is already a dependency
 * and already used this way by three tests here; the shapes below come from
 * it, so a rule's media conditions are the parser's answer rather than this
 * file's guess.
 *
 * A real browser still owns the proof that the resolved chain scrolls and that
 * the content has height below the rail — that lives in
 * `e2e/scroll-ownership.spec.ts`, `e2e/settings-scroll.spec.ts` and
 * `e2e/proof-matrix.spec.ts`.
 */
import { readFileSync, readdirSync } from 'node:fs'
import { createRequire } from 'node:module'
import { resolve } from 'node:path'
import { describe, it, expect } from 'vitest'

const css = createRequire(import.meta.url)('css-tree')

const dirname =
  (import.meta as { dirname?: string }).dirname ?? resolve(new URL('.', import.meta.url).pathname)

/** `frontend/src` — this file lives in `ui/`. */
const SRC_ROOT = resolve(dirname, '..')

const src = (p: string): string => readFileSync(resolve(SRC_ROOT, p), 'utf8')

/** The properties that decide how much room a flex item takes on the BLOCK
 *  axis — the axis the rail's `flex` basis becomes in the stacked layout. */
const BLOCK_AXIS_SIZING = ['flex', 'flex-basis', 'height', 'max-height', 'min-height']

interface Declaration {
  property: string
  value: string
}

interface ParsedRule {
  /** The `@media` conditions this rule sits inside, outermost first, with
   *  `@media` and whitespace stripped. Empty for a top-level rule. */
  queries: string[]
  selectors: string[]
  declarations: Declaration[]
}

/**
 * Every style rule with the media conditions around it, from the parsed AST.
 * `@media` is walked into with its prelude added; any other at-rule is walked
 * into unchanged, because a declaration under it is still a declaration.
 */
function rulesOf(text: string): ParsedRule[] {
  const ast = css.parse(text)
  const rules: ParsedRule[] = []

  const walk = (node: unknown, queries: string[]): void => {
    const n = node as { type?: string; name?: unknown; prelude?: unknown; block?: unknown }
    if (n.type === 'Atrule') {
      const block = n.block as { children?: { forEach: (cb: (c: unknown) => void) => void } } | null
      if (!block?.children) return
      const isMedia = String(n.name).toLowerCase() === 'media'
      // Whitespace stripped, because css-tree normalises the prelude its own
      // way (`(max-width:640px)` for `(max-width: 640px)`), and a comparison
      // against the source spelling would silently match nothing.
      const query: string | null = isMedia
        ? String(css.generate(n.prelude)).replace(/\s+/g, '')
        : null
      block.children.forEach((child) => walk(child, query === null ? queries : [...queries, query]))
      return
    }
    if (n.type !== 'Rule') return
    const block = n.block as {
      children: {
        toArray: () => { type?: string; property?: unknown; value?: unknown }[]
      }
    }
    rules.push({
      queries,
      selectors: (css.generate(n.prelude) as string).split(',').map((s: string) => s.trim()),
      declarations: block.children
        .toArray()
        .filter((d) => d.type === 'Declaration')
        .map((d) => ({
          property: String(d.property).toLowerCase(),
          value: (css.generate(d.value) as string).trim(),
        })),
    })
  }

  const astChildren = ast.children as { forEach: (cb: (c: unknown) => void) => void }
  astChildren.forEach((child) => walk(child, []))
  return rules
}

const NARROW = '(max-width:640px)'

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
    if (!rule.queries.includes(NARROW) || !selects(rule, className)) continue
    for (const { property, value } of rule.declarations) out.set(property, value)
  }
  return out
}

const BASE_RULES = rulesOf(src('styles/base.css'))

/** Every stylesheet under the surface and component directories, named so a
 *  failure says which file holds the offending rule. */
function kitConsumerStylesheets(): { file: string; rules: ParsedRule[] }[] {
  const dirs = ['styles/surfaces', 'styles/components']
  return dirs.flatMap((dir) =>
    readdirSync(resolve(SRC_ROOT, dir))
      .filter((name) => name.endsWith('.css'))
      .sort()
      .map((name) => ({ file: `${dir}/${name}`, rules: rulesOf(src(`${dir}/${name}`)) })),
  )
}

describe('the stacked rail at the narrow breakpoint', () => {
  it('is bounded to 45% of the body, so it cannot take the page', () => {
    // 45% is the number §6.2, ADR-m9yxpbh4 and the kit README all state. The
    // assertion is the number they promise, not a range with room to drift:
    // a gate that accepted 60% would pass while the documents said otherwise.
    expect(narrowDeclarations(BASE_RULES, 'ui-page__rail').get('max-height')).toBe('45%')
  })

  it('scrolls its own list instead of painting it over the content', () => {
    expect(narrowDeclarations(BASE_RULES, 'ui-page__rail').get('overflow-y')).toBe('auto')
  })

  it('switches off the automatic minimum size, which would make the bound advisory', () => {
    // The automatic minimum is the list's own height; without this the rail is
    // as tall as its content however small `max-height` says it is.
    expect(narrowDeclarations(BASE_RULES, 'ui-page__rail').get('min-height')).toBe('0')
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
    const declarations = new Map<string, string>()
    for (const rule of BASE_RULES) {
      if (rule.queries.length > 0 || !selects(rule, 'ui-page__scroll')) continue
      for (const { property, value } of rule.declarations) declarations.set(property, value)
    }
    expect(declarations.get('flex')).toBe('1 1 auto')
    expect(declarations.get('min-height')).toBe('0')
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
        if (!rule.declarations.some(({ property }) => BLOCK_AXIS_SIZING.includes(property)))
          continue
        const wideOnly = rule.queries.some((query) => {
          const min = query.match(/^\(min-width:(\d+)px\)$/)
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
