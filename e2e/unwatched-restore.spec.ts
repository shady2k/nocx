/**
 * THE STAGE'S USER CRITERION (nocx-zg3k3.5.6), watched end to end: a person
 * runs a command in a pane nobody is watching, restarts nocx, and reads its
 * whole output in the restored card — every line the command printed, the
 * rows that scrolled away included, in order, first and last, with no notice
 * that rows are missing.
 *
 * e2e/unwatched-block.spec.ts proves a fresh client can reattach to a live
 * session and read the whole block without a previous-session boundary. This
 * spec covers the same read across backend.restart(), where the helper may
 * still hold the live shell, and a paired case that really ends that shell
 * before reopening the pane. The long case checks rows that scrolled away,
 * which must come from the store's rows artifact rather than a live buffer.
 *
 * WHY A WINDOW TYPES THE COMMAND. The ordinary way a person starts a command
 * is typing it, and the property the criterion guards is that the body is
 * never taken from a client's buffer. That is excluded by construction: the
 * command waits on a flag file the test creates only after the window's
 * browser CONTEXT is closed and the backend reports the session unattached,
 * so the first renderer is gone before the first output byte exists.
 *
 * WHY THE RESTART. Sealing proves the store took the output. The coordinator
 * restart makes the next renderer reconstruct the block from the store, while
 * the helper may re-adopt the same live shell. The ended-shell variant closes
 * that shell first, so it separately proves the boundary appears only for a
 * genuinely new shell.
 *
 * NOTHING HERE WAITS ON A DURATION. The shell's wait is on the flag file;
 * the test's waits are on the backend's own statements (the session is
 * unattached, the artifact is sealed, the ledger is served again) and on the
 * screen itself (the restored card's rows, the running mark leaving it).
 *
 * WHY THIS SPEC OWNS ITS BACKEND. It restarts that backend mid-test, and a
 * fresh client restores every tab the backend holds — on the shared stand
 * that would be every other spec's.
 */
import { expect, type Browser, type Page } from '@playwright/test'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

import { BASE_URL } from './base-url'
import {
  standalone as base,
  VaultBackend,
  appReadyForInput,
  bindEndpoint,
  clickIntoEditor,
  endUnattachedSession,
  openControlPlane,
  promptReady,
  type BackendEndpoint,
  type DisposableRoot,
} from './harness'
import { readStand } from './stand'

const test = base

// Well beyond one screen at any ordinary pane size: the viewport is 1280x900,
// so no pane the window opens with shows two hundred rows at once, and the
// card can only be whole if the rows that scrolled away came back too.
const MARKER_COUNT = 200

interface LiveSession {
  sessionId: string
  attached: boolean
  replayFrom: number
}

interface LedgerEntry {
  id: string
  intent: string
}

interface Artifact {
  id: string
  mediaType: string
  state: string
  truncated: string | null
}

async function ask<T>(ep: BackendEndpoint, method: string, params: unknown): Promise<T> {
  const wire = await openControlPlane(ep.port, ep.token)
  try {
    return (await wire.call(method, params)) as T
  } finally {
    wire.close()
  }
}

/** End an unattached shell without deleting its pane from the saved layout. */
async function endUnattachedShell(ep: BackendEndpoint): Promise<void> {
  const { sessions } = await ask<{ sessions: LiveSession[] }>(ep, 'sessions.live', {})
  const session = sessions.find((candidate) => !candidate.attached)
  if (!session) throw new Error('the test expected one unattached shell to end')

  await endUnattachedSession(ep, session)
}

async function freshClient(browser: Browser, ep: BackendEndpoint): Promise<Page> {
  const context = await browser.newContext({ baseURL: BASE_URL })
  const page = await context.newPage()
  await page.setViewportSize({ width: 1280, height: 900 })
  await bindEndpoint(page, ep)
  await page.goto('/')
  return page
}

/** The ledger entry for exactly this command line, once the backend has one. */
async function entryFor(ep: BackendEndpoint, command: string): Promise<LedgerEntry | undefined> {
  const page = await ask<{ entries: LedgerEntry[] }>(ep, 'ledger.query', {
    scope: 'everywhere',
    limit: 100,
  })
  return page.entries.find((e) => e.intent === command)
}

async function rowsArtifact(ep: BackendEndpoint, entryId: string): Promise<Artifact | undefined> {
  const detail = await ask<{ artifacts: Artifact[] }>(ep, 'ledger.get', { id: entryId })
  return detail.artifacts.find((a) => a.mediaType === 'application/x-nocx-rows')
}

test.describe('a command nobody watched still has its output after a restart', () => {
  let root: DisposableRoot
  let backend: VaultBackend

  test.beforeEach(() => {
    root = { root: mkdtempSync(join(tmpdir(), 'nocx-unwatched-restore-')) }
    backend = new VaultBackend(readStand().server, root)
  })

  test.afterEach(() => {
    backend?.stop()
  })

  test('a command still running when nocx restarts keeps its output and Stop control', async ({
    browser,
  }) => {
    test.setTimeout(180_000)
    const flag = join(root.root, 'continue-command')
    const command =
      `i=1; while [ "$i" -le 120 ]; do printf 'ACTIVE-stored-%03d\\n' "$i"; i=$((i+1)); done; ` +
      `printf 'ACTIVE-%s\\n' before; while [ ! -e '${flag}' ]; do sleep 0.1; done; ` +
      "printf 'ACTIVE-%s\\n' after; sleep 300"
    const first = await freshClient(browser, await backend.start())
    try {
      await promptReady(first)
      await clickIntoEditor(first)
      await first.keyboard.type(command)
      await first.keyboard.press('Enter')
      await expect(first.locator('.pane.active .cmd-block-running')).toBeVisible()
      await expect(first.locator('.pane.active .terminal-live-grid')).toContainText('ACTIVE-before')
      await expect(first.locator('.pane.active .cmd-block-running .cmd-output')).toContainText(
        'ACTIVE-stored-001',
      )
    } finally {
      await first.context().close()
    }

    const second = await freshClient(browser, await backend.restart())
    try {
      await appReadyForInput(second)
      const pane = second.locator('.pane.active')
      const running = pane.locator('.cmd-block-running')
      await expect(running).toBeVisible()
      const run = pane.getByRole('button', { name: 'Run command', exact: true })
      await expect(run).toBeHidden()
      const stop = pane.locator('.cmd-header[data-variant="running"]').getByRole('button', {
        name: 'Stop',
        exact: true,
      })
      await expect(stop).toBeVisible()
      const output = pane.locator('.terminal-live-grid')
      await expect(output).toContainText('ACTIVE-before')
      const stored = running.locator('.cmd-output')
      await expect(stored).toContainText('ACTIVE-stored-001')
      await expect(stored).toContainText('ACTIVE-stored-040')
      writeFileSync(flag, '')
      await expect(output).toContainText('ACTIVE-after')
      await stop.click()
      await expect(running).toHaveCount(0)
      await expect(run).toBeVisible()
      await expect(pane.locator('.cmd-block[data-recorded="no"]')).toHaveCount(0)
    } finally {
      await second.context().close()
    }
  })

  /**
   * The whole scenario, for a command that prints `markers` and nothing
   * else. The usual path leaves the helper session alive across coordinator
   * restart; the ended-shell path explicitly closes it while no renderer is
   * attached, without removing its pane from the saved layout.
   */
  async function unwatchedPrintRestartRead(
    browser: Browser,
    nonce: string,
    flag: string,
    command: string,
    markers: string[],
    endShellBeforeRestart = false,
  ): Promise<void> {
    const ep1 = await backend.start()

    // ── a window types the command, and it starts ─────────────────────────
    const first = await freshClient(browser, ep1)
    await promptReady(first)
    await clickIntoEditor(first)
    await first.keyboard.type(command)
    await first.keyboard.press('Enter')
    await expect(first.locator('.pane.active .cmd-block.cmd-block-running')).toHaveCount(1, {
      timeout: 30_000,
    })
    await expect.poll(() => entryFor(ep1, command), { timeout: 30_000 }).toBeTruthy()

    // ── the window goes away before the command has printed anything ──────
    await first.context().close()
    await expect
      .poll(
        async () => {
          const live = await ask<{ sessions: LiveSession[] }>(ep1, 'sessions.live', {})
          return live.sessions.map((s) => s.attached)
        },
        { timeout: 30_000 },
      )
      .toEqual([false])

    // ── the command prints and ends with nobody attached ──────────────────
    writeFileSync(flag, '')
    const entry = (await entryFor(ep1, command))!
    await expect
      .poll(async () => (await rowsArtifact(ep1, entry.id))?.state, { timeout: 60_000 })
      .toBe('sealed')
    // The store says the body is whole — nothing was cut at a ceiling while
    // nobody watched. The screen assertion below is the user-facing half;
    // this names the store's half if the two ever disagree.
    const artifact = (await rowsArtifact(ep1, entry.id))!
    expect(artifact.truncated).toBeNull()

    if (endShellBeforeRestart) {
      await endUnattachedShell(ep1)
      await expect
        .poll(
          async () => (await ask<{ sessions: LiveSession[] }>(ep1, 'sessions.live', {})).sessions,
        )
        .toEqual([])
    }

    // ── the restart: the renderer goes away; the helper session may or may not ─
    const ep2 = await backend.restart()
    // Precondition, not the claim: the new process serves the same ledger.
    // Without it, "the card never appeared" could not tell the store losing
    // the entry apart from the renderer failing to paint it.
    await expect.poll(() => entryFor(ep2, command), { timeout: 30_000 }).toBeTruthy()

    // ── a stranger opens nocx and reads the whole output in the card ──────
    const second = await freshClient(browser, ep2)
    await promptReady(second)
    // `[data-restored="true"]` is the point: after a restart this block can
    // only be a restored card, and a build that showed it any other way must
    // fail here rather than pass as a live block.
    const block = second.locator(
      `.pane.active .cmd-block[data-entry-id="${entry.id}"][data-restored="true"]`,
    )
    await expect(block).toBeVisible({ timeout: 60_000 })
    // The card is finished. A live helper shell was reattached above it, so
    // the boundary is absent unless this test explicitly ended that shell.
    await expect(block).not.toHaveClass(/\bcmd-block-running\b/)
    const boundary = second.locator('.pane.active [data-restore-boundary="true"]')
    if (endShellBeforeRestart) await expect(boundary).toBeVisible({ timeout: 30_000 })
    else await expect(boundary).toHaveCount(0)
    // Every line, in order, first and last included: the card's own output
    // region read back against what the command printed. The poll is what
    // waits for the paint — a restored card is visible before its artifact
    // read answers, so visibility alone would race the rows in.
    const pattern = new RegExp(`UNWATCHED-${nonce}-\\d{3}`, 'g')
    await expect
      .poll(async () => (await block.locator('.cmd-output').textContent())?.match(pattern) ?? [], {
        timeout: 60_000,
        message: 'the restored card never showed every row',
      })
      .toEqual(markers)
    // And no notice that rows are missing.
    await expect(block.locator('[data-output-incomplete]')).toHaveCount(0)

    await second.context().close()
  }

  test('the whole transcript, rows that scrolled away included, is on the restored card', async ({
    browser,
  }) => {
    test.setTimeout(180_000)
    const nonce = Date.now().toString(36)
    const markers = Array.from(
      { length: MARKER_COUNT },
      (_, i) => `UNWATCHED-${nonce}-${String(i + 1).padStart(3, '0')}`,
    )
    const flag = join(mkdtempSync(join(tmpdir(), 'nocx-unwatched-restore-flag-')), 'go')
    // POSIX sh: the pane runs the host's login shell, bash or zsh.
    const command =
      `while [ ! -e '${flag}' ]; do sleep 0.1; done; ` +
      `i=1; while [ "$i" -le ${MARKER_COUNT} ]; do printf 'UNWATCHED-${nonce}-%03d\\n' "$i"; i=$((i+1)); done`

    await unwatchedPrintRestartRead(browser, nonce, flag, command, markers)
  })

  test('a one-line command from the same unwatched run restores without a boundary on reattach', async ({
    browser,
  }) => {
    test.setTimeout(180_000)
    const nonce = Date.now().toString(36)
    const markers = [`UNWATCHED-${nonce}-001`]
    const flag = join(mkdtempSync(join(tmpdir(), 'nocx-unwatched-restore-flag-')), 'go')
    const command = `while [ ! -e '${flag}' ]; do sleep 0.1; done; echo UNWATCHED-${nonce}-001`

    await unwatchedPrintRestartRead(browser, nonce, flag, command, markers)
  })

  test('a genuinely ended shell leaves the previous-session boundary', async ({ browser }) => {
    test.setTimeout(180_000)
    const nonce = Date.now().toString(36)
    const markers = [`UNWATCHED-${nonce}-001`]
    const flag = join(mkdtempSync(join(tmpdir(), 'nocx-unwatched-restore-flag-')), 'go')
    const command = `while [ ! -e '${flag}' ]; do sleep 0.1; done; echo UNWATCHED-${nonce}-001`

    await unwatchedPrintRestartRead(browser, nonce, flag, command, markers, true)
  })
})
