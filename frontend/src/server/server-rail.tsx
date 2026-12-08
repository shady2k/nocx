/**
 * ServerRail — the activity bar's server group: one «Server» button, the
 * modules a person pinned out beside it, and the two surfaces that arrange
 * them (nocx-zs789, nocx-e6kmg.2).
 *
 * WHAT THIS IS. The right rail's server half, and only that. It sits below the
 * side-panel views, separated by a hairline, and it never touches `#sidebar`:
 * the launcher is a popover, the customization is a dialog, and the terminal's
 * viewport does not move for either. The side-panel views keep their own
 * `railIndicator`; a server module is a TAB launcher, so it never wears one.
 *
 * TWO HALVES, AND THEY ARE SEPARATE ON PURPOSE (nocx-e6kmg.2). The rail's
 * markup belongs to the kit's single owner (`ui/activity-rail.tsx`), so this
 * file supplies DATA: `groups()` describes the hub and the pinned modules —
 * ids, labels, icons, handlers — and never a `<div>` of its own. What is left
 * of the old component is the part that is NOT a rail slot: the launcher
 * popover, the context menu and the customization dialog, all portalled out of
 * the bar so their controls are not part of its keyboard walk. That is
 * `ServerRailOverlays`, mounted by the composition root into its own host and
 * disposed with the sidebar.
 *
 * WHERE THE ANSWER LIVES. The arrangement is not this file's state. The
 * UI-state document owns it (`frontend/src/uistate-client.ts`), the pure model
 * in `rail-layout.ts` repairs and edits it, and this file draws what that
 * model returns and reports what a person did. A second copy here — a signal
 * that mirrored the layout "just while the popover is open" — is exactly the
 * second owner the card forbids, and the first tab switch would make the two
 * disagree.
 *
 * WHAT IS DELIBERATELY NOT HERE. The Server Panel tab itself (`nocx-y5jx1`).
 * Clicking a module therefore opens this rail's launcher at that module's row
 * — where it can be unpinned, hidden or found again on another host — rather
 * than pretending to open a panel this build does not have. When the tab
 * lands, this is the one call that changes.
 */

import {
  For,
  Show,
  createMemo,
  createSignal,
  type Accessor,
  type Component,
  type Setter,
  type JSX,
} from 'solid-js'
import { Dynamic, Portal, render } from 'solid-js/web'
import { Badge } from '../ui/badge'
import { Button } from '../ui/button'
import { ContextMenu, type ContextMenuItem } from '../ui/context-menu'
import { Dialog } from '../ui/dialog'
import { EmptyState } from '../ui/empty-state'
import { IconButton } from '../ui/icon-button'
import { Popover } from '../ui/popover'
import { SegmentedControl } from '../ui/segmented-control'
import { StatusDot } from '../ui/status-dot'
import type { ActivityRailButton, ActivityRailGroup } from '../ui/activity-rail'
import {
  ArrowDownIcon,
  ArrowDownUpIcon,
  ArrowUpIcon,
  EyeIcon,
  PinIcon,
  ResetIcon,
  ServerIcon,
  SettingsIcon,
} from '../ui/icons'
import { t } from '../i18n/locale-model'
import {
  defaultRailLayout,
  isCustomRailLayout,
  listedModuleIds,
  moveRailModule,
  moveRailModuleTo,
  railModuleIds,
  resolveRailLayout,
  withRailPlacement,
  type RailModule,
  type RailModulePlacement,
} from './rail-layout'
import { SERVER_MODULES, serverModuleById, type ServerModule } from './modules'

export interface ServerRailProps {
  /** The stored arrangement, exactly as the UI-state document holds it. It is
   *  repaired against the catalogue on read, never trusted as names. An
   *  accessor, because the rail is mounted once and the document arrives and
   *  changes afterwards. */
  layout: () => readonly RailModule[]
  /** Persist a new arrangement. The owner of the value is the UI-state
   *  document, which is why this component reports and never stores. */
  onLayoutChange: (next: readonly RailModule[]) => void
  /** The machine the ACTIVE tab speaks for, or null when that tab is not an
   *  SSH one. A function because the answer changes without this component
   *  re-mounting: switching tabs is exactly the gesture the rail must follow. */
  activeMachine: () => string | null
  /** The place a person connects from. The rail must offer a way out of its
   *  empty state rather than only naming it. */
  onOpenConnections: () => void
  onOpenModule?: (id: string) => void
  /** The catalogue. Injectable so a test can hold three modules and prove
   *  reordering; the product passes nothing and gets `SERVER_MODULES`. */
  modules?: readonly ServerModule[]
}

type MenuState =
  | { kind: 'hub'; x: number; y: number; anchor: HTMLElement }
  | { kind: 'module'; id: string; x: number; y: number; anchor: HTMLElement }

/** A copy with fresh objects: the draft in the dialog is edited freely and
 *  must not mutate the array the document handed in. */
function copyRail(layout: readonly RailModule[]): RailModule[] {
  return layout.map((entry) => ({ id: entry.id, placement: entry.placement }))
}

/**
 * Everything the rail's data and its overlays need, in one object.
 *
 * The signals live here rather than in a component because the two halves are
 * mounted into different hosts: the buttons go through `ui/activity-rail.tsx`
 * (which draws them), and the popover/menu/dialog through
 * `ServerRailOverlays` (which portals them out of the bar). One owner, two
 * mounts.
 */
export interface ServerRailController {
  readonly props: ServerRailProps
  readonly groups: () => readonly ActivityRailGroup[]
  readonly modules: Accessor<readonly ServerModule[]>
  readonly catalogue: Accessor<readonly string[]>
  readonly pinned: Accessor<readonly string[]>
  readonly listed: Accessor<readonly string[]>
  readonly header: Accessor<JSX.Element | undefined>
  readonly launcherOpen: Accessor<boolean>
  readonly launcherAnchor: Accessor<HTMLElement | null>
  readonly launcherModule: Accessor<string | null>
  readonly menu: Accessor<MenuState | null>
  readonly setMenu: Setter<MenuState | null>
  readonly customizing: Accessor<boolean>
  readonly setCustomizing: Setter<boolean>
  readonly draft: Accessor<RailModule[]>
  readonly setDraft: Setter<RailModule[]>
  readonly dragging: Accessor<string | null>
  readonly setDragging: Setter<string | null>
  readonly closeLauncher: () => void
  readonly openCustomize: () => void
  readonly openLauncher: (anchor: HTMLElement, moduleId: string | null) => void
  readonly commit: (next: readonly RailModule[]) => void
  readonly setPlacement: (id: string, placement: RailModulePlacement) => void
  readonly menuItems: (state: MenuState) => ContextMenuItem[]
  readonly moveDraft: (id: string, delta: -1 | 1) => void
  readonly dropOn: (targetId: string) => void
  readonly defaultDraft: () => boolean
}

export function createServerRail(props: ServerRailProps): ServerRailController {
  const modules = createMemo<readonly ServerModule[]>(() => props.modules ?? SERVER_MODULES)
  const catalogue = createMemo<readonly string[]>(() => modules().map((module) => module.id))
  /** The arrangement as drawn: every catalogued module once, in stored order. */
  const layout = createMemo(() => resolveRailLayout(props.layout(), catalogue()))
  const pinned = createMemo(() => railModuleIds(layout()))
  const listed = createMemo(() => listedModuleIds(layout()))

  /** The launcher's header names the host it is about — and is ABSENT when
   *  there is no host, because the body's empty state then says the same thing
   *  in a sentence with the control that fixes it. A header repeating
   *  "No active SSH connection" above that sentence is the same answer twice. */
  const header = createMemo(() => {
    const machine = props.activeMachine()
    if (machine === null) return undefined
    return (
      <span class="server-rail__host" data-server-host={machine}>
        <StatusDot tone="ok" accessibleName={t('rail.server.connected', 'Connected')}>
          {machine}
        </StatusDot>
      </span>
    )
  })

  const [launcherOpen, setLauncherOpen] = createSignal(false)
  const [launcherAnchor, setLauncherAnchor] = createSignal<HTMLElement | null>(null)
  /** The pinned module the launcher hangs from, if any — an unpin must not
   *  leave the panel floating over nothing after its button is gone. */
  const [launcherModule, setLauncherModule] = createSignal<string | null>(null)
  let hub: HTMLElement | undefined
  const [menu, setMenu] = createSignal<MenuState | null>(null)
  const [customizing, setCustomizing] = createSignal(false)
  const [draft, setDraft] = createSignal<RailModule[]>([])
  const [dragging, setDragging] = createSignal<string | null>(null)

  const openLauncher = (anchor: HTMLElement, moduleId: string | null): void => {
    if (launcherOpen() && launcherAnchor() === anchor) {
      setLauncherOpen(false)
      return
    }
    setLauncherAnchor(anchor)
    setLauncherModule(moduleId)
    setLauncherOpen(true)
  }

  const closeLauncher = (): void => {
    setLauncherOpen(false)
  }

  const openCustomize = (): void => {
    setMenu(null)
    setLauncherOpen(false)
    setDraft(copyRail(layout()))
    setCustomizing(true)
  }

  const commit = (next: readonly RailModule[]): void => {
    props.onLayoutChange(next)
    // A launcher that hung from a button the change removed has nothing left
    // to be attached to; it closes rather than re-homing itself to the hub,
    // which would move a panel the person is reading.
    const from = launcherModule()
    if (from !== null && !next.some((e) => e.id === from && e.placement === 'rail')) {
      setLauncherOpen(false)
    }
  }

  const setPlacement = (id: string, placement: RailModulePlacement): void => {
    commit(withRailPlacement(layout(), id, placement))
  }

  const menuItems = (state: MenuState): ContextMenuItem[] => {
    if (state.kind === 'hub') {
      const items: ContextMenuItem[] = [
        {
          id: 'customize',
          label: t('rail.server.customize', 'Customize rail…'),
          icon: SettingsIcon,
          onSelect: openCustomize,
        },
      ]
      // Offered only when there is something to reset: an action that would
      // do nothing is a row that teaches the person the menu is broken.
      if (isCustomRailLayout(props.layout())) {
        items.push({
          id: 'reset',
          label: t('rail.server.context.reset', 'Reset to default'),
          icon: ResetIcon,
          // The DOCUMENT's untouched state is the empty list — "no modules
          // means the default, where every catalogue module sits in the
          // Server list". Writing the catalogue out instead would store an
          // arrangement that merely equals the default, which
          // `isCustomRailLayout` reads as "arranged": the Reset row would
          // survive its own click and keep offering an action that does
          // nothing (and a module added by a later build would be missing
          // from a list nobody meant to freeze).
          onSelect: () => commit([]),
        })
      }
      return items
    }
    const index = pinned().indexOf(state.id)
    const items: ContextMenuItem[] = []
    // The ends of the rail carry no movement row at all: the kit's menu has
    // no disabled item, and a row that refuses on click is worse than a row
    // that is not there.
    if (index > 0) {
      items.push({
        id: 'up',
        label: t('rail.server.context.moveUp', 'Move up'),
        icon: ArrowUpIcon,
        onSelect: () => commit(moveRailModule(layout(), state.id, -1)),
      })
    }
    if (index >= 0 && index < pinned().length - 1) {
      items.push({
        id: 'down',
        label: t('rail.server.context.moveDown', 'Move down'),
        icon: ArrowDownIcon,
        onSelect: () => commit(moveRailModule(layout(), state.id, 1)),
      })
    }
    items.push(
      {
        id: 'unpin',
        label: t('rail.server.context.unpin', 'Remove from rail'),
        icon: PinIcon,
        onSelect: () => setPlacement(state.id, 'menu'),
      },
      {
        id: 'hide',
        label: t('rail.server.context.hide', 'Hide module'),
        icon: EyeIcon,
        onSelect: () => setPlacement(state.id, 'hidden'),
      },
      {
        id: 'customize',
        label: t('rail.server.customize', 'Customize rail…'),
        icon: SettingsIcon,
        onSelect: openCustomize,
      },
    )
    return items
  }

  const moveDraft = (id: string, delta: -1 | 1): void => {
    // The DIALOG's order is the whole list's, not the rail's: every module
    // has a row here, so a step must cross a list-only module rather than
    // skip over it (that is `moveRailModule`, which only the rail's menu
    // needs).
    setDraft((current) => {
      const index = current.findIndex((entry) => entry.id === id)
      if (index < 0) return current
      return moveRailModuleTo(current, id, index + delta)
    })
  }

  const dropOn = (targetId: string): void => {
    const from = dragging()
    setDragging(null)
    if (from === null || from === targetId) return
    const index = draft().findIndex((entry) => entry.id === targetId)
    if (index < 0) return
    setDraft((current) => moveRailModuleTo(current, from, index))
  }

  const defaultDraft = (): boolean => {
    const base = defaultRailLayout(catalogue())
    const current = draft()
    return (
      base.length === current.length &&
      base.every(
        (entry, i) => entry.id === current[i].id && entry.placement === current[i].placement,
      )
    )
  }

  // ── The rail's DATA ───────────────────────────────────────────────────
  // The hub and every pinned module, described — never drawn. The kit's rail
  // owner renders the group, the divider and one real `IconButton` per slot.

  // Stable descriptors, reactive values: `For` keys on identity, so a fresh
  // object per launcher toggle would replace the button the popover is
  // anchored to.
  const hubSlot = createMemo((): ActivityRailButton => ({
    id: 'server-hub',
    title: t('rail.server.hub', 'Server'),
    icon: ServerIcon,
    tabIndex: -1,
    hasPopup: true,
    get expanded() {
      return launcherOpen()
    },
    data: { 'data-server-hub': '' },
    onClick: (event: MouseEvent) => {
      hub = event.currentTarget as HTMLElement
      openLauncher(hub, null)
    },
    onContextMenu: (event: MouseEvent) => {
      event.preventDefault()
      setMenu({
        kind: 'hub',
        x: event.clientX,
        y: event.clientY,
        anchor: event.currentTarget as HTMLElement,
      })
    },
  }))

  const moduleSlots = createMemo((): ActivityRailButton[] =>
    pinned().flatMap((id) => {
      const desc = serverModuleById(id, modules())
      if (!desc) return []
      return [
        {
          id: `server-module-${id}`,
          title: desc.title(),
          icon: desc.icon,
          tabIndex: -1,
          get hasPopup() {
            return !props.activeMachine()
          },
          get expanded() {
            return props.activeMachine() ? undefined : launcherOpen() && launcherModule() === id
          },
          data: { 'data-server-module': id },
          onClick: (event: MouseEvent) => {
            if (props.activeMachine() && props.onOpenModule) props.onOpenModule(id)
            else openLauncher(event.currentTarget as HTMLElement, id)
          },
          onContextMenu: (event: MouseEvent) => {
            event.preventDefault()
            setMenu({
              kind: 'module',
              id,
              x: event.clientX,
              y: event.clientY,
              anchor: event.currentTarget as HTMLElement,
            })
          },
        },
      ]
    }),
  )

  const groups = createMemo((): readonly ActivityRailGroup[] => [
    {
      id: 'server',
      label: t('rail.server.group', 'Server'),
      divider: true,
      class: 'activity-bar-server',
      data: { 'data-server-rail': '' },
      buttons: [hubSlot(), ...moduleSlots()],
    },
  ])

  return {
    props,
    groups,
    modules,
    catalogue,
    pinned,
    listed,
    header,
    launcherOpen,
    launcherAnchor,
    launcherModule,
    menu,
    setMenu,
    customizing,
    setCustomizing,
    draft,
    setDraft,
    setDragging,
    dragging,
    closeLauncher,
    openCustomize,
    openLauncher,
    commit,
    setPlacement,
    menuItems,
    moveDraft,
    dropOn,
    defaultDraft,
  }
}

/**
 * The parts of the server rail that are NOT slots: the launcher popover, its
 * context menu and the customization dialog. Portalled out of the bar, so
 * their controls never join its roving-tabindex walk (nocx-zs789).
 */
export const ServerRailOverlays: Component<{ controller: ServerRailController }> = (props) => {
  // The controller is one stable object handed in by the composition root; it
  // is a dependency, not a reactive value, and nothing ever swaps it. Reading
  // it once keeps the overlay's own signals the only reactive thing here.
  // eslint-disable-next-line solid/reactivity -- injected dependency, never replaced
  const c = props.controller
  const {
    props: railProps,
    modules,
    pinned,
    listed,
    header,
    launcherOpen,
    launcherAnchor,
    menu,
    setMenu,
    customizing,
    setCustomizing,
    draft,
    setDraft,
    setDragging,
    closeLauncher,
    openCustomize,
    commit,
    setPlacement,
    menuItems,
    moveDraft,
    dropOn,
    defaultDraft,
  } = c
  const catalogue = c.catalogue

  return (
    <>
      <Popover
        open={launcherOpen()}
        anchor={() => launcherAnchor()}
        onClose={closeLauncher}
        ariaLabel={t('rail.server.launcher', 'Server modules')}
        data-testid="server-launcher"
        header={header()}
        footer={
          <Button variant="ghost" size="sm" onClick={openCustomize}>
            {t('rail.server.customize', 'Customize rail…')}
          </Button>
        }
      >
        <Show
          when={railProps.activeMachine()}
          fallback={
            <EmptyState
              icon={<ServerIcon />}
              title={t('rail.server.noHost.title', 'No active SSH connection')}
              description={t(
                'rail.server.noHost.description',
                'Switch to an SSH tab or open a connection to use the Server Panel.',
              )}
              action={
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => {
                    closeLauncher()
                    railProps.onOpenConnections()
                  }}
                >
                  {t('rail.server.noHost.action', 'Open connections')}
                </Button>
              }
            />
          }
        >
          <Show
            when={listed().length > 0}
            fallback={
              <EmptyState
                icon={<ServerIcon />}
                title={t('rail.server.allHidden.title', 'All server modules are hidden')}
                description={t(
                  'rail.server.allHidden.description',
                  'Show a module again to use it on this host.',
                )}
                action={
                  <Button variant="ghost" size="sm" onClick={openCustomize}>
                    {t('rail.server.customize', 'Customize rail…')}
                  </Button>
                }
              />
            }
          >
            <ul class="server-rail__list" aria-label={t('rail.server.group', 'Server')}>
              <For each={listed()}>
                {(id) => {
                  const module = () => serverModuleById(id, modules())
                  const isPinned = () => pinned().includes(id)
                  return (
                    <Show when={module()}>
                      {(desc) => (
                        <li class="server-rail__row" data-module-row={id}>
                          <span class="server-rail__row-icon" aria-hidden="true">
                            <Dynamic component={desc().icon} />
                          </span>
                          <Button
                            variant="ghost"
                            onClick={() => {
                              closeLauncher()
                              railProps.onOpenModule?.(id)
                            }}
                          >
                            {desc().title()}
                          </Button>
                          <span class="server-rail__row-summary">{desc().summary()}</span>
                          <IconButton
                            size="xs"
                            data-module-pin={id}
                            selected={isPinned()}
                            aria-pressed={isPinned()}
                            title={
                              isPinned()
                                ? t('rail.server.unpin', 'Remove {module} from the rail', {
                                    module: desc().title(),
                                  })
                                : t('rail.server.pin', 'Pin {module} to the rail', {
                                    module: desc().title(),
                                  })
                            }
                            ariaLabel={
                              isPinned()
                                ? t('rail.server.unpin', 'Remove {module} from the rail', {
                                    module: desc().title(),
                                  })
                                : t('rail.server.pin', 'Pin {module} to the rail', {
                                    module: desc().title(),
                                  })
                            }
                            onClick={() => setPlacement(id, isPinned() ? 'menu' : 'rail')}
                          >
                            <PinIcon />
                          </IconButton>
                        </li>
                      )}
                    </Show>
                  )
                }}
              </For>
            </ul>
          </Show>
        </Show>
      </Popover>

      <ContextMenu
        open={menu() !== null}
        x={menu()?.x ?? 0}
        y={menu()?.y ?? 0}
        anchor={menu()?.anchor}
        header={
          menu()?.kind === 'module'
            ? (serverModuleById((menu() as { id: string }).id, modules())?.title() ?? undefined)
            : undefined
        }
        items={menu() ? menuItems(menu()!) : []}
        onClose={() => setMenu(null)}
      />

      {/* PORTALED OUT OF THE ACTIVITY BAR, because this surface is mounted
          beside a `role="toolbar"` with one roving tabindex stop and a keydown
          handler that acts on the focused button; a dialog left in that
          subtree puts its own buttons in the same walk (the closed `<dialog>`
          is in the DOM, only hidden) and its Enter/Space bubbles up into the
          bar's handler, so "Save" would click a rail button instead
          (nocx-zs789). The kit's Popover and ContextMenu portal for the same
          reason; this is the surface that lives beside a toolbar, so it
          portals explicitly. */}
      <Portal>
        <Dialog
          open={customizing()}
          closeAria={t('ui.dialog.closeAria', 'Close dialog')}
          closeTitle={t('ui.dialog.closeTitle', 'Close')}
          onClose={() => setCustomizing(false)}
          title={t('rail.server.dialog.title', 'Customize right rail')}
          size="md"
          footer={
            <>
              <Button
                variant="ghost"
                onClick={() => setDraft(defaultRailLayout(catalogue()))}
                disabled={defaultDraft()}
              >
                {t('rail.server.dialog.reset', 'Reset to default')}
              </Button>
              <Button variant="default" onClick={() => setCustomizing(false)}>
                {t('rail.server.dialog.cancel', 'Cancel')}
              </Button>
              <Button
                variant="primary"
                onClick={() => {
                  commit(draft())
                  setCustomizing(false)
                }}
              >
                {t('rail.server.dialog.save', 'Save')}
              </Button>
            </>
          }
        >
          <p class="server-rail__intro">
            {t(
              'rail.server.dialog.description',
              'Choose what sits on the rail, what stays in the Server list, and what is hidden.',
            )}
          </p>
          <ul class="server-rail__customize">
            <For each={draft()}>
              {(entry, index) => {
                const module = () => serverModuleById(entry.id, modules())
                return (
                  <Show when={module()}>
                    {(desc) => (
                      <li
                        class="server-rail__customize-row"
                        data-customize-row={entry.id}
                        draggable={true}
                        onDragStart={(event) => {
                          setDragging(entry.id)
                          event.dataTransfer?.setData('text/plain', entry.id)
                        }}
                        onDragEnd={() => setDragging(null)}
                        onDragOver={(event) => {
                          event.preventDefault()
                        }}
                        onDrop={(event) => {
                          event.preventDefault()
                          dropOn(entry.id)
                        }}
                      >
                        <span
                          class="server-rail__grip"
                          title={t('rail.server.dialog.drag', 'Drag to reorder')}
                          aria-hidden="true"
                        >
                          <ArrowDownUpIcon />
                        </span>
                        <span class="server-rail__row-icon" aria-hidden="true">
                          <Dynamic component={desc().icon} />
                        </span>
                        <span class="server-rail__row-text">
                          <span class="server-rail__row-title">{desc().title()}</span>
                          <span class="server-rail__row-summary">{desc().summary()}</span>
                        </span>
                        <span class="server-rail__row-order">
                          <IconButton
                            size="xs"
                            data-module-up={entry.id}
                            disabled={index() === 0}
                            title={t('rail.server.dialog.moveUp', 'Move {module} up', {
                              module: desc().title(),
                            })}
                            ariaLabel={t('rail.server.dialog.moveUp', 'Move {module} up', {
                              module: desc().title(),
                            })}
                            onClick={() => moveDraft(entry.id, -1)}
                          >
                            <ArrowUpIcon />
                          </IconButton>
                          <IconButton
                            size="xs"
                            data-module-down={entry.id}
                            disabled={index() === draft().length - 1}
                            title={t('rail.server.dialog.moveDown', 'Move {module} down', {
                              module: desc().title(),
                            })}
                            ariaLabel={t('rail.server.dialog.moveDown', 'Move {module} down', {
                              module: desc().title(),
                            })}
                            onClick={() => moveDraft(entry.id, 1)}
                          >
                            <ArrowDownIcon />
                          </IconButton>
                        </span>
                        <SegmentedControl
                          options={[
                            {
                              value: 'rail',
                              label: t('rail.server.dialog.placement.rail', 'On the rail'),
                            },
                            {
                              value: 'menu',
                              label: t('rail.server.dialog.placement.menu', 'In the menu'),
                            },
                            {
                              value: 'hidden',
                              label: t('rail.server.dialog.placement.hidden', 'Hidden'),
                            },
                          ]}
                          value={entry.placement}
                          ariaLabel={t(
                            'rail.server.dialog.placementAria',
                            'Where {module} appears',
                            {
                              module: desc().title(),
                            },
                          )}
                          onChange={(next) =>
                            setDraft((current) =>
                              withRailPlacement(current, entry.id, next as RailModulePlacement),
                            )
                          }
                        />
                      </li>
                    )}
                  </Show>
                )
              }}
            </For>
          </ul>
          <Show when={draft().every((entry) => entry.placement === 'hidden')}>
            <p class="server-rail__warning">
              <Badge tone="warning">
                {t('rail.server.dialog.allHidden', 'Every module is hidden')}
              </Badge>{' '}
              {t(
                'rail.server.dialog.allHiddenHint',
                'The Server list will say so and offer this dialog back.',
              )}
            </p>
          </Show>
        </Dialog>
      </Portal>
    </>
  )
}

/**
 * Mount the server rail into a host of its own: the overlays render into
 * `host` and the returned `groups` is the DATA the rail owner draws. The
 * composition root hands `groups` to `mountSidebar`, so the rail's buttons and
 * its overlays share one controller while living in two roots.
 */
export function mountServerRail(
  host: HTMLElement,
  props: ServerRailProps,
): { readonly groups: () => readonly ActivityRailGroup[]; dispose: () => void } {
  const controller = createServerRail(props)
  const dispose = render(() => <ServerRailOverlays controller={controller} />, host)
  return { groups: controller.groups, dispose }
}
