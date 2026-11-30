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
 * # The race rows of §5.2, and what makes them deterministic
 *
 * The stimulus is a LINK SLOW ENOUGH THAT THE INTEGRATED ATTEMPT CANNOT PROVE
 * ITSELF INSIDE THE PRODUCT'S OWN PAUSE (`fault-proxy.ts` at 1.5 s per
 * direction, so a spawn and its launcher handshake cost several seconds against
 * the three-second pause). Nothing here waits out that delay: the rows assert
 * the ORDER the pane's `data-attempt` went through — `plain:*` first, then
 * either `integrated:none` (the quiet swap) or `plain:ready` (kept for a press)
 * — and the product's own transition is the fact. A fast machine makes the
 * integrated attempt prove first, the history then has no `plain:*`, and the row
 * says so instead of quietly passing.
 *
 * The two rows are §5.2's two halves of the same race:
 *
 *  - nothing typed → the proved shell replaces the plain one, quietly, and its
 *    blocks work;
 *  - typed → the plain shell STAYS (a replaced shell is never a quiet act), the
 *    head offers "Switch to blocks", and the press opens a new shell over the
 *    integration.
 *
 * TYPING GOES THROUGH `session.intent` (the composer), which is the path a
 * person's keystrokes take in this pane and the path the order has to count
 * (nocx-oalo1.8.8): the raw data plane's tap saw only what was written to the
 * channel, never what the helper's own session owner wrote.
 */
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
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
  readonly sshd: SshdFixture
}

/** Start a fixture on its own disposable home, recording its pty input. */
async function startStand(): Promise<Stand> {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-order-'))
  const home = path.join(root, 'home')
  mkdirSync(home, { recursive: true, mode: 0o700 })
  const sshd = await startSshd({ home, cwd: home })
  return { root, home, sshd }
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

/** The head's printed duration in milliseconds, from `Connected · X.Y s`. */
function connectedMs(text: string): number {
  // The head's clock is the observation's own stateMs plus the time since it
  // was observed; a clock that is a hair ahead prints a small negative number
  // (`Connected · -0.2 s`), which reads as "just now" and is floored to zero
  // rather than treated as a missing duration.
  const match = /Connected · (-?\d+(?:\.\d+)?) s/.exec(text)
  if (match === null) {
    throw new Error(`the head does not print a Connected duration: ${JSON.stringify(text)}`)
  }
  return Math.max(0, Math.round(Number(match[1]) * 1000))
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
 * The delay is the stimulus and not the assertion: the integrated attempt
 * cannot prove itself inside the product's own three-second pause, so the plain
 * shell is shown first, and the pause expires with nothing typed. From there the
 * row reads the order's own frames — `plain:*`, then `integrated:none` — and the
 * block a submitted line becomes.
 */
test('a proved shell nobody typed into replaces the plain one and paints blocks (§5.2)', async ({
  page,
}) => {
  test.setTimeout(300_000)
  const name = `e2e-order-quiet-${Date.now()}`
  let stand: Stand | null = null
  let proxy: FaultProxy | null = null
  let profileId: string | null = null
  try {
    stand = await startStand()
    proxy = await startFaultProxy(stand.sshd.host, stand.sshd.port)
    proxy.slow(1500)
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
    // THE PLAIN SHELL IS WHAT THE PANE HAS FIRST: the attempt missed the pause.
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', /^plain:/, {
      timeout: 180_000,
    })
    // NOTHING TYPED, so the order swaps quietly and nothing is offered.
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
 * STAYS, and the integration that proved itself behind it is offered as a new
 * shell on request (nocx-oalo1.8.8).
 *
 * THE TYPING GOES THROUGH THE COMPOSER (`session.intent`). That is the path this
 * pane's keystrokes take, and the one the order had to learn to count: the raw
 * channel's input tap saw only what was written to the channel, so an order that
 * read it alone performed the quiet swap over a shell somebody was typing into.
 */
test('a shell somebody typed into keeps the plain shell and offers the blocks on request (§5.2)', async ({
  page,
}) => {
  test.setTimeout(300_000)
  const name = `e2e-order-typed-${Date.now()}`
  let stand: Stand | null = null
  let proxy: FaultProxy | null = null
  let profileId: string | null = null
  try {
    stand = await startStand()
    proxy = await startFaultProxy(stand.sshd.host, stand.sshd.port)
    proxy.slow(1500)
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
    // THE PLAIN SHELL IS SHOWN while the attempt is still racing.
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', /^plain:/, {
      timeout: 180_000,
    })

    // THE PERSON TYPES, through the composer — the intent path the order counts.
    const editor = page.locator(EDITOR)
    await expect(editor).toBeVisible({ timeout: 90_000 })
    await editor.click()
    await editor.pressSequentially('echo typed-while-the-attempt-races')
    await editor.press('Enter')

    // THE SHELL STAYS PLAIN, and the proved integration is a PRESS away: the
    // head says the blocks are ready and the button says what it does.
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

    // THE PRESS OPENS A NEW SHELL OVER THE INTEGRATION, and its blocks work.
    await switchToBlocks.click()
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
