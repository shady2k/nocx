/**
 * C4b end-to-end happy-path (nocx-zdme4.4.1, docs/milestones/v0-12.md).
 *
 * In both `graphite` and `light` themes:
 *   1. Open an SSH tab from the left catalog (`#catalog-sidebar`).
 *   2. Toggle the left catalog and verify the top tab strip (`#tabbar`) does not shift.
 *   3. Open and pin the right inspector (`#sidebar`) and verify it stays docked without
 *      overlapping the terminal pane (`#panes`).
 *   4. Verify the explicit text target label in the unified `Run / Ask` composer.
 *   5. Submit a command through `Run / Ask` and verify its command block and output
 *      appear in the same SSH tab.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import { test, expect, promptReady, readStand, resolveBackend } from './harness'
import { hostKeyFingerprint, recordHostMethod, startSshd, rpc } from './sshd-fixture'
import type { SshdFixture } from './sshd-fixture'

const THEMES = ['graphite', 'light'] as const

for (const theme of THEMES) {
  test(`C4b happy-path in ${theme} theme`, async ({ page }) => {
    let fixture: SshdFixture | null = null
    let createdProfileId: string | null = null
    let wsInfo: Awaited<ReturnType<typeof resolveBackend>> | null = null

    try {
      fixture = await startSshd()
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

      // 1. Ensure the left catalog is open and verify #tabbar does not shift horizontally.
      const tabbar = page.locator('#tabbar')
      await expect(tabbar).toBeVisible()
      const catalog = page.locator('#catalog-sidebar')
      const tabbarBefore = await tabbar.boundingBox()
      expect(tabbarBefore).not.toBeNull()

      const catalogToggle = tabbar.getByRole('button', { name: /catalog/i })
      if (!(await catalog.isVisible())) {
        await catalogToggle.click()
      }
      await expect(catalog).toBeVisible({ timeout: 10_000 })
      const tabbarAfter = await tabbar.boundingBox()
      expect(tabbarAfter).not.toBeNull()
      expect(Math.abs(tabbarAfter!.x - tabbarBefore!.x)).toBeLessThanOrEqual(1)

      // Open the SSH tab from the left catalog.
      const profileButton = catalog.getByRole('button', { name: profileName })
      await expect(profileButton).toBeVisible({ timeout: 10_000 })
      await profileButton.click()

      // Wait for the SSH tab to become active and its composer to report the remote target.
      const activePane = page.locator('.pane.active')
      const target = activePane.locator('[data-composer-target]')
      await expect(target).toBeVisible({ timeout: 20_000 })
      await expect(target).toHaveAttribute('data-target-tier', /^(ssh|stage|prod)$/)
      await expect(target).toContainText(fixture.host)
      await expect(target).toContainText(/\b(SSH|STAGE|PROD)\b/)

      // 2. Open and pin the right inspector without overlapping the active terminal pane.
      const contextBar = page.locator('[aria-label="Workspace context and tools"]')
      await expect(contextBar).toBeVisible({ timeout: 10_000 })
      await contextBar.getByRole('button', { name: /ports/i }).click()

      const sidebar = page.locator('#sidebar')
      await expect(sidebar).toBeVisible({ timeout: 10_000 })
      const pinButton = sidebar.getByRole('button', { name: /pin inspector/i })
      if (await pinButton.isVisible()) {
        await pinButton.click()
      }
      await expect(sidebar).not.toHaveAttribute('data-inspector-overlay', 'true')

      const paneBox = await activePane.boundingBox()
      const sidebarBox = await sidebar.boundingBox()
      expect(paneBox).not.toBeNull()
      expect(sidebarBox).not.toBeNull()
      expect(sidebarBox!.x).toBeGreaterThanOrEqual(paneBox!.x + paneBox!.width - 1)

      // 3. Submit a command through Run/Ask and verify block + output in the same SSH tab.
      const marker = `c4b-ok-${theme}-${Date.now()}`
      const editor = activePane.locator('.cm-content')
      await editor.click()
      await page.keyboard.type(`echo ${marker}`)
      await page.keyboard.press('Enter')

      const blocks = activePane.locator('.scrollback-inner > .cmd-block[data-block-kind="command"]')
      await expect(blocks.last()).toContainText(marker, { timeout: 30_000 })
    } finally {
      if (wsInfo && createdProfileId) {
        await rpc(page, wsInfo, 'profiles.delete', { id: createdProfileId }).catch(() => undefined)
      }
      fixture?.proc.kill()
    }
  })
}
