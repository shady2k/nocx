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
    // The rail is visible for the local terminal too. Wait for the SSH pane
    // to own a connected session before opening Services from it.
    const sshPane = page.locator('.pane.active')
    await expect(sshPane.getByTestId('connection-head')).toHaveAttribute(
      'data-state',
      'connected',
      {
        timeout: 30_000,
      },
    )
    await expect(sshPane).toHaveAttribute('data-session-id', /\S+/)
    const sshSessionId = await sshPane.getAttribute('data-session-id')
    // The rail's Services launcher IS the entry point (nocx-y5jx1): no hub,
    // no popover — the button on the rail opens the panel's tab for the host
    // the active SSH terminal speaks for.
    await expect(page.locator('[data-server-module="services"]')).toBeVisible({ timeout: 30_000 })
    const terminalTab = page.locator('.nocx-tab[aria-selected="true"]')
    const terminalId = await terminalTab.getAttribute('data-pane-id')

    await page.locator('[data-server-module="services"]').click()
    const panel = page.locator('[data-server-panel]')
    await expect(panel).toBeVisible()
    // An empty frame would read as "there are no services"; a reason is the
    // answer, and it is the one this build can give.
    await expect(panel).not.toContainText('No services')

    // The same verdict on the wire, with the tokens the frame element needs.
    // The session is the panel's own identity, published on the element; an
    // assertion that reads it and then skips itself when it is absent is not an
    // assertion at all, which is what this block was before.
    expect(sshSessionId, 'the connected SSH pane carries no session').toBeTruthy()
    await expect(panel).toHaveAttribute('data-session-id', sshSessionId!)
    const answer = (await rpc(page, endpoint, 'serverpanel.bootstrap', {
      sessionId: sshSessionId,
      module: 'services',
    })) as { reason?: string; sandbox?: string; url?: string }
    expect(answer).toMatchObject({ reason: 'davish not installed', sandbox: expect.any(String) })
    expect(answer.url ?? '').toBe('')

    // Leaving the panel must not close the terminal it was opened beside. The
    // way back is the Page header's action (ALX-3237) and it is the only one:
    // with no component installed the body carries the install offer, whose own
    // answers are «Download and open» and «Cancel» (ALX-3251).
    await page.locator('.pane.active .ui-page').getByRole('button', { name: 'Terminal' }).click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
    // AND THE PAGE MUST BE ABLE TO TAKE TYPING, which is not the same fact as
    // "the tab is selected" (ALX-3211's CI run, 2026-12-08). The product's own
    // link to its backend can be between attempts for a moment — when it is,
    // the connection overlay owns the page and a keystroke reaches nothing —
    // and this test used to type straight into that window, losing its first
    // character while the rest arrived after the recovery. `appReadyForInput`
    // waits on the observable (that overlay is down) rather than on a
    // duration, so a link that really stays down fails here by name instead of
    // as a missing character. It is deliberately NOT `promptReady`: this pane
    // takes typing through the app's own key routing, not through editor
    // focus, and a guard that claimed focus would assert a policy the product
    // does not have.
    await appReadyForInput(page)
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
