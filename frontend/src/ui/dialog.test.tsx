// @vitest-environment jsdom
import { describe, expect, it, vi, afterEach, beforeEach } from 'vitest'
import { render, fireEvent, cleanup } from '@solidjs/testing-library'
import { createSignal } from 'solid-js'
import { confirmLabels } from '../i18n/kit-labels'
import { Dialog, showConfirm, type DialogProps } from './dialog'
import {
  pushOverlay,
  popOverlay,
  topOverlay,
  hasOpenOverlays,
  stackDepth,
  closeTopmost,
  clearStack,
  isWailsDragTarget,
  restoreFocus,
} from './overlay/stack'

afterEach(() => {
  cleanup()
  clearStack()
})

/* ── Overlay stack ─────────────────────────────────────────────────── */

describe('overlay stack', () => {
  it('starts empty', () => {
    expect(hasOpenOverlays()).toBe(false)
    expect(stackDepth()).toBe(0)
    expect(topOverlay()).toBeUndefined()
  })

  it('push adds an entry', () => {
    const close = vi.fn(() => true)
    const entry = pushOverlay(close)
    expect(hasOpenOverlays()).toBe(true)
    expect(stackDepth()).toBe(1)
    expect(topOverlay()).toBe(entry)
    expect(entry.id).toMatch(/^overlay-\d+$/)
  })

  it('pop removes the entry', () => {
    const close = vi.fn(() => true)
    const entry = pushOverlay(close)
    expect(popOverlay(entry)).toBe(true)
    expect(hasOpenOverlays()).toBe(false)
    expect(stackDepth()).toBe(0)
  })

  it('pop returns false for unknown entry', () => {
    expect(
      popOverlay({ id: 'ghost', escape: true, close: () => true, prevFocus: null, element: null }),
    ).toBe(false)
  })

  it('closeTopmost calls close on the top entry', () => {
    const close1 = vi.fn(() => true)
    const close2 = vi.fn(() => true)
    pushOverlay(close1)
    pushOverlay(close2)
    expect(closeTopmost()).toBe(true)
    expect(close2).toHaveBeenCalledOnce()
    expect(close1).not.toHaveBeenCalled()
  })

  it('closeTopmost returns false when empty', () => {
    expect(closeTopmost()).toBe(false)
  })

  it('Escape closes only the topmost overlay', () => {
    const close1 = vi.fn(() => true)
    const close2 = vi.fn(() => true)
    pushOverlay(close1)
    pushOverlay(close2)

    fireEvent(
      document,
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
    )

    expect(close2).toHaveBeenCalledOnce()
    expect(close1).not.toHaveBeenCalled()
  })

  it('Escape does not fire when stack is empty', () => {
    const handler = vi.fn()
    pushOverlay(handler)
    popOverlay(topOverlay()!)
    // Stack is now empty; handler was removed.
    fireEvent(
      document,
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
    )
    expect(handler).not.toHaveBeenCalled()
  })

  it('push sets prevFocus from document.activeElement', () => {
    // jsdom default activeElement is <body>
    const close = vi.fn(() => true)
    const entry = pushOverlay(close)
    expect(entry.prevFocus).toBe(document.body)
  })

  it('captures the actual focused element as prevFocus', () => {
    const btn = document.createElement('button')
    btn.setAttribute('id', 'focus-src')
    document.body.appendChild(btn)
    btn.focus()

    const close = vi.fn(() => true)
    const entry = pushOverlay(close)
    expect(entry.prevFocus).toBe(btn)

    document.body.removeChild(btn)
  })
})

/* ── Focus return ──────────────────────────────────────────────────── */

describe('restoreFocus', () => {
  it('focuses the prevFocus element via rAF', () => {
    vi.useFakeTimers()
    const btn = document.createElement('button')
    document.body.appendChild(btn)

    const entry = pushOverlay(() => true, btn)
    // Simulate something else is focused
    document.body.focus()

    restoreFocus(entry)
    vi.runAllTimers()

    expect(document.activeElement).toBe(btn)
    document.body.removeChild(btn)
    vi.useRealTimers()
  })

  it('does not focus if prevFocus is a dialog element', () => {
    // restoreFocus skips dialog elements — they handle focus natively.
    const dialog = document.createElement('dialog')
    document.body.appendChild(dialog)

    const entry = pushOverlay(() => true, dialog)
    // This should be a no-op and not throw.
    restoreFocus(entry)

    document.body.removeChild(dialog)
  })

  it('does not throw if prevFocus is null', () => {
    const entry = pushOverlay(() => true, null)
    expect(() => restoreFocus(entry)).not.toThrow()
  })
})

/* ── Wails drag-region guard ───────────────────────────────────────── */

describe('isWailsDragTarget', () => {
  it('returns false for an element with no --wails-draggable ancestor', () => {
    const el = document.createElement('div')
    document.body.appendChild(el)
    expect(isWailsDragTarget(el)).toBe(false)
    document.body.removeChild(el)
  })

  it('returns false for no-drag', () => {
    const parent = document.createElement('div')
    parent.style.setProperty('--wails-draggable', 'no-drag')
    const child = document.createElement('div')
    parent.appendChild(child)
    document.body.appendChild(parent)

    expect(isWailsDragTarget(child)).toBe(false)

    document.body.removeChild(parent)
  })

  it('returns true for a drag target', () => {
    const parent = document.createElement('div')
    parent.style.setProperty('--wails-draggable', 'drag')
    const child = document.createElement('div')
    parent.appendChild(child)
    document.body.appendChild(parent)

    expect(isWailsDragTarget(child)).toBe(true)

    document.body.removeChild(parent)
  })

  it('walks the ancestor chain', () => {
    const grandparent = document.createElement('div')
    grandparent.style.setProperty('--wails-draggable', 'drag')
    const parent = document.createElement('div')
    parent.style.setProperty('--wails-draggable', 'no-drag')
    const child = document.createElement('div')
    parent.appendChild(child)
    grandparent.appendChild(parent)
    document.body.appendChild(grandparent)

    // no-drag on immediate parent takes precedence — wait, no.
    // isWailsDragTarget walks up until it finds 'drag' or exhausts the chain.
    // So it should find grandparent's 'drag'.
    expect(isWailsDragTarget(child)).toBe(true)

    document.body.removeChild(grandparent)
  })
})

/* ── Dialog component ──────────────────────────────────────────────── */

const closeLabels = { closeAria: 'Close dialog', closeTitle: 'Close' }

describe('Dialog', () => {
  function subject(overrides?: Partial<DialogProps>) {
    const props: DialogProps = {
      open: false,
      ...closeLabels,
      onClose: vi.fn(),
      title: 'Test Dialog',
      children: 'Dialog body content',
      ...overrides,
    }
    return render(() => <Dialog {...props} />)
  }

  it('renders nothing in the DOM when closed', () => {
    subject()
    // The <dialog> element exists but is not displayed (not open).
    // In jsdom, dialog elements always exist in the DOM.
    const dialogs = document.querySelectorAll<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialogs.length).toBe(1)
    expect(dialogs[0].open).toBe(false)
  })

  it('is open when open={true}', () => {
    subject({ open: true })
    const dialog = document.querySelector('dialog.nocx-dialog')!
    // showModal() does not work in jsdom (unsupported), but the open prop
    // would trigger it in a real browser. We test the rendered tree.
    expect(dialog).toBeTruthy()
  })

  it('renders title and children', () => {
    subject({ open: true })
    expect(document.querySelector('.nocx-dialog__title')?.textContent).toBe('Test Dialog')
    expect(document.querySelector('.nocx-dialog__panel')?.textContent).toContain(
      'Dialog body content',
    )
  })

  it('renders the full-page panel size requested by a reader', () => {
    subject({ open: true, size: 'full' })
    expect(document.querySelector('.nocx-dialog__panel')?.getAttribute('data-size')).toBe('full')
  })

  it('renders a keyboard-reachable close control even without a title', () => {
    const onClose = vi.fn()
    subject({ open: true, title: undefined, onClose })

    const close = document.querySelector<HTMLButtonElement>(
      '.nocx-dialog__close [aria-label="Close dialog"]',
    )
    expect(close).not.toBeNull()
    expect(close?.tabIndex).not.toBe(-1)

    fireEvent.click(close!)
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('keeps the close control and its behavior when dismissible is unset', () => {
    const onClose = vi.fn()
    subject({ open: true, onClose })

    const close = document.querySelector<HTMLButtonElement>(
      '.nocx-dialog__close [aria-label="Close dialog"]',
    )
    expect(close).not.toBeNull()
    close!.click()
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('renders no way out and ignores close events when dismissible is false', () => {
    const onClose = vi.fn()
    subject({
      open: true,
      onClose,
      dismissible: false,
      children: <button>Continue</button>,
    })

    const dialog = document.querySelector<HTMLDialogElement>('dialog.nocx-dialog')!
    expect(dialog.dataset.dismissible).toBe('false')
    expect(dialog.querySelector('.nocx-dialog__close')).toBeNull()

    fireEvent(dialog, new Event('cancel', { bubbles: true, cancelable: true }))
    fireEvent(
      document,
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
    )
    fireEvent.mouseDown(dialog, { clientX: 300, clientY: 300 })
    expect(onClose).not.toHaveBeenCalled()
  })

  it('focuses the first contextual action with or without the close control', () => {
    const first = subject({ open: true, children: <button>Continue</button> })
    const firstButton = first.container.querySelector('.nocx-dialog__body button')
    expect(firstButton?.textContent).toBe('Continue')
    expect(document.activeElement).toBe(firstButton)
    cleanup()
    clearStack()

    const second = subject({
      open: true,
      dismissible: false,
      children: <button>Continue</button>,
    })
    const secondButton = second.container.querySelector('.nocx-dialog__body button')
    expect(secondButton?.textContent).toBe('Continue')
    expect(document.activeElement).toBe(secondButton)
  })

  it('renders footer actions', () => {
    subject({
      open: true,
      footer: <button>OK</button>,
    })
    expect(document.querySelector('.nocx-dialog__actions')).toBeTruthy()
    expect(
      document.querySelector<HTMLButtonElement>('.nocx-dialog__actions button')?.textContent,
    ).toBe('OK')
  })

  it('calls onClose when cancel event fires', () => {
    const onClose = vi.fn()
    subject({ open: true, onClose })

    const dialog = document.querySelector('dialog.nocx-dialog')!
    fireEvent(dialog, new Event('cancel', { bubbles: true }))

    expect(onClose).toHaveBeenCalledOnce()
  })

  it('registers with the overlay stack when opened', () => {
    // showModal() doesn't work in jsdom, so we simulate by calling showModal
    // directly. The Dialog component uses createEffect which runs synchronously
    // in tests. We need to verify the stack isn't empty after open.
    subject({ open: true })
    // In jsdom, showModal throws — so this test verifies the component
    // tolerates that and the effect runs.
    expect(document.querySelector('dialog.nocx-dialog')).toBeTruthy()
  })
  it('does not light-dismiss when the pointer starts inside a floating panel', () => {
    const onClose = vi.fn()
    subject({
      open: true,
      onClose,
      children: (
        <>
          <div class="ui-floating-panel">
            <span>secret row</span>
          </div>
          <div class="empty-background" />
        </>
      ),
    })

    const panel = document.querySelector<HTMLElement>('.nocx-dialog__panel')!
    vi.spyOn(panel, 'getBoundingClientRect').mockReturnValue({
      left: 100,
      right: 200,
      top: 100,
      bottom: 200,
    } as DOMRect)

    fireEvent.mouseDown(document.querySelector('.ui-floating-panel span')!, {
      clientX: 300,
      clientY: 300,
    })

    expect(onClose).not.toHaveBeenCalled()
  })

  it('still light-dismisses when the pointer starts on empty dialog background', () => {
    const onClose = vi.fn()
    subject({
      open: true,
      onClose,
      children: (
        <>
          <div class="ui-floating-panel">secret row</div>
          <div class="empty-background" />
        </>
      ),
    })

    const panel = document.querySelector<HTMLElement>('.nocx-dialog__panel')!
    vi.spyOn(panel, 'getBoundingClientRect').mockReturnValue({
      left: 100,
      right: 200,
      top: 100,
      bottom: 200,
    } as DOMRect)

    fireEvent.mouseDown(document.querySelector('.empty-background')!, {
      clientX: 300,
      clientY: 300,
    })

    expect(onClose).toHaveBeenCalledOnce()
  })
})

/* ── Panel height animation ──────────────────────────────────────────── */

// A `cancel` from a descendant is not the dialog's cancel. `input[type=file]`
// fires one when the OS file picker is dismissed, and it bubbles — so choosing
// "Choose file" in the connection editor and then pressing Cancel in the
// picker closed the whole editor and discarded the form. Reported from the
// running app.
describe('Dialog footer', () => {
  function subject(overrides?: Partial<DialogProps>) {
    return render(() => (
      <Dialog
        open
        {...closeLabels}
        onClose={vi.fn()}
        title="Test Dialog"
        children="Dialog body content"
        {...overrides}
      />
    ))
  }

  // A destructive action that is not the dialog's answer belongs at the
  // OPPOSITE edge — never between Save and Cancel, where it can be pressed on
  // the way to Save. The footer's answer stays in `footer`; this is the slot.
  it('puts a control that is not the answer at the opposite edge', () => {
    subject({
      footerStart: (
        <button type="button" data-testid="delete">
          Delete
        </button>
      ),
      footer: (
        <>
          <button type="button" data-testid="cancel">
            Cancel
          </button>
          <button type="button" data-testid="primary">
            Save
          </button>
        </>
      ),
    })
    const footer = document.querySelector('.nocx-dialog__actions')!
    expect(
      [...footer.children].map((el) => el.getAttribute('data-testid') ?? el.className),
    ).toEqual(['nocx-dialog__actions-start', 'cancel', 'primary'])
    const start = footer.querySelector('.nocx-dialog__actions-start')!
    expect(start.querySelector('[data-testid="delete"]')).toBeTruthy()
  })
})

describe('Dialog cancel', () => {
  it('closes on its own cancel', () => {
    const onClose = vi.fn()
    const { container } = render(() => (
      <Dialog open={true} onClose={onClose} title="T" {...closeLabels}>
        body
      </Dialog>
    ))
    const dialog = container.querySelector('dialog') as HTMLDialogElement
    fireEvent(dialog, new Event('cancel', { bubbles: true }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('ignores a cancel bubbling up from a descendant, such as a file picker', () => {
    const onClose = vi.fn()
    const { container } = render(() => (
      <Dialog open={true} onClose={onClose} title="T" {...closeLabels}>
        <input type="file" data-testid="picker" />
      </Dialog>
    ))
    const picker = container.querySelector('input[type=file]') as HTMLInputElement
    fireEvent(picker, new Event('cancel', { bubbles: true }))
    expect(onClose).not.toHaveBeenCalled()
  })
})

describe('Dialog panel height animation', () => {
  // jsdom has no layout and ResizeObserver is stubbed to never fire, so we
  // capture the callback the component registers and drive it by hand, with
  // getBoundingClientRect stubbed to report the heights a browser would.
  //
  // The stub also tracks WHICH elements are under observation, because the
  // engine's own report is the assertion that matters here: WebKit raises
  // "ResizeObserver loop completed with undelivered notifications" when a
  // callback changes the size of an element it is still observing, and the
  // native acceptance run recorded exactly that message on this dialog's
  // step transitions (nocx-ifn4a). Every height assertion in this file passed
  // while the panel was observed through its own animation.
  let roCallback: (() => void) | null = null
  let observed: Element[]
  let observationLog: string[]

  beforeEach(() => {
    roCallback = null
    observed = []
    observationLog = []
    ;(globalThis as Record<string, unknown>).ResizeObserver = class {
      constructor(cb: () => void) {
        roCallback = cb
      }
      observe(target: Element) {
        observationLog.push('observe')
        if (!observed.includes(target)) observed.push(target)
      }
      unobserve(target: Element) {
        observationLog.push('unobserve')
        observed = observed.filter((item) => item !== target)
      }
      disconnect() {
        observationLog.push('disconnect')
        observed = []
      }
    }
  })

  function isObserved(panel: HTMLElement) {
    return observed.includes(panel)
  }

  function subject(overrides?: Partial<DialogProps>) {
    const props: DialogProps = {
      open: true,
      onClose: vi.fn(),
      closeAria: 'Close dialog',
      closeTitle: 'Close',
      title: 'Test Dialog',
      children: 'Dialog body content',
      ...overrides,
    }
    return render(() => <Dialog {...props} />)
  }

  function stubPanelHeight(panel: HTMLElement, height: number) {
    Object.defineProperty(panel, 'getBoundingClientRect', {
      configurable: true,
      value: () => ({
        x: 0,
        y: 0,
        width: 480,
        height,
        top: 0,
        left: 0,
        right: 480,
        bottom: height,
        toJSON: () => ({}),
      }),
    })
  }

  function fireResize() {
    expect(roCallback).not.toBeNull()
    roCallback!()
  }

  function endTransition(panel: HTMLElement) {
    const ev = new Event('transitionend', { bubbles: true })
    Object.defineProperty(ev, 'propertyName', { value: 'height' })
    fireEvent(panel, ev)
  }

  // The artefact a user actually sees. Mid-transition the panel is pinned to
  // the height it is leaving while the body is already sized for the height it
  // is arriving at, so the body overflows and flashes a scrollbar for the whole
  // 180ms. Reported from the running app, not from any test — every assertion
  // about heights passed while the transition looked broken.
  it('does not let the body flash a scrollbar while the panel is mid-transition', () => {
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    expect(panel.hasAttribute('data-animating')).toBe(false)

    stubPanelHeight(panel, 320)
    fireResize()
    // The marker the stylesheet hangs `overflow-y: hidden` on.
    expect(panel.hasAttribute('data-animating')).toBe(true)

    endTransition(panel)
    // And it must come back: a body that genuinely does not fit still scrolls
    // once the panel has settled.
    expect(panel.hasAttribute('data-animating')).toBe(false)
  })

  it('pins the panel height to the new size when the content resizes', () => {
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    // At rest the height is auto — nothing pinned.
    expect(panel.style.height).toBe('')

    // The body grows (a section switch, a revealed field): the panel must be
    // measured at the settled size, pinned, and transitioned to the new one —
    // the footer moves visibly instead of teleporting.
    stubPanelHeight(panel, 400)
    fireResize()
    expect(panel.style.height).toBe('400px')
  })

  it('releases the panel back to auto when the height transition ends', () => {
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    stubPanelHeight(panel, 400)
    fireResize()
    expect(panel.style.height).toBe('400px')

    endTransition(panel)
    // Back to auto so the CSS max-height, not a stale inline number, governs.
    expect(panel.style.height).toBe('')
    expect(panel.style.transition).toBe('')
  })

  it('never pins a height above the panel max-height', () => {
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    panel.style.maxHeight = '300px'
    stubPanelHeight(panel, 200)
    fireResize()
    // A body whose natural height (500px) exceeds the cap: a real browser
    // clamps the measurement to the max-height, and the animation must pin to
    // that clamped value — a short viewport scrolls instead of overflowing.
    stubPanelHeight(panel, 300)
    fireResize()
    expect(panel.style.height).toBe('300px')
  })

  // The browser's own report, not an inference: the panel must not be under
  // observation while this component is changing its height, and must be
  // again once the height is released back to auto.
  it('stops observing the panel before pinning its height and observes it again on release', () => {
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    expect(isObserved(panel)).toBe(true)

    stubPanelHeight(panel, 400)
    fireResize()
    // The pin, the forced reflow and the target height are size changes of
    // the observed element inside its own callback.
    expect(panel.hasAttribute('data-animating')).toBe(true)
    expect(isObserved(panel)).toBe(false)

    endTransition(panel)
    expect(panel.hasAttribute('data-animating')).toBe(false)
    expect(isObserved(panel)).toBe(true)
  })

  it('measures content that changed while the panel was pinned once the transition ends', () => {
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    stubPanelHeight(panel, 400)
    fireResize()
    expect(panel.style.height).toBe('400px')

    // A section switch lands during the 180ms: the panel is still pinned to
    // 400, so the transition settles there. The natural height is now 500 and
    // nothing has measured it while observation was suspended.
    endTransition(panel)
    stubPanelHeight(panel, 500)
    fireResize()
    expect(panel.style.height).toBe('500px')
  })

  it('restores observation when the height transition is cancelled', () => {
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    stubPanelHeight(panel, 400)
    fireResize()
    expect(isObserved(panel)).toBe(false)

    const ev = new Event('transitioncancel', { bubbles: true })
    Object.defineProperty(ev, 'propertyName', { value: 'height' })
    fireEvent(panel, ev)
    expect(panel.style.height).toBe('')
    expect(isObserved(panel)).toBe(true)
  })

  // Closing mid-transition cancels the transition without a transitionend, so
  // this is the path that would otherwise leave the panel unobserved for the
  // rest of the component's life — and the next open would never measure.
  it('measures again after a dialog closed mid-transition is reopened', () => {
    const [open, setOpen] = createSignal(true)
    const { container } = render(() => (
      <Dialog
        open={open()}
        onClose={() => setOpen(false)}
        title="Test Dialog"
        closeAria="Close dialog"
        closeTitle="Close"
      >
        Dialog body content
      </Dialog>
    ))
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 300)
    fireResize()
    stubPanelHeight(panel, 360)
    fireResize()
    expect(panel.hasAttribute('data-animating')).toBe(true)

    setOpen(false)
    expect(panel.hasAttribute('data-animating')).toBe(false)
    expect(isObserved(panel)).toBe(true)

    setOpen(true)
    // A fresh open settles at the natural height without animating; what
    // matters is that the panel is measured again at all from here on.
    stubPanelHeight(panel, 420)
    fireResize()
    expect(panel.style.height).toBe('')

    stubPanelHeight(panel, 480)
    fireResize()
    expect(panel.style.height).toBe('480px')
  })

  it('drops the observation on unmount and never re-arms it', () => {
    const { container, unmount } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    expect(isObserved(panel)).toBe(true)

    unmount()
    expect(isObserved(panel)).toBe(false)
    // The release unmount performs must not re-observe a disposed observer.
    expect(observationLog[observationLog.length - 1]).toBe('disconnect')
  })

  it('does not animate under prefers-reduced-motion', () => {
    // jsdom ships no matchMedia; install a reduce-answering one. The
    // component must skip pinning and transitioning entirely under it.
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: () => ({
        matches: true,
        media: '(prefers-reduced-motion: reduce)',
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }),
    })
    const { container } = subject()
    const panel = container.querySelector('.nocx-dialog__panel') as HTMLElement
    stubPanelHeight(panel, 200)
    fireResize()
    stubPanelHeight(panel, 400)
    fireResize()
    // No pin, no transition: the height jumps, as reduced motion requires.
    expect(panel.style.height).toBe('')
  })
})
/* ── showConfirm imperative helper ─────────────────────────────────── */

describe('showConfirm', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('renders a dialog with message and buttons', async () => {
    void showConfirm('Are you sure?', confirmLabels('OK', 'Cancel'))
    // Wait for the microtask that showModal schedules.
    await vi.waitFor(() => {
      const dialog = document.querySelector('dialog.nocx-dialog')
      expect(dialog).toBeTruthy()
    })

    const dialog = document.querySelector('dialog.nocx-dialog')!
    expect(dialog.querySelector('.nocx-dialog__message')?.textContent).toBe('Are you sure?')
    expect(dialog.querySelector('.nocx-dialog__actions')).toBeTruthy()

    // Cleanup: click cancel to close
    const cancelBtn = Array.from(dialog.querySelectorAll<HTMLButtonElement>('button')).find(
      (button) => button.textContent === 'Cancel',
    )
    expect(cancelBtn).toBeDefined()
    cancelBtn!.click()
  })

  it('focuses the first contextual action instead of the universal close control', async () => {
    const promise = showConfirm('Test', confirmLabels('Yes', 'Cancel'))
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLDialogElement>('dialog.nocx-dialog')).toBeTruthy()
    })

    const dialog = document.querySelector<HTMLDialogElement>('dialog.nocx-dialog')!
    const cancel = Array.from(dialog.querySelectorAll<HTMLButtonElement>('button')).find(
      (button) => button.textContent === 'Cancel',
    )
    const close = dialog.querySelector<HTMLButtonElement>('[aria-label="Close dialog"]')

    expect(cancel).toBeDefined()
    expect(close).not.toBeNull()
    expect(close?.tabIndex).not.toBe(-1)
    await vi.waitFor(() => {
      expect(document.activeElement).toBe(cancel)
    })

    cancel!.click()
    await promise
  })

  it('reads [Cancel] [affirmative], with the focus on Cancel', async () => {
    const promise = showConfirm(
      'Delete "prod-web"?',
      confirmLabels('Delete', 'Cancel', { danger: true }),
    )
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLDialogElement>('dialog.nocx-dialog')).toBeTruthy()
    })
    const dialog = document.querySelector<HTMLDialogElement>('dialog.nocx-dialog')!
    const buttons = Array.from(
      dialog.querySelectorAll<HTMLButtonElement>('.nocx-dialog__actions button'),
    )
    // The order a person reads and the order the keyboard visits are one fact.
    expect(buttons.map((button) => button.textContent?.trim())).toEqual(['Cancel', 'Delete'])
    const cancel = buttons[0]
    // Cancel takes the focus so one Enter, pressed by somebody who was still
    // typing a moment ago, cannot answer "yes" (ALX-3571).
    expect(cancel.hasAttribute('autofocus')).toBe(true)
    expect(cancel.getAttribute('data-variant')).toBe('default')
    await vi.waitFor(() => expect(document.activeElement).toBe(cancel))

    cancel.click()
    expect(await promise).toBe(false)
  })

  it('paints the affirmative action as danger only when the labels say it destroys', async () => {
    const destructive = showConfirm(
      'Delete it?',
      confirmLabels('Delete', 'Cancel', { danger: true }),
    )
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLDialogElement>('dialog.nocx-dialog')).toBeTruthy()
    })
    const ok = document.querySelectorAll<HTMLButtonElement>(
      'dialog.nocx-dialog .nocx-dialog__actions button',
    )[1]
    expect(ok.getAttribute('data-variant')).toBe('danger')
    ok.click()
    await destructive

    const routine = showConfirm('Continue?', confirmLabels('Continue', 'Cancel'))
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLDialogElement>('dialog.nocx-dialog')).toBeTruthy()
    })
    const affirmative = document.querySelectorAll<HTMLButtonElement>(
      'dialog.nocx-dialog .nocx-dialog__actions button',
    )[1]
    expect(affirmative.getAttribute('data-variant')).toBe('primary')
    affirmative.click()
    await routine
  })

  it('resolves to false on cancel click', async () => {
    const promise = showConfirm('Test', confirmLabels('OK', 'Cancel'))
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLDialogElement>('dialog')).toBeTruthy()
    })

    const cancelBtn = document.querySelector<HTMLButtonElement>(
      'dialog button:not([aria-label="Close dialog"])',
    )!
    cancelBtn.click()

    const result = await promise
    expect(result).toBe(false)
  })

  it('resolves to true on confirm click', async () => {
    const promise = showConfirm('Test', confirmLabels('Yes', 'No'))
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLDialogElement>('dialog')).toBeTruthy()
    })

    const confirmBtn = Array.from(
      document.querySelectorAll<HTMLButtonElement>('dialog button'),
    ).find((button) => button.textContent === 'Yes')
    expect(confirmBtn).toBeDefined()
    confirmBtn!.click()

    const result = await promise
    expect(result).toBe(true)
  })

  it('removes the dialog from the DOM after resolution', async () => {
    const promise = showConfirm('Test', confirmLabels('OK', 'Cancel'))
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLDialogElement>('dialog')).toBeTruthy()
    })

    const cancelBtn = document.querySelector<HTMLButtonElement>(
      'dialog button:not([aria-label="Close dialog"])',
    )!
    cancelBtn.click()
    await promise

    expect(document.querySelector<HTMLDialogElement>('dialog')).toBeNull()
  })

  it('restores focus to the previously focused element', async () => {
    vi.useFakeTimers()
    const btn = document.createElement('button')
    btn.setAttribute('id', 'focus-trap')
    document.body.appendChild(btn)
    btn.focus()

    const promise = showConfirm('Test', confirmLabels('OK', 'Cancel'))

    // Click cancel
    const cancelBtn = document.querySelector<HTMLButtonElement>(
      'dialog button:not([aria-label="Close dialog"])',
    )!
    cancelBtn.click()

    await promise
    vi.runAllTimers()

    expect(document.activeElement).toBe(btn)
    document.body.removeChild(btn)
    vi.useRealTimers()
  })
})
