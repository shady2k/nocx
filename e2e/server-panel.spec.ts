import { expect } from '@playwright/test'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  appReadyForInput,
  bindEndpoint,
  promptReady,
  standalone as test,
  VaultBackend,
} from './harness'
import { hostKeyFingerprint, recordHostMethod, rpc, startSshd, stopSshd } from './sshd-fixture'
import { readStand } from './stand'

test('Services keeps its host when switching tabs and leaves the terminal alive', async ({
  page,
}) => {
  test.setTimeout(180_000)
  const home = { root: mkdtempSync(join(tmpdir(), 'nocx-panel-')) }
  const backend = new VaultBackend(readStand().server, home)
  const farHome = join(home.root, 'ssh-home')
  mkdirSync(farHome, { recursive: true })
  const sshd = await startSshd({ home: farHome, cwd: farHome })
  try {
    const endpoint = await backend.start()
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await promptReady(page)
    await appReadyForInput(page)
    mkdirSync(join(backend.isolatedHome, '.ssh'), { recursive: true, mode: 0o700 })
    writeFileSync(join(backend.isolatedHome, '.ssh', 'known_hosts'), `${sshd.knownHosts}\n`)
    await recordHostMethod(page, endpoint, hostKeyFingerprint(sshd.knownHosts), 'raw')
    await rpc(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: 'panel-host',
      options: { host: sshd.host, port: sshd.port, user: sshd.user, keyPath: sshd.userKey },
    })
    await page.keyboard.press('Control+Shift+P')
    await page.locator('.quick-connect__search input').fill('panel-host')
    await expect(page.locator('.quick-connect__item', { hasText: 'panel-host' })).toBeVisible()
    await page.keyboard.press('Enter')
    await expect(page.locator('[data-server-hub]')).toBeVisible()
    await expect
      .poll(
        async () => {
          await page.locator('[data-server-hub]').click()
          const host = await page.locator('[data-server-host]').count()
          if (!host) await page.keyboard.press('Escape')
          return host
        },
        { timeout: 60_000 },
      )
      .toBe(1)
    const terminal = page.locator('.nocx-tab[aria-selected="true"]')
    const terminalId = await terminal.getAttribute('data-pane-id')
    await page.locator('[data-module-row="services"] button', { hasText: 'Services' }).click()
    const panel = page.locator('[data-server-panel]')
    await expect(panel).toContainText(`${sshd.user}@`)
    await expect(panel).toContainText('Services')
    await expect(panel).toContainText('Applet not installed')
    await panel.getByRole('button', { name: 'Terminal' }).click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
    await page.getByRole('tab', { name: /Services/ }).click()
    await expect(panel).toContainText(`${sshd.user}@`)
    await panel.getByRole('button', { name: 'Terminal' }).click()
    await page.keyboard.press('Control+Shift+P')
    await page.locator('.quick-connect__search input').fill('panel-host')
    await expect(page.locator('.quick-connect__item', { hasText: 'panel-host' })).toBeVisible()
    await page.keyboard.press('Enter')
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).not.toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
    await expect
      .poll(
        async () => {
          await page.locator('[data-server-hub]').click()
          const host = await page.locator('[data-server-host]').count()
          if (!host) await page.keyboard.press('Escape')
          return host
        },
        { timeout: 60_000 },
      )
      .toBe(1)
    await page.locator('[data-module-row="services"] button', { hasText: 'Services' }).click()
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(2)
    await expect(page.locator('.pane.active [data-server-panel]')).toContainText(`${sshd.user}@`)
    const panelTab = page.locator('.nocx-tab[aria-selected="true"]')
    await panelTab.locator('.ui-icon-button').click()
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(1)
    await page.getByRole('tab', { name: /Services/ }).click()
    await panel.getByRole('button', { name: 'Terminal' }).click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
  } finally {
    await backend.stop()
    await stopSshd(sshd)
    rmSync(home.root, { recursive: true, force: true })
  }
})
