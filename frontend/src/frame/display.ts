import './display.css'

import type { CapturedFrame, FrameRow } from './types'
import { createMeta } from '../ui/meta'
import { t } from '../i18n/locale-model'

/**
 * Build the static view for one accepted backend screen frame. This consumes
 * the captured frame only; it never reads the live cell model, so the display
 * can remain pinned while new backend frames keep arriving.
 */
export function createCapturedFrameView(frame: CapturedFrame): HTMLElement {
  const root = document.createElement('div')
  root.className = 'nocx-freeze-frame'
  root.dataset.source = frame.provenance.source
  root.setAttribute('aria-label', t('frame.frozen.aria', 'Frozen terminal frame'))

  for (const row of frame.rows) {
    root.appendChild(createRow(row))
  }
  return root
}

function createRow(row: FrameRow): HTMLElement {
  const element = document.createElement('div')
  element.className = 'nocx-freeze-frame__row'
  if (row.kind === 'text') {
    element.textContent = row.text
    return element
  }

  for (const cell of row.cells) {
    const span = document.createElement('span')
    span.className = 'nocx-freeze-frame__cell'
    span.textContent = cell.char || ' '
    if (cell.attrs.fg !== null) span.style.color = cell.attrs.fg
    if (cell.attrs.bg !== null) span.style.backgroundColor = cell.attrs.bg
    if (cell.attrs.bold) span.style.fontWeight = 'bold'
    if (cell.attrs.italic) span.style.fontStyle = 'italic'
    if (cell.attrs.dim) span.style.opacity = '0.5'
    if (cell.attrs.underline || cell.attrs.strikethrough || cell.attrs.overline) {
      span.style.textDecoration = [
        cell.attrs.underline && 'underline',
        cell.attrs.strikethrough && 'line-through',
        cell.attrs.overline && 'overline',
      ]
        .filter((value): value is string => value !== false)
        .join(' ')
    }
    if (cell.attrs.inverse) span.style.filter = 'invert(1)'
    element.appendChild(span)
  }
  return element
}

/** What the drawer's header says about the frozen screen: a fact in the kit's
 *  quiet `Meta` register, not the filled warning badge that used to sit in the
 *  composer's chrome row (ALX-3374 / nocx-ti30g). The dot beside it carries
 *  the mode; the word stays calm because a frozen view is a choice, not a
 *  fault. `role="status"` keeps it announced when the drawer opens. */
export function createFreezeMarker(): HTMLElement {
  const marker = createMeta([t('frame.frozen.text', 'Screen frozen while you ask')], {
    tone: 'muted',
  })
  marker.setAttribute('role', 'status')
  marker.title = t(
    'frame.frozen.title',
    'The terminal keeps running; this is a pinned view of its screen.',
  )
  return marker
}
