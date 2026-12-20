// The terrain a pet walks on (nocx-q4qeh.1).
//
// nocx already draws the only landscape this feature needs: every frozen
// command block is a rectangle, and its TOP edge is a surface a small animal
// can stand on. This module turns those rectangles into ledges and nothing
// else — it never touches the DOM, so the rules below are testable without a
// browser, which is the whole reason it is a separate module (AD-8).
//
// Two rules are worth stating because both were learned the hard way in the
// mockup:
//
//   * A ledge needs HEAD CLEARANCE. The block's top edge is the floor, so the
//     animal's body occupies the space ABOVE it — which belongs to the
//     previous block, or to nothing at all when the edge is near the top of
//     the viewport. Without this rule the pet walks off the top of the screen
//     and the user never sees it again. And the space above holds the
//     previous block's last rows, so a ledge is only ground where the body
//     covers NOTHING DRAWN: `covered` carries the text already painted in
//     that space, and the usable span is the part of the ledge beside it
//     (nocx-2aa9o — the animal painted over an assistant block's
//     `N input · N output · N from cache` footer).
//   * A ledge needs WIDTH. A two-pixel sliver is a place to stand, not a
//     place to walk, and a pet that turns round every frame reads as broken.

/** A horizontal span, in viewport coordinates. */
export interface Span {
  readonly x0: number
  readonly x1: number
}

/** A rectangle in host coordinates that the pet may never paint over. */
export interface ObstacleRect {
  readonly left: number
  readonly right: number
  readonly top: number
  readonly bottom: number
}

/** Horizontal spans blocked by obstacles intersecting the vertical band. */
export function obstacleSpans(
  obstacles: readonly ObstacleRect[],
  band: { readonly top: number; readonly bottom: number },
): Span[] {
  const spans: Span[] = []
  for (const o of obstacles) {
    if (o.right <= o.left) continue
    if (o.bottom <= band.top || o.top >= band.bottom) continue
    spans.push({ x0: o.left, x1: o.right })
  }
  return spans
}

/** Split arbitrary obstacles into interior-disjoint rectangles clipped to the viewport.
 *  Merging overlaps prevents `evenodd` polygons from flipping a doubly-covered
 *  region back to visible. */
function disjointObstacles(
  obstacles: readonly ObstacleRect[],
  viewport: { readonly width: number; readonly height: number },
): ObstacleRect[] {
  if (viewport.width <= 0 || viewport.height <= 0 || obstacles.length === 0) return []
  const clamped: ObstacleRect[] = []
  const ys = new Set<number>()
  for (const o of obstacles) {
    const left = Math.max(0, o.left)
    const right = Math.min(viewport.width, o.right)
    const top = Math.max(0, o.top)
    const bottom = Math.min(viewport.height, o.bottom)
    if (right <= left || bottom <= top) continue
    clamped.push({ left, right, top, bottom })
    ys.add(top)
    ys.add(bottom)
  }
  if (clamped.length === 0) return []
  const sortedY = [...ys].sort((a, b) => a - b)
  const out: ObstacleRect[] = []
  for (let i = 0; i < sortedY.length - 1; i++) {
    const top = sortedY[i]
    const bottom = sortedY[i + 1]
    if (bottom <= top) continue
    const intervals: Span[] = []
    for (const o of clamped) {
      if (o.top <= top && o.bottom >= bottom) intervals.push({ x0: o.left, x1: o.right })
    }
    if (intervals.length === 0) continue
    intervals.sort((a, b) => a.x0 - b.x0)
    const merged: Span[] = [intervals[0]]
    for (let j = 1; j < intervals.length; j++) {
      const prev = merged[merged.length - 1]
      const cur = intervals[j]
      if (cur.x0 <= prev.x1) {
        merged[merged.length - 1] = {
          x0: prev.x0,
          x1: Math.max(prev.x1, cur.x1),
        }
      } else {
        merged.push(cur)
      }
    }
    for (const span of merged) {
      const prev = out[out.length - 1]
      if (
        prev !== undefined &&
        prev.bottom === top &&
        prev.left === span.x0 &&
        prev.right === span.x1
      ) {
        out[out.length - 1] = { ...prev, bottom }
      } else {
        out.push({ left: span.x0, right: span.x1, top, bottom })
      }
    }
  }
  return out
}

/** A CSS `clip-path` that keeps the viewport painted while punching out every
 *  visible obstacle rectangle so falling or jumping pets pass behind banners. */
export function obstacleClipPath(
  viewport: { readonly width: number; readonly height: number },
  obstacles: readonly ObstacleRect[],
): string {
  const holes = disjointObstacles(obstacles, viewport)
  if (holes.length === 0) return ''
  const w = viewport.width
  const h = viewport.height
  const points = ['0px 0px', `${w}px 0px`, `${w}px ${h}px`, `0px ${h}px`, '0px 0px']
  for (const r of holes) {
    points.push(
      `${r.left}px ${r.top}px`,
      `${r.left}px ${r.bottom}px`,
      `${r.right}px ${r.bottom}px`,
      `${r.right}px ${r.top}px`,
      `${r.left}px ${r.top}px`,
      '0px 0px',
    )
  }
  return `polygon(evenodd, ${points.join(', ')})`
}

/** A rectangle offered as possible ground, in viewport coordinates. */
export interface LedgeCandidate {
  /** Stable identity of the element this came from. The pet holds an id, not
   *  a rectangle: geometry changes on every scroll, identity does not. */
  readonly id: string
  readonly left: number
  readonly right: number
  /** The edge that can be stood on. */
  readonly top: number
  /** What is DRAWN in the space the body would occupy above `top`.
   *
   *  A ledge is not a place to stand where something is already painted: the
   *  animal is a sprite over a terminal, not a decoration the person may
   *  lose a line of output to. The caller measures this (it is the one that
   *  owns the DOM) and this module decides what it means, which is the same
   *  split every other rule here makes (AD-8). Absent means nothing is
   *  drawn there. */
  readonly covered?: readonly Span[]
}

/** A surface the pet may stand on, in viewport coordinates. */
export interface Ledge {
  readonly id: string
  readonly x0: number
  readonly x1: number
  readonly y: number
}

export interface TerrainOpts {
  /** How tall the animal is. Doubles as the clearance a ledge must have. */
  readonly petHeight: number
  /** The drawn body width, used to keep the animal inside the viewport. */
  readonly petWidth: number
  /** Narrower than this and there is nowhere to walk. */
  readonly minWidth: number
  /** The area the pet is confined to. */
  readonly viewport: { readonly width: number; readonly height: number }
  /** Kept back from each end so the pet does not stand on the rounded corner. */
  readonly inset: number
}

export const DEFAULT_TERRAIN: Omit<TerrainOpts, 'viewport'> = {
  petHeight: 34,
  petWidth: 0,
  minWidth: 56,
  inset: 8,
}

/** Whether a live ledge can still hold the animal in this viewport. */
export function isLedgeUsable(
  ledge: Ledge,
  petHeight: number,
  viewportHeight: number,
  minWidth = 0,
): boolean {
  return ledge.y >= petHeight && ledge.y <= viewportHeight && ledge.x1 - ledge.x0 >= minWidth
}

/**
 * Intersect a ledge's existing span with the pane interval that can show the
 * entire animal. A block or chip may still be narrower than the animal and
 * may be overhung; only the part at a pane edge is trimmed.
 */
export function constrainLedgeToViewport(
  ledge: Ledge,
  petWidth: number,
  viewportWidth: number,
): Ledge {
  const halfBody = Math.max(0, petWidth / 2)
  const minX = halfBody
  const maxX = Math.max(minX, viewportWidth - halfBody)
  const clamp = (x: number) => Math.min(maxX, Math.max(minX, x))
  const x0 = clamp(ledge.x0)
  const x1 = clamp(ledge.x1)
  return { ...ledge, x0: Math.min(x0, x1), x1: Math.max(x0, x1) }
}

/**
 * The widest span of a surface the animal can stand on without covering what
 * is drawn above it.
 *
 * The body is centred on the standing position and is `petWidth` wide, so a
 * drawn span at `x0..x1` pushes usable ground to the left of `x0` and to the
 * right of `x1` by half a body plus `clearance`. Of the spans left over, the
 * widest wins: one ledge per element keeps its identity stable across a
 * re-measure, and a walking animal has one place per block rather than two it
 * could teleport between. Null means every part of the surface is under
 * something drawn.
 */
export function clearSpan(
  surface: Ledge,
  covered: readonly Span[],
  clearance: number,
): Ledge | null {
  if (covered.length === 0) return surface
  const blocked = covered
    .map((s) => ({ x0: s.x0 - clearance, x1: s.x1 + clearance }))
    .filter((s) => s.x1 > surface.x0 && s.x0 < surface.x1)
    .sort((a, b) => a.x0 - b.x0)
  let best: Span | null = null
  let cursor = surface.x0
  const gaps: Span[] = []
  for (const span of blocked) {
    gaps.push({ x0: cursor, x1: Math.min(span.x0, surface.x1) })
    cursor = Math.max(cursor, span.x1)
    if (cursor >= surface.x1) break
  }
  if (cursor < surface.x1) gaps.push({ x0: cursor, x1: surface.x1 })
  for (const gap of gaps) {
    if (gap.x1 <= gap.x0) continue
    if (best === null || gap.x1 - gap.x0 > best.x1 - best.x0) best = gap
  }
  if (best === null) return null
  return { ...surface, x0: best.x0, x1: best.x1 }
}

/**
 * Turn candidate rectangles into the ledges a pet of this size can use.
 *
 * Returned top-to-bottom, so a caller picking "the ledge below y" can scan
 * forwards and stop at the first hit. Existing block and chip geometry is
 * inset by `inset`, intersected with the pane's body-safe interval, and
 * trimmed to the part the body can stand on without covering what is drawn
 * above it — the last of which is `clearSpan`'s rule, applied here so every
 * caller gets it whether or not it knows about the last sweep.
 */
export function deriveTerrain(candidates: readonly LedgeCandidate[], opts: TerrainOpts): Ledge[] {
  const out: Ledge[] = []
  for (const c of candidates) {
    const y = c.top
    const surface = {
      id: c.id,
      x0: c.left + opts.inset,
      x1: c.right - opts.inset,
      y,
    }
    const visible = constrainLedgeToViewport(surface, opts.petWidth, opts.viewport.width)
    // Off the top, or below the floor: not reachable at all.
    if (!isLedgeUsable(visible, opts.petHeight, opts.viewport.height)) continue
    // The part of the edge whose body space is clear, if any is. `opts.inset`
    // is the same gap the animal already keeps from the ends of a ledge, used
    // here as the gap it keeps from a drawn word.
    const clear = clearSpan(visible, c.covered ?? [], opts.petWidth / 2 + opts.inset)
    if (clear === null) continue
    if (!isLedgeUsable(clear, opts.petHeight, opts.viewport.height, opts.minWidth)) continue
    out.push(clear)
  }
  out.sort((a, b) => a.y - b.y)
  return out
}

/** The ledge with this id, or null once the block that produced it is gone. */
export function ledgeById(terrain: readonly Ledge[], id: string | null): Ledge | null {
  if (id === null) return null
  return terrain.find((l) => l.id === id) ?? null
}

/**
 * The first ledge a fall from `fromY` to `toY` at horizontal position `x`
 * would pass through.
 *
 * Swept, not sampled: asking "is the pet inside a ledge right now" misses
 * every ledge thinner than one frame of travel, and at 60fps a fast fall
 * crosses tens of pixels per frame. The pet would drop through the terminal.
 */
export function ledgeCrossed(
  terrain: readonly Ledge[],
  x: number,
  fromY: number,
  toY: number,
): Ledge | null {
  if (toY <= fromY) return null
  let best: Ledge | null = null
  for (const l of terrain) {
    if (l.y <= fromY || l.y > toY) continue
    if (x < l.x0 || x > l.x1) continue
    if (best === null || l.y < best.y) best = l
  }
  return best
}

/**
 * The nearest ledge ABOVE this spot that a jump of `reach` could land on.
 *
 * Needed because the animal could only ever go down. Stepping off an edge and
 * descending from the middle move it through the terrain beautifully and in
 * one direction only, so over a few minutes every pet ended on the floor and
 * stayed there — which is the state that looks most like a sticker.
 *
 * `clearance` keeps it from picking the shelf it is already standing under:
 * a target must be far enough above to be worth jumping to.
 */
export function ledgeAbove(
  terrain: readonly Ledge[],
  x: number,
  y: number,
  reach: number,
  clearance = 12,
): Ledge | null {
  let best: Ledge | null = null
  for (const l of terrain) {
    if (l.y > y - clearance) continue
    if (y - l.y > reach) continue
    if (x < l.x0 || x > l.x1) continue
    if (best === null || l.y > best.y) best = l
  }
  return best
}
