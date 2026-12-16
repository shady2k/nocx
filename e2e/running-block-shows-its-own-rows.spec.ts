/**
 * A running block shows only what its command printed (nocx-zg3k3.32).
 *
 * Nothing clears the terminal between commands (nocx-2v80t.3.3), so while a
 * command runs the emulator's screen still holds the rows the previous
 * command left there. The running block is that command's body: the rows
 * above its own output start belong to the frozen block above it, and a
 * person must not see them twice. The owner saw seq's last rows inside a
 * starting claude's block; any command that waits before it repaints the
 * screen shows the same.
 */

import { writeFileSync } from 'node:fs'
import type { Page } from '@playwright/test'
import { test, expect, promptReady, clickIntoEditor } from './harness'

/** The painted rows a person can see: those that intersect every clipping
 *  ancestor of the live grid. Read inside an animation frame, after the
 *  painter's own callback for it: a frame's rows are painted there while its
 *  layout is applied when it is accepted, and only the state after both is
 *  ever rendered — a read between them sees a screen nobody does. */
async function visibleLiveRows(page: Page): Promise<string[]> {
  return page.evaluate(async () => {
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
    const g = document.querySelector<HTMLElement>('.pane.active .terminal-live-grid')
    if (!g) return []
    let top = 0
    let bottom = window.innerHeight
    for (let n: HTMLElement | null = g.parentElement; n; n = n.parentElement) {
      if (getComputedStyle(n).overflowY !== 'visible') {
        const r = n.getBoundingClientRect()
        top = Math.max(top, r.top)
        bottom = Math.min(bottom, r.bottom)
      }
    }
    return [...g.querySelectorAll<HTMLElement>('.term-grid-row')]
      .filter((row) => {
        const r = row.getBoundingClientRect()
        return r.height > 0 && r.bottom > top + 0.5 && r.top < bottom - 0.5
      })
      .map((row) => (row.textContent ?? '').trimEnd())
  })
}

async function run(page: Page, command: string): Promise<void> {
  await clickIntoEditor(page)
  await page.keyboard.insertText(command)
  await page.keyboard.press('Enter')
}

async function fillPreviousBlock(page: Page): Promise<void> {
  await page.goto('/')
  await promptReady(page)
  await run(page, 'seq 1 100')
  await expect(page.locator('.pane.active .cmd-block').last()).toContainText('100', {
    timeout: 15_000,
  })
  await promptReady(page)
}

test.describe('a running block', () => {
  test('that printed a line and waits shows that line and none of the previous output', async ({
    page,
  }) => {
    await fillPreviousBlock(page)
    await run(page, "printf 'OWN-LINE\\n'; read x")
    await expect(page.locator('.pane.active .terminal-live-grid')).toContainText('OWN-LINE', {
      timeout: 15_000,
    })
    await expect
      .poll(async () => visibleLiveRows(page), { timeout: 5_000 })
      .toEqual(expect.arrayContaining(['OWN-LINE']))
    const rows = await visibleLiveRows(page)
    expect(
      rows.filter((r) => /^\d+$/.test(r.trim())),
      `previous command's rows painted in the running block: ${JSON.stringify(rows)}`,
    ).toEqual([])
    await page.keyboard.press('Enter')
  })

  test('reveals the inline TUI prompt when its anchor arrives after the redraw was painted', async ({
    page,
  }, info) => {
    let anchorToHold: { entryId: string; afterRevision: number } | undefined
    let held: { revision: number; deliver: () => void } | undefined
    await page.routeWebSocket('**/session*', (socket) => {
      const server = socket.connectToServer()
      server.onMessage((message) => {
        if (typeof message === 'string' && anchorToHold !== undefined) {
          const { method, params } = JSON.parse(message)
          if (
            method === 'block.outputStart' &&
            params.entryId === anchorToHold.entryId &&
            params.bufferKind === 'normal' &&
            params.screenRevision > anchorToHold.afterRevision
          ) {
            held = { revision: params.screenRevision, deliver: () => socket.send(message) }
            anchorToHold = undefined
            return
          }
        }
        socket.send(message)
      })
    })
    await fillPreviousBlock(page)
    // Like omp, stay on the primary screen. Pause between startup output and
    // the redraw so the scroll and the clear reach the painter separately.
    const script = info.outputPath('inline.sh')
    writeFileSync(
      script,
      [
        'stty -echo',
        'trap "stty echo" EXIT',
        'seq 1 8',
        'echo startup-ready',
        'read -rsn1',
        'printf "\\033[2J\\033[Hredraw"',
        'read -rsn1',
        'printf "\\033[2;1Hinline> "',
        'read -r reply',
        'printf "\\r\\naccepted:%s" "$reply"',
        'read -rsn1',
      ].join('\n'),
    )
    await run(page, `bash "${script}"`)
    const expectRow = (row: string) =>
      expect.poll(() => visibleLiveRows(page), { timeout: 15_000 }).toContain(row)
    await expectRow('startup-ready')
    const startupRevision = await page.evaluate(() => window.__nocxPaneScreen?.()?.revision ?? -1)
    expect(startupRevision).toBeGreaterThanOrEqual(0)
    const entryId = await page
      .locator('.pane.active .cmd-block-running')
      .getAttribute('data-entry-id')
    if (!entryId) throw new Error('the running command has no ledger entry')
    // A startup anchor may still be in transit after its rows have painted.
    // Forward it and hold only the newer anchor for the redraw.
    anchorToHold = { entryId, afterRevision: startupRevision }
    await page.keyboard.press('Space')
    await expect.poll(() => held?.revision).toBeGreaterThan(startupRevision)
    await page.keyboard.press('Space')
    // The second write has painted the prompt, even if its row is clipped.
    // Release the real anchor only once its own revision is in the past.
    const grid = page.locator('.pane.active .terminal-live-grid')
    await expect(grid.locator('.term-grid-row').filter({ hasText: 'inline>' })).toHaveCount(1)
    await expect
      .poll(() => page.evaluate(() => window.__nocxPaneScreen?.()?.revision ?? -1))
      .toBeGreaterThan(held!.revision)
    expect(await visibleLiveRows(page)).not.toContain('inline>')
    held!.deliver()
    await expectRow('inline>')
    await page.keyboard.type('hello')
    await page.keyboard.press('Enter')
    await expectRow('accepted:hello')
    await page.keyboard.press('q')
    await promptReady(page)
  })

  test('that has printed nothing yet shows none of the previous output', async ({ page }) => {
    await fillPreviousBlock(page)
    await run(page, 'sleep 30')
    // Read at the first frame that painted the command's own echo: that is
    // the moment the block opens, before any output anchor can have landed.
    await expect(page.locator('.pane.active .terminal-live-grid')).toContainText('sleep 30', {
      timeout: 15_000,
    })
    const rows = await visibleLiveRows(page)
    expect(
      rows.filter((r) => /^\d+$/.test(r.trim())),
      `previous command's rows painted in the running block: ${JSON.stringify(rows)}`,
    ).toEqual([])
    await page.keyboard.press('Control+C')
  })

  test('that waits keeps its own line and none of the previous output after the pane gets shorter', async ({
    page,
  }) => {
    await fillPreviousBlock(page)
    await run(page, "printf 'OWN-LINE\\n'; read x")
    await expect
      .poll(async () => visibleLiveRows(page), { timeout: 15_000 })
      .toEqual(expect.arrayContaining(['OWN-LINE']))
    const gridRows = page.locator('.pane.active .terminal-live-grid .term-grid-row')
    // THE BASELINE MUST BE THE RUNNING LAYOUT'S, NOT THE PROMPT'S
    // (nocx-atpw5.1.23). Submit takes the editor's space away, so the grid
    // GROWS at the moment the block opens — ADR-3kqrem7v's "the editor being
    // taken away again when a program fills the pane", about four rows here.
    // A `before` sampled before that refit landed is smaller than the settled
    // count, and the three-row shrink below can then never make the count
    // smaller than it: measured 30 read, 34 painted after the shrink, with
    // nothing wrong on screen. So wait for the grid to be the one this
    // window's own fit committed — the pane-screen seam's geometry.rows, the
    // same fact every other spec reads — and only then take the baseline.
    const settledRows = async (): Promise<{ painted: number; committed: number }> =>
      page.evaluate(async () => {
        await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
        const painted = document.querySelectorAll('.pane.active .terminal-live-grid .term-grid-row')
        return {
          painted: painted.length,
          committed: window.__nocxPaneScreen?.()?.geometry?.rows ?? -1,
        }
      })
    // BOTH NUMBERS, READ FRESH ON EVERY POLL (nocx-4y82c.1.21). The committed
    // geometry the prompt had is not the running layout's: submitting removes
    // the editor, the pane grows, and the fit commits the new row count a
    // round trip later. Sampling `committed` ONCE before that refit (the
    // nocx-atpw5.1.23 shape) froze the prompt's 27 and then waited for the
    // running grid's 35 to become it — 15 s of a correct grid and a stale
    // baseline. Waiting until the two agree is the running layout's own
    // geometry, committed and painted.
    await expect
      .poll(
        async () => {
          const { painted, committed } = await settledRows()
          return committed > 0 && painted === committed
        },
        { timeout: 15_000 },
      )
      .toBe(true)
    const before = await gridRows.count()
    const size = page.viewportSize()!
    // Three rows shorter: the emulator pushes the top of the screen into
    // history, and the output start moves up with it. Wait for the frame of
    // the new size, or the read below sees the old one.
    await page.setViewportSize({ width: size.width, height: size.height - 51 })
    await expect.poll(async () => gridRows.count(), { timeout: 15_000 }).toBeLessThan(before)
    await expect
      .poll(async () => (await visibleLiveRows(page)).join('|'), { timeout: 5_000 })
      .toMatch(/^OWN-LINE(\|)?$/)
    await page.keyboard.press('Enter')
  })
})
