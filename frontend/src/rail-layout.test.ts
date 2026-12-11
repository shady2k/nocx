/**
 * rail-layout — the pure model of the right rail's top zone (nocx-y5jx1).
 *
 * What the tests here assert is the contract the two editing surfaces and
 * the one drawing surface all rest on: resolve repairs an arrangement
 * against the catalogue instead of obeying it, order IS the order, and an
 * edit that names an id the catalogue does not have changes nothing.
 */
import { describe, expect, it } from 'vitest'
import {
  defaultRailLayout,
  isCustomRailLayout,
  moveRailItem,
  moveRailItemAmongVisible,
  moveRailItemTo,
  resolveRailLayout,
  visibleRailIds,
  withRailVisibility,
  type RailItem,
} from './rail-layout'
import { SERVER_MODULES, serverModuleRailId } from './server/modules'

const VIEWS = ['files', 'ports', 'git', 'notes', 'operations', 'notifications']
const CATALOGUE = [...VIEWS, ...SERVER_MODULES.map((module) => serverModuleRailId(module.id))]
const DEFAULT_VISIBLE = [
  ...VIEWS,
  ...['monitor', 'services', 'docker', 'logs'].map(serverModuleRailId),
]

const items = (...entries: Array<[string, boolean]>): RailItem[] =>
  entries.map(([id, visible]) => ({ id, visible }))

describe('resolveRailLayout', () => {
  it('an untouched document draws the default slots in catalogue order', () => {
    expect(resolveRailLayout([], CATALOGUE)).toEqual(defaultRailLayout(CATALOGUE))
  })

  it('the stored order is the draw order, and visibility travels with it', () => {
    const savedModule = serverModuleRailId('widgets')
    const stored = items([savedModule, true], ['files', true], ['git', false])
    expect(resolveRailLayout(stored, CATALOGUE)).toEqual([
      { id: savedModule, visible: true },
      { id: 'files', visible: true },
      { id: 'git', visible: false },
      ...defaultRailLayout(CATALOGUE).filter(
        ({ id }) => ![savedModule, 'files', 'git'].includes(id),
      ),
    ])
  })

  it('an id the build no longer registers is dropped, not obeyed', () => {
    const stored = items(['docker', true], ['files', false])
    expect(resolveRailLayout(stored, CATALOGUE)).toEqual([
      { id: 'files', visible: false },
      ...CATALOGUE_MINUS_FILES,
    ])
  })

  it('a duplicate id is resolved once', () => {
    const stored = items(['files', true], ['files', false])
    expect(resolveRailLayout(stored, CATALOGUE)[0]).toEqual({ id: 'files', visible: true })
    expect(resolveRailLayout(stored, CATALOGUE)).toHaveLength(CATALOGUE.length)
  })

  it('new catalogue elements are appended with their default visibility', () => {
    const stored = items(['files', false])
    const services = serverModuleRailId('services')
    const widgets = serverModuleRailId('widgets')
    expect(resolveRailLayout(stored, ['files', services, widgets])).toEqual(
      items(['files', false], [services, true], [widgets, false]),
    )
  })

  it('a hand-edited document cannot smuggle a non-boolean visibility', () => {
    const stored = [{ id: 'files', visible: 'yes' }] as unknown as RailItem[]
    expect(resolveRailLayout(stored, ['files'])).toEqual([{ id: 'files', visible: false }])
  })
})

// The catalogue minus `files`, the one entry the repair tests above remove.
const CATALOGUE_MINUS_FILES = CATALOGUE.slice(1).map((id) => ({
  id,
  visible: DEFAULT_VISIBLE.includes(id),
}))

describe('visibleRailIds', () => {
  it('hidden elements are undrawn', () => {
    const layout = items(['files', true], ['ports', false], ['git', true])
    expect(visibleRailIds(layout)).toEqual(['files', 'git'])
  })
})

describe('withRailVisibility', () => {
  it('changes one element and keeps the rest', () => {
    const layout = items(['files', true], ['ports', true])
    expect(withRailVisibility(layout, 'ports', false)).toEqual([
      { id: 'files', visible: true },
      { id: 'ports', visible: false },
    ])
  })

  it('an id the layout does not name is a no-op', () => {
    const layout = items(['files', true])
    expect(withRailVisibility(layout, 'docker', false)).toEqual(layout)
  })
})

describe('moveRailItem', () => {
  it('steps across the whole list, hidden elements included', () => {
    const layout = items(['files', true], ['ports', false], ['git', true])
    expect(moveRailItem(layout, 'git', -1).map((e) => e.id)).toEqual(['files', 'git', 'ports'])
  })

  it('at the ends, and for an unknown id, it is a no-op', () => {
    const layout = items(['files', true], ['ports', true])
    expect(moveRailItem(layout, 'files', -1)).toEqual(layout)
    expect(moveRailItem(layout, 'ports', 1)).toEqual(layout)
    expect(moveRailItem(layout, 'docker', 1)).toEqual(layout)
  })

  it('does not mutate the list it was given', () => {
    const layout = items(['files', true], ['ports', true])
    moveRailItem(layout, 'files', 1)
    expect(layout).toEqual(items(['files', true], ['ports', true]))
  })
})

describe('moveRailItemAmongVisible', () => {
  it('a step is measured against the drawn buttons, not the list', () => {
    const layout = items(['files', true], ['ports', false], ['git', true])
    expect(moveRailItemAmongVisible(layout, 'git', -1).map((e) => e.id)).toEqual([
      'git',
      'ports',
      'files',
    ])
  })

  it('at the visible ends, and for a hidden element, it is a no-op', () => {
    const layout = items(['files', true], ['ports', false], ['git', true])
    expect(moveRailItemAmongVisible(layout, 'files', -1)).toEqual(layout)
    expect(moveRailItemAmongVisible(layout, 'git', 1)).toEqual(layout)
    expect(moveRailItemAmongVisible(layout, 'ports', -1)).toEqual(layout)
  })
})

describe('moveRailItemTo', () => {
  it('a drag lands where it was dropped, past hidden elements', () => {
    const layout = items(['files', true], ['ports', false], ['git', true])
    expect(moveRailItemTo(layout, 'git', 0).map((e) => e.id)).toEqual(['git', 'files', 'ports'])
  })

  it('an index past the end appends; an unknown id is a no-op', () => {
    const layout = items(['files', true], ['ports', true])
    expect(moveRailItemTo(layout, 'files', 99).map((e) => e.id)).toEqual(['ports', 'files'])
    expect(moveRailItemTo(layout, 'docker', 0)).toEqual(layout)
  })
})

describe('defaultRailLayout', () => {
  it('keeps the full catalogue in order with ten slots visible and fourteen hidden', () => {
    const layout = defaultRailLayout(CATALOGUE)
    expect(layout.map(({ id }) => id)).toEqual(CATALOGUE)
    expect(visibleRailIds(layout)).toEqual(DEFAULT_VISIBLE)
    expect(layout.filter(({ visible }) => !visible)).toHaveLength(14)
  })
})

describe('isCustomRailLayout', () => {
  it('an empty document and the untouched default are not arrangements', () => {
    expect(isCustomRailLayout([], CATALOGUE)).toBe(false)
    expect(isCustomRailLayout(resolveRailLayout([], CATALOGUE), CATALOGUE)).toBe(false)
  })

  it('a hidden element, a reorder or a missing element IS an arrangement', () => {
    expect(isCustomRailLayout(items(['files', false], ['ports', true]), ['files', 'ports'])).toBe(
      true,
    )
    expect(isCustomRailLayout(items(['ports', true], ['files', true]), ['files', 'ports'])).toBe(
      true,
    )
    expect(isCustomRailLayout(items(['files', true]), ['files', 'ports'])).toBe(true)
  })
})
