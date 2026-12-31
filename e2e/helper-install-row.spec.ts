/**
 * A cold Helper-mode open shows an ordinary shell while the helper prepares.
 * The paced upload exposes one Operations row with progress and no Cancel
 * (ADR-tyekqwf3). An already open pane still runs commands. Releasing the
 * upload lets the untouched pane switch quietly to blocks (ADR-1r60y0bm).
 */
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import type { Page } from '@playwright/test'

import type { LayoutReadResult } from '../frontend/src/generated/layout.read'
import type { OperationRow } from '../frontend/src/generated/operation.row'
import type { PaneConnection } from '../frontend/src/generated/pane.connection'
import type { SessionsInventoryResult } from '../frontend/src/generated/sessions.inventory'

import {
  expect,
  test,
  appReadyForInput,
  openControlPlane,
  promptReady,
  promptReadyForOpenedShell,
  type BackendEndpoint,
  resolveBackend,
  showSidebarView,
} from './harness'
import { rpc, startSshd, stopSshd, type SshdFixture } from './sshd-fixture'
import { readStand } from './stand'

const PROFILE_PREFIX = 'e2e-helper-install-row-'
const INSTALL_SENTENCE = 'Installing the helper on this host'
const PANE = '.pane.active'

/** A visible file in the fixture's home, so the Files panel has something to
 *  list without relying on dotfiles. */
const MARKER = 'install-row-marker.txt'

/** The upload rate the fixture reads at until the release file exists. The
 *  helper artifact crosses this link; this is slow enough for the assertions
 *  and fast enough that the spec is still one page of work. */
const PACED_BYTES_PER_SECOND = 400_000

interface Fixture {
  sshd: SshdFixture
  home: string
  release: string
}

async function startFixture(): Promise<Fixture> {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-install-row-'))
  const home = path.join(root, 'home')
  mkdirSync(home, { recursive: true })
  writeFileSync(path.join(home, MARKER), 'a file the far side holds\n')
  const release = path.join(root, 'release-install')
  const sshd = await startSshd({
    home,
    cwd: home,
    slowSftp: { until: release, bytesPerSecond: PACED_BYTES_PER_SECOND },
  })
  return { sshd, home, release }
}

/** The fixture's host key, in the backend's own known_hosts. REPLACED, not
 *  appended: each spawn mints fresh keys. */
function trustHostKey(fixture: Fixture): void {
  const sshDir = path.join(readStand().home, '.ssh')
  mkdirSync(sshDir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(sshDir, 'known_hosts'), fixture.sshd.knownHosts + '\n')
}

/** Put the saved connection in the palette and press Enter. */
async function openFromPalette(page: Page, name: string): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator('.quick-connect__search input')
  await expect(search).toBeVisible()
  await search.fill(name)
  await expect(page.locator('.quick-connect__item', { hasText: name })).toBeVisible({
    timeout: 10_000,
  })
  await page.keyboard.press('Enter')
}

/**
 * The FIRST open: the connect-time ask (ADR-0069), with the host key already
 * trusted so the only question left is the method. Helper is chosen and
 * confirmed, which lets the connection install before the pane opens.
 */
async function openProfileAnsweringMethod(page: Page, name: string): Promise<void> {
  await openFromPalette(page, name)
  const dialog = page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' })
  await expect(dialog).toBeVisible({ timeout: 30_000 })
  await dialog.getByRole('radio', { name: 'Helper' }).click()
  await dialog.getByRole('button', { name: 'Continue' }).click()
  await expect(dialog).not.toBeVisible()
}

/** The installed helper forks the SSH host's PTY itself. Its own launch
 * record identifies the shell and shows that it started inside the fixture. */
async function remoteOwner(page: Page, endpoint: BackendEndpoint, home: string) {
  await expect(page.locator(PANE).getByTestId('connection-head')).toHaveAttribute(
    'data-helper',
    'serving',
  )
  await expect(page.locator(PANE)).toHaveAttribute('data-session-id', /.+/)
  const session = await page.locator(PANE).getAttribute('data-session-id')
  const inventory = await rpc<SessionsInventoryResult>(page, endpoint, 'sessions.inventory', {})
  const entry = inventory.sessions.find((row) => row.hostSessionId.session === session)
  if (entry?.launch === undefined) throw new Error(`no helper-owned PTY for ${session}`)
  expect(entry.launch.cwd).toBe(home)
  expect(entry.launch.pid).toBeGreaterThan(0)
  expect(entry.remoteLaunch).toBeUndefined()
  return entry.hostSessionId
}

async function runCommand(page: Page, command: string, output: string): Promise<void> {
  await page.locator(`${PANE} .nocx-editor-input`).click()
  await promptReady(page)
  await page.keyboard.type(command)
  await page.keyboard.press('Enter')
  await expect(page.locator(`${PANE} .cmd-output`).filter({ hasText: output })).toBeVisible({
    timeout: 20_000,
  })
}

test.use({ viewport: { width: 1280, height: 800 } })

test('one install row tracks the wait for the first remote shell', async ({ page }) => {
  test.setTimeout(240_000)
  const fixture = await startFixture()
  const name = `${PROFILE_PREFIX}${Date.now()}`
  let profileId: string | null = null
  const operations: OperationRow[] = []
  const connections = new Map<string, PaneConnection>()
  page.on('websocket', (socket) => {
    socket.on('framereceived', ({ payload }) => {
      if (typeof payload !== 'string') return
      const frame = JSON.parse(payload) as
        | { method: 'operation.row'; params: OperationRow }
        | { method: 'pane.connection'; params: PaneConnection }
      if (frame.method === 'operation.row') operations.push(frame.params)
      if (frame.method === 'pane.connection') connections.set(frame.params.paneId, frame.params)
    })
  })
  try {
    trustHostKey(fixture)
    await page.goto('/')
    await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 15_000 })
    await appReadyForInput(page)
    const endpoint = await resolveBackend(page)
    await promptReady(page)
    const tabs = page.locator('.nocx-tab')
    const localTab = tabs.first()
    const localSession = await page.locator(PANE).getAttribute('data-session-id')
    if (localSession === null) throw new Error('the local pane has no session')

    const created = await rpc<{ id?: string }>(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name,
      options: {
        host: '127.0.0.1',
        port: Number(fixture.sshd.port),
        user: fixture.sshd.user,
        keyPath: fixture.sshd.userKey,
        // No method record: Auto asks, and the ask is the dialog below.
      },
    })
    profileId = created.id ?? null
    expect(profileId).not.toBeNull()

    await openProfileAnsweringMethod(page, name)
    await expect(tabs).toHaveCount(2, { timeout: 30_000 })
    const remoteTab = tabs.getByText(name, { exact: false })
    const activePane = page.locator(PANE)
    await expect(activePane).toHaveAttribute('data-pane-wire-id', /.+/)
    const wireId = await activePane.getAttribute('data-pane-wire-id')
    if (wireId === null) throw new Error('the opening SSH pane has no wire id')
    const firstPane = page.locator(`${PANE}[data-pane-wire-id="${wireId}"]`)
    await expect.poll(() => connections.get(wireId)?.transport.state).toBe('connected')
    await expect(firstPane.getByTestId('connection-head')).toHaveAttribute(
      'data-attempt',
      /^plain:/,
    )
    await expect(firstPane).toHaveAttribute('data-session-id', /.+/)

    // THE ROW. It names the catalogue's sentence because it is the row for
    // this attempt, and nothing else in the product says that sentence.
    await showSidebarView(page, 'operations')
    const row = page.locator('.ui-operation-row').filter({ hasText: INSTALL_SENTENCE })
    await expect(row).toHaveCount(1, { timeout: 30_000 })
    // Exactly one row: the install is one attempt on one connection, and a
    // second row for the same work would be a second attempt.
    await expect(page.locator('.ui-operation-row')).toHaveCount(1)
    // Progress is drawable because the copy declares its size.
    await expect(row.locator('.ui-operation-row__percent')).toBeVisible()
    // AND NO CANCEL: stopping this work is the connection's decision, not a
    // press on a row (ADR-tyekqwf3).
    await expect(page.getByRole('button', { name: `Cancel ${INSTALL_SENTENCE}` })).toHaveCount(0)

    await expect
      .poll(() =>
        operations.some((op) => op.event === 'progress' && op.stage === 'copying' && op.done > 0),
      )
      .toBe(true)

    const firstSession = await firstPane.getAttribute('data-session-id')
    if (firstSession === null) throw new Error('the ordinary SSH pane has no session')
    // The ordinary pane is open. The already running local session keeps its
    // original identity and round-trips input while the separate copy runs.
    await localTab.click()
    await expect(page.locator(PANE)).toHaveAttribute('data-session-id', localSession)
    await runCommand(page, 'echo INSTALL-RUNNING-$((6*7))', 'INSTALL-RUNNING-42')
    await remoteTab.click()
    await expect(firstPane).toHaveAttribute('data-pane-wire-id', wireId)
    await showSidebarView(page, 'operations')
    await expect(row).toHaveCount(1)
    await expect(firstPane).toHaveAttribute('data-session-id', firstSession)
    expect(connections.get(wireId)?.transport.state).toBe('connected')

    writeFileSync(fixture.release, '')
    await expect(row).toHaveCount(0, { timeout: 120_000 })
    await expect(page.getByTestId('operations-panel')).toContainText('Nothing is running')
    await expect(page.locator('.ui-operation-row')).toHaveCount(0)

    await expect(firstPane.getByTestId('connection-head')).toHaveAttribute(
      'data-attempt',
      'integrated:none',
      { timeout: 60_000 },
    )
    await expect(firstPane).not.toHaveAttribute('data-session-id', firstSession)
    const switched = await remoteOwner(page, endpoint, fixture.home)
    expect(switched.session).not.toBe(firstSession)

    await openFromPalette(page, name)
    await expect(tabs).toHaveCount(3, { timeout: 30_000 })
    await expect(tabs.last()).toHaveAttribute('aria-selected', 'true')
    await promptReadyForOpenedShell(page)
    const reopened = await remoteOwner(page, endpoint, fixture.home)
    expect(reopened.session).not.toBe(switched.session)
    await runCommand(page, 'echo INSTALL-DONE-$((2121*2))', 'INSTALL-DONE-4242')
    await expect(
      page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' }),
    ).toHaveCount(0)
    await showSidebarView(page, 'files')
    await expect(
      page.locator('[data-testid="files-panel"] .ui-tree-row', { hasText: MARKER }),
    ).toBeVisible({ timeout: 60_000 })
    await showSidebarView(page, 'operations')
    await expect(
      page.locator('.ui-operation-row').filter({ hasText: INSTALL_SENTENCE }),
    ).toHaveCount(0)
    await expect(page.locator('.ui-operation-row')).toHaveCount(0)
    const starts = operations.filter((op) => op.event === 'started')
    expect(new Set(starts.map((op) => op.operationId)).size).toBe(1)
    expect(operations.filter((op) => op.event === 'ended').map((op) => op.operationId)).toEqual([
      starts[0].operationId,
    ])
  } finally {
    try {
      if (profileId !== null) {
        const { port, token } = readStand()
        const wire = await openControlPlane(port, token)
        try {
          // Close the tabs while their helper is reachable. The next test
          // shares the backend, and inventory also queries retained helpers.
          const { panes } = (await wire.call('layout.read', {})) as LayoutReadResult
          const tabIds = new Set(
            panes.filter((pane) => pane.profileId === profileId).map((pane) => pane.tabId),
          )
          for (const id of tabIds) {
            await wire.call('tabs.close', { id })
          }
          await wire.call('profiles.delete', { id: profileId })
        } finally {
          wire.close()
        }
      }
    } finally {
      await stopSshd(fixture.sshd)
      rmSync(path.dirname(fixture.home), { recursive: true, force: true })
    }
  }
})
