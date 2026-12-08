/**
 * ActivityRail — the ONE owner of the right rail's markup (nocx-e6kmg.2).
 *
 * The rail's zones, groups and slots used to be assembled wherever a surface
 * had something to put there: the shell drew the views, the server surface was
 * handed in as a COMPONENT and mounted through `<Dynamic>`, and each of them
 * built its own wrapper elements and its own `IconButton`s. A surface could
 * therefore put any markup it liked inside the rail — including the wrapper
 * that collapsed a button to a strip (nocx-zs789) — and no gate could see it,
 * because "a component" is not a shape a rule can judge.
 *
 * So the shell and every surface now hand over DATA — an id, a resolved label,
 * an icon component, the state that paints the slot, and the handler — and
 * this component draws it: the toolbar, its two zones, each group with its
 * label, the divider, and every slot as the kit's own `IconButton` with the
 * badge and the progress the shell already computes.
 *
 * WHAT STAYS HERE, because it is the rail's and nobody else's: the roving
 * tabindex walk (arrow keys, Home/End, Enter/Space, and the rule that a
 * portalled overlay's keys are not the toolbar's), the order of the zones, and
 * the classes the stylesheet owns. Placement is the rail's; wording and
 * numbers are the caller's, which is why every string arrives resolved.
 */

import { For, Show, type Component, type JSX } from 'solid-js'
import { Dynamic } from 'solid-js/web'
import { Badge } from './badge'
import { IconButton } from './icon-button'
import { ProgressBar } from './progress-bar'
import { StatusDot, type StatusDotTone } from './status-dot'

/** The count a slot carries, already worded by the caller (`3 running`,
 *  `99+`) — the rail draws it, it does not invent it. Local on purpose: a
 *  caller writes the object inline, and an export nothing imports is a dead
 *  public shape. */
interface ActivityRailBadge {
  /** What the badge shows: a count, or `99+` when it is too large. */
  readonly text: string
}

/** The status dot one slot may carry in place of a plain icon (the update
 *  indicator): the tone, the icon inside it, and the dot's accessible name.
 *  Local for the same reason as ActivityRailBadge. */
interface ActivityRailDot {
  readonly tone: StatusDotTone
  readonly accessibleName: string
  readonly icon: Component
}

/** One slot of the rail. Everything is data: no JSX reaches this shape. */
export interface ActivityRailButton {
  /** Stable identity — the group's roving walk and the shell's focus return
   *  address a slot by it (`button[data-view="…"]`). */
  readonly id: string
  /** The slot's accessible name, resolved by the caller. */
  readonly title: string
  readonly icon: Component
  readonly tabIndex?: number
  readonly selected?: boolean
  readonly pressed?: boolean
  readonly hasPopup?: boolean
  readonly expanded?: boolean
  /** The vertical selection indicator the rail draws on the active view. */
  readonly railIndicator?: boolean
  readonly badge?: ActivityRailBadge
  /** 0..1, or null when there is nothing to show. */
  readonly progress?: number | null
  readonly progressLabel?: string
  readonly dot?: ActivityRailDot
  /** The identity attributes the rest of the app reads: `data-view`,
   *  `data-action`, `data-server-hub`, … Identity only — never behaviour. */
  readonly data?: Readonly<Record<string, string>>
  readonly onClick: (event: MouseEvent) => void
  readonly onContextMenu?: (event: MouseEvent) => void
}

/** One announced group of slots, with the geometry the stylesheet owns. */
export interface ActivityRailGroup {
  readonly id: string
  /** What a screen reader announces as one set (`Views`, `Actions`,
   *  `Server`). Absent for a group that is not a set of its own. */
  readonly label?: string
  /** A hairline before the group — a pause in the column, not an item. */
  readonly divider?: boolean
  /** The group's own identity class, when the stylesheet places it
   *  (`.activity-bar-views`, `.activity-bar-server`). */
  readonly class?: string
  readonly data?: Readonly<Record<string, string>>
  readonly buttons: readonly ActivityRailButton[]
}

export interface ActivityRailProps {
  /** The toolbar's accessible name. */
  readonly label: string
  /** The scrolling top zone: the views and whatever the surface adds. */
  readonly top: readonly ActivityRailGroup[]
  /** The fixed bottom zone: global actions and the one indicator. */
  readonly bottom: readonly ActivityRailGroup[]
}

export function ActivityRail(props: ActivityRailProps) {
  let rail: HTMLDivElement | undefined

  /**
   * Roving tabindex over the whole toolbar (the sidebar's keyboard model).
   *
   * A portalled descendant is not this toolbar's keyboard. Solid retargets an
   * event raised inside a `Portal` to the component that rendered it, so a
   * module launcher's customization dialog — portalled out of the bar — used
   * to deliver its keys here: Enter on "Save" was preventDefault'd and a rail
   * button clicked instead. The DOM answers the question the retarget hid, so
   * ask it (nocx-zs789).
   */
  const handleKeyDown = (event: KeyboardEvent): void => {
    const toolbar = rail
    if (!toolbar) return
    if (!(event.target instanceof Node) || !toolbar.contains(event.target)) return
    const slots = [...toolbar.querySelectorAll<HTMLElement>('button')]
    if (slots.length === 0) return

    const current = slots.findIndex((slot) => slot.getAttribute('tabindex') === '0')
    const index = current >= 0 ? current : 0
    const moveTo = (next: number): void => {
      event.preventDefault()
      slots[index]?.setAttribute('tabindex', '-1')
      slots[next]?.setAttribute('tabindex', '0')
      slots[next]?.focus()
    }

    switch (event.key) {
      case 'ArrowDown':
      case 'ArrowRight':
        moveTo((index + 1) % slots.length)
        break
      case 'ArrowUp':
      case 'ArrowLeft':
        moveTo((index - 1 + slots.length) % slots.length)
        break
      case 'Home':
        moveTo(0)
        break
      case 'End':
        moveTo(slots.length - 1)
        break
      case 'Enter':
      case ' ':
        event.preventDefault()
        slots[index]?.click()
        break
      default:
        break
    }
  }

  const group = (desc: ActivityRailGroup): JSX.Element => (
    <>
      <Show when={desc.divider}>
        <div class="activity-bar-divider" role="presentation" />
      </Show>
      <div
        class={desc.class ?? 'activity-bar-group'}
        role={desc.label ? 'group' : undefined}
        aria-label={desc.label}
        data-rail-group={desc.id}
        {...desc.data}
      >
        <For each={desc.buttons}>{(button) => slot(button)}</For>
      </div>
    </>
  )

  const slot = (desc: ActivityRailButton): JSX.Element => (
    <IconButton
      size="lg"
      title={desc.title}
      ariaLabel={desc.title}
      tabIndex={desc.tabIndex ?? -1}
      selected={desc.selected}
      aria-pressed={desc.pressed === undefined ? undefined : desc.pressed ? 'true' : 'false'}
      aria-haspopup={desc.hasPopup ? 'dialog' : undefined}
      aria-expanded={desc.expanded === undefined ? undefined : desc.expanded ? 'true' : 'false'}
      railIndicator={desc.railIndicator}
      onClick={desc.onClick}
      onContextMenu={desc.onContextMenu}
      {...desc.data}
    >
      <Show when={desc.dot} fallback={<Dynamic component={desc.icon} />}>
        {(dot) => (
          <StatusDot tone={dot().tone} accessibleName={dot().accessibleName}>
            <Dynamic component={dot().icon} />
          </StatusDot>
        )}
      </Show>
      <Show when={desc.badge}>
        {(badge) => (
          <span class="activity-bar-badge" data-view-badge={desc.id}>
            <Badge tone="info" variant="solid">
              {badge().text}
            </Badge>
          </span>
        )}
      </Show>
      <Show when={desc.progress !== null && desc.progress !== undefined}>
        <span class="activity-bar-progress" data-view-progress={desc.id}>
          <ProgressBar
            value={desc.progress as number}
            ariaLabel={desc.progressLabel ?? desc.title}
          />
        </span>
      </Show>
    </IconButton>
  )

  return (
    <div
      ref={rail}
      role="toolbar"
      aria-label={props.label}
      class="activity-bar"
      onKeyDown={handleKeyDown}
    >
      {/* Top zone: the views, then whatever a surface adds. The zone is the
          SCROLLER (a short window scrolls the rail rather than pushing the
          bottom actions off the floor), and it is not itself the Views group:
          a group is what a screen reader announces as one set, so a surface's
          group nested inside it would be read out as side-panel views
          (nocx-zs789). */}
      <div class="activity-bar-zone activity-bar-top">
        <For each={props.top}>{group}</For>
      </div>

      {/* Spacer pushes the bottom zone to the bottom. */}
      <div class="activity-bar-spacer" />

      <div class="activity-bar-zone activity-bar-bottom">
        <For each={props.bottom}>{group}</For>
      </div>
    </div>
  )
}
