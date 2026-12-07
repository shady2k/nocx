/**
 * rail-layout — the right rail's server arrangement, in one place
 * (nocx-zs789).
 *
 * WHAT IT IS. A list of module ids in draw order, each with a placement:
 * `rail` (its own button on the activity bar), `menu` (listed inside the
 * Server popover only) or `hidden` (in neither place). Array order IS the
 * order, on the rail and in the list, because a separate rank is a second
 * place to say where a row goes and the first place the two disagree.
 *
 * WHY A PURE MODULE. The arrangement is written by three surfaces — the
 * Server popover's quick pin, a pinned button's context menu, and the
 * customization dialog — and drawn by two. If each did its own "what is
 * pinned" arithmetic, the second surface would keep its own copy of the
 * answer, which the card forbids and which is the defect the codebase keeps
 * paying for (AGENTS.md, "Look for the existing answer"). So every read and
 * every write goes through the functions here, and the owner of the VALUE is
 * the UI-state document: this module never stores anything.
 *
 * WHY THE STORED ARRANGEMENT IS REPAIRED, NOT OBEYED. The wire keeps an id
 * the running build does not register — another build may (see
 * `internal/uistate.Rail`). Drawing it is impossible and dropping the whole
 * arrangement costs the person their layout, so an unknown id is dropped and
 * every catalogued module the arrangement does not name is APPENDED as
 * `menu`. That is the default for a module this build added after the
 * arrangement was written, and it is also what an untouched document yields
 * (ADR-0048 §4: a value the app no longer understands is repaired).
 */

import type { RailModule } from '../generated/uistate'

export type { RailModule }
/** The three placements, read off the wire type rather than restated: a
 *  fourth value in the schema must be a compile error here, not a renderer
 *  that switches on three. */
export type RailModulePlacement = RailModule['placement']

/** The untouched arrangement: nothing stored, so every module of the
 *  catalogue is in the Server list. It is a real value — `isCustomRail`
 *  reads it as "no decision was made" — and not the absence of one. */
export const DEFAULT_RAIL_LAYOUT: readonly RailModule[] = []

/** Is this the placement vocabulary the wire declares? A persisted document
 *  is hand-editable, so the check is at the boundary rather than a cast. */
function isPlacement(value: string): value is RailModulePlacement {
  return value === 'rail' || value === 'menu' || value === 'hidden'
}

/**
 * Resolve a stored arrangement against the catalogue the running build has.
 *
 * The result names EVERY catalogued module exactly once, in stored order, with
 * any catalogued module the arrangement does not name appended as `menu`. An
 * unknown id, a duplicate and a placement outside the wire's set are repaired
 * away here; the store repairs the same structural faults at its end, and the
 * two rules agree because each is a subset of what the other accepts.
 */
export function resolveRailLayout(
  stored: readonly RailModule[],
  catalogue: readonly string[],
): RailModule[] {
  const known = new Set(catalogue)
  const seen = new Set<string>()
  const resolved: RailModule[] = []
  for (const entry of stored) {
    if (!known.has(entry.id) || seen.has(entry.id)) continue
    seen.add(entry.id)
    resolved.push({
      id: entry.id,
      placement: isPlacement(entry.placement) ? entry.placement : 'menu',
    })
  }
  for (const id of catalogue) {
    if (seen.has(id)) continue
    resolved.push({ id, placement: 'menu' })
  }
  return resolved
}

/** The ids drawn as their own buttons, in draw order. */
export function railModuleIds(layout: readonly RailModule[]): string[] {
  return layout.filter((entry) => entry.placement === 'rail').map((entry) => entry.id)
}

/** The ids the Server popover lists, in draw order. A hidden module is in
 *  neither place — that is the whole of what hiding means. */
export function listedModuleIds(layout: readonly RailModule[]): string[] {
  return layout.filter((entry) => entry.placement !== 'hidden').map((entry) => entry.id)
}

/** Set one module's placement. An id the layout does not name is a no-op: the
 *  caller's catalogue and this layout are repaired by `resolveRailLayout`
 *  before either reaches here, and inventing an entry for an id nobody
 *  catalogues would grow the document with a row nothing can draw. */
export function withRailPlacement(
  layout: readonly RailModule[],
  id: string,
  placement: RailModulePlacement,
): RailModule[] {
  return layout.map((entry) => (entry.id === id ? { id: entry.id, placement } : { ...entry }))
}

/**
 * Move one pinned module one step along the rail.
 *
 * The step is measured against the RAIL, not against the whole list: a menu
 * module between two buttons must not make a click on "Move up" look like it
 * did nothing. The moved entry takes its new neighbour's slot in the shared
 * order, so the popover list follows the rail rather than disagreeing with
 * it. At the ends, and for anything that is not on the rail, this is a no-op.
 */
export function moveRailModule(
  layout: readonly RailModule[],
  id: string,
  delta: -1 | 1,
): RailModule[] {
  const index = layout.findIndex((entry) => entry.id === id)
  if (index < 0 || layout[index].placement !== 'rail') return [...layout]
  let neighbour = index + delta
  while (neighbour >= 0 && neighbour < layout.length && layout[neighbour].placement !== 'rail') {
    neighbour += delta
  }
  if (neighbour < 0 || neighbour >= layout.length) return [...layout]
  const next = layout.map((entry) => ({ ...entry }))
  const [moved] = next.splice(index, 1)
  next.splice(neighbour, 0, moved)
  return next
}

/**
 * Move one module to an absolute position — what a drag-and-drop reorder
 * means. Unlike `moveRailModule`, this is not limited to the rail: the
 * customization dialog lists every module, and a person dragging a row up past
 * a hidden one expects it to land where they dropped it. An index past the end
 * appends; an unknown id is a no-op.
 */
export function moveRailModuleTo(
  layout: readonly RailModule[],
  id: string,
  index: number,
): RailModule[] {
  const from = layout.findIndex((entry) => entry.id === id)
  if (from < 0) return [...layout]
  const next = layout.map((entry) => ({ ...entry }))
  const [moved] = next.splice(from, 1)
  const target = Math.max(0, Math.min(index, next.length))
  next.splice(target, 0, moved)
  return next
}

/** The untouched arrangement against a catalogue: catalogue order, all in the
 *  Server list. */
export function defaultRailLayout(catalogue: readonly string[]): RailModule[] {
  return catalogue.map((id) => ({ id, placement: 'menu' as const }))
}

/** Has the person arranged anything? The Reset action is offered only when
 *  the answer is yes, so this is the one predicate that decides whether a
 *  stored arrangement is worth keeping at all. */
export function isCustomRailLayout(stored: readonly RailModule[]): boolean {
  return stored.length > 0
}
