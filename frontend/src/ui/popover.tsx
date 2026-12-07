/**
 * Popover — the kit's non-modal floating panel: a small surface of CONTENT
 * anchored to a control, dismissed by a gesture outside it.
 *
 * WHY IT IS NOT ContextMenu AND NOT FloatingPanel. `ContextMenu` is a list of
 * actions with a keyboard walk and no content of its own; `FloatingPanel` is
 * the editor's completion/recall shell, whose rows are pickable and whose
 * selection the variant owns. The right rail's Server launcher is neither: it
 * is a header naming the host, a list of modules each carrying its own pin
 * control, and a footer action — content the two existing shells cannot hold
 * without growing a second vocabulary inside them. The README already named
 * this gap ("popover still awaits a real consumer"); the launcher is that
 * consumer.
 *
 * WHAT IT OWNS, all in popover.css:
 * - the shell: `position: fixed`, a DECLARED width (the container's size is
 *   the container's decision — the kit rule), and a max-height with the body
 *   scrolling inside it;
 * - placement: it hangs to the anchor's leading side (the rail sits at the
 *   window's trailing edge, so the panel opens inwards), flips to the other
 *   side when there is no room, aligns to the anchor's top and clamps into the
 *   viewport — the same clamp `menu-geometry.ts` owns, never a second copy;
 * - dismissal: a pointerdown outside the panel AND outside its anchor (the
 *   anchor is a toggle: closing on its own pointerdown would let the click
 *   that follows reopen what the person meant to close), or Escape;
 * - focus: the first control takes the keyboard on open and the opener gets it
 *   back on close, if it is still in the document.
 *
 * It is deliberately NON-MODAL: no backdrop, no focus trap, and no
 * `showModal()`. A panel that blocks the application it floats over is a
 * dialog wearing a popover's clothes — and the person must be able to click a
 * pinned rail button or the terminal while it is open.
 *
 * The surface supplies content; it may place the panel and never repaint it.
 */
import { Show, createEffect, onCleanup, type Component, type JSX } from 'solid-js'
import { Portal } from 'solid-js/web'
import { clampMenuPosition, EDGE_MARGIN_PX } from './menu-geometry'

/** The gap between the panel and the control it hangs from, in px. */
const ANCHOR_GAP_PX = 6

/** Everything a panel may focus on open, in the order a keyboard prefers.
 *  `[tabindex]` is last and includes `tabindex="-1"`, which is why the first
 *  four are asked first. */
const FOCUSABLE =
  'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

export interface PopoverProps {
  /** Whether the panel is up. The caller owns this: the popover never closes
   *  itself except through `onClose`. */
  open: boolean
  /**
   * The control the panel hangs from. A function rather than an element
   * because the rail re-renders its buttons on every arrangement change, and a
   * captured element would be the one before the last pin.
   */
  anchor: () => HTMLElement | null
  /** Dismissed by Escape or a pointerdown outside. */
  onClose: () => void
  /** The region's accessible name — what this panel is about. */
  ariaLabel: string
  /** One line naming the subject (a host, a module), above the body. */
  header?: JSX.Element
  /** The content. Its own headings and controls are the surface's. */
  children: JSX.Element
  /** A closing row of actions that stay reachable whatever the body says. */
  footer?: JSX.Element
  'data-testid'?: string
}

export const Popover: Component<PopoverProps> = (props) => {
  let panel: HTMLDivElement | undefined
  /** Whoever held the keyboard when the panel took it. */
  let opener: HTMLElement | null = null

  const place = (): void => {
    const el = panel
    const anchor = props.anchor()
    if (!el || !anchor) return
    const rect = anchor.getBoundingClientRect()
    // Width is the component's (CSS), so the height is the only measurement
    // placement needs — and it must be read after the width is applied, which
    // is why this runs on every open and on every content change, never once
    // at build time.
    const size = { width: el.offsetWidth, height: el.offsetHeight }
    let x = rect.left - size.width - ANCHOR_GAP_PX
    if (x < EDGE_MARGIN_PX) x = rect.right + ANCHOR_GAP_PX
    const pos = clampMenuPosition({ x, y: rect.top }, size, {
      width: window.innerWidth,
      height: window.innerHeight,
    })
    el.style.left = `${pos.left}px`
    el.style.top = `${pos.top}px`
    // Hidden until measured, so a panel never paints for one frame at the
    // static origin before it is placed.
    el.dataset.placed = 'true'
  }

  /** Hand the keyboard back to the opener. Skipped when something else has
   *  already taken it — an outside click is on its way to a new owner, and
   *  pulling focus back would make that click land somewhere else. */
  const restoreFocus = (): void => {
    const el = opener
    opener = null
    if (el === null || !el.isConnected) return
    const active = document.activeElement
    const panelHoldsIt = panel?.isConnected === true && panel.contains(active)
    if (!panelHoldsIt && active !== document.body) return
    el.focus({ preventScroll: true })
  }

  /** A pointerdown outside means the person is going somewhere else; that
   *  destination will take the keyboard, so this one hands it to nobody. */
  const discardFocus = (): void => {
    opener = null
  }

  const onDocumentKeydown = (event: KeyboardEvent): void => {
    if (!props.open || event.key !== 'Escape') return
    event.preventDefault()
    event.stopPropagation()
    props.onClose()
    // Escape is not a trip somewhere else, so the keyboard goes back where
    // it came from; there is no new owner to hand it to.
    restoreFocus()
  }

  const onDocumentPointerdown = (event: PointerEvent): void => {
    if (!props.open) return
    const target = event.target
    if (!(target instanceof Node)) return
    if (panel?.contains(target) === true) return
    if (props.anchor()?.contains(target) === true) return
    discardFocus()
    props.onClose()
  }

  const onViewportChange = (): void => {
    if (props.open) place()
  }

  // The panel follows its anchor: a rail has more than one control that opens
  // the same launcher, and clicking a second one while the panel is up
  // re-anchors it rather than leaving it over the first button. Tracked
  // separately from the open/close effect, which must not re-register its
  // dismissal listeners and re-take focus for a move.
  createEffect(() => {
    const anchor = props.anchor()
    if (!props.open || anchor === null) return
    place()
  })

  createEffect(() => {
    if (!props.open) {
      restoreFocus()
      return
    }
    const el = panel
    if (!el) return
    if (opener === null) {
      // Whoever opened this owns the keyboard to return to. A rail button
      // clicked with a pointer is not focused in every engine (WebKit does
      // not focus a clicked button), so the anchor is the answer when the
      // document has no focused control of its own.
      const active = document.activeElement
      opener = active instanceof HTMLElement && active !== document.body ? active : props.anchor()
    }
    place()
    const first = el.querySelector<HTMLElement>(FOCUSABLE)
    first?.focus({ preventScroll: true })

    document.addEventListener('keydown', onDocumentKeydown)
    document.addEventListener('pointerdown', onDocumentPointerdown, true)
    window.addEventListener('resize', onViewportChange)
    // Capture: the panel must follow the rail if a pane scrolls under it.
    window.addEventListener('scroll', onViewportChange, true)
    onCleanup(() => {
      document.removeEventListener('keydown', onDocumentKeydown)
      document.removeEventListener('pointerdown', onDocumentPointerdown, true)
      window.removeEventListener('resize', onViewportChange)
      window.removeEventListener('scroll', onViewportChange, true)
    })
  })

  // The content decides the height, so a change inside the panel (a module
  // hidden by its own pin control) can move it out of the window. A
  // ResizeObserver re-places on the new box rather than on a guess. One
  // observer for the component, re-bound on every open: the panel element is
  // recreated by <Show>, and observing each new one without unobserving the
  // last would accumulate detached boxes.
  const observer =
    typeof ResizeObserver === 'function'
      ? new ResizeObserver(() => {
          if (props.open) place()
        })
      : null
  onCleanup(() => observer?.disconnect())

  return (
    <Show when={props.open}>
      <Portal>
        <div
          ref={(el) => {
            panel = el
            observer?.disconnect()
            observer?.observe(el)
            // Placed here as well as in the effect: the ref runs with the
            // element inserted, and a panel that waits for the next flush is
            // a panel that can be seen for one frame in the wrong place.
            if (props.open) place()
          }}
          class="ui-popover"
          role="dialog"
          aria-modal="false"
          aria-label={props.ariaLabel}
          data-testid={props['data-testid']}
        >
          <Show when={props.header !== undefined}>
            <div class="ui-popover__header">{props.header}</div>
          </Show>
          <div class="ui-popover__body">{props.children}</div>
          <Show when={props.footer !== undefined}>
            <div class="ui-popover__footer">{props.footer}</div>
          </Show>
        </div>
      </Portal>
    </Show>
  )
}
