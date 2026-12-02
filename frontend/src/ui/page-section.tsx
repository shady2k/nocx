/**
 * PageSection — a titled section within a Page, with an optional anchor id
 * for deep linking. Uses `<section>` for semantics.
 *
 * Children are spaced by the Stack primitive (one source of truth for vertical
 * rhythm).
 *
 * Overlaps with the existing `Section` component (same h2+children pattern)
 * but differs in:
 * - Gets page-specific spacing from page-section.css
 * - Participates in the Page's scroll-anchor and spacing system
 *
 * They are deliberately not merged; Page is a layout primitive, Section is a
 * kit component, and merging them would make the kit import page-layout CSS.
 *
 * `ui-page-section` is not optional. This component was the last one in the kit still
 * emitting only its caller's class — named in §1 of the migration design as the
 * defect it is, and fixed last because nothing styled it and so nothing broke.
 *
 * There is no `class` passthrough. §3.6 originally kept one on the structural
 * containers, bounded to layout and enforced by rule 11's weak tier — and that tier
 * was then refused because it fires on ordinary cards, which left the bound written
 * down and unchecked. Measured before removing it: the only caller passing a class to
 * any structural container was export-section, whose `st-export-card` had no CSS at
 * all and existed as a test hook. A prop with no consumer and no enforceable bound is
 * the hatch this epic exists to close, and a type that refuses it beats a lint rule
 * that cannot see it. Placement belongs to the parent's own selector, which rule 3
 * permits (nocx-zeti).
 */
import { Show, children, type JSX } from 'solid-js'
import { Stack } from './stack'

export interface PageSectionProps {
  id?: string
  title: string
  /** Controls on the heading's row, at its trailing end — the actions that
   *  belong to the SECTION rather than to any control inside it (the agents
   *  page's Refresh). Same slot and the same reading as Section's `actions`,
   *  so the two page-level headings do not grow two vocabularies. */
  actions?: JSX.Element
  /** One explanation for the whole section. The alternative — repeating it as
   *  each row's description — is what put "Vault is locked." on the Vault page
   *  three times, once under every control the lock disabled. */
  description?: string
  /** When true, forwards to the inner Stack to draw separators between children. */
  divided?: boolean
  children: JSX.Element
}

export function PageSection(props: PageSectionProps) {
  // Read ONCE, through the kit's own helper: a JSX element handed to a prop
  // is a getter, and every access rebuilds the subtree it describes (see
  // tabs.tsx). An absent slot renders exactly the old heading.
  const actions = children(() => props.actions)
  return (
    <section id={props.id} class="ui-page-section">
      <h2>
        {props.title}
        {/* Truthiness, like Section: `null`/`false` is an absent slot, and a
            wrapper drawn for it would reserve a column for a control that is
            not there. */}
        <Show when={actions()}>
          <span class="ui-page-section__actions">{actions()}</span>
        </Show>
      </h2>
      <Show when={props.description !== undefined}>
        <p class="ui-page-section__desc">{props.description}</p>
      </Show>
      <Stack gap="default" divided={props.divided}>
        {props.children}
      </Stack>
    </section>
  )
}
