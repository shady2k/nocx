// @vitest-environment jsdom
/**
 * The catalogue of host modules (nocx-e6kmg.9).
 *
 * WHAT THIS PINS, and why each half is a test rather than a convention.
 *
 * 1. THE IDS ARE THE FORK'S. `serverpanel.bootstrap` takes a module id and the
 *    backend answers an id outside its closed set with an error — so an id
 *    this file invents is a rail button that opens nothing. The list below is
 *    `shady2k/davish@7cd0540`'s `frontend/src/apps/registry.ts`, narrowed to
 *    the eighteen the charter puts in v0.10, in the charter's order. A change
 *    on either side breaks this test, which is the point: the two registries
 *    are one set with two homes.
 *
 * 2. THE RAIL'S KEY IS NOT THE MODULE'S ID. The top zone is one list shared
 *    with the built-in side panels, and `files`, `ports` and `git` are ids of
 *    both. A module stored under its bare id would be dropped by
 *    `resolveRailLayout` as a duplicate of the panel — a rail row that quietly
 *    disappears.
 *
 * 3. THE ICONS ARE DISTINCT, and none of them is a glyph another rail surface
 *    already wears: two rail buttons with one glyph is how a person stops
 *    telling them apart (nocx-y5jx1's `LayersIcon` note).
 *
 * 4. THE WORDS FOLLOW THE LOCALE. A title captured when the module was
 *    constructed is the language the window started in; both catalogues are
 *    read here so a module added with an English-only row is caught.
 */
import { afterEach, describe, expect, it } from 'vitest'
import { setActiveLocale } from '../i18n/locale-model'
import {
  SERVER_MODULES,
  serverModuleById,
  serverModuleIdOfRailId,
  serverModuleRailId,
} from './modules'

/** `shady2k/davish@7cd0540`, `frontend/src/apps/registry.ts`, narrowed to the
 *  host modules `docs/milestones/v0-10.md` puts in the outcome. */
const FORK_HOST_MODULE_IDS = [
  'monitor',
  'services',
  'docker',
  'logs',
  'cron',
  'nginx',
  'keys',
  'packages',
  'git',
  'ports',
  'disk',
  'security',
  'database',
  'ollama',
  'deploy',
  'snippets',
  'widgets',
  'files',
] as const

/** The glyphs the rail's other surfaces already wear: the six side panels,
 *  the arrangement action, Settings, the update indicator and the API action.
 *  A module may reuse none of them. */
const OCCUPIED_RAIL_ICONS = new Set([
  'FolderIcon', // Files panel
  'PlugIcon', // Ports panel
  'GitBranchIcon', // Git panel
  'StickyNoteIcon', // Notes panel
  'ArrowDownUpIcon', // Operations panel
  'BellIcon', // Notifications panel
  'SlidersHorizontalIcon', // Customize rail…
  'SettingsIcon', // Settings
  'ArrowDownIcon', // Update indicator
  'ArrowRightLeftIcon', // API
  'LayersIcon', // the workspace chip — never a rail surface
])

afterEach(() => setActiveLocale('en'))

describe('the catalogue is the fork registry, narrowed to this milestone', () => {
  it('names exactly the eighteen host modules, in the charter order', () => {
    expect(SERVER_MODULES.map((module) => module.id)).toEqual([...FORK_HOST_MODULE_IDS])
  })

  it('declares each id once', () => {
    const ids = SERVER_MODULES.map((module) => module.id)
    expect(new Set(ids).size).toBe(ids.length)
  })

  it('answers a module by its id, and nothing for an id this build does not list', () => {
    for (const id of FORK_HOST_MODULE_IDS) {
      expect(serverModuleById(id)?.id).toBe(id)
    }
    expect(serverModuleById('browser')).toBeUndefined()
    expect(serverModuleById('')).toBeUndefined()
  })
})

describe('a module row has its own key in the rail arrangement', () => {
  it('namespaces every module, so a module id and a side-panel id never share one key', () => {
    const keys = SERVER_MODULES.map((module) => serverModuleRailId(module.id))
    expect(new Set(keys).size).toBe(keys.length)
    // The three collisions the namespace exists for. These ids are a side
    // panel's too, and the rail cannot tell them apart without the prefix.
    for (const colliding of ['files', 'ports', 'git']) {
      expect(FORK_HOST_MODULE_IDS).toContain(colliding as never)
      expect(keys).toContain(serverModuleRailId(colliding))
      expect(keys).not.toContain(colliding)
    }
  })

  it('answers the module behind a rail id and refuses everything else', () => {
    for (const id of FORK_HOST_MODULE_IDS) {
      expect(serverModuleIdOfRailId(serverModuleRailId(id))).toBe(id)
    }
    // A side panel's own id, an action's, and the empty string are not module
    // rows — a caller that read one as a module would open the wrong tab.
    for (const notAModule of ['files', 'ports', 'git', 'rail-customize', 'settings', '']) {
      expect(serverModuleIdOfRailId(notAModule)).toBeUndefined()
    }
  })
})

describe('each module has a glyph of its own', () => {
  it('no two modules wear the same icon', () => {
    const icons = SERVER_MODULES.map((module) => module.icon)
    expect(new Set(icons).size).toBe(icons.length)
  })

  it('takes no glyph another rail surface already wears', () => {
    const clashes = SERVER_MODULES.filter((module) => OCCUPIED_RAIL_ICONS.has(module.icon))
    expect(clashes.map((module) => `${module.id}:${module.icon}`)).toEqual([])
  })
})

describe('the words are read from the catalogue at the moment they are drawn', () => {
  it('names every module in English and in Russian, never a blank and never a raw key', () => {
    setActiveLocale('en')
    const english = SERVER_MODULES.map((module) => [module.title(), module.summary()])
    setActiveLocale('ru')
    const russian = SERVER_MODULES.map((module) => [module.title(), module.summary()])

    for (const [index, module] of SERVER_MODULES.entries()) {
      const [title, summary] = english[index]
      const [ruTitle, ruSummary] = russian[index]
      // The catalogue resolves through en, then the call-site literal, then the
      // key — so a blank or a raw `rail.server.module.…` is a missing row.
      expect(title).not.toBe('')
      expect(summary).not.toBe('')
      expect(title).not.toContain('rail.server.module')
      expect(ruTitle).not.toBe('')
      expect(ruTitle).not.toContain('rail.server.module')
      // A title may legitimately be the same word in both languages — Docker,
      // Nginx, Git and Ollama are names, not nouns — so the summary carries
      // the "the row was translated" half of this test.
      expect(ruSummary).not.toBe(summary || module.id)
      expect(ruSummary).not.toContain('rail.server.module')
    }
  })

  it('gives the module a name a person reads, replacing the id only when it has none', () => {
    setActiveLocale('ru')
    const services = serverModuleById('services')
    const database = serverModuleById('database')
    expect(services?.title()).toBe('Службы')
    expect(database?.title()).toBe('Базы данных')
  })
})
