// @vitest-environment jsdom
import { describe, expect, it, afterEach } from 'vitest'
import { render, screen, cleanup } from '@solidjs/testing-library'
import { PageSection, type PageSectionProps } from './page-section'

afterEach(() => cleanup())

function subject(overrides?: Partial<PageSectionProps>) {
  const props: PageSectionProps = {
    title: 'Interface',
    children: 'Section content',
    ...overrides,
  }
  return render(() => <PageSection {...props} />)
}

describe('PageSection', () => {
  it('renders the title as an h2', () => {
    subject()
    const heading = screen.getByText('Interface')
    expect(heading.tagName).toBe('H2')
  })

  it('renders children', () => {
    subject()
    expect(screen.getByText('Section content')).toBeTruthy()
  })

  it('renders an id attribute when provided', () => {
    subject({ id: 'interface-section' })
    const section = document.getElementById('interface-section')
    expect(section).not.toBeNull()
    expect(section?.tagName).toBe('SECTION')
  })

  it('does not set id when omitted', () => {
    subject()
    const sections = document.querySelectorAll('section')
    expect(sections.length).toBe(1)
    expect(sections[0].hasAttribute('id')).toBe(false)
  })

  it('uses a <section> element', () => {
    subject()
    const section = document.querySelector('section')
    expect(section).not.toBeNull()
  })

  it('emits its identity and nothing else', () => {
    subject()
    expect(document.querySelector('section')?.getAttribute('class')).toBe('ui-page-section')
  })

  // One explanation for the section beats the same sentence repeated under
  // every row in it — which is what the Vault page did with "Vault is locked."
  describe('description', () => {
    it('states the description above the children when given one', () => {
      subject({ description: 'Unlock the vault to change how it is protected.' })
      const desc = document.querySelector('.ui-page-section__desc')
      expect(desc).not.toBeNull()
      expect(desc!.textContent).toBe('Unlock the vault to change how it is protected.')
      // Above the content, not inside it: it explains the whole section.
      expect(desc!.nextElementSibling?.classList.contains('ui-stack')).toBe(true)
    })

    it('renders no description element when there is none', () => {
      subject()
      expect(document.querySelector('.ui-page-section__desc')).toBeNull()
    })
  })

  describe('actions slot', () => {
    it('renders the actions at the heading, inside it and after the title', () => {
      subject({ actions: <button type="button">Refresh</button> })
      const heading = screen.getByRole('heading', { name: /Interface/ })
      const actions = heading.querySelector('.ui-page-section__actions')
      expect(actions).not.toBeNull()
      expect(actions!.querySelector('button')!.textContent).toBe('Refresh')
      // The title is the heading's own first node, and the actions are
      // BESIDE it rather than folded into it: the heading's text starts with
      // the title, so reading the page list still says "Interface" first.
      expect(heading.firstChild?.textContent).toBe('Interface')
    })

    it('renders no actions wrapper when the slot is absent', () => {
      // An absent slot is an absent box: a column reserved for a control the
      // section cannot offer is dead space on every page that has none.
      subject()
      expect(document.querySelector('.ui-page-section__actions')).toBeNull()
    })

    it('renders no actions wrapper when the slot is null', () => {
      // `null` is the conditional caller's absent value — `<Show>` handing
      // back nothing. The wrapper is drawn on what the slot RESOLVED to, so a
      // null slot cannot leave an empty box behind the way a check against
      // `undefined` did.
      subject({ actions: null })
      expect(document.querySelector('.ui-page-section__actions')).toBeNull()
    })
  })

  describe('divided', () => {
    it('forwards divided prop to inner Stack', () => {
      subject({ divided: true })
      const stack = document.querySelector('.ui-stack')
      expect(stack?.getAttribute('data-divided')).toBe('true')
    })

    it('omits data-divided when divided is not set', () => {
      subject()
      const stack = document.querySelector('.ui-stack')
      expect(stack?.hasAttribute('data-divided')).toBe(false)
    })
  })
})
