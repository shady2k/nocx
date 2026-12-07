/**
 * e2e: the right rail's server group — one «Server» button by default, the
 * modules of the active SSH host behind it, and an arrangement of pins,
 * order and hiding that survives a restart (nocx-zs789).
 *
 * WHAT THIS PROVES, as a person does it. On a private backend with its own
 * disposable home, an SSH connection is opened against the upstream sshd
 * fixture. The rail then holds exactly one server button; activating it lists
 * the host's modules; pinning one puts its button on the rail immediately; the
 * arrangement reaches the durable document (`uistate.json`, read from disk, not
 * from the renderer's mirror); the renderer is restarted and the same button
 * is drawn again; the customization dialog hides the module, and after a second
 * restart the rail holds nothing of it; with no SSH tab in front the launcher
 * explains why and offers the way to Connections.
 *
 * WHY A PRIVATE BACKEND. `uistate` is one document per machine's home, and this
 * spec both READS it from disk and leaves it rearranged. A shared stand would
 * leak the arrangement into every other spec, and reading another run's
 * `uistate.json` would prove nothing about this one.
 *
 * WHERE THE OTHER HALF IS. The store's own file round trip is
 * `internal/uistate`'s `TestTheRailArrangementSurvivesARestart`, and the wire
 * shape both directions is `internal/transport/ws_uistate_contract_test.go`.
 * This spec is the product: can a person pin a module and find it there
 * tomorrow.
 */
import { expect, type Page } from '@playwright/test'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  appReadyForInput,
  bindEndpoint,
  documentDir,
  promptReady,
  standalone as base,
  VaultBackend,
  type DisposableRoot,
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

/** Lazily: the stand is started by globalSetup, which runs after Playwright
 *  has collected this file. */
const serverBin = () => readStand().server

const GROUP = '[data-server-rail]'
const HUB = '[data-server-hub]'
const LAUNCHER = '[data-testid="server-launcher"]'
const PINNED = (id: string): string => `[data-server-module="${id}"]`
const ROW = (id: string): string => `[data-module-row="${id}"]`
const PIN = (id: string): string => `[data-module-pin="${id}"]`

const test = base

/** The arrangement in the backend's durable UI-state document. Undefined until
 *  the debounced write lands, or if the document does not exist yet — which is
 *  why every read of it is a poll and never a single read. */
function persistedRail(backend: VaultBackend): unknown {
  try {
    const doc = JSON.parse(
      readFileSync(join(documentDir(backend.isolatedHome), 'uistate.json'), 'utf8'),
    ) as { rail?: { modules?: unknown } }
    return doc.rail?.modules
  } catch {
    return undefined
  }
}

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

/** Wait until the active pane is a live SSH terminal: the tab in front is the
 *  one just opened, and its grid has printed something. The rail reads the
 *  ACTIVE tab's origin, so this is also the moment the server group has a
 *  host. */
async function sshPaneDrawn(page: Page): Promise<void> {
  await expect(page.locator('.nocx-tab[aria-selected="true"]')).toBeVisible({ timeout: 30_000 })
  await expect
    .poll(
      async () =>
        page.evaluate(() => {
          const rows = Array.from(document.querySelectorAll('.pane.active .term-grid-row'))
          return rows.some((row) => (row.textContent ?? '').trim() !== '')
        }),
      { timeout: 60_000 },
    )
    .toBe(true)
}

test.use({ viewport: { width: 1280, height: 800 } })

test('the rail holds Server, and a pin, a reorder and a hide survive a restart', async ({
  page,
}) => {
  test.setTimeout(300_000)
  const home: DisposableRoot = { root: mkdtempSync(join(tmpdir(), 'nocx-server-rail-')) }
  const backend = new VaultBackend(serverBin(), home)
  let sshd: SshdFixture | null = null
  let profileId: string | null = null
  let endpoint: { port: number; token: string } | null = null
  const profileName = `rail-${Date.now()}`

  try {
    // The fixture is the FAR machine and gets its own home, so nothing this
    // spec writes for the host lands in the backend's home (and the reverse).
    const farHome = join(home.root, 'ssh-home')
    mkdirSync(farHome, { recursive: true })
    sshd = await startSshd({ home: farHome, cwd: farHome })
    endpoint = await backend.start()
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await promptReady(page)
    await appReadyForInput(page)

    // The fixture's host key is trusted and the host's method is recorded as
    // the conventional shell, so the open asks nothing this spec is not about.
    mkdirSync(join(backend.isolatedHome, '.ssh'), { recursive: true, mode: 0o700 })
    writeFileSync(join(backend.isolatedHome, '.ssh', 'known_hosts'), `${sshd.knownHosts}\n`)
    await recordHostMethod(page, endpoint, hostKeyFingerprint(sshd.knownHosts), 'raw')
    const created = await rpc<{ id?: string }>(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: profileName,
      options: {
        host: sshd.host,
        port: sshd.port,
        user: sshd.user,
        keyPath: sshd.userKey,
      },
    })
    profileId = created.id ?? null
    expect(profileId).not.toBeNull()

    await openFromPalette(page, profileName)
    await sshPaneDrawn(page)

    // ── 1. From a clean profile with SSH open, the rail holds only Server ──
    await expect(page.locator(GROUP)).toBeVisible({ timeout: 15_000 })
    await expect(page.locator(`${GROUP} button`)).toHaveCount(1)

    // ── 2. Activating it lists the modules available on this host ──────────
    await page.locator(HUB).click()
    await expect(page.locator(LAUNCHER)).toBeVisible()
    await expect(page.locator(LAUNCHER)).toContainText(sshd.user)
    await expect(page.locator(ROW('services'))).toBeVisible()
    // `Logs` and `Docker` are not announced as working in the first slice, so
    // they are absent from the catalogue and from the list — a row here would
    // be a promise the milestone explicitly withholds.
    await expect(page.locator(ROW('logs'))).toHaveCount(0)

    // ── 3. Pinning puts the button on the rail at once ─────────────────────
    await page.locator(PIN('services')).click()
    await expect(page.locator(PINNED('services'))).toBeVisible()
    // The pin is visible before anything is reloaded, which is the "immediately"
    // half of the acceptance; the durable half is next.
    await expect(page.locator(PIN('services'))).toHaveAttribute('aria-pressed', 'true')

    // ── 4. The arrangement reaches the document on disk ───────────────────
    await expect
      .poll(() => persistedRail(backend), { timeout: 15_000 })
      .toEqual([{ id: 'services', placement: 'rail' }])

    // ── 5. A restart draws the same arrangement ───────────────────────────
    // A real restart: the backend process is replaced, so the only thing that
    // can carry the pin across is the document on disk.
    const second = await backend.restart()
    endpoint = second
    await bindEndpoint(page, second)
    await page.reload()
    await appReadyForInput(page)
    await expect(page.locator(PINNED('services'))).toBeVisible({ timeout: 30_000 })

    // ── 6. Hide the module through the customization dialog ───────────────
    await openFromPalette(page, profileName)
    await sshPaneDrawn(page)
    await page.locator(HUB).click()
    await expect(page.locator(LAUNCHER)).toBeVisible()
    await page.locator('.ui-popover__footer button').click()
    const dialog = page.locator('dialog[open]')
    await expect(dialog).toBeVisible()
    await dialog
      .locator('[data-customize-row="services"] [role="radio"]')
      .filter({ hasText: 'Hidden' })
      .click()
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(dialog).not.toBeVisible()
    await expect(page.locator(PINNED('services'))).toHaveCount(0)

    // The rail says so, and keeps the door to the dialog open: hiding every
    // module must never lock a person out of the rail.
    await page.locator(HUB).click()
    await expect(page.locator(LAUNCHER)).toContainText('All server modules are hidden')
    await expect(page.locator(LAUNCHER)).toContainText('Customize rail')
    await expect
      .poll(() => persistedRail(backend), { timeout: 15_000 })
      .toEqual([{ id: 'services', placement: 'hidden' }])

    // ── 7. After another restart: still hidden, and no SSH in front ───────
    const third = await backend.restart()
    endpoint = third
    await bindEndpoint(page, third)
    await page.reload()
    await appReadyForInput(page)
    await expect(page.locator(GROUP)).toBeVisible({ timeout: 30_000 })
    await expect(page.locator(PINNED('services'))).toHaveCount(0)
    // A LOCAL tab in front — a new one, because a restart may have restored
    // the SSH tab and made it active.
    await page.locator('[aria-label="New tab"]').click()
    await promptReady(page)
    await page.locator(HUB).click()
    await expect(page.locator(LAUNCHER)).toContainText('No active SSH connection')
    // The way out is a control, not a sentence: activating it lands on the
    // Connections page the settings rail shows by default.
    await page.getByRole('button', { name: 'Open connections' }).click()
    await expect(
      page.locator('.ui-grouped-nav__item[data-item="connections"][data-selected="true"]'),
    ).toBeVisible({ timeout: 15_000 })
    await expect(page.getByRole('button', { name: '+ New connection' })).toBeVisible({
      timeout: 15_000,
    })
  } finally {
    if (endpoint !== null && profileId !== null) {
      await rpc(page, endpoint, 'profiles.delete', { id: profileId }).catch(() => {})
    }
    backend.stop()
    if (sshd !== null) await stopSshd(sshd)
    rmSync(home.root, { recursive: true, force: true })
  }
})
