/**
 * shell-layout — persistent view state for the C4b application shell
 * (nocx-zdme4.3): left catalog open/width, right inspector pin state, and
 * bookmarked favorite SSH profile ids.
 *
 * Stored in localStorage under one versioned key so panel collapse, resize,
 * pin state, and favorites survive reload and restart without changing the
 * Go uistate wire contract. Every read is guarded against missing storage or
 * corrupted JSON; every width is clamped to a whole CSS pixel.
 */

import { createSignal } from 'solid-js'

export const SHELL_LAYOUT_STORAGE_KEY = 'nocx.shellLayout.v1'
export const CATALOG_WIDTH_MIN = 180
export const CATALOG_WIDTH_MAX = 420
export const CATALOG_WIDTH_STEP = 8
export const CATALOG_WIDTH_DEFAULT = 216

const NARROW_SHELL_BREAKPOINT = 900

interface ShellLayoutSnapshot {
  catalogOpen: boolean
  catalogWidth: number
  inspectorPinned: boolean
  favoriteIds: string[]
}

export function clampCatalogWidth(width: number): number {
  if (!Number.isFinite(width)) return CATALOG_WIDTH_DEFAULT
  return Math.round(Math.min(CATALOG_WIDTH_MAX, Math.max(CATALOG_WIDTH_MIN, width)))
}

function defaultCatalogOpen(): boolean {
  if (typeof window === 'undefined') return true
  return window.innerWidth >= NARROW_SHELL_BREAKPOINT
}

function readStoredSnapshot(): ShellLayoutSnapshot {
  const fallback: ShellLayoutSnapshot = {
    catalogOpen: defaultCatalogOpen(),
    catalogWidth: CATALOG_WIDTH_DEFAULT,
    inspectorPinned: false,
    favoriteIds: [],
  }
  try {
    if (typeof localStorage === 'undefined') return fallback
    const raw = localStorage.getItem(SHELL_LAYOUT_STORAGE_KEY)
    if (!raw) return fallback
    const parsed: unknown = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object') return fallback
    const obj = parsed as Record<string, unknown>
    return {
      catalogOpen: typeof obj.catalogOpen === 'boolean' ? obj.catalogOpen : fallback.catalogOpen,
      catalogWidth:
        typeof obj.catalogWidth === 'number'
          ? clampCatalogWidth(obj.catalogWidth)
          : fallback.catalogWidth,
      inspectorPinned:
        typeof obj.inspectorPinned === 'boolean' ? obj.inspectorPinned : fallback.inspectorPinned,
      favoriteIds: Array.isArray(obj.favoriteIds)
        ? obj.favoriteIds.filter((id): id is string => typeof id === 'string' && id.length > 0)
        : fallback.favoriteIds,
    }
  } catch {
    return fallback
  }
}

function writeStoredSnapshot(snapshot: ShellLayoutSnapshot): void {
  try {
    if (typeof localStorage === 'undefined') return
    localStorage.setItem(SHELL_LAYOUT_STORAGE_KEY, JSON.stringify(snapshot))
  } catch {
    // Storage quota / privacy mode must never break shell interaction.
  }
}

export interface ShellLayoutController {
  readonly catalogOpen: () => boolean
  readonly catalogWidth: () => number
  readonly inspectorPinned: () => boolean
  readonly favoriteIds: () => readonly string[]
  setCatalogOpen(open: boolean): void
  toggleCatalog(): void
  setCatalogWidth(width: number, opts?: { persist?: boolean }): void
  setInspectorPinned(pinned: boolean): void
  toggleInspectorPinned(): void
  isFavorite(profileId: string): boolean
  toggleFavorite(profileId: string): void
}

export function createShellLayoutController(): ShellLayoutController {
  const initial = readStoredSnapshot()
  const [catalogOpen, setCatalogOpenSig] = createSignal(initial.catalogOpen)
  const [catalogWidth, setCatalogWidthSig] = createSignal(initial.catalogWidth)
  const [inspectorPinned, setInspectorPinnedSig] = createSignal(initial.inspectorPinned)
  const [favoriteIds, setFavoriteIdsSig] = createSignal<string[]>(initial.favoriteIds)

  const persist = (): void => {
    writeStoredSnapshot({
      catalogOpen: catalogOpen(),
      catalogWidth: catalogWidth(),
      inspectorPinned: inspectorPinned(),
      favoriteIds: favoriteIds(),
    })
  }

  return {
    catalogOpen,
    catalogWidth,
    inspectorPinned,
    favoriteIds,
    setCatalogOpen(open) {
      setCatalogOpenSig(open)
      persist()
    },
    toggleCatalog() {
      setCatalogOpenSig((prev) => !prev)
      persist()
    },
    setCatalogWidth(width, opts) {
      const next = clampCatalogWidth(width)
      setCatalogWidthSig(next)
      if (opts?.persist !== false) persist()
    },
    setInspectorPinned(pinned) {
      setInspectorPinnedSig(pinned)
      persist()
    },
    toggleInspectorPinned() {
      setInspectorPinnedSig((prev) => !prev)
      persist()
    },
    isFavorite(profileId) {
      return favoriteIds().includes(profileId)
    },
    toggleFavorite(profileId) {
      setFavoriteIdsSig((prev) =>
        prev.includes(profileId) ? prev.filter((id) => id !== profileId) : [...prev, profileId],
      )
      persist()
    },
  }
}
