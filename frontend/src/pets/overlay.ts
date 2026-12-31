// The pet's one contact with the DOM (nocx-q4qeh.1).
//
// Everything about WHAT the pet does lives in `pet.ts` and `terrain.ts`,
// which know nothing about elements. This module does three things and
// nothing else: it reads geometry, it runs the clock, and it paints.
//
// Geometry is read into a SNAPSHOT, refreshed only when something says the
// layout moved — a resize, a scroll, a block arriving or leaving. Asking the
// DOM for rectangles inside the animation frame is the obvious shortcut and
// it turns every scroll of the terminal into a layout-thrashing benchmark:
// each getBoundingClientRect forces the style and layout the scroll just
// invalidated, sixty times a second, for as long as the pet exists.
//
// Painting is one sprite inside a world transform, not one element per
// frame — the sprite never enters the document as new nodes. Keeping placement
// outside expression is what lets compression leave the feet on the ledge.

import {
  attend,
  DEFAULT_TUNING,
  humanActivity,
  newPet,
  react,
  FLOOR_ID,
  onFloor,
  step,
  type Author,
  type Outcome,
  type Pet,
  type PetTiming,
  type PetTuning,
} from './pet'
import {
  CAT_PACK,
  airFrame,
  clipFor,
  loadPack,
  packBase,
  type ImageSource,
  type LoadedPack,
  type PetPack,
} from './pack'
import {
  DEFAULT_TERRAIN,
  clearSpan,
  constrainLedgeToViewport,
  deriveTerrain,
  isLedgeUsable,
  obstacleClipPath,
  obstacleSpans,
  type Ledge,
  type LedgeCandidate,
  type ObstacleRect,
  type Span,
} from './terrain'
import { onPetsSettingsChanged, petHeight, petPack, petsEnabled } from './setting'

/** One kind of ground: what to find, and which of its edges can be stood on. */
export interface LedgeSource {
  readonly selector: string
  /** `top` for something you stand ON, `bottom` for something you stand
   *  UNDER the near side of — the tab strip's underside is a shelf. */
  readonly edge: 'top' | 'bottom'
}

/** What counts as ground, by default.
 *
 *  Not only the command block's own top edge. The chips a block wears — the
 *  directory, the duration, the exit badge — are painted, raised and about
 *  sixty pixels wide, which is what the old screenmates actually treated as
 *  terrain: a Neko walked title bars and window edges, not the desktop. A cat
 *  standing on the `ok` badge of the command it just watched finish is the
 *  whole idea of the feature in one frame.
 *
 *  The tab strip is here because the animal belongs to the WINDOW: its
 *  underside is the one shelf that does not move when you change tabs, which
 *  is exactly where a screenmate should be able to sit and wait.
 *
 *  Blocks are taken from the ACTIVE pane only. A pet standing on a block in a
 *  pane you cannot see would be a pet you cannot see.
 */
/** The full terrain sweep reads every block and chip of the active pane that
 *  is on the screen (`_near`), and it is still rate-limited. Between sweeps
 *  the animal follows the ledge it is standing on, one rectangle per frame. */

const SWEEP_INTERVAL_MS = 100

/** The contact shadow appears only shortly before a ledge landing. */
const SHADOW_WINDOW = 0.2

export const DEFAULT_LEDGES: readonly LedgeSource[] = [
  { selector: '.tabbar', edge: 'bottom' },
  { selector: '.pane.active .cmd-block', edge: 'top' },
  // The meta a block wears (spec 2026-09-14 §5.5): the header's right-hand
  // status group stayed a Meta, so this ledge stays. The composer is not a
  // ledge either way: the animal does not stand where the caret is.
  { selector: '.pane.active .cmd-block .ui-meta', edge: 'top' },
  // The where-line moved from Meta to PromptContext (spec 2026-09-15 §2),
  // and its ledge follows it — the prompt line is still terrain the same
  // way the old where-meta was.
  { selector: '.pane.active .cmd-block .ui-prompt-context', edge: 'top' },
]

const ACTIVE_PANE_SELECTOR = '.pane.active'
const BANNER_SELECTORS = [
  '.ui-status-card',
  '.nocx-unreconciled-notice',
  '.nocx-integration-notice',
  '.nocx-publish-notice',
  '.nocx-pane-error',
  '.nocx-tool-surface-notice',
] as const
const BANNER_ELEMENT_SELECTOR = BANNER_SELECTORS.join(', ')
const PANE_BANNER_SELECTOR = BANNER_SELECTORS.map((s) => `${ACTIVE_PANE_SELECTOR} ${s}`).join(', ')

function wasActivePane(oldValue: string | null): boolean {
  if (oldValue === null) return false
  const classes = oldValue.split(/\s+/)
  return classes.includes('pane') && classes.includes('active')
}

export function timingFrom(pack: PetPack, loaded: LoadedPack | null = null): PetTiming {
  const clipTiming = (name: string) => {
    const definition = pack.clips[name]
    const takes = loaded?.clips[name]?.takes ?? definition.takes
    // Unequal takes share the longest duration; a shorter sheet remains on
    // its final frame instead of ending the behaviour early.
    const frames = Math.max(...takes.map((take) => take.frames))
    return {
      mode: definition.mode,
      duration: frames / pack.fps,
      pause: definition.pause ?? 0,
    }
  }
  // Built mutable and handed over as readonly. `PetTiming` is readonly
  // because the state machine must not be able to edit its own rules; the
  // one place allowed to write these tables is the one assembling them.
  const locomotion: Record<string, ReturnType<typeof clipTiming>> = {}
  for (const [key, clip] of Object.entries(pack.locomotion)) locomotion[key] = clipTiming(clip)
  const activity: Record<string, ReturnType<typeof clipTiming>> = {}
  for (const [key, clip] of Object.entries(pack.activity)) activity[key] = clipTiming(clip)
  // Before the image arrives, use the cell as a temporary body width. The
  // loaded trim replaces it so the actual drawing owns the source-pixel scale.
  const bodyWidth = loaded === null ? pack.cell : loaded.trim.x1 - loaded.trim.x0
  const strides = {
    walk: bodyWidth * pack.strideBodies.walk,
    run: bodyWidth * pack.strideBodies.run,
  }
  return {
    fps: pack.fps,
    locomotion: locomotion as PetTiming['locomotion'],
    activity: activity as PetTiming['activity'],
    strides,
  }
}

/** A rectangle in viewport coordinates. */
interface Box {
  readonly left: number
  readonly right: number
  readonly top: number
  readonly bottom: number
}

const UNBOUNDED: Box = {
  left: -Infinity,
  right: Infinity,
  top: -Infinity,
  bottom: Infinity,
}

/** The box a text node is actually painted inside: the intersection of every
 *  ancestor that clips its overflow.
 *
 *  A row can be clipped by the box that holds it — a Meta in a narrow panel
 *  ends at x 153 while the glyph run its `Range` reports reaches x 246. That
 *  part is not on the screen, so it is not something the animal can cover, and
 *  leaving it in the account pushes the animal off ground a person can see
 *  (nocx-2aa9o review). Memoised per element for the call: a sweep measures a
 *  handful of rows, each climbing the same few ancestors. */
function clipChain(el: Element | null, cache: Map<Element, Box>): Box {
  if (el === null) return UNBOUNDED
  const known = cache.get(el)
  if (known !== undefined) return known
  const outer = clipChain(el.parentElement, cache)
  const style = getComputedStyle(el)
  let box = outer
  if (style.overflowX !== 'visible' || style.overflowY !== 'visible') {
    const r = el.getBoundingClientRect()
    box = {
      left: style.overflowX === 'visible' ? outer.left : Math.max(outer.left, r.left),
      right: style.overflowX === 'visible' ? outer.right : Math.min(outer.right, r.right),
      top: style.overflowY === 'visible' ? outer.top : Math.max(outer.top, r.top),
      bottom: style.overflowY === 'visible' ? outer.bottom : Math.min(outer.bottom, r.bottom),
    }
  }
  cache.set(el, box)
  return box
}

/** One measurement in flight: the band the animal's body would occupy above a
 *  ledge, the host origin every rectangle is expressed against, the spans
 *  found so far, and the clip boxes already worked out for this pass.
 *
 *  The band answers exactly one question: may the animal stand here without
 *  painting over a word? Only TEXT counts. A rule, a tint or a block's own
 *  padding is furniture the animal may stand on, and the empty half of a
 *  block's edge is precisely where it belongs.
 *
 *  Measured by RANGE, not by element boxes: a block's rows are `display: block`
 *  and span the full width, so their rectangles say "covered" all the way
 *  across a pane whose last line is four characters long — and a rule written
 *  on those boxes would take the entire transcript away from the animal
 *  (nocx-2aa9o). */
interface InkScan {
  readonly band: { readonly top: number; readonly bottom: number }
  readonly origin: { readonly x: number; readonly y: number }
  readonly spans: Span[]
  readonly clips: Map<Element, Box>
}

function measureText(node: Text, scan: InkScan): void {
  if ((node.textContent ?? '').trim() === '') return
  const parent = node.parentElement
  if (parent === null || isInvisible(parent)) return
  const clip = clipChain(parent, scan.clips)
  const range = document.createRange()
  range.selectNodeContents(node)
  for (const r of range.getClientRects()) {
    if (r.width === 0 || r.height === 0) continue
    const left = Math.max(r.left, clip.left)
    const right = Math.min(r.right, clip.right)
    const top = Math.max(r.top, clip.top)
    const bottom = Math.min(r.bottom, clip.bottom)
    if (right <= left || bottom <= top) continue
    if (bottom - scan.origin.y <= scan.band.top) continue
    if (top - scan.origin.y >= scan.band.bottom) continue
    scan.spans.push({ x0: left - scan.origin.x, x1: right - scan.origin.x })
  }
}

function isInvisible(el: Element): boolean {
  const { visibility } = getComputedStyle(el)
  return visibility === 'hidden' || visibility === 'collapse'
}

function intersectsBand(rect: DOMRect, scan: InkScan): boolean {
  return (
    rect.width > 0 &&
    rect.height > 0 &&
    rect.bottom - scan.origin.y > scan.band.top &&
    rect.top - scan.origin.y < scan.band.bottom
  )
}

// The scrollback controller inserts elements into a vertical flow stack.
// The cell metric probe is absolute, and the unused live history box can be
// display:none. Neither participates in the ordering of the visible entries.
function flowBox(el: Element): DOMRect | null {
  if (el.classList.contains('cell-metric-probe')) return null
  const rect = el.getBoundingClientRect()
  return rect.width > 0 && rect.height > 0 ? rect : null
}

function inkInStack(stack: Element, scan: InkScan): void {
  if (stack.matches('.inner-fullscreen-mode:not(.inner-unstructured)')) {
    // This layout hides the frozen blocks and exposes the running view.
    for (const row of stack.querySelectorAll(
      ':scope > .terminal-live-container, :scope > .cmd-header[data-variant="running"]',
    )) {
      if (intersectsBand(row.getBoundingClientRect(), scan)) inkInRows(row, scan)
    }
    return
  }

  const rows = stack.children
  let lo = 0
  let hi = rows.length
  const bandTop = scan.band.top + scan.origin.y
  const bandBottom = scan.band.bottom + scan.origin.y
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    let probe = mid
    let rect = flowBox(rows[probe])
    while (rect === null && ++probe < hi) rect = flowBox(rows[probe])
    if (rect === null || rect.bottom > bandTop) hi = mid
    else lo = probe + 1
  }
  for (let i = lo; i < rows.length; i++) {
    const rect = flowBox(rows[i])
    if (rect === null) continue
    if (rect.top >= bandBottom) break
    inkInRows(rows[i], scan)
  }
}

function inkInRows(el: Element, scan: InkScan): void {
  if (el.matches('.pane:not(.active)')) return
  // Only the transcript stack has both a large child list and a guaranteed
  // vertical order. Its direct children are elements created by the renderer.
  if (el.classList.contains('scrollback-inner')) {
    inkInStack(el, scan)
    return
  }
  for (const node of el.childNodes) {
    if (node.nodeType === Node.TEXT_NODE) measureText(node as Text, scan)
    if (node instanceof Element && intersectsBand(node.getBoundingClientRect(), scan)) {
      inkInRows(node, scan)
    }
  }
}

/** Walk through the content before a ledge, up to the active pane boundary.
 *  Within the scrollback stack, preceding entries above the band can be
 *  skipped together. Siblings elsewhere may be positioned independently. */
function inkAbove(el: Element, band: InkScan['band'], origin: InkScan['origin']): Span[] {
  const scan: InkScan = { band, origin, spans: [], clips: new Map() }
  const pane = el.closest(ACTIVE_PANE_SELECTOR)
  for (let node: Element | null = el; node !== null && node !== pane; node = node.parentElement) {
    const inStack = node.parentElement?.classList.contains('scrollback-inner') ?? false
    for (let sib = node.previousElementSibling; sib !== null; sib = sib.previousElementSibling) {
      const rect = inStack ? flowBox(sib) : sib.getBoundingClientRect()
      if (rect === null) continue
      if (inStack && rect.bottom - origin.y <= band.top) break
      if (intersectsBand(rect, scan)) inkInRows(sib, scan)
    }
  }
  return scan.spans
}

/** What `el` drew inside the band, such as the tab strip above its shelf. */
function inkInside(el: Element, band: InkScan['band'], origin: InkScan['origin']): Span[] {
  const scan: InkScan = { band, origin, spans: [], clips: new Map() }
  inkInRows(el, scan)
  return scan.spans
}

export interface PetOverlayOpts {
  /** The element the pet is drawn over. Must be a positioned ancestor of
   *  nothing in particular — the layer is appended to it and sized to it. */
  readonly host: HTMLElement
  /** Where the command blocks live. Their top edges are the terrain. */
  readonly blocks: HTMLElement
  /** Directory the pack's files sit in, trailing slash included. */
  readonly base?: string
  readonly pack?: PetPack
  readonly tuning?: PetTuning
  /** Injected in tests. Defaults to the browser's. */
  readonly raf?: (cb: (t: number) => void) => number
  readonly caf?: (h: number) => void
  readonly rng?: () => number
  /** Injected in tests; defaults to the browser's decoder. */
  readonly imageSource?: ImageSource
  /** What counts as ground. Defaults to DEFAULT_LEDGES; the settings preview
   *  passes its own so the mock scrollback is walkable without borrowing the
   *  real scrollback's classes and its stylesheet with them. */
  readonly ledges?: readonly LedgeSource[]
  /** Injected in tests. Defaults to the declared settings module. */
  readonly settings?: {
    enabled(): boolean
    height(): number
    /** Which pack directory to load, as a base path with a trailing slash. */
    base(): string
    onChange(cb: () => void): () => void
  }
}

/**
 * A pet living over one pane.
 *
 * Construction is synchronous and painting starts only once the pack has
 * loaded; a pack that fails to load leaves the terminal exactly as it was,
 * because a decoration must never be able to break the thing it decorates.
 */
export class PetOverlay {
  private readonly _host: HTMLElement
  private readonly _blocks: HTMLElement
  private readonly _layer: HTMLElement
  private readonly _world: HTMLElement
  private readonly _shadow: HTMLElement
  private readonly _sprite: HTMLElement
  private readonly _raf: (cb: (t: number) => void) => number
  private readonly _caf: (h: number) => void
  private readonly _rng: () => number
  private readonly _tuning: PetTuning
  private _timing: PetTiming

  private _loaded: LoadedPack | null = null
  private _loadedBase = ''
  /** Which load is the current one. Clicking through six colours starts six
   *  fetches, and only the last one may land. */
  private _loadToken = 0
  private _pet: Pet
  private _terrain: Ledge[] = []
  private _floor: Ledge | null = null
  private _clip = ''
  private _doing = ''
  private _behaviorGeneration = 0
  private _paintedGeneration = -1
  /** Which drawing of the current behaviour is playing. */
  private _take = 0
  private _paintedCycle = -1
  private _last = 0
  private _handle: number | null = null
  /** Pointer position and buttons in host coordinates, or null while it is
   *  elsewhere. Written from a passive listener and read once per frame —
   *  never measured, so it costs no layout. Whether text is being SELECTED
   *  cannot be carried here, because it is not a property of the event; it is
   *  read once per frame beside this, which is the same bargain. */
  private _pointer: { x: number; y: number; buttons: number } | null = null
  private _typingTarget: Element | null = null
  private _typingUntil = 0
  /** The drawn width of the animal, from the pack's trim. Kept because the
   *  flee test needs the box and only the painter knows it. */
  private _width = 0
  private _scale = 1
  private _nextLedgeId = 0
  private _lastSweep = -1e9
  private _hostLeft = 0
  private _hostTop = 0
  /** The element the animal is standing on, so its rectangle can be refreshed
   *  on its own each frame. One getBoundingClientRect is nothing; sweeping
   *  every block and chip of a long scrollback sixty times a second is the
   *  layout thrash this module is arranged to avoid. */
  private _standingOn: {
    id: string
    el: HTMLElement
    source: LedgeSource
    /** What is drawn in the body space above this edge, from the last sweep. */
    covered: readonly Span[]
    /** Whether the underfoot ink must be re-read on the next `_follow()` frame. */
    coveredStale: boolean
  } | null = null
  private _stale = true
  private _obstacles: ObstacleRect[] = []
  private _obstaclesStale = true
  /** Tracked active-pane banners, kept in sync by MutationObserver so follow
   *  frames measure only known candidates instead of rescanning the tree. */
  private _obstacleCandidates: Set<Element> | null = null
  private _resizeObserver: ResizeObserver | null = null
  private _clipPath = ''
  private _viewport = { width: 0, height: 0 }
  private _disposed = false
  private _running = false
  /** Whether an animal is currently living in this layer. Distinct from
   *  `_running`: the loop can be restarted around a pet that never left. */
  private _alive = false
  private _height = 0
  private readonly _observers: { disconnect(): void }[] = []
  private readonly _settings: NonNullable<PetOverlayOpts['settings']>
  private readonly _opts: PetOverlayOpts

  constructor(opts: PetOverlayOpts) {
    this._host = opts.host
    this._blocks = opts.blocks
    this._raf = opts.raf ?? ((cb) => requestAnimationFrame(cb))
    this._caf = opts.caf ?? ((h) => cancelAnimationFrame(h))
    this._rng = opts.rng ?? Math.random
    this._tuning = opts.tuning ?? DEFAULT_TUNING

    this._layer = document.createElement('div')
    this._layer.className = 'pet-layer'
    this._world = document.createElement('div')
    this._world.className = 'pet-world'
    this._shadow = document.createElement('div')
    this._shadow.className = 'pet-shadow'
    this._sprite = document.createElement('div')
    this._sprite.className = 'pet-sprite'
    this._world.appendChild(this._shadow)
    this._world.appendChild(this._sprite)
    this._layer.appendChild(this._world)

    this._pet = newPet(0, 0)
    this._opts = opts
    this._timing = timingFrom(opts.pack ?? CAT_PACK)
    this._settings = opts.settings ?? {
      enabled: petsEnabled,
      height: petHeight,
      base: () => packBase(petPack()),
      onChange: onPetsSettingsChanged,
    }
    this._height = this._settings.height()
    this._observers.push({ disconnect: this._settings.onChange(() => this._sync()) })
    this._sync()
  }

  /** Bring the layer into line with the setting.
   *
   *  Switched off, the pack is never fetched: a decoration somebody declined
   *  should cost them no bytes, and "loaded but hidden" is how a disabled
   *  feature quietly keeps running. */
  private _sync(): void {
    if (this._disposed) return
    this._height = this._settings.height()
    if (!this._settings.enabled()) {
      this._stop()
      return
    }
    const base = this._opts.base ?? this._settings.base()
    const sameArt = this._loaded !== null && this._loadedBase === base
    if (this._running && sameArt) {
      // Only the size changed. The ledges were filtered against the old
      // height, so they have to be derived again before the next frame.
      this.invalidate()
      return
    }
    this._running = true
    if (this._layer.parentNode === null) this._host.appendChild(this._layer)
    if (sameArt) {
      this._begin()
      return
    }
    // A different animal: fetch it, and swap only once it is in hand. A
    // colour that fails to load must not cost the person the pet they had.
    const token = ++this._loadToken
    void loadPack(this._opts.pack ?? CAT_PACK, base, this._opts.imageSource)
      .then((loaded) => {
        if (this._disposed || !this._running || token !== this._loadToken) return
        this._loaded = loaded
        this._loadedBase = base
        this._timing = timingFrom(loaded.pack, loaded)
        this._clip = ''
        this._begin()
      })
      .catch(() => {
        if (token !== this._loadToken) return
        // A missing sprite is not worth a broken terminal — but if an animal
        // is already on screen, keep it rather than taking it away.
        if (this._loaded === null) this._stop()
      })
  }

  private _begin(): void {
    this._watch()
    this._updateMetrics()
    this._measure()
    // A pet already living here KEEPS living. Minting one unconditionally is
    // what made dragging the size slider rain cats: every value the drag
    // passed through arrived as a settings change, and each one dropped a
    // fresh animal in from above while the last was still walking. An
    // arrival is for the first one and for a pet that was switched off and
    // back on — not for a property of the one already on screen.
    if (!this._alive) {
      // Dropped in from above the first ledge, so the arrival is a fall
      // rather than a pop: the pet is seen to take its place.
      //
      // What it has already been TOLD survives the mint. Sprites are fetched
      // asynchronously and the terminal does not wait for them, so a command
      // that starts while the pack is still loading reaches a pet that is
      // about to be replaced — and the animal arrived knowing nothing about
      // the build it was supposed to be watching.
      const heard = this._pet
      const floor = this._floor
      const x = floor === null ? this._viewport.width / 2 : (floor.x0 + floor.x1) / 2
      this._pet = {
        ...newPet(x, -this._height),
        mood: heard.mood,
        moodHold: heard.moodHold,
        attending: heard.attending,
        answered: heard.answered,
        owed: heard.owed,
      }
      this._alive = true
    }
    this._last = 0
    this._start()
  }

  private _stop(): void {
    this._running = false
    this._alive = false
    this._typingTarget = null
    if (this._handle !== null) this._caf(this._handle)
    this._handle = null
    this._layer.remove()
  }

  /** What the pet is playing right now. The one window a test needs: it is
   *  what a person actually sees. */
  get playing(): string {
    return this._clip
  }

  /** A command started: the animal settles down to watch it. */
  attendTo(author: Author): void {
    if (this._disposed) return
    const reactionInProgress = this._pet.reacting && this._pet.hold > 0
    this._pet = attend(this._pet, author, this._timing, this._tuning)
    if (!reactionInProgress) this._behaviorGeneration++
  }

  /** Feed the raw human activity signal into the pure pet state machine. */
  onUserActivity(): void {
    if (this._disposed) return
    const waking = this._pet.humanAway && this._pet.locomotion !== 'fall'
    this._pet = humanActivity(this._pet, this._timing)
    if (waking) this._behaviorGeneration++
  }

  /** A command finished. */
  reactTo(outcome: Outcome, author: Author = 'shell'): void {
    if (this._disposed) return
    this._behaviorGeneration++
    this._pet = react(this._pet, outcome, author, this._timing, this._tuning)
  }

  /** The layout moved; re-read it before the next frame. */
  invalidate(): void {
    this._stale = true
    this._obstaclesStale = true
    if (this._standingOn !== null) this._standingOn.coveredStale = true
  }

  dispose(): void {
    if (this._disposed) return
    this._disposed = true
    this._stop()
    for (const o of this._observers) o.disconnect()
    this._observers.length = 0
    this._nearWatched.clear()
    this._near?.clear()
    this._obstacleCandidates?.clear()
    this._obstacleCandidates = null
    this._resizeObserver = null
  }

  // ── geometry ─────────────────────────────────────────────────────────────

  private _watched = false

  /** The ledge elements on (or about to come on) the screen, kept by an
   *  IntersectionObserver — or null where there is none (jsdom), and then a
   *  sweep reads every match as it always did (nocx-2v80t.3.35).
   *
   *  A sweep used to read the rectangle of EVERY block and chip under the
   *  host: three selector scans and three rectangles per block, every 100 ms
   *  while anything scrolled or printed. Only a ledge on the screen can be
   *  stood on (`deriveTerrain` drops the rest), so on a transcript of 500
   *  blocks that was 1,500 rectangles to keep perhaps five — measured in
   *  WebKit, 34 ms per sweep, a dropped frame every sixth frame of a scroll,
   *  and a cost every new block made larger. The browser already tracks which
   *  elements are on the screen, off the main thread's critical path; the
   *  sweep asks it instead of measuring the whole transcript to find out. */
  private _near: Set<Element> | null = null
  private _nearWatch: IntersectionObserver | null = null
  /** Every element the near-watch observes, so a removed one is let go. */
  private readonly _nearWatched = new Set<Element>()

  private _watch(): void {
    if (this._watched) return
    this._watched = true
    const mark = () => this.invalidate()
    if (typeof ResizeObserver !== 'undefined') {
      const ro = new ResizeObserver(mark)
      ro.observe(this._host)
      this._resizeObserver = ro
      this._observers.push(ro)
    }
    if (typeof IntersectionObserver !== 'undefined') {
      const near = new Set<Element>()
      const io = new IntersectionObserver((entries) => {
        for (const entry of entries) {
          if (entry.isIntersecting) near.add(entry.target)
          else near.delete(entry.target)
        }
        this.invalidate()
      })
      this._near = near
      this._nearWatch = io
      this._observers.push(io)
      this._discover(this._blocks)
    }
    if (typeof MutationObserver !== 'undefined') {
      this._obstacleCandidates = new Set()
      this._discoverObstacles(this._blocks)
      const mo = new MutationObserver((records) => {
        this._rediscover(records)
        this._rediscoverObstacles(records)
        // Keep tracking removals even in a background pane. Its descendants
        // cannot change the default terrain until the pane itself is shown.
        // Pane transitions, shared chrome and custom ledges still invalidate.
        if (
          !this._opts.ledges &&
          records.every(({ target, type }) => {
            const el = target instanceof Element ? target : target.parentElement
            if (!el) return false
            const pane = el.closest('.pane')
            if (!pane || (type === 'attributes' && target === pane)) return false
            return !pane.matches(ACTIVE_PANE_SELECTOR)
          })
        )
          return
        mark()
      })
      // `class` as well as childList and characterData: which pane is active is
      // a CLASS, so without it switching tabs left the animal walking on the
      // geometry of a pane nobody can see; streaming answer lines and live
      // Meta updates mutate existing Text nodes in place, whose ink narrows
      // usable ground even while the scroll position stands still. The
      // attribute filter is what keeps this affordable — the editor rewrites
      // other attributes on every keystroke. `attributeOldValue` lets banner
      // discovery spot pane activation edges without rescanning active panes
      // on unrelated class toggles.
      mo.observe(this._blocks, {
        childList: true,
        subtree: true,
        characterData: true,
        attributes: true,
        attributeFilter: ['class'],
        attributeOldValue: true,
      })
      this._observers.push(mo)
    }
    const fonts = document.fonts
    if (fonts !== undefined && typeof fonts.addEventListener === 'function') {
      fonts.addEventListener('loadingdone', mark)
      this._observers.push({
        disconnect: () => fonts.removeEventListener('loadingdone', mark),
      })
    }
    // On the DOCUMENT, in the capture phase. A scroll event does not bubble,
    // and the animal lives over the whole window rather than inside the
    // scroller it is watching, so a listener on its own host heard nothing:
    // every ordinary scroll of the scrollback left the terrain snapshot
    // describing where the blocks USED to be.
    document.addEventListener('scroll', mark, { capture: true, passive: true })
    this._observers.push({
      disconnect: () => document.removeEventListener('scroll', mark, { capture: true }),
    })

    // The pointer, so the animal can get out of its way. Listened for on the
    // HOST rather than the layer: the layer takes no pointer events at all
    // (that is what makes the pet unclickable), so it would never hear one.
    // The position is stored raw and converted per frame against the host
    // rect the terrain snapshot already holds — no measuring on the event.
    const onMove = (e: Event) => {
      const ev = e as PointerEvent
      // Against the rect the terrain snapshot already holds, NOT a fresh
      // measurement: pointermove fires faster than frames do, and a
      // getBoundingClientRect on each one is the layout thrash this whole
      // module is arranged to avoid. Resize and scroll both invalidate the
      // snapshot, so the rect is never stale for longer than a frame.
      this._pointer = {
        x: ev.clientX - this._hostLeft,
        y: ev.clientY - this._hostTop,
        buttons: ev.buttons,
      }
    }
    const onLeave = () => {
      this._pointer = null
    }
    this._host.addEventListener('pointermove', onMove, { passive: true })
    this._host.addEventListener('pointerleave', onLeave, { passive: true })
    // Listen for insertions, not keys: navigation and shortcuts aren't text,
    // and an IME can insert text without a printable keydown.
    const onInput = (e: Event) => {
      if (!this._running || !(e instanceof InputEvent) || !e.inputType.startsWith('insert')) return
      const target = e.target
      if (!(target instanceof Element) || !target.matches('.cm-content, .ui-terminal-input')) return
      this._typingTarget = target
      this._typingUntil = performance.now() + 750
    }
    this._host.addEventListener('input', onInput, { capture: true, passive: true })
    this._observers.push({
      disconnect: () => {
        this._host.removeEventListener('pointermove', onMove)
        this._host.removeEventListener('pointerleave', onLeave)
        this._host.removeEventListener('input', onInput, true)
      },
    })
  }

  /** Start watching every ledge at or under `root`. Cost is the size of
   *  `root`: a new block's own subtree, or a pane whose class changed. */
  private _discover(root: Element): void {
    const io = this._nearWatch
    if (!io) return
    const watch = (el: Element): void => {
      if (this._nearWatched.has(el)) return
      this._nearWatched.add(el)
      io.observe(el)
    }
    for (const source of this._opts.ledges ?? DEFAULT_LEDGES) {
      if (root.matches(source.selector)) watch(root)
      for (const el of root.querySelectorAll(source.selector)) watch(el)
    }
  }

  /** Follow the DOM's changes into the near-watch: what arrived is watched,
   *  what left is let go, and an element whose class changed — a pane
   *  becoming the active one — is searched again, since a selector that did
   *  not match it before may now. */
  private _rediscover(records: readonly MutationRecord[]): void {
    const io = this._nearWatch
    if (!io) return
    let removed = false
    for (const record of records) {
      if (record.type === 'characterData') continue
      if (record.type === 'attributes') {
        if (record.target instanceof Element) this._discover(record.target)
        continue
      }
      for (const node of record.addedNodes) {
        if (node instanceof Element) this._discover(node)
      }
      if (record.removedNodes.length > 0) removed = true
    }
    if (!removed) return
    for (const el of this._nearWatched) {
      if (el.isConnected) continue
      io.unobserve(el)
      this._nearWatched.delete(el)
      this._near?.delete(el)
    }
  }

  /** The elements a sweep reads for one ledge source: the near ones that
   *  still match it, or every match where nothing tracks nearness. */
  private _ledgesOf(source: LedgeSource): Iterable<HTMLElement> {
    const near = this._near
    if (near === null) return this._blocks.querySelectorAll<HTMLElement>(source.selector)
    const out: HTMLElement[] = []
    for (const el of near) {
      if (el instanceof HTMLElement && el.matches(source.selector)) out.push(el)
    }
    return out
  }

  private _trackObstacle(el: Element): void {
    const candidates = this._obstacleCandidates
    if (!candidates || candidates.has(el)) return
    candidates.add(el)
    this._resizeObserver?.observe(el)
  }

  private _untrackObstacle(el: Element): void {
    const candidates = this._obstacleCandidates
    if (!candidates || !candidates.delete(el)) return
    this._resizeObserver?.unobserve(el)
  }

  private _discoverObstacles(root: Element): void {
    if (!this._obstacleCandidates) return
    if (root.matches(PANE_BANNER_SELECTOR)) this._trackObstacle(root)
    if (root.closest(ACTIVE_PANE_SELECTOR) !== null) {
      for (const el of root.querySelectorAll(BANNER_ELEMENT_SELECTOR)) {
        this._trackObstacle(el)
      }
      return
    }
    const pane = root.closest('.pane')
    if (pane !== null && !pane.matches(ACTIVE_PANE_SELECTOR)) return
    for (const el of root.querySelectorAll(PANE_BANNER_SELECTOR)) {
      this._trackObstacle(el)
    }
  }

  private _rediscoverObstacles(records: readonly MutationRecord[]): void {
    const candidates = this._obstacleCandidates
    if (!candidates) return
    let prune = false
    for (const record of records) {
      if (record.type === 'characterData') continue
      if (record.type === 'attributes') {
        if (!(record.target instanceof Element)) continue
        const target = record.target
        if (target.matches(ACTIVE_PANE_SELECTOR)) {
          if (!wasActivePane(record.oldValue)) this._discoverObstacles(target)
        } else if (wasActivePane(record.oldValue)) {
          prune = true
        } else {
          if (target.matches(PANE_BANNER_SELECTOR)) this._trackObstacle(target)
          else if (candidates.has(target)) this._untrackObstacle(target)
        }
        continue
      }
      for (const node of record.addedNodes) {
        if (node instanceof Element) this._discoverObstacles(node)
      }
      if (record.removedNodes.length > 0) prune = true
    }
    if (!prune || candidates.size === 0) return
    for (const el of candidates) {
      if (!el.isConnected || !el.matches(PANE_BANNER_SELECTOR)) {
        this._untrackObstacle(el)
      }
    }
  }

  private _refreshObstacles(
    hostLeft = this._hostLeft,
    hostTop = this._hostTop,
    viewport = this._viewport,
  ): void {
    const obstacles: ObstacleRect[] = []
    const collect = (el: Element): void => {
      if (!(el instanceof HTMLElement)) return
      if (el.closest('[hidden]') !== null || isInvisible(el)) return
      const r = el.getBoundingClientRect()
      if (r.width <= 0 || r.height <= 0) return
      obstacles.push({
        left: r.left - hostLeft,
        right: r.right - hostLeft,
        top: r.top - hostTop,
        bottom: r.bottom - hostTop,
      })
    }
    if (this._obstacleCandidates !== null) {
      for (const el of this._obstacleCandidates) collect(el)
    } else {
      if (this._blocks.matches(PANE_BANNER_SELECTOR)) collect(this._blocks)
      for (const el of this._blocks.querySelectorAll(PANE_BANNER_SELECTOR)) collect(el)
    }
    this._obstacles = obstacles
    this._obstaclesStale = false
    const clipPath = obstacleClipPath(viewport, obstacles)
    if (this._clipPath !== clipPath) {
      this._clipPath = clipPath
      this._layer.style.clipPath = clipPath
    }
  }

  private _measure(): void {
    const host = this._host.getBoundingClientRect()
    this._hostLeft = host.left
    this._hostTop = host.top
    const viewport = { width: host.width, height: host.height }
    this._viewport = viewport
    this._refreshObstacles(host.left, host.top, viewport)
    const candidates: LedgeCandidate[] = []
    /** The shelf the animal may fall back to when the sill has no room: the
     *  tab strip, whose own usable span the sweep works out below. */
    let stripId: string | null = null
    this._standingOn = null
    for (const source of this._opts.ledges ?? DEFAULT_LEDGES) {
      for (const el of this._ledgesOf(source)) {
        const r = el.getBoundingClientRect()
        if ((r.width === 0 && r.height === 0) || isInvisible(el)) continue
        // Minted here rather than read off the element: the pet needs an
        // identity that is stable across a re-measure and unique within the
        // window, and neither blocks nor tabs carry one.
        // The counter lives on the overlay, not on the measurement. Reset
        // per sweep it did not advance for elements that were already
        // marked — `??=` skips its right-hand side — so the next new block
        // was handed an id another element already held, and the pet
        // teleported onto it instead of falling. An identity that is reused
        // is worse than no identity at all.
        const id = `l:${(el.dataset.petLedge ??= String(++this._nextLedgeId))}`
        const edge = (source.edge === 'top' ? r.top : r.bottom) - host.top
        const candidate: LedgeCandidate = {
          id,
          left: r.left - host.left,
          right: r.right - host.left,
          top: edge,
          // The body occupies the space ABOVE the edge; a ledge is stood
          // UNDER by the tab strip, whose own rows are then what is above.
          covered: this._coveredFor(el, source, edge),
        }
        if (source.edge === 'bottom') stripId = id
        if (id === this._pet.ledgeId) {
          this._standingOn = {
            id,
            el,
            source,
            covered: candidate.covered ?? [],
            coveredStale: false,
          }
        }
        candidates.push(candidate)
      }
    }
    this._terrain = deriveTerrain(candidates, {
      ...DEFAULT_TERRAIN,
      petHeight: this._height,
      petWidth: this._width,
      viewport,
    })
    const halfBody = this._width / 2
    // The window floor, capped at the composer's own top edge when one is
    // visible in the active pane (round 18: "the pet stands on the field").
    // `host.height` alone is the bottom of the whole application shell, and
    // the composer sits flush with it — the shell has nothing below the
    // composer, so that fallback put the pet's feet INSIDE the field
    // (measured against the shipped layout: the sprite's feet landed at
    // roughly the field's own top border, exactly where the owner's
    // screenshot showed it standing). The composer is never a ledge (spec
    // §6/§7), so the synthetic floor must sit above it, not inside it or on
    // its own edge — `DEFAULT_TERRAIN.inset` is the same clearance a real
    // ledge already keeps from its ends, used here as the gap from the
    // composer's hairline.
    const pane = this._blocks.matches(ACTIVE_PANE_SELECTOR)
      ? this._blocks
      : this._blocks.querySelector(ACTIVE_PANE_SELECTOR)
    const composer = pane?.querySelector('.nocx-editor')
    let floorCandidateY = host.height
    if (composer) {
      const r = composer.getBoundingClientRect()
      if (r.width > 0 && r.height > 0) {
        floorCandidateY = Math.min(floorCandidateY, r.top - host.top - DEFAULT_TERRAIN.inset)
      }
    }
    const floorY = Math.max(0, floorCandidateY)
    // The floor is ground too, so it carries the same promise: the animal
    // stands where its body covers nothing the terminal drew. What is over the
    // sill is the TRANSCRIPT — the row this bug is about sits in that band,
    // one scroller above the composer — so the band is read from what is
    // painted before the sill's own surface, never from the composer's own
    // content (nocx-2aa9o review).
    const sill: Ledge = {
      id: FLOOR_ID,
      x0: 8 + halfBody,
      x1: Math.max(8 + halfBody, host.width - 8 - halfBody),
      y: floorY,
    }
    const origin = { x: host.left, y: host.top }
    const sillBand = { top: sill.y - this._height, bottom: sill.y }
    // The active transcript is the source of the ink above the composer.
    // Window-level siblings (such as toasts) have their own layout and layer.
    const covered = [
      ...inkInside(pane ?? this._blocks, sillBand, origin),
      ...obstacleSpans(this._obstacles, sillBand),
    ]
    const clear = clearSpan(sill, covered, halfBody + DEFAULT_TERRAIN.inset)
    const shelf = this._terrain.find((ledge) => ledge.id === stripId)
    const fallback = shelf ?? this._terrain.filter((ledge) => ledge.y <= sill.y).pop()
    this._floor =
      clear !== null && isLedgeUsable(clear, this._height, viewport.height)
        ? clear
        : fallback
          ? { ...fallback, id: FLOOR_ID }
          : null
    // If every surface is occupied, keep the transcript readable until a
    // resize or scroll opens up enough room for the pet again.
    this._world.hidden = this._floor === null
    this._stale = false
  }

  private _coveredFor(el: Element, source: LedgeSource, edge: number): Span[] {
    const band = { top: edge - this._height, bottom: edge }
    const origin = { x: this._hostLeft, y: this._hostTop }
    if (source.edge === 'bottom') return inkInside(el, band, origin)
    return [...inkAbove(el, band, origin), ...obstacleSpans(this._obstacles, band)]
  }

  /** Keep the ledge underfoot current without re-deriving the world. */
  private _follow(): void {
    if (this._obstaclesStale) {
      this._refreshObstacles()
      if (this._standingOn !== null) this._standingOn.coveredStale = true
    }
    const held = this._standingOn
    if (held === null) return
    if (!held.el.isConnected) {
      this._stale = true
      return
    }
    const r = held.el.getBoundingClientRect()
    const y = (held.source.edge === 'top' ? r.top : r.bottom) - this._hostTop
    const visible = constrainLedgeToViewport(
      {
        id: held.id,
        x0: r.left - this._hostLeft + DEFAULT_TERRAIN.inset,
        x1: r.right - this._hostLeft - DEFAULT_TERRAIN.inset,
        y,
      },
      this._width,
      this._viewport.width,
    )
    if (held.coveredStale) {
      held.covered = this._coveredFor(held.el, held.source, y)
      held.coveredStale = false
    }
    const clear = clearSpan(visible, held.covered, this._width / 2 + DEFAULT_TERRAIN.inset)
    if (
      clear === null ||
      !isLedgeUsable(clear, this._height, this._viewport.height, DEFAULT_TERRAIN.minWidth)
    ) {
      this._terrain = this._terrain.filter((l) => l.id !== held.id)
      this._standingOn = null
      this._stale = true
      return
    }
    this._terrain = this._terrain.map((l) => (l.id === held.id ? clear : l))
  }

  private _typingCaret(t: number) {
    const target = this._typingTarget
    if (!target) return null
    if (t > this._typingUntil || document.activeElement !== target) {
      this._typingTarget = null
      return null
    }
    // The terminal places its IME textarea at the painted cell. In the
    // composer the DOM selection is the insertion point, including soft wraps.
    let rect: DOMRect
    if (target.matches('.ui-terminal-input')) {
      rect = target.getBoundingClientRect()
    } else {
      const sel = window.getSelection()
      if (!sel?.isCollapsed || !sel.rangeCount || !target.contains(sel.focusNode)) return null
      rect = sel.getRangeAt(0).getBoundingClientRect()
    }
    if (!rect.height) return null
    return {
      x: rect.left - this._hostLeft,
      top: rect.top - this._hostTop,
      bottom: rect.bottom - this._hostTop,
    }
  }

  // ── the clock ────────────────────────────────────────────────────────────

  private _start(): void {
    // Exactly one loop. Without this a second `_begin` — a pack that finished
    // loading while another was in flight — leaves both running, and the pet
    // moves at twice its speed for the rest of the session.
    if (this._handle !== null) this._caf(this._handle)
    const frame = (t: number) => {
      if (this._disposed) return
      const dt = this._last === 0 ? 1 / 60 : Math.min(0.1, (t - this._last) / 1000)
      this._last = t
      // The ledge underfoot is refreshed EVERY frame, from one rectangle, so
      // the animal rides a scroll smoothly. The full sweep is what costs — it
      // reads every block and chip of the pane — so it runs only when
      // something said the layout moved, and at most this often.
      if (this._stale && t - this._lastSweep >= SWEEP_INTERVAL_MS) {
        this._lastSweep = t
        this._measure()
      } else {
        this._follow()
      }
      const floor = this._floor
      if (floor === null) {
        this._handle = this._raf(frame)
        return
      }
      this._updateMetrics()
      // The selection is a fact about the DOM, so the pure step cannot ask for
      // it; the overlay reads it here rather than on every pointermove, which
      // fires far more often than frames do. `getSelection` returns a live
      // object and reading `.type` forces no layout, so once a frame is cheap.
      const pointer =
        this._pointer === null
          ? null
          : { ...this._pointer, selecting: window.getSelection()?.type === 'Range' }
      this._pet = step(
        this._pet,
        {
          terrain: this._terrain,
          floor,
          petHeight: this._height,
          petScale: this._scale,
          timing: this._timing,
          petWidth: this._width,
          pointer,
          typing: this._typingCaret(t),
        },
        dt,
        this._rng,
        this._tuning,
      )
      this._paint()
      this._handle = this._raf(frame)
    }
    this._handle = this._raf(frame)
  }

  private _updateMetrics(): void {
    const loaded = this._loaded
    if (!loaded) return
    const { x0, y0, x1, y1 } = loaded.trim
    this._scale = this._height / (y1 - y0)
    this._width = (x1 - x0) * this._scale
  }

  // ── paint ────────────────────────────────────────────────────────────────

  private _paint(): void {
    const loaded = this._loaded
    if (!loaded) return
    const preContact =
      this._pet.locomotion === 'fall' &&
      this._pet.landingTarget !== null &&
      this._pet.landingTarget !== FLOOR_ID &&
      this._pet.landingIn !== null &&
      this._pet.landingIn <= SHADOW_WINDOW
    const grounded = this._pet.locomotion !== 'fall' && !onFloor(this._pet)
    this._shadow.hidden = !(grounded || preContact)
    const growth = preContact
      ? 1 - Math.min(1, Math.max(0, this._pet.landingIn! / SHADOW_WINDOW))
      : 0
    this._shadow.style.width = `${36 + 6 * growth}%`
    const name = clipFor(loaded.pack, this._pet.locomotion, this._pet.activity, loaded.clips)
    const clip = loaded.clips[name]
    const definition = loaded.pack.clips[name]
    if (!clip || !definition) return
    const doing = `${this._pet.locomotion}/${this._pet.activity}`
    const changing =
      this._behaviorGeneration !== this._paintedGeneration ||
      doing !== this._doing ||
      name !== this._clip
    const cycleChanged = this._pet.clip.cycle !== this._paintedCycle
    let displayTake = clip.takes[Math.min(this._take, clip.takes.length - 1)]
    if (changing || (definition.mode === 'loop' && cycleChanged)) {
      if (changing) {
        this._paintedGeneration = this._behaviorGeneration
        this._doing = doing
        this._clip = name
      }
      this._paintedCycle = this._pet.clip.cycle
      // The state machine owns elapsed time and cycle boundaries. The painter
      // only chooses artwork when that observable cycle counter advances.
      this._take = Math.floor(this._rng() * clip.takes.length) % clip.takes.length
      displayTake = clip.takes[Math.min(this._take, clip.takes.length - 1)]
    }

    // Get-up is a state-machine phase: the animal remains on this ledge and
    // the transition sheet is simply read backwards from its final frame.
    const reversing = this._pet.phase === 'getup' && definition.mode === 'transition'
    const cycle =
      clip.takes.reduce((longest, take) => Math.max(longest, take.frames), 0) / loaded.pack.fps
    const frame = reversing
      ? Math.min(
          displayTake.frames - 1,
          Math.floor(
            (this._pet.phaseDuration > 0
              ? Math.min(1, Math.max(0, this._pet.phaseHold / this._pet.phaseDuration))
              : 0) *
              displayTake.frames +
              1e-9,
          ),
        )
      : this._pet.locomotion === 'fall'
        ? (() => {
            const fixedAirFrame = airFrame(loaded.pack, this._pet.vy, this._tuning.maxFall)
            return fixedAirFrame === null
              ? 0
              : Math.min(displayTake.frames - 1, Math.max(0, fixedAirFrame))
          })()
        : definition.mode === 'loop'
          ? Math.min(
              displayTake.frames - 1,
              Math.floor(
                Math.min(this._pet.clip.elapsed, cycle - Number.EPSILON) * loaded.pack.fps + 1e-9,
              ),
            )
          : Math.min(
              displayTake.frames - 1,
              Math.floor(this._pet.clip.elapsed * loaded.pack.fps + 1e-9),
            )

    const take = displayTake
    const { x0, y0 } = loaded.trim
    const width = this._width
    // What the animal is doing, on the element, in the app's own vocabulary.
    // This is the stable window onto pure state; it does not identify a PNG.
    //
    // The alternative is a test reading which PNG the sprite happens to be
    // showing, which pins the pack rather than the behaviour: rename a sheet
    // or give a clip a second take and every assertion about the pet breaks
    // without anything being wrong. This is the same idiom the rest of the
    // app already offers a suite — `data-activity` on a tab, `data-view` on
    // the activity bar — and it is the only window onto a module that
    // deliberately takes no clicks and holds no text.
    // WebKit publishes an attribute mutation even for the same string.
    // Keep the animation clock independent of these much rarer state edges.
    const data = this._layer.dataset
    if (data.doing !== doing) data.doing = doing
    // `doing` is the blink and `answer` is what it said. A reaction is a once
    // drawing about a second long, and one owed from mid-air is not given
    // until the animal lands, so sampling `doing` for it catches the answer
    // only if the sample falls inside the blink. This keeps the last answer
    // the pet actually gave, which is what the feature owes a person: you ran
    // something, and the cat answered.
    const answer = this._pet.answered ?? 'none'
    const watching = this._pet.attending ?? 'nothing'
    if (data.answer !== answer) data.answer = answer
    if (data.mood !== this._pet.mood) data.mood = this._pet.mood
    if (data.watching !== watching) data.watching = watching
    if (data.phase !== this._pet.phase) data.phase = this._pet.phase
    let expressionScaleX = 1
    let expressionScaleY = 1
    const progress =
      this._pet.phaseDuration > 0
        ? Math.min(1, Math.max(0, 1 - this._pet.phaseHold / this._pet.phaseDuration))
        : 1
    if (this._pet.phase === 'anticipate') {
      expressionScaleX = 1.04
      expressionScaleY = 0.94
    } else if (this._pet.phase === 'takeoff') {
      expressionScaleX = 1.04 - 0.04 * progress
      expressionScaleY = 0.94 + 0.06 * progress
    } else if (this._pet.phase === 'land') {
      if (progress <= 0.5) {
        const compression = progress * 2
        expressionScaleX = 1 + 0.04 * compression
        expressionScaleY = 1 - 0.06 * compression
      } else {
        const rebound = (progress - 0.5) * 2
        const bump = rebound <= 0.75 ? rebound / 0.75 : (1 - rebound) / 0.25
        expressionScaleX = 1.04 - 0.04 * rebound
        // The little bump settles to scaleY 1.0 exactly at phase end.
        expressionScaleY = 0.94 + 0.06 * rebound + 0.04 * bump
      }
    }
    const tilt =
      this._pet.locomotion === 'fall'
        ? Math.max(-1, Math.min(1, this._pet.vy / Math.max(1, this._tuning.maxFall))) * 4
        : 0
    const world = this._world.style
    world.width = `${width}px`
    world.height = `${this._height}px`
    // World placement and facing are separate from the expressive transform:
    // independent scaleY/rotation must not fight the pet's translated position.
    world.transform =
      `translate(${this._pet.x - width / 2}px, ${this._pet.y - this._height}px) ` +
      `scaleX(${this._pet.dir > 0 ? 1 : -1})`
    const sprite = this._sprite.style
    sprite.width = `${width}px`
    sprite.height = `${this._height}px`
    sprite.backgroundImage = `url(${take.url})`
    sprite.backgroundSize = `${take.sheetWidth * this._scale}px ${take.sheetHeight * this._scale}px`
    sprite.backgroundPosition = `${-(frame * loaded.pack.cell + x0) * this._scale}px ${-y0 * this._scale}px`
    sprite.transform = `rotate(${tilt}deg) scale(${expressionScaleX}, ${expressionScaleY})`
  }
}
