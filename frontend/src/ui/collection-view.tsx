import { Show, children, type JSX } from 'solid-js'
import { SearchField } from './search-field'
import { Toolbar } from './toolbar'

export interface CollectionViewProps {
  searchValue: string
  onSearch: (value: string) => void
  searchPlaceholder: string
  searchLabel: string
  actions: JSX.Element
  hasItems: boolean
  empty: JSX.Element
  children: JSX.Element
  /** What belongs BELOW the list but inside the same scroll region: the
   *  Connections page's remote footprint. It travels in `.ui-collection-view__body`
   *  rather than beside the component because a contained page hands its child
   *  one bounded box (`.ui-page__contained { overflow: hidden }`): a sibling
   *  with its own content height cannot be shrunk, so flexbox collapses the
   *  collection view to 0px and the toolbar — which paints no background of its
   *  own — falls out of the box onto whatever follows (nocx-rnz2j).
   *
   *  Rendered after the `hasItems`/`empty` switch and inside a `.ui-collection-view__after`
   *  wrapper that owns the gutter and the divider, so a surface places the block
   *  without painting its spacing (AGENTS.md, UI kit rule 3). */
  after?: JSX.Element
  /** The toolbar's accessible name. */
  actionsLabel: string
}

/** Shared searchable manager surface used by Connections and Credentials. */
export function CollectionView(props: CollectionViewProps) {
  // Read ONCE, through the kit's own helper: a JSX element handed to a prop is
  // a getter, and every access rebuilds the subtree it describes (see
  // tabs.tsx). The slot is read twice below — once as a condition, once as the
  // content — and without this the surface under it would mount twice.
  const after = children(() => props.after)

  return (
    <div class="ui-collection-view">
      <Toolbar ariaLabel={props.actionsLabel}>
        <div class="ui-collection-view__search">
          <SearchField
            value={props.searchValue}
            onInput={props.onSearch}
            placeholder={props.searchPlaceholder}
            ariaLabel={props.searchLabel}
          />
        </div>
        <div class="ui-collection-view__actions">{props.actions}</div>
      </Toolbar>
      {/* ONE body for everything under the toolbar — the empty state
          included, and the caller's `after` block last. A second region drawn
          beside the body is what competed for a contained page's height and
          collapsed the list (nocx-rnz2j). */}
      <div class="ui-collection-view__body">
        <Show when={props.hasItems} fallback={props.empty}>
          {props.children}
        </Show>
        <Show when={after()}>
          <div class="ui-collection-view__after">{after()}</div>
        </Show>
      </div>
    </div>
  )
}

export interface CollectionRowProps {
  /** Free-form row body. Kept for the rows RecordRow does not describe —
   *  Secrets' glyph + two-line body rows and the Git panel's dense commit
   *  rows (subject over a meta line of hash, time and several ref badges) —
   *  and only for those. A record that is a title, a kind, meta text and a
   *  status belongs in RecordRow: that composite owns the name/meta grammar
   *  so a surface cannot invent a second one (nocx-pp3y.3). */
  info: JSX.Element
  actions: JSX.Element
  /** Makes the row activatable: a click anywhere except the actions slot
   *  fires it. A control inside `actions` owns its click — the row never
   *  swallows it. Unless `activationInInfo` says otherwise the row is also
   *  the keyboard target, reachable at tabIndex 0 and operable with
   *  Enter/Space. */
  onActivate?: (e: MouseEvent | KeyboardEvent) => void
  /** The `info` slot renders the control that OWNS activation — the record's
   *  own name as a button (RecordRow). The row then keeps the whole-row click
   *  as a mouse shortcut and stops being a keyboard target of its own.
   *
   *  A row is not a button (nocx-5xwub). It is a record, it contains real
   *  controls of its own, and it lives inside a `role="list"` that requires
   *  `listitem` children — so it cannot honestly announce an action, and a
   *  tab stop that announces "list item" while doing something on Enter is
   *  the defect rather than the missing role. Where the content can name
   *  itself, the NAME is the control and this hands it the keyboard.
   *
   *  Default false: a row whose `info` is free-form (the Git panel's file and
   *  commit rows) has no name to make a control of, so the row itself stays
   *  the keyboard target rather than losing keyboard operability. */
  activationInInfo?: boolean
  /** The caller's selection vocabulary — the row only renders it. */
  selected?: boolean
  /** The current keyboard target; reads stronger than selection. */
  focused?: boolean
  /** Row density: `default` for manager pages, `dense` for sidebar lists
   *  (the Git panel's rows). A typed data-*, never a caller class. */
  density?: 'default' | 'dense'
  /** A row that offers no action anywhere and must therefore not answer the
   *  pointer: hover stays off, because a row that lights up under the cursor
   *  advertises a click it cannot deliver. Unlike `activatable` (derived from
   *  `onActivate`) this is the caller's statement about rows whose controls
   *  are separate — the agent rows, where the only control is one field
   *  inside the row and the row itself does nothing. */
  static?: boolean
}

/** The shared name/meta/actions row inside a CollectionView.
 *
 *  Activation: the row cannot install a stopPropagation on caller-supplied
 *  action elements, so instead it ignores any click that lands inside the
 *  actions slot (the TreeRow disclosure pattern, inverted — there the
 *  button stops propagation, here the row checks containment). */
export function CollectionRow(props: CollectionRowProps) {
  let actionsEl: HTMLDivElement | undefined
  const activatable = () => props.onActivate !== undefined
  /** Whether the ROW answers the keyboard, as opposed to a control the
   *  content rendered — see `activationInInfo`. */
  const rowOwnsKeyboard = () => activatable() && props.activationInInfo !== true

  const handleClick = (e: MouseEvent) => {
    if (!activatable()) return
    if (actionsEl && actionsEl.contains(e.target as Node)) return
    props.onActivate?.(e)
  }

  const handleKeyDown = (e: KeyboardEvent) => {
    if (!rowOwnsKeyboard()) return
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault() // Space must not scroll the list
      props.onActivate?.(e)
    }
  }

  return (
    <div
      class="ui-collection-row"
      role="listitem"
      tabIndex={rowOwnsKeyboard() ? 0 : -1}
      data-density={props.density ?? 'default'}
      data-activatable={activatable() ? 'true' : undefined}
      data-selected={props.selected === true ? 'true' : undefined}
      data-focused={props.focused === true ? 'true' : undefined}
      data-static={props.static === true ? 'true' : undefined}
      onClick={handleClick}
      onKeyDown={handleKeyDown}
    >
      <div class="ui-collection-row__info">{props.info}</div>
      <div
        class="ui-collection-row__actions"
        ref={(el) => {
          actionsEl = el
        }}
      >
        {props.actions}
      </div>
    </div>
  )
}
