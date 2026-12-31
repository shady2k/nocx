/**
 * C4b end-to-end happy-path (nocx-zdme4.4.1, docs/milestones/v0-12.md).
 *
 * In both `graphite` and `light` themes (switched through Settings):
 *   1. Explicitly toggle the left catalog (`#catalog-sidebar`) at 1280px and verify the
 *      top tab strip (`#tabbar`) does not shift horizontally.
 *   2. Open an SSH tab from the left catalog.
 *   3. Verify the explicit text target label in the unified `Run / Ask` composer.
 *   4. In a narrow viewport where an unpinned inspector can enter overlay mode, open and
 *      pin the right inspector (`#sidebar`), verify the pin state toggles, `#tabbar` does
 *      not shift, `data-inspector-overlay` is completely absent, and `#sidebar` does not
 *      overlap the terminal pane (`#panes`).
 *   5. Submit a command through `Run / Ask` and verify header and output separately
 *      (the expected output string does not appear verbatim in the command text).
 */
import { mkdirSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import {
  test,
  expect,
  promptReady,
  resolveBackend,
  setUpVaultThroughTheSheet,
  SHARED_VAULT_PASSPHRASE,
} from './harness'
import type { Page } from './harness'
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
const THEME_SELECT = '.ui-settings-row[data-key="ui.theme"] select'

async function setTheme(page: Page, id: string): Promise<void> {
  if ((await page.evaluate(() => document.documentElement.getAttribute('data-theme'))) === id)
    return
  await page.keyboard.press('ControlOrMeta+,')
  await page.locator('.ui-grouped-nav__item[data-item="Interface"] button').click()
  await expect(page.locator(THEME_SELECT)).toBeVisible()
  await page.selectOption(THEME_SELECT, id)
  await page.waitForFunction((t) => document.documentElement.getAttribute('data-theme') === t, id)
  await page.keyboard.press('ControlOrMeta+w')
  await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('')
  await page.mouse.move(1, 1)
}

for (const theme of THEMES) {
  test(`C4b happy-path in ${theme} theme`, async ({ page }) => {
    let fixture: SshdFixture | null = null
    let remoteHome: string | null = null
    let createdProfileId: string | null = null
    let wsInfo: Awaited<ReturnType<typeof resolveBackend>> | null = null
    let originalTheme: string | null = null

    try {
      remoteHome = createShortRemoteHome()
      fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
      const sshDir = path.join(readStand().home, '.ssh')
      mkdirSync(sshDir, { recursive: true, mode: 0o700 })
      writeFileSync(path.join(sshDir, 'known_hosts'), fixture.knownHosts + '\n')

      await page.setViewportSize({ width: 1280, height: 800 })
      await page.goto('/')
      await promptReady(page)
      originalTheme = await page.evaluate(() => document.documentElement.getAttribute('data-theme'))
      await setTheme(page, theme)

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
      // Shell integration ('script') is required so the remote shell emits OSC 133 prompt
      // marks, shows the unified Run / Ask composer, and records command blocks with output.
      await recordHostMethod(page, wsInfo, hostKeyFingerprint(fixture.knownHosts), 'script')

      // Reload so the catalog sidebar picks up the newly created profile cleanly.
      await page.reload()
      await promptReady(page)
      await setTheme(page, theme)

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

      // 3. Complete "Set Up Vault" if opening the SSH profile triggered vault setup
      //    (on a fresh/uninitialized vault), then wait for the remote target in Run / Ask.
      const setupDialog = page.getByRole('dialog').filter({ hasText: 'Set Up Vault' })
      const activePane = page.locator('.pane.active')
      const target = activePane.locator(
        '[data-composer-target][data-target-tier="ssh"], [data-composer-target][data-target-tier="stage"], [data-composer-target][data-target-tier="prod"]',
      )
      await Promise.race([
        setupDialog.waitFor({ state: 'visible', timeout: 60_000 }),
        target.waitFor({ state: 'visible', timeout: 60_000 }),
      ]).catch(() => undefined)
      if (await setupDialog.isVisible().catch(() => false)) {
        await setUpVaultThroughTheSheet(page, SHARED_VAULT_PASSPHRASE)
      }
      await expect(target).toBeVisible({ timeout: 60_000 })
      await expect(target).toContainText(fixture.host)
      await expect(target).toContainText(/\b(SSH|STAGE|PROD)\b/)

      // 4. Open and pin the right inspector in a narrow window where unpinned can overlay.
      await page.setViewportSize({ width: 720, height: 800 })
      const contextBar = page.locator('[aria-label="Workspace context and tools"]')
      await expect(contextBar).toBeVisible({ timeout: 10_000 })
      await contextBar.getByRole('button', { name: /ports/i }).click()

      const sidebar = page.locator('#sidebar')
      await expect(sidebar).toBeVisible({ timeout: 10_000 })
      const unpinButton = sidebar.getByRole('button', { name: /unpin inspector/i })
      const pinButton = sidebar.getByRole('button', { name: /^pin inspector$/i })

      if (await unpinButton.isVisible()) {
        // Start from unpinned so pinning is always exercised deterministically.
        await unpinButton.click()
        await expect(pinButton).toBeVisible({ timeout: 5_000 })
      }
      const tabbarBeforePin = await tabbar.boundingBox()
      expect(tabbarBeforePin).not.toBeNull()
      await expect(pinButton).toBeVisible({ timeout: 5_000 })
      await pinButton.click()
      await expect(unpinButton).toBeVisible({ timeout: 5_000 })

      // After pinning, data-inspector-overlay must be completely absent (not just != 'true').
      await expect
        .poll(() => sidebar.evaluate((el) => el.getAttribute('data-inspector-overlay')), {
          timeout: 5_000,
        })
        .toBeNull()

      const tabbarAfterPin = await tabbar.boundingBox()
      expect(tabbarAfterPin).not.toBeNull()
      expect(Math.abs(tabbarAfterPin!.x - tabbarBeforePin!.x)).toBeLessThanOrEqual(1)

      const paneBoxAfter = await activePane.boundingBox()
      const sidebarBoxAfter = await sidebar.boundingBox()
      expect(paneBoxAfter).not.toBeNull()
      expect(sidebarBoxAfter).not.toBeNull()
      expect(sidebarBoxAfter!.x).toBeGreaterThanOrEqual(paneBoxAfter!.x + paneBoxAfter!.width - 1)

      // 5. Submit a command whose rendered output does NOT appear verbatim in the command text.
      await page.setViewportSize({ width: 1280, height: 800 })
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
      if (originalTheme) {
        await setTheme(page, originalTheme).catch(() => undefined)
      }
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
