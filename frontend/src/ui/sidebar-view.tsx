/**
 * SidebarView — panel view layout for sidebar views (Explorer, Git, …).
 *
 * Same idea as Page but simpler: header with title and actions, optional
 * filter row, scrolling body. Designed for `nocx-708q`; must not assume
 * anything specific to tabs.
 *
 * CSS lives in base.css because every `styles/` file in this wave
 * is owned by nocx-82l9.2 / nocx-imkb.1.
 *
 * A TITLE NEVER PUSHES AN ACTION OUT (nocx-gqsk9). The header is a flex row
 * of [leading][title][actions], and the title is the ONE part that gives up
 * room: it shrinks to nothing and ellipsises, while the actions keep their
 * own width. That is the kit's rule now, because the panel is user-resizable
 * and a title written by somebody else — a tool call's sentence, a path — can
 * be any length. The defect it ends: a long step title in the agent
 * inspector pushed the close button past the panel's right edge, where it
 * was clipped and unreachable.
 *
 * `titleCase` is a variance rather than a second component: `uppercase` is
 * every activity-bar panel's register and stays the default, and `natural`
 * is for a panel whose title is a sentence rather than a name (the step
 * inspector's `Read session · mtsvpn`), where uppercase would read as
 * shouting and would also mangle a file or session name.
 */

import { Show } from 'solid-js'
import type { JSX } from 'solid-js'

export interface SidebarViewProps {
  title: string
  actions?: JSX.Element
  /** A slot before the title — an identity mark such as the kit's Badge. */
  leading?: JSX.Element
  /** How the title's words are cased. Defaults to `uppercase`. */
  titleCase?: 'uppercase' | 'natural'
  /** The full title when the visible one may ellipsise. A tool call's
   *  sentence is longer than a 240px panel, and the header is the only place
   *  it is stated in full. */
  titleTooltip?: string
  /** Optional filter/search row rendered between the header and body. */
  filter?: JSX.Element
  children: JSX.Element
}

export function SidebarView(props: SidebarViewProps) {
  return (
    <div class="ui-sidebar-view">
      <div class="ui-sidebar-view__header" data-title-case={props.titleCase ?? 'uppercase'}>
        <Show when={props.leading}>
          <div class="ui-sidebar-view__leading">{props.leading}</div>
        </Show>
        <h2 title={props.titleTooltip}>{props.title}</h2>
        <Show when={props.actions}>
          <div class="ui-sidebar-view__actions">{props.actions}</div>
        </Show>
      </div>
      <Show when={props.filter}>
        <div class="ui-sidebar-view__filter">{props.filter}</div>
      </Show>
      <div class="ui-sidebar-view__body">{props.children}</div>
    </div>
  )
}
