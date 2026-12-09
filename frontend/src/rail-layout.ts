/**
 * rail-layout — the right rail's TOP ZONE, in one place (nocx-y5jx1).
 *
 * WHAT IT IS. The top zone is ONE customisable list: the built-in side panels
 * (`Files`, `Ports`, `Git`, `Notes`, `Operations`, `Notifications`) and the
 * server module launcher (`Services`), each drawn or not. Array order IS the
 * order, on the rail and in the customization dialog, because a separate rank
 * is a second place to say where a row goes and the first place the two
 * disagree. The bottom zone is NOT arranged: its actions are a fixed floor
 * (API, customize, Settings, the conditional update indicator) — an
 * arrangement that could hide its own way back would have no way back.
 *
 * WHY A PURE MODULE. The arrangement is written by two surfaces — the rail's
 * context menu and the customization dialog — and drawn by one (the activity
 * bar). If each did its own "what is visible" arithmetic, the second surface
 * would keep its own copy of the answer, which the card forbids (AGENTS.md,
 * "Look for the existing answer"). So every read and every write goes through
 * the functions here, and the owner of the VALUE is the UI-state document:
 * this module never stores anything.
 *
 * WHY THE STORED ARRANGEMENT IS REPAIRED, NOT OBEYED. The wire keeps an id
 * the running build does not register — another build may. Drawing it is
 * impossible and dropping the whole arrangement costs the person their
 * layout, so an unknown id is dropped and every catalogued element the
 * arrangement does not name is APPENDED as visible. That is the default for
 * an element this build added after the arrangement was written, and it is
 * also what an untouched document yields (ADR-0048 §4: a value the app no
 * longer understands is repaired).
 */

import type { RailItem } from './generated/uistate'

export type { RailItem }

/** Is this the visibility the wire declares? A persisted document is
 *  hand-editable, so the check is at the boundary rather than a cast. */
function isVisible(value: unknown): boolean {
  return value === true
}

/**
 * Resolve a stored arrangement against the catalogue the running build has.
 *
 * The result names EVERY catalogued element exactly once, in stored order,
 * with any catalogued element the arrangement does not name appended as
 * visible. An unknown id, a duplicate and a missing visibility are repaired
 * away here; the store repairs the same structural faults at its end, and the
 * two rules agree because each is a subset of what the other accepts.
 */
export function resolveRailLayout(
  stored: readonly RailItem[],
  catalogue: readonly string[],
): RailItem[] {
  const known = new Set(catalogue)
  const seen = new Set<string>()
  const resolved: RailItem[] = []
  for (const entry of stored) {
    if (!known.has(entry.id) || seen.has(entry.id)) continue
    seen.add(entry.id)
    resolved.push({ id: entry.id, visible: isVisible(entry.visible) })
  }
  for (const id of catalogue) {
    if (seen.has(id)) continue
    resolved.push({ id, visible: true })
  }
  return resolved
}

/** The ids drawn on the rail, in draw order. */
export function visibleRailIds(layout: readonly RailItem[]): string[] {
  return layout.filter((entry) => entry.visible).map((entry) => entry.id)
}

/**
 * Whether the arrangement leaves the rail with NOTHING on it.
 *
 * Asked through `resolveRailLayout`, never of the stored list directly: an
 * empty stored document means "the default", which draws every catalogued
 * element, so the raw list answers the opposite of the question for the case
 * that matters most — a reset.
 *
 * The rail is the only way back to a side panel, so an empty one leaves a
 * panel open that nothing names and nothing closes; the caller collapses it
 * (ALX-3291).
 */
export function railIsEmpty(stored: readonly RailItem[], catalogue: readonly string[]): boolean {
  return visibleRailIds(resolveRailLayout(stored, catalogue)).length === 0
}

/** Set one element's visibility. An id the layout does not name is a no-op:
 *  the caller's catalogue and this layout are repaired by `resolveRailLayout`
 *  before either reaches here, and inventing an entry for an id nobody
 *  catalogues would grow the document with a row nothing can draw. */
export function withRailVisibility(
  layout: readonly RailItem[],
  id: string,
  visible: boolean,
): RailItem[] {
  return layout.map((entry) => (entry.id === id ? { id: entry.id, visible } : { ...entry }))
}

/**
 * Move one element one step along the SHARED list.
 *
 * The step is measured against the whole list, not against the visible
 * buttons: the customization dialog lists hidden elements too, so a click on
 * "Move up" there must cross one rather than skip over it. At the ends this is
 * a no-op.
 */
export function moveRailItem(layout: readonly RailItem[], id: string, delta: -1 | 1): RailItem[] {
  const index = layout.findIndex((entry) => entry.id === id)
  if (index < 0) return [...layout]
  const neighbour = index + delta
  if (neighbour < 0 || neighbour >= layout.length) return [...layout]
  const next = layout.map((entry) => ({ ...entry }))
  const [moved] = next.splice(index, 1)
  next.splice(neighbour, 0, moved)
  return next
}

/**
 * Move one visible element one step along the RAIL, the way a context menu
 * "above"/"below" means it: past the adjacent VISIBLE element, skipping any
 * hidden one between them. Moving a button relative to a button that is not
 * drawn would read as a click that did nothing. At the ends, and for anything
 * that is not drawn, this is a no-op.
 */
export function moveRailItemAmongVisible(
  layout: readonly RailItem[],
  id: string,
  delta: -1 | 1,
): RailItem[] {
  const index = layout.findIndex((entry) => entry.id === id)
  if (index < 0 || !layout[index].visible) return [...layout]
  let neighbour = index + delta
  while (neighbour >= 0 && neighbour < layout.length && !layout[neighbour].visible) {
    neighbour += delta
  }
  if (neighbour < 0 || neighbour >= layout.length) return [...layout]
  const next = layout.map((entry) => ({ ...entry }))
  // SWAP the two drawn elements' places rather than splicing the moved one
  // into the neighbour's slot: a hidden element between them keeps the place
  // the person left it in, so showing it again later puts it back where it
  // was instead of after the button that stepped over it.
  const moved = next[index]
  next[index] = next[neighbour]
  next[neighbour] = moved
  return next
}

/**
 * Move one element to an absolute position — what a drag-and-drop reorder
 * means. An index past the end appends; an unknown id is a no-op.
 */
export function moveRailItemTo(layout: readonly RailItem[], id: string, index: number): RailItem[] {
  const from = layout.findIndex((entry) => entry.id === id)
  if (from < 0) return [...layout]
  const next = layout.map((entry) => ({ ...entry }))
  const [moved] = next.splice(from, 1)
  const target = Math.max(0, Math.min(index, next.length))
  next.splice(target, 0, moved)
  return next
}

/** The untouched arrangement against a catalogue: catalogue order, all
 *  visible. */
export function defaultRailLayout(catalogue: readonly string[]): RailItem[] {
  return catalogue.map((id) => ({ id, visible: true as const }))
}

/** Has the person arranged anything?
 *
 *  The stored list is ALWAYS the whole catalogue — an element the person never
 *  touched arrives by being appended, and `resolveRailLayout` hands every
 *  surface a full list — so "non-empty" answers a different question and
 *  answers it "yes" on a brand-new profile. The question is whether the list
 *  DIFFERS from the untouched default, and it is what decides whether Reset is
 *  offered at all: a Reset that resets nothing is a button that lies about the
 *  state it reports. */
export function isCustomRailLayout(
  stored: readonly RailItem[],
  catalogue: readonly string[],
): boolean {
  // An empty document is the untouched default, not an arrangement that
  // happens to hide everything — `resolveRailLayout` is what turns it into the
  // full list, and every surface is handed a resolved one.
  if (stored.length === 0) return false
  const base = defaultRailLayout(catalogue)
  if (stored.length !== base.length) return true
  return stored.some((entry, index) => {
    const plain = base[index]
    return entry.id !== plain.id || entry.visible !== plain.visible
  })
}
