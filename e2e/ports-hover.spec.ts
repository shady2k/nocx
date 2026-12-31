/**
 * Ports row hover/focus contrast check in Graphite and Light (nocx-zdme4.5).
 *
 * Verifies that `.ports-row:hover::before` and `.ports-row:focus-within::before`
 * paint a visible translucent overlay derived from `--color-text` (not hardcoded
 * `white`, which vanished on the Light theme), and that the `forwarded` and
 * `failed` state tints remain distinct underneath.
 */
import { test, expect, promptReady } from './harness'

const THEMES = ['graphite', 'light'] as const
const THEME_SELECT = '.ui-settings-row[data-key="ui.theme"] select'

async function setTheme(page: import('./harness').Page, id: string): Promise<void> {
  if ((await page.evaluate(() => document.documentElement.getAttribute('data-theme'))) === id)
    return
  await page.keyboard.press('ControlOrMeta+,')
  await page.locator('.ui-grouped-nav__item[data-item="Interface"] button').click()
  await expect(page.locator(THEME_SELECT)).toBeVisible()
  await page.selectOption(THEME_SELECT, id)
  await page.waitForFunction((t) => document.documentElement.getAttribute('data-theme') === t, id)
  await page.keyboard.press('ControlOrMeta+w')
}

function parseRgba(value: string): [number, number, number, number] {
  const m = value.match(/rgba?\(\s*([\d.]+)[,\s]+([\d.]+)[,\s]+([\d.]+)(?:[,\s/]+([\d.]+))?\s*\)/)
  if (!m) return [0, 0, 0, 0]
  return [Number(m[1]), Number(m[2]), Number(m[3]), m[4] === undefined ? 1 : Number(m[4])]
}

for (const theme of THEMES) {
  test(`Ports row hover and focus-within remain distinct with forwarded/failed tints in ${theme}`, async ({
    page,
  }) => {
    let originalTheme: string | null = null
    try {
      await page.setViewportSize({ width: 1280, height: 800 })
      await page.goto('/')
      await promptReady(page)
      originalTheme = await page.evaluate(() => document.documentElement.getAttribute('data-theme'))
      await setTheme(page, theme)

      // Mount representative plain, forwarded, and failed rows using the app's
      // real loaded theme and ports.css stylesheets so computed colors match WebKit.
      await page.evaluate(() => {
        const host = document.createElement('div')
        host.id = 'ports-hover-probe'
        host.style.cssText =
          'position:fixed;top:80px;left:80px;width:260px;z-index:9999;padding:12px;background:var(--color-surface);'
        host.innerHTML = `
          <div class="ports-row" data-probe="plain">
            <div class="ports-row__main"><div class="ports-row__text"><div class="ports-row__addr">127.0.0.1:3000</div></div><div class="ports-row__actions"><button type="button">Copy</button></div></div>
          </div>
          <div class="ports-row" data-state="forwarded" data-probe="forwarded">
            <div class="ports-row__main"><div class="ports-row__text"><div class="ports-row__addr">127.0.0.1:5432</div></div><div class="ports-row__actions"><button type="button">Stop</button></div></div>
          </div>
          <div class="ports-row" data-state="failed" data-probe="failed">
            <div class="ports-row__main"><div class="ports-row__text"><div class="ports-row__addr">127.0.0.1:8080</div></div><div class="ports-row__actions"><button type="button">Retry</button></div></div>
          </div>
        `
        document.body.appendChild(host)
      })

      const plainRow = page.locator('[data-probe="plain"]')
      const forwardedRow = page.locator('[data-probe="forwarded"]')
      const failedRow = page.locator('[data-probe="failed"]')

      const forwardedBg = await forwardedRow.evaluate((el) => getComputedStyle(el).backgroundColor)
      const failedBg = await failedRow.evaluate((el) => getComputedStyle(el).backgroundColor)
      expect(forwardedBg).not.toBe(failedBg)
      expect(parseRgba(forwardedBg)[3]).toBeGreaterThan(0)
      expect(parseRgba(failedBg)[3]).toBeGreaterThan(0)

      // Hover state must paint a non-transparent overlay using --color-text RGB.
      const textRgb = await page.evaluate(() => {
        const probe = document.createElement('span')
        probe.style.color = 'var(--color-text)'
        document.body.appendChild(probe)
        const c = getComputedStyle(probe).color
        probe.remove()
        return c
      })
      const [tr, tg, tb] = parseRgba(textRgb)

      await plainRow.hover()
      const hoverBg = await plainRow.evaluate(
        (el) => getComputedStyle(el, '::before').backgroundColor,
      )
      const [hr, hg, hb, ha] = parseRgba(hoverBg)
      expect(ha).toBeGreaterThan(0)
      expect(ha).toBeLessThan(1)
      expect(Math.abs(hr - tr)).toBeLessThanOrEqual(3)
      expect(Math.abs(hg - tg)).toBeLessThanOrEqual(3)
      expect(Math.abs(hb - tb)).toBeLessThanOrEqual(3)

      // Focus-within state on a forwarded row keeps both the overlay and the state tint.
      await page.mouse.move(1, 1)
      await forwardedRow.locator('button').focus()
      const focusBg = await forwardedRow.evaluate(
        (el) => getComputedStyle(el, '::before').backgroundColor,
      )
      const [, , , fa] = parseRgba(focusBg)
      expect(fa).toBeGreaterThan(0)
      expect(fa).toBeLessThan(1)
      expect(await forwardedRow.evaluate((el) => getComputedStyle(el).backgroundColor)).toBe(
        forwardedBg,
      )
    } finally {
      await page.evaluate(() => document.getElementById('ports-hover-probe')?.remove())
      if (originalTheme && originalTheme !== theme) {
        await setTheme(page, originalTheme)
      }
    }
  })
}
