import { describe, expect, it } from 'vitest'
import {
  DEFAULT_RAIL_LAYOUT,
  defaultRailLayout,
  moveRailModuleTo,
  isCustomRailLayout,
  listedModuleIds,
  moveRailModule,
  railModuleIds,
  resolveRailLayout,
  withRailPlacement,
} from './rail-layout'

const CATALOGUE = ['services', 'logs', 'docker'] as const

describe('resolveRailLayout', () => {
  it('draws an untouched document as catalogue order in the Server list', () => {
    // A clean profile stores nothing. The default rail holds no module button
    // and the popover lists every module — the card's first acceptance.
    const resolved = resolveRailLayout(DEFAULT_RAIL_LAYOUT, CATALOGUE)
    expect(resolved).toEqual([
      { id: 'services', placement: 'menu' },
      { id: 'logs', placement: 'menu' },
      { id: 'docker', placement: 'menu' },
    ])
    expect(railModuleIds(resolved)).toEqual([])
    expect(listedModuleIds(resolved)).toEqual(['services', 'logs', 'docker'])
  })

  it('keeps the stored order and placements of known modules', () => {
    const resolved = resolveRailLayout(
      [
        { id: 'logs', placement: 'rail' },
        { id: 'services', placement: 'hidden' },
      ],
      CATALOGUE,
    )
    expect(resolved).toEqual([
      { id: 'logs', placement: 'rail' },
      { id: 'services', placement: 'hidden' },
      { id: 'docker', placement: 'menu' },
    ])
    expect(railModuleIds(resolved)).toEqual(['logs'])
    expect(listedModuleIds(resolved)).toEqual(['logs', 'docker'])
  })

  it('appends a module the arrangement does not name as a list entry', () => {
    // The arrangement was written before `docker` existed: the module is in
    // the Server list, never silently absent from both places.
    const resolved = resolveRailLayout([{ id: 'services', placement: 'rail' }], CATALOGUE)
    expect(resolved).toEqual([
      { id: 'services', placement: 'rail' },
      { id: 'logs', placement: 'menu' },
      { id: 'docker', placement: 'menu' },
    ])
  })

  it('drops an id this build does not catalogue and a duplicate', () => {
    const resolved = resolveRailLayout(
      [
        { id: 'gone', placement: 'rail' },
        { id: 'services', placement: 'hidden' },
        { id: 'services', placement: 'rail' },
      ],
      CATALOGUE,
    )
    expect(resolved).toEqual([
      { id: 'services', placement: 'hidden' },
      { id: 'logs', placement: 'menu' },
      { id: 'docker', placement: 'menu' },
    ])
  })

  it('repairs a placement outside the wire vocabulary to the Server list', () => {
    // A hand-edited document can name a fourth state. It must not reach a
    // renderer that switches on three.
    const resolved = resolveRailLayout(
      [{ id: 'services', placement: 'pinned' as never }],
      ['services'],
    )
    expect(resolved).toEqual([{ id: 'services', placement: 'menu' }])
  })
})

describe('withRailPlacement', () => {
  const layout = defaultRailLayout(CATALOGUE)

  it('pins a module out without disturbing the others or the order', () => {
    const pinned = withRailPlacement(layout, 'logs', 'rail')
    expect(railModuleIds(pinned)).toEqual(['logs'])
    expect(pinned.map((entry) => entry.id)).toEqual(['services', 'logs', 'docker'])
  })

  it('hides a module from both places, and pinning it back restores one button', () => {
    const hidden = withRailPlacement(layout, 'services', 'hidden')
    expect(listedModuleIds(hidden)).not.toContain('services')
    expect(railModuleIds(withRailPlacement(hidden, 'services', 'rail'))).toEqual(['services'])
  })

  it('leaves an unknown id alone', () => {
    expect(withRailPlacement(layout, 'gone', 'rail')).toEqual(layout)
  })
})

describe('moveRailModule', () => {
  const layout: ReturnType<typeof resolveRailLayout> = [
    { id: 'services', placement: 'rail' },
    { id: 'logs', placement: 'menu' },
    { id: 'docker', placement: 'rail' },
  ]

  it('moves one step along the rail, not along the whole list', () => {
    // `logs` sits between the two buttons and must not swallow the movement:
    // a click on Move down has to move the button a person can see.
    expect(railModuleIds(moveRailModule(layout, 'services', 1))).toEqual(['docker', 'services'])
  })

  it('does nothing at the ends', () => {
    expect(moveRailModule(layout, 'services', -1)).toEqual(layout)
    expect(moveRailModule(layout, 'docker', 1)).toEqual(layout)
  })

  it('does nothing for a module that is not pinned out', () => {
    expect(moveRailModule(layout, 'logs', -1)).toEqual(layout)
  })

  it('moves the shared order with the rail, so the list cannot disagree', () => {
    const moved = moveRailModule(layout, 'docker', -1)
    expect(moved.map((entry) => entry.id)).toEqual(['docker', 'services', 'logs'])
  })
})

describe('moveRailModuleTo', () => {
  const layout: ReturnType<typeof resolveRailLayout> = [
    { id: 'services', placement: 'menu' },
    { id: 'logs', placement: 'hidden' },
    { id: 'docker', placement: 'rail' },
  ]

  it('lands a dragged row where it was dropped, across every placement', () => {
    expect(moveRailModuleTo(layout, 'docker', 0).map((entry) => entry.id)).toEqual([
      'docker',
      'services',
      'logs',
    ])
    expect(moveRailModuleTo(layout, 'services', 2).map((entry) => entry.id)).toEqual([
      'logs',
      'docker',
      'services',
    ])
  })

  it('appends an index past the end and ignores an unknown id', () => {
    expect(moveRailModuleTo(layout, 'services', 99).map((entry) => entry.id)).toEqual([
      'logs',
      'docker',
      'services',
    ])
    expect(moveRailModuleTo(layout, 'gone', 0)).toEqual(layout)
  })
})

describe('isCustomRailLayout', () => {
  it('is false for an untouched document and true once anything is stored', () => {
    expect(isCustomRailLayout(DEFAULT_RAIL_LAYOUT)).toBe(false)
    expect(isCustomRailLayout([{ id: 'services', placement: 'rail' }])).toBe(true)
    expect(isCustomRailLayout([{ id: 'services', placement: 'menu' }])).toBe(true)
  })
})
