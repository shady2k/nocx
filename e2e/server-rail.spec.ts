/**
 * e2e: the right rail's top zone — ONE customisable list (nocx-y5jx1).
 *
 * WHAT THIS PROVES, as a person does it. On a private backend with its own
 * disposable home, an SSH connection is opened against the upstream sshd
 * fixture. The rail then holds the built-in views AND the Services launcher,
 * with no hub button and no intermediate popover; right-clicking the
 * Services button hides it in place; the hide reaches the durable document
 * (`uistate.json`, read from disk); the renderer is restarted and the button
 * stays hidden; the customization dialog reorders and shows the calm line of
 * a fully hidden list; and with a LOCAL tab in front, activating Services
 * opens the panel for THIS machine — the rail is not SSH-only.
 *
 * WHY A PRIVATE BACKEND. `uistate` is one document per machine's home, and
 * this spec both READS it from disk and leaves it rearranged. A shared stand
 * would leak the arrangement into every other spec, and reading another
 * run's `uistate.json` would prove nothing about this one.
 *
 * WHERE THE OTHER HALF IS. The store's own file round trip is
 * `internal/uistate`'s `TestTheRailArrangementSurvivesARestart`, and the wire
 * shape both directions is `internal/transport/ws_uistate_contract_test.go`.
 * This spec is the product: can a person arrange the rail and find it there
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

const SERVICES = '[data-server-module="services"]'
/** The arrangement's key for the Services row. The rail's top zone is one
 *  list shared with the side panels — `files`, `ports` and `git` are both —
 *  so a module is stored under `module:<id>` (serverModuleRailId). */
const SERVICES_RAIL_ID = 'module:services'
const RAIL_ITEM = (id: string): string => `[data-rail-item="${id}"]`
const MENU = '.ui-context-menu'
const DIALOG = 'dialog[open]'

const test = base

/** The arrangement in the backend's durable UI-state document. Undefined until
 *  the debounced write lands, or if the document does not exist yet — which is
 *  why every read of it is a poll and never a single read. */
function persistedRail(backend: VaultBackend): { items?: Array<{ id: string; visible: boolean }> } {
  try {
    const doc = JSON.parse(
      readFileSync(join(documentDir(backend.isolatedHome), 'uistate.json'), 'utf8'),
    ) as { rail?: { items?: Array<{ id: string; visible: boolean }> } }
    return doc.rail ?? {}
  } catch {
    return {}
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
 *  one just opened, and its grid has printed something. The rail's module
 *  launcher reads the ACTIVE tab's target, so this is also the moment
 *  Services knows its host. */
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

/** The order ONE step in the customization dialog produces: the element and
 *  its neighbour on the side it moved to trade places. `moveRailItem` splices
 *  the row out and back in at the neighbour's index, which for adjacent
 *  positions is exactly this swap. */
function swappedByOneStep(order: readonly string[], index: number, step: -1 | 1): string[] {
  const next = [...order]
  const neighbour = index + step
  ;[next[index], next[neighbour]] = [next[neighbour], next[index]]
  return next
}

/** The drawn top-zone order, as the DOM carries it. */
async function railOrder(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    Array.from(document.querySelectorAll('[data-rail-item]')).map(
      (el) => (el as HTMLElement).dataset.railItem ?? '',
    ),
  )
}

test.use({ viewport: { width: 1280, height: 800 } })

test('the rail is one customisable list, edited in place, that survives a restart', async ({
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

    // ── 1. The top zone is one list, and the old hub is gone ─────────────
    // The built-in views are drawn, Services among them as a launcher, and
    // NO hub button or popover exists: the intermediate «Server» surface is
    // not a thing a person can find, at any state of the rail.
    await expect(page.locator(RAIL_ITEM('files'))).toBeVisible({ timeout: 15_000 })
    await expect(page.locator(SERVICES)).toBeVisible()
    await expect(page.locator('[data-server-hub]')).toHaveCount(0)
    await expect(page.locator('[data-testid="server-launcher"]')).toHaveCount(0)

    // ── 2. Activating Services opens its tab for the SSH host directly ───
    await page.locator(SERVICES).click()
    const panel = page.locator('[data-server-panel]')
    await expect(panel).toBeVisible({ timeout: 30_000 })
    // The host line is the PAGE's `meta` slot, not the surface's body: the
    // panel owns no header of its own (ALX-3237), so it is read off the page.
    await expect(page.locator('.server-panel__host')).toContainText(sshd.host)
    // Back out to the terminal the rail is about. The way back is the Page
    // header's action (ALX-3237) — the panel's body carries the module, and a
    // second Terminal button there would be a second control for one outcome.
    await page.locator('.pane.active .ui-page').getByRole('button', { name: 'Terminal' }).click()
    await sshPaneDrawn(page)

    // ── 3. Hiding in place: right-click the button, pick the row ─────────
    await page.locator(SERVICES).click({ button: 'right' })
    await expect(page.locator(MENU)).toBeVisible()
    await page.locator(`${MENU} [data-item-id="hide"]`).click()
    await expect(page.locator(SERVICES)).toHaveCount(0)

    // The hide reaches the document on disk: the stored list keeps every
    // element and marks this one invisible.
    await expect
      .poll(
        () => persistedRail(backend).items?.some((i) => i.id === SERVICES_RAIL_ID && !i.visible),
        {
          timeout: 15_000,
        },
      )
      .toBe(true)

    // ── 4. A restart draws the same arrangement ──────────────────────────
    // A real restart: the backend process is replaced, so the only thing
    // that can carry the hide across is the document on disk.
    const second = await backend.restart()
    endpoint = second
    await bindEndpoint(page, second)
    await page.reload()
    await appReadyForInput(page)
    await expect(page.locator(RAIL_ITEM('files'))).toBeVisible({ timeout: 30_000 })
    await expect(page.locator(SERVICES)).toHaveCount(0)

    // ── 5. The dialog reorders, and a fully hidden list stays calm ───────
    // The empty zone's menu is the other entry point: right-click the rail
    // where no button is.
    await page.locator('[role="toolbar"][aria-label="Activity bar"]').click({ button: 'right' })
    await expect(page.locator(MENU)).toBeVisible()
    await page.locator(`${MENU} [data-item-id="customize"]`).click()
    const dialog = page.locator(DIALOG)
    await expect(dialog).toBeVisible()
    const servicesRow = dialog.locator(`[data-rail-row="${SERVICES_RAIL_ID}"]`)
    await expect(servicesRow).toBeVisible()

    // THE DRAFT'S ORDER BEFORE THE PERSON TOUCHES IT — the one list, hidden
    // rows included (Services is the only hidden one, from step 3). A move is
    // asserted against what was on screen, never against a remembered index:
    // with the eighteen module rows in the list,
    // `expect(index).toBeLessThan(order.length - 1)` was true of every
    // position but the last, so it proved nothing (ALX-3501 review).
    const draftOrder = await dialog
      .locator('[data-rail-row]')
      .evaluateAll((rows) => rows.map((row) => (row as HTMLElement).dataset.railRow ?? ''))
    const draftIndex = draftOrder.indexOf(SERVICES_RAIL_ID)
    expect(draftIndex, `no ${SERVICES_RAIL_ID} row in the draft order`).toBeGreaterThan(-1)
    const step: -1 | 1 = draftIndex > 0 ? -1 : 1
    const movedByOne = draftIndex + step
    const expectedOrder = swappedByOneStep(draftOrder, draftIndex, step)
    const previouslyVisible = new Set(await railOrder(page))
    const expectedVisibleOrder = expectedOrder.filter(
      (id) => id === SERVICES_RAIL_ID || previouslyVisible.has(id),
    )

    // Services was HIDDEN in step 3, so the dialog is also the way back: the
    // switch shows it again, and one step moves it past exactly ONE neighbour.
    // The DOM order follows when the dialog closes.
    await servicesRow.locator('input[type="checkbox"], [role="switch"]').click()
    await dialog.locator(`[data-rail-${step < 0 ? 'up' : 'down'}="${SERVICES_RAIL_ID}"]`).click()
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(dialog).not.toBeVisible()

    // THE MOVE IS REAL: the whole order is the one the step predicts, and
    // Services sits exactly where that step puts it — one position from where
    // the person saw it, with its neighbour on the other side of it.
    await expect.poll(() => railOrder(page), { timeout: 15_000 }).toEqual(expectedVisibleOrder)
    expect(expectedOrder.indexOf(SERVICES_RAIL_ID)).toBe(movedByOne)
    // Its neighbour traded places with it: the row at the index Services
    // vacated is the one that stood on the side it moved to.
    expect(expectedOrder[draftIndex]).toBe(draftOrder[movedByOne])

    // THE WRITE REACHES THE DISK BEFORE ANYTHING RESTARTS. The document's
    // write is debounced, so the barrier is the stored VISIBLE order becoming
    // equal to the drawn one — the old check only asked that Services was not
    // the last element, which any ordinary position satisfies, so a lost write
    // would still have passed it.
    await expect
      .poll(
        () =>
          (persistedRail(backend).items ?? [])
            .filter((item) => item.visible)
            .map((item) => item.id),
        { timeout: 15_000 },
      )
      .toEqual(expectedVisibleOrder)

    // The same dialog, fully hidden draft: the calm line, and no alarm.
    await page.locator('[role="toolbar"][aria-label="Activity bar"]').click({ button: 'right' })
    await expect(page.locator(MENU)).toBeVisible()
    await page.locator(`${MENU} [data-item-id="customize"]`).click()
    const dialog2 = page.locator(DIALOG)
    await expect(dialog2).toBeVisible()
    for (const toggle of await dialog2.getByRole('switch').all()) {
      await toggle.uncheck()
    }
    await expect(dialog2.locator('[data-rail-all-hidden]')).toBeVisible()
    // Reset restores the ten default slots in the draft.
    await dialog2.getByRole('button', { name: 'Reset to default', exact: true }).click()
    await expect(dialog2.locator('[data-rail-all-hidden]')).toHaveCount(0)
    await dialog2.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(dialog2).not.toBeVisible()

    // ── 6. The arrangement survives another restart ──────────────────────
    const third = await backend.restart()
    endpoint = third
    await bindEndpoint(page, third)
    await page.reload()
    await appReadyForInput(page)
    await expect(page.locator(RAIL_ITEM('files'))).toBeVisible({ timeout: 30_000 })
    // The ORDER, element for element — not "Services is somewhere in the
    // middle": the restart can only find this arrangement if the write above
    // reached the disk and the store kept it.
    await expect.poll(() => railOrder(page), { timeout: 30_000 }).toEqual(expectedVisibleOrder)

    // ── 7. A LOCAL tab in front: Services opens for THIS machine ─────────
    // The rail is not SSH-only. A local terminal names its own session; the
    // backend routes it through the local helper; the panel opens for the
    // local machine and explains whatever it cannot do, instead of a
    // dead-end «No active SSH connection».
    await page.locator('[aria-label="New tab"]').click()
    await promptReady(page)
    await page.locator(SERVICES).click()
    const localPanel = page.locator('[data-server-panel]')
    await expect(localPanel).toBeVisible({ timeout: 30_000 })
    await expect(page.locator('.server-panel__host')).toContainText('This machine')

    // TWO ANSWERS ARE ACCEPTABLE AND THEY ARE NAMED, one at a time (ALX-3238
    // §5): a WORKING frame — the module's own page, in the sandbox the
    // bootstrap's answer carried — or the install OFFER, which is what a host
    // with no component gets on the local machine too (ALX-3251). «Some state
    // screen» accepted anything, so a green run could not tell a panel from an
    // error page. Which of the two this stand gives is the stand's business: a
    // machine with davish frames it, and one without offers the download.
    const framed = localPanel.locator('iframe')
    const refused = localPanel.locator('[data-server-state="davish not installed"]')
    await expect(framed.or(refused)).toBeVisible({ timeout: 30_000 })
    if ((await framed.count()) > 0) {
      // The token list is the ANSWER's, never the renderer's: an empty
      // sandbox would be a frame allowed to do anything.
      expect(await framed.getAttribute('sandbox')).toBeTruthy()
    } else {
      await expect(refused).toContainText('Install Server Panel component')
    }
    await expect(localPanel).not.toContainText('No services')

    // ── 8. An EMPTY rail keeps the panel off, from ANY tab ───────────────
    // The rail is the only way back to a side panel, so an empty one cannot
    // leave a panel open with no button that names it and none that closes it
    // (ALX-3291). The rule is the SIDEBAR's, not the arrangement writer's
    // (ALX-3384 finding 2): the panel is opened on the SSH tab so that tab
    // REMEMBERS it, the elements are hidden from the `Services` tab (which has
    // no layout row of its own), and coming back must not restore a panel
    // whose rail is empty.
    const sidebar = page.locator('#sidebar')
    const sshTab = page.getByRole('tab', { name: new RegExp(profileName) })
    await sshTab.click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toContainText(sshd.host)
    if (await sidebar.evaluate((el) => el.className.includes('collapsed'))) {
      await page.locator(RAIL_ITEM('files')).click()
    }
    await expect(sidebar).not.toHaveClass(/collapsed/)

    // Hide every element from the Services tab, which holds no panel row.
    await page.getByRole('tab', { name: /Services/ }).click()
    await expect(page.locator('[data-server-panel]')).toBeVisible({ timeout: 30_000 })
    await page.locator('[data-action="rail-customize"]').click()
    const emptyDialog = page.locator(DIALOG)
    await expect(emptyDialog).toBeVisible()
    for (const toggle of await emptyDialog.getByRole('switch').all()) {
      await toggle.uncheck()
    }
    await expect(emptyDialog.locator('[data-rail-all-hidden]')).toBeVisible()
    await emptyDialog.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(emptyDialog).not.toBeVisible()
    await expect(page.locator('[data-rail-item]')).toHaveCount(0)

    // Back to the SSH tab, which remembers `Files`: it must NOT come back,
    // because nothing on the rail names it any more.
    await sshTab.click()
    await expect(page.locator('.nocx-tab[aria-selected="true"]')).toContainText(sshd.host)
    await expect(page.locator('[data-rail-item]')).toHaveCount(0)
    await expect(sidebar).toHaveClass(/collapsed/)

    // The floor keeps its shape: the way back to the arrangement is never an
    // element of the arrangement, so the rail can be restored from empty —
    // and a restored element brings back the panel this tab chose, which is
    // the honest state rather than a collapse the person never asked for.
    await expect(page.locator('[data-action="rail-customize"]')).toBeVisible()
    await page.locator('[data-action="rail-customize"]').click()
    const restoreDialog = page.locator(DIALOG)
    await expect(restoreDialog).toBeVisible()
    await restoreDialog
      .locator('[data-rail-row="files"]')
      .locator('input[type="checkbox"], [role="switch"]')
      .click()
    await restoreDialog.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(restoreDialog).not.toBeVisible()
    await expect(page.locator(RAIL_ITEM('files'))).toBeVisible()
    await expect(sidebar).not.toHaveClass(/collapsed/)
    // And the button that names it still folds and unfolds it.
    await page.locator(RAIL_ITEM('files')).click()
    await expect(sidebar).toHaveClass(/collapsed/)
    await page.locator(RAIL_ITEM('files')).click()
    await expect(sidebar).not.toHaveClass(/collapsed/)
  } finally {
    if (endpoint !== null && profileId !== null) {
      await rpc(page, endpoint, 'profiles.delete', { id: profileId }).catch(() => {})
    }
    backend.stop()
    if (sshd !== null) await stopSshd(sshd)
    rmSync(home.root, { recursive: true, force: true })
  }
})
