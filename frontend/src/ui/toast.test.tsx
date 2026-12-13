// @vitest-environment jsdom
import { describe, expect, it, vi, afterEach, beforeEach } from 'vitest'
import { render, cleanup } from '@solidjs/testing-library'
import { readFileSync } from 'node:fs'
import { ToastHost, showToast, updateToast, dismissToast, clearToasts, toasts } from './toast'
import { toastHostLabels } from '../i18n/kit-labels'

beforeEach(() => {
  vi.useFakeTimers()
})

afterEach(() => {
  clearToasts()
  cleanup()
  vi.useRealTimers()
})

describe('showToast', () => {
  it('queues a toast at the requested level', () => {
    showToast({ level: 'success', message: 'Exported.' })
    expect(toasts()).toHaveLength(1)
    expect(toasts()[0].level).toBe('success')
    expect(toasts()[0].message).toBe('Exported.')
  })

  it('defaults to info', () => {
    showToast({ message: 'Something happened.' })
    expect(toasts()[0].level).toBe('info')
  })

  it('auto-dismisses info and success after their default duration', () => {
    showToast({ level: 'success', message: 'Exported.' })
    vi.advanceTimersByTime(3999)
    expect(toasts()).toHaveLength(1)
    vi.advanceTimersByTime(1)
    expect(toasts()).toHaveLength(0)
  })

  // The rule the whole level table exists for: an error the user was not looking
  // at is an error they never saw.
  it('keeps a danger toast up indefinitely', () => {
    showToast({ level: 'danger', message: 'Export failed.' })
    vi.advanceTimersByTime(10 * 60 * 1000)
    expect(toasts()).toHaveLength(1)
  })

  it('lets an explicit duration override the level default', () => {
    showToast({ level: 'danger', message: 'Export failed.', duration: 1000 })
    vi.advanceTimersByTime(1000)
    expect(toasts()).toHaveLength(0)
  })

  it('lets duration 0 pin a success toast', () => {
    showToast({ level: 'success', message: 'Imported, 3 credentials unmapped.', duration: 0 })
    vi.advanceTimersByTime(60_000)
    expect(toasts()).toHaveLength(1)
  })

  it('stacks several toasts in the order raised', () => {
    showToast({ message: 'first' })
    showToast({ message: 'second' })
    expect(toasts().map((t) => t.message)).toEqual(['first', 'second'])
  })

  it('dismisses one without touching the others', () => {
    const first = showToast({ level: 'danger', message: 'first' })
    showToast({ level: 'danger', message: 'second' })
    dismissToast(first)
    expect(toasts().map((t) => t.message)).toEqual(['second'])
  })
})

// ── ONE ELEMENT PER SAYING (ALX-3501 round 3) ────────────────────────────
//
// A refusal that repeats says the same fact again. A second identical card
// stacks over the work the person is trying to do — the design acceptance saw
// two and three of them on the server panel's tab — so the standing toast
// answers for the repeat. What must not happen is the other half: a repeat
// buying the notice another lifetime, which would keep a stale sentence up
// for as long as something keeps failing.
describe('the same saying is one toast', () => {
  it('does not add a second element for the same words at the same level', () => {
    const first = showToast({ level: 'danger', message: 'Could not open the panel' })
    const second = showToast({ level: 'danger', message: 'Could not open the panel' })
    expect(toasts()).toHaveLength(1)
    // The caller gets the standing toast's id, so a later `dismissToast` or
    // `updateToast` on the answer it was given reaches the element on screen.
    expect(second).toBe(first)
  })

  it('neither stacks nor extends the standing toast’s life', () => {
    // `danger` is sticky, so the level that measures a lifetime is `success`.
    showToast({ level: 'success', message: 'Exported.' })
    vi.advanceTimersByTime(3_000)
    // Said again with a second left: the original timer still takes it at 4 s.
    showToast({ level: 'success', message: 'Exported.' })
    expect(toasts()).toHaveLength(1)
    vi.advanceTimersByTime(999)
    expect(toasts()).toHaveLength(1)
    vi.advanceTimersByTime(1)
    expect(toasts()).toHaveLength(0)
  })

  it('keeps the same words at a different level as two notifications', () => {
    // The level is the tone, and the tone is what the person reads it as.
    showToast({ level: 'warning', message: 'Reconnecting' })
    showToast({ level: 'danger', message: 'Reconnecting' })
    expect(toasts()).toHaveLength(2)
  })

  it('keeps the same words with different buttons as two notifications', () => {
    // A toast is something to ACT ON as well as to read: a live offer must not
    // be suppressed because a differently-buttoned sentence is already up.
    showToast({
      level: 'danger',
      message: 'Could not save',
      actions: [{ label: 'Retry', onClick: () => {} }],
    })
    showToast({
      level: 'danger',
      message: 'Could not save',
      actions: [{ label: 'Open folder', onClick: () => {} }],
    })
    expect(toasts()).toHaveLength(2)
  })
})

describe('ToastHost', () => {
  it('renders each toast with its level on the element', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    showToast({ level: 'warning', message: 'Passphrase is required.' })
    const toast = container.querySelector('.ui-toast')
    expect(toast?.getAttribute('data-level')).toBe('warning')
    expect(toast?.querySelector('.ui-toast__message')?.textContent).toBe('Passphrase is required.')
  })

  it('removes a toast from the DOM when its close button is clicked', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    showToast({ level: 'danger', message: 'Export failed.' })
    const close = container.querySelector('.ui-toast button') as HTMLButtonElement
    close.click()
    expect(container.querySelector('.ui-toast')).toBeNull()
  })

  it('announces politely rather than interrupting', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    const host = container.querySelector('.ui-toast-host')
    expect(host?.getAttribute('aria-live')).toBe('polite')
  })
})

// ── One toast per event (nocx-aua3h) ────────────────────────────────────
//
// Two reports about the SAME session's lifecycle are not two notifications —
// the second supersedes the first, and a stack of them makes a person read
// the history of a state instead of its current value.
describe('showToast with a key', () => {
  it('replaces the toast already standing under the same key', () => {
    showToast({ level: 'warning', message: 'Session is reconnecting', key: 'session-lifecycle:s1' })
    showToast({ level: 'success', message: 'Session ended', key: 'session-lifecycle:s1' })
    expect(toasts()).toHaveLength(1)
    expect(toasts()[0].message).toBe('Session ended')
  })

  it('leaves other keys, and keyless toasts, alone', () => {
    showToast({ message: 'ordinary' })
    showToast({ message: 'first session', key: 'session-lifecycle:s1' })
    showToast({ message: 'second session', key: 'session-lifecycle:s2' })
    expect(toasts().map((t) => t.message)).toEqual(['ordinary', 'first session', 'second session'])
  })

  it('treats an empty key as independent notifications', () => {
    showToast({ message: 'first', key: '' })
    showToast({ message: 'second', key: '' })
    expect(toasts().map((toast) => toast.message)).toEqual(['first', 'second'])
  })

  it('takes the superseded toast’s timer with it', () => {
    showToast({ level: 'success', message: 'first', key: 'session-lifecycle:s1' })
    showToast({ level: 'success', message: 'second', key: 'session-lifecycle:s1' })
    // The first toast's timer would have dismissed id 1 at 4 s; the store holds
    // only the second, and it is still there just before its own deadline.
    vi.advanceTimersByTime(3999)
    expect(toasts()).toHaveLength(1)
    expect(toasts()[0].message).toBe('second')
    vi.advanceTimersByTime(1)
    expect(toasts()).toHaveLength(0)
  })
})

// ── The column sits under the strip (nocx-aua3h) ─────────────────────────
//
// Read off the stylesheet SOURCE for the same reason the rail assertions
// below do: jsdom loads no CSS, so only the rule itself can be checked.
describe('the notification area sits under the tab strip', () => {
  const CSS = readFileSync('src/styles/components/toast.css', 'utf8')

  const host = (): string => {
    const open = CSS.indexOf('.ui-toast-host')
    return CSS.slice(CSS.indexOf('{', open) + 1, CSS.indexOf('}', open))
  }

  it('anchors to the top, clear of the strip and the pane context band, and not to the bottom', () => {
    // The band is Band 1: the server panel's `[To terminal]` and the Monitor's
    // range switch. A toast that stopped at the strip covered exactly those
    // (ALX-3501 round 3).
    expect(host()).toMatch(
      /top:\s*calc\(var\(--tab-height\)\s*\+\s*var\(--terminal-context-height\)\s*\+\s*var\(--space-3\)\)/,
    )
    expect(host()).toMatch(/bottom:\s*auto/)
  })

  it('has one fixed column width instead of hugging each message', () => {
    expect(host()).toMatch(
      /width:\s*min\(380px,\s*calc\(100vw - var\(--activity-bar-width\) - var\(--space-8\)\)\)/,
    )
  })
})

// ── The notification area clears the activity bar (nocx-u5zoc) ────────────
//
// The host is fixed to the viewport's bottom-right corner. Once the activity
// bar is on the trailing edge, that corner is the rail's bottom zone — the
// API workbench and Settings buttons — and a `danger` toast is sticky, so it
// would sit on two global actions until dismissed.
//
// Read off the stylesheet SOURCE because jsdom loads no CSS: a
// getComputedStyle assertion here would pass against a stylesheet that says
// anything at all. Same reason sidebar.test.tsx reads its file. What a user
// can see is asserted in a real browser by
// e2e/toast-clears-activity-bar.spec.ts — this pair is the ratchet against
// somebody re-hardcoding the number, not the proof that the layout is right.
describe('the notification area clears the activity bar', () => {
  const TOAST_CSS = readFileSync('src/styles/components/toast.css', 'utf8')
  const TOKENS_CSS = readFileSync('src/styles/tokens.css', 'utf8')

  it('offsets its right edge by the rail width rather than hugging the corner', () => {
    expect(TOAST_CSS).toMatch(
      /\.ui-toast-host\s*\{[^}]*right:\s*calc\(var\(--space-4\)\s*\+\s*var\(--activity-bar-width\)\)/,
    )
  })

  it('the rail width is a token, so the two rules cannot drift apart', () => {
    // 56px since the mockup-decision-record pass (round 2, nocx-9bpeq.23):
    // was 48px until the activity rail scaled up with the tab strip.
    expect(TOKENS_CSS).toMatch(/--activity-bar-width:\s*56px/)
  })
})

// ── Typed actions and a link (nocx-1ebrs.54) ─────────────────────────────
//
// An update toast must offer what it announces: a Release notes link and
// Install now / Later actions. That capability belongs to the KIT — a caller
// hand-rolling its own button row inside a toast would be a second
// vocabulary for one concept, exactly what this kit exists to prevent. These
// assert the capability the way a caller reaches it: the options are typed
// on showToast, the actions are real kit Buttons, and activating one both
// runs the caller's handler and dismisses the toast — a toast whose Later
// leaves the toast up would make the label a lie.
describe('showToast with actions and a link', () => {
  it.each(['resolve', 'reject', 'throw'])(
    'hands link activation synchronously to the opener: %s',
    async (outcome) => {
      const error = new Error('browser refused /private/path')
      const open = vi.fn<(url: string) => Promise<void>>().mockImplementation(() => {
        if (outcome === 'throw') throw error
        return outcome === 'reject' ? Promise.reject(error) : Promise.resolve()
      })
      const reportError = vi.fn()
      const { container } = render(() => (
        <ToastHost labels={toastHostLabels()} openUrl={open} onOpenUrlError={reportError} />
      ))
      showToast({
        message: 'Update available',
        link: { label: 'Release notes', href: 'https://example.com/notes' },
      })
      const link = container.querySelector('a')!
      const event = new MouseEvent('click', { bubbles: true, cancelable: true })
      link.dispatchEvent(event)
      expect(event.defaultPrevented).toBe(true)
      expect(open).toHaveBeenCalledWith('https://example.com/notes')
      await Promise.resolve()
      if (outcome === 'resolve') expect(toasts()).toHaveLength(1)
      else {
        expect(toasts()).toHaveLength(2)
        expect(toasts()[1].level).toBe('danger')
        expect(toasts()[1].message).toContain('The browser could not be opened.')
        expect(toasts()[1].message).not.toContain('/private/path')
        expect(reportError).toHaveBeenCalledWith(error)
      }
    },
  )

  it('renders the link as an anchor to where it points', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    showToast({
      message: 'nocx 0.7.0 is available',
      link: { label: 'Release notes', href: 'https://example.com/notes' },
    })
    const link = container.querySelector('.ui-toast__link') as HTMLAnchorElement
    expect(link).not.toBeNull()
    expect(link.getAttribute('href')).toBe('https://example.com/notes')
    expect(link.textContent).toBe('Release notes')
    // Navigation is handed to the injected opener, never the webview.
    expect(link.getAttribute('target')).toBeNull()
  })

  it('renders actions as kit buttons that reach the caller', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    const install = vi.fn()
    const later = vi.fn()
    showToast({
      message: 'nocx 0.7.0 is available',
      actions: [
        { label: 'Install now', onClick: install, variant: 'primary' },
        { label: 'Later', onClick: later },
      ],
    })
    const buttons = [...container.querySelectorAll('.ui-toast button.ui-button')]
    expect(buttons.map((b) => b.textContent)).toEqual(['Install now', 'Later'])
    ;(buttons[1] as HTMLButtonElement).click()
    expect(later).toHaveBeenCalledTimes(1)
    expect(install).not.toHaveBeenCalled()
  })

  it('marks the action a person is meant to press as the toast primary', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    showToast({
      message: 'nocx 0.7.0 is available',
      actions: [
        { label: 'Install now', onClick: () => {}, variant: 'primary' },
        { label: 'Later', onClick: () => {} },
      ],
    })
    const primary = container.querySelector('.ui-toast button.ui-button[data-variant="primary"]')
    expect(primary?.textContent).toBe('Install now')
  })

  it('closes the toast when an action runs, so no action is its own dismiss button too', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    showToast({
      message: 'nocx 0.7.0 is available',
      actions: [{ label: 'Later', onClick: () => {} }],
    })
    ;(container.querySelector('.ui-toast button.ui-button') as HTMLButtonElement).click()
    expect(container.querySelector('.ui-toast')).toBeNull()
    expect(toasts()).toHaveLength(0)
  })
})

// A measure the toast reports while it lasts (nocx-vh2hr.1.25). The bar is the
// kit's ProgressBar — the toast places it and never paints one of its own —
// and the caller's figure is the words beside it, because the kit does not know
// what the numbers count or which language they are read in.
describe('a toast that reports a measure', () => {
  const measure = (value: number, label: string) => ({
    value,
    label,
    ariaLabel: 'Update download',
  })

  it('draws the kit bar with the caller’s figure beside it', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    showToast({ message: 'Downloading nocx 0.9.0…', progress: measure(0.42, '42% · 63 of 150 MB') })
    const bar = container.querySelector('.ui-progress-bar')
    expect(bar).not.toBeNull()
    expect(bar?.getAttribute('role')).toBe('progressbar')
    expect(bar?.getAttribute('aria-label')).toBe('Update download')
    expect(bar?.getAttribute('aria-valuenow')).toBe('42')
    // The measure is the point in a toast, so it is the kit's taller variant;
    // the requirement is only that it IS the kit's bar.
    expect(bar?.getAttribute('data-size')).toBe('md')
    expect(container.querySelector('.ui-toast__figure')?.textContent).toBe('42% · 63 of 150 MB')
  })

  it('moves the same bar when the report is updated in place', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    const id = showToast({ message: 'Downloading…', progress: measure(0.1, '10%') })
    const bar = container.querySelector('.ui-progress-bar')
    expect(updateToast(id, { message: 'Downloading…', progress: measure(0.75, '75%') })).toBe(true)
    // Identity, not equality: a replaced element would restart the bar's
    // transition and re-announce the toast on every tick.
    expect(container.querySelector('.ui-progress-bar')).toBe(bar)
    expect(bar?.getAttribute('aria-valuenow')).toBe('75')
    expect(container.querySelector('.ui-toast__figure')?.textContent).toBe('75%')
    expect(container.querySelector('.ui-toast__message')?.firstChild?.textContent).toBe(
      'Downloading…',
    )
  })

  it('reports false for a toast that is gone rather than raising a new one', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    const id = showToast({ message: 'Downloading…' })
    dismissToast(id)
    expect(updateToast(id, { message: 'Downloading…', progress: measure(0.5, '50%') })).toBe(false)
    expect(container.querySelectorAll('.ui-toast')).toHaveLength(0)
  })

  it('renders no bar for a toast that is only a sentence', () => {
    const { container } = render(() => <ToastHost labels={toastHostLabels()} />)
    showToast({ message: 'Can not reach the release server.' })
    expect(container.querySelector('.ui-progress-bar')).toBeNull()
  })
})
