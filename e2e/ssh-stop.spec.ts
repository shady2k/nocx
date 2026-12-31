/**
 * A command on an ssh host ends as a finished block, and Stop ends it
 * (nocx-xn63t.7).
 *
 * The owner pressed a running block's Stop on an ssh pane and saw the
 * command go on running. Two defects stood behind it: the far helper's pane
 * never had its block output streamed to the coordinator, so NO block on an
 * ssh pane ever finished — a command that ended by itself stayed "Running" —
 * and session.signal answered every remote session "unsupported" before
 * asking the helper, which can signal the host's own foreground group.
 */
import {
  appReadyForInput,
  test,
  expect,
  promptReady,
  resolveBackend,
  selectSavedSSHProfile,
  openHelperPaneAfterServing,
} from './harness'
import { readStand } from './stand'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import path, { join } from 'node:path'
import { createShortRemoteHome, rpc, startSshd, stopSshd, type SshdFixture } from './sshd-fixture'

const TAB = '.nocx-tab'

/** Seed the isolated home's known_hosts so the backend's ssh client accepts
 *  the fixture's host key. REPLACED, not appended: every fixture spawn mints
 *  fresh keys, and a stale line for a dead key makes the backend refuse. */
function trustHostKey(knownHosts: string): void {
  const sshDir = path.join(readStand().home, '.ssh')
  mkdirSync(sshDir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(sshDir, 'known_hosts'), knownHosts + '\n')
}

// Both integration methods that give a pane blocks. Helper runs the shell
// under the far helper, which can name the host's foreground group; Script
// runs it under the local helper's ssh client, which cannot, and Stop there
// answered "unreconciled" without writing a byte (nocx-xn63t.7, reported on
// the owner's own host after the Helper case was green).
for (const method of ['Helper', 'Script'] as const) {
  test(`Stop ends a command running on an ssh host (${method})`, async ({ page }) => {
    test.setTimeout(180_000)
    const remoteHome = createShortRemoteHome()
    const seedRoot = mkdtempSync(join(readStand().home, 'nocx-stop-'))
    let fixture: SshdFixture | null = null
    try {
      fixture = await startSshd({
        home: remoteHome,
        cwd: seedRoot,
        args: ['-repo', seedRoot],
      })
      trustHostKey(fixture.knownHosts)
      await page.goto('/')
      await expect(page.locator(TAB)).toHaveCount(1)
      await appReadyForInput(page)
      const wsInfo = await resolveBackend(page)
      const profileName = `e2e-ssh-stop-${Date.now()}`
      await rpc(page, wsInfo, 'profiles.create', {
        type: 'ssh',
        name: profileName,
        options: {
          host: fixture.host,
          port: fixture.port,
          user: fixture.user,
          keyPath: fixture.userKey,
        },
      })
      await selectSavedSSHProfile(page, profileName)
      const helperDialog = page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' })
      await expect(helperDialog).toBeVisible({ timeout: 30_000 })
      await helperDialog.getByRole('radio', { name: method }).click()
      await helperDialog.getByRole('button', { name: 'Continue' }).click()
      await expect(page.locator(TAB)).toHaveCount(2, { timeout: 30_000 })
      if (method === 'Helper') await openHelperPaneAfterServing(page, profileName)
      else await promptReady(page)
      await expect(
        page.locator('.pane.active').getByRole('status', { name: 'Checking this shell…' }),
      ).toHaveCount(0, { timeout: 30_000 })

      // A command that ends by itself finishes as a block.
      const done = `DONE-${Date.now().toString(36)}`
      await page.keyboard.type(`echo ${done}; sleep 1`)
      await page.keyboard.press('Enter')
      await expect(page.locator('.pane.active .cmd-block', { hasText: done })).not.toHaveClass(
        /cmd-block-running/,
        { timeout: 30_000 },
      )
      await promptReady(page)

      // And a long one ends at Stop.
      const marker = `STOP-${Date.now().toString(36)}`
      await page.keyboard.type(`echo ${marker}; sleep 300`)
      await page.keyboard.press('Enter')
      const running = page.locator('.pane.active .cmd-block-running')
      await expect(running).toHaveCount(1, { timeout: 30_000 })
      await expect(page.locator('.pane.active .terminal-live-grid')).toContainText(marker, {
        timeout: 30_000,
      })

      await running.getByRole('button', { name: 'Stop' }).click()
      await expect(running).toHaveCount(0, { timeout: 15_000 })
      await promptReady(page)
    } finally {
      if (fixture !== null) {
        const markerLine = fixture.lines().find((entry) => entry.startsWith('MARKER='))
        await stopSshd(fixture)
        if (markerLine) {
          rmSync(path.dirname(markerLine.slice(7)), { recursive: true, force: true })
        }
      }
      rmSync(seedRoot, { recursive: true, force: true, maxRetries: 20, retryDelay: 100 })
      rmSync(remoteHome, { recursive: true, force: true, maxRetries: 20, retryDelay: 100 })
    }
  })
}
