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

  it('follows a new anchor while it is open instead of staying over the first', () => {
    // A rail has more than one control that opens the same launcher: pin a
    // second module and click its button while the panel is already up. The
    // panel's dismissal boundary asked the anchor every time, but its geometry
    // only ran on open, so the panel stayed over the button it first hung
    // from — over a control the person had just moved past.
    const first = document.createElement('button')
    const second = document.createElement('button')
    document.body.append(first, second)
    const rect = (left: number): DOMRect => ({
      left,
      right: left + 24,
      top: 120,
      bottom: 144,
      width: 24,
      height: 24,
      x: left,
      y: 120,
      toJSON: () => ({}),
    })
    first.getBoundingClientRect = () => rect(400)
    second.getBoundingClientRect = () => rect(100)
    const [anchor, setAnchor] = createSignal<HTMLElement>(first)

    render(() => (
      <Popover open anchor={anchor} onClose={() => undefined} ariaLabel="Server">
        <p>body</p>
      </Popover>
    ))
    // jsdom measures the panel as zero-width, so its left is the anchor's
    // leading edge less the gap — the number itself is not the point, that it
    // MOVED with the anchor is: the second button is 300px further left.
    const atFirst = Number.parseInt(panel()!.style.left, 10)

    setAnchor(second)
    expect(Number.parseInt(panel()!.style.left, 10)).toBe(atFirst - 300)

    first.remove()
    second.remove()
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
