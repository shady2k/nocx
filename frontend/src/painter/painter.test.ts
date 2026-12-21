// Painter tests (nocx-zg3k3.2.4): rows, runs and cursor by the geometry
// contract (ADR-0009).
//
// The first test is the acceptance criterion that proves there is ONE owner
// of run geometry and not two: the same metric fixture is fed to the frozen
// block serializer and to the live painter, and changing the fixture — the
// merge rule's own input, through its seam — must move BOTH surfaces in
// lockstep. A painter with a private second derivation of the merge would
// pass the first assertion and fail the second.

// @vitest-environment jsdom

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import {
  DEFAULT_SNAPSHOT,
  serializeLine,
  type AnsiPalette,
  type TerminalSnapshot,
} from '../scrollback/serializer'
import { lineWith } from '../scrollback/test-helpers'
import type { RunMetric } from '../scrollback/run-geometry'
import { createCellPainter, metricOf } from './painter'
import { paintedRowText } from './paint-row'
import { CARET_IDLE_MS, CARET_PHASE_ATTR } from '../caret-phase'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { frameOf, snapshotOf, styleOf, type CellSpec } from './fixtures'
import type { SessionFrame } from '../generated/session.frame'

/** The row the one-owner test drives: `a`, wide `漢` plus its spacer, `b`.
 *  With M1 the wide ink measures 15px in an 8px cell, so its spacing (1)
 *  splits it from both neighbours: three runs. With M2 it measures 16px, so
 *  every spacing agrees and rule 2 merges the whole row: one run. */
const MERGE_ROW: CellSpec[] = [
  ['a', 1, true],
  ['漢', 2, true],
  ['', 3, false],
  ['b', 1, true],
]
const metricWhere = (wideAdvance: number): RunMetric => ({
  cellWidth: 8,
  defaultSpacing: 0,
  advanceOf: (chars) => (chars === '漢' ? wideAdvance : null),
})
const M1 = metricWhere(15)
const M2 = metricWhere(16)

function mount(metric: () => RunMetric | null) {
  const surface = document.createElement('div')
  document.body.appendChild(surface)
  const painter = createCellPainter({ surface, metric, palette: () => DEFAULT_SNAPSHOT })
  return { painter, surface }
}

/** Top-level run count of a frozen row: the serializer's HTML, parsed. */
function frozenRunCount(html: string): number {
  const host = document.createElement('div')
  host.innerHTML = html
  const line = host.firstElementChild
  if (line === null) throw new Error(`serializer produced no row: ${html}`)
  return line.childNodes.length
}

/** Top-level run count of a live row: the text nodes and spans the painter
 *  built. */
function liveRow(surface: HTMLElement): HTMLElement {
  const row = surface.querySelector('.term-grid-row')
  if (!(row instanceof HTMLElement)) throw new Error('painter produced no row')
  return row
}

describe('one owner of run geometry (the acceptance test)', () => {
  it('changing the merge rule through its seam moves the frozen blocks and the live grid together', () => {
    let metric: RunMetric | null = M1
    const { painter, surface } = mount(() => metric)

    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW])))
    const frozenM1 = frozenRunCount(
      serializeLine(
        DEFAULT_SNAPSHOT,
        lineWith(
          { chars: 'a' },
          { chars: '漢', width: 2 },
          { chars: '', width: 0 },
          { chars: 'b' },
        ),
        M1,
      ),
    )
    const liveM1 = liveRow(surface).childNodes.length
    expect(frozenM1).toBe(3)
    expect(liveM1).toBe(3)

    // The fixture change — the rule's spacing input — and nothing else.
    metric = M2
    painter.apply(snapshotOf(frameOf(2, [MERGE_ROW])))
    const frozenM2 = frozenRunCount(
      serializeLine(
        DEFAULT_SNAPSHOT,
        lineWith(
          { chars: 'a' },
          { chars: '漢', width: 2 },
          { chars: '', width: 0 },
          { chars: 'b' },
        ),
        M2,
      ),
    )
    const liveM2 = liveRow(surface).childNodes.length
    expect(frozenM2).toBe(1)
    expect(liveM2).toBe(1)
  })
})

describe('rows and runs', () => {
  it('publishes the accepted model column count on the grid', () => {
    const { painter, surface } = mount(() => M1)
    const snapshot = snapshotOf(frameOf(1, [MERGE_ROW]))
    painter.apply(snapshot)
    expect(surface.getAttribute('aria-colcount')).toBe(String(snapshot.geometry.cols))
  })

  it('carries the wide run spacing as letter-spacing, so each cell contributes columns × cellWidth (rule 3)', () => {
    const { painter, surface } = mount(() => M1)
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW])))
    const wide = [...liveRow(surface).children].find((el) => el.textContent === '漢')
    if (!(wide instanceof HTMLElement)) throw new Error('wide run was not a span')
    expect(wide.style.letterSpacing).toBe('1px')
  })

  it('paints a wide cluster across its two columns and no more: its spacer spells nothing', () => {
    // The wide cell already stands in both columns (span 2), so a spacer
    // painted as a space pushed every later cell one column right of the
    // model and of the mapping. The frozen path, walking xterm's line, never
    // yielded the spacer at all; the live row spells what it spells.
    const { painter, surface } = mount(() => M2)
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW])))
    const frozen = document.createElement('div')
    frozen.innerHTML = serializeLine(
      DEFAULT_SNAPSHOT,
      lineWith({ chars: 'a' }, { chars: '漢', width: 2 }, { chars: '', width: 0 }, { chars: 'b' }),
      M2,
    )
    expect(liveRow(surface).textContent).toBe('a漢b')
    expect(liveRow(surface).textContent).toBe(frozen.textContent)
  })

  it('leaves an ordinary row of one colour as a single text node', () => {
    const { painter, surface } = mount(() => M1)
    painter.apply(
      snapshotOf(
        frameOf(1, [
          [
            ['a', 1, true],
            ['b', 1, true],
            ['', 1, false],
          ],
        ]),
      ),
    )
    const row = liveRow(surface)
    expect(row.childNodes.length).toBe(1)
    expect(row.childNodes[0]).toBeInstanceOf(Text)
    expect(row.textContent).toBe('ab ')
  })

  it('paints trailing blanks with the run background, because a status bar paints to the edge', () => {
    const bg: RunMetric = { cellWidth: 8, defaultSpacing: 0, advanceOf: () => null, padY: 1.5 }
    const { painter, surface } = mount(() => bg)
    const painted = styleOf({ background: { kind: 2, palette: 0, rgb: { r: 20, g: 30, b: 40 } } })
    const frame = frameOf(1, [
      [
        ['a', 1, true, painted],
        ['', 1, false, painted],
        ['', 1, false, painted],
      ],
    ])
    painter.apply(snapshotOf(frame))
    const row = liveRow(surface)
    const span = row.firstElementChild
    if (!(span instanceof HTMLElement)) throw new Error('painted run was not a span')
    expect(row.childNodes.length).toBe(1)
    expect(span.textContent).toBe('a  ')
    expect(span.style.background).toContain('rgb(20, 30, 40)')
    expect(span.style.paddingBlock).toBe('1.5px')
  })
})

describe('the boxed cell (rule 6: scale the ink, never the advance)', () => {
  it('draws a cell-fit box of exactly its columns, with the ink scaled inside', () => {
    const boxed: RunMetric = {
      cellWidth: 8,
      defaultSpacing: 0,
      advanceOf: () => null,
      boxOf: (chars) => (chars === '⬢' ? { cols: 1, fit: 0.5 } : null),
    }
    const { painter, surface } = mount(() => boxed)
    painter.apply(
      snapshotOf(
        frameOf(1, [
          [
            ['⬢', 1, true],
            ['a', 1, true],
          ],
        ]),
      ),
    )
    const row = liveRow(surface)
    const box = row.querySelector('.term-cell')
    if (!(box instanceof HTMLElement)) throw new Error('boxed run was not a .term-cell')
    expect(box.dataset.cols).toBe('1')
    expect(box.style.letterSpacing).toBe('')
    const ink = box.querySelector('.term-cell-ink')
    if (!(ink instanceof HTMLElement)) throw new Error('scaled ink was not a .term-cell-ink')
    expect(ink.style.getPropertyValue('--cell-fit')).toBe('0.5')
    expect(row.textContent).toBe('⬢a')
  })
})

describe('the cursor overlay', () => {
  const GEOMETRY = { cols: 4, rows: 3, cellWidthPx: 8, cellHeightPx: 20 }
  const cols = (n: number): CellSpec[][] =>
    Array.from({ length: 3 }, () => Array.from({ length: n }, () => ['', 1, false] as CellSpec))

  it('moves the IME caret without replacing the selection when only the cursor moves', () => {
    const surface = document.createElement('div')
    const onCaretPlaced = vi.fn()
    const painter = createCellPainter({ surface, palette: () => DEFAULT_SNAPSHOT, onCaretPlaced })
    const view = (x: number, width: number) =>
      snapshotOf(
        frameOf(x + 1, cols(4), { x, y: 1, visible: true }, { ...GEOMETRY, cellWidthPx: width }),
      )
    painter.apply(view(0, 8))
    painter.setSelection({ anchor: { row: 0, offset: 1 }, focus: { row: 0, offset: 3 } })
    const selection = surface.querySelector('.term-grid-selection')
    expect(selection).not.toBeNull()
    painter.apply(view(1, 8))
    expect(onCaretPlaced).toHaveBeenLastCalledWith({ left: 8, top: 20, height: 20 })
    expect(surface.querySelector('.term-grid-selection')).toBe(selection)
    expect(surface.querySelector('.term-grid-row')?.getAttribute('aria-selected')).toBe('true')
    painter.apply(view(2, 10))
    expect(surface.querySelector<HTMLElement>('.term-grid-selection')?.style.width).toBe('20px')
    painter.dispose()
  })

  // nocx-q9od5: the overlay exists from the painter's construction, and a
  // painter with no frame yet used to draw it as a 2x2 box at the surface's
  // own origin — the pane's top-left corner — because an absolutely
  // positioned element with a 1px border and no size is still a box. That is
  // the "blinking cursor cut by the pane's top edge" a slow ssh open showed
  // for 20 seconds.
  it('draws no cursor before a frame has placed it', () => {
    const { painter, surface } = mount(() => null)
    const cursor = surface.querySelector('.term-grid-cursor')
    if (!(cursor instanceof HTMLElement)) throw new Error('no cursor overlay')
    expect(cursor.hidden).toBe(true)
    // A frame whose geometry the runtime has not measured yet places nothing
    // either: the mapping answers null and the overlay stays hidden.
    painter.apply(
      snapshotOf(
        frameOf(
          1,
          cols(4),
          { x: 0, y: 0, visible: true },
          {
            cols: 4,
            rows: 3,
            cellWidthPx: 0,
            cellHeightPx: 0,
          },
        ),
      ),
    )
    expect(cursor.hidden).toBe(true)
    // And the first measured frame draws it, in the cell the runtime named.
    painter.apply(snapshotOf(frameOf(1, cols(4), { x: 0, y: 0, visible: true }, GEOMETRY)))
    expect(cursor.hidden).toBe(false)
  })

  it('sits on the cell the runtime names, sized to the cell, placed by THE mapping', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(snapshotOf(frameOf(1, cols(4), { x: 1, y: 2, visible: true }, GEOMETRY)))
    const cursor = surface.querySelector('.term-grid-cursor')
    if (!(cursor instanceof HTMLElement)) throw new Error('no cursor overlay')
    expect(cursor.hidden).toBe(false)
    // The overlay's position IS the mapping's answer for the runtime's
    // cell — asserted as an agreement with painter.mapping(), not as
    // numbers the test recomputed.
    const m = painter.mapping()
    if (m === null) throw new Error('no mapping after apply')
    const p = m.cellToPixel(1, 2)
    if (p === null) throw new Error('cellToPixel refused the cursor cell')
    expect(cursor.style.left).toBe(`${p.x}px`)
    expect(cursor.style.top).toBe(`${p.y}px`)
    expect(cursor.style.width).toBe('8px')
    expect(cursor.style.height).toBe('20px')
  })

  // A block cursor covers its cell, so it draws the character it covers in the
  // accent colour (nocx-zg3k3.24) — an opaque block without it hides the
  // letter the person is about to overwrite. The overlay follows the cell's
  // text as the cursor moves and as the cell changes under it.
  it('carries the character of the cell it covers, and a row-tall line box', () => {
    const { painter, surface } = mount(() => null)
    const row: CellSpec[] = [
      ['a', 1, true],
      ['b', 1, true],
      ['', 1, false],
      ['d', 1, true],
    ]
    painter.apply(snapshotOf(frameOf(1, [row, row, row], { x: 1, y: 2, visible: true }, GEOMETRY)))
    const cursor = surface.querySelector('.term-grid-cursor')
    if (!(cursor instanceof HTMLElement)) throw new Error('no cursor overlay')
    expect(cursor.textContent).toBe('b')
    expect(cursor.style.lineHeight).toBe('20px')
    painter.apply(snapshotOf(frameOf(2, [row, row, row], { x: 2, y: 0, visible: true }, GEOMETRY)))
    expect(cursor.textContent).toBe('')
  })

  it('sizes the cursor in CSS pixels on a dense display: device 17x34 at dpr 2 is 8.5x17', () => {
    vi.stubGlobal('devicePixelRatio', 2)
    try {
      const { painter, surface } = mount(() => null)
      painter.apply(
        snapshotOf(
          frameOf(
            1,
            cols(4),
            { x: 1, y: 2, visible: true },
            {
              cols: 4,
              rows: 3,
              cellWidthPx: 17,
              cellHeightPx: 34,
            },
          ),
        ),
      )
      const cursor = surface.querySelector('.term-grid-cursor')
      if (!(cursor instanceof HTMLElement)) throw new Error('no cursor overlay')
      expect(cursor.hidden).toBe(false)
      // The committed metric is DEVICE pixels; the cursor paints in CSS,
      // through the one conversion the mapping uses.
      expect(cursor.style.width).toBe('8.5px')
      expect(cursor.style.height).toBe('17px')
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('scrolls both ways without rebuilding shifted ink or moving keyboard focus', () => {
    const { painter, surface } = mount(() => null)
    const view = (text: string, revision: number) =>
      snapshotOf(
        frameOf(
          revision,
          Array.from(text, (c) => [[c, 1, true]]),
        ),
      )
    const rows = () => [...surface.querySelectorAll<HTMLElement>('.term-grid-row')]
    painter.apply(view('HabcdefghF', 1))
    const before = rows()
    painter.setSelection({ anchor: { row: 2, offset: 0 }, focus: { row: 2, offset: 1 } })
    painter.setLinkHighlight({ row: 3, from: 0, to: 1 })
    painter.apply(view('HcdefghijF', 2))
    expect(
      rows()
        .map((r) => r.textContent)
        .join(''),
    ).toBe('HcdefghijF')
    expect(rows()[1]).toBe(before[3])
    expect(rows()[2].getAttribute('aria-selected')).toBe('true')
    expect(rows()[1].getAttribute('aria-rowindex')).toBe('2')
    expect(rows()[0]).toBe(before[0])
    expect(rows()[9]).toBe(before[9])
    painter.apply(view('HabcdefghF', 3))
    expect(rows()[3]).toBe(before[3])
    rows()[1].focus()
    painter.apply(view('HcdefghijF', 4))
    expect(document.activeElement).toBe(rows()[1])
    expect(rows()[1].textContent).toBe('c')
  })

  it('matches a fresh paint across repeated lines, a stationary sidebar and changed ink', () => {
    const { painter, surface } = mount(() => null)
    const fresh = mount(() => null)
    const grid = (text: string, revision: number) =>
      snapshotOf(
        frameOf(
          revision,
          Array.from(text, (c, i) => [
            [c, 1, true, styleOf({ attributes: revision === 2 && i === 3 ? 1 : 0 })],
            [i === 5 ? '!' : ' ', 1, true],
          ]),
        ),
      )
    painter.apply(grid('abccdefghijk', 1))
    const next = grid('bccdefghijkl', 2)
    painter.apply(next)
    fresh.painter.apply(next)
    const html = (el: HTMLElement) =>
      [...el.querySelectorAll('.term-grid-row')].map((row) => row.outerHTML)
    expect(html(surface)).toEqual(html(fresh.surface))
  })

  it('scrolls wide text past fixed labels, repairing changed styles and duplicate lines', () => {
    const metric = { ...M1, signature: 'regular' }
    const { painter, surface } = mount(() => metric)
    const rows = (el: HTMLElement) => [...el.querySelectorAll<HTMLElement>('.term-grid-row')]
    const frame = (letters: string, revision: number) =>
      snapshotOf(
        frameOf(
          revision,
          Array.from(letters, (letter, i): CellSpec[] => [
            ...Array.from(`${letter} - terminal scroll example `, (c): CellSpec => [c, 1, true]),
            ...MERGE_ROW,
            [String(i), 1, true, styleOf({ attributes: revision === 2 && i === 4 ? 2 : 1 })],
            [revision === 2 && i === 5 ? '!' : '.', 1, true, styleOf({ attributes: 1 })],
          ]),
        ),
      )
    painter.apply(frame('abccdefghi', 1))
    const original = rows(surface)[1]
    const ink = original.firstChild
    for (const next of [frame('bccdefghij', 2), frame('abccdefghi', 3)]) {
      painter.apply(next)
      const target = rows(surface)[next.revision === 2 ? 0 : 1]
      expect(target).toBe(original)
      expect(target.firstChild).toBe(ink)
      const fresh = mount(() => metric)
      fresh.painter.apply(next)
      expect(rows(surface).map((r) => r.outerHTML)).toEqual(
        rows(fresh.surface).map((r) => r.outerHTML),
      )
      fresh.painter.dispose()
    }
    original.focus()
    painter.apply(frame('bccdefghij', 4))
    expect(document.activeElement).toBe(original)
    expect(original.textContent).toMatch(/^c .*1\.$/)
  })

  it('keeps focus positional while still reusing shifted measurements', () => {
    const advanceOf = vi.fn((text: string) => (text === '漢' ? 15 : null))
    const { painter, surface } = mount(() => ({ ...M1, signature: 'stable', advanceOf }))
    const lines: CellSpec[][] = ['a', 'b', 'c', 'd'].map((c) => [[c, 1, true]])
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW, ...lines])))
    const first = surface.querySelector<HTMLElement>('.term-grid-row')!
    first.focus()
    advanceOf.mockClear()
    painter.apply(snapshotOf(frameOf(2, [...lines, MERGE_ROW])))
    expect(document.activeElement).toBe(first)
    expect(first.textContent?.trim()).toBe('a')
    expect(surface.querySelectorAll('.term-grid-row')[4].textContent).toBe('a漢b')
    expect(advanceOf).not.toHaveBeenCalled()
  })

  it('retries a hidden fit before moving its fallback ink', () => {
    const surface = document.createElement('div')
    const warm = vi.fn().mockReturnValueOnce(false).mockReturnValue(true)
    const painter = createCellPainter({
      surface,
      metric: () => ({ ...M1, signature: 'stable' }),
      palette: () => DEFAULT_SNAPSHOT,
      warm,
    })
    const snapshot = snapshotOf(frameOf(1, [MERGE_ROW]))
    painter.apply(snapshot)
    painter.apply({ ...snapshot, revision: 2 })
    expect(warm).toHaveBeenCalledTimes(2)
  })

  it.each(['moving text', 'fixed label'])(
    'rebuilds a partial scroll match when its %s has an unfinished font fit',
    (unfinished) => {
      const surface = document.createElement('div')
      let ready = true
      const metric = {
        ...M1,
        signature: 'stable',
        advanceOf: (text: string) => (ready && (text === '漢' || text === '界') ? 15 : null),
      }
      const painter = createCellPainter({
        surface,
        metric: () => metric,
        palette: () => DEFAULT_SNAPSHOT,
        warm: () => ready,
      })
      const label = styleOf({ attributes: 1 })
      const row = (prefix: string, glyph: string): CellSpec[] => [
        ...Array.from(prefix.padEnd(28), (char): CellSpec => [char, 1, true]),
        ...MERGE_ROW,
        ['e\u0301', 1, true],
        [glyph, 2, true, label],
        ['', 3, false, label],
      ]
      const moving = row('moving terminal text', '語')
      const fixed = row('other terminal text', '界')
      const previous = [
        unfinished === 'fixed label' ? row('older terminal text', '語') : fixed,
        unfinished === 'moving text' ? row('older terminal text', '語') : moving,
      ]
      painter.apply(snapshotOf(frameOf(1, previous)))
      ready = false
      painter.apply(snapshotOf(frameOf(2, [fixed, moving])))
      const source =
        surface.querySelectorAll('.term-grid-row')[unfinished === 'moving text' ? 1 : 0]
      expect(source.textContent).toContain(unfinished === 'moving text' ? '漢' : '界')
      expect(source.innerHTML).not.toContain('letter-spacing')

      ready = true
      const next = snapshotOf(
        frameOf(3, [row('moving terminal text', '界'), row('new terminal text', '語')]),
      )
      painter.apply(next)
      const fresh = mount(() => metric)
      fresh.painter.apply(next)
      expect(liveRow(surface).innerHTML).toBe(liveRow(fresh.surface).innerHTML)
      expect(liveRow(surface).querySelectorAll('[style*="letter-spacing"]')).toHaveLength(2)
      painter.dispose()
      fresh.painter.dispose()
    },
  )

  it('moves without moving any text: unchanged rows keep their DOM', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(snapshotOf(frameOf(1, cols(4), { x: 1, y: 2, visible: true }, GEOMETRY)))
    const before = [...surface.querySelectorAll('.term-grid-row')]
    const textBefore = before.map((r) => r.textContent)

    painter.apply(snapshotOf(frameOf(2, cols(4), { x: 2, y: 2, visible: true }, GEOMETRY)))
    const after = [...surface.querySelectorAll('.term-grid-row')]
    const cursor = surface.querySelector('.term-grid-cursor')
    if (!(cursor instanceof HTMLElement)) throw new Error('no cursor overlay')
    expect(cursor.style.left).toBe('16px')
    expect(after.map((r, i) => r === before[i])).toEqual([true, true, true])
    expect(after.map((r) => r.textContent)).toEqual(textBefore)
  })

  it('does not reread immutable cells for a cursor move and repeated text projection', () => {
    const { painter, surface } = mount(() => null)
    const snapshot = snapshotOf(frameOf(1, [MERGE_ROW]))
    const reads = vi.fn()
    const row = snapshot.rows[0]
    const cells = new Proxy(row.cells, {
      get(target, key, receiver): unknown {
        if (key === '2') reads()
        return Reflect.get(target, key, receiver)
      },
    })
    const shared = { ...row, cells }
    painter.apply({ ...snapshot, rows: [shared] })
    expect(paintedRowText(shared)).toBe('a漢b')
    reads.mockClear()
    painter.apply({
      ...snapshot,
      revision: 2,
      rows: [{ ...shared }],
      cursor: { ...snapshot.cursor, x: 3, visible: true },
    })
    expect(paintedRowText({ ...shared })).toBe('a漢b')
    expect(surface.querySelector('.term-grid-cursor')?.getAttribute('hidden')).toBeNull()
    expect(reads).not.toHaveBeenCalled()
  })

  it('hides when the program withdrew the caret (DECTCEM)', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(snapshotOf(frameOf(1, cols(4), { x: 1, y: 2, visible: true }, GEOMETRY)))
    painter.apply(snapshotOf(frameOf(2, cols(4), { x: 1, y: 2, visible: false }, GEOMETRY)))
    const cursor = surface.querySelector('.term-grid-cursor')
    if (!(cursor instanceof HTMLElement)) throw new Error('no cursor overlay')
    expect(cursor.hidden).toBe(true)
  })
})

describe('metricOf — the CellFit → RunMetric seam the cutover calls', () => {
  /** A CellFit-shaped table measurer: geometry() answers the published
   *  numbers, advanceOf/boxOf a table — createCellFit's shape, without a
   *  DOM to measure in. */
  const fit = {
    geometry: () => ({ cellWidth: 8, rowDelta: -0.5, signature: 'regular' }),
    advanceOf: (chars: string) => (chars === '漢' ? 15 : null),
    boxOf: () => null,
  }
  const REGULAR = { bold: false, italic: false }

  it('builds the metric from the fit answers, and its measurers answer', () => {
    const metric = metricOf(fit)
    expect(metric).not.toBeNull()
    expect(metric?.cellWidth).toBe(8)
    expect(metric?.defaultSpacing).toBe(-0.5)
    expect(metric?.advanceOf('漢', 2, REGULAR)).toBe(15)
    expect(metric?.advanceOf('a', 1, REGULAR)).toBeNull()
    expect(metric?.boxOf?.('a', 1, REGULAR)).toBeNull()
  })

  it('answers null while the fit has nowhere to measure', () => {
    expect(metricOf({ geometry: () => null, advanceOf: () => null, boxOf: () => null })).toBeNull()
  })

  it('drives the paint: the wide spacing comes from rowDelta and the fit advance', () => {
    const { painter, surface } = mount(() => metricOf(fit))
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW])))
    const row = liveRow(surface)
    // defaultSpacing −0.5 for a and the spacer blank, 16 − 15 = 1 for the
    // wide ink: three runs, the wide one carrying its letter-spacing.
    expect(row.childNodes.length).toBe(3)
    const wide = [...row.children].find((el) => el.textContent === '漢')
    if (!(wide instanceof HTMLElement)) throw new Error('wide run was not a span')
    expect(wide.style.letterSpacing).toBe('1px')
  })

  /** createCellFit's contract without a DOM: boxOf/advanceOf read a cache
   *  that only warm() writes. 漢 inks 20px in a 16px pair of cells, so once
   *  measured it is a box squeezed to 0.8. */
  function coldFit() {
    const measured = new Set<string>()
    const warmed: string[] = []
    return {
      warmed,
      fit: {
        geometry: () => ({ cellWidth: 8, rowDelta: 0, signature: 'regular' }),
        warm(candidates: Iterable<{ chars: string; width: number }>) {
          for (const c of candidates) {
            warmed.push(`${c.chars}/${c.width}`)
            measured.add(c.chars)
          }
          return true
        },
        advanceOf: (chars: string) => (measured.has(chars) && chars === '漢' ? 20 : null),
        boxOf: (chars: string) =>
          measured.has(chars) && chars === '漢' ? { cols: 2, fit: 0.8 } : null,
      },
    }
  }

  it('measures a cluster new to the session before it paints it, so it lands in its box (nocx-zg3k3.2.13)', () => {
    const { fit, warmed } = coldFit()
    const surface = document.createElement('div')
    document.body.appendChild(surface)
    const painter = createCellPainter({
      surface,
      metric: () => metricOf(fit),
      warm: (candidates) => fit.warm(candidates),
      palette: () => DEFAULT_SNAPSHOT,
    })
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW])))
    expect(warmed).toContain('漢/2')
    expect(liveRow(surface).querySelector('.term-cell[data-cols="2"]')?.textContent).toBe('漢')
  })

  it('keeps an unchanged row’s DOM when the next revision changes another row (nocx-zg3k3.2.14)', () => {
    // metricOf is re-run per apply, as the live wiring does; the same fit
    // with the same numbers is the same metric, not a reason to repaint.
    const surface = document.createElement('div')
    document.body.appendChild(surface)
    const painter = createCellPainter({
      surface,
      metric: () => metricOf(fit),
      palette: () => DEFAULT_SNAPSHOT,
    })
    const first: CellSpec[] = [['x', 1, true]]
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW, first])))
    const [keptBefore, changedBefore] = surface.querySelectorAll('.term-grid-row')
    painter.apply(snapshotOf(frameOf(2, [MERGE_ROW, [['y', 1, true]]])))
    const [keptAfter, changedAfter] = surface.querySelectorAll('.term-grid-row')
    expect(keptAfter).toBe(keptBefore)
    expect(changedAfter).toBe(changedBefore)
    expect(changedAfter.textContent?.trimEnd()).toBe('y')
  })

  it('retries a missing glyph measurement rather than scrolling the fallback forever', () => {
    const surface = document.createElement('div')
    let ready = false
    const advanceOf = (text: string) => (ready && text === '漢' ? 15 : null)
    const painter = createCellPainter({
      surface,
      palette: () => DEFAULT_SNAPSHOT,
      metric: () => ({ cellWidth: 8, defaultSpacing: 0, signature: 'same', advanceOf }),
      warm: () => ready,
    })
    const other: CellSpec[] = [['z', 1, true]]
    painter.apply(snapshotOf(frameOf(1, [other, MERGE_ROW])))
    ready = true
    painter.apply(snapshotOf(frameOf(2, [MERGE_ROW, other])))
    expect(liveRow(surface).innerHTML).toContain('letter-spacing')
    painter.dispose()
  })

  it('reuses shifted run geometry only while the complete row and fit agree', () => {
    const surface = document.createElement('div')
    let signature = 'first'
    const advanceOf = vi.fn((text: string) => (text === '漢' ? 15 : null))
    const painter = createCellPainter({
      surface,
      palette: () => DEFAULT_SNAPSHOT,
      metric: () => ({ cellWidth: 8, defaultSpacing: 0, signature, advanceOf }),
    })
    const other: CellSpec[] = [['z', 1, true]]
    painter.apply(snapshotOf(frameOf(1, [other, MERGE_ROW])))
    const markup = surface.querySelectorAll('.term-grid-row')[1].innerHTML
    advanceOf.mockClear()
    painter.apply(snapshotOf(frameOf(2, [MERGE_ROW, other])))
    expect(liveRow(surface).innerHTML).toBe(markup)
    expect(advanceOf).not.toHaveBeenCalled()
    const changed: CellSpec[] = [['a', 1, true, styleOf({ attributes: 1 })], ...MERGE_ROW.slice(1)]
    painter.apply(snapshotOf(frameOf(3, [other, changed])))
    expect(surface.querySelectorAll('.term-grid-row')[1].innerHTML).not.toBe(markup)
    signature = 'new font'
    advanceOf.mockImplementation(() => null)
    painter.apply(snapshotOf(frameOf(4, [changed, other])))
    expect(liveRow(surface).style.letterSpacing).toBe('')
    expect(liveRow(surface).innerHTML).not.toContain('letter-spacing')
    painter.dispose()
  })

  it('repaints every row when the fit’s signature changes and its numbers do not', () => {
    // A late font load or a shaping change: same cell width, same row delta,
    // different verdicts. Keeping the rows here painted the old fit's boxes
    // until the rows happened to change (codex re-review, 2026-09-28).
    let signature = 'before-font-load'
    const shifting = { ...fit, geometry: () => ({ cellWidth: 8, rowDelta: -0.5, signature }) }
    const surface = document.createElement('div')
    document.body.appendChild(surface)
    const painter = createCellPainter({
      surface,
      metric: () => metricOf(shifting),
      palette: () => DEFAULT_SNAPSHOT,
    })
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW])))
    const before = liveRow(surface)
    signature = 'after-font-load'
    painter.apply(snapshotOf(frameOf(2, [MERGE_ROW])))
    expect(liveRow(surface)).not.toBe(before)
  })
})

describe('the live grid wears the theme (nocx-zg3k3.28)', () => {
  it('paints a palette colour from the theme it is given, and repaints when the theme changes', () => {
    // mc's panels are palette 4. Built without the theme, the live grid fell
    // back to Tokyo Night's #7aa2f7 under every theme, and no theme switch
    // ever reached it.
    const withBlue = (blue: string): TerminalSnapshot => {
      const p = DEFAULT_SNAPSHOT.palette
      const palette: AnsiPalette = [
        p[0],
        p[1],
        p[2],
        p[3],
        blue,
        p[5],
        p[6],
        p[7],
        p[8],
        p[9],
        p[10],
        p[11],
        p[12],
        p[13],
        p[14],
        p[15],
      ]
      return { ...DEFAULT_SNAPSHOT, palette }
    }
    const graphite = withBlue('#2b64c8')
    const dracula = withBlue('#bd93f9')
    let theme = graphite
    const surface = document.createElement('div')
    document.body.appendChild(surface)
    const painter = createCellPainter({ surface, metric: () => null, palette: () => theme })
    const blue = styleOf({ background: { kind: 1, palette: 4, rgb: { r: 0, g: 0, b: 0 } } })
    const snapshot = snapshotOf(frameOf(1, [[['x', 1, true, blue]]]))
    const background = (): string =>
      (liveRow(surface).querySelector('span') as HTMLElement).style.backgroundColor
    painter.apply(snapshot)
    expect(background()).toBe('rgb(43, 100, 200)')
    theme = dracula
    painter.apply(snapshot)
    expect(background()).toBe('rgb(189, 147, 249)')
  })
})

describe('live selection paint (nocx-zg3k3.4.4)', () => {
  it('highlights the model endpoints and retains them when a new frame paints', () => {
    const { painter, surface } = mount(() => null)
    const first = frameOf(
      1,
      [
        [
          ['a', 1, true],
          ['漢', 2, true],
          ['', 3, false],
          ['b', 1, true],
        ],
      ],
      { x: 0, y: 0, visible: false },
      { cols: 4, rows: 1, cellWidthPx: 8, cellHeightPx: 20 },
    )
    const snapshot = snapshotOf(first)
    painter.apply(snapshot)
    painter.setSelection({ anchor: { row: 0, offset: 1 }, focus: { row: 0, offset: 3 } })
    const highlight = surface.querySelector<HTMLElement>('.term-grid-selection')
    expect(highlight).not.toBeNull()
    expect(highlight?.style.left).toBe('8px')
    expect(highlight?.style.width).toBe('16px')
    expect(highlight?.style.top).toBe('0px')
    expect(highlight?.style.height).toBe('20px')
    painter.apply(
      snapshotOf(
        frameOf(
          2,
          [
            [
              ['z', 1, true],
              ['z', 1, true],
              ['z', 1, true],
              ['z', 1, true],
            ],
          ],
          { x: 0, y: 0, visible: false },
          { cols: 4, rows: 1, cellWidthPx: 8, cellHeightPx: 20 },
        ),
      ),
    )
    expect(surface.querySelector('.term-grid-selection')).not.toBeNull()
    expect(surface.querySelector('.term-grid-row')?.getAttribute('aria-selected')).toBe('true')
    painter.setSelection(null)
    expect(surface.querySelector('.term-grid-selection')).toBeNull()
  })
})

describe('accessible live rows (nocx-zg3k3.4.2)', () => {
  it('leaves readable row metadata alone on output and only changes the selected row', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(snapshotOf(frameOf(1, [[['a', 1, true]], [['b', 1, true]]])))
    const rows = [...surface.querySelectorAll<HTMLElement>('.term-grid-row')]
    expect(rows.map((row) => row.tabIndex)).toEqual([0, -1])
    const observer = new MutationObserver(() => {})
    for (const row of rows)
      observer.observe(row, {
        attributes: true,
        attributeFilter: [
          'role',
          'aria-selected',
          'aria-current',
          'aria-rowindex',
          'tabindex',
          'data-focus-visible',
        ],
      })
    painter.apply(snapshotOf(frameOf(2, [[['c', 1, true]], [['b', 1, true]]])))
    expect(rows[0].textContent).toBe('c')
    expect(observer.takeRecords()).toHaveLength(0)
    painter.setSelection({ anchor: { row: 1, offset: 0 }, focus: { row: 1, offset: 1 } })
    expect(observer.takeRecords().map((m) => [m.target, m.attributeName])).toEqual([
      [rows[1], 'aria-selected'],
    ])
    expect(rows[1].getAttribute('aria-selected')).toBe('true')
    observer.disconnect()
  })

  it('moves keyboard focus through readable rows without activating them', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(snapshotOf(frameOf(1, [[['a', 1, true]], [['b', 1, true]], [['c', 1, true]]])))
    const rows = [...surface.querySelectorAll<HTMLElement>('.term-grid-row')]
    expect(surface.getAttribute('role')).toBe('grid')
    expect(rows.map((row) => [row.getAttribute('role'), row.textContent, row.tabIndex])).toEqual([
      ['row', 'a', 0],
      ['row', 'b', -1],
      ['row', 'c', -1],
    ])
    rows[0].focus()
    rows[0].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    expect(document.activeElement).toBe(rows[1])
    expect(rows[1].getAttribute('aria-current')).toBe('true')
    expect(rows[1].getAttribute('aria-selected')).toBe('false')
    expect(rows[1].getAttribute('data-focus-visible')).toBe('true')
  })

  it('exposes updates without a live announcement channel and ignores identical frames', () => {
    const { painter, surface } = mount(() => null)
    const snapshot = snapshotOf(frameOf(1, [[['readable row', 1, true]]]))
    painter.apply(snapshot)
    const row = surface.querySelector('.term-grid-row')
    expect(row?.textContent).toBe('readable row')
    expect(row?.getAttribute('aria-selected')).toBe('false')
    expect(surface.querySelector('[aria-live]')).toBeNull()
    painter.apply(snapshot)
    expect(surface.querySelector('.term-grid-row')).toBe(row)
  })
})

describe('the pointer answers who owns the click (nocx-1ebrs.24)', () => {
  /** One accepted frame, with the program's pointer facts as the backend
   *  measured them: the mouse-reporting bit (1000/1002/1003 ORed together in
   *  internal/emulator/ghostty — the SAME fact the selection gesture already
   *  reads, never a second derivation of the escape sequences) and the shape
   *  the program asked for with OSC 22, read from the same terminal state. */
  const pointed = (tracking: boolean, shape: SessionFrame['state']['pointerShape'] = null) =>
    snapshotOf(
      frameOf(
        1,
        [[['a', 1, true]]],
        undefined,
        {},
        {
          bufferKind: 'alternate',
          bufferInstance: '1',
          baseRow: 0,
          bracketedPaste: false,
          mouseTracking: tracking,
          pointerShape: shape,
          title: null,
          cwd: null,
        },
      ),
    )

  it('shows the arrow while the program reports the mouse, and the I-beam otherwise', () => {
    // A program with mouse reporting on owns the click: the pointer must stop
    // promising a text selection it will not get. Other terminals show the
    // arrow in exactly this state and the I-beam in exactly the other, and
    // nocx showed the I-beam in both, because nothing set a cursor at all and
    // `auto` over the rows' text is an I-beam. The values are CSS cursor names
    // because the stylesheet's rules are keyed on them.
    const { painter, surface } = mount(() => null)
    painter.apply(pointed(true))
    expect(surface.dataset.pointer).toBe('default')
    painter.apply(pointed(false))
    expect(surface.dataset.pointer).toBe('text')
    painter.dispose()
  })

  it('shows the shape the program asked for over either state (OSC 22)', () => {
    // The request is the program's own: a busy program asks for `wait` and a
    // drawing one for `crosshair`, and neither is answering a question about
    // who owns the click. When it stops asking — null on the wire — the click
    // owner answers again.
    const { painter, surface } = mount(() => null)
    painter.apply(pointed(true, 'wait'))
    expect(surface.dataset.pointer).toBe('wait')
    painter.apply(pointed(false, 'crosshair'))
    expect(surface.dataset.pointer).toBe('crosshair')
    painter.apply(pointed(true))
    expect(surface.dataset.pointer).toBe('default')
    painter.dispose()
  })

  it('keeps the state on the surface the pointer is over, not on a row it may replace', () => {
    // Rows are replaced one at a time by the level diff, so a state carried by
    // a row would be lost on the frame that touched it. The surface is the one
    // element that outlives every revision.
    const { painter, surface } = mount(() => null)
    painter.apply(pointed(true))
    const stale = surface.firstElementChild
    painter.apply(pointed(true))
    expect(surface.dataset.pointer).toBe('default')
    expect(stale?.isConnected).toBe(true)
    painter.dispose()
    expect(surface.dataset.pointer).toBeUndefined()
  })
})

describe('the armed link underline (nocx-1ebrs.48)', () => {
  // ADR-0072 took xterm's own hover underline away with xterm itself; the
  // armed provider's spans were left with nothing to paint them. The
  // underline is an overlay like the cursor and the selection — positioned
  // by THE mapping, over exactly the span's cells — and `from`/`to` arrive
  // in the grammar's own units (UTF-16 offsets into the row's text), the
  // same numbers `LivePolicy.ranges` speaks.
  const URL_ROW: CellSpec[] = [...'xhttps://e.co'].map((ch) => [ch, 1, true] as CellSpec)

  it('underlines exactly the span\u2019s cells, in the grammar\u2019s UTF-16 units', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(
      snapshotOf(frameOf(1, [URL_ROW], { x: 0, y: 0, visible: false }, { cols: 13, rows: 1 })),
    )
    painter.setLinkHighlight({ row: 0, from: 1, to: 13 })
    const link = surface.querySelector<HTMLElement>('.term-grid-link')
    expect(link).not.toBeNull()
    // The `x` before the url is not the link's: column 1 through 12.
    expect(link?.style.left).toBe('8px')
    expect(link?.style.width).toBe('96px')
    expect(link?.style.top).toBe('0px')
    expect(link?.style.height).toBe('20px')
    expect(link?.dataset.row).toBe('0')
    expect(link?.dataset.start).toBe('1')
    expect(link?.dataset.end).toBe('13')
    painter.dispose()
  })

  it('carries a wide cell whole: the underline covers its columns, not its code units', () => {
    // `a漢b`: the wide cluster is one code unit and two columns. A span
    // naming it in UTF-16 (1..2) must underline both of its columns.
    const { painter, surface } = mount(() => null)
    painter.apply(
      snapshotOf(
        frameOf(1, [
          [
            ['a', 1, true],
            ['漢', 2, true],
            ['', 3, false],
            ['b', 1, true],
          ],
        ]),
      ),
    )
    painter.setLinkHighlight({ row: 0, from: 1, to: 2 })
    const link = surface.querySelector<HTMLElement>('.term-grid-link')
    expect(link?.style.left).toBe('8px')
    expect(link?.style.width).toBe('16px')
    // And `b` — text offset 2, because the spacer column spells no
    // character — still lands on column 3, its own column.
    painter.setLinkHighlight({ row: 0, from: 2, to: 3 })
    const b = surface.querySelector<HTMLElement>('.term-grid-link')
    expect(b?.style.left).toBe('24px')
    expect(b?.style.width).toBe('8px')
    painter.dispose()
  })

  it('clears when told the pointer left the link, and stays clear', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(
      snapshotOf(frameOf(1, [URL_ROW], { x: 0, y: 0, visible: false }, { cols: 13, rows: 1 })),
    )
    painter.setLinkHighlight({ row: 0, from: 1, to: 13 })
    expect(surface.querySelector('.term-grid-link')).not.toBeNull()
    painter.setLinkHighlight(null)
    expect(surface.querySelector('.term-grid-link')).toBeNull()
    // Clearing twice is the steady state, not a second removal of one node.
    painter.setLinkHighlight(null)
    expect(surface.querySelector('.term-grid-link')).toBeNull()
    painter.dispose()
  })

  it('keeps the underline across a repaint that keeps the row, and drops it when the row goes', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(
      snapshotOf(frameOf(1, [URL_ROW], { x: 0, y: 0, visible: false }, { cols: 13, rows: 1 })),
    )
    painter.setLinkHighlight({ row: 0, from: 1, to: 13 })
    // A new revision whose row is unchanged keeps its DOM, so the overlay
    // would survive anyway; a PALETTE change repaints every row, and the
    // underline has to come back with them.
    painter.apply(
      snapshotOf(frameOf(2, [URL_ROW], { x: 0, y: 0, visible: false }, { cols: 13, rows: 1 })),
    )
    expect(surface.querySelector('.term-grid-link')).not.toBeNull()
    const shrunk = frameOf(
      3,
      [[['z', 1, true]]],
      { x: 0, y: 0, visible: false },
      { cols: 1, rows: 1 },
    )
    painter.apply(snapshotOf(shrunk))
    expect(surface.querySelector('.term-grid-link')).toBeNull()
    painter.dispose()
  })

  it('takes no overlay for a row the grid does not have, and removes everything on dispose', () => {
    const { painter, surface } = mount(() => null)
    painter.apply(
      snapshotOf(frameOf(1, [URL_ROW], { x: 0, y: 0, visible: false }, { cols: 13, rows: 1 })),
    )
    painter.setLinkHighlight({ row: 5, from: 1, to: 13 })
    expect(surface.querySelector('.term-grid-link')).toBeNull()
    painter.setLinkHighlight({ row: 0, from: 1, to: 13 })
    expect(surface.querySelector('.term-grid-link')).not.toBeNull()
    painter.dispose()
    expect(surface.querySelector('.term-grid-link')).toBeNull()
  })
})

// The pitch is a paint input (nocx-1ebrs.15): the procedural ink bakes the
// row pitch into its geometry, so a republished pitch must repaint rows the
// way a metric change does — even though the cells, and the row comparison,
// are unchanged.

describe('the published pitch is a paint input (nocx-1ebrs.15)', () => {
  const fit = {
    geometry: () => ({ cellWidth: 8, rowDelta: -0.5, signature: 'regular' }),
    advanceOf: () => null,
    boxOf: () => null,
  }
  it('repaints unchanged rows when the pitch changes', () => {
    let pitch: number | undefined = 20
    const shifting = {
      ...fit,
      geometry: () => ({ cellWidth: 8, rowDelta: -0.5, signature: 's', pitch }),
    }
    const surface = document.createElement('div')
    document.body.appendChild(surface)
    const painter = createCellPainter({
      surface,
      metric: () => metricOf(shifting),
      palette: () => DEFAULT_SNAPSHOT,
    })
    painter.apply(snapshotOf(frameOf(1, [MERGE_ROW])))
    const before = liveRow(surface)
    pitch = 24
    painter.apply(snapshotOf(frameOf(2, [MERGE_ROW])))
    expect(liveRow(surface)).not.toBe(before)
  })

  it('carries the pitch into RunMetric through metricOf', () => {
    const withPitch = {
      ...fit,
      geometry: () => ({ cellWidth: 8, rowDelta: -0.5, signature: 's', pitch: 20 }),
    }
    expect(metricOf(withPitch)?.pitch).toBe(20)
    expect(metricOf(fit)?.pitch).toBeUndefined()
  })
})

describe('the grid cursor holds still while input arrives (nocx-1ebrs.37)', () => {
  // The rule the composer's caret already follows (nocx-1ebrs.31), applied to
  // the painter's overlay: solid while keys arrive and while the program
  // writes at the cursor, blinking again after the idle bound. A grid cursor
  // caught mid-off by a keystroke reads as a dropped key, the one thing a
  // cursor must never look like.
  //
  // The phase is asserted through the attribute the painter writes — the
  // same seam the stylesheet consumes — never through a class name. What the
  // stylesheet does with it is a stylesheet fact and is checked as one, in
  // the last test of this block.
  const GEOMETRY = { cols: 4, rows: 3, cellWidthPx: 8, cellHeightPx: 20 }
  const BLANK: CellSpec = ['', 1, false]

  /** Three rows whose only text is `first` in the top-left cell. */
  const rowsWith = (first: string): CellSpec[][] => [
    [[first, 1, true], BLANK, BLANK, BLANK],
    [BLANK, BLANK, BLANK, BLANK],
    [BLANK, BLANK, BLANK, BLANK],
  ]
  const at = (x: number, y: number) => ({ x, y, visible: true as const })

  const caretOf = (surface: HTMLElement): string | null =>
    surface.querySelector<HTMLElement>('.term-grid-cursor')?.getAttribute(CARET_PHASE_ATTR) ?? null

  /** A cursor that has been sitting quiet long enough to be blinking: the
   *  state every pane opens in and returns to. */
  const quiet = (painter: ReturnType<typeof createCellPainter>): void => {
    painter.apply(snapshotOf(frameOf(1, rowsWith('a'), at(0, 0), GEOMETRY)))
    vi.advanceTimersByTime(CARET_IDLE_MS)
  }

  beforeEach(() => {
    // Only the idle timer is faked, the way the composer's own file does it:
    // the painter schedules nothing else.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('blinks from the first frame and stays blinking while nothing arrives', () => {
    const { painter, surface } = mount(() => null)
    quiet(painter)
    expect(caretOf(surface)).toBe('blinking')
    vi.advanceTimersByTime(CARET_IDLE_MS * 3)
    expect(caretOf(surface)).toBe('blinking')
  })

  it('a keystroke leaves the cursor solid, and the blink resumes after the idle bound', () => {
    const { painter, surface } = mount(() => null)
    quiet(painter)

    painter.noteInput() // the seam the intent path calls for every key, text and paste

    expect(caretOf(surface)).toBe('solid')
    vi.advanceTimersByTime(CARET_IDLE_MS - 1)
    expect(caretOf(surface)).toBe('solid')
    vi.advanceTimersByTime(1)
    expect(caretOf(surface)).toBe('blinking')
  })

  it('a program write at the cursor is input too: the covered character changed', () => {
    const { painter, surface } = mount(() => null)
    quiet(painter)

    // The frame a shell's echo produces: the cell under the cursor now
    // spells what was typed.
    painter.apply(snapshotOf(frameOf(2, rowsWith('b'), at(0, 0), GEOMETRY)))

    expect(caretOf(surface)).toBe('solid')
    vi.advanceTimersByTime(CARET_IDLE_MS)
    expect(caretOf(surface)).toBe('blinking')
  })

  it('the cursor moving under a frame is the program writing at it too', () => {
    const { painter, surface } = mount(() => null)
    quiet(painter)

    painter.apply(snapshotOf(frameOf(2, rowsWith('a'), at(1, 0), GEOMETRY)))

    expect(caretOf(surface)).toBe('solid')
  })

  it('a frame that changes nothing at the cursor wakes nothing', () => {
    // A theme switch re-applies the installed snapshot; a program may write
    // far from the cursor. Neither is activity AT the cursor, and a cursor
    // that went solid for them would blink whenever the screen moved.
    const { painter, surface } = mount(() => null)
    quiet(painter)

    const rows = rowsWith('a')
    rows[2] = [BLANK, BLANK, BLANK, ['z', 1, true]] // row the cursor is not on
    painter.apply(snapshotOf(frameOf(2, rows, at(0, 0), GEOMETRY)))

    expect(caretOf(surface)).toBe('blinking')
  })

  it('stays solid for as long as input and writes keep arriving', () => {
    const { painter, surface } = mount(() => null)
    quiet(painter)

    // Four acts, each inside the idle bound of the one before: a person
    // typing into a streaming program must never see the cursor flicker.
    for (const ch of 'abcd') {
      painter.noteInput()
      painter.apply(snapshotOf(frameOf(2, rowsWith(ch), at(0, 0), GEOMETRY)))
      vi.advanceTimersByTime(CARET_IDLE_MS - 100)
      expect(caretOf(surface)).toBe('solid')
    }
    vi.advanceTimersByTime(CARET_IDLE_MS)
    expect(caretOf(surface)).toBe('blinking')
  })

  it('a write restarts a half-spent idle wait', () => {
    const { painter, surface } = mount(() => null)
    quiet(painter)

    painter.noteInput()
    vi.advanceTimersByTime(300)
    painter.apply(snapshotOf(frameOf(2, rowsWith('b'), at(0, 0), GEOMETRY)))
    vi.advanceTimersByTime(300)
    expect(caretOf(surface)).toBe('solid') // 600 since the key, 300 since the write
    vi.advanceTimersByTime(200)
    expect(caretOf(surface)).toBe('blinking')
  })

  it('disposing stops the wait: no idle timer outlives the painter', () => {
    const { painter } = mount(() => null)
    quiet(painter)
    painter.noteInput()
    expect(vi.getTimerCount()).toBe(1)

    painter.dispose()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('the phase is what the stylesheet reads: solid suspends the blink, focused runs it', () => {
    // jsdom computes no CSS and runs no animation, so the stylesheet is the
    // only place this fact exists — read as text, the way the composer's
    // file checks its own half.
    const css = readFileSync(resolve(import.meta.dirname ?? '.', '..', 'style.css'), 'utf8')
    const blink =
      /\.terminal-live-inner:focus-within \.term-grid-cursor \{[^}]*animation:\s*term-cursor-blink/.exec(
        css,
      )
    expect(blink).not.toBeNull()
    const solid =
      /\.terminal-live-inner:focus-within \.term-grid-cursor\[data-caret='solid'\] \{[^}]*animation:\s*none/.exec(
        css,
      )
    expect(solid).not.toBeNull()
  })
})
