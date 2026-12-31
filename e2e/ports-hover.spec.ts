/**
 * Ports row hover/focus contrast check in Graphite and Light (nocx-zdme4.5).
 *
 * Verifies that `.ports-row:hover::before` and `.ports-row:focus-within::before`
 * paint a visible translucent overlay derived from `--color-text` (not hardcoded
 * `white`, which vanished on the Light theme), and that the `forwarded` and
 * `failed` state tints remain distinct underneath.
 */
import { appendFileSync, mkdirSync, rmSync } from 'node:fs'
import { createServer } from 'node:net'
import { join } from 'node:path'
import { appReadyForInput, expect, openContextTool, resolveBackend, test } from './harness'
import {
  createShortRemoteHome,
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
} from './sshd-fixture'
import { readStand } from './stand'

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
  const srgb = /^color\(srgb\s/.test(value)
  const channels = value
    .replace(/^(?:rgba?\(|color\(srgb\s+)/, '')
    .replace(/\)$/, '')
    .split(/[\s,/]+/)
    .map(Number)
  if (
    !/^(?:rgba?\(|color\(srgb\s)/.test(value) ||
    channels.length < 3 ||
    channels.length > 4 ||
    !channels.every(Number.isFinite)
  ) {
    throw new Error(`Unexpected computed color: ${value}`)
  }
  const [r, g, b, alpha = 1] = channels
  const scale = srgb ? 255 : 1
  return [r * scale, g * scale, b * scale, alpha]
}

for (const theme of THEMES) {
  test(`Ports row hover and focus-within preserve forwarded/failed tints in ${theme}`, async ({
    page,
  }) => {
    test.setTimeout(120_000)
    const home = createShortRemoteHome()
    const occupied = createServer()
    let sshd: Awaited<ReturnType<typeof startSshd>> | undefined
    let profileId: string | undefined
    let originalTheme: string | null = null
    try {
      await new Promise<void>((resolve, reject) => {
        occupied.once('error', reject)
        occupied.listen(0, '127.0.0.1', resolve)
      })
      const address = occupied.address()
      if (!address || typeof address === 'string') throw new Error('Expected a TCP listener')
      const fixture = await startSshd({ home, cwd: home })
      sshd = fixture
      const sshDir = join(readStand().home, '.ssh')
      mkdirSync(sshDir, { recursive: true, mode: 0o700 })
      appendFileSync(join(sshDir, 'known_hosts'), `${fixture.knownHosts}\n`)

      await page.setViewportSize({ width: 1280, height: 800 })
      await page.goto('/')
      await appReadyForInput(page)
      originalTheme = await page.locator('html').getAttribute('data-theme')
      await setTheme(page, theme)
      const backend = await resolveBackend(page)
      await recordHostMethod(page, backend, hostKeyFingerprint(fixture.knownHosts), 'script')
      const name = `ports-hover-${theme}`
      const forwarded = '192.0.2.93:9993'
      const failed = '192.0.2.94:9994'
      const profile = await rpc<{ id: string }>(page, backend, 'profiles.create', {
        type: 'ssh',
        name,
        options: {
          host: fixture.host,
          port: fixture.port,
          user: fixture.user,
          keyPath: fixture.userKey,
          forwards: [
            [0, forwarded],
            [address.port, failed],
          ].map(([bindPort, destination]) => ({
            direction: 'remote',
            bindHost: '127.0.0.1',
            bindPort,
            destination,
          })),
        },
      })
      profileId = profile.id
      await page.keyboard.press('ControlOrMeta+Shift+P')
      await page.locator('.quick-connect__search input').fill(name)
      await expect(page.locator('.quick-connect__item', { hasText: name })).toBeVisible()
      await page.keyboard.press('Enter')
      await expect(page.locator('.pane.active .nocx-editor-input')).toBeVisible()
      await openContextTool(page, /^(?:\d+ )?Ports$/)

      const forwardedRow = page.getByTestId('forwarded-row').filter({ hasText: forwarded })
      const failedRow = page.getByTestId('forwarded-row').filter({ hasText: failed })
      // Stored forwards replay after SSH opens; Ports refreshes the ledger every five seconds.
      await expect(forwardedRow).toHaveAttribute('data-state', 'forwarded', { timeout: 30_000 })
      await expect(failedRow).toHaveAttribute('data-state', 'failed', { timeout: 30_000 })

      const forwardedBg = await forwardedRow.evaluate((el) => getComputedStyle(el).backgroundColor)
      const failedBg = await failedRow.evaluate((el) => getComputedStyle(el).backgroundColor)
      expect(forwardedBg).not.toBe(failedBg)
      expect(parseRgba(forwardedBg)[3]).toBeGreaterThan(0)
      expect(parseRgba(failedBg)[3]).toBeGreaterThan(0)

      const textRgb = await page.evaluate(() => {
        const probe = document.createElement('span')
        probe.style.color = 'var(--color-text)'
        document.body.appendChild(probe)
        const color = getComputedStyle(probe).color
        probe.remove()
        return color
      })
      const [tr, tg, tb] = parseRgba(textRgb)
      const overlay = (row: typeof forwardedRow) =>
        row.evaluate((el) => getComputedStyle(el, '::before').backgroundColor)

      await failedRow.hover()
      await expect.poll(async () => parseRgba(await overlay(failedRow))[3]).toBeGreaterThan(0)
      const hoverBg = await overlay(failedRow)
      const [hr, hg, hb, ha] = parseRgba(hoverBg)
      expect(ha).toBeGreaterThan(0)
      expect(ha).toBeLessThan(1)
      expect(Math.abs(hr - tr)).toBeLessThanOrEqual(3)
      expect(Math.abs(hg - tg)).toBeLessThanOrEqual(3)
      expect(Math.abs(hb - tb)).toBeLessThanOrEqual(3)

      // Focus-within state on a forwarded row keeps both the overlay and the state tint.
      await page.mouse.move(1, 1)
      await forwardedRow.getByTestId('ports-stop').focus()
      await expect.poll(async () => parseRgba(await overlay(forwardedRow))[3]).toBeGreaterThan(0)
      const focusBg = await overlay(forwardedRow)
      const [, , , fa] = parseRgba(focusBg)
      expect(fa).toBeGreaterThan(0)
      expect(fa).toBeLessThan(1)
      expect(await forwardedRow.evaluate((el) => getComputedStyle(el).backgroundColor)).toBe(
        forwardedBg,
      )
    } finally {
      try {
        if (profileId)
          await rpc(page, await resolveBackend(page), 'profiles.delete', { id: profileId })
        if (originalTheme && originalTheme !== theme) await setTheme(page, originalTheme)
      } finally {
        occupied.close()
        if (sshd) await stopSshd(sshd)
        rmSync(home, { recursive: true, force: true })
      }
    }
  })
}
