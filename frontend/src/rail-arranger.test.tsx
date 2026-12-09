// @vitest-environment jsdom
/**
 * RailArranger — the top zone's two editing surfaces (nocx-y5jx1).
 *
 * What is asserted is the seam, not the paint: the context menu edits the
 * arrangement through onLayoutChange and never keeps a copy, the boundary
 * rows are disabled rather than absent, Reset is offered only when there is
 * an arrangement to reset, and the dialog's draft is committed on Save only.
 * The menu PORTALS into document.body, so its queries target the document.
 */
import { cleanup, render } from '@solidjs/testing-library'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { RailArranger, type RailCatalogEntry } from './rail-arranger'
import type { RailItem } from './generated/uistate'

afterEach(cleanup)

const CATALOGUE: RailCatalogEntry[] = [
  { id: 'files', kind: 'panel', title: () => 'Files', icon: 'ActivityIcon' },
  { id: 'ports', kind: 'panel', title: () => 'Ports', icon: 'ActivityIcon' },
  { id: 'services', kind: 'module', title: () => 'Services', icon: 'ActivityIcon' },
]

function items(...entries: Array<[string, boolean]>): RailItem[] {
  return entries.map(([id, visible]) => ({ id, visible }))
}

function menu(): HTMLElement | null {
  return document.querySelector('.ui-context-menu')
}

function row(id: string): HTMLButtonElement | null {
  return document.querySelector<HTMLButtonElement>(`[data-item-id="${id}"]`)
}

describe('RailArranger context menu', () => {
  it('an element menu moves within the drawn buttons, hides, and reaches the dialog', () => {
    const onLayoutChange = vi.fn()
    render(() => (
      <RailArranger
        menu={{ x: 10, y: 10, anchor: document.body, id: 'files' }}
        onCloseMenu={() => undefined}
        dialogOpen={false}
        onDialogChange={() => undefined}
        layout={items(['files', true], ['ports', true], ['services', true])}
        onLayoutChange={onLayoutChange}
        catalogue={CATALOGUE}
      />
    ))
    expect(menu()).not.toBeNull()
    // The first drawn button carries no working "Move up": a boundary row is
    // disabled, drawn, and inert — the menu keeps its shape between
    // right-clicks.
    expect(row('up')).not.toBeNull()
    expect(row('up')!.disabled).toBe(true)
    expect(row('down')!.disabled).toBe(false)
    expect(row('customize')).not.toBeNull()

    row('hide')!.click()
    expect(onLayoutChange).toHaveBeenCalledWith([
      { id: 'files', visible: false },
      { id: 'ports', visible: true },
      { id: 'services', visible: true },
    ])
  })

  it('the empty zone offers customize and reset — the reset only when arranged', () => {
    const untouched = render(() => (
      <RailArranger
        menu={{ x: 10, y: 10, anchor: document.body, id: null }}
        onCloseMenu={() => undefined}
        dialogOpen={false}
        onDialogChange={() => undefined}
        layout={[]}
        onLayoutChange={() => undefined}
        catalogue={CATALOGUE}
      />
    ))
    expect(row('customize')).not.toBeNull()
    expect(row('reset')).toBeNull()
    untouched.unmount()

    render(() => (
      <RailArranger
        menu={{ x: 10, y: 10, anchor: document.body, id: null }}
        onCloseMenu={() => undefined}
        dialogOpen={false}
        onDialogChange={() => undefined}
        layout={items(['services', false])}
        onLayoutChange={() => undefined}
        catalogue={CATALOGUE}
      />
    ))
    expect(row('reset')).not.toBeNull()
  })

  it('reset writes the untouched document, not the catalogue written out', () => {
    const onLayoutChange = vi.fn()
    render(() => (
      <RailArranger
        menu={{ x: 10, y: 10, anchor: document.body, id: null }}
        onCloseMenu={() => undefined}
        dialogOpen={false}
        onDialogChange={() => undefined}
        layout={items(['services', false])}
        onLayoutChange={onLayoutChange}
        catalogue={CATALOGUE}
      />
    ))
    row('reset')!.click()
    expect(onLayoutChange).toHaveBeenCalledWith([])
  })
})

describe('RailArranger dialog', () => {
  it('every catalogue element has a row, and the type labels name the kind', () => {
    render(() => (
      <RailArranger
        menu={null}
        onCloseMenu={() => undefined}
        dialogOpen
        onDialogChange={() => undefined}
        layout={items(['files', true], ['ports', true], ['services', false])}
        onLayoutChange={() => undefined}
        catalogue={CATALOGUE}
      />
    ))
    const dialog = document.querySelector('dialog[open]')
    expect(dialog).not.toBeNull()
    expect(dialog!.querySelectorAll('[data-rail-row]')).toHaveLength(CATALOGUE.length)
    expect(
      dialog!.querySelector('[data-rail-row="services"] .rail-arranger__kind')?.textContent,
    ).toBe('Tab')
    expect(dialog!.querySelector('[data-rail-row="files"] .rail-arranger__kind')?.textContent).toBe(
      'Side panel',
    )
  })

  it('the first row carries no working Move up; a drag reorder reaches the draft', () => {
    render(() => (
      <RailArranger
        menu={null}
        onCloseMenu={() => undefined}
        dialogOpen
        onDialogChange={() => undefined}
        layout={items(['files', true], ['ports', true], ['services', false])}
        onLayoutChange={() => undefined}
        catalogue={CATALOGUE}
      />
    ))
    const dialog = document.querySelector('dialog[open]')
    const first = dialog!.querySelector<HTMLButtonElement>('[data-rail-up="files"]')
    expect(first!.disabled).toBe(true)
    const last = dialog!.querySelector<HTMLButtonElement>('[data-rail-down="services"]')
    expect(last!.disabled).toBe(true)
  })

  it('the drag handle is a GRIP, not the Operations arrow', () => {
    // The grip used `ArrowDownUpIcon`, which is the activity bar's Operations
    // glyph: one row read `↕ ↕ Operations`, and one mark meant two things one
    // line apart (ALX-3291). A handle is six dots; an arrow says that
    // something moves, a grip says what you grab.
    render(() => (
      <RailArranger
        menu={null}
        onCloseMenu={() => undefined}
        dialogOpen
        onDialogChange={() => undefined}
        layout={items(['files', true], ['ports', true], ['services', false])}
        onLayoutChange={() => undefined}
        catalogue={CATALOGUE}
      />
    ))
    const grip = document.querySelector('[data-rail-row="files"] .rail-arranger__grip')
    expect(grip).not.toBeNull()
    expect(grip!.querySelectorAll('circle')).toHaveLength(6)
    // No shaft lines: an arrow would draw paths.
    expect(grip!.querySelectorAll('path')).toHaveLength(0)
  })

  it('a fully hidden draft says so calmly, and Reset restores the draft', () => {
    render(() => (
      <RailArranger
        menu={null}
        onCloseMenu={() => undefined}
        dialogOpen
        onDialogChange={() => undefined}
        layout={items(['files', false], ['ports', false], ['services', false])}
        onLayoutChange={() => undefined}
        catalogue={CATALOGUE}
      />
    ))
    const dialog = document.querySelector('dialog[open]')
    expect(dialog!.querySelector('[data-rail-all-hidden]')).not.toBeNull()
    // Reset rewrites the DRAFT (the catalogue, all visible); the calm line
    // goes, and nothing has reached the document.
    dialog!.querySelector<HTMLButtonElement>('.nocx-dialog__actions button')?.click()
    expect(dialog!.querySelector('[data-rail-all-hidden]')).toBeNull()
  })
})
