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
    const header = panel.locator('.server-panel__header span')
    // The visible header names the module and the host; `user@host` is the
    // tooltip, per server-panel-ux.md §3.1 — a bare host stays readable and the
    // machine a person names lives one hover away.
    await expect(header).toContainText(`Services · ${sshd.host}`)
    await expect(header).toHaveAttribute('title', new RegExp(`${sshd.user}@`))
    await expect(panel).toContainText('davish not installed')
    await panel.getByRole('button', { name: 'Terminal' }).click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
    await page.getByRole('tab', { name: /Services/ }).click()
    await expect(header).toContainText(`Services · ${sshd.host}`)
    await panel.getByRole('button', { name: 'Terminal' }).click()
    await page.keyboard.press('Control+Shift+P')
    await page.locator('.quick-connect__search input').fill('panel-host')
    await expect(page.locator('.quick-connect__item', { hasText: 'panel-host' })).toBeVisible()
    await page.keyboard.press('Enter')
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).not.toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
    const secondTerminalId = await page
      .locator('.nocx-tab[aria-selected="true"]')
      .getAttribute('data-pane-id')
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
    await expect(
      page.locator('.pane.active [data-server-panel] .server-panel__header span'),
    ).toContainText(`Services · ${sshd.host}`)
    const panelTab = page.locator('.nocx-tab[aria-selected="true"]')
    await panelTab.locator('.ui-icon-button').click()
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(1)

    // Closing that panel must leave ITS terminal working, not merely present:
    // the second session's shell still answers on the same tab.
    await page.locator(`.nocx-tab[data-pane-id="${secondTerminalId!}"]`).click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      secondTerminalId!,
    )
    // The same blind spot the launcher spec closed (ALX-3211's CI run): a page
    // whose own backend link is being re-established takes no typing at all,
    // whatever the tab strip says.
    await appReadyForInput(page)
    await page.keyboard.type('echo NOCXSECOND=$((6*7))')
    await page.keyboard.press('Enter')
    await expect
      .poll(
        async () => (await page.locator('.pane.active .terminal-live-grid').textContent()) ?? '',
        { timeout: 30_000 },
      )
      .toContain('NOCXSECOND=42')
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
