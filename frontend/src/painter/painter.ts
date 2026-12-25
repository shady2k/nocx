// THE LIVE CELL PAINTER (nocx-zg3k3.2.4): rows, runs, cursor and THE one
// pixel-to-cell mapping, over the passive cell model (nocx-zg3k3.2.3).
//
// Design: .internal/specs/2026-09-21-the-cell-renderer-choice-design.md
// §3.9 ("Write it") and §4.1 ("The smallest correct version"). The painter
// never segments, never measures, and never re-derives run geometry: it
// walks the model's cells through run-geometry.ts (the one owner,
// nocx-zg3k3.7) with the SAME measuring authority the frozen blocks use,
// injected at the composition root. This module owns no probe of its own,
// so it cannot measure with one shaping and key with another — the defect
// class that cost four adversarial rounds (ADR-0009:145-147).
//
// Frames are applied by row-level diffing against the installed revision: a
// row whose cells and style are unchanged keeps its DOM, so a cursor move
// at a new revision moves no text, and an unchanged uniform row stays the
// single text node ADR-0009 preserves. The cursor is an overlay positioned
// by THE mapping (mapping.ts), never a glyph in the text flow.
//
// Selection, copy, IME and the aria-live channel are later slices of the
// same epic; the cutover (nocx-zg3k3.2.5) mounts the painter in place of
// terminal input — this module deliberately knows nothing about how it is mounted.

import type { ScreenSnapshot } from '../cell-model'
import { CARET_IDLE_MS, CARET_PHASE_ATTR, type CaretPhase } from '../caret-phase'
import type { CellFit, FitCandidate } from '../scrollback/cell-fit'
import type { RunMetric } from '../scrollback/run-geometry'
import type { TerminalSnapshot } from '../scrollback/serializer'
import { createMapping, type PixelMapping } from './mapping'
import { fitCandidatesOf, paintedRowText, paintRow, runsFor } from './paint-row'
import { styleEquals } from './style'
import { devicePxToCssPx, displayDpr } from './committed-metric'
import { t } from '../i18n/locale-model'

/** The measuring authority, in the shape run-geometry's metric needs. A
 *  CellFit satisfies it structurally; tests inject tables. `geometry()`'
 *  row delta is the published --term-cell-delta — the default spacing of
 *  every cell whose ink nobody measured. */
type Measurer = Pick<CellFit, 'advanceOf' | 'boxOf' | 'geometry'>

/** CellFit → RunMetric, written ONCE here so the cutover cannot coin a
 *  second conversion. Null when the fit has nowhere to measure (no mounted
 *  container, no published cell width) — the same degrade the frozen
 *  blocks ship with: runs merge by attributes alone, spacing 0. */
export function metricOf(fit: Measurer): RunMetric | null {
  const g = fit.geometry()
  if (g === null) return null
  return {
    cellWidth: g.cellWidth,
    defaultSpacing: g.rowDelta,
    signature: g.signature,
    ...(g.padY === undefined ? {} : { padY: g.padY }),
    ...(g.pitch === undefined ? {} : { pitch: g.pitch }),
    ...measurersOf(fit),
  }
}

/** The fit's two measurers, bound ONCE per fit. The painter decides
 *  "same metric, keep the rows" by comparing them by reference, and a
 *  fresh `.bind` per apply made every revision a full repaint
 *  (nocx-zg3k3.2.14). The lint rule reads a bare method reference as an
 *  unbound `this`; the fit functions close over their cache and never
 *  touch `this`, and bind keeps the signatures RunMetric's own. */
const boundMeasurers = new WeakMap<Measurer, Pick<RunMetric, 'advanceOf' | 'boxOf'>>()
function measurersOf(fit: Measurer): Pick<RunMetric, 'advanceOf' | 'boxOf'> {
  let bound = boundMeasurers.get(fit)
  if (bound === undefined) {
    bound = { advanceOf: fit.advanceOf.bind(fit), boxOf: fit.boxOf.bind(fit) }
    boundMeasurers.set(fit, bound)
  }
  return bound
}

export interface CellPainterOptions {
  /** The element the grid is painted into. Takes the .term-grid class and
   *  hosts the cursor overlay as its last child. */
  readonly surface: HTMLElement
  /** The metric supplier, re-read at every apply: mount, font loads and
   *  zoom all change it, and a verdict must never outlive the revision
   *  that carried it. Absent or null, the painter degrades to
   *  attribute-only runs — the pre-geometry behaviour, no worse. */
  readonly metric?: () => RunMetric | null
  /** The measuring authority's batch write: every cell about to paint is
   *  measured here, BEFORE any row paints, so the metric's boxOf/advanceOf
   *  are pure cache reads during the paint (cell-fit.ts's contract, which
   *  the stored rows already keep — block-rows.ts). Without it a cluster new
   *  to the session painted at the default spacing and moved every column
   *  after it (nocx-zg3k3.2.13). Absent, nothing is measured: the degrade
   *  of an absent metric. */
  readonly warm?: (candidates: Iterable<FitCandidate>) => boolean | undefined
  /** The theme the wire's palette colours resolve against, read on every
   *  apply. Required, with no fallback: a default here is how the live grid
   *  painted Tokyo Night under every theme once (nocx-zg3k3.28). A different
   *  answer from the last apply repaints every row, as a metric change does. */
  readonly palette: () => TerminalSnapshot
  /** Told where the caret was just placed, in the surface's own CSS pixels —
   *  the same coordinates the overlay is drawn at.
   *
   *  ONE OWNER, TWO READERS. "Where is the terminal caret" is answered here and
   *  nowhere else (createMapping's cellToPixel, the mapping the rows and the
   *  overlay already share), and the pane's input element is the second reader:
   *  an IME draws its candidate window against a focused element's position, so
   *  the element that carries the keyboard has to sit ON the caret
   *  (nocx-zg3k3.3.1). Fired on every placement, including one where the
   *  program has hidden its cursor: the anchor is about where typing goes, and
   *  a hidden caret is still a place the person is typing at. */
  readonly onCaretPlaced?: (at: { left: number; top: number; height: number }) => void
}

export interface CellPainter {
  /** Apply one installed revision. Rows whose content is unchanged keep
   *  their DOM; changed rows are repainted through run-geometry. */
  apply(snapshot: ScreenSnapshot): void
  /** Paint a selection from model coordinates, or clear it. End offsets are exclusive. */
  setSelection(
    range: {
      readonly anchor: { readonly row: number; readonly offset: number }
      readonly focus: { readonly row: number; readonly offset: number }
    } | null,
  ): void
  /** Paint the armed link's underline over one row's character span, or
   *  clear it. `from`/`to` are UTF-16 offsets into the row's own text —
   *  the units the link grammar and the pane's hit-test already speak —
   *  and this file converts them to columns, because the overlay's
   *  geometry is the painter's answer, not the caller's. */
  setLinkHighlight(range: LinkHighlightRange | null): void
  /** THE mapping, bound to the installed revision's committed geometry.
   *  Null before the first apply — there is nothing to map yet. */
  mapping(): PixelMapping | null
  /** The person acted on the keyboard: a key, committed text or a paste
   *  reached this pane's input (nocx-1ebrs.37). The overlay holds solid and
   *  resumes blinking after CARET_IDLE_MS of nothing — the rule the
   *  composer's caret already follows (nocx-1ebrs.31), from the same
   *  vocabulary (caret-phase.ts). */
  noteInput(): void
  dispose(): void
  readonly surface: HTMLElement
}

const GRID_CLASS = 'term-grid'
const CURSOR_CLASS = 'term-grid-cursor'
const SELECTION_CLASS = 'term-grid-selection'
const LINK_CLASS = 'term-grid-link'

/** The armed link the pointer is over: one row's character span. The units
 *  are the link grammar's (UTF-16 offsets into the row's text), so the
 *  caller never converts — the pane's hit-test hands the same numbers to
 *  `LivePolicy.ranges` that it hands here. */
interface LinkHighlightRange {
  readonly row: number
  readonly from: number
  readonly to: number
}

/** The pointer state the stylesheet reads (nocx-1ebrs.24): the CSS cursor
 *  name the pane is showing — `default` while the program owns the click,
 *  `text` while the terminal does, and whatever shape the program asked for
 *  with OSC 22 on top of both. Named here and read by style.css, so the two
 *  cannot spell the same state twice. */
export const POINTER_ATTR = 'data-pointer'
export type PointerShape = NonNullable<ScreenSnapshot['state']['pointerShape']>

/** THE POINTER A PANE SHOWS, from the two facts that decide it, in one place.
 *
 *  The program's own request wins: OSC 22 is a program saying "give me the
 *  busy pointer", and a terminal that ignored it would advertise a capability
 *  it does not implement. With no request, WHO OWNS THE CLICK decides — the
 *  frame's `mouseTracking` bit, the same one the selection gesture reads to
 *  answer whether a press is a selection or a report, so the pointer cannot
 *  tell a person something the click does not mean (ADR-0092).
 *
 *  This is not a second derivation of that bit: it is the second CONSUMER of
 *  it, and the answer is the CSS keyword the stylesheet declares. */
export function pointerFor(state: {
  readonly mouseTracking: boolean
  readonly pointerShape: ScreenSnapshot['state']['pointerShape']
}): PointerShape {
  return state.pointerShape ?? (state.mouseTracking ? 'default' : 'text')
}

export function createCellPainter(opts: CellPainterOptions): CellPainter {
  const surface = opts.surface
  let lastPalette: TerminalSnapshot | null = null
  surface.classList.add(GRID_CLASS)
  surface.setAttribute('role', 'grid')
  surface.setAttribute('aria-label', t('terminal.output.aria', 'Terminal output'))

  let activeRow: number | null = null
  let keyboardFocus = false

  // Setting an identical value still produces an attribute mutation in WebKit.
  function syncAttribute(row: HTMLElement, name: string, value: string | null): void {
    if (row.getAttribute(name) === value) return
    if (value === null) row.removeAttribute(name)
    else row.setAttribute(name, value)
  }

  function updateRowAccessibility(): void {
    rows.forEach((row, index) => {
      syncAttribute(row, 'role', 'row')
      syncAttribute(row, 'aria-rowindex', String(index + 1))
      const selected =
        selection !== null &&
        index >= Math.min(selection.anchor.row, selection.focus.row) &&
        index <= Math.max(selection.anchor.row, selection.focus.row)
      syncAttribute(row, 'aria-selected', String(selected))
      syncAttribute(row, 'aria-current', activeRow === index ? 'true' : null)
      syncAttribute(row, 'tabindex', (activeRow ?? 0) === index ? '0' : '-1')
      syncAttribute(row, 'data-focus-visible', activeRow === index && keyboardFocus ? 'true' : null)
    })
  }

  function onFocus(event: FocusEvent): void {
    const row = (event.target as HTMLElement).closest<HTMLElement>('.term-grid-row')
    const index = row === null ? -1 : rows.indexOf(row as HTMLDivElement)
    if (index < 0) return
    activeRow = index
    updateRowAccessibility()
  }

  function onFocusOut(event: FocusEvent): void {
    if (event.relatedTarget instanceof Node && surface.contains(event.relatedTarget)) return
    activeRow = null
    keyboardFocus = false
    updateRowAccessibility()
  }

  function onKeyDown(event: KeyboardEvent): void {
    const row = (event.target as HTMLElement).closest<HTMLElement>('.term-grid-row')
    if (row === null) return
    const index = rows.indexOf(row as HTMLDivElement)
    const destination =
      event.key === 'ArrowDown'
        ? index + 1
        : event.key === 'ArrowUp'
          ? index - 1
          : event.key === 'Home'
            ? 0
            : event.key === 'End'
              ? rows.length - 1
              : index
    if (destination === index || destination < 0 || destination >= rows.length) return
    event.preventDefault()
    keyboardFocus = true
    rows[destination].focus()
  }

  function onPointerDown(): void {
    keyboardFocus = false
    updateRowAccessibility()
  }

  surface.addEventListener('focusin', onFocus)
  surface.addEventListener('focusout', onFocusOut)
  surface.addEventListener('keydown', onKeyDown)
  surface.addEventListener('pointerdown', onPointerDown)

  const cursor = document.createElement('div')
  cursor.className = CURSOR_CLASS
  cursor.setAttribute('aria-hidden', 'true')
  // NOTHING IS PAINTED BEFORE THERE IS A GRID TO PAINT IT IN (nocx-q9od5).
  // The overlay is absolutely positioned at the mapping's answer for the
  // runtime's cell, and the mapping answers null until a frame carries the
  // committed cell metric — but an element with no size and a 1px border is
  // still a 2x2 box at the surface's origin, drawn in the pane's top-left
  // corner before the pane has a box of its own. On the owner's nightly that
  // was the only thing a 20-second ssh open showed: a blinking cursor cut by
  // the pane's top edge. Hidden until placeCursor has a measured position.
  cursor.hidden = true
  // A cursor that has been sitting there is blinking before the first input
  // of the session, which is the state every terminal opens in (nocx-1ebrs.37).
  cursor.setAttribute(CARET_PHASE_ATTR, 'blinking')
  surface.appendChild(cursor)

  let caretIdle: ReturnType<typeof setTimeout> | null = null

  function setCaretPhase(phase: CaretPhase): void {
    cursor.setAttribute(CARET_PHASE_ATTR, phase)
  }

  /** Solid now; blinking again after the idle bound (caret-phase.ts's
   *  standard). One timer for the overlay: every wake restarts it, so a
   *  keystroke or a write inside the bound holds the cursor solid as long
   *  as they keep arriving. */
  function wakeCaret(): void {
    setCaretPhase('solid')
    if (caretIdle !== null) clearTimeout(caretIdle)
    caretIdle = setTimeout(() => {
      caretIdle = null
      setCaretPhase('blinking')
    }, CARET_IDLE_MS)
  }

  /** A program write AT the cursor is the keystroke's twin (nocx-1ebrs.37):
   *  the echo a shell paints under a typed key, a full-screen program
   *  redrawing where the person is looking. The cursor position moving is a
   *  write too — a shell echoing an arrow key moves it, and a redraw moves
   *  it first. A frame that changes nothing at the cursor — a write far
   *  from it, the installed snapshot re-applied by a theme switch — wakes
   *  nothing, or the cursor would blink whenever the screen moved. */
  function noteCursorWrite(previous: ScreenSnapshot | null, next: ScreenSnapshot): void {
    if (previous === null) return
    const coveredAt = (snap: ScreenSnapshot): string => {
      const covered = snap.rows[snap.cursor.y]?.cells[snap.cursor.x]
      return covered !== undefined && covered.hasText ? covered.grapheme : ''
    }
    if (
      previous.cursor.x !== next.cursor.x ||
      previous.cursor.y !== next.cursor.y ||
      coveredAt(previous) !== coveredAt(next)
    ) {
      wakeCaret()
    }
  }

  let rows: HTMLDivElement[] = []
  // Only the installed viewport owns geometry. A shared entry certifies
  // identical painted runs even when focus must keep the DOM in place.
  let geometry: RowGeometry[] = []
  let installed: ScreenSnapshot | null = null
  let lastMetric: RunMetric | null = null
  let selectionDpr = 0
  let linkDpr = 0
  let selection: {
    anchor: { row: number; offset: number }
    focus: { row: number; offset: number }
  } | null = null
  let selectionNodes: HTMLDivElement[] = []
  let linkHighlight: LinkHighlightRange | null = null
  let linkNodes: HTMLDivElement[] = []

  /** A changed metric re-verdicts every run's spacing — rule 1's output is
   *  painted output — so it repaints like a content change. The numbers
   *  are compared by value, the measurers by identity (metricOf binds them
   *  once per fit), and the fit's signature by value: a late font load or a
   *  shaping change leaves the numbers equal and the verdicts different.
   *  Identical numbers, measurers and signature keep the rows' DOM. */
  function metricChanged(current: RunMetric | null): boolean {
    if (current === null || lastMetric === null) return current !== lastMetric
    return (
      current.cellWidth !== lastMetric.cellWidth ||
      current.defaultSpacing !== lastMetric.defaultSpacing ||
      current.padY !== lastMetric.padY ||
      current.pitch !== lastMetric.pitch ||
      current.signature !== lastMetric.signature ||
      current.advanceOf !== lastMetric.advanceOf ||
      current.boxOf !== lastMetric.boxOf
    )
  }

  function apply(snapshot: ScreenSnapshot): void {
    syncAttribute(surface, 'aria-colcount', String(snapshot.geometry.cols))
    // WHO OWNS THE POINTER, from the frame the gesture already reads
    // (nocx-1ebrs.24): the shape the program asked for with OSC 22, else the
    // arrow-or-I-beam the mouse-tracking bit decides. The backend ORs DECSET
    // 1000/1002/1003 into that one bit, and selection-gesture.ts asks the same
    // field to decide whether a double click is a word or a report: one answer,
    // two consumers. Set on the SURFACE and not on a row, because rows are
    // replaced by the level diff and the pointer's state has to outlive every
    // revision.
    syncAttribute(surface, POINTER_ATTR, pointerFor(snapshot.state))
    // The metric first: reading it is what begins the fit's row context,
    // which its warm() measures against.
    const metric = opts.metric?.() ?? null
    const palette = opts.palette()
    const repaintAll =
      rows.length !== snapshot.rows.length || metricChanged(metric) || palette !== lastPalette
    const toPaint: number[] = []
    for (let r = 0; r < snapshot.rows.length; r++) {
      const prev = installed?.rows[r]
      if (repaintAll || !prev || !geometry[r].complete || !rowEquals(prev, snapshot.rows[r]))
        toPaint.push(r)
    }
    // A cursor update still advances the installed revision and the IME.
    // Selection and link overlays depend on pixel geometry even on equal rows.
    if (!repaintAll && toPaint.length === 0 && installed) {
      const old = installed.geometry
      const current = snapshot.geometry
      const resize =
        old.cols !== current.cols ||
        old.rows !== current.rows ||
        old.cellWidthPx !== current.cellWidthPx ||
        old.cellHeightPx !== current.cellHeightPx ||
        (selection !== null && selectionDpr !== displayDpr()) ||
        (linkHighlight !== null && linkDpr !== displayDpr())
      finishFrame(snapshot, resize)
      return
    }
    // Take the candidates before overwriting any slot: a downward scroll
    // consumes earlier rows. A text hit alone says nothing about style,
    // blanks or wide-cell boundaries. Unversioned fits can change in place.
    const candidates = new Map<string, number>()
    const prefixes = new Map<string, number>()
    const next: RowGeometry[] = repaintAll ? [] : geometry.slice()
    if (!repaintAll && (metric === null || metric.signature) && toPaint.length > 1) {
      for (const r of toPaint) {
        const text = geometry[r].text
        candidates.set(text, r)
        if (text.length > PREFIX_LENGTH) prefixes.set(text.slice(0, PREFIX_LENGTH), r)
      }
    }
    const misses: { index: number; text: string }[] = []
    const shifts = new Map<number, Shift>()
    for (const r of toPaint) {
      const modelRow = snapshot.rows[r]
      const text = paintedRowText(modelRow)
      const whole = candidates.get(text)
      const from = whole ?? prefixes.get(text.slice(0, PREFIX_LENGTH))
      let match: RowGeometry | null = null
      if (installed && from !== undefined && from !== r) {
        if (whole === undefined) match = joinRow(installed, geometry, modelRow, text, from, r)
        else if (geometry[from].complete && rowEquals(installed.rows[from], modelRow))
          match = geometry[from]
      }
      if (!match || from === undefined) {
        misses.push({ index: r, text })
        continue
      }
      next[r] = match
      const delta = from - r
      const shift = shifts.get(delta) ?? {
        delta,
        lo: Math.min(r, from),
        hi: 0,
        count: 0,
        partial: 0,
      }
      shift.hi = Math.max(r, from)
      shift.count++
      if (match !== geometry[from]) shift.partial++
      shifts.set(delta, shift)
    }
    // Installed runs carry their own spacing and boxes. Only misses need
    // fresh fit verdicts, in one batch before any DOM writes.
    const complete =
      metric === null ||
      misses.length === 0 ||
      opts.warm?.(fitCandidatesOf(misses.map(({ index }) => snapshot.rows[index]))) !== false
    for (const { index, text } of misses) {
      // A hidden probe can give zero advance. Its temporary fallback can be
      // painted, but it cannot certify run geometry even at the same metric.
      next[index] = { text, complete, runs: runsFor(snapshot.rows[index], metric) }
    }
    if (repaintAll) {
      for (const row of rows) row.remove()
      rows = []
    }
    // Do not move keyboard focus along with a line of terminal output.
    const dirty =
      shifts.size && !surface.contains(surface.ownerDocument.activeElement)
        ? rotateRows(rows, cursor, geometry, next, shifts, toPaint)
        : toPaint
    for (const r of dirty) {
      rows[r] = paintRow(snapshot.rows[r], { metric, palette }, rows[r], next[r].runs)
      if (repaintAll) surface.insertBefore(rows[r], cursor)
    }
    geometry = next
    if (activeRow !== null && activeRow >= rows.length)
      activeRow = rows.length === 0 ? null : rows.length - 1
    updateRowAccessibility()
    lastMetric = metric
    lastPalette = palette
    finishFrame(snapshot, true)
  }

  function finishFrame(snapshot: ScreenSnapshot, refreshOverlays: boolean): void {
    noteCursorWrite(installed, snapshot)
    installed = snapshot
    placeCursor(snapshot)
    if (!refreshOverlays) return
    paintSelection(snapshot)
    paintLinkHighlight(snapshot)
  }

  function paintSelection(snapshot: ScreenSnapshot): void {
    for (const node of selectionNodes) node.remove()
    selectionNodes = []
    if (selection === null) return
    const ordered =
      selection.anchor.row < selection.focus.row ||
      (selection.anchor.row === selection.focus.row &&
        selection.anchor.offset <= selection.focus.offset)
        ? ([selection.anchor, selection.focus] as const)
        : ([selection.focus, selection.anchor] as const)
    const [start, end] = ordered
    const mapping = createMapping(snapshot)
    const dpr = displayDpr()
    selectionDpr = dpr
    const cellWidth = devicePxToCssPx(snapshot.geometry.cellWidthPx, dpr)
    const cellHeight = devicePxToCssPx(snapshot.geometry.cellHeightPx, dpr)
    for (let row = start.row; row <= end.row; row++) {
      if (row < 0 || row >= snapshot.rows.length) continue
      const from = row === start.row ? start.offset : 0
      const to = row === end.row ? end.offset : snapshot.rows[row].cells.length
      if (to <= from) continue
      const point = mapping.cellToPixel(from, row)
      if (point === null) continue
      const node = document.createElement('div')
      node.className = SELECTION_CLASS
      node.setAttribute('aria-hidden', 'true')
      node.dataset.row = String(row)
      node.dataset.start = String(from)
      node.dataset.end = String(to)
      node.style.left = `${point.x}px`
      node.style.top = `${point.y}px`
      node.style.width = `${(to - from) * cellWidth}px`
      node.style.height = `${cellHeight}px`
      surface.insertBefore(node, cursor)
      selectionNodes.push(node)
    }
  }

  /** Where a character span of one row's text lands on the grid: the
   *  columns its cells own. The row's text is its cells' graphemes joined —
   *  a blank column contributes nothing — which is the same text the pane's
   *  hit-test and the link grammar count offsets in, so this conversion is
   *  arithmetic over those cells and never a measurement. A grapheme is
   *  never split: a span ending inside one underlines the cell(s) it
   *  occupies, wide cluster included. Null when either end resolves to no
   *  inked cell — a stale range over a row that has since changed, which
   *  the tracker re-derives on the frame that changed it. */
  function columnsOfCharSpan(
    row: ScreenSnapshot['rows'][number],
    from: number,
    to: number,
  ): { from: number; to: number } | null {
    if (to <= from) return null
    let startCol: number | null = null
    let endCol: number | null = null
    let offset = 0
    for (const cell of row.cells) {
      const length = cell.grapheme.length
      if (length === 0) continue
      const end = offset + length
      if (startCol === null && end > from && offset < to) startCol = cell.column
      if (startCol !== null && end >= to) {
        endCol = cell.column + cell.span
        break
      }
      offset = end
    }
    return startCol !== null && endCol !== null && endCol > startCol
      ? { from: startCol, to: endCol }
      : null
  }

  function paintLinkHighlight(snapshot: ScreenSnapshot): void {
    for (const node of linkNodes) node.remove()
    linkNodes = []
    if (linkHighlight === null) return
    const row = snapshot.rows[linkHighlight.row]
    if (row === undefined) return
    const columns = columnsOfCharSpan(row, linkHighlight.from, linkHighlight.to)
    if (columns === null) return
    const point = createMapping(snapshot).cellToPixel(columns.from, linkHighlight.row)
    if (point === null) return
    const dpr = displayDpr()
    linkDpr = dpr
    const node = document.createElement('div')
    node.className = LINK_CLASS
    node.setAttribute('aria-hidden', 'true')
    node.dataset.row = String(linkHighlight.row)
    node.dataset.start = String(columns.from)
    node.dataset.end = String(columns.to)
    node.style.left = `${point.x}px`
    node.style.top = `${point.y}px`
    node.style.width = `${(columns.to - columns.from) * devicePxToCssPx(snapshot.geometry.cellWidthPx, dpr)}px`
    node.style.height = `${devicePxToCssPx(snapshot.geometry.cellHeightPx, dpr)}px`
    surface.insertBefore(node, cursor)
    linkNodes.push(node)
  }

  function placeCursor(snapshot: ScreenSnapshot): void {
    const position = createMapping(snapshot).cellToPixel(snapshot.cursor.x, snapshot.cursor.y)
    const height = devicePxToCssPx(snapshot.geometry.cellHeightPx, displayDpr())
    if (position !== null) {
      // Told whatever the program decided about VISIBILITY: an IME's candidate
      // window follows where typing goes, not whether the caret is painted, and
      // a full-screen program that hid its cursor is still typed into.
      opts.onCaretPlaced?.({ left: position.x, top: position.y, height })
    }
    if (!snapshot.cursor.visible || position === null) {
      cursor.hidden = true
      return
    }
    cursor.hidden = false
    cursor.style.left = `${position.x}px`
    cursor.style.top = `${position.y}px`
    cursor.style.width = `${devicePxToCssPx(snapshot.geometry.cellWidthPx, displayDpr())}px`
    cursor.style.height = `${height}px`
    // A solid block covers its cell, so it draws the character it covers in
    // the cursor's accent colour (nocx-zg3k3.24): without it the letter about
    // to be overwritten disappears under the block. A row-tall line box puts
    // the glyph where the row's own glyph is.
    cursor.style.lineHeight = `${height}px`
    const covered = snapshot.rows[snapshot.cursor.y]?.cells[snapshot.cursor.x]
    const text = covered?.hasText ? covered.grapheme : ''
    if (cursor.textContent !== text) cursor.textContent = text
  }

  return {
    apply,

    setSelection(range) {
      selection = range === null ? null : { anchor: { ...range.anchor }, focus: { ...range.focus } }
      updateRowAccessibility()
      if (installed !== null) paintSelection(installed)
    },

    setLinkHighlight(range) {
      linkHighlight = range === null ? null : { ...range }
      if (installed !== null) paintLinkHighlight(installed)
    },

    mapping() {
      return installed === null ? null : createMapping(installed)
    },

    noteInput() {
      wakeCaret()
    },

    dispose() {
      if (caretIdle !== null) clearTimeout(caretIdle)
      caretIdle = null
      for (const row of rows) row.remove()
      rows = []
      geometry = []
      installed = null
      lastMetric = null
      selection = null
      selectionNodes = []
      linkHighlight = null
      for (const node of linkNodes) node.remove()
      linkNodes = []
      cursor.remove()
      surface.removeEventListener('focusin', onFocus)
      surface.removeEventListener('focusout', onFocusOut)
      surface.removeEventListener('keydown', onKeyDown)
      surface.removeEventListener('pointerdown', onPointerDown)
      surface.removeAttribute('role')
      surface.removeAttribute('aria-label')
      surface.removeAttribute(POINTER_ATTR)
      surface.classList.remove(GRID_CLASS)
    },

    get surface(): HTMLElement {
      return surface
    },
  }
}

interface RowGeometry {
  readonly text: string
  readonly complete: boolean
  readonly runs: ReturnType<typeof runsFor>
}

interface Shift {
  delta: number
  lo: number
  hi: number
  count: number
  partial: number
}

// A short text key only nominates a source. Never use its UTF-16 length
// as a cell offset: only the run geometry can supply a safe cut.
const PREFIX_LENGTH = 24

/** Match a scrolling left side and a stationary right side. Walk backwards
 * over complete runs in both rows. Different styles at the join guarantee
 * the normal merge walk would keep the two runs separate. */
function joinRow(
  previous: ScreenSnapshot,
  geometry: RowGeometry[],
  row: ScreenSnapshot['rows'][number],
  text: string,
  from: number,
  to: number,
): RowGeometry | null {
  const source = geometry[from]
  const destination = geometry[to]
  if (!source.complete || !destination.complete) return null
  const left = source.runs
  const right = destination.runs
  const width = row.cells.length
  let x = width
  let y = width
  let j = right.length
  // Bound full cell comparisons even for a different style in every cell.
  let attempts = 3
  for (let i = left.length - 1; i > 0 && j > 0; i--) {
    x -= left[i].cols
    if (x < width / 2) break
    while (y > x && j > 0) y -= right[--j].cols
    if (x !== y || styleEquals(left[i - 1].attrs, right[j].attrs)) continue
    if (!rowEquals(row, previous.rows[to], x, width)) break
    if (rowEquals(row, previous.rows[from], 0, x)) {
      return { text, complete: true, runs: left.slice(0, i).concat(right.slice(j)) }
    }
    if (--attempts === 0) break
  }
  return null
}

/** Rotate only the displaced edge. Check every position inside the interval:
 * a stationary row between moving neighbours must be painted back in place.
 * Duplicate lines can cost a missed match, never an incorrect reuse. */
function rotateRows(
  rows: HTMLDivElement[],
  cursor: HTMLElement,
  previous: RowGeometry[],
  next: RowGeometry[],
  shifts: Map<number, Shift>,
  changed: number[],
): number[] {
  let best: Shift | undefined
  for (const shift of shifts.values()) {
    if (!best || shift.count > best.count) best = shift
  }
  if (!best || best.count < 3 || best.count <= Math.abs(best.delta)) return changed
  const { lo, hi, delta } = best
  const dirty = changed.filter((i) => i < lo || i > hi)
  for (let i = lo; i <= hi; i++) {
    const from = i + delta
    if (from < lo || from > hi || next[i] !== previous[from]) dirty.push(i)
  }
  // A partial hit still needs paintRow to repair its label, but moving it
  // preserves its larger prefix. Only credit hits for the chosen shift.
  if (dirty.length - best.partial + Math.abs(delta) >= changed.length) return changed
  const before = delta > 0 ? (rows[hi + 1] ?? cursor) : rows[lo]
  const edge = rows.splice(delta > 0 ? lo : hi + 1 + delta, Math.abs(delta))
  for (const row of edge) before.before(row)
  rows.splice(delta > 0 ? hi + 1 - delta : lo, 0, ...edge)
  return dirty
}

/** Compare the same range of columns in two model rows. */
function rowEquals(
  a: ScreenSnapshot['rows'][number],
  b: ScreenSnapshot['rows'][number],
  start = 0,
  end = a.cells.length,
): boolean {
  if (a.wrap !== b.wrap || a.continuation !== b.continuation) return false
  if (a.cells === b.cells) return true
  if (a.cells.length !== b.cells.length) return false
  for (let i = start; i < end; i++) {
    const ca = a.cells[i]
    const cb = b.cells[i]
    if (
      ca.grapheme !== cb.grapheme ||
      ca.width !== cb.width ||
      ca.hasText !== cb.hasText ||
      // A decoded run shares one immutable style. Compare each pair once.
      (ca.style !== cb.style &&
        (i === start || ca.style !== a.cells[i - 1].style || cb.style !== b.cells[i - 1].style) &&
        !styleEquals(ca.style, cb.style))
    ) {
      return false
    }
  }
  return true
}
