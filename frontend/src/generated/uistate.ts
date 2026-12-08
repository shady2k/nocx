/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/uistate.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The result of BOTH uistate.get and uistate.set: the RENDERER'S HALF of the UI-state document (ADR-0048) — what the app must remember without being asked, as opposed to what a user deliberately chose, which is the settings registry. One file rather than two because it is one shape, and the rule is that a result shape is declared once; uistate.set answers with the state as the backend now holds it, which is not always what was sent (the sidebar width is clamped on the way in), and echoing the stored value back is what lets the renderer notice. Window geometry is absent from THIS pair in both directions (ADR-0048 §7, superseded by ADR-0098): the window half crosses on its own methods instead — uistate.window.get and the uistate.window.observe notification — relayed by the renderer between the shell that owns the window and the coordinator that owns this document. Every field is present and every field has a working default, because an absent document is an ordinary state and never an error a user sees. The rail's top zone (nocx-y5jx1) is here too: which elements of the right rail the person hid, in draw order. It is UI state and not a setting for the same reason the width is — it is this window's arrangement rather than a portable decision — and it is stored by element id, not by catalogue index, so an element a later build removes is repaired by the renderer rather than silently shifting every other row.
 */
export interface UIState {
  sidebar: Sidebar
  /**
   * The durable pane id of the tab that was in front, or "" when none was recorded. A pane id and never an index: an index is meaningless against a different tab set, and the tab set is not restored by this document.
   */
  activeTab: string
  rail: Rail
}
/**
 * The panel's WIDTH and nothing else. Which view a tab shows, and whether its rail is collapsed, are facts about that TAB and live on its layout row (nocx-ouru5.1.18); a window-wide copy here would be a second owner of the same fact, and the two would disagree the first time a person switched tabs.
 */
export interface Sidebar {
  /**
   * The panel's width as a WHOLE number of CSS pixels, clamped by the backend to the declared bounds. Whole pixels because nothing about a panel edge is meaningful to seven decimal places — a fractional one is what put '206.3828125 px' on a Settings page.
   */
  width: number
}
/**
 * The right rail's TOP ZONE, one customisable list (nocx-y5jx1): element ids in ARRAY ORDER, each with its visibility. The ids cover every element the zone draws — the built-in side panels and the server modules alike — and order IS the order; there is no second rank field. No items means the untouched default, where every element of the catalogue is visible in catalogue order; the catalogue itself is the renderer's, so this document never claims which ids exist. The bottom zone is NOT here: its actions are a fixed floor (API, customize, Settings, and the conditional update indicator), and an arrangement that could hide them would have no way back.
 */
export interface Rail {
  /**
   * @maxItems 64
   */
  items: RailItem[]
}
/**
 * One element of the top zone. `visible: false` is the whole of what hiding means — a hidden element is undrawn, and the customization dialog or the rail's context menu is the way back. Order is the shared list's, so a hidden element keeps its place for the day it is shown again.
 */
export interface RailItem {
  /**
   * The element's stable id (`services`, `files`). Opaque to the backend: an id the running build does not register is kept, because another build may.
   */
  id: string
  /**
   * Whether the element is drawn on the rail.
   */
  visible: boolean
}
