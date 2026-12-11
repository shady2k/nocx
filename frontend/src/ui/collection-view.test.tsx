// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { cleanup, fireEvent, render } from '@solidjs/testing-library'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { CollectionRow, CollectionView } from './collection-view'

afterEach(cleanup)

describe('CollectionView', () => {
  it('composes one searchable toolbar and shared rows', () => {
    const onSearch = vi.fn()
    const { container } = render(() => (
      <CollectionView
        actionsLabel="Collection actions"
        searchValue=""
        onSearch={onSearch}
        searchPlaceholder="Filter things"
        searchLabel="Filter things"
        actions={<button type="button">Add</button>}
        hasItems
        empty={<p>Empty</p>}
      >
        <CollectionRow info={<span>Item</span>} actions={<button type="button">Edit</button>} />
      </CollectionView>
    ))

    fireEvent.input(container.querySelector('input')!, { target: { value: 'item' } })
    expect(onSearch).toHaveBeenCalledWith('item')
    expect(container.querySelector('.ui-collection-row')?.textContent).toContain('Item')
    expect(container.querySelector('.ui-collection-view__actions')?.textContent).toBe('Add')
  })

  it('renders the supplied empty state inside the body, with no rows', () => {
    const { container } = render(() => (
      <CollectionView
        actionsLabel="Collection actions"
        searchValue=""
        onSearch={() => undefined}
        searchPlaceholder="Filter things"
        searchLabel="Filter things"
        actions={null}
        hasItems={false}
        empty={<p>No things</p>}
      >
        <span>Hidden</span>
      </CollectionView>
    ))

    expect(container.textContent).toContain('No things')
    expect(container.textContent).not.toContain('Hidden')
    // The empty state is the body's content, not a plate drawn beside it: a
    // plate of its own height above a `after` block is what pushed content
    // out of a short window (nocx-rnz2j). No row survives either way.
    expect(container.querySelector('.ui-collection-view__body')?.textContent).toContain('No things')
    expect(container.querySelector('.ui-collection-row')).toBeNull()
  })

  it('renders the after slot inside the one scrolling body, after the list', () => {
    const { container } = render(() => (
      <CollectionView
        actionsLabel="Collection actions"
        searchValue=""
        onSearch={() => undefined}
        searchPlaceholder="Filter things"
        searchLabel="Filter things"
        actions={null}
        hasItems
        empty={<p>No things</p>}
        after={<section id="below-the-list">Below</section>}
      >
        <span>Item</span>
      </CollectionView>
    ))

    const body = container.querySelector('.ui-collection-view__body')!
    const slot = body.querySelector('.ui-collection-view__after')
    expect(slot).not.toBeNull()
    expect(slot?.querySelector('#below-the-list')).not.toBeNull()
    // It is the LAST thing in the body — the list stays above it, so the
    // list and the block under it share one scroller instead of competing
    // for the contained page's height (nocx-rnz2j).
    expect(body.lastElementChild).toBe(slot)
    // And it is never a sibling of the body, which is what fell out of the
    // collapsed collection view.
    expect(container.querySelector('.ui-collection-view > #below-the-list')).toBeNull()
  })

  it('draws no after wrapper when the caller passes none', () => {
    const { container } = render(() => (
      <CollectionView
        actionsLabel="Collection actions"
        searchValue=""
        onSearch={() => undefined}
        searchPlaceholder="Filter things"
        searchLabel="Filter things"
        actions={null}
        hasItems
        empty={<p>No things</p>}
      >
        <span>Item</span>
      </CollectionView>
    ))

    expect(container.querySelector('.ui-collection-view__after')).toBeNull()
  })

  it('keeps the empty state and the after slot in one body when there is no list', () => {
    const { container } = render(() => (
      <CollectionView
        actionsLabel="Collection actions"
        searchValue=""
        onSearch={() => undefined}
        searchPlaceholder="Filter things"
        searchLabel="Filter things"
        actions={null}
        hasItems={false}
        empty={<p>No things</p>}
        after={<section id="below-the-list">Below</section>}
      >
        <span>Hidden</span>
      </CollectionView>
    ))

    const bodies = container.querySelectorAll('.ui-collection-view__body')
    expect(bodies).toHaveLength(1)
    const body = bodies[0]

    // Both are the body's children, in that order: the empty state replaces
    // the list and the slot stays under it, in the same scroller. A caller's
    // empty list must not push the slot outside the body — that is the state
    // the Connections page opens in on a new profile (nocx-rnz2j).
    expect(body.querySelector(':scope > p')?.textContent).toBe('No things')
    expect(body.querySelector(':scope > .ui-collection-view__after #below-the-list')).not.toBeNull()
    expect(container.textContent).not.toContain('Hidden')
  })
})

describe('CollectionRow', () => {
  it('stays inert without activation: no activatable marker, tabIndex -1, default density', () => {
    const { container } = render(() => (
      <CollectionRow info={<span>Item</span>} actions={<button type="button">Edit</button>} />
    ))
    const row = container.querySelector('.ui-collection-row') as HTMLElement
    expect(row.tabIndex).toBe(-1)
    expect(row.getAttribute('data-activatable')).toBeNull()
    expect(row.getAttribute('data-density')).toBe('default')
  })
  it('an activatable row is reachable, marked, and operable from the keyboard', () => {
    const onActivate = vi.fn()
    const { container } = render(() => (
      <CollectionRow info={<span>Item</span>} actions={null} onActivate={onActivate} />
    ))
    const row = container.querySelector('.ui-collection-row') as HTMLElement
    expect(row.tabIndex).toBe(0)
    expect(row.getAttribute('data-activatable')).toBe('true')
    row.focus()
    fireEvent.keyDown(row, { key: 'Enter' })
    expect(onActivate).toHaveBeenCalledTimes(1)
    fireEvent.keyDown(row, { key: ' ' })
    expect(onActivate).toHaveBeenCalledTimes(2)
  })

  it('hands the keyboard to the content when the content owns activation, and keeps the click', () => {
    const onActivate = vi.fn()
    const { container } = render(() => (
      <CollectionRow
        info={<span>Item</span>}
        actions={null}
        onActivate={onActivate}
        activationInInfo
      />
    ))
    const row = container.querySelector('.ui-collection-row') as HTMLElement

    // Still a listitem, still marked activatable for the cursor — but not a
    // tab stop of its own, because the control the content rendered is the
    // one a person is told about (nocx-5xwub).
    expect(row.getAttribute('role')).toBe('listitem')
    expect(row.getAttribute('data-activatable')).toBe('true')
    expect(row.tabIndex).toBe(-1)
    fireEvent.keyDown(row, { key: 'Enter' })
    expect(onActivate).not.toHaveBeenCalled()

    // The whole-row click survives: it is the mouse's shortcut, and it was
    // never the thing a screen reader could reach anyway.
    fireEvent.click(container.querySelector('.ui-collection-row__info')!)
    expect(onActivate).toHaveBeenCalledTimes(1)
  })

  it('a click on the row body activates it', () => {
    const onActivate = vi.fn()
    const { container } = render(() => (
      <CollectionRow info={<span>Item</span>} actions={null} onActivate={onActivate} />
    ))
    fireEvent.click(container.querySelector('.ui-collection-row__info')!)
    expect(onActivate).toHaveBeenCalledTimes(1)
  })

  it('activating a control inside actions does not also activate the row', () => {
    const onActivate = vi.fn()
    const onEdit = vi.fn()
    const { container } = render(() => (
      <CollectionRow
        info={<span>Item</span>}
        actions={
          <button type="button" onClick={onEdit}>
            Edit
          </button>
        }
        onActivate={onActivate}
      />
    ))
    fireEvent.click(container.querySelector('button')!)
    expect(onEdit).toHaveBeenCalledTimes(1)
    expect(onActivate).not.toHaveBeenCalled()
    // The row still activates on its own body.
    fireEvent.click(container.querySelector('.ui-collection-row__info')!)
    expect(onActivate).toHaveBeenCalledTimes(1)
  })

  it('emits the dense variant as typed data-density', () => {
    const { container } = render(() => (
      <CollectionRow info={<span>a</span>} actions={null} density="dense" />
    ))
    expect(container.querySelector('.ui-collection-row')?.getAttribute('data-density')).toBe(
      'dense',
    )
  })

  it('reflects selection and focus as typed state', () => {
    const { container } = render(() => (
      <CollectionRow info={<span>a</span>} actions={null} selected focused />
    ))
    const row = container.querySelector('.ui-collection-row')
    expect(row?.getAttribute('data-selected')).toBe('true')
    expect(row?.getAttribute('data-focused')).toBe('true')
  })
  it('marks a row that offers nothing as static, and the stylesheet unlights it', () => {
    const { container } = render(() => (
      <CollectionRow info={<span>a</span>} actions={null} static />
    ))
    expect(container.querySelector('.ui-collection-row')?.getAttribute('data-static')).toBe('true')

    const css = readFileSync(
      resolve(process.cwd(), 'src/styles/components/collection-view.css'),
      'utf8',
    )
    // The base hover survives for rows whose actions are separate controls;
    // a static row overrides it by specificity, never by source order.
    expect(css).toMatch(/\[data-static='true'\]:hover\s*\{[^}]*background:\s*transparent/s)
  })

  it('keeps hover feedback on every row while the cursor marks only activatable rows', () => {
    const css = readFileSync(
      resolve(process.cwd(), 'src/styles/components/collection-view.css'),
      'utf8',
    )
    expect(css).toMatch(
      /\.ui-collection-row\[data-activatable='true'\]\s*\{[^}]*cursor:\s*pointer/s,
    )
    expect(css).toMatch(/\.ui-collection-row:hover\s*\{[^}]*background:/s)
  })
})

describe('row gutter vs search field (nocx-pp3y.3)', () => {
  // jsdom computes no layout, so the alignment is asserted where it is
  // decided: the shipped stylesheet. The row's text gutter must equal the
  // search field's left edge — the toolbar's padding-left, because the
  // CollectionView search sits directly in the toolbar — and both must
  // resolve from the SAME token, or a later retokenisation drifts them
  // apart without failing here.
  const cssFile = (p: string): string =>
    readFileSync(resolve(process.cwd(), 'src/styles', p), 'utf8')

  const paddingLeft = (css: string, selector: string): string | null => {
    const block = css.match(new RegExp(`${selector}\\s*\\{([^}]*)\\}`, 's'))?.[1]
    if (!block) return null
    const explicit = block.match(/padding-left:\s*([^;]+)/)
    if (explicit) return explicit[1].trim()
    const shorthand = block.match(/padding:\s*([^;]+)/)
    if (!shorthand) return null
    const parts = shorthand[1].trim().split(/\s+/)
    // 2-value shorthand is vertical horizontal; 4-value is top right bottom
    // left. The LEFT edge is what the text gutter compares.
    return parts.length === 4 ? parts[3] : parts[1]
  }

  it("the row's text gutter and the search field's left edge use the same token", () => {
    const rowCss = cssFile('components/collection-view.css')
    const toolbarCss = cssFile('components/toolbar.css')
    const rowPadding = paddingLeft(rowCss, '\\.ui-collection-row')
    const toolbarPadding = paddingLeft(toolbarCss, '\\.ui-toolbar')

    expect(rowPadding).toBe('var(--space-6)')
    expect(toolbarPadding).toBe('var(--space-6)')
    // The point: one token, so the two edges cannot disagree.
    expect(rowPadding).toBe(toolbarPadding)
  })
})
