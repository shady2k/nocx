// @vitest-environment jsdom
/**
 * The colour scheme, and who is told about it (ALX-3496).
 *
 * The shell has thirteen themes; the server panel's document has two colours.
 * So the shell resolves one to the other HERE — the module that applies
 * `data-theme` is the only code that knows which theme is on screen — and the
 * panel is told the answer rather than a second copy of the catalogue.
 *
 * What is asserted is the derivation and the one event a consumer gets: which
 * theme is light, that an id outside the catalogue is the default's scheme, and
 * that a switch between two themes of the SAME scheme notifies nobody, because
 * the frame has nothing to repaint.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  DEFAULT_THEME_ID,
  THEME_SCHEMES,
  _resetColorSchemeState,
  bootstrapTheme,
  colorSchemeOf,
  currentColorScheme,
  KNOWN_THEME_IDS,
  reconcileThemeFromGo,
  STORAGE_KEY,
  subscribeColorScheme,
} from './theme-bootstrap'

beforeEach(() => {
  localStorage.clear()
  _resetColorSchemeState()
  document.documentElement.removeAttribute('data-theme')
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('the scheme of a theme', () => {
  it('is light exactly for the light themes', () => {
    const light = Object.entries(THEME_SCHEMES)
      .filter(([, scheme]) => scheme === 'light')
      .map(([id]) => id)
      .sort()
    expect(light).toEqual(['catppuccin-latte', 'light', 'solarized-light'])
  })

  it('names every theme the shell will apply, so the catalogue has one list', () => {
    expect([...KNOWN_THEME_IDS].sort()).toEqual(Object.keys(THEME_SCHEMES).sort())
    expect(KNOWN_THEME_IDS.has(DEFAULT_THEME_ID)).toBe(true)
  })

  it.each([
    ['graphite', 'dark'],
    ['light', 'light'],
    ['solarized-light', 'light'],
    ['solarized-dark', 'dark'],
  ])('%s is %s', (id, scheme) => {
    expect(colorSchemeOf(id)).toBe(scheme)
  })

  it('answers the default scheme for an id the shell does not know', () => {
    // An unknown id is rewritten to the default before anything is applied, so
    // its scheme is the default's rather than a third answer.
    expect(colorSchemeOf('no-such-theme')).toBe(THEME_SCHEMES[DEFAULT_THEME_ID])
    expect(colorSchemeOf(null)).toBe(THEME_SCHEMES[DEFAULT_THEME_ID])
    expect(colorSchemeOf(undefined)).toBe(THEME_SCHEMES[DEFAULT_THEME_ID])
  })
})

describe('who hears about a change', () => {
  it('applies the cached theme and answers its scheme before anything is drawn', () => {
    localStorage.setItem(STORAGE_KEY, 'light')

    expect(bootstrapTheme()).toBe('light')
    expect(document.documentElement.getAttribute('data-theme')).toBe('light')
    expect(currentColorScheme()).toBe('light')
  })

  it('tells a subscriber when the applied theme changes scheme', () => {
    bootstrapTheme()
    const heard: string[] = []
    subscribeColorScheme((scheme) => heard.push(scheme))

    reconcileThemeFromGo('light', DEFAULT_THEME_ID)

    expect(heard).toEqual(['light'])
    expect(currentColorScheme()).toBe('light')
  })

  it('says nothing when the scheme did not change', () => {
    bootstrapTheme()
    const heard = vi.fn()
    subscribeColorScheme(heard)

    // Two dark themes: the palette moves, the colour the panel paints in does
    // not, and an event here would ask the frame to repaint for nothing.
    reconcileThemeFromGo('dracula', DEFAULT_THEME_ID)

    expect(heard).not.toHaveBeenCalled()
    expect(currentColorScheme()).toBe('dark')
  })

  it('stops telling a subscriber that unsubscribed', () => {
    bootstrapTheme()
    const heard = vi.fn()
    const stop = subscribeColorScheme(heard)
    stop()

    reconcileThemeFromGo('light', DEFAULT_THEME_ID)

    expect(heard).not.toHaveBeenCalled()
  })
})
