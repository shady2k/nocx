// @vitest-environment jsdom
import { describe, expect, it, afterEach } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { render, screen, cleanup } from '@solidjs/testing-library'
import { SidebarView, type SidebarViewProps } from './sidebar-view'

afterEach(() => cleanup())

function subject(overrides?: Partial<SidebarViewProps>) {
  const props: SidebarViewProps = {
    title: 'Explorer',
    children: 'View content',
    ...overrides,
  }
  return render(() => <SidebarView {...props} />)
}

describe('SidebarView', () => {
  it('renders the title as an h2', () => {
    subject()
    const heading = screen.getByText('Explorer')
    expect(heading.tagName).toBe('H2')
  })

  it('renders children in the body', () => {
    subject()
    const body = document.querySelector('.ui-sidebar-view__body')
    expect(body?.textContent).toBe('View content')
  })

  it('renders actions when provided', () => {
    subject({ actions: <button>Collapse</button> })
    expect(screen.getByText('Collapse')).toBeTruthy()
  })

  it('renders filter when provided', () => {
    subject({ filter: <input placeholder="Filter" /> })
    const filter = document.querySelector('.ui-sidebar-view__filter')
    expect(filter).not.toBeNull()
  })

  it('does not render filter row when omitted', () => {
    subject()
    expect(document.querySelector('.ui-sidebar-view__filter')).toBeNull()
  })

  it('applies .ui-sidebar-view class to the root', () => {
    subject()
    expect(document.querySelector('.ui-sidebar-view')).not.toBeNull()
  })

  it('renders header', () => {
    subject()
    expect(document.querySelector('.ui-sidebar-view__header')).not.toBeNull()
  })

  // THE TITLE IS A SENTENCE, NOT A NAME (nocx-gqsk9). The step inspector's
  // header is the first caller whose title nobody abbreviated for it: it is
  // the tool call's own sentence, and it can hold an attachment id or a
  // session name a person wrote.
  it('defaults to the activity-bar register, so every existing panel keeps its look', () => {
    subject()
    const header = document.querySelector('.ui-sidebar-view__header')!
    expect(header.getAttribute('data-title-case')).toBe('uppercase')
  })

  it('carries the natural casing when asked for it', () => {
    subject({ titleCase: 'natural' })
    expect(
      document.querySelector('.ui-sidebar-view__header')!.getAttribute('data-title-case'),
    ).toBe('natural')
  })

  it('places a leading mark before the title', () => {
    subject({ leading: <span data-testid="leading-badge">TOOL</span> })
    const header = document.querySelector('.ui-sidebar-view__header')!
    const leading = header.querySelector('.ui-sidebar-view__leading')!
    expect(leading.textContent).toBe('TOOL')
    // Before the title in document order, so a reader meets the kind first.
    expect(leading.compareDocumentPosition(header.querySelector('h2')!)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    )
  })

  it('states the full title in a tooltip when the visible one may ellipsise', () => {
    subject({ title: 'Read session · mtsvpn', titleTooltip: 'Read session · mtsvpn' })
    expect(document.querySelector('.ui-sidebar-view__header h2')!.getAttribute('title')).toBe(
      'Read session · mtsvpn',
    )
  })

  it('leaves the title in the DOM whole: shortening is the stylesheet’s job', () => {
    const long = 'x'.repeat(200)
    subject({
      title: long,
      actions: <button>Close</button>,
      leading: <span>TOOL</span>,
    })
    expect(document.querySelector('h2')!.textContent).toBe(long)
    expect(screen.getByText('Close')).toBeTruthy()
  })

  // jsdom applies no stylesheet, and the property under test IS the rule: the
  // title gives up room and ellipsises while the action keeps its width. The
  // measured geometry is e2e/step-inspector-header.spec.ts's job.
  it('the title is the flexible part and the action is not', () => {
    const css = readFileSync(
      resolve(import.meta.dirname ?? '.', '../styles/base.css'),
      'utf8',
    ).replace(/\/\*[\s\S]*?\*\//g, '')
    const title = /\.ui-sidebar-view__header > h2\s*\{([^}]*)\}/.exec(css)
    expect(title, 'the header title has no rule of its own').not.toBeNull()
    expect(title![1]).toMatch(/flex:\s*1 1 0/)
    expect(title![1]).toMatch(/min-width:\s*0/)
    expect(title![1]).toMatch(/text-overflow:\s*ellipsis/)
    expect(title![1]).toMatch(/white-space:\s*nowrap/)

    const actions = /\.ui-sidebar-view__actions\s*\{([^}]*)\}/.exec(css)
    expect(actions, 'the actions slot has no rule of its own').not.toBeNull()
    expect(actions![1]).toMatch(/flex:\s*0 0 auto/)

    const header = /\.ui-sidebar-view__header\s*\{([^}]*)\}/.exec(css)
    expect(header![1]).toMatch(/min-width:\s*0/)
  })
})
