// @vitest-environment jsdom
import { describe, expect, it, afterEach } from 'vitest'
import { readFileSync } from 'node:fs'
import { render, screen, cleanup } from '@solidjs/testing-library'
import { EmptyState, type EmptyStateProps } from './empty-state'

afterEach(() => cleanup())

function subject(overrides?: Partial<EmptyStateProps>) {
  const props: EmptyStateProps = {
    title: 'No connections yet',
    ...overrides,
  }
  return render(() => <EmptyState {...props} />)
}

describe('EmptyState', () => {
  it('renders the title', () => {
    subject()
    expect(screen.getByText('No connections yet')).toBeTruthy()
  })

  it('renders description when provided', () => {
    subject({ description: 'Click "+ New connection" to add one.' })
    expect(screen.getByText('Click "+ New connection" to add one.')).toBeTruthy()
  })

  it('does not render description when omitted', () => {
    subject()
    expect(document.querySelector('.ui-empty-state__desc')).toBeNull()
  })

  it('renders action when provided', () => {
    subject({ action: <button>New connection</button> })
    expect(screen.getByText('New connection')).toBeTruthy()
  })

  it('can stack content and a button in the action slot', () => {
    subject({ actionsLayout: 'stacked', action: <button>Cancel</button> })
    const slot = screen.getByRole('button', { name: 'Cancel' }).parentElement
    expect(slot?.getAttribute('data-actions-layout')).toBe('stacked')
  })

  it('does not render action container when no action', () => {
    subject()
    expect(document.querySelector('.ui-empty-state__action')).toBeNull()
  })

  // A wall of text in the middle of an empty page reads as something that
  // failed to load. A glyph above it says the emptiness is the message.
  it('renders the icon it is given, above the title', () => {
    subject({ icon: <svg /> })
    const icon = document.querySelector('.ui-empty-state__icon')
    expect(icon).not.toBeNull()
    expect(icon!.querySelector('svg')).not.toBeNull()
    expect(icon!.nextElementSibling?.classList.contains('ui-empty-state__title')).toBe(true)
  })

  it('does not render an icon slot when there is no icon', () => {
    subject()
    expect(document.querySelector('.ui-empty-state__icon')).toBeNull()
  })

  // Identity, not passthrough. The old case asserted that a caller's class was
  // merged in; the `class` prop is gone (§3.6), so what matters now is that the
  // element names itself and nothing else — a stray class here would mean some
  // caller had found a way back in.
  it('emits its identity and nothing else', () => {
    subject()
    const el = document.querySelector('.ui-empty-state')
    expect(el).not.toBeNull()
    expect(el!.getAttribute('class')).toBe('ui-empty-state')
  })
})

// ── THE DESCRIPTION HAS ONE MEASURE (ALX-3501 round 3) ───────────────────
//
// Read off the stylesheet SOURCE, for the reason the toast host's offset is
// read the same way: jsdom loads no CSS, so a `getComputedStyle` assertion
// would pass against a stylesheet that says anything at all. What a person
// sees is the design acceptance on the live candidate; this is the ratchet
// against somebody deleting the measure.
describe('the empty-state description keeps to one measure', () => {
  const CSS = readFileSync('src/styles/components/empty-state.css', 'utf8')
  const desc = (): string => {
    const open = CSS.indexOf('.ui-empty-state__desc')
    return CSS.slice(CSS.indexOf('{', open) + 1, CSS.indexOf('}', open))
  }

  it('is 60ch wide at most — the same measure StatusCard’s description uses', () => {
    expect(desc()).toMatch(/max-width:\s*60ch/)
    // The kit must not grow a second idea of "one line of prose".
    const STATUS_CARD = readFileSync('src/styles/components/status-card.css', 'utf8')
    const statusDesc = STATUS_CARD.slice(
      STATUS_CARD.indexOf('.ui-status-card__desc'),
      STATUS_CARD.indexOf('}', STATUS_CARD.indexOf('.ui-status-card__desc')),
    )
    expect(statusDesc).toMatch(/max-width:\s*60ch/)
  })
})
