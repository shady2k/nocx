import { mkdirSync } from 'node:fs'

import { expect, promptReady, test } from './harness'
import {
  HEAD,
  QUICK_CONNECT,
  runAtPrompt,
  startConnection,
  unwire,
  wire,
  type Wired,
} from './ssh-foundation.fixture'
import { acceptedConnections, authAttempts, authenticatedConnections } from './sshd-fixture'

test('a cold SSH tab shows its stage before dialing and survives a five-minute banner hold (Q1, Q2)', async ({
  page,
}, testInfo) => {
  test.setTimeout(420_000)
  const home = testInfo.outputPath('foundation-banner-home')
  mkdirSync(home, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home)
    await promptReady(page)
    const { fixture, proxy, profileName } = w
    proxy.holdBanner()

    // Time the visible stage from Enter. At the open RPC, separately verify
    // that the head is already visible before the backend can start dialing.
    await page.evaluate(
      ({ head, search }) => {
        const timing: { enter?: number; stageAt?: number; atOpen?: number; text?: string } = {}
        Object.assign(window, { __foundationOpenTiming: timing })
        const visibleHead = (): HTMLElement | null => {
          const element = document.querySelector<HTMLElement>(head)
          return element?.getClientRects().length &&
            getComputedStyle(element).visibility === 'visible'
            ? element
            : null
        }
        const stage = new MutationObserver(() => {
          if (timing.enter === undefined || !visibleHead()?.textContent?.includes('Connecting'))
            return
          timing.stageAt = performance.now()
          stage.disconnect()
        })
        stage.observe(document.body, {
          subtree: true,
          childList: true,
          attributes: true,
          characterData: true,
        })
        document.addEventListener(
          'keydown',
          (event) => {
            if (
              event.key === 'Enter' &&
              event.target instanceof Element &&
              event.target.matches(search)
            ) {
              timing.enter = performance.now()
            }
          },
          { capture: true },
        )
        const send = WebSocket.prototype.send
        WebSocket.prototype.send = function (data) {
          if (
            typeof data === 'string' &&
            data.includes('"method":"open"') &&
            timing.atOpen === undefined
          ) {
            timing.atOpen = performance.now()
            timing.text = visibleHead()?.textContent ?? undefined
          }
          send.call(this, data)
        }
      },
      { head: HEAD, search: QUICK_CONNECT },
    )
    await startConnection(page, profileName)
    const head = page.locator(HEAD)
    await expect(head).toBeVisible({ timeout: 1_000 })
    const readOpenTiming = () =>
      page.evaluate(
        () =>
          (
            window as Window & {
              __foundationOpenTiming?: {
                enter?: number
                stageAt?: number
                atOpen?: number
                text?: string
              }
            }
          ).__foundationOpenTiming,
      )
    await expect.poll(readOpenTiming).toEqual({
      enter: expect.any(Number),
      stageAt: expect.any(Number),
      atOpen: expect.any(Number),
      text: expect.stringContaining('Connecting'),
    })
    const timing = await readOpenTiming()
    expect(timing!.stageAt! - timing!.enter!).toBeLessThan(1_000)
    expect(timing!.stageAt!).toBeLessThanOrEqual(timing!.atOpen!)

    await expect.poll(() => acceptedConnections(fixture)).toBe(1)
    await expect.poll(() => proxy.heldChunks()).toBeGreaterThan(0)
    // TCP is the latest proved stage until the carrier reads the first SSH
    // bytes. Use that stage's own clock as the cue to release the exchange.
    await expect(head).toHaveAttribute('data-stage', 'tcp', { timeout: 10_000 })
    await expect(head).toContainText(/Connecting.*5:\d{2}.*reaching the host/, { timeout: 320_000 })
    expect(acceptedConnections(fixture)).toBe(1)
    expect(authAttempts(fixture)).toBe(0)

    proxy.pass()
    await expect(head).toHaveAttribute('data-state', 'connected', { timeout: 60_000 })
    await runAtPrompt(page, 'AFTER-THE-BANNER')
    expect(acceptedConnections(fixture)).toBe(1)
    expect(authenticatedConnections(fixture)).toBe(1)
  } finally {
    await unwire(page, w)
  }
})
