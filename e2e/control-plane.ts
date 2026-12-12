/**
 * ONE reader for a page's control-plane frames, and the consumers that need
 * them.
 *
 * Two readers used to exist, each with its own `page.on('websocket')` and its
 * own `JSON.parse` of every incoming text frame: `failure-context.ts` (which
 * reduces a frame to the method, id and error a failure report may print) and
 * `pane-connections.ts` (which reads `pane.connection` observations). Both are
 * passive — neither sends a frame, changes a socket or holds anything — so one
 * decoder and one subscription serve them both, and the frame is decoded once
 * per page instead of once per reader (nocx-o7knq, third review round).
 *
 * WHAT IS NOT HERE, deliberately: nothing keeps a decoded frame. A consumer
 * receives the object, takes the fields it declares and lets the rest go, so
 * raw `params` — where a vault passphrase, a secret or a person's typed question
 * lives — is never stored beside the page and never printed (AGENTS.md, and
 * redact-frame.mts's own header). The data plane is not read at all: binary
 * frames carry PTY bytes, they arrive on the same socket (AD-1), and they are
 * dropped before any decode.
 *
 * A spec that ROUTES the socket (`page.routeWebSocket`) still reaches these
 * frames: measured on Playwright 1.61 in alx3706-nocx-linux, a routed socket
 * emits the same `websocket` event with the page's frames on it. A spec's own
 * route handler is for holding an answer, not for observing one, and it stays
 * its own.
 */
import type { Page } from '@playwright/test'

import { decodeFrame, type FrameDirection } from './redact-frame.mts'

/** One decoded frame, as a consumer sees it. */
export interface ControlPlaneFrame {
  direction: FrameDirection
  /** The parsed JSON-RPC object — read the fields you declare, keep none. */
  message: Record<string, unknown>
}

export type ControlPlaneConsumer = (frame: ControlPlaneFrame) => void

const consumersByPage = new WeakMap<Page, Set<ControlPlaneConsumer>>()

/**
 * Hand every control-plane frame this page receives to `consumer`, from now on.
 *
 * MUST BE CALLED BEFORE THE PAGE NAVIGATES. The listener is attached to the
 * socket's creation, so a page that has already opened its control plane
 * cannot be given the frames it missed. Both harness fixtures register their
 * consumers in setup, which is before any spec's `page.goto`.
 *
 * The first registration installs the listener; later ones only add a consumer,
 * so the order two harness modules register in does not matter.
 */
export function observeControlPlane(page: Page, consumer: ControlPlaneConsumer): void {
  let consumers = consumersByPage.get(page)
  if (consumers === undefined) {
    consumers = new Set()
    consumersByPage.set(page, consumers)
    page.on('websocket', (socket) => {
      const deliver = (direction: FrameDirection) => (frame: { payload: string | Buffer }) => {
        // Only the control plane is text; the data plane is binary frames on
        // the same socket (AD-1), which are never decoded and never kept.
        if (typeof frame.payload !== 'string') return
        const message = decodeFrame(frame.payload)
        if (message === null) return
        for (const consumer of consumers!) consumer({ direction, message })
      }
      socket.on('framesent', deliver('sent'))
      socket.on('framereceived', deliver('received'))
    })
  }
  consumers.add(consumer)
}
