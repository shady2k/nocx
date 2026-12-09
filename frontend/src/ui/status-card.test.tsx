// @vitest-environment jsdom
import { describe, expect, it, afterEach } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { render, screen, cleanup, fireEvent } from '@solidjs/testing-library'
import { StatusCard, type StatusCardProps } from './status-card'
import { Button } from './button'

afterEach(() => cleanup())

function subject(overrides?: Partial<StatusCardProps>) {
  const props: StatusCardProps = {
    title: 'Vault is locked',
    ...overrides,
  }
  return render(() => <StatusCard {...props} />)
}

describe('StatusCard', () => {
  it('carries its identity class', () => {
    subject()
    expect(document.querySelector('.ui-status-card')).not.toBeNull()
  })

  it('states the title', () => {
    subject()
    expect(screen.getByText('Vault is locked')).toBeTruthy()
  })

  it('defaults to the neutral tone', () => {
    subject()
    expect(document.querySelector('.ui-status-card')!.getAttribute('data-tone')).toBe('neutral')
  })

  it('carries the tone it is given', () => {
    subject({ tone: 'warning' })
    expect(document.querySelector('.ui-status-card')!.getAttribute('data-tone')).toBe('warning')
  })

  it('omits the description element when there is no description', () => {
    subject()
    expect(document.querySelector('.ui-status-card__desc')).toBeNull()
  })

  it('states the description when given one', () => {
    subject({ description: 'Unlock to use saved passwords.' })
    expect(screen.getByText('Unlock to use saved passwords.')).toBeTruthy()
  })

  it('omits the icon slot entirely when no icon is given, so nothing indents around empty space', () => {
    subject()
    expect(document.querySelector('.ui-status-card__icon')).toBeNull()
  })

  it('renders the icon it is given', () => {
    subject({ icon: <svg data-testid="glyph" /> })
    expect(document.querySelector('.ui-status-card__icon svg')).not.toBeNull()
  })

  // VERBATIM TEXT KEEPS ITS SHAPE. `prose` exists for a description that is
  // somebody else's multi-paragraph writing rather than one authored
  // sentence — the skill audit's model-written report — and the defect it
  // prevents is the component quietly reformatting the thing it was asked to
  // present as written. The attribute is asserted rather than the computed
  // style, because jsdom does not apply the stylesheet and the variance IS
  // the attribute.
  it('marks a description as verbatim prose so its blank lines survive', () => {
    subject({ description: 'first\n\nsecond', prose: true })
    const card = document.querySelector('.ui-status-card')!
    expect(card.getAttribute('data-prose')).toBe('')
    expect(document.querySelector('.ui-status-card__desc')?.textContent).toBe('first\n\nsecond')
  })

  it('carries no prose attribute by default, so an authored sentence is set as one', () => {
    subject({ description: 'one sentence' })
    expect(document.querySelector('.ui-status-card')!.hasAttribute('data-prose')).toBe(false)
  })

  // The card exists to pair a state with the one thing to do about it. A card
  // whose action does not reach its handler announces a problem and offers a
  // remedy that does nothing — worse than announcing nothing.
  it('the action it renders is clickable and reaches its handler', () => {
    let clicked = 0
    subject({
      action: (
        <Button variant="primary" onClick={() => (clicked += 1)}>
          Unlock
        </Button>
      ),
    })
    const button = screen.getByRole('button', { name: 'Unlock' })
    expect((button as HTMLButtonElement).disabled).toBe(false)
    fireEvent.click(button)
    expect(clicked).toBe(1)
  })

  // A BAND, NOT A CARD (nocx-xn63t.6.36). The third state's notice is a strip
  // of the pane it belongs to, and the card's own air below it — which exists
  // because the next thing after a card is unknown — is exactly the empty band
  // the owner photographed above the pane's content. The variance is ONE
  // attribute and the stylesheet answers it: a band is full-bleed and owns no
  // air on the side it is attached by. Asserted on the rule itself because
  // jsdom does not apply the stylesheet, and the property under test IS the
  // rule (the measured geometry is e2e/unreconciled-notice-band.spec.ts's).
  it('is a card by default, so a surface that places one keeps the card', () => {
    subject()
    expect(document.querySelector('.ui-status-card')!.hasAttribute('data-band')).toBe(false)
  })

  it('carries the band variance when it is asked for', () => {
    subject({ band: true })
    expect(document.querySelector('.ui-status-card')!.getAttribute('data-band')).toBe('')
  })

  it('stacks several actions under the sentence when the caller says so', () => {
    // Two buttons beside a 32rem card squeeze the very sentence that explains
    // them into a five-line column (ALX-3291). `stacked` is the caller's
    // declaration — the kit cannot count what a slot holds — and the CSS puts
    // the actions on a row of their own.
    subject({
      actionsLayout: 'stacked',
      action: (
        <>
          <Button variant="primary" size="sm" onClick={() => undefined}>
            Retry
          </Button>
          <Button variant="ghost" size="sm" onClick={() => undefined}>
            Close tab
          </Button>
        </>
      ),
    })
    expect(document.querySelector('.ui-status-card')!.getAttribute('data-actions-layout')).toBe(
      'stacked',
    )
    const css = readFileSync(
      resolve(import.meta.dirname ?? '.', '../styles/components/status-card.css'),
      'utf8',
    ).replace(/\/\*[\s\S]*?\*\//g, '')
    const rule = /\.ui-status-card\[data-actions-layout='stacked'\]\s*\{([^}]*)\}/.exec(css)
    expect(rule, 'the stacked variance has no rule of its own').not.toBeNull()
    expect(rule![1]).toMatch(/flex-wrap:\s*wrap/)
    const action =
      /\.ui-status-card\[data-actions-layout='stacked'\]\s+\.ui-status-card__action\s*\{([^}]*)\}/.exec(
        css,
      )
    expect(action, 'the stacked action row has no rule of its own').not.toBeNull()
    expect(action![1]).toMatch(/flex-basis:\s*100%/)
    expect(action![1]).toMatch(/margin-left:\s*0/)
  })

  it('keeps the inline action row by default', () => {
    subject({
      action: (
        <Button variant="primary" onClick={() => undefined}>
          Unlock
        </Button>
      ),
    })
    expect(document.querySelector('.ui-status-card')!.hasAttribute('data-actions-layout')).toBe(
      false,
    )
  })

  it('the band rule gives up the rounded box and the air below it', () => {
    const css = readFileSync(
      resolve(import.meta.dirname ?? '.', '../styles/components/status-card.css'),
      'utf8',
    ).replace(/\/\*[\s\S]*?\*\//g, '')
    const rule = /\.ui-status-card\[data-band\]\s*\{([^}]*)\}/.exec(css)
    expect(rule, 'the band variance has no rule of its own').not.toBeNull()
    const body = rule![1]
    expect(body).toMatch(/margin-bottom:\s*0/)
    expect(body).toMatch(/border-radius:\s*0/)
    // THE SEAM UNDER IT COMES BACK (nocx-61bl1): a band is attached to the
    // content below, and with no bottom edge the card and the terminal ran
    // together — a failed pane looked like a pane whose first line is red.
    expect(body).toMatch(/border-bottom:\s*1px solid var\(--color-divider\)/)
    // The tone's leading edge is the one part of the frame that carries a
    // fact, so the band gives up the other three sides and never the left: a
    // `border:` shorthand here would drop the colour the tone rules set.
    expect(body).not.toMatch(/(^|[^-])border\s*:/)
  })

  // COMPACT — THE CARD INSIDE A NARROW PANEL (nocx-gqsk9). The step inspector
  // shows a card under a tab on a 240px panel; the page density spent its air
  // on a panel a person is scanning.
  it('is a page-density card by default', () => {
    subject()
    expect(document.querySelector('.ui-status-card')!.hasAttribute('data-density')).toBe(false)
  })

  it('carries the compact density when it is asked for, and keeps its tone', () => {
    subject({ density: 'compact', tone: 'danger' })
    const card = document.querySelector('.ui-status-card')!
    expect(card.getAttribute('data-density')).toBe('compact')
    expect(card.getAttribute('data-tone')).toBe('danger')
  })

  it('the compact rule is less air than the base rule, never a different card', () => {
    const css = readFileSync(
      resolve(import.meta.dirname ?? '.', '../styles/components/status-card.css'),
      'utf8',
    ).replace(/\/\*[\s\S]*?\*\//g, '')
    const rule = /\.ui-status-card\[data-density='compact'\]\s*\{([^}]*)\}/.exec(css)
    expect(rule, 'the compact density has no rule of its own').not.toBeNull()
    expect(rule![1]).toMatch(/padding:\s*var\(--space-2\) var\(--space-3\)/)
    expect(rule![1]).toMatch(/gap:\s*var\(--space-2\)/)
    // The frame and the tone's edge stay the component's: a density that
    // repainted them would be a second card.
    expect(rule![1]).not.toMatch(/(^|[^-])border\s*:/)
    expect(rule![1]).not.toMatch(/background\s*:/)
  })
})
