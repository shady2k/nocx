import { expect, type Page } from '@playwright/test'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { appReadyForInput, bindEndpoint, standalone as test, VaultBackend } from './harness'
import { readStand } from './stand'

const PINNED = '[data-server-module="services"]'
const BOTTOM_ZONE = '.activity-bar-bottom'
const TOLERANCE = 1

interface SlotBox {
  name: string
  width: number
  height: number
}

/** Every visible slot of the rail, with its box. Read once per call, so a
 *  poll compares whole snapshots rather than a value drifting under the test. */
async function slotBoxes(page: Page): Promise<SlotBox[]> {
  return page.evaluate(() => {
    const rail = document.querySelector('.activity-bar') as HTMLElement | null
    if (!rail) return []
    return [...rail.querySelectorAll<HTMLElement>('button')]
      .filter((b) => {
        const r = b.getBoundingClientRect()
        return r.width > 0 && r.height > 0
      })
      .map((b) => {
        const rect = b.getBoundingClientRect()
        const name =
          b.dataset.view ??
          (b.dataset.serverModule ? `module:${b.dataset.serverModule}` : undefined) ??
          (b.dataset.action ? `action:${b.dataset.action}` : undefined) ??
          (b.dataset.updateIndicator !== undefined ? 'update' : undefined) ??
          b.getAttribute('aria-label') ??
          'slot'
        return { name, width: rect.width, height: rect.height }
      })
  })
}

async function railWidth(page: Page): Promise<number> {
  return page.evaluate(() => {
    const rail = document.querySelector('#activitybar') as HTMLElement | null
    return rail ? rail.getBoundingClientRect().width : 0
  })
}

async function squareGeometry(page: Page): Promise<string> {
  const [boxes, rail] = await Promise.all([slotBoxes(page), railWidth(page)])
  if (boxes.length < 4 || rail <= 0) return 'not ready'
  for (const { name, width, height } of boxes) {
    if (
      Math.abs(width - height) > TOLERANCE ||
      Math.abs(width - rail) > TOLERANCE ||
      Math.abs(height - rail) > TOLERANCE
    ) {
      return `${name} is ${width}×${height}px, expected a ${rail}×${rail}px square`
    }
  }
  return 'ok'
}

async function expectOneSquare(page: Page): Promise<void> {
  await expect.poll(() => squareGeometry(page), { timeout: 15_000 }).toBe('ok')
}

test.use({ viewport: { width: 1280, height: 800 } })

test('every rail slot is one square, and a short window scrolls instead of squashing', async ({
  page,
}) => {
  const home = { root: mkdtempSync(join(tmpdir(), 'nocx-rail-geometry-')) }
  const backend = new VaultBackend(readStand().server, home)

  try {
    await bindEndpoint(page, await backend.start())
    await page.goto('/')
    await appReadyForInput(page)

    // Change the real arrangement in this isolated profile, then turn the
    // module back on so it is an explicit member of the measured set.
    const customize = page.locator('[data-action="rail-customize"]')
    const dialog = page.getByRole('dialog', { name: 'Customize right rail' })
    const topZone = page.locator('.activity-bar-top')
    await expect(topZone.locator('button')).toHaveCount(10)
    await expect(topZone).toHaveCSS('mask-image', 'none')

    // The arrangement's key for the Services row: the top zone is one list
    // shared with the side panels, so a module is stored under `module:<id>`.
    const visible = dialog.locator('[data-rail-row="module:services"]').getByRole('switch')
    await expect(page.locator(PINNED)).toBeVisible()
    await customize.click()
    await visible.click()
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(page.locator(PINNED)).toHaveCount(0)
    await customize.click()
    await visible.click()
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(page.locator(PINNED)).toBeVisible()

    await expectOneSquare(page)
    const rectangle = await page.addStyleTag({
      content: '.activity-bar .ui-icon-button { block-size: 48px !important; }',
    })
    await expect.poll(() => squareGeometry(page)).toContain('×48px, expected a')
    await rectangle.evaluate((element) => element.parentNode?.removeChild(element))
    await expectOneSquare(page)
    const normal = await slotBoxes(page)
    // The measurement really covered the three kinds of slot: a built-in
    // view, a bottom action, and the pinned module this defect shipped in.
    expect(normal.some((box) => box.name.startsWith('module:'))).toBe(true)
    expect(normal.some((box) => box.name.startsWith('action:'))).toBe(true)
    expect(normal.some((box) => box.name === 'files' || box.name === 'git')).toBe(true)

    // Enable the rest of the catalogue in the same viewport. The fade must
    // respond to added content as well as to a window resize.
    await customize.click()
    for (const toggle of await dialog.getByRole('switch').all()) {
      await toggle.check()
    }
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(topZone.locator('button')).toHaveCount(24)
    await expect(topZone).toHaveAttribute('data-overflow-end', '')
    await expect(topZone).not.toHaveAttribute('data-overflow-start', '')
    await expect(topZone).not.toHaveCSS('mask-image', 'none')

    // ── A short window: the top zone scrolls, the floor stays put ─────────
    await page.setViewportSize({ width: 1280, height: 320 })
    // The top zone becomes the scroller — waited on, not assumed.
    await expect
      .poll(
        async () =>
          page.evaluate(() => {
            const zone = document.querySelector('.activity-bar-top') as HTMLElement | null
            return zone ? zone.scrollHeight > zone.clientHeight + 1 : false
          }),
        { timeout: 15_000 },
      )
      .toBe(true)

    // The bottom actions did not shrink, did not leave the window, and are
    // still the same square as the views above them.
    await expectOneSquare(page)
    await expect
      .poll(
        async () =>
          page.evaluate(() => {
            const zone = document.querySelector('.activity-bar-bottom') as HTMLElement | null
            if (!zone) return 'no bottom zone'
            const buttons = [...zone.querySelectorAll<HTMLElement>('button')]
            if (buttons.length === 0) return 'no bottom buttons'
            const viewport = window.innerHeight
            for (const button of buttons) {
              const rect = button.getBoundingClientRect()
              if (rect.bottom > viewport + 1)
                return `${button.dataset.action ?? 'action'} is below the window`
              if (rect.height < 40)
                return `${button.dataset.action ?? 'action'} is ${rect.height}px tall`
            }
            return 'ok'
          }),
        { timeout: 15_000 },
      )
      .toBe('ok')

    // ── The last slot of the top zone is reachable ────────────────────────
    // Scrolling the zone to its end puts the last slot inside the zone's own
    // box. A squashed slot would be here but un-hittable; this is also the
    // half that proves the scroller (not the flex shrank) took the pressure.
    await page.evaluate(() => {
      const zone = document.querySelector('.activity-bar-top') as HTMLElement | null
      if (zone) zone.scrollTop = zone.scrollHeight
    })
    await expect(topZone).toHaveAttribute('data-overflow-start', '')
    await expect(topZone).not.toHaveAttribute('data-overflow-end', '')
    await expect
      .poll(
        async () =>
          page.evaluate(() => {
            const zone = document.querySelector('.activity-bar-top') as HTMLElement | null
            if (!zone) return 'no top zone'
            const buttons = [...zone.querySelectorAll<HTMLElement>('button')]
            const last = buttons[buttons.length - 1]
            if (!last) return 'no top buttons'
            const zoneBox = zone.getBoundingClientRect()
            const box = last.getBoundingClientRect()
            if (box.bottom > zoneBox.bottom + 1 || box.top < zoneBox.top - 1) {
              return 'the last slot is outside the scrolled zone'
            }
            return 'ok'
          }),
        { timeout: 15_000 },
      )
      .toBe('ok')
    await expect(page.locator(BOTTOM_ZONE).locator('button').last()).toBeVisible()

    // And it is the same square after the scroll — the scroller moved the
    // slots, it did not resize them.
    await expectOneSquare(page)
  } finally {
    backend.stop()
    rmSync(home.root, { recursive: true, force: true })
  }
})
