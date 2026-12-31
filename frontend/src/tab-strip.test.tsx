// @vitest-environment jsdom
import { describe, expect, it, afterEach, vi } from 'vitest'
import { cleanup } from '@solidjs/testing-library'
import { HorizontalTabStrip } from './tab-strip'
import type { PaneView, TabStrip } from './tab-strip'

/** Strips this file mounted, released by the hook below. A Solid root left
 *  mounted past its case is one computation that can still run against the
 *  environment after it has gone (nocx-gd87c). */
const mountedStrips: TabStrip[] = []

function mountStrip(strip: TabStrip, container: HTMLElement): void {
  mountedStrips.push(strip)
  strip.mount(container)
}

afterEach(() => {
  for (const strip of mountedStrips.splice(0)) strip.unmount()
  cleanup()
  document.body.innerHTML = ''
})

function makePane(id: number, title: string, tooltip: string): PaneView {
  return {
    id,
    title,
    tooltip,
    // The strip's filter reads the tooltip whether or not a second line is shown,
    // so these fixtures keep it searchable and leave the line itself empty.
    subtitle: '',
    preview: '',
    hasActivity: false,
    agentStatus: null,
    agentSource: null,
    paneId: `pane-${id}`,
    onDisplayChange: null,
  }
}

function mountTopBar() {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const strip = new HorizontalTabStrip()
  mountStrip(strip, container)
  return { strip, container }
}

describe('the snippets action (nocx-d346)', () => {
  // The strip is a presentation port: it reports that the action was picked,
  // nothing more. What opens is the quick-connect palette in its snippets
  // variant — the same surface the key row beside it opens.
  //
  // IT IS A ROW IN THE STRIP'S MENU, in BOTH placements, and it used to be a
  // glyph of its own in each. Five same-weight marks became three (the
  // overview, a new tab, and the caret), and the rest became named rows —
  // which is also what stopped the two placements from meaning different
  // things by the same glyph.
  const pressesOf = (strip: { onSnippets: (() => void) | null }) => {
    let presses = 0
    strip.onSnippets = () => (presses += 1)
    return () => presses
  }

  /** Open the strip's caret menu and hand back its rows. */
  const menuRows = (): HTMLElement[] => {
    document.querySelector<HTMLButtonElement>('[aria-label="More"]')!.click()
    return [...document.querySelectorAll<HTMLElement>('.ui-context-menu__item')]
  }

  const snippetsRow = (): HTMLElement | undefined =>
    menuRows().find((el) => el.textContent?.includes('Snippets'))

  it('the top bar offers it and reports the action', () => {
    const strip = new HorizontalTabStrip()
    const container = document.createElement('div')
    document.body.appendChild(container)
    mountStrip(strip, container)
    const presses = pressesOf(strip)

    const row = snippetsRow()
    expect(row, 'the horizontal strip does not offer snippets').toBeDefined()
    row!.click()

    expect(presses()).toBe(1)
  })

  it('with no callback wired the row is inert rather than broken', () => {
    mountTopBar()
    const row = snippetsRow()!
    expect(() => row.click()).not.toThrow()
  })
})

describe('the new-note row', () => {
  // A note is one keystroke away (⌥⌘N) for somebody who knows the chord, and
  // unreachable for everybody else until they have found the Notes panel. The
  // caret menu is where the strip keeps the actions that have a name instead
  // of a glyph, so it is where "New note" belongs — in BOTH placements, since
  // a row wired onto the first strip and lost on the next one is the failure
  // the snippets row above already records.
  const menuRows = (): HTMLElement[] => {
    document.querySelector<HTMLButtonElement>('[aria-label="More"]')!.click()
    return [...document.querySelectorAll<HTMLElement>('.ui-context-menu__item')]
  }

  const noteRow = (): HTMLElement | undefined =>
    menuRows().find((el) => el.textContent?.includes('New note'))

  it('the top bar offers it and reports the action', () => {
    const strip = new HorizontalTabStrip()
    const container = document.createElement('div')
    document.body.appendChild(container)
    mountStrip(strip, container)
    let presses = 0
    strip.onNewNote = () => (presses += 1)

    const row = noteRow()
    expect(row, 'the horizontal strip does not offer a new note').toBeDefined()
    row!.click()

    expect(presses).toBe(1)
  })

  it('carries no ellipsis, because nothing further is asked', () => {
    mountTopBar()
    // The three rows above it end in one and mean it: each opens a palette or
    // a dialog. This row opens the note itself, and an ellipsis that promises
    // a question nobody is asked is a menu telling a small lie every time.
    expect(noteRow()!.textContent).toContain('New note')
    expect(noteRow()!.textContent).not.toContain('…')
  })

  it('wears a mark of its own rather than the snippets one', () => {
    // One glyph on two rows of one menu is a person pointing at the wrong
    // row: TextQuoteIcon means a saved phrase, and it used to mean a note too.
    mountTopBar()
    const rows = menuRows()
    const note = rows.find((el) => el.textContent?.includes('New note'))!
    const snippets = rows.find((el) => el.textContent?.includes('Snippets'))!
    const pathsOf = (row: HTMLElement) =>
      [...row.querySelectorAll('path')].map((p) => p.getAttribute('d'))

    expect(pathsOf(note).length).toBeGreaterThan(0)
    for (const d of pathsOf(note)) expect(pathsOf(snippets)).not.toContain(d)
  })

  it('with no callback wired the row is inert rather than broken', () => {
    mountTopBar()
    const row = noteRow()!
    expect(() => row.click()).not.toThrow()
  })
})

describe('the actions hold the row still (nocx-4y82c.1.26)', () => {
  const rectOf = (width: number): DOMRect => ({
    width,
    height: 38,
    top: 0,
    left: 0,
    right: width,
    bottom: 38,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  })

  it('pins every tab width while the pointer is on the actions, and restores it after the gesture', async () => {
    const strip = new HorizontalTabStrip()
    const container = document.createElement('div')
    document.body.appendChild(container)
    mountStrip(strip, container)
    const first = makePane(1, '~', '')
    const second = makePane(2, '~', '')
    strip.addPane(first)
    strip.addPane(second)

    const tabs = [...container.querySelectorAll<HTMLElement>('.nocx-tab')]
    expect(tabs).toHaveLength(2)
    for (const tab of tabs) {
      Object.defineProperty(tab, 'getBoundingClientRect', {
        configurable: true,
        value: () => rectOf(184),
      })
    }

    const actions = container.querySelector<HTMLElement>('.tabstrip-actions')
    expect(actions).not.toBeNull()

    // Coming onto the actions pins the row at the widths a click will be
    // measured against.
    actions!.dispatchEvent(new Event('pointerenter'))
    for (const tab of tabs) {
      expect(tab.style.width).toBe('184px')
      expect(tab.style.flex).toBe('0 0 auto')
    }

    // A label that lands while the click is in flight may not re-lay the row:
    // that growth is what moved the + 36px under the pointer in CI.
    strip.refreshPane({ ...second, title: 'a much longer program title' })
    expect(tabs[1].style.width).toBe('184px')

    // The gesture ends, and the held widths go back to the stylesheet.
    window.dispatchEvent(new Event('mouseup'))
    await new Promise((resolve) => setTimeout(resolve, 0))
    for (const tab of tabs) {
      expect(tab.style.width).toBe('')
      expect(tab.style.flex).toBe('')
    }

    // Walking away releases them as well.
    actions!.dispatchEvent(new Event('pointerenter'))
    expect(tabs[0].style.width).toBe('184px')
    actions!.dispatchEvent(new Event('pointerleave'))
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(tabs[0].style.width).toBe('')
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// A STRIP THAT IS GONE DRAWS NOTHING (nocx-gd87c)
//
// `mount` renders a Solid root into the host and hangs three listeners and a
// release timer off it. Nothing unwound them, so a strip replaced by the
// placement setting — or one a test file mounted per case — stayed subscribed
// after its host had been cleared, which is how a store update came to run a
// Solid computation against a document that no longer existed.
// ═══════════════════════════════════════════════════════════════════════════
describe('an unmounted strip releases everything it held (nocx-gd87c)', () => {
  it('takes its rows and its gesture listeners with it', () => {
    const strip = new HorizontalTabStrip()
    const container = document.createElement('div')
    document.body.appendChild(container)
    mountStrip(strip, container)
    const pane = makePane(1, '~', '')
    strip.addPane(pane)
    expect(container.querySelectorAll('.nocx-tab')).toHaveLength(1)

    // A pointer on the actions leaves a release timer and two window
    // listeners behind, and they used to outlive the strip.
    const actions = container.querySelector<HTMLElement>('.tabstrip-actions')
    expect(actions).not.toBeNull()
    actions!.dispatchEvent(new Event('pointerenter'))

    strip.unmount()

    // The root is gone, not merely fenced off by a mounted guard: nothing the
    // strip drew is left in its host.
    expect(container.innerHTML).toBe('')
    // And a later update has nowhere to go.
    strip.addPane(makePane(2, '~', ''))
    strip.refreshPane({ ...pane, title: 'a title that arrives after the window' })
    strip.setActive(2)
    expect(container.innerHTML).toBe('')

    // The gesture's own release finds nothing left to restore.
    window.dispatchEvent(new Event('mouseup'))
    expect(container.innerHTML).toBe('')
  })

  it('cancels the measurement frame it armed and the observers it registered', () => {
    // A frame armed before the teardown is the one piece of work the element
    // cannot take with it: it runs in a later tick, and it measures whatever
    // row the strip owns THEN. The frame is captured rather than run, so the
    // case can show both halves — the cancellation, and the guard that stops
    // a frame which has already left the queue.
    const frames = new Map<number, FrameRequestCallback>()
    let next = 1
    const raf = vi.spyOn(globalThis, 'requestAnimationFrame').mockImplementation((cb) => {
      const id = next++
      frames.set(id, cb)
      return id
    })
    const cancel = vi.spyOn(globalThis, 'cancelAnimationFrame').mockImplementation((id: number) => {
      frames.delete(id)
    })
    try {
      const strip = new HorizontalTabStrip()
      const container = document.createElement('div')
      document.body.appendChild(container)
      mountStrip(strip, container)
      const measured = vi.spyOn(strip as unknown as { updateOverflow(): void }, 'updateOverflow')
      // The premise: mounting really did arm a measurement.
      expect(frames.size).toBe(1)
      const pending = [...frames.values()]

      strip.unmount()

      // The frame is cancelled, not merely ignored…
      expect(cancel).toHaveBeenCalledWith(1)
      expect(frames.size).toBe(0)
      // …and one that was already handed to the browser before the teardown
      // measures nothing.
      for (const frame of pending) frame(0)
      expect(measured).not.toHaveBeenCalled()
    } finally {
      cancel.mockRestore()
      raf.mockRestore()
    }
  })

  it('does not measure when the UI font arrives after the teardown', async () => {
    // `document.fonts` is absent in jsdom, so the case supplies the promise a
    // browser would: it resolves AFTER the strip is gone, which is the whole
    // point — a font that swaps in late must not schedule a measurement of a
    // row nothing owns any more.
    const frames: FrameRequestCallback[] = []
    const raf = vi.spyOn(globalThis, 'requestAnimationFrame').mockImplementation((cb) => {
      frames.push(cb)
      return frames.length
    })
    let resolveFonts: () => void = () => {}
    const fonts = {
      ready: new Promise<void>((resolve) => {
        resolveFonts = resolve
      }),
    }
    Object.defineProperty(document, 'fonts', { configurable: true, value: fonts })
    try {
      const strip = new HorizontalTabStrip()
      const container = document.createElement('div')
      document.body.appendChild(container)
      mountStrip(strip, container)
      // The premise: mounting armed the first paint's measurement.
      expect(frames).toHaveLength(1)
      frames.length = 0

      strip.unmount()
      resolveFonts()
      await Promise.resolve()
      await Promise.resolve()

      expect(frames).toHaveLength(0)
    } finally {
      delete (document as unknown as { fonts?: unknown }).fonts
      raf.mockRestore()
    }
  })

  it('drops the width-freeze fallback when the strip goes away without a mouseup', () => {
    vi.useFakeTimers()
    try {
      const strip = new HorizontalTabStrip()
      const container = document.createElement('div')
      document.body.appendChild(container)
      mountStrip(strip, container)
      strip.addPane(makePane(1, '~', ''))
      const tab = container.querySelector<HTMLElement>('.nocx-tab')!
      Object.defineProperty(tab, 'getBoundingClientRect', {
        configurable: true,
        value: () => ({ width: 184, height: 38 }) as DOMRect,
      })
      const release = vi.spyOn(strip as unknown as { releaseTabWidths(): void }, 'releaseTabWidths')

      container
        .querySelector<HTMLElement>('.tabstrip-actions')!
        .dispatchEvent(new Event('pointerenter'))
      expect(tab.style.width).toBe('184px')

      // The teardown happens with the gesture still open: no mouseup, no
      // pointerleave. Five seconds later the fallback would have run.
      strip.unmount()
      vi.advanceTimersByTime(5000)

      expect(release).not.toHaveBeenCalled()
    } finally {
      vi.useRealTimers()
    }
  })

  it('drops the deferred style write when the strip goes away after a mouseup', () => {
    vi.useFakeTimers()
    try {
      const strip = new HorizontalTabStrip()
      const container = document.createElement('div')
      document.body.appendChild(container)
      mountStrip(strip, container)
      strip.addPane(makePane(1, '~', ''))
      const tab = container.querySelector<HTMLElement>('.nocx-tab')!
      Object.defineProperty(tab, 'getBoundingClientRect', {
        configurable: true,
        value: () => ({ width: 184, height: 38 }) as DOMRect,
      })

      container
        .querySelector<HTMLElement>('.tabstrip-actions')!
        .dispatchEvent(new Event('pointerenter'))
      expect(tab.style.width).toBe('184px')
      // `mouseup` releases in a LATER task, so the write is pending when the
      // strip goes away.
      window.dispatchEvent(new Event('mouseup'))
      strip.unmount()

      vi.advanceTimersByTime(0)

      // The detached rows keep what they were holding; nothing wrote to them
      // after the window that owned them had gone.
      expect(tab.style.width).toBe('184px')
      expect(tab.style.flex).toBe('0 0 auto')
    } finally {
      vi.useRealTimers()
    }
  })

  it('clears onDisplayChange and removes closed rows after a transient peak', () => {
    const { strip, container } = mountTopBar()
    const first = makePane(1, 'shell-1', '~')
    const second: PaneView = {
      ...makePane(2, 'shell-2', '~'),
      adoptable: true,
      onAdopt: vi.fn(),
      onDisplayChange: vi.fn(),
    }

    strip.addPane(first)
    strip.addPane(second)
    expect(container.querySelectorAll('.nocx-tab')).toHaveLength(2)
    expect(container.querySelector('[aria-label="Save as connection"]')).not.toBeNull()

    strip.removePane(second.id)

    expect(second.onDisplayChange).toBeNull()
    expect(container.querySelectorAll('.nocx-tab')).toHaveLength(1)
    expect(container.querySelector('#tab-btn-2')).toBeNull()

    // Reusing the same id after removal starts from a clean display record.
    const replacement = makePane(2, 'fresh', '~')
    strip.addPane(replacement)
    expect(container.querySelectorAll('.nocx-tab')).toHaveLength(2)
    expect(container.querySelector('[aria-label="Save as connection"]')).toBeNull()
  })
})
