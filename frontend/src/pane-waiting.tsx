/**
 * The pane's own statement that it has no screen to show yet, and why.
 *
 * TWO REASONS, ONE SURFACE. The `starting` interval of shell integration
 * (nocx-ui8q6.1) and a connection whose transport is being re-established
 * while the pane holds no frame for its binding (ALX-3211) look the same from
 * where a person sits: there is nothing to draw, and drawing an empty black
 * rectangle says the program printed nothing. A second waiting surface would
 * be a second vocabulary for one state, so this module takes the sentence and
 * `terminal-content.ts` is the one writer of when it stands.
 *
 * The first reason has a decision behind it: ADR-0024 decision 8 — "the user
 * is left at a suppressed prompt with raw input, which is the worst of both."
 * The second is the owner's morning report: a fully black pane under a head
 * saying `Waiting for the server · attempt 4`, with nothing in the pane itself
 * to say the product was still working.
 *
 * `isAwaitingIntegration` in ./integration/status is the ONE place that reads
 * `starting` off the fact (AD-8), and the connection's own fold is the one
 * place that reads `reconnecting`; this module never re-derives either.
 *
 * Everything visible here is a kit component placed by this surface, exactly
 * like ./integration/notice.tsx: EmptyState and Spinner are both already the
 * kit's vocabulary for "nothing to show yet, and here is why" — a bespoke
 * waiting screen would be a second one. The identity class below positions it
 * in the pane's flex column and repaints nothing (frontend/src/ui/README.md).
 */

import { render } from 'solid-js/web'

import { EmptyState } from './ui/empty-state'
import { Spinner } from './ui/spinner'

/** Mount the pane's waiting statement over `target`, returning the disposer
 *  that takes it down. The message is the waiting fact's own sentence — the
 *  same words the surface that produced it uses, so the pane and the surface
 *  above it cannot describe one state in two ways. */
export function mountPaneWaiting(target: HTMLElement, message: string): () => void {
  const host = document.createElement('div')
  host.className = 'nocx-pane-waiting'
  target.insertBefore(host, target.firstChild)
  const dispose = render(
    () => <EmptyState icon={<Spinner label={message} size="sm" />} title={message} />,
    host,
  )
  return () => {
    dispose()
    host.remove()
  }
}
