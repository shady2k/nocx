/**
 * e2e: a background helper installation shows one row in Operations, the pane
 * it is installing beneath keeps working while it runs, and the row goes when
 * the install ends (ADR-tyekqwf3, nocx-oalo1.8.6).
 *
 * # What a person can do that they could not before
 *
 * Open a host for the first time and SEE why its helper is being copied —
 * one row naming the machine and the sentence, with progress and no Cancel —
 * while the shell on that same connection already takes commands; then watch
 * the row go when the copy finishes, and re-open the host without being told
 * anything, because there is nothing being installed.
 *
 * # Where each claim is watched
 *
 *  - **The row is the install's.** `cmd/e2e-sshd` is started with
 *    `-sftp-slow-until`, so its SFTP server reads uploads at a stated rate
 *    until the spec creates that file. That is a FIXTURE STATE, not a sleep:
 *    the install takes as long as the assertions need and then the same spec
 *    watches it finish. The row's own catalogue sentence is the filter, so a
 *    row from any other work cannot satisfy it.
 *  - **One row, progress, no Cancel.** `.ui-operation-row` is counted while
 *    the copy runs, its percentage is asserted present, and the row's Cancel
 *    accessible name is asserted absent — this work has no Cancel by design.
 *  - **The shell works during the install.** A command is typed into the
 *    active pane AFTER the row is visible and its output is asserted while the
 *    row is still there; the row is then re-read to prove the install was
 *    still running at that moment.
 *  - **The row goes and leaves nothing.** Creating the pacing release file
 *    finishes the copy; the row disappears and no finished entry replaces it.
 *  - **The same shell still works.** A second command round-trips afterwards.
 *  - **A re-open installs nothing.** The same profile is opened again; the
 *    Files panel lists a file from the fixture's home, which for a remote pane
 *    is answered through the far helper's own axis — so the decision has run
 *    and chosen serving, which is the fact that would have been an install
 *    row. No row is drawn.
 *
 * No `waitForTimeout` appears in this file: every wait is on a row, an output
 * line, a file listing or a fixture state.
 */
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import type { Page } from '@playwright/test'

import {
  expect,
  test,
  appReadyForInput,
  promptReady,
  resolveBackend,
  showSidebarView,
} from './harness'
import { rpc, startSshd, stopSshd, type SshdFixture } from './sshd-fixture'

/** The disposable home the backend was launched with, where its ssh client
 *  reads known_hosts from (the same choice git-remote.spec.ts makes). */
const LOCAL_HOME = process.env.NOCX_E2E_HOME_DIR || path.resolve(__dirname, '..', '.e2e', 'home')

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
  const sshDir = path.join(LOCAL_HOME, '.ssh')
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
 * confirmed, which is what lets the background decision install.
 */
async function openProfileAnsweringMethod(page: Page, name: string): Promise<void> {
  await openFromPalette(page, name)
  const dialog = page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' })
  await expect(dialog).toBeVisible({ timeout: 30_000 })
  await dialog.getByRole('radio', { name: 'Helper' }).click()
  await dialog.getByRole('button', { name: 'Continue' }).click()
  await expect(dialog).not.toBeVisible()
  await promptReady(page)
}

/**
 * A RE-OPEN whose method is the host's (ADR-727g63tr decision 1): the open
 * never asks, so its shell is the observable and the absence of the ask is
 * read on the state that shell proves. Waiting for the dialog here was the
 * spec's own defect — it asked the person a question the product correctly
 * does not.
 */
async function openProfileWithSavedMethod(page: Page, name: string): Promise<void> {
  const before = await page.locator('.nocx-tab').count()
  await openFromPalette(page, name)
  await expect(page.locator('.nocx-tab')).toHaveCount(before + 1, { timeout: 30_000 })
  const paneId = await page.locator('.nocx-tab[aria-selected="true"]').getAttribute('data-pane-id')
  if (paneId === null) throw new Error('the reopened tab has no pane id')
  // THE SHELL OF THE TAB THIS OPEN MADE, not whichever editor is on screen:
  // the pane's own editor is the product's statement that a shell is there.
  await expect(page.locator(`#pane-${paneId} .nocx-editor-input`)).toBeVisible({
    timeout: 120_000,
  })
  await expect(
    page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' }),
  ).toHaveCount(0)
}

test.use({ viewport: { width: 1280, height: 800 } })

test('the install shows one row that goes, while the shell keeps working', async ({ page }) => {
  test.setTimeout(240_000)
  const fixture = await startFixture()
  const name = `${PROFILE_PREFIX}${Date.now()}`
  let profileId: string | null = null
  try {
    trustHostKey(fixture)
    await page.goto('/')
    await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 15_000 })
    await appReadyForInput(page)
    const endpoint = await resolveBackend(page)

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
    await expect(page.locator('.nocx-tab')).toHaveCount(2, { timeout: 30_000 })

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

    // THE SHELL ALREADY WORKS while the copy is paced by the fixture.
    await page.locator(PANE).click()
    await page.keyboard.type('echo INSTALL-RUNNING-$((6*7))')
    await page.keyboard.press('Enter')
    await expect(page.locator(PANE)).toContainText('INSTALL-RUNNING-42', { timeout: 20_000 })
    // The install was still running at that moment: this is the claim, not a
    // coincidence of ordering.
    await expect(row).toHaveCount(1)

    // Finish the copy. The row must go and leave nothing behind.
    writeFileSync(fixture.release, '')
    await expect(row).toHaveCount(0, { timeout: 120_000 })
    await expect(page.getByTestId('operations-panel')).toContainText('Nothing is running')
    await expect(page.locator('.ui-operation-row')).toHaveCount(0)

    // The same shell still works.
    await page.locator(PANE).click()
    await page.keyboard.type('echo INSTALL-DONE-$((2121*2))')
    await page.keyboard.press('Enter')
    await expect(page.locator(PANE)).toContainText('INSTALL-DONE-4242', { timeout: 20_000 })

    // A RE-OPEN WITH THE HELPER ALREADY INSTALLED. The Files panel's listing
    // is answered through the far helper's axis on a remote pane, so its
    // appearance says the decision ran and chose serving — the state that
    // would otherwise have been an install row.
    await openProfileWithSavedMethod(page, name)
    await expect(page.locator('.nocx-tab')).toHaveCount(3, { timeout: 30_000 })
    await showSidebarView(page, 'files')
    await expect(
      page.locator('[data-testid="files-panel"] .ui-tree-row', { hasText: MARKER }),
    ).toBeVisible({ timeout: 60_000 })
    await showSidebarView(page, 'operations')
    await expect(
      page.locator('.ui-operation-row').filter({ hasText: INSTALL_SENTENCE }),
    ).toHaveCount(0)
    await expect(page.locator('.ui-operation-row')).toHaveCount(0)
  } finally {
    if (profileId !== null) {
      const endpoint = await resolveBackend(page).catch(() => null)
      if (endpoint !== null) {
        await rpc(page, endpoint, 'profiles.delete', { id: profileId }).catch(() => {})
      }
    }
    await stopSshd(fixture.sshd)
    rmSync(path.dirname(fixture.home), { recursive: true, force: true })
  }
})
