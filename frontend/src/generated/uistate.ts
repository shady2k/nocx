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
 * The result of BOTH uistate.get and uistate.set: the RENDERER'S HALF of the UI-state document (ADR-0048) — what the app must remember without being asked, as opposed to what a user deliberately chose, which is the settings registry. One file rather than two because it is one shape, and the rule is that a result shape is declared once; uistate.set answers with the state as the backend now holds it, which is not always what was sent (the sidebar width is clamped on the way in), and echoing the stored value back is what lets the renderer notice. Window geometry is absent from THIS pair in both directions (ADR-0048 §7, superseded by ADR-0098): the window half crosses on its own methods instead — uistate.window.get and the uistate.window.observe notification — relayed by the renderer between the shell that owns the window and the coordinator that owns this document. Every field is present and every field has a working default, because an absent document is an ordinary state and never an error a user sees. The rail's server group (nocx-zs789) is here too: which modules the person pinned out, hid or left in the Server list, in draw order. It is UI state and not a setting for the same reason the width is — it is this window's arrangement rather than a portable decision — and it is stored by module id, not by catalogue index, so a module a later build removes is repaired by the renderer rather than silently shifting every other row.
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
 * The right rail's server group: module ids in ARRAY ORDER, each with its placement. Order IS the order — there is no second rank field. No modules means the untouched default, where every module of the catalogue sits in the Server list; the catalogue itself is the renderer's, so this document never claims which ids exist.
 */
export interface Rail {
  /**
   * @maxItems 64
   */
  modules: RailModule[]
}
/**
 * One module's placement. The three values are a closed set and not two booleans: 'pinned and hidden' is a state nothing can mean, so the shape forbids it.
 */
export interface RailModule {
  /**
   * The module's stable id (`services`). Opaque to the backend: an id the running build does not register is kept, because another build may.
   */
  id: string
  /**
   * `rail` is its own button on the rail, `menu` is listed inside the Server popover only, `hidden` is in neither place.
   */
  placement: 'rail' | 'menu' | 'hidden'
}
