/**
 * StatusCard — a state, and the one thing to do about it.
 *
 * For the case where a surface's headline fact is not a control but a
 * condition: the vault is locked, the connection is refusing, the update is
 * ready. Rendering that as a paragraph with a button after it — which is what
 * the Vault page did — makes the most important sentence on the page the least
 * prominent thing on it, because a paragraph is what body copy looks like.
 *
 * Not EmptyState. EmptyState says "there is nothing here" and centres itself in
 * the space that would have held the list; a StatusCard sits at the top of a
 * page that has plenty else on it and stays out of the way of the rest.
 *
 * The action is a slot rather than a label + handler: which button variant a
 * state deserves is the caller's decision (primary to unlock, danger to
 * disconnect), and threading `variant` through would just re-export Button's
 * API one level up.
 *
 * `prose` is the one piece of variance the description carries, and it exists
 * because a description is not always a sentence somebody wrote. The skill
 * audit's report is several paragraphs of MODEL output shown verbatim, and a
 * `<p>` collapses the blank lines between them into one run-on block — the
 * component silently reformatting text it was asked to present as written.
 * Added here rather than forked in the surface for the kit's own rule: this
 * is a 90% fit missing one piece of variance, and a second card with its own
 * type size and colour is exactly what this component was extracted to end.
 */

import { Show, type JSX } from 'solid-js'

export type StatusCardTone = 'neutral' | 'ok' | 'warning' | 'danger'

export interface StatusCardProps {
  /** Optional glyph. Omitted entirely when absent — see the icon Show below. */
  icon?: JSX.Element
  title: string
  description?: string
  /** The single action for this state. Usually a kit Button. */
  action?: JSX.Element
  /**
   * Where the action slot sits relative to the sentence.
   *
   * `inline` (the default) puts it at the card's trailing end, which is right
   * for the one button a state usually has. `stacked` drops it onto a row of
   * its own under the description — the shape a card with SEVERAL actions
   * needs when it is also narrow (a 32rem card holding two buttons squeezes
   * the very sentence that explains them into a column five lines deep,
   * ALX-3291). Declared by the caller rather than counted here: the kit cannot
   * see how many controls a slot holds, and how much room the card has is the
   * surface's fact. */
  actionsLayout?: 'inline' | 'stacked'
  tone?: StatusCardTone
  /**
   * The description is verbatim multi-paragraph text rather than one authored
   * sentence: its blank lines are kept instead of collapsed.
   */
  prose?: boolean
  /**
   * The card as a BAND attached to the surface it heads: full-bleed, no
   * rounded box, and no air below itself. For a surface that is not a page —
   * the third state's notice, mounted above the pane's own content
   * (nocx-xn63t.6.36). Without it a card keeps the air below itself, which is
   * right where the next thing after it is unknown and wrong where it is
   * attached.
   */
  band?: boolean
  /**
   * `compact` is the card inside a narrow panel, where the page rhythm is
   * wrong: the step inspector is 240–420px wide and shows a card as one fact
   * among several, not as the state the surface exists to report. The same
   * card, less air (nocx-gqsk9).
   */
  density?: 'default' | 'compact'
}

export function StatusCard(props: StatusCardProps) {
  return (
    <div
      class="ui-status-card"
      data-tone={props.tone ?? 'neutral'}
      data-prose={props.prose ? '' : undefined}
      data-band={props.band === true ? '' : undefined}
      data-density={props.density === 'compact' ? 'compact' : undefined}
      data-actions-layout={props.actionsLayout === 'stacked' ? 'stacked' : undefined}
    >
      {/* The slot is absent, not empty, when there is no icon: an empty flex
          child still takes its gap, and the text would then sit indented from
          a column that holds nothing. */}
      <Show when={props.icon !== undefined}>
        <div class="ui-status-card__icon">{props.icon}</div>
      </Show>
      <div class="ui-status-card__body">
        <p class="ui-status-card__title">{props.title}</p>
        <Show when={props.description !== undefined}>
          <p class="ui-status-card__desc">{props.description}</p>
        </Show>
      </div>
      <Show when={props.action !== undefined}>
        <div class="ui-status-card__action">{props.action}</div>
      </Show>
    </div>
  )
}
