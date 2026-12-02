/**
 * The pane's start failure, said once (nocx-61bl1).
 *
 * A session that will not start used to be a `<pre class="pane-error">` in the
 * pane — raw monospace text with the backend's message inside it. That was a
 * SECOND vocabulary for "something is wrong": every other surface in the
 * product states a condition with the kit's StatusCard, an icon and the one
 * action that answers it, while this one printed a paragraph of prose and
 * offered nothing to do. The person read why the terminal was dead and then
 * had to work out where the fix lives.
 *
 * So this is the kit card, in the pane's flow rather than over it, in its
 * `band` variance: the failure is attached to the surface it belongs to and
 * the terminal's own content (a restored scrollback's past) sits under it
 * instead of being replaced by it (nocx-mb3x2's rule, kept).
 *
 * WHAT THE ACTIONS ARE, AND WHY THERE ARE TWO. The reason is always the
 * backend's sentence and this module never re-words it or classifies it — it
 * carries the message verbatim, because a surface that paraphrases a refusal
 * is a second author of a fact it did not establish. What it can honestly add
 * are the two moves a person has: open the saved connection's editor (whose
 * credential or options are the usual cause, and which is only offered when
 * this pane WAS opened from a saved connection) and try again. Retry is
 * primary: it is the action that brings the terminal back, and it is offered
 * for every failure including the ones the editor cannot fix.
 *
 * The card does not decide when it is up. The pane owns that — it shows this
 * when its own start failed and takes it away when a retry binds — and the
 * head's line is hidden while it is, so one failure never draws two surfaces.
 */

import { Show, createSignal } from 'solid-js'
import { render } from 'solid-js/web'

import { Button } from './ui/button'
import { StatusCard } from './ui/status-card'
import { t } from './i18n/locale-model'

interface PaneErrorCardActions {
  /** Open the saved connection's editor. Absent for a pane that was not
   *  opened from a profile: an ad-hoc host has no record to edit. */
  editConnection?: () => void
  retry: () => void
}

interface PaneErrorCardState {
  message: string
  actions: PaneErrorCardActions
}

export interface PaneErrorCardHandle {
  /** State the failure, or restate it when a retry failed the same way. */
  show(message: string, actions: PaneErrorCardActions): void
  /** The failure is over — a retry bound a session, or the pane is going. */
  hide(): void
  dispose(): void
}

export function mountPaneErrorCard(target: HTMLElement): PaneErrorCardHandle {
  const host = document.createElement('div')
  host.className = 'nocx-pane-error'
  // The pane's own state, and the name a spec finds it by. It is a div and
  // not the `<pre class="pane-error">` this replaces: the old identity is
  // gone with the element, so a test that still looks for it fails loudly
  // rather than passing against a shape nothing draws any more.
  host.dataset.testid = 'pane-start-error'
  // Absent until it has something to say: the card is mounted with the pane's
  // failure, and a pane that never fails carries an empty wrapper that draws
  // nothing.
  host.hidden = true
  // ABOVE the pane's past, never instead of it: a pane whose session cannot
  // start keeps the scrollback it restored, and why it is dead is read first.
  target.insertBefore(host, target.firstChild)

  const [state, setState] = createSignal<PaneErrorCardState | null>(null)
  const dispose = render(
    () => (
      <Show when={state()} keyed>
        {(current) => (
          <StatusCard
            band
            tone="danger"
            title={t('pane.startFailedTitle', 'This terminal did not start')}
            description={current.message}
            action={
              <>
                <Show when={current.actions.editConnection !== undefined}>
                  <Button variant="default" onClick={() => current.actions.editConnection?.()}>
                    {t('pane.editConnection', 'Edit connection')}
                  </Button>
                </Show>
                <Button variant="primary" onClick={() => current.actions.retry()}>
                  {t('pane.retry', 'Retry')}
                </Button>
              </>
            }
          />
        )}
      </Show>
    ),
    host,
  )

  return {
    show(message, actions) {
      host.hidden = false
      setState({ message, actions })
    },
    hide() {
      setState(null)
      // The host stays where it is, out of the way: a pane that retries and
      // fails again restates one card rather than stacking a second, and an
      // empty wrapper with no box costs the pane nothing.
      host.hidden = true
    },
    dispose() {
      dispose()
      host.remove()
    },
  }
}
