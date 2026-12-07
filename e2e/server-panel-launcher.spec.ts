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

// THE PANEL IS DAVISH'S (ADR-5pfm5ste), and this stand has no davish.
//
// What a person must still get is an answer and a working terminal: the tab
// says which thing is missing instead of drawing an empty list, the bootstrap
// method answers the same reason over the wire (with the sandbox tokens the
// frame will need), and closing the panel leaves the shell beside it alive.
test('the panel says davish is missing and leaving it does not close the terminal', async ({
  page,
}) => {
  test.setTimeout(180_000)
  const home = { root: mkdtempSync(join(tmpdir(), 'nocx-launcher-')) }
  // No NOCX_DAVISH_BIN and no davish on PATH: the state this build ships in on
  // a machine where nobody installed the panel.
  const backend = new VaultBackend(readStand().server, home)
  const farHome = join(home.root, 'ssh-home')
  mkdirSync(farHome, { recursive: true })
  const sshd = await startSshd({ home: farHome, cwd: farHome })
  try {
    // No davish on this stand: the empty string is the declared absence, not a
    // path that happens to be wrong.
    const endpoint = await backend.start({ NOCX_DAVISH_BIN: '' })
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await promptReady(page)
    await appReadyForInput(page)
    mkdirSync(join(backend.isolatedHome, '.ssh'), { recursive: true, mode: 0o700 })
    writeFileSync(join(backend.isolatedHome, '.ssh', 'known_hosts'), `${sshd.knownHosts}\n`)
    await recordHostMethod(page, endpoint, hostKeyFingerprint(sshd.knownHosts), 'raw')
    await rpc(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: 'launcher-host',
      options: { host: sshd.host, port: sshd.port, user: sshd.user, keyPath: sshd.userKey },
    })
    await page.keyboard.press('Control+Shift+P')
    await page.locator('.quick-connect__search input').fill('launcher-host')
    await expect(page.locator('.quick-connect__item', { hasText: 'launcher-host' })).toBeVisible()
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
    const terminalTab = page.locator('.nocx-tab[aria-selected="true"]')
    const terminalId = await terminalTab.getAttribute('data-pane-id')

    await page.locator('[data-module-row="services"] button', { hasText: 'Services' }).click()
    const panel = page.locator('[data-server-panel]')
    await expect(panel).toBeVisible()
    // An empty frame would read as "there are no services"; a reason is the
    // answer, and it is the one this build can give.
    await expect(panel).not.toContainText('No services')

    // The same verdict on the wire, with the tokens the frame element needs.
    //
    // The session is read from the backend, not from a DOM attribute: the panel
    // is bound to the session the tab was opened from, and the pane id the tab
    // carries is how `sessions.live` names it. A test that read the id off the
    // panel element would skip its own assertions the day that attribute moved
    // — which is exactly what it did before this line existed.
    const live = (await rpc(page, endpoint, 'sessions.live', {})) as {
      sessions: { sessionId: string; paneId: string | null }[]
    }
    const bound = live.sessions.find((s) => s.paneId === terminalId)
    expect(bound, 'the terminal tab has no live session behind it').toBeTruthy()
    const answer = (await rpc(page, endpoint, 'serverpanel.bootstrap', {
      sessionId: bound!.sessionId,
      module: 'services',
    })) as { reason?: string; sandbox?: string; url?: string }
    expect(answer).toMatchObject({ reason: 'davish not installed', sandbox: expect.any(String) })
    expect(answer.url ?? '').toBe('')

    // Leaving the panel must not close the terminal it was opened beside.
    await panel.getByRole('button', { name: 'Terminal' }).click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
    await page.keyboard.type('echo NOCXLAUNCH=$((4*9))')
    await page.keyboard.press('Enter')
    await expect
      .poll(
        async () => (await page.locator('.pane.active .terminal-live-grid').textContent()) ?? '',
        { timeout: 30_000 },
      )
      .toContain('NOCXLAUNCH=36')
  } finally {
    await backend.stop()
    await stopSshd(sshd)
    rmSync(home.root, { recursive: true, force: true })
  }
})
