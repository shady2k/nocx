import { execFileSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  appReadyForInput,
  bindResolvableEndpoint,
  documentDir,
  expect,
  openControlPlane,
  standalone,
  VaultBackend,
} from './harness'
import { createHomeIsolation } from './home-isolation'
import { readStand } from './stand'

const test = standalone.extend<{
  legacyProfile: {
    open(): Promise<void>
    restart(): Promise<void>
  }
}>({
  legacyProfile: async ({ page }, use) => {
    const root = mkdtempSync(join(tmpdir(), 'nocx-c4b-upgrade-'))
    const backend = new VaultBackend(readStand().server, { root })
    try {
      const { isolatedHome } = createHomeIsolation({ inheritedEnv: {}, root })
      const config = documentDir(isolatedHome)
      mkdirSync(config, { recursive: true })
      writeFileSync(
        join(config, 'settings.json'),
        JSON.stringify({
          schemaVersion: 1,
          values: { 'tab.placement': 'vertical', 'restore.onStartup': true },
          secretRefs: {},
        }),
      )
      writeFileSync(
        join(config, 'uistate.json'),
        JSON.stringify({ schemaVersion: 2, sidebar: { width: 304 } }),
      )
      execFileSync('git', ['init', '--quiet', '--initial-branch=main'], { cwd: isolatedHome })
      writeFileSync(join(isolatedHome, '.git', 'info', 'exclude'), '.*\n')
      writeFileSync(join(isolatedHome, 'server.txt'), 'Fixture for the Git panel\n')
      let endpoint = await backend.start()
      const wire = await openControlPlane(endpoint.port, endpoint.token)
      try {
        await wire.call('profiles.create', {
          type: 'ssh',
          name: 'build-02',
          options: { host: 'build-02.example.test', user: 'dev' },
        })
      } finally {
        wire.close()
      }
      await bindResolvableEndpoint(page, async () => ({
        ok: true,
        host: '127.0.0.1',
        ...endpoint,
        kind: '',
        message: '',
        remedy: '',
      }))
      await use({
        async open() {
          await page.goto('/')
          await appReadyForInput(page)
        },
        async restart() {
          await page.goto('about:blank')
          backend.stop()
          endpoint = await backend.start()
        },
      })
    } finally {
      backend.stop()
      rmSync(root, { recursive: true, force: true })
    }
  },
})

test('C4b restores the top bar when an old profile has vertical tabs', async ({
  page,
  legacyProfile,
}) => {
  const topBar = page.locator('#tabbar')
  for (const launch of ['upgrade', 'restart']) {
    await test.step(launch, async () => {
      await legacyProfile.open()
      await expect(topBar.getByRole('button', { name: 'Toggle catalog sidebar' })).toBeVisible()
      await expect(topBar.getByRole('tab').first()).toBeVisible()
      await expect(topBar.getByRole('button', { name: /Commands/ })).toBeVisible()
      await expect(topBar.getByRole('button', { name: 'Toggle inspector sidebar' })).toBeVisible()
      await expect(topBar.getByRole('button', { name: 'Panels', exact: true })).toBeVisible()
      await expect(page.locator('#vertical-tabstrip')).toHaveCount(0)
    })
    if (launch === 'upgrade') await legacyProfile.restart()
  }
  await page.keyboard.press('ControlOrMeta+k')
  await page.getByRole('option', { name: 'Settings Command', exact: true }).click()
  await expect(page.locator('.ui-grouped-nav')).toBeVisible()
})

for (const theme of ['graphite', 'light']) {
  for (const viewport of [
    { width: 1440, height: 900 },
    { width: 390, height: 844 },
  ]) {
    test(`C4b ${theme} at ${viewport.width} px`, async ({ page, legacyProfile }, testInfo) => {
      await page.setViewportSize(viewport)
      await legacyProfile.open()
      if (theme === 'light') {
        await page.keyboard.press('ControlOrMeta+,')
        await page.locator('.ui-grouped-nav__item[data-item="Interface"] button').click()
        await page.locator('[data-key="ui.theme"] select').selectOption('light')
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
        await page.keyboard.press('ControlOrMeta+w')
      }
      const composer = page.locator('.pane.active .ui-composer-frame')
      const topBar = page.locator('#tabbar')
      await expect(composer.getByRole('radio', { name: 'Run', exact: true })).toBeChecked()
      await expect(composer.getByRole('radio', { name: 'Ask', exact: true })).toBeVisible()
      await expect(composer.locator('[data-composer-target]')).toContainText('LOCAL')
      await expect(topBar).toHaveCSS('height', '50px')
      const activeTab = topBar.getByRole('tab', { selected: true })
      await expect(activeTab.locator('.nocx-tab-title')).toHaveText('~')
      await expect(activeTab.locator('.nocx-tab-title')).toBeInViewport({ ratio: 1 })
      await expect(activeTab.locator('.nocx-tab-status')).toBeInViewport({ ratio: 1 })
      await expect(activeTab.getByRole('button', { name: 'Close tab' })).toBeInViewport({
        ratio: 1,
      })
      await expect(topBar.locator('.tabs-container')).toHaveCSS('mask-image', 'none')
      if (viewport.width === 1440) {
        await expect(activeTab).toHaveCSS('min-width', '184px')
      }
      const context = page.locator('#context-bar')
      const git = context.getByRole('button', { name: /^Git/ })
      await git.click()
      await expect(page.locator('#sidebar')).toBeVisible()
      const ports = context.getByRole('button', { name: /Ports/ })
      await expect(ports).toBeInViewport({ ratio: 1 })
      await ports.click({ trial: true })
      await page.screenshot({ path: testInfo.outputPath(`${theme}-${viewport.width}-git.png`) })
      await topBar.getByRole('button', { name: 'Panels', exact: true }).click()
      const panels = page.getByRole('menu')
      await expect(panels.getByText('~ · LOCAL', { exact: true })).toBeVisible()
      await expect(panels.getByRole('menuitem', { name: 'Git', exact: true })).toHaveAttribute(
        'aria-current',
        'true',
      )
      await page.screenshot({ path: testInfo.outputPath(`${theme}-${viewport.width}-panels.png`) })
    })
  }
}
