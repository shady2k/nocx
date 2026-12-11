/**
 * RailArranger — the right rail's top zone, arranged in place (nocx-y5jx1).
 *
 * WHAT IT IS. The two surfaces that edit the top zone's arrangement: a
 * context menu on the rail itself (a button's row or the empty zone's) and
 * the customization dialog. Both read the arrangement from the UI-state
 * document through the composition root and report edits back; neither keeps
 * a copy. There is no intermediate popover and no hub button: the person
 * right-clicks WHAT THEY WANT TO CHANGE, and the whole top zone — built-in
 * side panels and server modules alike — is one list in both surfaces.
 *
 * WHY THE COMPONENT, NOT THE SIDEBAR. The sidebar draws; this edits. The
 * draw half cannot own the dialog too without becoming a second owner of
 * "what the arrangement is", and the sidebar is rebuilt per connection while
 * an arrangement survives one.
 *
 * WHERE IT MOUNTS. Inside the activity bar, like the sidebar — so the
 * portalled pieces MUST portal: the kit ContextMenu does, and the Dialog is
 * wrapped in a <Portal> here for the same reason its predecessor was (a
 * closed <dialog> inside [role="toolbar"] joins the roving-tabindex walk and
 * its Enter bubbles into the bar's keydown handler — nocx-zs789).
 */

import { For, Show, createEffect, createMemo, createSignal } from 'solid-js'
import { Portal } from 'solid-js/web'
import { Button } from './ui/button'
import { Checkbox } from './ui/checkbox'
import { ContextMenu, type ContextMenuItem } from './ui/context-menu'
import { Dialog } from './ui/dialog'
import { RailIcon, type RailIconName } from './ui/activity-rail'
import { IconButton } from './ui/icon-button'
import {
  ArrowDownIcon,
  ArrowUpIcon,
  EyeIcon,
  GripVerticalIcon,
  ResetIcon,
  SettingsIcon,
} from './ui/icons'
import { t } from './i18n/locale-model'
import {
  defaultRailLayout,
  isCustomRailLayout,
  moveRailItem,
  moveRailItemAmongVisible,
  moveRailItemTo,
  withRailVisibility,
  type RailItem,
} from './rail-layout'

/** One catalogue entry: an element the top zone can name. The sidebar owns
 *  the side panels' descriptors, the server modules own theirs, and the
 *  composition root merges the two into this shape — the one thing both
 *  surfaces need. */
export interface RailCatalogEntry {
  readonly id: string
  /** What kind of surface the id names — the dialog row's type label.
   *  `panel` opens the sidebar panel, `module` opens its own tab. */
  readonly kind: 'panel' | 'module'
  readonly title: () => string
  readonly icon: RailIconName
}

/** A right-click on the rail: at a point, about an element — or about the
 *  zone itself when the pointer was on no button. */
export interface RailMenuRequest {
  readonly x: number
  readonly y: number
  readonly anchor: HTMLElement
  /** The element the menu is about, or null for the empty zone. */
  readonly id: string | null
}

interface RailArrangerProps {
  /** The right-click currently open, or null. Owned by the composition
   *  root: the sidebar reports the gesture, this draws the answer. */
  menu: RailMenuRequest | null
  onCloseMenu: () => void
  /** The customization dialog's open state, owned the same way: the bottom
   *  zone's Customize action and the context menu both reach it. */
  dialogOpen: boolean
  onDialogChange: (open: boolean) => void
  /** The stored arrangement, exactly as the UI-state document holds it. */
  layout: readonly RailItem[]
  onLayoutChange: (next: readonly RailItem[]) => void
  catalogue: readonly RailCatalogEntry[]
}

/** A copy with fresh objects: the draft in the dialog is edited freely and
 *  must not mutate the array the document handed in. */
function copyRail(layout: readonly RailItem[]): RailItem[] {
  return layout.map((entry) => ({ id: entry.id, visible: entry.visible }))
}

export function RailArranger(props: RailArrangerProps) {
  const byId = createMemo(() => new Map(props.catalogue.map((e) => [e.id, e])))
  const entry = (id: string): RailCatalogEntry | undefined => byId().get(id)
  const kindLabel = (kind: RailCatalogEntry['kind']): string =>
    kind === 'panel' ? t('rail.itemKind.panel', 'Side panel') : t('rail.itemKind.module', 'Tab')

  /** The catalogue's ids, in catalogue order — the untouched default, and
   *  what "arranged" is measured against. */
  const catalogueIds = (): string[] => props.catalogue.map((item) => item.id)
  const isArranged = (): boolean => isCustomRailLayout(props.layout, catalogueIds())

  const openCustomize = (): void => {
    props.onCloseMenu()
    setDraft(copyRail(props.layout))
    props.onDialogChange(true)
  }

  /** Reset to the DOCUMENT's untouched state — the empty list — and not to
   *  the catalogue written out. Writing the catalogue instead would store an
   *  arrangement that merely equals the default, which `isCustomRailLayout`
   *  reads as "arranged": the Reset row would survive its own click, and an
   *  element a later build adds would be missing from a list nobody meant
   *  to freeze. */
  const reset = (): void => {
    props.onLayoutChange([])
    props.onCloseMenu()
  }

  const menuItems = (): ContextMenuItem[] => {
    const request = props.menu
    if (request === null) return []
    if (request.id === null) {
      const items: ContextMenuItem[] = [
        {
          id: 'customize',
          label: t('rail.customize', 'Customize rail…'),
          icon: SettingsIcon,
          onSelect: openCustomize,
        },
      ]
      if (isArranged()) {
        items.push({
          id: 'reset',
          label: t('rail.context.reset', 'Reset to default'),
          icon: ResetIcon,
          onSelect: reset,
        })
      }
      return items
    }
    // The drawn buttons carry the visible half of the arrangement: move
    // relative to the NEIGHBOUR ON SCREEN (a hidden element between two
    // buttons must not make "above" look like a click that did nothing),
    // hide, and the two ways into the dialog and the reset. Bound to a
    // constant because the closures below are what the menu calls LATER, and
    // a narrowed `request.id` does not narrow inside them.
    const id = request.id
    const visibleIndex = props.layout
      .filter((item) => item.visible)
      .findIndex((item) => item.id === id)
    const visibleCount = props.layout.filter((item) => item.visible).length
    return [
      {
        id: 'up',
        label: t('rail.context.moveUp', 'Move up'),
        icon: ArrowUpIcon,
        disabled: visibleIndex <= 0,
        onSelect: () => props.onLayoutChange(moveRailItemAmongVisible(props.layout, id, -1)),
      },
      {
        id: 'down',
        label: t('rail.context.moveDown', 'Move down'),
        icon: ArrowDownIcon,
        disabled: visibleIndex < 0 || visibleIndex >= visibleCount - 1,
        onSelect: () => props.onLayoutChange(moveRailItemAmongVisible(props.layout, id, 1)),
      },
      {
        id: 'hide',
        label: t('rail.context.hide', 'Hide from the rail'),
        icon: EyeIcon,
        onSelect: () => props.onLayoutChange(withRailVisibility(props.layout, id, false)),
      },
      {
        id: 'customize',
        label: t('rail.customize', 'Customize rail…'),
        icon: SettingsIcon,
        onSelect: openCustomize,
      },
      ...(isArranged()
        ? [
            {
              id: 'reset' as const,
              label: t('rail.context.reset', 'Reset to default'),
              icon: ResetIcon,
              onSelect: reset,
            },
          ]
        : []),
    ]
  }

  // ── The dialog's draft ────────────────────────────────────────────────
  const [draft, setDraft] = createSignal<RailItem[]>([])
  const [dragging, setDragging] = createSignal<string | null>(null)

  // The draft is seeded from the document WHENEVER THE DIALOG OPENS, not only
  // by the context menu's way in: the bottom zone's Customize action (and any
  // later surface) opens the same dialog, and a draft initialized only on one
  // of the paths showed an empty list — and the "nothing is on the rail"
  // line — on every other one.
  createEffect(() => {
    if (!props.dialogOpen) return
    setDraft(copyRail(props.layout))
  })

  const moveDraft = (id: string, delta: -1 | 1): void => {
    setDraft((current) => {
      const index = current.findIndex((item) => item.id === id)
      if (index < 0) return current
      return moveRailItem(current, id, delta)
    })
  }

  const dropOn = (targetId: string): void => {
    const from = dragging()
    setDragging(null)
    if (from === null || from === targetId) return
    const index = draft().findIndex((item) => item.id === targetId)
    if (index < 0) return
    setDraft((current) => moveRailItemTo(current, from, index))
  }

  const defaultDraft = (): boolean => !isCustomRailLayout(draft(), catalogueIds())

  const commit = (): void => {
    props.onLayoutChange(draft())
    props.onDialogChange(false)
  }

  const menuHeader = (): string | undefined => {
    const request = props.menu
    if (request === null || request.id === null) return undefined
    return entry(request.id)?.title()
  }

  return (
    <>
      <ContextMenu
        open={props.menu !== null}
        x={props.menu?.x ?? 0}
        y={props.menu?.y ?? 0}
        anchor={props.menu?.anchor}
        header={menuHeader()}
        items={menuItems()}
        onClose={props.onCloseMenu}
      />

      <Portal>
        <Dialog
          open={props.dialogOpen}
          closeAria={t('ui.dialog.closeAria', 'Close dialog')}
          closeTitle={t('ui.dialog.closeTitle', 'Close')}
          onClose={() => props.onDialogChange(false)}
          title={t('rail.dialog.title', 'Customize right rail')}
          size="md"
          footerStart={
            <Button
              variant="default"
              onClick={() => setDraft(defaultRailLayout(catalogueIds()))}
              disabled={defaultDraft()}
            >
              {t('rail.dialog.reset', 'Reset to default')}
            </Button>
          }
          footer={
            <>
              <Button variant="default" onClick={() => props.onDialogChange(false)}>
                {t('rail.dialog.cancel', 'Cancel')}
              </Button>
              <Button variant="primary" onClick={commit}>
                {t('rail.dialog.save', 'Save')}
              </Button>
            </>
          }
        >
          <p class="rail-arranger__intro">
            {t(
              'rail.dialog.description',
              'Choose what sits on the rail, in which order, and what stays hidden.',
            )}
          </p>
          <ul class="rail-arranger__list">
            <For each={draft()}>
              {(item, index) => {
                const desc = () => entry(item.id)
                return (
                  <Show when={desc()}>
                    {(d) => (
                      <li
                        class="rail-arranger__row"
                        data-rail-row={item.id}
                        draggable={true}
                        onDragStart={(event) => {
                          setDragging(item.id)
                          event.dataTransfer?.setData('text/plain', item.id)
                        }}
                        onDragEnd={() => setDragging(null)}
                        onDragOver={(event) => {
                          event.preventDefault()
                        }}
                        onDrop={(event) => {
                          event.preventDefault()
                          dropOn(item.id)
                        }}
                      >
                        <span
                          class="rail-arranger__grip"
                          title={t('rail.dialog.drag', 'Drag to reorder')}
                          aria-hidden="true"
                        >
                          <GripVerticalIcon />
                        </span>
                        <span class="rail-arranger__icon" aria-hidden="true">
                          <RailIcon name={d().icon} />
                        </span>
                        <span class="rail-arranger__text">
                          <span class="rail-arranger__title">{d().title()}</span>
                          <span class="rail-arranger__kind">{kindLabel(d().kind)}</span>
                        </span>
                        <span class="rail-arranger__order">
                          <IconButton
                            size="xs"
                            data-rail-up={item.id}
                            disabled={index() === 0}
                            title={t('rail.dialog.moveUp', 'Move {name} up', {
                              name: d().title(),
                            })}
                            ariaLabel={t('rail.dialog.moveUp', 'Move {name} up', {
                              name: d().title(),
                            })}
                            onClick={() => moveDraft(item.id, -1)}
                          >
                            <ArrowUpIcon />
                          </IconButton>
                          <IconButton
                            size="xs"
                            data-rail-down={item.id}
                            disabled={index() === draft().length - 1}
                            title={t('rail.dialog.moveDown', 'Move {name} down', {
                              name: d().title(),
                            })}
                            ariaLabel={t('rail.dialog.moveDown', 'Move {name} down', {
                              name: d().title(),
                            })}
                            onClick={() => moveDraft(item.id, 1)}
                          >
                            <ArrowDownIcon />
                          </IconButton>
                        </span>
                        <Checkbox
                          variant="switch"
                          checked={item.visible}
                          onChange={(next) => {
                            setDraft((current) => withRailVisibility(current, item.id, next))
                          }}
                          ariaLabel={t('rail.dialog.visibleAria', 'Show {name} on the rail', {
                            name: d().title(),
                          })}
                        />
                      </li>
                    )}
                  </Show>
                )
              }}
            </For>
          </ul>
          <Show when={draft().every((item) => !item.visible)}>
            <p class="rail-arranger__quiet" data-rail-all-hidden>
              {t(
                'rail.dialog.allHidden',
                'Nothing is on the rail right now. Show an element to bring it back.',
              )}
            </p>
          </Show>
        </Dialog>
      </Portal>
    </>
  )
}
