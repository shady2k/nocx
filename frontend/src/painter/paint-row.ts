// One grid row → one DOM row (nocx-zg3k3.2.4), by the geometry contract.
//
// WHERE a run starts and what spacing it carries is run-geometry's verdict
// — this file only draws what runsOf hands it, exactly as the frozen
// serializer does. Rule 3: the run's spacing becomes its letter-spacing, so
// each cell contributes advance + spacing = columns × cellWidth and the
// row's total is exact without a declared width. Rule 4: a run carrying a
// background also carries the published vertical padding (RunMetric.padY),
// so the background covers the cell's rectangle rather than the font's
// content box and adjacent rows meet. Rule 6: a boxed cell is drawn as a
// .term-cell of exactly its columns — the box owns the advance and takes no
// letter-spacing — with the ink scaled inside by .term-cell-ink, never the
// advance changed. No inline-block is introduced for ordinary runs
// (ADR-0009's consequence), and nothing is clipped.
//
// The row element is a .term-grid-row and not a .term-line: the grid row
// has a class of its own (ADR-0009) because .term-line is also the class
// the assistant's prose rows are drawn with, and one class carrying two
// meanings is the defect the repository names. Runs are built with
// createElement and textContent — terminal output is untrusted, so no
// painter of it goes through innerHTML the way the string serializer must.

import type { ModelStyle as Style, ScreenSnapshot } from '../cell-model'
import { isCalibratedAscii, type FitCandidate } from '../scrollback/cell-fit'
import { runsOf, type GeometryRun, type GridCell, type RunMetric } from '../scrollback/run-geometry'
import type { TerminalSnapshot } from '../scrollback/serializer'
import { isProceduralInk, proceduralSvgOf } from './cell-ink'
import { faceOf, resolveInk, styleEquals } from './style'

export interface PaintRowOptions {
  readonly metric: RunMetric | null
  readonly palette: TerminalSnapshot
}

/** Cell-fit's batch step, rule "ALL WRITES, THEN ALL READS" (cell-fit.ts's
 *  header): every cell a caller is ABOUT to paint, in the same shape and
 *  through the same `faceOf` that `paintRow` itself will query `boxOf`
 *  with, so a candidate warmed here is the exact key `runsOf` looks up
 *  later. A blank cell is never a candidate — it carries no ink to measure,
 *  and `faceOf` would only manufacture a key nothing ever reads. */
export function fitCandidatesOf(rows: Iterable<ScreenSnapshot['rows'][number]>): FitCandidate[] {
  const out: FitCandidate[] = []
  for (const row of rows) {
    for (const cell of row.cells) {
      // Skip the fit's calibrated fast path before allocating a face and
      // candidate per cell. A cluster starting with ASCII still needs fit.
      if (!cell.hasText || isCalibratedAscii(cell.grapheme, cell.span)) continue
      // Box drawing and block elements are painted to cell bounds from the
      // metric itself (nocx-1ebrs.15): no font advance is consumed, so the
      // measurer is never asked — asking would only warm a cache entry that
      // no paint reads.
      if (isProceduralInk(cell.grapheme)) continue
      out.push({ chars: cell.grapheme, width: cell.span, face: faceOf(cell.style) })
    }
  }
  return out
}

// Frozen cells own the spelling, independent of row position, palette and fit.
// The projection must not keep a discarded screen alive.
const textByCells = new WeakMap<ScreenSnapshot['rows'][number]['cells'], string>()

/** Exact painted text without building DOM. Unlike snapshotRowText's normalized
 * active-grid text, retained command results preserve indentation and blanks. */
export function paintedRowText(row: ScreenSnapshot['rows'][number]): string {
  const known = textByCells.get(row.cells)
  if (known !== undefined) return known
  let text = ''
  for (const cell of row.cells) text += paintedCellText(cell) ?? ''
  textByCells.set(row.cells, text)
  return text
}

function paintedCellText(cell: ScreenSnapshot['rows'][number]['cells'][number]): string | null {
  if (cell.width === 3) return null
  return cell.hasText ? cell.grapheme : ' '
}

// Installed run geometry belongs to its DOM node. It cannot be re-derived
// from the fit later: its bounded measurement cache may have evicted a verdict.
const paintedRuns = new WeakMap<Node, GeometryRun<Style>>()

export function paintRow(
  row: ScreenSnapshot['rows'][number],
  opts: PaintRowOptions,
  previous?: HTMLDivElement,
  runs = runsFor(row, opts.metric),
): HTMLDivElement {
  const el = previous ?? document.createElement('div')
  el.className = 'term-grid-row'
  const oldNodes = Array.from(el.childNodes)
  const oldRuns = oldNodes.map((node) => paintedRuns.get(node)!)
  const defaultSpacing = opts.metric?.defaultSpacing ?? 0
  let oldIndex = 0
  let oldColumn = 0
  let column = 0
  let before = el.firstChild
  for (const run of runs) {
    while (oldIndex < oldRuns.length && oldColumn < column) {
      oldColumn += oldRuns[oldIndex++].cols
    }
    const oldRun = oldRuns[oldIndex]
    if (oldColumn === column && oldRun !== undefined && runEquals(oldRun, run)) {
      const node = oldNodes[oldIndex]
      if (node !== before) el.insertBefore(node, before)
      before = node.nextSibling
    } else if (
      before &&
      before === oldNodes[oldIndex] &&
      oldColumn === column &&
      oldRun &&
      updateText(before, oldRun, run)
    ) {
      paintedRuns.set(before, run)
      before = before.nextSibling
    } else {
      // appendRun remains the only owner of markup and procedural geometry.
      const fragment = document.createElement('div')
      appendRun(fragment, run, defaultSpacing, opts)
      const node = fragment.firstChild!
      paintedRuns.set(node, run)
      // Replace an aligned run in place. Leaving the old run at the insertion
      // point until the end would move every unchanged sibling ahead of it.
      if (
        before &&
        before === oldNodes[oldIndex] &&
        oldColumn === column &&
        oldRun?.cols === run.cols
      ) {
        el.replaceChild(node, before)
        before = node.nextSibling
      } else {
        el.insertBefore(node, before)
      }
    }
    column += run.cols
  }
  while (before !== null) {
    const next = before.nextSibling
    before.remove()
    before = next
  }
  return el
}

// Only ordinary text has no ink geometry tied to the actual characters.
// The painter rebuilds rows on palette and metric changes.
function updateText(node: Node, old: GeometryRun<Style>, next: GeometryRun<Style>): boolean {
  if (
    old.spans ||
    next.spans ||
    old.box ||
    next.box ||
    old.cols !== next.cols ||
    old.spacing !== next.spacing ||
    !styleEquals(old.attrs, next.attrs)
  )
    return false
  const text = node instanceof Text ? node : node.firstChild
  if (!(text instanceof Text)) return false
  text.data = next.chars
  return true
}

function runEquals(a: GeometryRun<Style>, b: GeometryRun<Style>): boolean {
  return (
    a.chars === b.chars &&
    a.cols === b.cols &&
    a.spacing === b.spacing &&
    styleEquals(a.attrs, b.attrs) &&
    a.box?.cols === b.box?.cols &&
    a.box?.fit === b.box?.fit &&
    (a.spans === undefined
      ? b.spans === undefined
      : b.spans !== undefined &&
        a.spans.length === b.spans.length &&
        a.spans.every((span, i) => span === b.spans![i]))
  )
}

/** Only a run at the same column with the same ink and geometry can survive. */
export function runsFor(
  row: ScreenSnapshot['rows'][number],
  metric: RunMetric | null,
): GeometryRun<Style>[] {
  // The walk's cells, in the owner's shape: a cell without text is a blank
  // spelled as a space — the measurer is never asked about one. `cols` is
  // the model's declared span, which is the wire's own arithmetic; nothing
  // here recomputes it. A spacerTail (width 3) is skipped: the wide cell
  // before it already stands in its column (span 2), and spelling it too
  // pushed every later cell one column right of the model and the mapping.
  // The frozen path's walk steps over the same blank spacer cell. A
  // spacerHead (width 4) is its own column, and paints as a blank.
  const cells: GridCell<Style>[] = []
  for (const cell of row.cells) {
    const chars = paintedCellText(cell)
    if (chars === null) continue
    cells.push({ chars, cols: cell.span, attrs: cell.style, blank: !cell.hasText })
  }
  return runsOf(
    cells,
    styleEquals,
    faceOf,
    metric ?? undefined,
    proceduralOf(metric) ? isProceduralInk : undefined,
  )
}

/** Procedural ink is paintable when the metric carries both halves of the
 *  cell: the width across and the published pitch down (nocx-1ebrs.15).
 *  Without either there is no cell rectangle to fill, and the font glyph —
 *  the behaviour every terminal without this module ships — stands. */
function proceduralOf(metric: RunMetric | null): boolean {
  return metric !== null && metric.cellWidth > 0 && (metric.pitch ?? 0) > 0
}

function appendRun(
  row: HTMLElement,
  run: GeometryRun<Style>,
  defaultSpacing: number,
  opts: PaintRowOptions,
): void {
  const ink = resolveInk(run.attrs, opts.palette)
  const padY = opts.metric?.padY

  // Box drawing and block elements drawn TO CELL BOUNDS (nocx-1ebrs.15):
  // the frozen path's .term-cell owns the advance, the ink is the metric's
  // own geometry — cols × cellWidth across, the published pitch down. One
  // box per RUN: every cell of it shares one SVG coordinate space, so a
  // line across cells never meets a per-element device-pixel snap.
  //
  // THE CHARACTER STAYS TEXT (owner decision, 2026-10-21): the run's
  // characters are a text node in the row, so selection, copy, find and the
  // accessibility tree read exactly what the program painted — no
  // aria-label stands in for them. Only the font glyph is made invisible
  // (.term-cell-glyph is transparent); the ink keeps the run's own colour
  // through the box's currentColor and paints behind the character (the
  // glyph's positioned layer, style.css). A glyph nobody can see cannot
  // tile wrongly; the geometry the bead is about is the SVG's.
  const metric = opts.metric
  if (
    metric !== null &&
    metric.cellWidth > 0 &&
    (metric.pitch ?? 0) > 0 &&
    isProceduralInk(run.chars)
  ) {
    const pitch = metric.pitch as number
    const cell = document.createElement('span')
    cell.className = 'term-cell'
    cell.dataset.cols = String(run.cols)
    cell.dataset.procedural = ''
    if (ink.css) cell.style.cssText = ink.css
    // SIZED BY THE PUBLISHED VARS, not baked pixels: the frozen block's
    // re-pitch story (cell-metric.ts) is that old blocks adopt the current
    // geometry without a repaint, and a box nailed to the day's numbers
    // would sit at the old pitch inside text that moved. The SVG carries
    // preserveAspectRatio="none" for the same reason: it stretches with the
    // box, and every shape in it is defined to fill or centre on the cell,
    // so the stretched ink is still exact.
    cell.style.width = `calc(var(--term-cell-width, 1ch) * ${run.cols})`
    cell.style.height = 'var(--term-cell-height, 1.2em)'
    cell.appendChild(
      proceduralSvgOf(
        run.chars,
        run.spans ?? Array.from(run.chars, () => 1),
        metric.cellWidth,
        pitch,
      ),
    )
    const glyph = document.createElement('span')
    glyph.className = 'term-cell-glyph'
    glyph.style.color = 'transparent'
    glyph.textContent = run.chars
    cell.appendChild(glyph)
    row.appendChild(cell)
    return
  }

  if (run.box !== undefined) {
    // The frozen path's own box classes — one CSS truth for "a cell that
    // cannot land on its own" (style.css .term-cell / .term-cell-ink).
    const cell = document.createElement('span')
    cell.className = 'term-cell'
    cell.dataset.cols = String(run.box.cols)
    if (ink.css) cell.style.cssText = ink.css
    if (run.box.fit < 1) {
      const inner = document.createElement('span')
      inner.className = 'term-cell-ink'
      inner.style.setProperty('--cell-fit', String(run.box.fit))
      inner.textContent = run.chars
      cell.appendChild(inner)
    } else {
      cell.textContent = run.chars
    }
    row.appendChild(cell)
    return
  }

  // An ordinary row of one colour stays the single text node it is today
  // (ADR-0009): a run with nothing to declare and the row's own default
  // spacing is bare text.
  if (!ink.css && run.spacing === defaultSpacing) {
    row.appendChild(document.createTextNode(run.chars))
    return
  }
  const span = document.createElement('span')
  if (ink.css) span.style.cssText = ink.css
  if (run.spacing !== defaultSpacing) span.style.letterSpacing = `${run.spacing}px`
  if (ink.hasBackground && padY !== undefined) span.style.paddingBlock = `${padY}px`
  span.textContent = run.chars
  row.appendChild(span)
}
