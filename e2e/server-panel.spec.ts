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
  let holdOpen = false
  let disconnectOnOpen = false
  let interruptedOpen = false
  let sendOpen: (() => void) | undefined
  try {
    const endpoint = await backend.start()
    await bindEndpoint(page, endpoint)
    await page.routeWebSocket('**/session*', (socket) => {
      const server = socket.connectToServer()
      socket.onMessage((message) => {
        if (
          (holdOpen || disconnectOnOpen) &&
          typeof message === 'string' &&
          JSON.parse(message).method === 'open'
        ) {
          if (disconnectOnOpen) {
            disconnectOnOpen = false
            interruptedOpen = true
            socket.close({ code: 1011, reason: 'Interrupted terminal open' })
          } else {
            holdOpen = false
            sendOpen = () => server.send(message)
          }
          return
        }
        server.send(message)
      })
    })
    await page.goto('/')
    await promptReady(page)
    await appReadyForInput(page)
    const localTabId = await page
      .locator('.nocx-tab[aria-selected="true"]')
      .getAttribute('data-pane-id')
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
    // The rail's Services launcher IS the entry point (nocx-y5jx1): no hub,
    // no popover — the button on the rail opens the panel's tab for the host
    // the active SSH terminal speaks for.
    const terminal = page.locator('.nocx-tab[aria-selected="true"]')
    await expect(terminal).toContainText('panel-host')
    await expect(page.locator('.pane.active')).toHaveAttribute('data-session-id', /.+/)
    const terminalId = await terminal.getAttribute('data-pane-id')
    const services = page.locator('[data-server-module="services"]')
    await services.click()
    const panel = page.locator('[data-server-panel]')
    // The way back to the terminal is the Page HEADER's action (ALX-3237) and
    // it is the only one: the install offer answers «Download and open» and
    // «Cancel», so a Terminal button in the body would be a second control for
    // one outcome (ALX-3251). It is looked up on the active pane's page, not
    // inside the body.
    const backToTerminal = page
      .locator('.pane.active .ui-page')
      .getByRole('button', { name: 'Terminal' })
    // The Page header's meta line names the host; the machine a person names
    // lives one hover away on the same line.
    // The host line is the PAGE's `meta` slot, not the surface's body (ALX-3237).
    const header = page.locator('.server-panel__host')
    await expect(header).toContainText(sshd.host)
    // The host is the data attribute; the hover title is the MACHINE label
    // (`user@host`), which is the name a person recognises (ALX-3237).
    await expect(header).toHaveAttribute('data-server-host', sshd.host)
    await expect(header).toHaveAttribute('title', new RegExp(sshd.host.replace(/\./g, '\\.')))
    // A host with no panel component gets the install OFFER, not a dead end
    // (ALX-3251): the component is missing, and the tab is where a person can
    // ask for the signed download. The offer is drawn in the same Page body
    // every other state uses, so the panel's identity is unchanged.
    await expect(panel).toContainText('Install Server Panel component')
    await expect(panel).toContainText('Download and open')
    // A SECOND click on the rail's Services button while the panel tab is in
    // front must focus THAT tab, not ask the window's local machine (ALX-3495:
    // the panel answered no origin, so the click opened `Services · This
    // machine` beside the tab the person was looking at).
    const panelTabId = await page
      .locator('.nocx-tab[aria-selected="true"]')
      .getAttribute('data-pane-id')
    await page.locator('[data-server-module="services"]').click()
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(1)
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      panelTabId!,
    )
    await expect(page.locator('.pane.active .server-panel__host')).toHaveAttribute(
      'data-server-host',
      sshd.host,
    )
    // Every action here is the kit's `default`, never `ghost` (ALX-3494): a
    // ghost Cancel is a transparent word beside the primary it competes with,
    // which is the UI Kit violation the owner found on the candidate build.
    await expect(panel.getByRole('button', { name: 'Cancel' })).toHaveAttribute(
      'data-variant',
      'default',
    )

    // ── ANOTHER MODULE FROM THE SAME PANEL TAB IS FOR THAT TAB'S HOST ────
    // The rail's eighteen module rows open their module for the host the
    // panel in front is bound to (nocx-e6kmg.9, the whole catalogue's half of
    // ALX-3495). Without the origin, Docker clicked from `Services · host`
    // read the panel as a tab that speaks for no machine and opened
    // `Docker · This machine`.
    await page.locator('[data-server-module="docker"]').click()
    await expect(page.getByRole('tab', { name: /Docker/ })).toHaveCount(1)
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toContainText(
      `Docker · ${sshd.host}`,
    )
    await expect(page.locator('.pane.active .server-panel__host')).toHaveAttribute(
      'data-server-host',
      sshd.host,
    )
    // Clicking the SAME module again focuses the tab it already has, and the
    // Services tab is still beside it: a module is its own tab — the key is
    // `(session, module)` (design §3.1) — never a replacement for one, and
    // never a duplicate of itself.
    const dockerTabId = await page
      .locator('.nocx-tab[aria-selected="true"]')
      .getAttribute('data-pane-id')
    await page.locator('[data-server-module="docker"]').click()
    await expect(page.getByRole('tab', { name: /Docker/ })).toHaveCount(1)
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      dockerTabId!,
    )
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(1)
    await page.getByRole('tab', { name: /Services/ }).click()
    await expect(page.locator('.pane.active .server-panel__host')).toHaveAttribute(
      'data-server-host',
      sshd.host,
    )
    // The Docker tab goes away the way any tab does, and the rest of this
    // spec is about the ONE panel it opened first: closing it here keeps the
    // window in the state the remaining steps describe.
    await page
      .getByRole('tab', { name: /Docker/ })
      .getByRole('button', { name: 'Close tab' })
      .click()
    await expect(page.getByRole('tab', { name: /Docker/ })).toHaveCount(0)
    await backToTerminal.click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )
    await page.getByRole('tab', { name: /Services/ }).click()
    // The tab names the module and the host; the page's meta line names the
    // host alone (ALX-3237). Coming back to the tab must find the SAME host.
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toContainText(
      `Services · ${sshd.host}`,
    )
    await expect(header).toHaveAttribute('data-server-host', sshd.host)
    await backToTerminal.click()
    holdOpen = true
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
    // The tab is selected before its SSH session exists. Hold the real open
    // request so the click is made in that interval on a healthy WebSocket.
    await expect.poll(() => sendOpen).toBeDefined()
    await services.click()
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(1)
    await expect(terminal).toHaveAttribute('data-pane-id', secondTerminalId!)
    await expect(
      page.getByText('Try opening the panel again when the terminal is ready.'),
    ).toBeVisible()

    sendOpen!()
    const secondTerminal = page.locator('.pane.active')
    await expect(secondTerminal).toHaveAttribute('data-session-id', /.+/)
    const secondSessionId = await secondTerminal.getAttribute('data-session-id')
    await services.click()
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(2)
    await expect(page.locator('.pane.active [data-server-panel]')).toHaveAttribute(
      'data-session-id',
      secondSessionId!,
    )
    await expect(page.locator('.pane.active .server-panel__host')).toContainText(sshd.host)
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
    await backToTerminal.click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toHaveAttribute(
      'data-pane-id',
      terminalId!,
    )

    // Settings has no session of its own. With only SSH terminals left,
    // Services asks for a local terminal before it can open the panel.
    await page.keyboard.press('Meta+,')
    const selectedTab = page.locator('.nocx-tab[aria-selected="true"]')
    await expect(selectedTab).toContainText('Settings')
    const originalLocalTab = page.locator(`.nocx-tab[data-pane-id="${localTabId!}"]`)
    await originalLocalTab.getByRole('button', { name: 'Close tab' }).click()
    await expect(originalLocalTab).toHaveCount(0)
    await expect(selectedTab).toContainText('Settings')

    disconnectOnOpen = true
    await services.click()
    await expect.poll(() => interruptedOpen).toBe(true)
    await expect(
      page.getByText(
        'The nocx backend is disconnected. Try opening the panel after it reconnects.',
      ),
    ).toBeVisible()
    await appReadyForInput(page)
    await expect(page.getByRole('tab', { name: /Services/ })).toHaveCount(1)
  } finally {
    await backend.stop()
    await stopSshd(sshd)
    rmSync(home.root, { recursive: true, force: true })
  }
})
