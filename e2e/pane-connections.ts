/**
 * The `pane.connection` observations a page received, and the one fact the e2e
 * suite reads out of them: WHICH SESSION the open order adopted.
 *
 * The pane publishes two different facts about an ssh open, and they are not
 * the same statement:
 *
 *  - the head's `data-attempt` says how the ORDER stands (`plain:*` while the
 *    plain half is what the person has, `integrated:none` once the integrated
 *    shell is the one on screen with no candidate beside it, design §5.2);
 *  - the pane's `data-session-id` says which session the pane is BOUND to, and
 *    it is written by `markAsFileDropTarget` inside `_bindSession`
 *    (frontend/src/terminal-content.ts).
 *
 * Between them sits a network round trip: the observation that announces the
 * integrated shell is published BEFORE the renderer reclaims it, and the
 * reclaim is `sessions.live` followed by the session's own claim
 * (`_adoptPromotedShell`). Reading the head as the bind therefore reads a
 * moment that has not happened yet — nocx-o7knq's whole failure.
 *
 * `sessionId` on the observation is the backend's answer to "which session holds
 * this pane", so the end of that window is exactly
 * `data-session-id === the observation's sessionId`. This module keeps every
 * observation the page received (they are few, and a test's page lives for one
 * test), which is what lets a spec-side helper ask that question without
 * inventing a second attribute or a timer.
 *
 * It reads no socket of its own: the one listener in `e2e/control-plane.ts`
 * decodes each frame once and hands it here, and what is kept from it are the
 * four narrow fields below — never the notification's raw params.
 */
import type { Page } from '@playwright/test'

import { observeControlPlane } from './control-plane'

/** What this module reads out of one observation — never the whole payload. */
export interface PaneConnectionObservation {
  paneId: string
  connectionEpoch: number
  /** Absent until a shell is adopted (contracts/pane.connection.schema.json). */
  sessionId?: string
  /** The open order's own account of which half it shows (design §5.2). */
  attempt: { shown: string; candidate: string }
}

const observationsByPage = new WeakMap<Page, PaneConnectionObservation[]>()

/**
 * Record every `pane.connection` this page receives, from now on.
 *
 * MUST BE CALLED BEFORE THE PAGE NAVIGATES, for the same reason every consumer
 * of `e2e/control-plane.ts` must: the listener is attached to the socket's
 * creation, and a page that already opened its control plane cannot be given
 * the observations it missed. Both harness fixtures do it in setup, which is
 * before any spec's `page.goto` — after `watchPageForTest` has installed the
 * listener, or before it, in either order.
 */
export function recordPaneConnections(page: Page): void {
  if (observationsByPage.has(page)) return
  const observations: PaneConnectionObservation[] = []
  observationsByPage.set(page, observations)
  observeControlPlane(page, ({ direction, message }) => {
    if (direction !== 'received') return
    const observation = readObservation(message)
    if (observation !== null) observations.push(observation)
  })
}

/**
 * The session the newest observation says the open order SHOWS as integrated,
 * or undefined when no observation has announced one yet.
 *
 * "Newest" is the arrival order of the notifications, which is the order the
 * renderer applied them in: the transport refuses an older epoch, so the last
 * one this page saw is the one on screen. `shown: 'integrated'` is the order's
 * word for the integrated shell being up — an observation that says `plain`
 * names the plain half's session and no adoption is owed for it.
 *
 * A PAGE HAS MORE THAN ONE PANE, SO THE CALLER NAMES THE ONE IT MEANS
 * (ALX-3882). Every pane publishes its own attempt, the local shell included,
 * and its observation says `integrated` too — so an unscoped answer is the
 * newest integrated shell of ANY pane. Measured on the CI shard this module's
 * first caller failed: the "adopted" session it named had been opened as
 * `kind=local` forty seconds earlier in another tab, and a helper waiting for
 * that id to become the ssh pane's bind was satisfied only when the ssh tab
 * closed and its neighbour became `.pane.active`. Omit `paneId` only where the
 * page has one pane.
 */
export function shownIntegratedSession(page: Page, paneId?: string): string | undefined {
  const observations = observationsByPage.get(page)
  if (observations === undefined) return undefined
  for (let index = observations.length - 1; index >= 0; index -= 1) {
    const observation = observations[index]!
    if (paneId !== undefined && observation.paneId !== paneId) continue
    if (observation.attempt.shown === 'integrated' && observation.sessionId !== undefined) {
      return observation.sessionId
    }
  }
  return undefined
}

/** One decoded frame, or null for every frame that is not an observation. */
function readObservation(frame: Record<string, unknown>): PaneConnectionObservation | null {
  const message = frame as { method?: unknown; params?: unknown }
  if (message.method !== 'pane.connection') return null
  if (typeof message.params !== 'object' || message.params === null) return null
  const params = message.params as {
    paneId?: unknown
    connectionEpoch?: unknown
    sessionId?: unknown
    attempt?: { shown?: unknown; candidate?: unknown }
  }
  if (typeof params.paneId !== 'string' || typeof params.connectionEpoch !== 'number') return null
  const shown = params.attempt?.shown
  const candidate = params.attempt?.candidate
  if (typeof shown !== 'string' || typeof candidate !== 'string') return null
  return {
    paneId: params.paneId,
    connectionEpoch: params.connectionEpoch,
    ...(typeof params.sessionId === 'string' ? { sessionId: params.sessionId } : {}),
    attempt: { shown, candidate },
  }
}
