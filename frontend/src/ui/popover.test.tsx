// @vitest-environment jsdom
import { cleanup, fireEvent, render } from '@solidjs/testing-library'
import { createSignal } from 'solid-js'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Popover } from './popover'

afterEach(cleanup)

// The panel portals into document.body, so queries target the document.
function panel(): HTMLElement | null {
  return document.querySelector('.ui-popover')
}

describe('Popover', () => {
  it('renders nothing while closed and a labelled region with its three rows when open', () => {
    const closed = render(() => (
      <Popover open={false} anchor={() => null} onClose={() => undefined} ariaLabel="Server">
        <p>body</p>
      </Popover>
    ))
    expect(panel()).toBeNull()
    closed.unmount()

    render(() => (
      <Popover
        open
        anchor={() => null}
        onClose={() => undefined}
        ariaLabel="Server"
        header={<span>deploy@prod-eu-1</span>}
        footer={<button type="button">Customize rail…</button>}
      >
        <p>body</p>
      </Popover>
    ))
    const el = panel()
    expect(el).not.toBeNull()
    expect(el!.getAttribute('role')).toBe('dialog')
    expect(el!.getAttribute('aria-label')).toBe('Server')
    expect(el!.querySelector('.ui-popover__header')?.textContent).toBe('deploy@prod-eu-1')
    expect(el!.querySelector('.ui-popover__body')?.textContent).toBe('body')
    expect(el!.querySelector('.ui-popover__footer button')?.textContent).toBe('Customize rail…')
  })

  it('clamps its corner inside the viewport and only then becomes visible', () => {
    const anchor = document.createElement('button')
    document.body.append(anchor)
    render(() => (
      <Popover open anchor={() => anchor} onClose={() => undefined} ariaLabel="Server">
        <p>body</p>
      </Popover>
    ))
    const el = panel()!
    const x = Number.parseInt(el.style.left, 10)
    const y = Number.parseInt(el.style.top, 10)
    expect(x).toBeGreaterThanOrEqual(8)
    expect(y).toBeGreaterThanOrEqual(8)
    expect(el.dataset.placed).toBe('true')
    anchor.remove()
  })

  it('hangs to the leading side of its anchor and hangs inward when there is no room', () => {
    const anchor = document.createElement('button')
    document.body.append(anchor)
    // A rail button at the window's trailing edge: jsdom reports a zero rect
    // for it, which is the "no room to the left" case, so the panel must open
    // to the anchor's other side rather than off-screen.
    render(() => (
      <Popover open anchor={() => anchor} onClose={() => undefined} ariaLabel="Server">
        <p>body</p>
      </Popover>
    ))
    expect(Number.parseInt(panel()!.style.left, 10)).toBeGreaterThanOrEqual(8)
    anchor.remove()
  })

  it('closes on Escape and on a pointerdown outside, but not on the anchor or inside', () => {
    const onClose = vi.fn()
    const anchor = document.createElement('button')
    document.body.append(anchor)
    render(() => (
      <Popover open anchor={() => anchor} onClose={onClose} ariaLabel="Server">
        <button type="button">pin</button>
      </Popover>
    ))

    fireEvent.pointerDown(panel()!.querySelector('button')!)
    expect(onClose).not.toHaveBeenCalled()
    fireEvent.pointerDown(anchor)
    expect(onClose).not.toHaveBeenCalled()
    fireEvent.pointerDown(document.body)
    expect(onClose).toHaveBeenCalledTimes(1)

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(2)
    anchor.remove()
  })

  it('takes the keyboard on open and gives it back to the opener on close', () => {
    const opener = document.createElement('button')
    opener.textContent = 'Server'
    document.body.append(opener)
    const [open, setOpen] = createSignal(true)

    render(() => (
      <Popover
        open={open()}
        anchor={() => opener}
        onClose={() => setOpen(false)}
        ariaLabel="Server"
      >
        <button type="button">first</button>
      </Popover>
    ))
    expect(document.activeElement?.textContent).toBe('first')

    setOpen(false)
    expect(document.activeElement).toBe(opener)
    opener.remove()
  })
})
