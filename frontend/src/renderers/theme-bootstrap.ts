/**
 * Bootstrap theme resolver — runs synchronously before the Solid render so
 * `data-theme` and colour tokens are applied before the first frame.
 *
 * ADR-0013 §8, §8.1; design spec §5.4.
 *
 * # Resolution order
 *
 * 1. Read the bootstrap cache (localStorage). If present and recognised, it
 *    becomes the applied theme id.
 * 2. Apply `data-theme` to `document.documentElement`.
 * 3. Resolve via `resolveValidatedITheme()`. If any `--terminal-*` token is
 *    missing, fall back atomically to the built-in default.
 * 4. Call `setCurrentTheme()` so mount() reads the correct theme.
 * 5. Return the applied theme id for upstream reconciliation.
 *
 * # Go reconciliation (stubbed)
 *
 * The selected theme is a Go setting (`ui.theme`) that arrives asynchronously
 * over the WebSocket. The bootstrap cache covers the first frame; when Go
 * arrives, call `reconcileThemeFromGo(goThemeId)` (exported below) to resolve
 * the new theme, apply `data-theme`, notify live terminals, and update the
 * cache.
 *
 * The Go setting `ui.theme` does NOT exist yet in internal/settings/ — the
 * reconcile path is wired but tolerant of the setting being absent.
 */
import { resolveValidatedITheme, setCurrentTheme, DEFAULT_TERMINAL_THEME } from './theme-adapter'

// ── Constants ───────────────────────────────────────────────────────────

export const DEFAULT_THEME_ID = 'graphite'

/** The two schemes the panel's document knows how to paint. */
export type ColorScheme = 'dark' | 'light'

/** Versioned localStorage key for the bootstrap cache. Cache format v1. */
export const STORAGE_KEY = 'nocx:bootstrap:theme:v1'

/**
 * The colour scheme a theme paints in, as the one place outside a CSS file that
 * answers it. The panel's document has two (`dark` and `light`); nocx's
 * catalogue has thirteen themes, and which one is which is a property of the
 * theme rather than a second copy of the catalogue.
 *
 * A theme's row is required, not optional, and `theme-catalogue.test.ts` holds
 * the key set to the files on disk: a theme added without a row fails that test
 * instead of silently painting the panel dark under a light shell.
 */
export const THEME_SCHEMES = {
  graphite: 'dark',
  'tokyo-night': 'dark',
  light: 'light',
  'ayu-dark': 'dark',
  'catppuccin-latte': 'light',
  'catppuccin-mocha': 'dark',
  dracula: 'dark',
  'gruvbox-dark': 'dark',
  nord: 'dark',
  'one-dark': 'dark',
  'rose-pine': 'dark',
  'solarized-dark': 'dark',
  'solarized-light': 'light',
} as const satisfies Record<string, ColorScheme>

/** A theme id from the catalogue above. */
type ThemeId = keyof typeof THEME_SCHEMES

/**
 * Every theme id the frontend will apply. An id outside this set is rewritten to
 * the default rather than trusted, because `data-theme` naming a theme with no
 * stylesheet is not a visible failure — the tokens simply keep the default
 * theme's values and the app looks correct while the setting says otherwise.
 *
 * DERIVED from `THEME_SCHEMES`, so there is one list rather than two that agree
 * until a theme is added to one of them.
 *
 * Exported so theme-catalogue.test.ts can assert it against the files actually
 * on disk. It is the second of the three places a new theme has to be
 * registered; the other two are the `@import` in style.css and the `ui.theme`
 * options in internal/settings/settings.go.
 */
export const KNOWN_THEME_IDS: ReadonlySet<string> = new Set(Object.keys(THEME_SCHEMES))

// ── Bootstrap ───────────────────────────────────────────────────────────

/**
 * Apply a theme id to the document: normalise it against the catalogue,
 * write `data-theme`, resolve the terminal tokens and notify scheme
 * subscribers. Never touches the bootstrap cache.
 *
 * Returns the applied (normalised) theme id.
 */
function applyTheme(themeId: string | null | undefined): string {
  const normalizedId =
    themeId !== null && themeId !== undefined && KNOWN_THEME_IDS.has(themeId)
      ? themeId
      : DEFAULT_THEME_ID

  document.documentElement.setAttribute('data-theme', normalizedId)

  // Resolve terminal tokens from CSS. If the --terminal-* declarations are
  // not yet in the stylesheet (current state), every token resolves to empty
  // and we fall back to the built-in DEFAULT_TERMINAL_THEME.
  const resolved = resolveValidatedITheme()
  setCurrentTheme(resolved ?? DEFAULT_TERMINAL_THEME)

  applyColorScheme(normalizedId)

  return normalizedId
}

/**
 * Read the bootstrap cache, apply `data-theme`, validate terminal tokens,
 * and set the module-level current theme. Runs synchronously — call before
 * `render(() => <App />, ...)`.
 *
 * An explicit `themeId` skips the cache (for previews such as Storybook) and
 * is never written back; calling without one reads the cache as before.
 *
 * Returns the applied theme id (for reconciliation with Go later).
 */
export function bootstrapTheme(themeId?: string): string {
  return applyTheme(themeId ?? readCachedThemeId())
}

// ── Cache read/write ────────────────────────────────────────────────────

function readCachedThemeId(): string | null {
  try {
    return localStorage.getItem(STORAGE_KEY)
  } catch {
    return null
  }
}

/**
 * Write a theme id to the bootstrap cache. Call this when Go accepts a new
 * theme value so the next launch renders correctly from the first frame.
 * Never called by user action — only on Go reconcile.
 */
export function cacheThemeId(id: string): void {
  try {
    localStorage.setItem(STORAGE_KEY, id)
  } catch {
    // Silently ignore quota-exceeded or non-browser environments.
  }
}

// ── Go reconciliation (stubbed for absent ui.theme setting) ─────────────

/**
 * Reconcile the Go `ui.theme` setting against the current bootstrap cache.
 *
 * When the Go value differs from what was bootstrapped, this function:
 * 1. Applies `data-theme` for the new id
 * 2. Re-resolves terminal tokens from CSS
 * 3. Updates the module-level current theme (which notifies all live
 *    terminal controllers via the theme-change pub/sub)
 * 4. Updates the bootstrap cache
 *
 * When the Go value matches or is undefined, this is a no-op.
 *
 * @param goThemeId — the value of `ui.theme` from the Go settings snapshot,
 *   or undefined if the setting does not exist yet.
 * @param currentAppliedId — the id returned by `bootstrapTheme()`. Defaults
 *   to the cache value if not provided.
 */
export function reconcileThemeFromGo(
  goThemeId: string | undefined,
  currentAppliedId?: string,
): void {
  // No Go setting → nothing to do.
  if (goThemeId === undefined || goThemeId === '') return

  // Already matches → nothing to do.
  const applied = currentAppliedId ?? readCachedThemeId() ?? DEFAULT_THEME_ID
  if (goThemeId === applied) return

  // Apply the new id, resolve, notify, then persist it for the next launch.
  const normalizedId = applyTheme(goThemeId)
  cacheThemeId(normalizedId)
}

// ── The colour scheme, and who is told about it ──────────────────────────
//
// A theme is a palette; a SCHEME is whether that palette is light or dark, and
// it is the only thing a surface outside this document can act on: the server
// panel's own document knows `dark` and `light` and nothing about Graphite
// (ALX-3496). So the scheme is derived here, from the id this module has just
// applied, and every writer of `data-theme` goes through it — one derivation,
// not one per consumer.

let _colorScheme: ColorScheme = THEME_SCHEMES[DEFAULT_THEME_ID]
const _schemeSubscribers = new Set<(scheme: ColorScheme) => void>()

/** The scheme of the theme this document has applied. */
export function currentColorScheme(): ColorScheme {
  return _colorScheme
}

/**
 * Subscribe to scheme changes. The callback fires only when the derived scheme
 * actually changes, so a switch between two dark themes notifies nobody: the
 * frame has nothing to repaint.
 */
export function subscribeColorScheme(fn: (scheme: ColorScheme) => void): () => void {
  _schemeSubscribers.add(fn)
  return () => {
    _schemeSubscribers.delete(fn)
  }
}

/** The scheme of any theme id, including one this build does not know — which
 *  is the default theme's, because that is what the unknown id was rewritten
 *  to before anything was applied. */
export function colorSchemeOf(themeId: string | null | undefined): ColorScheme {
  if (themeId !== null && themeId !== undefined && themeId in THEME_SCHEMES) {
    return THEME_SCHEMES[themeId as ThemeId]
  }
  return THEME_SCHEMES[DEFAULT_THEME_ID]
}

function applyColorScheme(themeId: string): void {
  const next = colorSchemeOf(themeId)
  if (next === _colorScheme) return
  _colorScheme = next
  for (const fn of _schemeSubscribers) fn(next)
}

/** Reset module state — for tests only. */
export function _resetColorSchemeState(): void {
  _schemeSubscribers.clear()
  _colorScheme = THEME_SCHEMES[DEFAULT_THEME_ID]
}
