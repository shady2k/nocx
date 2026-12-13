/**
 * e2e: Q10 on the healthy host — blocks, never a raw screen, and a repeat open
 * that stays near a second (design §3 Q10; nocx-oalo1.8.5).
 *
 * # What this row asserts
 *
 * The `data-attempt` history of the pane's head is recorded from before Enter,
 * so "a plain shell was never shown, not for one frame" is a fact about the whole
 * open (design §5.2: a healthy host paints no raw screen and opens one channel).
 * The first command's block and its output are the other half: the shell the
 * person got is the integrated one. The repeat open runs through the same relay
 * at 25 ms per direction (~50 ms RTT, well under `quality.slow`'s 500 ms), and
 * the head's own printed duration is read when its block appears; the assertion
 * is a CEILING of 5 s, not the owner's 1 436 ms, because what it catches is an
 * install returning to the open path — tens of seconds — and not the speed of
 * this machine.
 *
 * # The race rows' stimulus, and what makes them deterministic
 *
 * The stimulus is THE ACCOUNT'S OWN RC HOLDING THE INTEGRATED BOOTSTRAP, not a
 * slowed link. `fault-proxy.ts` at 1.5 s per direction used to be the delay,
 * and it staged something else: the SFTP bundle publish and the lifecycle
 * handshake crossed the same slowed link, the publish answered
 * `write-refused`, and the candidate failed for a reason that has nothing to
 * do with the race — `plain:failed` was honest but beside the point (CI run
 * 46362852343: `duration_ms=63048`, `publish=failed:write-refused`,
 * `cause=hello-timeout`). Slowing the link and then asserting which shell won
 * measures the link, not the order.
 *
 * So each row holds the one thing the race is about: the INTEGRATED shell's
 * startup. The remote home's `.bashrc` waits for a file the spec creates and
 * writes a marker when it runs — a STATE the spec waits for, never a duration
 * — and the wait is guarded by `__nocx_loaded=launcher`, the variable the
 * launcher sets before it sources the file (the bash rcfile template in
 * internal/shellintegration). The plain shell is an ordinary `bash -i`, does
 * not carry it, and therefore reaches its prompt and stays the person's
 * working shell. The pause expires with the integrated attempt genuinely
 * mid-bootstrap, and the spec's own release is what lets it finish.
 *
 * The rows assert the ORDER the pane's `data-attempt` went through:
 *
 *  - nothing typed → the proved shell replaces the plain one, quietly
 *    (`plain:*`, then `integrated:none`), and its blocks work;
 *  - typed → the plain shell STAYS (a replaced shell is never a quiet act),
 *    the head offers "Switch to blocks", and the press opens a new shell over
 *    the integration.
 *
 * THE TYPED ROW TYPES AT THE GRID, because the plain shell is what the pane
 * shows: its bytes go through `session.intent` — the path the order counts
 * (nocx-oalo1.8.8) — and the fixture's input log is the far program's own
 * account that they were delivered before anything was released.
 */
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import { appReadyForInput, expect, promptReady, resolveBackend, test, type Page } from './harness'
import { startFaultProxy, type FaultProxy } from './fault-proxy'
import { readStand } from './stand'
import {
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
  type SshdFixture,
} from './sshd-fixture'

const PANE = '.pane.active'
const HEAD = `${PANE} [data-testid="connection-head"]`
const EDITOR = `${PANE} .nocx-editor-input`
const BLOCKS = `${PANE} .cmd-block`
const QUICK_CONNECT = '.quick-connect__search input'

interface Stand {
  readonly root: string
  readonly home: string
  /** Where the fixture records what its shell channels received, when the row
   *  asked for it with `inputLog`. */
  readonly logRoot: string | null
  readonly sshd: SshdFixture
}

interface StandOptions {
  /** Runs against the disposable home before the fixture starts. */
  prepare?: (home: string) => void
  /** Record each shell channel's input, announced by the fixture as
   *  `INPUTLOG=<path> KIND=<shell|exec>`. */
  inputLog?: boolean
}

/** Start a fixture on its own disposable home, recording its pty input. */
async function startStand(options: StandOptions = {}): Promise<Stand> {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-order-'))
  const home = path.join(root, 'home')
  mkdirSync(home, { recursive: true, mode: 0o700 })
  const logRoot = path.join(root, 'input')
  if (options.inputLog === true) mkdirSync(logRoot, { recursive: true, mode: 0o700 })
  options.prepare?.(home)
  const sshd = await startSshd({
    home,
    cwd: home,
    args: options.inputLog === true ? ['-input-log', logRoot] : [],
  })
  return { root, home, logRoot: options.inputLog === true ? logRoot : null, sshd }
}

/** Single-quote a path for the account's bash, the way a shell would. */
function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`
}

interface ShellHold {
  /** Writing this file lets the login shell's rc finish. */
  readonly release: string
  /** Written by the rc itself: the state that says it ran. */
  readonly started: string
}

/**
 * Hold the INTEGRATED shell in the account's own rc, before its prompt, and
 * let the spec's file end the hold.
 *
 * THE GUARD IS THE WHOLE POINT: the launcher sets `__nocx_loaded=launcher`
 * before it sources the user's `~/.bashrc` (internal/shellintegration's bash
 * rcfile template), while the plain shell is an ordinary `bash -i` and has no
 * such variable. So the file holds exactly the attempt the race is about: the
 * integrated one stands in its startup, the plain one reaches its prompt and
 * stays the person's working shell. A hold on both would be a broken account
 * rather than a slow integration, and the typed row could never type into the
 * shell it is given.
 *
 * `started` is the launcher's own account of having run the rc — inside the
 * guarded branch, before the wait — so the spec waits for a state rather than
 * a duration.
 */
function plantShellHold(home: string): ShellHold {
  const release = path.join(home, '.startup-release')
  const started = path.join(home, '.startup-started')
  const hold = [
    // The marker is the rc's FIRST act inside the branch, so it proves the
    // launcher really ran the file and is waiting.
    `  printf 'started\\n' > ${shellQuote(started)}`,
    `  while [ ! -e ${shellQuote(release)} ]; do sleep 0.02; done`,
  ]
  writeFileSync(
    path.join(home, '.bashrc'),
    [`if [ "\${__nocx_loaded:-}" = launcher ]; then`, ...hold, 'fi', ''].join('\n'),
  )
  return { release, started }
}

/** Put the fixture's host key where the backend reads it, for the port the
 *  profile dials (the relay when a row puts one in front). REPLACED, never
 *  appended: every spawn mints a fresh key and the stand's home is shared. */
function trustHostKey(fixture: SshdFixture, dialPort: number): void {
  const rest = fixture.knownHosts.slice(fixture.knownHosts.indexOf(' ') + 1)
  const dir = path.join(readStand().home, '.ssh')
  mkdirSync(dir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(dir, 'known_hosts'), `[127.0.0.1]:${dialPort} ${rest}\n`)
}

async function createProfile(
  page: Page,
  options: { name: string; port: number; keyPath: string },
): Promise<string> {
  const endpoint = await resolveBackend(page)
  const created = await rpc<{ id: string }>(page, endpoint, 'profiles.create', {
    type: 'ssh',
    name: options.name,
    options: { host: '127.0.0.1', port: options.port, user: 'e2e', keyPath: options.keyPath },
  })
  return created.id
}

async function answerHostMethod(
  page: Page,
  fixture: SshdFixture,
  method: 'raw' | 'script' | 'helper',
): Promise<void> {
  const endpoint = await resolveBackend(page)
  await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), method)
}

/** Open the saved connection from the palette and answer once the pane it made
 *  is the active one. */
async function openSavedProfile(page: Page, name: string): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator(QUICK_CONNECT)
  await expect(search).toBeVisible()
  await search.fill(name)
  const row = page.locator('.quick-connect__item:not(.quick-connect__item--system)', {
    hasText: name,
  })
  await expect(row).toBeVisible({ timeout: 10_000 })
  await expect(row).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Enter')
  await expect(page.locator(HEAD)).toBeVisible({ timeout: 60_000 })
}

/**
 * Record every `data-attempt` the pane's head carries, from now on.
 *
 * It is the pane's own statement of the order's state (`plain:trying`,
 * `plain:ready`, `integrated:none`), and recording it from before Enter is what
 * lets Q10 say "a plain shell was never shown, not for one frame" — a single
 * read cannot.
 */
async function recordAttempts(page: Page): Promise<void> {
  await page.evaluate(() => {
    const state = { values: [] as string[] }
    ;(window as unknown as { __attempts: typeof state }).__attempts = state
    const record = (): void => {
      for (const head of document.querySelectorAll<HTMLElement>(
        '.pane [data-testid="connection-head"]',
      )) {
        const value = head.dataset.attempt
        if (value === undefined || value === '') continue
        if (state.values[state.values.length - 1] !== value) state.values.push(value)
      }
    }
    record()
    const observer = new MutationObserver(record)
    observer.observe(document.body, {
      subtree: true,
      childList: true,
      attributes: true,
      characterData: true,
    })
    ;(window as unknown as { __attemptsObserver: MutationObserver }).__attemptsObserver = observer
  })
}

async function attempts(page: Page): Promise<string[]> {
  return page.evaluate(
    () => (window as unknown as { __attempts?: { values: string[] } }).__attempts?.values ?? [],
  )
}

async function stopRecordingAttempts(page: Page): Promise<void> {
  await page.evaluate(() => {
    ;(
      window as unknown as { __attemptsObserver?: MutationObserver }
    ).__attemptsObserver?.disconnect()
  })
}

/** Type a line at the integrated shell's composer and press Enter. */
async function runAtComposer(page: Page, line: string): Promise<void> {
  await expect(page.locator(EDITOR)).toBeVisible({ timeout: 90_000 })
  await promptReady(page)
  const editor = page.locator(EDITOR)
  await editor.click()
  await editor.pressSequentially(line)
  await editor.press('Enter')
}

/** The head's printed duration in milliseconds, from `Connected · <formatElapsed>`. */
function connectedMs(text: string): number {
  const after = /Connected · ([^·]+)/.exec(text)?.[1]?.trim()
  if (after === undefined) {
    throw new Error(`the head does not print a Connected duration: ${JSON.stringify(text)}`)
  }
  const msMatch = /^(\d+)ms$/.exec(after)
  if (msMatch !== null) return Number(msMatch[1])
  const secMatch = /^(\d+(?:\.\d+)?)s$/.exec(after)
  if (secMatch !== null) return Math.round(Number(secMatch[1]) * 1000)
  const minMatch = /^(\d+)m (\d+)s$/.exec(after)
  if (minMatch !== null) return (Number(minMatch[1]) * 60 + Number(minMatch[2])) * 1000
  const hourMatch = /^(\d+)h (\d+)m$/.exec(after)
  if (hourMatch !== null) return (Number(hourMatch[1]) * 60 + Number(hourMatch[2])) * 60_000
  const dayMatch = /^(\d+)d (\d+)h$/.exec(after)
  if (dayMatch !== null) return (Number(dayMatch[1]) * 24 + Number(dayMatch[2])) * 3_600_000
  throw new Error(`the head does not print a Connected duration: ${JSON.stringify(text)}`)
}

async function closeRow(
  page: Page,
  profileId: string | null,
  stand: Stand | null,
  proxy: FaultProxy | null = null,
): Promise<void> {
  try {
    if (profileId !== null) {
      const endpoint = await resolveBackend(page)
      await rpc(page, endpoint, 'profiles.delete', { id: profileId })
    }
  } catch {
    // The test's own failure is the one to report.
  }
  await proxy?.close().catch(() => {})
  if (stand !== null) {
    await stopSshd(stand.sshd)
    rmSync(stand.root, { recursive: true, force: true })
  }
}

test.use({ viewport: { width: 1280, height: 800 } })

/**
 * Row 3 — Q10, the healthy host: blocks, never a plain screen, and a repeat open
 * that stays near a second.
 *
 * The history of `data-attempt` is recorded from before Enter, so "no raw
 * screen was ever painted" is a fact about every frame of the open. The repeat
 * open runs through the same relay at 25 ms per direction (~50 ms RTT, well
 * under `quality.slow`'s 500 ms), and the head's own printed duration is read
 * when its block appears. The assertion is a CEILING of 5 s, not the owner's
 * 1 436 ms: what it catches is an install returning to the open path, which costs
 * tens of seconds, not the speed of this machine.
 */
test('a healthy host paints blocks, never a plain shell, and reopens near a second (Q10)', async ({
  page,
}) => {
  test.setTimeout(240_000)
  const name = `e2e-order-healthy-${Date.now()}`
  let stand: Stand | null = null
  let proxy: FaultProxy | null = null
  let profileId: string | null = null
  try {
    stand = await startStand()
    proxy = await startFaultProxy(stand.sshd.host, stand.sshd.port)
    trustHostKey(stand.sshd, proxy.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordAttempts(page)
    profileId = await createProfile(page, {
      name,
      port: proxy.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'script')

    await openSavedProfile(page, name)
    const first = `healthy-first-${Date.now()}`
    await runAtComposer(page, `echo ${first}`)
    const block = page.locator(BLOCKS, { hasText: first }).first()
    await expect(block).toHaveAttribute('data-outcome', 'success', { timeout: 60_000 })
    await expect(block.locator(':scope > .cmd-output')).toContainText(first)
    const firstDuration = connectedMs((await page.locator(HEAD).textContent()) ?? '')

    // THE REPEAT OPEN AT ~50 ms RTT.
    proxy.slow(25)
    await openSavedProfile(page, name)
    const second = `healthy-second-${Date.now()}`
    await runAtComposer(page, `echo ${second}`)
    const secondBlock = page.locator(BLOCKS, { hasText: second }).first()
    await expect(secondBlock).toHaveAttribute('data-outcome', 'success', { timeout: 60_000 })
    await expect(secondBlock.locator(':scope > .cmd-output')).toContainText(second)
    const secondDuration = connectedMs((await page.locator(HEAD).textContent()) ?? '')

    await stopRecordingAttempts(page)
    const history = await attempts(page)
    console.log(
      'Q10 durations ms',
      JSON.stringify({ first: firstDuration, second: secondDuration }),
    )
    expect(
      history.filter((value) => value.startsWith('plain')),
      `a plain shell was shown on a healthy host: ${JSON.stringify(history)}`,
    ).toEqual([])
    expect(secondDuration, `the repeat open printed ${secondDuration} ms`).toBeLessThan(5000)
  } finally {
    await stopRecordingAttempts(page).catch(() => {})
    await closeRow(page, profileId, stand, proxy)
  }
})

/**
 * Row 4a — design §5.2's quiet swap: nothing was typed, so the shell that
 * proved itself behind the plain one takes its place, and the pane the person
 * is left with is the integrated one (nocx-oalo1.8.8).
 *
 * The held login shell is the stimulus and not the assertion: the account's
 * rc keeps the integrated attempt from reaching its prompt inside the
 * product's own three-second pause, so the plain shell is shown first, and the
 * pause expires with nothing typed. The spec's release then lets the launcher
 * finish; the row reads the order's own frames — `plain:*`, then
 * `integrated:none` — and the block a submitted line becomes.
 */
test('a proved shell nobody typed into replaces the plain one and paints blocks (§5.2)', async ({
  page,
}) => {
  test.setTimeout(300_000)
  const name = `e2e-order-quiet-${Date.now()}`
  let stand: Stand | null = null
  const proxy: FaultProxy | null = null
  let profileId: string | null = null
  try {
    // THE HOLD IS PLANTED BEFORE THE FIXTURE STARTS: the account's own rc is
    // what the launcher sources, so the state exists before the first shell
    // does.
    let hold: ShellHold | null = null
    stand = await startStand({
      prepare: (home) => {
        hold = plantShellHold(home)
      },
    })
    // THE RELAY IS NOT THE STIMULUS HERE, and this row does not dial through
    // one: a slowed link starved the bundle publish on the way to the race.
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordAttempts(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'script')

    await openSavedProfile(page, name)
    // THE PLAIN SHELL IS WHAT THE PANE HAS FIRST: the held rc kept the
    // integrated attempt from proving inside the pause.
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', /^plain:/, {
      timeout: 180_000,
    })
    // THE INTEGRATED ATTEMPT IS REALLY IN ITS STARTUP — the account rc ran and
    // is waiting — not merely slow. The line is a state the fixture's own rc
    // writes, so nothing here waits out a delay.
    await expect
      .poll(() => existsSync(hold!.started), {
        timeout: 60_000,
        message: 'the login shell never reached the account rc that holds it',
      })
      .toBe(true)
    // NOTHING TYPED, so the release is the only thing left to end the race.
    writeFileSync(hold!.release, '')
    // THE QUIET SWAP: the proved shell takes the pane and nothing is offered.
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', 'integrated:none', {
      timeout: 180_000,
    })

    // AND THE PANE IS THE PROVED SHELL: a submitted line becomes a block with
    // its output, drawn from the session the swap adopted.
    const marker = `quiet-swap-${Date.now()}`
    await runAtComposer(page, `echo ${marker}`)
    const block = page.locator(BLOCKS, { hasText: marker }).first()
    await expect(block).toHaveAttribute('data-outcome', 'success', { timeout: 60_000 })
    await expect(block.locator(':scope > .cmd-output')).toContainText(marker)

    await stopRecordingAttempts(page)
    const history = await attempts(page)
    console.log('quiet swap attempt history', JSON.stringify(history))
    expect(
      history.some((value) => value.startsWith('plain:')),
      JSON.stringify(history),
    ).toBe(true)
    expect(history, JSON.stringify(history)).toContain('integrated:none')
  } finally {
    await stopRecordingAttempts(page).catch(() => {})
    await closeRow(page, profileId, stand, proxy)
  }
})

/**
 * Row 4b — design §5.2's other half: a person typed into the plain shell, so it
 * stays until the person requests the proved shell waiting behind it.
 *
 * THE TYPED SURFACE IS THE GRID, because the plain shell is what the pane
 * shows: the composer belongs to the startup interval a shell that is still
 * proving itself opens, and the plain shell here has proved nothing to wait
 * for — its prompt is its own. The bytes are typed at the live terminal, and
 * the fixture's own input log is what says they were DELIVERED to the far pty
 * before the spec releases anything.
 *
 * THE HOLD IS THE INTEGRATED SHELL'S ALONE (`plantShellHold`): the launcher's
 * rc sources the account's `.bashrc` with `__nocx_loaded=launcher` set, so the
 * guarded wait keeps the attempt mid-startup while the plain shell reaches its
 * prompt and stays usable. Without the guard the row would hold the person's
 * shell too and could never type into it.
 *
 * The order counts the person's input on the plain channel (the helper's tap),
 * not the bytes the renderer wrote, so the proof that lands after the release
 * finds the shell typed into and keeps it: `plain:ready`, the head's "Blocks
 * are ready", and the press adopts the proved shell.
 */
test('a shell somebody typed into keeps the plain shell and offers the blocks on request (§5.2)', async ({
  page,
}) => {
  test.setTimeout(300_000)
  const name = `e2e-order-typed-${Date.now()}`
  const typed = 'echo typed-while-the-attempt-races'
  let stand: Stand | null = null
  const proxy: FaultProxy | null = null
  let profileId: string | null = null
  try {
    // THE HOLD IS PLANTED BEFORE THE FIXTURE STARTS, and the fixture records
    // each shell channel's input: the typed row's proof is the far program's
    // own account of what arrived.
    let hold: ShellHold | null = null
    stand = await startStand({
      inputLog: true,
      prepare: (home) => {
        hold = plantShellHold(home)
      },
    })
    // THE RELAY IS NOT THE STIMULUS, exactly as in the quiet-swap row: a
    // slowed link starves the bundle publish before the race begins.
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordAttempts(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'script')

    await openSavedProfile(page, name)
    // THE PLAIN SHELL IS SHOWN while the attempt is still racing: the held rc
    // kept the integrated shell inside its startup through the pause.
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', /^plain:/, {
      timeout: 180_000,
    })
    // AND THE ATTEMPT IS REALLY THERE — the launcher ran the guarded rc and is
    // waiting — which is a state, not a delay.
    await expect
      .poll(() => existsSync(hold!.started), {
        timeout: 60_000,
        message: 'the integrated shell never reached the account rc that holds it',
      })
      .toBe(true)

    // THE PERSON TYPES AT THE SHELL THEY HAVE: the plain one's grid, not the
    // startup composer.
    const live = page.locator(`${PANE} .terminal-live-container`)
    await expect(live).toBeVisible({ timeout: 180_000 })
    await live.click()
    await page.keyboard.type(typed)
    await page.keyboard.press('Enter')

    // DELIVERED BEFORE ANYTHING IS RELEASED, from the fixture's own record of
    // the plain channel. The launcher's channel is `KIND=exec`, and the plain
    // login shell's is `KIND=shell`; a plain channel has no bootstrap frames,
    // so the file is the bytes the pty received.
    const plainLog = (): string => {
      const lines = stand!.sshd.lines()
      const line = lines
        .filter((value) => value.startsWith('INPUTLOG=') && value.endsWith(' KIND=shell'))
        .at(-1)
      if (line === undefined) return ''
      const file = line.slice('INPUTLOG='.length).split(' ')[0]
      return existsSync(file) ? readFileSync(file, 'utf8') : ''
    }
    await expect
      .poll(plainLog, {
        timeout: 60_000,
        intervals: [100],
        message: 'the plain shell never received the typed line',
      })
      .toContain(typed)

    // ONLY NOW DOES THE ATTEMPT GET TO FINISH. The shell it finds is one
    // somebody typed into, so it is kept and offered, never swapped in.
    writeFileSync(hold!.release, '')
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', 'plain:ready', {
      timeout: 180_000,
    })
    await expect(page.locator(HEAD)).toContainText('Blocks are ready')
    const switchToBlocks = page.locator(`${HEAD} .ui-button`)
    await expect(switchToBlocks).toHaveText('Switch to blocks')

    // NOTHING SWAPPED UNDER THE PERSON: the history reached `plain:ready` and
    // never an integrated shell on its own.
    await stopRecordingAttempts(page)
    const history = await attempts(page)
    console.log('typed race attempt history', JSON.stringify(history))
    expect(history, JSON.stringify(history)).toContain('plain:ready')
    expect(
      history.filter((value) => value.startsWith('integrated')),
      `a quiet swap happened over a shell somebody typed into: ${JSON.stringify(history)}`,
    ).toEqual([])
    await recordAttempts(page)

    // The confirmed press shows the proved shell before the next command.
    await switchToBlocks.click()
    const confirm = page
      .getByRole('dialog')
      .filter({ hasText: 'Switch to blocks and end 1 shell(s)?' })
    await expect(confirm).toBeVisible()
    // The press disables the head button. A fresh connection observation
    // (including a keepalive measurement) re-enables it while the question
    // is still open. This exercises confirmation against the newer epoch.
    await expect(switchToBlocks).toBeEnabled({ timeout: 45_000 })
    await expect(switchToBlocks).toHaveText('Switch to blocks')
    await confirm.getByRole('button', { name: 'Switch to blocks', exact: true }).click()
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', 'integrated:none')
    const marker = `typed-then-blocks-${Date.now()}`
    await runAtComposer(page, `echo ${marker}`)
    const block = page.locator(BLOCKS, { hasText: marker }).first()
    await expect(block).toHaveAttribute('data-outcome', 'success', { timeout: 90_000 })
    await expect(block.locator(':scope > .cmd-output')).toContainText(marker)
  } finally {
    await stopRecordingAttempts(page).catch(() => {})
    await closeRow(page, profileId, stand, proxy)
  }
})
