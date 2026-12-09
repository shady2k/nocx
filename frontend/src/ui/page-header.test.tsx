// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it, afterEach } from 'vitest'
import { render, screen, cleanup } from '@solidjs/testing-library'
import { PageHeader, type PageHeaderProps } from './page-header'

afterEach(() => cleanup())

function subject(overrides?: Partial<PageHeaderProps>) {
  const props: PageHeaderProps = {
    title: 'Settings',
    ...overrides,
  }
  return render(() => <PageHeader {...props} />)
}

describe('PageHeader', () => {
  it('renders the title as an h1', () => {
    subject()
    const heading = screen.getByText('Settings')
    expect(heading.tagName).toBe('H1')
  })

  it('renders the description when provided', () => {
    subject({ description: 'Configure your terminal' })
    expect(screen.getByText('Configure your terminal')).toBeTruthy()
  })

  it('does not render description when omitted', () => {
    subject()
    expect(screen.queryByText('Configure')).toBeNull()
  })

  it('renders actions when provided', () => {
    subject({ actions: <button>Save</button> })
    expect(screen.getByText('Save')).toBeTruthy()
  })

  it('does not render actions container when omitted', () => {
    const { container } = subject()
    expect(container.querySelector('.ui-page__header-actions')).toBeNull()
  })

  it('applies .ui-page__header class', () => {
    const { container } = subject()
    expect(container.querySelector('.ui-page__header')).not.toBeNull()
  })

  it('renders the meta slot when provided', () => {
    const { container } = subject({ meta: <span class="server-panel__host">host</span> })
    expect(container.querySelector('.ui-page__header-meta')).not.toBeNull()
    expect(container.querySelector('.ui-page__header-meta')!.textContent).toContain('host')
  })

  it('does not render the meta container when omitted', () => {
    const { container } = subject()
    expect(container.querySelector('.ui-page__header-meta')).toBeNull()
  })
})

describe('a bare header is a context bar', () => {
  /** base.css with its comments stripped: a rule is asserted on what it says,
   *  never on what a comment beside it claims. */
  function bareRule(): string {
    const css = readFileSync(
      resolve(import.meta.dirname ?? '.', '../styles/base.css'),
      'utf8',
    ).replace(/\/\*[\s\S]*?\*\//g, '')
    const rule = /\.ui-page__header--bare\s*\{([^}]*)\}/.exec(css)
    expect(rule, 'the bare header has no rule of its own').not.toBeNull()
    return rule![1]
  }

  it('is one chrome strip: a row, the pane context’s height, its own divider', () => {
    // The bare header used to have `flex: 0 0 auto` and nothing else, so the
    // host and its action sat flush against the window edge and the action
    // dropped to a second line (ALX-3291).
    const body = bareRule()
    expect(body).toMatch(/display:\s*flex/)
    expect(body).toMatch(/align-items:\s*center/)
    expect(body).toMatch(/justify-content:\s*space-between/)
    expect(body).toMatch(/min-height:\s*var\(--terminal-context-height\)/)
    expect(body).toMatch(/padding:\s*0 var\(--space-4\)/)
    expect(body).toMatch(/background:\s*var\(--color-terminal-chrome\)/)
    expect(body).toMatch(/border-bottom:\s*1px solid var\(--color-divider\)/)
  })

  it('the context line carries no air of a title, and the actions keep one row', () => {
    const css = readFileSync(
      resolve(import.meta.dirname ?? '.', '../styles/base.css'),
      'utf8',
    ).replace(/\/\*[\s\S]*?\*\//g, '')
    const meta = /\.ui-page__header--bare\s+\.ui-page__header-meta\s*\{([^}]*)\}/.exec(css)
    expect(meta, 'the bare meta line has no rule of its own').not.toBeNull()
    expect(meta![1]).toMatch(/margin:\s*0/)
    const actions = /\.ui-page__header-actions\s*\{([^}]*)\}/.exec(css)
    expect(actions, 'the actions slot has no rule of its own').not.toBeNull()
    expect(actions![1]).toMatch(/flex:\s*0 0 auto/)
  })

  it('keeps the meta left and the actions right, in that reading order', () => {
    const { container } = subject({
      titleHidden: true,
      meta: <span>host</span>,
      actions: <button>To terminal</button>,
    })
    const header = container.querySelector('.ui-page__header--bare')!
    const children = Array.from(header.children).map((child) => child.className)
    expect(children[children.length - 2]).toBe('ui-page__header-meta')
    expect(children[children.length - 1]).toBe('ui-page__header-actions')
  })
})
