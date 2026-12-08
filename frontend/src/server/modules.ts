/**
 * Server modules — the one catalogue of modules the right rail can offer.
 *
 * WHAT A MODULE IS, HERE. A module is a named surface of the Server Panel: a
 * thing a person may pin out as a button on the rail, leave in the Server list
 * or hide. This file owns the SET, and nothing else does: the rail, the
 * launcher list and the customization dialog all read it, so a module exists
 * because it is declared here and not because a surface remembered to add a
 * row (`nocx-zs789`).
 *
 * The icon is `ActivityIcon` (Lucide `activity`), not `LayersIcon`:
 * `Layers` belongs to the workspace chip, and two rail surfaces wearing one
 * glyph is how a rail button becomes ambiguous (nocx-y5jx1).
 *
 * WHY `Services` IS ALONE. `docs/milestones/v0-10.md` admits a module only
 * once its operations pass the same checks as everything else: `Logs` and
 * `Docker` are NOT announced as working until then. A catalogue row is a
 * promise to a person that the module will open, so an unverified module is
 * absent rather than present-and-broken — the rail's own list is the place
 * that promise is made visible.
 *
 * The catalogue is a value, not a registry with side effects: a module's title
 * and summary are ACCESSORS, for the same reason `SidebarViewDescriptor.title`
 * is one — the sidebar outlives a locale switch, and a string captured when
 * this module was constructed is the language the app started in.
 */

import type { Component } from 'solid-js'
import { t } from '../i18n/locale-model'
import { ActivityIcon } from '../ui/icons'

export interface ServerModule {
  /** Stable id, the key the arrangement is stored under. Never the title: a
   *  translated string is not an identity, and an id that changes with the
   *  language loses the person's arrangement on every switch. */
  readonly id: string
  readonly title: () => string
  /** One line saying what the module shows, for the launcher row. */
  readonly summary: () => string
  readonly icon: Component
}

export const SERVER_MODULES: readonly ServerModule[] = [
  {
    id: 'services',
    title: () => t('rail.server.module.services.title', 'Services'),
    summary: () => t('rail.server.module.services.summary', 'Services running on this host'),
    icon: ActivityIcon,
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
