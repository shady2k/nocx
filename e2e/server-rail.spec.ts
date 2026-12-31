/** C4b workspace tools follow the active terminal and remember its inspector. */
import { expect, type Page } from '@playwright/test'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  appReadyForInput,
  bindEndpoint,
  openContextTool,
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
 *  one just opened, and its grid has printed something. The context-bar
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

base.use({ viewport: { width: 1280, height: 800 } })

base(
  'C4b opens Services for the active host and restores Files when returning to SSH',
  async ({ page }) => {
    base.setTimeout(300_000)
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

      const sshTab = page.locator('.nocx-tab[aria-selected="true"]')
      await expect(sshTab).toContainText(sshd.host)
      const terminal = page.getByRole('tab', { name: new RegExp(profileName) })
      const sidebar = page.locator('#sidebar')
      if ((await sidebar.getAttribute('data-active-view')) === 'files') {
        await openContextTool(page, 'Files')
        await expect(sidebar).toHaveClass(/collapsed/)
      }
      await openContextTool(page, 'Files')
      await expect(sidebar).toHaveAttribute('data-active-view', 'files')
      await expect(sidebar.getByTestId('files-panel')).toBeVisible()

      // ── 2. Activating Services opens its tab for the SSH host directly ───
      await openContextTool(page, 'Services')
      const panel = page.locator('.pane.active [data-server-panel]')
      await expect(panel).toBeVisible({ timeout: 30_000 })
      // The host line is the PAGE's `meta` slot, not the surface's body: the
      // panel owns no header of its own (ALX-3237), so it is read off the page.
      await expect(page.locator('.pane.active .server-panel__host')).toContainText(sshd.host)
      // Back out to the terminal that owns the workspace context. The way back is the Page
      // header's action (ALX-3237) — the panel's body carries the module, and a
      // second Terminal button there would be a second control for one outcome.
      await page.locator('.pane.active .ui-page').getByRole('button', { name: 'Terminal' }).click()
      await sshPaneDrawn(page)

      // ── 7. A LOCAL tab in front: Services opens for THIS machine ─────────
      // The context bar is not SSH-only. A local terminal names its own session; the
      // backend routes it through the local helper; the panel opens for the
      // local machine and explains whatever it cannot do, instead of a
      // dead-end «No active SSH connection».
      await page.locator('[aria-label="New tab"]').click()
      await promptReady(page)
      await openContextTool(page, 'Services')
      const localPanel = page.locator('.pane.active [data-server-panel]')
      await expect(localPanel).toBeVisible({ timeout: 30_000 })
      await expect(page.locator('.pane.active .server-panel__host')).toContainText('This machine')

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

      await terminal.click()
      await expect(sshTab).toContainText(sshd.host)
      await expect(sidebar).toHaveAttribute('data-active-view', 'files')
      await expect(sidebar.getByTestId('files-panel')).toBeVisible()
      await openContextTool(page, 'Files')
      await expect(sidebar).toHaveClass(/collapsed/)
      await openContextTool(page, 'Files')
      await expect(sidebar.getByTestId('files-panel')).toBeVisible()
    } finally {
      if (endpoint !== null && profileId !== null) {
        await rpc(page, endpoint, 'profiles.delete', { id: profileId }).catch(() => {})
      }
      backend.stop()
      if (sshd !== null) await stopSshd(sshd)
      rmSync(home.root, { recursive: true, force: true })
    }
  },
)
