// BlockNotice — the kit's one line a block states about ITSELF after the
// fact, with the actions that act on what it says (nocx-2019q).
//
// The case it exists for: something became true because of what a person just
// did — a standing answer was saved, a decision was recorded — and the place
// that fact belongs is the block where they did it, not a page they have no
// reason to open and not a toast that is gone before they look up. It is a
// STATEMENT, not an offer: nothing is pending, and the actions beside it act
// on what has already happened (take it back, go and manage it).
//
// WHY NOT BlockReceipt, which is also block-attached and also vanilla. That
// component is an OFFER — "shall I save this?" — and its whole shape says so:
// a row per candidate, an editable name for each, one primary Save whose
// label counts its scope, and a per-row Dismiss meaning "do not save this
// one". Nothing in it can carry "this is already saved; here is how to undo
// it" without one of its parts meaning the opposite of its name — the drop
// control would have to become a navigation, and the primary a destructive
// undo. Two different concepts, and the kit grows by variants only where the
// concept is the same one (ui/README.md).
//
// A surface PLACES this and never repaints it. The actions are the kit's own
// ui-button identity; this module's CSS file owns the ui-block-notice family
// and nothing else.

/** One thing that can be done about what the line says. */
export interface BlockNoticeAction {
  readonly label: string
  /** What screen readers hear, when the label alone is not the whole act. */
  readonly ariaLabel?: string
  readonly onActivate: () => void
  /** The kit Button variant. Default `ghost`: these sit inside a transcript
   *  and must not compete with the block's own controls for the eye. */
  readonly variant?: 'ghost' | 'default' | 'primary' | 'danger'
}

export interface BlockNoticeState {
  /** The whole of what happened, in one sentence. */
  readonly text: string
  /** `saved` for a fact that came out right, `warning` for a degrade the
   *  product must show rather than log, `danger` for a block that FAILED —
   *  the turn's own error, which a person must not mistake for prose. */
  readonly tone?: 'saved' | 'warning' | 'danger'
  /** A heading over the sentence. Only a `danger` notice needs one: it names
   *  the failure ("The turn failed") while the text says what happened. */
  readonly title?: string
  /** A glyph for the leading edge, built with `iconElement` by the caller.
   *  Placed beside the title; absent means no slot at all, never an empty
   *  box taking its gap. */
  readonly icon?: Element
  readonly actions?: ReadonlyArray<BlockNoticeAction>
}

export class BlockNotice {
  readonly root: HTMLElement
  private readonly iconEl: HTMLElement
  private readonly bodyEl: HTMLElement
  private readonly titleEl: HTMLElement
  private readonly textEl: HTMLElement
  private readonly actionsEl: HTMLElement

  constructor(state: BlockNoticeState) {
    this.root = document.createElement('div')
    this.root.className = 'ui-block-notice'

    this.iconEl = document.createElement('span')
    this.iconEl.className = 'ui-block-notice__icon'
    this.bodyEl = document.createElement('div')
    this.bodyEl.className = 'ui-block-notice__body'
    this.titleEl = document.createElement('span')
    this.titleEl.className = 'ui-block-notice__title'
    this.textEl = document.createElement('span')
    this.textEl.className = 'ui-block-notice__text'
    this.actionsEl = document.createElement('div')
    this.actionsEl.className = 'ui-block-notice__actions'
    this.bodyEl.append(this.titleEl, this.textEl)
    this.root.append(this.iconEl, this.bodyEl, this.actionsEl)

    this.say(state)
  }

  mount(container: HTMLElement): void {
    container.appendChild(this.root)
  }

  /**
   * Restate the line. An action that CHANGED what is true says so in place —
   * one line, one truth. Appending a second sentence beside the first would
   * leave the superseded one on screen, and a person reading the transcript
   * later cannot tell which of two statements is the current one.
   */
  say(state: BlockNoticeState): void {
    const tone = state.tone ?? 'saved'
    this.root.dataset.tone = tone
    // ANNOUNCEMENT IS THE TONE'S (nocx-gqsk9). A statement about something that
    // already happened is polite: it is never urgent enough to interrupt what
    // is being read. A FAILED TURN is not a statement about the past — it is
    // why nothing more is coming — so it is announced as an alert, which also
    // brings the assertive live region `role="alert"` implies. Setting
    // `aria-live="polite"` beside it would contradict the role.
    if (tone === 'danger') {
      this.root.setAttribute('role', 'alert')
      this.root.removeAttribute('aria-live')
    } else {
      this.root.setAttribute('role', 'status')
      this.root.setAttribute('aria-live', 'polite')
    }
    this.iconEl.replaceChildren()
    if (state.icon !== undefined) this.iconEl.appendChild(state.icon)
    this.iconEl.hidden = state.icon === undefined
    this.titleEl.textContent = state.title ?? ''
    this.titleEl.hidden = state.title === undefined
    this.textEl.textContent = state.text
    this.actionsEl.replaceChildren()
    for (const action of state.actions ?? []) {
      this.actionsEl.appendChild(buildAction(action))
    }
    this.actionsEl.hidden = (state.actions ?? []).length === 0
  }

  destroy(): void {
    this.root.remove()
  }
}

function buildAction(action: BlockNoticeAction): HTMLButtonElement {
  const button = document.createElement('button')
  button.className = 'ui-button'
  button.type = 'button'
  button.dataset.variant = action.variant ?? 'ghost'
  button.textContent = action.label
  if (action.ariaLabel !== undefined) button.setAttribute('aria-label', action.ariaLabel)
  button.addEventListener('click', () => action.onActivate())
  return button
}
