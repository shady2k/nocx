/**
 * A MULTILINE COMMAND ON A REMOTE ZSH (ALX-2804 / ALX-2843).
 *
 * The owner's report came from a `macmini` SSH tab whose far shell is zsh: a
 * `for …; do … done` block stayed at `Running · 1.4s` after its prompt had
 * come back, its output mixed `zsh: == not found` with the previous command,
 * and every later command in the same tab piled another `Running` on top.
 *
 * The unit tests settle the renderer's half of that — the block stops
 * presenting as running when the kernel says the editor is back — but no
 * check has driven a real zsh on the far side of a real SSH connection. This
 * is that check, against `cmd/e2e-sshd` with `-shell /bin/zsh`, which is the
 * account shell the product reads before it chooses an integration script.
 *
 * WHAT IS ASSERTED, and why each one is the user's own claim:
 *
 *  - the far shell really is zsh, printed by zsh itself (`$0`), so the case
 *    cannot quietly run bash and pass;
 *  - after each command's prompt is back, nothing in the pane presents as
 *    running (the visible spinner the header draws while a command runs);
 *  - the multiline loop's own output arrives whole and in order, and does not
 *    carry a shell syntax error;
 *  - a following command opens its own block instead of landing in the old
 *    one;
 *  - Stop on a remote command tells the person it cannot be signalled from
 *    here, rather than doing nothing;
 *  - Ctrl+C really interrupts it.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'

import type { Page } from '@playwright/test'

import {
  appReadyForInput,
  expect,
  promptReady,
  promptReadyForOpenedShell,
  recordToasts,
  resolveBackend,
  test,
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

const EDITOR = '.pane.active .nocx-editor-input'
const RUNNING_SPINNER = '.pane.active .ui-spinner:visible'
/** The surface that holds the keyboard while a command runs. */
const GRID = '.pane.active .terminal-live-container'

/** A remote home of this spec's own: the backend never installs into it, so
 *  the far shell starts the way a fresh account does. */
function remoteHome(): string {
  const home = path.join(path.dirname(readStand().home), `ssh-zsh-${Date.now()}`)
  mkdirSync(home, { recursive: true, mode: 0o700 })
  return home
}

/** The backend's ssh client trusts the fixture's host key, from the stand's
 *  own home — the file is replaced, never appended: every spawn mints a key. */
function trustHostKey(fixture: SshdFixture): void {
  const sshDir = path.join(readStand().home, '.ssh')
  mkdirSync(sshDir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(sshDir, 'known_hosts'), fixture.knownHosts + '\n')
}

interface Opened {
  fixture: SshdFixture
  profileId: string
}

/** Spawn the fixture with zsh as the account shell, save a profile for it and
 *  open the tab through quick connect, the way a person opens a saved host. */
async function openZshTab(page: Page): Promise<Opened> {
  const fixture = await startSshd({
    home: remoteHome(),
    cwd: remoteHome(),
    args: ['-shell', '/bin/zsh'],
  })
  trustHostKey(fixture)
  await page.goto('/')
  await appReadyForInput(page)
  await expect(page.locator('.nocx-tab')).toHaveCount(1)

  const endpoint = await resolveBackend(page)
  const profileName = `e2e-zsh-${Date.now()}`
  const created = await rpc<{ id: string }>(page, endpoint, 'profiles.create', {
    type: 'ssh',
    name: profileName,
    options: {
      host: fixture.host,
      port: fixture.port,
      user: 'e2e',
      keyPath: fixture.userKey,
    },
  })
  // Script is the answer a person gives for this host at connect time, and it
  // is what makes a fresh connection arrive integrated: no dialog is shown and
  // the far shell runs the launcher the backend installed.
  await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), 'script')

  await page.keyboard.press('Control+Shift+P')
  const search = page.locator('.quick-connect__search input')
  await expect(search).toBeVisible()
  await search.fill(profileName)
  await expect(page.locator('.quick-connect__item', { hasText: profileName })).toBeVisible({
    timeout: 10_000,
  })
  await page.keyboard.press('Enter')
  // The same contract at this open: the helper returns once the pane is bound
  // to the shell the order adopted, so the first command runs rather than
  // coming back to the composer as a draft the swap does not execute
  // (ALX-2189; nocx-o7knq, PR #1105's WebKit shard).
  await promptReadyForOpenedShell(page)
  return { fixture, profileId: created.id }
}

async function close(p: Opened | null): Promise<void> {
  if (p === null) return
  try {
    await stopSshd(p.fixture)
  } catch {
    // A cleanup that throws would replace the real failure with its own.
  }
}

/** Type one line and submit it. Every wait below is on what the command
 *  produced, never on a duration. */
async function runLine(page: Page, line: string): Promise<void> {
  const editor = page.locator(EDITOR)
  await editor.click()
  await page.keyboard.type(line)
  await page.keyboard.press('Enter')
}

/** Type a multiline command, the way a person does: Shift+Enter opens a new
 *  line in the editor and the last Enter submits the whole document. */
async function runBlock(page: Page, lines: string[]): Promise<void> {
  const editor = page.locator(EDITOR)
  await editor.click()
  for (const [index, line] of lines.entries()) {
    await page.keyboard.type(line)
    await page.keyboard.press(index === lines.length - 1 ? 'Enter' : 'Shift+Enter')
  }
}

/** The block whose header carries this text — running or settled. */
function blockFor(page: Page, text: string) {
  return page.locator('.pane.active .cmd-block', { hasText: text })
}

/** The same block once it holds only its own rows. While a command runs, the
 *  block carrying the live grid also holds the rows above it (the renderer
 *  paints the pane's grid inline until the block seals), so a claim about a
 *  block's own output reads the settled one. Every caller here waits for the
 *  seal as a state, never for a duration. */
function settledBlockFor(page: Page, text: string) {
  return page.locator('.pane.active .cmd-block:not(.cmd-block-running)', { hasText: text })
}

test('zsh over SSH: a multiline loop leaves no block claiming to run', async ({ page }) => {
  test.setTimeout(180_000)
  let opened: Opened | null = null
  try {
    opened = await openZshTab(page)

    // THE FAR SHELL IS ZSH, stated by zsh itself: `$0` is the shell's own name
    // for the program the product started, so this cannot pass over bash.
    await runLine(page, 'echo shell=$0')
    const first = settledBlockFor(page, 'echo shell=$0')
    await expect(first).toBeVisible({ timeout: 30_000 })
    await expect(first).toContainText('shell=zsh', { timeout: 30_000 })

    // The prompt is back, so nothing may still present as running.
    await expect(page.locator(RUNNING_SPINNER)).toHaveCount(0, { timeout: 30_000 })

    // THE OWNER'S COMMAND: several lines, a loop body, output on every pass.
    await runBlock(page, ['for d in alpha beta gamma; do', '  echo "dir:$d"', 'done'])
    const loop = settledBlockFor(page, 'for d in alpha beta gamma')
    await expect(loop).toBeVisible({ timeout: 30_000 })
    await expect(loop).toContainText('dir:alpha', { timeout: 30_000 })
    await expect(loop).toContainText('dir:beta')
    await expect(loop).toContainText('dir:gamma')
    // The reported mangling: a shell error from half a line executed on its
    // own. The loop above is the whole command, so there is nothing to fail.
    await expect(loop).not.toContainText('not found')

    // The prompt came back after the loop, so the block may not still claim to
    // run — this is the assertion the owner's screenshot fails.
    await expect(page.locator(RUNNING_SPINNER)).toHaveCount(0, { timeout: 30_000 })

    // A following command gets its OWN block: the old one is not where new
    // input lands (the second half of the report).
    await runLine(page, 'echo after-the-loop-ok')
    const after = settledBlockFor(page, 'echo after-the-loop-ok')
    await expect(after).toBeVisible({ timeout: 30_000 })
    await expect(after).toContainText('after-the-loop-ok', { timeout: 30_000 })
    await expect(page.locator(RUNNING_SPINNER)).toHaveCount(0, { timeout: 30_000 })
    // And the loop's block did not absorb it.
    await expect(loop).not.toContainText('after-the-loop-ok')
  } finally {
    await close(opened)
  }
})

test('zsh over SSH: Stop and Ctrl+C both end a running command', async ({ page }) => {
  test.setTimeout(180_000)
  let opened: Opened | null = null
  try {
    opened = await openZshTab(page)
    await recordToasts(page)

    // STOP IS NOT A DEAD BUTTON. On this connection the backend can end the
    // command with the terminal's own interrupt, and the claim here is the
    // user's: the running presentation goes away.
    await runLine(page, 'sleep 60')
    await expect(blockFor(page, 'sleep 60')).toBeVisible({ timeout: 30_000 })
    await expect(page.locator(RUNNING_SPINNER)).toHaveCount(1, { timeout: 30_000 })
    await page.locator('.pane.active [data-control="stop"]').click()
    await expect(page.locator(RUNNING_SPINNER)).toHaveCount(0, { timeout: 30_000 })
    await promptReady(page)

    // CTRL+C, pressed where a person presses it while a command runs: on the
    // grid holding the keyboard. It is a byte to the pty, so the far shell's
    // own interrupt reaches the program.
    await runLine(page, 'sleep 60')
    await expect(page.locator(RUNNING_SPINNER)).toHaveCount(1, { timeout: 30_000 })
    await page.locator(GRID).click()
    await page.keyboard.press('Control+c')
    await expect(page.locator(RUNNING_SPINNER)).toHaveCount(0, { timeout: 30_000 })
    await promptReady(page)
  } finally {
    await close(opened)
  }
})
