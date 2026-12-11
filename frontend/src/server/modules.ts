/**
 * Server modules — the one catalogue of modules the right rail can offer.
 *
 * WHAT A MODULE IS, HERE. A module is a named surface of the Server Panel: a
 * thing a person may put out as a button on the rail, leave in the launcher
 * list or hide. This file owns the SET, and nothing else does: the rail, the
 * launcher list and the customization dialog all read it, so a module exists
 * because it is declared here and not because a surface remembered to add a
 * row (`nocx-zs789`).
 *
 * THE SET IS THE FORK'S, NOT OURS (nocx-e6kmg.9). `docs/milestones/v0-10.md`
 * puts all eighteen host modules in the outcome, and their ids are the ids of
 * `shady2k/davish@7cd0540`'s registry (`frontend/src/apps/registry.ts`) — the
 * id is what `serverpanel.bootstrap` names on the wire, so a translation or a
 * prettier spelling here would be a module the backend has never heard of.
 * `modules.test.ts` pins the list against that registry.
 *
 * A ROW IS A PROMISE THAT THE MODULE OPENS. That is why this file used to
 * declare one module: an announced module that cannot open is a button that
 * lies. The promise is kept by the whole v0.10 slice — the catalogue, the
 * launcher's closed module set and the component that mounts the module land
 * together — and a module a host cannot run says so in its own tab rather than
 * being quietly absent.
 *
 * ICONS ARE NOT SHARED WITH A SURFACE THAT ALREADY WEARS ONE. `Layers` is the
 * workspace chip's, so `Services` is `ActivityIcon` and not `LayersIcon`
 * (nocx-y5jx1); the same rule gives the module `git` `GitMergeIcon` while the
 * Git SIDE PANEL keeps `GitBranchIcon` (nocx-e6kmg.9). Two rail surfaces
 * wearing one glyph is how a rail button becomes ambiguous.
 *
 * THE RAIL'S KEY IS NAMESPACED. The top zone is ONE list — the built-in side
 * panels and the module rows together — and three of this catalogue's ids
 * (`files`, `ports`, `git`) are also side-panel ids, because the fork names
 * those modules and this build cannot rename them. `serverModuleRailId` is the
 * namespace that keeps one list from reading a module as a panel; it is part
 * of the persisted arrangement, so it is a value and not a rendering detail.
 *
 * The catalogue is a value, not a registry with side effects: a module's title
 * and summary are ACCESSORS, for the same reason `SidebarViewDescriptor.title`
 * is one — the sidebar outlives a locale switch, and a string captured when
 * this module was constructed is the language the app started in.
 */

import { t } from '../i18n/locale-model'
import type { RailIconName } from '../ui/activity-rail'

export interface ServerModule {
  /** Stable id, the fork registry's own and the name `serverpanel.bootstrap`
   *  takes. Never the title: a translated string is not an identity. */
  readonly id: string
  readonly title: () => string
  /** One line saying what the module shows, for the launcher row. */
  readonly summary: () => string
  readonly icon: RailIconName
}

/** The eighteen host modules, in the order `docs/milestones/v0-10.md` names
 *  them. This order IS the untouched rail order, and the catalogue is the one
 *  place it is written. */
export const SERVER_MODULES: readonly ServerModule[] = [
  {
    id: 'monitor',
    title: () => t('rail.server.module.monitor.title', 'Monitor'),
    summary: () =>
      t('rail.server.module.monitor.summary', 'CPU, memory, disk and network on this host'),
    icon: 'MonitorIcon',
  },
  {
    id: 'services',
    title: () => t('rail.server.module.services.title', 'Services'),
    summary: () => t('rail.server.module.services.summary', 'Services running on this host'),
    icon: 'ActivityIcon',
  },
  {
    id: 'docker',
    title: () => t('rail.server.module.docker.title', 'Docker'),
    summary: () => t('rail.server.module.docker.summary', 'Containers and images on this host'),
    icon: 'ContainerIcon',
  },
  {
    id: 'logs',
    title: () => t('rail.server.module.logs.title', 'Logs'),
    summary: () => t('rail.server.module.logs.summary', 'What this host writes to its logs'),
    icon: 'ScrollTextIcon',
  },
  {
    id: 'cron',
    title: () => t('rail.server.module.cron.title', 'Cron'),
    summary: () => t('rail.server.module.cron.summary', 'Scheduled jobs and when they last ran'),
    icon: 'ClockIcon',
  },
  {
    id: 'nginx',
    title: () => t('rail.server.module.nginx.title', 'Nginx'),
    summary: () => t('rail.server.module.nginx.summary', 'Sites, upstreams and the configuration'),
    icon: 'GlobeIcon',
  },
  {
    id: 'keys',
    title: () => t('rail.server.module.keys.title', 'SSH keys'),
    summary: () => t('rail.server.module.keys.summary', 'Keys and authorised keys on this host'),
    icon: 'KeyIcon',
  },
  {
    id: 'packages',
    title: () => t('rail.server.module.packages.title', 'Packages'),
    summary: () =>
      t('rail.server.module.packages.summary', 'Installed packages and the updates waiting'),
    icon: 'PackageIcon',
  },
  {
    id: 'git',
    title: () => t('rail.server.module.git.title', 'Git'),
    summary: () => t('rail.server.module.git.summary', 'Repositories, branches and working trees'),
    icon: 'GitMergeIcon',
  },
  {
    id: 'ports',
    title: () => t('rail.server.module.ports.title', 'Ports'),
    summary: () => t('rail.server.module.ports.summary', 'Listening ports and open connections'),
    icon: 'NetworkIcon',
  },
  {
    id: 'disk',
    title: () => t('rail.server.module.disk.title', 'Disk'),
    summary: () => t('rail.server.module.disk.summary', 'Volumes, filesystems and their usage'),
    icon: 'HardDriveIcon',
  },
  {
    id: 'security',
    title: () => t('rail.server.module.security.title', 'Security'),
    summary: () => t('rail.server.module.security.summary', 'Users, firewall and the login policy'),
    icon: 'ShieldIcon',
  },
  {
    id: 'database',
    title: () => t('rail.server.module.database.title', 'Database'),
    summary: () => t('rail.server.module.database.summary', 'Databases and their schemas'),
    icon: 'DatabaseIcon',
  },
  {
    id: 'ollama',
    title: () => t('rail.server.module.ollama.title', 'Ollama'),
    summary: () =>
      t('rail.server.module.ollama.summary', 'Local models and the runtime that serves them'),
    icon: 'CpuIcon',
  },
  {
    id: 'deploy',
    title: () => t('rail.server.module.deploy.title', 'Deploy an app'),
    summary: () => t('rail.server.module.deploy.summary', 'Deployment targets and their releases'),
    icon: 'RocketIcon',
  },
  {
    id: 'snippets',
    title: () => t('rail.server.module.snippets.title', 'Saved commands'),
    summary: () =>
      t('rail.server.module.snippets.summary', 'Saved commands and files for this host'),
    icon: 'TextQuoteIcon',
  },
  {
    id: 'widgets',
    title: () => t('rail.server.module.widgets.title', 'Widgets'),
    summary: () =>
      t('rail.server.module.widgets.summary', 'Small read-only panels about this host'),
    icon: 'LayoutGridIcon',
  },
  {
    id: 'files',
    title: () => t('rail.server.module.files.title', 'Files'),
    summary: () => t('rail.server.module.files.summary', 'Files and directories on this host'),
    icon: 'FileIcon',
  },
]

/** The module a stored id names, or undefined for an id this build does not
 *  register (an arrangement written by a build with more modules). */
export function serverModuleById(
  id: string,
  modules: readonly ServerModule[] = SERVER_MODULES,
): ServerModule | undefined {
  return modules.find((module) => module.id === id)
}

/** The rail item id a module row is stored and drawn under. */
const MODULE_RAIL_PREFIX = 'module:'

/** The arrangement's key for a module row (`nocx-e6kmg.9`).
 *
 *  THE NAMESPACE IS LOAD-BEARING. The rail's top zone is one list shared with
 *  the built-in side panels, whose ids are `files`, `ports` and `git` — and
 *  those are three of this catalogue's module ids, because the id is the
 *  fork's and not a label we may change. Without the prefix one list would
 *  hold one key for two elements: `resolveRailLayout` would drop the module
 *  row as a duplicate, and the rail would draw the panel's button for the
 *  module. */
export function serverModuleRailId(moduleId: string): string {
  return `${MODULE_RAIL_PREFIX}${moduleId}`
}

/** The module id behind a rail item id, or undefined for anything that is not
 *  a module row (a side panel's own id, an action's). */
export function serverModuleIdOfRailId(railId: string): string | undefined {
  return railId.startsWith(MODULE_RAIL_PREFIX) ? railId.slice(MODULE_RAIL_PREFIX.length) : undefined
}
