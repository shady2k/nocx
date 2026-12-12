// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { cleanup, fireEvent, render } from '@solidjs/testing-library'
import { Show, createSignal } from 'solid-js'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Dialog } from './dialog'
import { Prompt } from './prompt'
import { overflowEdges, type ScrollBox } from './scroll-overflow'
import { ToastHost, clearToasts, showToast } from './toast'
import { toastHostLabels } from '../i18n/kit-labels'
import { stackDepth } from './overlay/stack'

afterEach(() => {
  clearToasts()
  cleanup()
})

describe('Prompt', () => {
  it('renders a labelled top sheet with its actions', () => {
    const { container } = render(() => (
      <Prompt
        open
        ariaLabel="Password"
        placement="top-sheet"
        onClose={() => undefined}
        actions={<button type="button">OK</button>}
      >
        <input />
      </Prompt>
    ))

    const prompt = container.querySelector('.ui-prompt')
    expect(prompt?.getAttribute('role')).toBe('dialog')
    expect(prompt?.getAttribute('aria-label')).toBe('Password')
    expect(prompt?.getAttribute('data-placement')).toBe('top-sheet')
    expect(prompt?.querySelector('.ui-prompt__actions')?.textContent).toBe('OK')
  })

  it('names the prompt on the overlay, not only on the panel inside it', () => {
    const { container } = render(() => (
      <Prompt
        open
        ariaLabel="Unlock the vault"
        placement="top-sheet"
        onClose={() => undefined}
        actions={<button type="button">OK</button>}
      >
        <input />
      </Prompt>
    ))

    const overlay = container.querySelector('.ui-prompt-overlay')!
    expect(overlay.getAttribute('data-prompt')).toBe('Unlock the vault')
    // One name, one owner: whatever the dialog is called is what the overlay
    // reports, so the two can never drift into naming different things.
    expect(container.querySelector('.ui-prompt')?.getAttribute('aria-label')).toBe(
      'Unlock the vault',
    )
  })

  it('leaves the overlay unnamed when the prompt has no name', () => {
    const { container } = render(() => (
      <Prompt open ariaLabel="" placement="top-sheet" onClose={() => undefined} actions={null}>
        <input />
      </Prompt>
    ))

    expect(container.querySelector('.ui-prompt-overlay')!.hasAttribute('data-prompt')).toBe(false)
  })

  it('closes when the scrim is pressed', () => {
    const close = vi.fn()
    const [open, setOpen] = createSignal(true)
    const { container } = render(() => (
      <Prompt
        open={open()}
        ariaLabel="Password"
        onClose={() => {
          close()
          setOpen(false)
        }}
        actions={null}
      >
        Secret
      </Prompt>
    ))

    fireEvent.mouseDown(container.querySelector('.ui-prompt-overlay')!)
    expect(close).toHaveBeenCalledOnce()
    expect(container.querySelector('.ui-prompt')).toBeNull()
  })

  // ── Keyboard: Enter submits, Escape cancels ──────────────────────────
  // A Prompt is not a `<dialog>`: the native cancel and showModal Enter
  // behaviour do not come for free. Escape comes from the overlay stack's
  // document-level handler; Enter is supplied here, with the same guards
  // Dialog uses — only a single-line input, never a textarea or a button,
  // never while an IME is composing, and only when the caller declared one.

  it('submits on Enter in a single-line field when onSubmit is passed', () => {
    const submit = vi.fn()
    render(() => (
      <Prompt open ariaLabel="Password" onSubmit={submit} onClose={() => undefined} actions={null}>
        <input type="text" />
      </Prompt>
    ))

    fireEvent.keyDown(document.querySelector('.ui-prompt input')!, { key: 'Enter' })
    expect(submit).toHaveBeenCalledOnce()
  })

  it('does not submit on Enter when no onSubmit is passed', () => {
    const submit = vi.fn()
    render(() => (
      <Prompt open ariaLabel="Password" onClose={() => undefined} actions={null}>
        <input type="text" />
      </Prompt>
    ))

    fireEvent.keyDown(document.querySelector('.ui-prompt input')!, { key: 'Enter' })
    expect(submit).not.toHaveBeenCalled()
  })

  it('leaves Enter to a textarea and to a button', () => {
    const submit = vi.fn()
    render(() => (
      <Prompt open ariaLabel="Password" onSubmit={submit} onClose={() => undefined} actions={null}>
        <textarea />
        <button type="button">Go</button>
      </Prompt>
    ))

    fireEvent.keyDown(document.querySelector('.ui-prompt textarea')!, { key: 'Enter' })
    fireEvent.keyDown(document.querySelector('.ui-prompt button')!, { key: 'Enter' })
    expect(submit).not.toHaveBeenCalled()
  })

  it('cancels on Escape, supplied by the overlay stack', () => {
    const close = vi.fn()
    const [open, setOpen] = createSignal(true)
    render(() => (
      <Prompt
        open={open()}
        ariaLabel="Password"
        onClose={() => {
          close()
          setOpen(false)
        }}
        actions={null}
      >
        Secret
      </Prompt>
    ))

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(close).toHaveBeenCalledOnce()
    expect(document.querySelector('.ui-prompt')).toBeNull()
  })

  // ── Focus: to the field on open, back to the opener on close ────────
  // Dialog gets both from showModal(); a Prompt is a plain div and must do
  // them itself — the overlay stack records the pre-open focus for return.

  it('focuses the autofocus field when opened', () => {
    render(() => (
      <Prompt open ariaLabel="Password" onClose={() => undefined} actions={null}>
        <input type="text" />
      </Prompt>
    ))

    expect(document.activeElement).toBe(document.querySelector('.ui-prompt input'))
  })

  it('puts the caret on the first enabled action when the body has no field', () => {
    render(() => (
      <Prompt
        open
        ariaLabel="Approval"
        onClose={() => undefined}
        actions={
          <>
            <button type="button">Allow once</button>
            <button type="button">Deny once</button>
          </>
        }
      >
        A question with nothing to fill in
      </Prompt>
    ))

    // Where the keyboard route STARTS. That it reaches the last action from
    // here needs a browser to press Tab in — e2e/prompt-height.spec.ts.
    expect((document.activeElement as HTMLElement).textContent).toBe('Allow once')
  })

  it('returns focus to the element that had it before opening', () => {
    vi.useFakeTimers()
    const opener = document.createElement('button')
    document.body.appendChild(opener)
    opener.focus()

    const [open, setOpen] = createSignal(true)
    render(() => (
      <Prompt open={open()} ariaLabel="Password" onClose={() => setOpen(false)} actions={null}>
        <input />
      </Prompt>
    ))

    vi.runAllTimers()
    fireEvent.keyDown(document, { key: 'Escape' })
    vi.runAllTimers()

    expect(document.activeElement).toBe(opener)
    document.body.removeChild(opener)
    vi.useRealTimers()
  })

  // ── Toast visibility: the brief's question, answered in a test ───────
  // ToastHost portals into the topmost open overlay; a Prompt registers
  // itself as one (pushOverlay with its element), so a toast raised while
  // the prompt is open must render inside the prompt, not under it.

  it('hosts toasts raised while open inside the prompt overlay', async () => {
    render(() => (
      <>
        <Prompt open ariaLabel="Password" onClose={() => undefined} actions={null}>
          Secret
        </Prompt>
        <ToastHost labels={toastHostLabels()} />
      </>
    ))

    showToast({ level: 'success', message: 'Vault unlocked.' })

    await vi.waitFor(() => {
      const toast = document.querySelector('.ui-toast')
      expect(toast).toBeTruthy()
      expect(toast!.closest('.ui-prompt-overlay')).not.toBeNull()
    })
  })

  it('is matched by the descendant rule that puts it under the question', async () => {
    render(() => (
      <>
        <Prompt open ariaLabel="Password" onClose={() => undefined} actions={null}>
          Secret
        </Prompt>
        <ToastHost labels={toastHostLabels()} />
      </>
    ))

    showToast({ level: 'warning', message: 'Careful.' })

    await vi.waitFor(() => {
      const overlay = document.querySelector('.ui-prompt-overlay')
      expect(overlay).not.toBeNull()
      // THE RULE prompt.css ACTUALLY CARRIES must reach this element. Solid's
      // `<Portal mount>` inserts a wrapper `<div>`, so the host is a
      // GRANDCHILD: `.ui-prompt-overlay > .ui-toast-host` matched nothing,
      // the host kept toast.css's z-index 300, and the toast covered the
      // answer buttons (the review's blocker).
      expect(document.querySelector('.ui-prompt-overlay .ui-toast-host')).not.toBeNull()
      expect(document.querySelector('.ui-prompt-overlay > .ui-toast-host')).toBeNull()
    })
  })

  // ── Layering: the reported bug, in a test ────────────────────────────
  // A Prompt is a plain div in the normal layer, while Dialog uses
  // showModal() and renders in the browser's top layer — which is above
  // every z-index in the normal layer by definition. A prompt opened while
  // a dialog is up therefore painted UNDER the dialog's backdrop: the user
  // saw the dialog, heard the prompt, and could not type. Being above a
  // top-layer element is not a number, it is a parent — so the prompt must
  // render as a child of the topmost open overlay, exactly like the
  // connection editor's own password prompt, which is a DOM child of the
  // dialog and appears correctly.

  it('renders inside the topmost open overlay, so a dialog never covers it', () => {
    const [open, setOpen] = createSignal(false)
    const { container } = render(() => (
      <>
        <Dialog
          open
          onClose={() => undefined}
          closeAria="Close dialog"
          closeTitle="Close"
          title="New Connection"
        >
          Body
        </Dialog>
        <Prompt open={open()} ariaLabel="Password" onClose={() => setOpen(false)} actions={null}>
          Secret
        </Prompt>
      </>
    ))

    // The dialog registered itself while the prompt was closed. Opening the
    // prompt now must place it inside the dialog element.
    setOpen(true)

    const overlay = container.querySelector('.ui-prompt-overlay')
    expect(overlay).toBeTruthy()
    expect(overlay!.closest('dialog.nocx-dialog')).not.toBeNull()
  })

  it('renders in place when no overlay is open', () => {
    const [open, setOpen] = createSignal(false)
    const { container } = render(() => (
      <Prompt open={open()} ariaLabel="Password" onClose={() => setOpen(false)} actions={null}>
        Secret
      </Prompt>
    ))

    setOpen(true)
    expect(container.querySelector('.ui-prompt-overlay')).toBeTruthy()
    expect(container.querySelector('.ui-prompt-overlay')!.closest('dialog')).toBeNull()
  })

  // Moving the prompt inside the dialog puts its scrim on top of the dialog's
  // own, so one mousedown lands on both. Dismissing "which passphrase?" must
  // not take the connection editor that asked for it down with it — the same
  // exemption the toast host already has, for the same reason.
  it('dismissing a hosted prompt leaves the dialog beneath it open', () => {
    const [open, setOpen] = createSignal(false)
    const onDialogClose = vi.fn()
    const { container } = render(() => (
      <>
        <Dialog
          open
          onClose={onDialogClose}
          closeAria="Close dialog"
          closeTitle="Close"
          title="New Connection"
        >
          Body
        </Dialog>
        <Prompt open={open()} ariaLabel="Password" onClose={() => setOpen(false)} actions={null}>
          Secret
        </Prompt>
      </>
    ))
    setOpen(true)

    const overlay = container.querySelector('.ui-prompt-overlay')!
    // Real coordinates: the dialog's light dismiss compares against the
    // panel's box and ignores a 0,0 click as keyboard-activated.
    fireEvent.mouseDown(overlay, { clientX: 5, clientY: 5 })

    expect(container.querySelector('.ui-prompt-overlay')).toBeNull()
    expect(onDialogClose).not.toHaveBeenCalled()
  })

  // The prompt's element is appended into the dialog, so it no longer sits
  // where Solid put it. Closing must still remove it — a detached overlay
  // would sit over the app forever, invisible to the stack that popped it.
  it('removes a hosted prompt from the dialog when it closes', () => {
    const [open, setOpen] = createSignal(false)
    render(() => (
      <>
        <Dialog
          open
          onClose={() => undefined}
          closeAria="Close dialog"
          closeTitle="Close"
          title="New Connection"
        >
          Body
        </Dialog>
        <Prompt open={open()} ariaLabel="Password" onClose={() => setOpen(false)} actions={null}>
          Secret
        </Prompt>
      </>
    ))

    setOpen(true)
    expect(document.querySelector('.ui-prompt-overlay')).toBeTruthy()
    setOpen(false)
    expect(document.querySelector('.ui-prompt-overlay')).toBeNull()
  })

  // ── Surviving the overlay it is hosted in, not with it ────────────────
  // The connection overlay is a modal <dialog> that closes ITSELF the moment
  // the socket comes up (ui/connection-overlay.tsx), and a prompt raised while
  // it was up is a DOM child of it. A closed <dialog> is `display: none` in
  // every browser, so the prompt went off the screen with the connection
  // screen, still `open` and still on the overlay stack — a person who was
  // asked for their vault passphrase on the first connection after an upgrade
  // watched the question vanish before they could answer it (nocx-1ebrs.7).
  //
  // Being above an overlay is parentage, so the prompt has to be able to
  // change parents. It belongs to the next host below it, and to its own place
  // when there is none.
  it('stays on screen when the overlay it is hosted in closes', () => {
    // The order is the real one: the overlay is up first (the connection
    // screen, for the startup minimum), and the prompt is raised over it.
    const [dialogOpen, setDialogOpen] = createSignal(true)
    const [promptOpen, setPromptOpen] = createSignal(false)
    const { container } = render(() => (
      <>
        <Dialog
          open={dialogOpen()}
          onClose={() => setDialogOpen(false)}
          closeAria="Close dialog"
          closeTitle="Close"
          title="Connection"
        >
          Body
        </Dialog>
        <Prompt
          open={promptOpen()}
          ariaLabel="Unlock the vault"
          onClose={() => setPromptOpen(false)}
          actions={null}
        >
          <input />
        </Prompt>
      </>
    ))
    setPromptOpen(true)

    expect(container.querySelector('.ui-prompt-overlay')!.closest('dialog')).not.toBeNull()

    setDialogOpen(false)

    const prompt = document.querySelector('.ui-prompt-overlay')
    expect(prompt).toBeTruthy()
    // Not left inside a dialog that is closed: `dialog:not([open])` is
    // display:none, so anything inside it is off the screen.
    expect(prompt!.closest('dialog:not([open])')).toBeNull()
    expect(document.querySelector('.ui-prompt input')).toBeTruthy()
  })

  it('keeps what was typed when its host goes away', () => {
    const [dialogOpen, setDialogOpen] = createSignal(true)
    const [promptOpen, setPromptOpen] = createSignal(false)
    render(() => (
      <>
        <Dialog
          open={dialogOpen()}
          onClose={() => setDialogOpen(false)}
          closeAria="Close dialog"
          closeTitle="Close"
          title="Connection"
        >
          Body
        </Dialog>
        <Prompt
          open={promptOpen()}
          ariaLabel="Unlock the vault"
          onClose={() => setPromptOpen(false)}
          actions={null}
        >
          <input />
        </Prompt>
      </>
    ))
    setPromptOpen(true)
    expect(document.querySelector('.ui-prompt-overlay')!.closest('dialog')).not.toBeNull()

    const field = document.querySelector('.ui-prompt input') as HTMLInputElement
    field.value = 'a passphrase'
    setDialogOpen(false)

    expect(document.querySelector('.ui-prompt input')).toBe(field)
    expect((document.querySelector('.ui-prompt input') as HTMLInputElement).value).toBe(
      'a passphrase',
    )
  })

  // Closing the prompt must hand the keyboard back to the dialog it
  // interrupted. It landed on <body> instead: the overlay stack skipped its
  // focus return whenever the previous focus was inside an open dialog, on the
  // assumption that the browser would do it — which is true when a <dialog>
  // closes and false for a plain div.
  it('returns focus into the dialog it was raised over', () => {
    vi.useFakeTimers()
    const [open, setOpen] = createSignal(false)
    render(() => (
      <>
        <Dialog
          open
          onClose={() => undefined}
          closeAria="Close dialog"
          closeTitle="Close"
          title="New Connection"
        >
          <input id="host-field" />
        </Dialog>
        <Prompt open={open()} ariaLabel="Password" onClose={() => setOpen(false)} actions={null}>
          <input />
        </Prompt>
      </>
    ))
    const field = document.querySelector('#host-field') as HTMLInputElement
    field.focus()
    expect(document.activeElement).toBe(field)

    setOpen(true)
    vi.runAllTimers()
    setOpen(false)
    vi.runAllTimers()

    expect(document.activeElement).toBe(field)
    vi.useRealTimers()
  })

  // The way the vault actually closes its prompts: the owner is unmounted
  // (`<Show when={unlockOpen()}>`), not merely told `open={false}`. Moving the
  // element into the dialog by hand meant Solid removed nothing on unmount and
  // the panel stayed on screen with the overlay entry already popped — the
  // first Escape then did nothing and the second took the dialog with it.
  it('leaves nothing behind when its owner unmounts while open', () => {
    const [mounted, setMounted] = createSignal(true)
    render(() => (
      <>
        <Dialog
          open
          onClose={() => undefined}
          closeAria="Close dialog"
          closeTitle="Close"
          title="New Connection"
        >
          Body
        </Dialog>
        <Show when={mounted()}>
          <Prompt open ariaLabel="Password" onClose={() => undefined} actions={null}>
            Secret
          </Prompt>
        </Show>
      </>
    ))
    expect(document.querySelector('.ui-prompt-overlay')).toBeTruthy()
    expect(stackDepth()).toBe(2)

    setMounted(false)
    expect(document.querySelector('.ui-prompt-overlay')).toBeNull()
    expect(stackDepth()).toBe(1)
  })

  // Escape's other route to the same damage. The browser answers a close
  // request by firing `cancel` at the dialog — the dialog is still the target
  // even when the prompt on top of it is a child of it — so the dialog closed
  // underneath a prompt the user was only trying to dismiss. Dispatching
  // `cancel` is what Escape does; jsdom does not synthesise it from a keydown,
  // so the event is raised directly rather than tested through a key that
  // does nothing here.
  it('ignores the native cancel while a prompt is open above it', () => {
    const [open, setOpen] = createSignal(false)
    const onDialogClose = vi.fn()
    render(() => (
      <>
        <Dialog
          open
          onClose={onDialogClose}
          closeAria="Close dialog"
          closeTitle="Close"
          title="New Connection"
        >
          Body
        </Dialog>
        <Prompt open={open()} ariaLabel="Password" onClose={() => setOpen(false)} actions={null}>
          Secret
        </Prompt>
      </>
    ))
    setOpen(true)

    const dialog = document.querySelector('dialog.nocx-dialog')!
    const cancel = new Event('cancel', { bubbles: false, cancelable: true })
    dialog.dispatchEvent(cancel)

    expect(onDialogClose).not.toHaveBeenCalled()
    expect(cancel.defaultPrevented).toBe(true)

    // …and once the prompt is gone the dialog owns Escape again.
    setOpen(false)
    dialog.dispatchEvent(new Event('cancel', { bubbles: false, cancelable: true }))
    expect(onDialogClose).toHaveBeenCalledOnce()
  })

  it('lays its actions out in one row by default', () => {
    const { container } = render(() => (
      <Prompt open ariaLabel="Password" onClose={() => undefined} actions={null}>
        Secret
      </Prompt>
    ))
    expect(container.querySelector('.ui-prompt__actions')!.getAttribute('data-layout')).toBe('row')
  })

  it('stacks its actions when the caller declares more answers than a line holds', () => {
    const { container } = render(() => (
      <Prompt
        open
        ariaLabel="Password"
        onClose={() => undefined}
        actionsLayout="stacked"
        actions={null}
      >
        Secret
      </Prompt>
    ))
    expect(container.querySelector('.ui-prompt__actions')!.getAttribute('data-layout')).toBe(
      'stacked',
    )
  })
})

/**
 * A prompt taller than the window (nocx-ck02x).
 *
 * The owner could not reach `Deny`: the panel had a width cap and no height
 * cap at all, so a long proposed command ran the facts table past the bottom
 * edge and took the answers with it. What is asserted HERE is the arithmetic
 * and the wiring — jsdom lays nothing out, so the claim "the button is on
 * screen" is not one this file can make. `e2e/prompt-height.spec.ts` makes it,
 * in a browser, against the real stylesheet.
 */
describe('a prompt that does not fit (nocx-ck02x)', () => {
  // ── The arithmetic, on numbers the caller supplies ──────────────────
  // Pure, so it is checkable without a layout engine. The tolerance is one
  // pixel because a scroll container's own numbers are fractional under a
  // non-integer device pixel ratio, and a half-pixel remainder is not "there
  // is more to read".

  it('reports no edge when the content fits', () => {
    expect(overflowEdges({ scrollTop: 0, clientHeight: 400, scrollHeight: 400 })).toEqual({
      start: false,
      end: false,
    })
  })

  it('reports the bottom edge when there is more below', () => {
    expect(overflowEdges({ scrollTop: 0, clientHeight: 400, scrollHeight: 900 })).toEqual({
      start: false,
      end: true,
    })
  })

  it('reports both edges in the middle of a long body', () => {
    expect(overflowEdges({ scrollTop: 250, clientHeight: 400, scrollHeight: 900 })).toEqual({
      start: true,
      end: true,
    })
  })

  it('reports only the top edge at the bottom of a long body', () => {
    expect(overflowEdges({ scrollTop: 500, clientHeight: 400, scrollHeight: 900 })).toEqual({
      start: true,
      end: false,
    })
  })

  it('ignores a sub-pixel remainder at either end', () => {
    expect(overflowEdges({ scrollTop: 0.5, clientHeight: 400, scrollHeight: 400.5 })).toEqual({
      start: false,
      end: false,
    })
  })

  // ── The wiring: the body's own numbers reach the attributes ─────────
  // jsdom reports 0 for every geometry, so the numbers are installed on the
  // element and the body's own scroll event drives the read — the same event
  // a real scroll fires. This proves the measurement is wired to the element
  // the CSS paints; it cannot prove the element ever overflows in a browser.

  const fakeGeometry = (el: HTMLElement, box: ScrollBox) => {
    Object.defineProperty(el, 'scrollTop', { configurable: true, value: box.scrollTop })
    Object.defineProperty(el, 'clientHeight', { configurable: true, value: box.clientHeight })
    Object.defineProperty(el, 'scrollHeight', { configurable: true, value: box.scrollHeight })
  }

  it('marks the bottom edge when the body has more below', () => {
    const { container } = render(() => (
      <Prompt open ariaLabel="Approval" onClose={() => undefined} actions={null}>
        Long body
      </Prompt>
    ))
    const body = container.querySelector<HTMLElement>('.ui-prompt__body')!

    fakeGeometry(body, { scrollTop: 0, clientHeight: 400, scrollHeight: 900 })
    fireEvent.scroll(body)

    expect(body.hasAttribute('data-overflow-end')).toBe(true)
    expect(body.hasAttribute('data-overflow-start')).toBe(false)
  })

  it('moves the mark to the top edge once the body is scrolled to its end', () => {
    const { container } = render(() => (
      <Prompt open ariaLabel="Approval" onClose={() => undefined} actions={null}>
        Long body
      </Prompt>
    ))
    const body = container.querySelector<HTMLElement>('.ui-prompt__body')!

    fakeGeometry(body, { scrollTop: 500, clientHeight: 400, scrollHeight: 900 })
    fireEvent.scroll(body)

    expect(body.hasAttribute('data-overflow-start')).toBe(true)
    expect(body.hasAttribute('data-overflow-end')).toBe(false)
  })

  it('marks nothing on a body that fits — the guard against a fade that lies', () => {
    const { container } = render(() => (
      <Prompt open ariaLabel="Approval" onClose={() => undefined} actions={null}>
        Short body
      </Prompt>
    ))
    const body = container.querySelector<HTMLElement>('.ui-prompt__body')!

    fakeGeometry(body, { scrollTop: 0, clientHeight: 400, scrollHeight: 400 })
    fireEvent.scroll(body)

    expect(body.hasAttribute('data-overflow-start')).toBe(false)
    expect(body.hasAttribute('data-overflow-end')).toBe(false)
  })

  // ── The shape the browser spec reproduces ───────────────────────────
  // e2e/prompt-height.spec.ts builds this markup by hand (it renders no
  // Solid), so a change to the panel's structure that the CSS cap depends on
  // must fail HERE rather than leaving that spec quietly measuring a shape
  // the product no longer has.

  it('renders the panel as title, body and actions, in that order', () => {
    const { container } = render(() => (
      <Prompt
        open
        ariaLabel="Approval"
        title="This action needs your approval"
        onClose={() => undefined}
        actions={<button type="button">Deny</button>}
      >
        Body
      </Prompt>
    ))

    const panel = container.querySelector('.ui-prompt')!
    expect(panel.parentElement!.classList.contains('ui-prompt-overlay')).toBe(true)
    expect(Array.from(panel.children).map((c) => c.className)).toEqual([
      'ui-prompt__title',
      'ui-prompt__body',
      'ui-prompt__actions',
    ])
  })
})

// ── A question that does not own the surface under it ────────────────
//
// The agent approval is answered EITHER by a button or by a message typed
// into the composer the question is about (ADR-anntnxdj decision 4). A scrim
// that swallows the click and a focus guard that takes the keyboard back
// would leave the person with only the buttons, so this variant keeps the
// shell around the question usable.

it('does not own the surface under it when it is not modal', () => {
  const close = vi.fn()
  const { container } = render(() => (
    <Prompt
      open
      modal={false}
      ariaLabel="This action needs your approval"
      placement="top-sheet"
      onClose={close}
      actions={<button type="button">Deny</button>}
    >
      <span>question</span>
    </Prompt>
  ))

  const overlay = container.querySelector('.ui-prompt-overlay')!
  expect(overlay.getAttribute('data-modal')).toBe('false')
  expect(container.querySelector('.ui-prompt')?.getAttribute('aria-modal')).toBe('false')
  // A press on the surface AROUND the question is not a refusal: the person
  // is reaching for the composer, not dismissing what they were asked.
  fireEvent.mouseDown(overlay)
  expect(close).not.toHaveBeenCalled()
  // And Escape pressed out there belongs to whatever they are in.
  fireEvent.keyDown(document, { key: 'Escape' })
  expect(close).not.toHaveBeenCalled()
  // Inside the question it is still the narrowest refusal.
  fireEvent.keyDown(container.querySelector('.ui-prompt')!, { key: 'Escape' })
  expect(close).toHaveBeenCalledOnce()
})

it('owns the surface under it by default', () => {
  const { container } = render(() => (
    <Prompt open ariaLabel="Password" onClose={() => undefined} actions={null}>
      <input />
    </Prompt>
  ))

  expect(container.querySelector('.ui-prompt-overlay')!.hasAttribute('data-modal')).toBe(false)
  expect(container.querySelector('.ui-prompt')?.getAttribute('aria-modal')).toBe('true')
})

// ── THE LAYER, THE COLOUR AND THE ANSWER GRID (ALX-3501 round 4) ─────────
//
// Read off the stylesheet SOURCE, the same way the toast host's offsets are:
// jsdom loads no CSS, so a `getComputedStyle` assertion here would pass
// against a stylesheet that says anything. What a person sees against the
// real window is the design acceptance's check; these lock the three rules
// the acceptance found wrong.
describe('the prompt’s layer, colour and answer grid', () => {
  const CSS = readFileSync('src/styles/components/prompt.css', 'utf8')
  /** The declaration block of exactly this selector — matched with its own
   *  `{`, because `.ui-prompt` is also the prefix of `.ui-prompt-overlay`. */
  const block = (selector: string): string => {
    const open = CSS.indexOf(selector + ' {')
    if (open < 0) throw new Error(`no rule for ${selector}`)
    return CSS.slice(CSS.indexOf('{', open) + 1, CSS.indexOf('}', open))
  }

  it('sits above the notification area and every piece of shell chrome', () => {
    // The toast host is 300 (toast.css); a question a run is suspended on is
    // the topmost thing on the screen, so the layer is named for that.
    expect(block('.ui-prompt-overlay')).toMatch(/z-index:\s*400/)
  })

  it('keeps a notification out of the question’s way', () => {
    // The toast host portals into the topmost overlay, which is this one while
    // a question is open — so the ordering has to be made inside it. A
    // DESCENDANT selector, because Solid's `<Portal>` inserts a wrapper <div>
    // between the overlay and the host; the child form matched nothing and
    // the DOM test beside this one is the half that proves it.
    expect(CSS).toMatch(/\.ui-prompt-overlay\s+\.ui-toast-host\s*\{[^}]*z-index:\s*0/)
    expect(block('.ui-prompt')).toMatch(/z-index:\s*1/)
  })

  it('is a surface, not a darkened canvas — the light themes stay light', () => {
    const panel = block('.ui-prompt')
    expect(panel).toMatch(/background:\s*var\(--color-surface\)/)
    expect(panel).toMatch(/border:\s*1px\s+solid\s+var\(--color-border\)/)
    expect(panel).not.toContain('color-mix(in srgb, var(--color-canvas)')
  })

  it('gives every answer one column, whatever their number', () => {
    const grid = CSS.slice(
      CSS.indexOf(".ui-prompt[data-density='compact'] .ui-prompt__actions > .ui-action-group"),
    )
    expect(grid).toMatch(/grid-auto-flow:\s*column/)
    expect(grid).toMatch(/grid-auto-columns:\s*minmax\(0,\s*1fr\)/)
    // A fixed three columns left a third of the panel empty for two answers.
    expect(grid.slice(0, grid.indexOf('}'))).not.toMatch(/grid-template-columns:\s*repeat\(3/)
  })
})
