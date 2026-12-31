/**
 * e2e: the application opens on what you left (nocx-zpq9j, epic nocx-l21ib).
 *
 * The epic's happy path, watched end to end and through the real backend:
 * tabs are opened, commands are run, and the backend is restarted. Tests that
 * assert a previous-session boundary explicitly end their helper shells first:
 * a coordinator restart alone can re-adopt those live sessions. What must come
 * back is the tabs, their panes, and the blocks those panes printed — with the
 * text the commands actually produced, read from the encrypted store.
 *
 * Its own nocx-server backend, like sidebar-resize and active-tab-restore,
 * precisely so it can be restarted mid-test. Everything asserted is on
 * screen: a person's answer to "did my work come back" is what the pane shows,
 * not what a query returns.
 *
 * The setting is asserted in both directions, because "off gives a clean
 * start" is half of what nocx-l21ib promises and the half nobody would
 * notice breaking.
 */
import { expect, type Page } from '@playwright/test'
import { mkdtempSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import {
  standalone as base,
  appReadyForInput,
  VaultBackend,
  bindResolvableEndpoint,
  endUnattachedSession,
  openControlPlane,
  persistedActiveTab,
  promptReady,
  clickIntoEditor,
  resolveBackend,
  type BackendEndpoint,
  type DisposableRoot,
} from './harness'
import { readStand } from './stand'
import { rpc } from './sshd-fixture'
import { traceparentForTest } from './trace-context.mts'

const serverBin = () => readStand().server

const TAB = '.nocx-tab'
const NEW_TAB = '[aria-label="New tab"]'
const BLOCK = '.cmd-block'
const RESTORED = '[data-restored="true"]'
const BOUNDARY = '[data-restore-boundary="true"]'
const RESTORE_ROW = '.ui-settings-row[data-key="restore.onStartup"]'

const test = base.extend<{
  restoreBackend: {
    endpoint: BackendEndpoint
    persistedActiveTab(): unknown
    restart(): Promise<void>
  }
}>({
  restoreBackend: [
    async ({ page }, use, testInfo) => {
      const home: DisposableRoot = { root: mkdtempSync(join(tmpdir(), 'nocx-restore-')) }
      const backend = new VaultBackend(serverBin(), home)
      try {
        let endpoint = await backend.start()
        // Two init scripts would race to install their endpoint on the restored page.
        const traceparent = traceparentForTest(testInfo.testId)
        await bindResolvableEndpoint(page, async () => ({
          ok: true,
          host: '127.0.0.1',
          ...endpoint,
          kind: '',
          message: '',
          remedy: '',
          traceparent,
        }))
        await page.goto('/')
        await appReadyForInput(page)

        await use({
          get endpoint() {
            return endpoint
          },
          persistedActiveTab() {
            return persistedActiveTab(backend)
          },
          async restart() {
            endpoint = await backend.restart()
            await page.goto('/')
            expect(
              (await resolveBackend(page)).port,
              'the renderer targets the restarted backend',
            ).toBe(endpoint.port)
            await appReadyForInput(page)
          },
        })
      } finally {
        backend.stop()
      }
    },
    // Cold Vite transforms are setup. Keep their budget outside the restore scenario.
    { timeout: 60_000 },
  ],
})

type LiveSession = { sessionId: string; attached: boolean; replayFrom: number }

/** Read the sessions still held by the helper, independent of the renderer. */
async function liveSessions(ep: BackendEndpoint): Promise<LiveSession[]> {
  const wire = await openControlPlane(ep.port, ep.token)
  try {
    return ((await wire.call('sessions.live', {})) as { sessions: LiveSession[] }).sessions
  } finally {
    wire.close()
  }
}

/**
 * Leave the renderer and end its shells so the next restore really has a
 * previous session. Restarting the coordinator alone re-adopts live helper
 * sessions; the saved layout and its stored blocks stay untouched here.
 */
async function endSessionsBeforeRestore(
  page: Page,
  ep: BackendEndpoint,
  expectedCount: number,
): Promise<void> {
  await expect
    .poll(
      async () => {
        const sessions = await liveSessions(ep)
        return sessions.length === expectedCount && sessions.every((session) => session.attached)
      },
      {
        timeout: 30_000,
        message: 'the test shells were not all attached before leaving the renderer',
      },
    )
    .toBe(true)

  await page.goto('about:blank')
  await expect
    .poll(
      async () => {
        const sessions = await liveSessions(ep)
        return sessions.length === expectedCount && sessions.every((session) => !session.attached)
      },
      { timeout: 30_000, message: 'the renderer did not detach all test shells' },
    )
    .toBe(true)

  const sessions = await liveSessions(ep)
  for (const session of sessions) await endUnattachedSession(ep, session)

  await expect
    .poll(() => liveSessions(ep).then((current) => current.length), {
      timeout: 30_000,
      message: 'the test shells remained live after close',
    })
    .toBe(0)
}

/**
 * Wait until the STORE holds this command with the body a restore draws.
 *
 * A block on screen is not a row in the store, and the gap is deliberate: the
 * record goes through the outbox and the body is sent fire-and-forget once the
 * ack names an entry (history-client.ts, capture-client.ts), because the
 * terminal is never blocked on a write. A restart that does not wait for the
 * write is measuring that race, not the restore — and it lost it every time:
 * the block appears at SUBMIT, so the backend was being killed before `echo`
 * had even finished, and the first session stored nothing at all.
 *
 * Waiting on the record rather than on a duration is AGENTS.md's rule: a spec
 * that needs a slow machine to pass is broken on a fast one too. Nothing here
 * is asserted — this is the precondition the restore is about ("what was
 * stored comes back"), and everything the test CLAIMS is still read off the
 * screen.
 */
async function stored(page: Page, ep: BackendEndpoint, command: string): Promise<void> {
  await expect
    .poll(
      async () => {
        const page1 = (await rpc(page, ep, 'ledger.query', {
          scope: 'everywhere',
          limit: 100,
        })) as { entries?: { id: string; intent: string }[] }
        const row = (page1.entries ?? []).find((e) => e.intent === command)
        if (!row) return false
        const detail = (await rpc(page, ep, 'ledger.get', { id: row.id })) as {
          artifacts?: { mediaType: string; state: string }[]
        }
        // The streamed block rows artifact (nocx-2v80t.3.7) replaced the
        // retired serializer's `application/vt` capture for a shell block:
        // OpenBlockOutput reserves the artifact row at the command's
        // authenticated START (state 'open'), so its mere existence is true
        // long before the write this precondition is about. 'sealed' is
        // CloseBlockRows's own mark of "this command's body is durably
        // written" — the same moment `application/vt` used to answer for.
        return (detail.artifacts ?? []).some(
          (a) => a.mediaType === 'application/x-nocx-rows' && a.state === 'sealed',
        )
      },
      { timeout: 60_000, message: `the store never took "${command}"` },
    )
    .toBe(true)
}

/** Run one command in the active pane and wait for its block to be there. */
async function run(page: Page, command: string): Promise<void> {
  await promptReady(page)
  await clickIntoEditor(page)
  await page.keyboard.type(command)
  await page.keyboard.press('Enter')
  await expect(page.locator(`.pane.active ${BLOCK}`, { hasText: command }).last()).toBeVisible({
    timeout: 30_000,
  })
}

test.describe('the application opens on what you left (nocx-l21ib)', () => {
  // This spec found three defects, and the third is the one it was marked
  // fixme for (nocx-8won8). Neither end was empty: the first session wrote
  // both blocks, each anchored to its own pane, each with its vt and
  // text/plain artifacts, and in the second session ledger.query answered
  // with them for exactly those pane ids. The read was never issued. A
  // restored pane is activated BETWEEN Pane.start() and the renderer being
  // built, so the one show it ever gets finds no scrollback — and "not yet"
  // had no "later", because the tab stays active and a page load is not a
  // reconnect. mount() is the later.
  test('the tabs, and the output of what ran in them, come back', async ({
    page,
    restoreBackend,
  }) => {
    // Two tabs, each having printed something only it printed. Two rather
    // than one because a restore that put every block in every pane would
    // pass a one-tab test.
    const firstCommand = 'cd /usr && echo FIRST-TAB-OUTPUT'
    const secondCommand = 'cd / && echo SECOND-TAB-OUTPUT'
    await run(page, firstCommand)
    await page.locator(NEW_TAB).click()
    await expect(page.locator(TAB)).toHaveCount(2, { timeout: 30_000 })
    await run(page, secondCommand)

    // Both commands are in the store, with their bodies, before anything is
    // killed. See `stored` — without this the restart raced the write.
    await stored(page, restoreBackend.endpoint, firstCommand)
    await stored(page, restoreBackend.endpoint, secondCommand)
    await expect
      .poll(async () => {
        const layout = (await rpc(page, restoreBackend.endpoint, 'layout.read', {})) as {
          panes: { cwd: string }[]
        }
        return layout.panes.map((pane) => pane.cwd).sort()
      })
      .toEqual(['/', '/usr'])
    // Wait for the fire-and-forget activeTab write from panes.ts to reach disk
    // before leaving the renderer for about:blank. uistate.get only reads the
    // in-memory mirror, and restart() can kill the server before its debounced
    // write is flushed.
    await expect
      .poll(async () => {
        const layout = (await rpc(page, restoreBackend.endpoint, 'layout.read', {})) as {
          panes: { id: string; cwd: string }[]
        }
        const secondPane = layout.panes.find((pane) => pane.cwd === '/')
        return secondPane !== undefined && restoreBackend.persistedActiveTab() === secondPane.id
      })
      .toBe(true)

    // The helper may re-adopt live shells across coordinator restart. Leave
    // the renderer and end both shells first; the saved panes and ledger stay.
    await endSessionsBeforeRestore(page, restoreBackend.endpoint, 2)
    await restoreBackend.restart()

    await expect(page.locator(TAB)).toHaveCount(2, { timeout: 90_000 })

    // The pane in front is the second one, and it shows what IT printed,
    // marked as restored and above the boundary that says the shell below is
    // a new one (ADR-0019 §3).
    await expect(page.locator(`.pane.active ${RESTORED}`).first()).toBeVisible({ timeout: 60_000 })
    await expect(page.locator(`.pane.active ${BOUNDARY}`)).toBeVisible()
    await expect(page.locator('.pane.active').getByText('SECOND-TAB-OUTPUT').first()).toBeVisible()
    // And not the other tab's: a pane's blocks are its own, anchored by its
    // pane id.
    await expect(page.locator('.pane.active').getByText('FIRST-TAB-OUTPUT')).toHaveCount(0)
    const expectPwd = async (cwd: string) => {
      await run(page, 'pwd')
      const output = page
        .locator('.pane.active')
        .getByRole('group', { name: 'command block: pwd', exact: true })
        .locator(':scope > .cmd-output')
      await expect(output.getByText(cwd, { exact: true })).toBeVisible()
    }
    await expectPwd('/')

    // The first tab has its own, once it is looked at — the past is drawn on
    // first show, not at boot.
    await page.locator(TAB).first().click()
    await expect(page.locator('.pane.active').getByText('FIRST-TAB-OUTPUT').first()).toBeVisible({
      timeout: 60_000,
    })
    await expectPwd('/usr')
  })

  // THE PANE BELONGS TO THE PROGRAM, and the restore boundary is part of the
  // chrome that has to step aside for it (nocx-nkwm2). An alternate-buffer
  // program takes the pane; the blocks and the separator already went, and the
  // words PREVIOUS SESSION with their rule stayed painted over the program's
  // screen, because the rule that empties the stack named the two child kinds
  // that existed when it was written and this one arrived later.
  //
  // Asserted through visibility rather than through the class, and after a real
  // restore rather than by planting an element: the defect is in the stylesheet,
  // so a test that reads the DOM cannot see it, and a test that reads the class
  // would have been green throughout.
  test('a program taking the pane hides the previous-session boundary', async ({
    page,
    restoreBackend,
  }) => {
    await run(page, 'echo BOUNDARY-ALT-SCREEN')
    await stored(page, restoreBackend.endpoint, 'echo BOUNDARY-ALT-SCREEN')

    // This test needs a true previous-session boundary, not just a backend
    // restart that can re-adopt its still-live helper shell.
    await endSessionsBeforeRestore(page, restoreBackend.endpoint, 1)
    await restoreBackend.restart()

    await expect(page.locator(TAB)).toHaveCount(1, { timeout: 90_000 })
    await expect(page.locator(`.pane.active ${BOUNDARY}`)).toBeVisible({ timeout: 60_000 })

    // Into the alternate buffer, and block there so nothing races a deadline.
    await promptReady(page)
    await clickIntoEditor(page)
    await page.keyboard.type("printf '\\033[?1049h'; cat")
    await page.keyboard.press('Enter')
    await expect(page.locator('.pane.active .terminal-live-container')).toHaveClass(
      /live-fullscreen/,
      { timeout: 30_000 },
    )

    // The whole assertion: nothing of the block chrome is left on screen.
    await expect(page.locator(`.pane.active ${BOUNDARY}`)).toBeHidden()
    await expect(page.locator(`.pane.active ${BLOCK}`).first()).toBeHidden()

    // And it comes back when the program gives the pane up, because the
    // boundary is still true — the shell below it is still a new one.
    await page.keyboard.press('Control+c')
    await page.keyboard.type("printf '\\033[?1049l'")
    await page.keyboard.press('Enter')
    await expect(page.locator(`.pane.active ${BOUNDARY}`)).toBeVisible({ timeout: 30_000 })
  })

  test('with the setting off, the same restart gives one fresh tab', async ({
    page,
    restoreBackend,
  }) => {
    await run(page, 'echo BEFORE-THE-CLEAN-START')
    await page.locator(NEW_TAB).click()
    await expect(page.locator(TAB)).toHaveCount(2, { timeout: 30_000 })

    // Turn restoring off through the control a person actually reaches.
    // `restore.onStartup` is in the Interface section, and Settings opens on
    // its first section, so the rail has to navigate there before the row is
    // visible (the shape theme-switch.spec.ts uses).
    await page.keyboard.press('Meta+,')
    await page.locator('.ui-grouped-nav__item[data-item="Interface"] button').click()
    const toggle = page.locator(`${RESTORE_ROW} input[type="checkbox"]`)
    await expect(toggle).toBeVisible({ timeout: 10_000 })
    await toggle.uncheck()
    await expect(toggle).not.toBeChecked()
    // The control shows where the finger left it while `settings.set` is still
    // in flight. Restarting the coordinator before its acknowledgement kills
    // the write with it, so the next start still sees `restore.onStartup`
    // true and restores the two tabs instead of starting clean.
    await expect
      .poll(
        async () => {
          const snapshot = (await rpc(
            page,
            restoreBackend.endpoint,
            'settings.getSnapshot',
            {},
          )) as { values: Record<string, unknown> }
          return snapshot.values['restore.onStartup']
        },
        { timeout: 10_000, message: 'the restore setting was not persisted before the restart' },
      )
      .toBe(false)
    await page.keyboard.press('Meta+w')

    await page.goto('about:blank')
    await restoreBackend.restart()

    // One tab, nothing restored, and no boundary — a clean start says
    // nothing about a previous session because it is not showing one.
    await expect(page.locator(TAB)).toHaveCount(1, { timeout: 90_000 })
    await promptReady(page)
    await expect(page.locator(RESTORED)).toHaveCount(0)
    await expect(page.locator(BOUNDARY)).toHaveCount(0)
  })
})
