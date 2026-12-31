// @vitest-environment jsdom
import { describe, expect, it, beforeEach } from 'vitest'
import {
  CATALOG_WIDTH_DEFAULT,
  CATALOG_WIDTH_MAX,
  CATALOG_WIDTH_MIN,
  SHELL_LAYOUT_STORAGE_KEY,
  clampCatalogWidth,
  createShellLayoutController,
} from './shell-layout'

describe('shell-layout', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('clamps catalog widths to whole pixels within bounds', () => {
    expect(clampCatalogWidth(100)).toBe(CATALOG_WIDTH_MIN)
    expect(clampCatalogWidth(999)).toBe(CATALOG_WIDTH_MAX)
    expect(clampCatalogWidth(241.6)).toBe(242)
    expect(clampCatalogWidth(Number.NaN)).toBe(CATALOG_WIDTH_DEFAULT)
  })

  it('persists and restores catalog open state, width, pin state, and favorites', () => {
    const first = createShellLayoutController()
    first.setCatalogOpen(false)
    first.setCatalogWidth(288)
    first.setInspectorPinned(true)
    first.toggleFavorite('prod-eu-1')

    const restored = createShellLayoutController()
    expect(restored.catalogOpen()).toBe(false)
    expect(restored.catalogWidth()).toBe(288)
    expect(restored.inspectorPinned()).toBe(true)
    expect(restored.isFavorite('prod-eu-1')).toBe(true)

    restored.toggleFavorite('prod-eu-1')
    expect(restored.isFavorite('prod-eu-1')).toBe(false)
  })

  it('recovers cleanly from corrupted storage', () => {
    localStorage.setItem(SHELL_LAYOUT_STORAGE_KEY, '{not-json')
    const ctrl = createShellLayoutController()
    expect(ctrl.catalogWidth()).toBe(CATALOG_WIDTH_DEFAULT)
    expect(ctrl.inspectorPinned()).toBe(false)
    expect(ctrl.favoriteIds()).toEqual([])
  })
})
