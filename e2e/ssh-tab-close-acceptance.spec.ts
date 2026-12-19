import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import {
  bindEndpoint,
  endDaemonsUnder,
  expect,
  openHelperPaneAfterServing,
  promptReady,
  promptReadyForOpenedShell,
  resolveBackend,
  standalone as test,
  VaultBackend,
  type Page,
} from './harness'
import {
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
  type SshdFixture,
} from './sshd-fixture'
import { readStand } from './stand'

const TAB = '.nocx-tab'

async function command(page: Page, text: string, marker: string): Promise<string> {
  const pane = page.locator('.pane.active')
  const editor = pane.locator('.nocx-editor-input')
  await expect(editor).toBeVisible({ timeout: 120_000 })
  await editor.click()
  await editor.pressSequentially(text)
  await editor.press('Enter')
  const block = pane.locator('.cmd-block', { hasText: text }).first()
  const output = block.locator(':scope > .cmd-output')
  await expect(output).toContainText(marker, { timeout: 60_000 })
  if (text.includes('tty')) await expect(output).toContainText(/\/dev\/\S+/, { timeout: 60_000 })
  return (await output.textContent()) ?? ''
}

async function closeTab(page: Page, id: string): Promise<void> {
  const tab = page.locator(`${TAB}[data-pane-id="${id}"]`)
  await tab.hover()
  await tab.getByRole('button', { name: 'Close tab', exact: true }).click()
  await expect(tab).toHaveCount(0, { timeout: 30_000 })
}

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ESRCH') return false
    throw error
  }
}

for (const method of ['helper', 'script'] as const) {
  test(`duplicate SSH sessions close independently (${method})`, async ({ page }) => {
    test.setTimeout(240_000)
    const root = realpathSync.native(
      mkdtempSync(path.join(process.platform === 'darwin' ? '/tmp' : tmpdir(), 'ncx-close-')),
    )
    const remoteHome = path.join(root, 'r')
    const backend = new VaultBackend(readStand().server, { root: path.join(root, 'v') })
    let fixture: SshdFixture | undefined
    let isolatedHome = ''
    try {
      mkdirSync(remoteHome, { recursive: true, mode: 0o700 })
      mkdirSync(path.join(root, 'v'), { recursive: true, mode: 0o700 })
      const endpoint = await backend.start()
      isolatedHome = backend.isolatedHome
      fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
      const sshDir = path.join(isolatedHome, '.ssh')
      mkdirSync(sshDir, { recursive: true, mode: 0o700 })
      writeFileSync(path.join(sshDir, 'known_hosts'), `${fixture.knownHosts}\n`)
      await bindEndpoint(page, endpoint)
      await page.goto('/')
      await promptReady(page)
      const info = await resolveBackend(page)
      const name = `close-${method}-${Date.now()}`
      await rpc(page, info, 'profiles.create', {
        type: 'ssh',
        name,
        options: {
          host: fixture.host,
          port: fixture.port,
          user: fixture.user,
          keyPath: fixture.userKey,
        },
      })
      await recordHostMethod(page, info, hostKeyFingerprint(fixture.knownHosts), method)
      await page.keyboard.press('Control+Shift+P')
      const search = page.locator('.quick-connect__search input')
      await expect(search).toBeVisible()
      await search.fill(name)
      await expect(page.locator('.quick-connect__item', { hasText: name })).toBeVisible()
      await page.keyboard.press('Enter')
      await expect(page.locator(TAB)).toHaveCount(2, { timeout: 120_000 })
      if (method === 'helper') {
        // The cold tab may use an ordinary PTY while the helper installs.
        // Duplicate from a fresh tab whose shell is owned by the ready helper.
        await openHelperPaneAfterServing(page, name)
      }
      const source = page.locator(`${TAB}[aria-selected="true"]`)
      const sourceId = (await source.getAttribute('data-pane-id'))!
      const first = await command(page, 'echo SOURCE-A; echo SHELLA=$$; tty', 'SOURCE-A')
      const sourcePid = Number(/SHELLA=(\d+)/.exec(first)?.[1])
      expect(sourcePid).toBeGreaterThan(0)
      const sourceSession = await page.locator('.pane.active').getAttribute('data-session-id')
      await source.click({ button: 'right' })
      await page.locator('.ui-context-menu__item', { hasText: 'Duplicate' }).first().click()
      await expect(page.locator(TAB)).toHaveCount(3, { timeout: 120_000 })
      if (method === 'helper') await promptReadyForOpenedShell(page)
      const copyId = (await page
        .locator(`${TAB}[aria-selected="true"]`)
        .getAttribute('data-pane-id'))!
      expect(copyId).not.toBe(sourceId)
      const copy = await command(page, 'echo COPY-B; echo SHELLB=$$; tty', 'COPY-B')
      const copyPid = Number(/SHELLB=(\d+)/.exec(copy)?.[1])
      expect(copyPid).toBeGreaterThan(0)
      expect(copyPid).not.toBe(sourcePid)
      const copySession = await page.locator('.pane.active').getAttribute('data-session-id')
      expect(sourceSession).toBeTruthy()
      expect(copySession).toBeTruthy()
      expect(copySession).not.toBe(sourceSession)
      const ttyA = /\/dev\/\S+/.exec(first)?.[0]
      const ttyB = /\/dev\/\S+/.exec(copy)?.[0]
      expect(ttyA).toBeTruthy()
      expect(ttyB).toBeTruthy()
      expect(ttyB).not.toBe(ttyA)
      await closeTab(page, copyId)
      await expect.poll(() => alive(copyPid), { timeout: 30_000 }).toBe(false)
      await expect(page.getByText('Could not end the session', { exact: false })).toHaveCount(0)
      await expect(page.locator(`${TAB}[data-pane-id="${copyId}"]`)).toHaveCount(0)
      await page.locator(`${TAB}[data-pane-id="${sourceId}"]`).click()
      expect(alive(sourcePid)).toBe(true)
      await command(page, 'echo SOURCE-A-AFTER-CLOSE', 'SOURCE-A-AFTER-CLOSE')
      await expect(page.locator(TAB)).toHaveCount(2)
      await closeTab(page, sourceId)
      await expect.poll(() => alive(sourcePid), { timeout: 30_000 }).toBe(false)
      await expect(page.locator(TAB)).toHaveCount(1)
      await expect(page.getByText('Could not end the session', { exact: false })).toHaveCount(0)
      await expect(
        page.locator(`${TAB}[data-pane-id="${sourceId}"], ${TAB}[data-pane-id="${copyId}"]`),
      ).toHaveCount(0)
    } finally {
      backend.stop()
      if (fixture) await stopSshd(fixture)
      if (isolatedHome) await endDaemonsUnder(isolatedHome)
      await endDaemonsUnder(remoteHome)
      rmSync(root, { recursive: true, force: true, maxRetries: 20, retryDelay: 100 })
    }
  })
}
