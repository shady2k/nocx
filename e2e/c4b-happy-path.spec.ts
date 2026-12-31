/**
 * C4b end-to-end happy-path (nocx-zdme4.4.1, docs/milestones/v0-12.md).
 *
 * In both `graphite` and `light` themes:
 *   1. Explicitly toggle the left catalog (`#catalog-sidebar`) at 1280px and verify the
 *      top tab strip (`#tabbar`) does not shift horizontally.
 *   2. Open an SSH tab from the left catalog.
 *   3. Verify the explicit text target label in the unified `Run / Ask` composer.
 *   4. Open and pin the right inspector (`#sidebar`), verify the pin state toggles and
 *      the inspector stays docked without overlapping the terminal pane (`#panes`).
 *   5. Submit a command through `Run / Ask` and verify header and output separately
 *      (the expected output string does not appear verbatim in the command text).
 */
import { mkdirSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import { test, expect, promptReady, resolveBackend } from './harness'
import { readStand } from './stand'
import {
  createShortRemoteHome,
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
} from './sshd-fixture'
import type { SshdFixture } from './sshd-fixture'

const THEMES = ['graphite', 'light'] as const

for (const theme of THEMES) {
  test(`C4b happy-path in ${theme} theme`, async ({ page }) => {
    let fixture: SshdFixture | null = null
    let remoteHome: string | null = null
    let createdProfileId: string | null = null
    let wsInfo: Awaited<ReturnType<typeof resolveBackend>> | null = null

    try {
      remoteHome = createShortRemoteHome()
      fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
      const sshDir = path.join(readStand().home, '.ssh')
      mkdirSync(sshDir, { recursive: true, mode: 0o700 })
      writeFileSync(path.join(sshDir, 'known_hosts'), fixture.knownHosts + '\n')

      await page.setViewportSize({ width: 1280, height: 800 })
      await page.goto('/')
      await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme)
      await promptReady(page)

      wsInfo = await resolveBackend(page)
      const profileName = `c4b-happy-${theme}-${Date.now()}`
      const created = await rpc<{ id: string }>(page, wsInfo, 'profiles.create', {
        type: 'ssh',
        name: profileName,
        options: {
          host: fixture.host,
          port: fixture.port,
          user: fixture.user,
          keyPath: fixture.userKey,
        },
      })
      createdProfileId = created.id
      await recordHostMethod(page, wsInfo, hostKeyFingerprint(fixture.knownHosts), 'raw')

      // Reload so the catalog sidebar picks up the newly created profile cleanly.
      await page.reload()
      await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme)
      await promptReady(page)

      // 1. Explicitly toggle the left catalog at 1280px and verify #tabbar does not shift.
      const tabbar = page.locator('#tabbar')
      await expect(tabbar).toBeVisible()
      const catalog = page.locator('#catalog-sidebar')
      const catalogToggle = tabbar.getByRole('button', { name: /catalog/i })
      const wasOpen = await catalog.isVisible()
      const tabbarBefore = await tabbar.boundingBox()
      expect(tabbarBefore).not.toBeNull()

      await catalogToggle.click()
      if (wasOpen) {
        await expect(catalog).toBeHidden({ timeout: 10_000 })
        const tabbarClosed = await tabbar.boundingBox()
        expect(tabbarClosed).not.toBeNull()
        expect(Math.abs(tabbarClosed!.x - tabbarBefore!.x)).toBeLessThanOrEqual(1)
        await catalogToggle.click()
      }
      await expect(catalog).toBeVisible({ timeout: 10_000 })
      const tabbarOpen = await tabbar.boundingBox()
      expect(tabbarOpen).not.toBeNull()
      expect(Math.abs(tabbarOpen!.x - tabbarBefore!.x)).toBeLessThanOrEqual(1)

      // 2. Open the SSH tab from the left catalog.
      const profileButton = catalog.getByRole('button', { name: profileName })
      await expect(profileButton).toBeVisible({ timeout: 10_000 })
      await profileButton.click()

      // 3. Wait for the SSH tab to become active and verify explicit target label in Run / Ask.
      const activePane = page.locator('.pane.active')
      const target = activePane.locator('[data-composer-target]')
      await expect(target).toBeVisible({ timeout: 20_000 })
      await expect(target).toHaveAttribute('data-target-tier', /^(ssh|stage|prod)$/)
      await expect(target).toContainText(fixture.host)
      await expect(target).toContainText(/\b(SSH|STAGE|PROD)\b/)

      // 4. Open and explicitly pin the right inspector, asserting state toggle + geometry.
      const contextBar = page.locator('[aria-label="Workspace context and tools"]')
      await expect(contextBar).toBeVisible({ timeout: 10_000 })
      await contextBar.getByRole('button', { name: /ports/i }).click()

      const sidebar = page.locator('#sidebar')
      await expect(sidebar).toBeVisible({ timeout: 10_000 })
      const unpinButton = sidebar.getByRole('button', { name: /unpin inspector/i })
      const pinButton = sidebar.getByRole('button', { name: /^pin inspector$/i })
      const paneBoxBefore = await activePane.boundingBox()
      expect(paneBoxBefore).not.toBeNull()

      if (await unpinButton.isVisible()) {
        // Start from unpinned so pinning is always exercised deterministically.
        await unpinButton.click()
        await expect(pinButton).toBeVisible({ timeout: 5_000 })
      }
      await expect(pinButton).toBeVisible({ timeout: 5_000 })
      await pinButton.click()
      await expect(unpinButton).toBeVisible({ timeout: 5_000 })
      await expect(sidebar).not.toHaveAttribute('data-inspector-overlay', 'true')

      const paneBoxAfter = await activePane.boundingBox()
      const sidebarBoxAfter = await sidebar.boundingBox()
      expect(paneBoxAfter).not.toBeNull()
      expect(sidebarBoxAfter).not.toBeNull()
      expect(sidebarBoxAfter!.x).toBeGreaterThanOrEqual(paneBoxAfter!.x + paneBoxAfter!.width - 1)

      // 5. Submit a command whose rendered output does NOT appear verbatim in the command text.
      const tokenA = `C4B_${theme.toUpperCase()}`
      const tokenB = `${Date.now()}`
      const command = `printf '%s-%s\\n' ${tokenA} ${tokenB}`
      const expectedOutput = `${tokenA}-${tokenB}`

      const editor = activePane.locator('.cm-content')
      await editor.click()
      await page.keyboard.type(command)
      await page.keyboard.press('Enter')

      const lastBlock = activePane
        .locator('.scrollback-inner > .cmd-block[data-block-kind="command"]')
        .last()
      await expect(lastBlock.locator(':scope > .cmd-header')).toContainText('printf', {
        timeout: 30_000,
      })
      await expect(lastBlock.locator(':scope > .cmd-output')).toContainText(expectedOutput, {
        timeout: 30_000,
      })
    } finally {
      if (wsInfo && createdProfileId) {
        await rpc(page, wsInfo, 'profiles.delete', { id: createdProfileId }).catch(() => undefined)
      }
      if (fixture) {
        await stopSshd(fixture).catch(() => undefined)
      }
      if (remoteHome) {
        rmSync(remoteHome, { recursive: true, force: true })
      }
    }
  })
}
