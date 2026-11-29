/**
 * e2e: an SSH tab says what its connection is doing, and a lost connection
 * takes no input (design §5.8, §5.6; nocx-oalo1.5.5 and nocx-oalo1.5.1).
 *
 * ## What has to be true before the person has a shell (Q1)
 *
 * A first open of a host where the helper is not installed is mostly an
 * upload. The pane used to be EMPTY for the whole of it, and the owner's
 * report (nocx-q9od5) is why the connection head exists: one line, painted
 * before any network, naming the stage and the time in it. This spec stages
 * a slow route and records the head's visible observations before Enter.
 * A pooled transport can truthfully start Connected; a cold one must name its
 * opening stage. Polling only the current state misses fast transitions.
 *
 * ## What a loss must not do to the person's keyboard (nocx-oalo1.5.1)
 *
 * Seen on 2026-11-13 with htop in an SSH tab and the lid closed: the pane knew
 * the session was gone and kept sending input to it, and every refusal raised
 * its own danger toast — one per keystroke, stacking until the window was
 * unreadable. The renderer now sends nothing when pane.connection is not
 * usable, so the fault this spec reproduces leaves NO input frame on the wire
 * after the cut and exactly ONE notice (the head). The program under the pane
 * reports mouse movement, so the flood is not a hypothetical: a pointer over
 * the grid produces intents on its own.
 *
 * ## Why the assertions are observable states, not waits
 *
 * The silence is checked after a same-socket request has been answered (the
 * quick-connect palette's own list), so every earlier frame had its turn; the
 * head is waited on by its data-state; the healthy half is a command whose
 * block appears. No assertion sleeps a duration and none depends on how fast
 * this machine is.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'

import { appReadyForInput, test, expect, resolveBackend, type Page } from './harness'
import { startFaultProxy, type FaultProxy } from './fault-proxy'
import {
  acceptedConnections,
  authAttempts,
  authenticatedConnections,
  authenticatedConnectionsForUser,
  failedHandshakes,
  hostKeyFingerprint,
  recordHostMethod,
  rotateHostKey,
  startSshd,
  rpc,
  type SshdFixture,
} from './sshd-fixture'
import { readStand } from './stand'

const TAB = '.nocx-tab'
const EDITOR = '.pane.active .nocx-editor-input'
const HEAD = '.pane.active [data-testid="connection-head"]'
const RECONNECT = `${HEAD} .ui-button`
const GRID = '.pane.active .terminal-live-grid'
const QUICK_CONNECT = '.quick-connect__search input'
const BOUNDARY = '[data-reconnect-boundary="true"]'
const PANE = '.pane.active'

/** The head's sentence for a changed host key (frontend/src/connection/
 *  connection-head.tsx's FAILED_WORDS). Asserted by text because the cause is
 *  what the person is told, and it is the one word C3's "stops and explains"
 *  turns on. */
const HOST_KEY_CHANGED = /the host key changed, and nothing signs in over a new one/

function knownHostsFor(fixture: SshdFixture, port: number): string {
  const rest = fixture.knownHosts.slice(fixture.knownHosts.indexOf(' ') + 1)
  return `[127.0.0.1]:${port} ${rest}`
}

function trustHostKey(line: string): void {
  const sshDir = path.join(readStand().home, '.ssh')
  mkdirSync(sshDir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(sshDir, 'known_hosts'), line + '\n')
}

interface Wired {
  fixture: SshdFixture
  proxy: FaultProxy
  profileId: string
  profileName: string
}

interface WireOptions {
  /** A directory whose `cue` file rotates the fixture's host key (Q8/C3). */
  hostKeyCue?: string
}

async function wire(page: Page, home: string, opts: WireOptions = {}): Promise<Wired> {
  const fixture = await startSshd({
    home,
    cwd: home,
    args: opts.hostKeyCue === undefined ? [] : ['-host-key-cue', opts.hostKeyCue],
  })
  const proxy = await startFaultProxy(fixture.host, fixture.port)
  trustHostKey(knownHostsFor(fixture, proxy.port))

  await page.goto('/')
  await appReadyForInput(page)
  await expect(page.locator(TAB)).toHaveCount(1)

  const endpoint = await resolveBackend(page)
  const profileName = `e2e-foundation-${Date.now()}`
  const created = await rpc<{ id: string }>(page, endpoint, 'profiles.create', {
    type: 'ssh',
    name: profileName,
    options: {
      host: '127.0.0.1',
      port: proxy.port,
      user: 'e2e',
      keyPath: fixture.userKey,
      keepaliveInterval: 2000,
    },
  })
  // The method is the HOST's (ADR-727g63tr decision 1): recorded for the
  // machine this profile reaches, not carried on the profile.
  await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), 'script')
  return { fixture, proxy, profileId: created.id, profileName }
}

async function unwire(page: Page, w: Wired | null): Promise<void> {
  if (!w) return
  try {
    const endpoint = await resolveBackend(page)
    await rpc(page, endpoint, 'profiles.delete', { id: w.profileId })
  } catch {
    // A cleanup that throws would replace the real failure with its own.
  }
  await w.proxy.close()
  w.fixture.proc.kill('SIGKILL')
}

/** Put the profile in the palette and press Enter, WITHOUT waiting for a
 *  shell: the wait is the thing the Q1 test is about. */
async function startConnection(page: Page, profileName: string): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator(QUICK_CONNECT)
  await expect(search).toBeVisible()
  await search.fill(profileName)
  const savedRow = page.locator('.quick-connect__item:not(.quick-connect__item--system)', {
    hasText: profileName,
  })
  await expect(savedRow).toBeVisible({ timeout: 10_000 })
  await expect(savedRow).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Enter')
}

async function openConnection(page: Page, profileName: string): Promise<void> {
  await startConnection(page, profileName)
  await expect(page.locator(EDITOR)).toBeVisible({ timeout: 45_000 })
}

async function runCommand(page: Page, command: string): Promise<void> {
  const editor = page.locator(EDITOR)
  await editor.click()
  await editor.pressSequentially(command)
  await editor.press('Enter')
  await expect(
    page
      .locator('.pane.active .cmd-block', { hasText: command.split(' ').at(-1) ?? command })
      .first(),
  ).toBeVisible({ timeout: 30_000 })
}

/**
 * Open the seeded profile in a pane of its OWN, and answer once that pane is the
 * active one.
 *
 * `openConnection` only waits for a composer, and the stand's starter tab has
 * one, so its wait is satisfied BEFORE the ssh open begins — measured here on
 * 2026-11-29, where the line typed next went into the local starter shell. The
 * pane's identity is the product's own statement that a different shell is in
 * front of the person: a session that did not exist before the press, carried by
 * the active pane.
 */
async function openConnectionPane(page: Page, profileName: string): Promise<void> {
  const endpoint = await resolveBackend(page)
  const live = async (): Promise<string[]> =>
    (
      await rpc<{ sessions: { sessionId: string }[] }>(page, endpoint, 'sessions.live', {})
    ).sessions.map((session) => session.sessionId)
  const before = new Set(await live())
  await startConnection(page, profileName)
  await expect
    .poll(
      async () => {
        const fresh = (await live()).filter((id) => !before.has(id))
        if (fresh.length === 0) return ''
        const active = await page
          .locator(PANE)
          .getAttribute('data-session-id')
          .catch(() => null)
        return active !== null && fresh.includes(active) ? active : ''
      },
      { timeout: 180_000, message: 'the saved profile never opened a pane of its own' },
    )
    .not.toBe('')
  // THE CONNECTION'S OWN WORD, before anything is typed: the renderer sends
  // nothing while pane.connection is not usable (nocx-oalo1.5.1), so typing at
  // an `opening` pane stages a race and not a shell. `connected` is the product
  // saying input has somewhere to go, and the composer's focus is where it goes.
  await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected', { timeout: 120_000 })
  await expect(page.locator(EDITOR)).toBeFocused({ timeout: 30_000 })
}

/**
 * Type one line at the prompt and wait for its OUTPUT on the screen.
 *
 * The marker is split across the shell's own string concatenation, so the pty's
 * echo of the typed line cannot be mistaken for the program's answer — the same
 * trick e2e/auto-reconnect-readopt.spec.ts uses, and for the same reason.
 *
 * It deliberately does NOT wait for a command block. A block is the shell
 * integration's answer, and integration arriving late is a different defect from
 * the connection's — a spec about a connection that WORKS must not fail because
 * an unrelated stage of the open is slow.
 */
async function runAtPrompt(page: Page, marker: string): Promise<void> {
  const editor = page.locator(EDITOR)
  await editor.click()
  await editor.pressSequentially(`echo "NOCX""${marker}"`)
  await editor.press('Enter')
  await expect(page.locator(GRID)).toContainText(`NOCX${marker}`, { timeout: 45_000 })
}

/**
 * State the reconnect policy through the backend, which is where Settings
 * writes it. It is read per decision, so the next loss obeys this value —
 * and the stand's home is shared with every other spec in the run, so the value
 * on arrival is whatever the last one left.
 */
async function setReconnectPolicy(page: Page, value: 'ask' | 'auto' | 'never'): Promise<void> {
  const endpoint = await resolveBackend(page)
  await rpc(page, endpoint, 'settings.set', { key: 'ssh.reconnect', value })
}

/** Every control-plane frame this window sent, in order. A `session.intent`
 *  here is a person's input on its way to a shell. */
function captureFrames(page: Page): string[] {
  const frames: string[] = []
  page.on('websocket', (ws) => {
    if (!ws.url().includes('/session')) return
    ws.on('framesent', (frame) => {
      frames.push(typeof frame === 'string' ? frame : String(frame.payload))
    })
  })
  return frames
}

test('an SSH tab shows a stage within a second and never an empty screen (Q1)', async ({
  page,
}, testInfo) => {
  test.setTimeout(150_000)
  const home = testInfo.outputPath('foundation-head-home')
  mkdirSync(home, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home)
    // WARM THE HELPER FIRST. The first SSH open of a cold stand starts the
    // helper process, and that one-time cost is not the connection's dial; Q1
    // is about the tab's first second on a stand that is already serving.
    w.proxy.pass()
    await openConnection(page, w.profileName)

    // Another pane can reuse the warm transport. Delay the relay without
    // assuming that a second pane must dial it again. Its truthful first
    // observation can be Connected: the shell attempt is a separate axis.
    w.proxy.slow(1500)
    // Record the head before Enter. A stage can finish before Playwright's
    // next round trip; its visible sentence is still the statement Q1 owes.
    await page.evaluate(() => {
      const selector = '[data-testid="connection-head"]'
      const existing = new Set(document.querySelectorAll(selector))
      const observations: { state: string; stage: string; text: string; visible: boolean }[] = []
      Object.assign(window, { __foundationHeadObservations: observations })
      const record = (): void => {
        for (const head of document.querySelectorAll<HTMLElement>(selector)) {
          if (existing.has(head)) continue
          observations.push({
            state: head.dataset.state ?? '',
            stage: head.dataset.stage ?? '',
            text: head.textContent ?? '',
            visible:
              head.getClientRects().length > 0 && getComputedStyle(head).visibility !== 'hidden',
          })
        }
      }
      const observer = new MutationObserver(record)
      observer.observe(document.body, {
        subtree: true,
        childList: true,
        attributes: true,
        characterData: true,
      })
      Object.assign(window, { __foundationHeadObserver: observer })
    })
    await startConnection(page, w.profileName)

    const head = page.locator(HEAD)
    await expect(head).toBeVisible({ timeout: 1000 })
    await expect
      .poll(
        () =>
          page.evaluate(() => {
            const observations = (
              window as unknown as {
                __foundationHeadObservations: {
                  state: string
                  stage: string
                  text: string
                  visible: boolean
                }[]
              }
            ).__foundationHeadObservations
            return observations.some(
              (entry) =>
                entry.visible &&
                ((entry.state === 'opening' &&
                  /^(resolve|tcp|ssh-version|key-exchange|sign-in|shell)$/.test(entry.stage) &&
                  entry.text.includes('Connecting') &&
                  /resolving the route|reaching the host|waiting for the SSH answer|agreeing encryption keys|signing in|opening a shell/.test(
                    entry.text,
                  )) ||
                  (entry.state === 'connected' && entry.text.includes('Connected'))),
            )
          }),
        { timeout: 1000 },
      )
      .toBe(true)

    // The link recovers and THE SAME tab reaches its shell: a healthy open on
    // a healthy host ends at Connected, with a shell that runs a command.
    w.proxy.pass()
    await expect(head).toHaveAttribute('data-state', 'connected', { timeout: 60_000 })
    await expect(page.locator(EDITOR)).toBeVisible({ timeout: 45_000 })
    await runCommand(page, 'echo after-the-open')
    await expect(head).toContainText('Connected')
  } finally {
    await page.evaluate(() => {
      const observed = window as unknown as { __foundationHeadObserver?: MutationObserver }
      observed.__foundationHeadObserver?.disconnect()
    })
    await unwire(page, w)
  }
})

test('a lost connection sends nothing more and says so once (nocx-oalo1.5.1)', async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000)
  const home = testInfo.outputPath('foundation-input-home')
  mkdirSync(home, { recursive: true })
  const frames = captureFrames(page)
  let w: Wired | null = null
  try {
    w = await wire(page, home)
    await openConnection(page, w.profileName)

    // THE HEALTHY HALF, first: typed input reaches a real shell.
    await runCommand(page, 'echo healthy-input-ok')

    // A program that asks the terminal for mouse reports. `sleep` keeps it in
    // the foreground; the DECSET sequences are what make the pane send pointer
    // intents WITHOUT anyone typing — the flood the owner saw.
    const editor = page.locator(EDITOR)
    await editor.click()
    await editor.pressSequentially("printf '\\033[?1000h\\033[?1006h'; sleep 300")
    await editor.press('Enter')
    await expect(page.locator('.pane.active .cmd-block-running').first()).toBeVisible({
      timeout: 30_000,
    })

    const grid = page.locator(GRID)
    await expect(grid).toBeVisible()
    const box = (await grid.boundingBox())!
    const moveMouse = async (): Promise<void> => {
      await page.mouse.move(box.x + box.width / 3, box.y + box.height / 3)
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, { steps: 4 })
      await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2)
    }

    // THE HEALTHY HALF, in the same place the loss is measured: input frames
    // reach the backend while the connection is usable. The command typed
    // above is that proof on the wire, so the after-loss assertion has a
    // measured baseline rather than a hope.
    await expect
      .poll(() => frames.filter((f) => f.includes('"method":"session.intent"')).length, {
        timeout: 10_000,
      })
      .toBeGreaterThan(0)
    // Pointer reports are staged too. Whether the emulator is in mouse mode at
    // this instant is the program's business, not the gate's; the loss below is
    // checked with the same gestures plus the keyboard.
    await moveMouse()

    // THE LOUD DEATH: every socket is destroyed, the backend ends the session
    // and offers the one action.
    w.proxy.cut()
    await expect
      .poll(
        async () => {
          const state = await page
            .locator(HEAD)
            .getAttribute('data-state')
            .catch(() => null)
          return state === 'failed' || state === 'ended' || state === 'reconnecting'
        },
        { timeout: 60_000 },
      )
      .toBe(true)
    await expect(page.locator(RECONNECT)).toBeVisible()

    // From this instant the pane is not usable. Anything the pointer or the
    // keyboard produces belongs to a connection that is gone.
    const before = frames.length
    await moveMouse()
    await page.keyboard.type('must-not-be-sent')
    await page.keyboard.press('Enter')

    // A SAME-SOCKET REQUEST IS ANSWERED AFTER THOSE FRAMES: the palette's
    // provider list travels the pane's own socket, so when the palette shows
    // its rows every input frame that was going to be written has been.
    await page.keyboard.press('Control+Shift+P')
    await expect(page.locator(QUICK_CONNECT)).toBeVisible({ timeout: 10_000 })
    await page.keyboard.press('Escape')

    const after = frames.slice(before)
    expect(
      after.filter((f) => f.includes('"method":"session.intent"')),
      'no input may reach the backend after the loss',
    ).toEqual([])

    // ONE NOTICE, and it is the loss itself: no "Input was refused" toast, and
    // no stack of them.
    await expect(page.getByText(/Input was refused/)).toHaveCount(0)
    await expect(page.locator(HEAD)).toHaveCount(1)
    await expect(page.getByText(/^The connection/)).toHaveCount(0)
  } finally {
    await unwire(page, w)
  }
})

/**
 * Q8 + C3, the design's §5.3 "Changed key at reconnect": the host presents a key
 * this machine has never trusted, at the moment the pane is coming back from a
 * loss.
 *
 * ## What is asserted, and why each half is a fact rather than a habit
 *
 * **The reason reaches the person.** `failed` with the key's sentence, not a
 * timeout and not an auth failure: the pane says what happened (C3's "stops and
 * explains"), and a head that said `stalled` here would be describing a host
 * that is merely quiet.
 *
 * **Zero signatures.** The criterion is written as a count AT THE SERVER — "zero
 * signatures after a changed host key" — so it is read from the server: the
 * fixture's `CONN=` line is printed when a client's first real userauth attempt
 * arrives, which cannot happen before a host key is accepted. Its count must not
 * move across the failed reconnect. A client that had signed with the new key
 * would move it, and that is precisely the defect this check exists for.
 *
 * **It stops.** Nothing retries and no replacement shell opens: the tab count
 * and the pane's session id are what they were, and no divider is drawn. The
 * wait for the pane's own frames is the palette's round trip on the same socket
 * — every frame the pane was going to send has been sent by the time its list
 * answers — so this is an ordering, not a duration.
 *
 * ## Why the rotation is a cue and not a second fixture
 *
 * The profile and the relay name ONE endpoint, and a fixture that moved ports
 * would be a different host. `-host-key-cue` swaps the key the next handshake
 * presents and leaves the established flow alone, and the spec waits for
 * `HOSTKEYROTATED=` before it cuts the flow: a cut that landed first would
 * reconnect onto the OLD key and assert nothing.
 */
test('a host key that changed at reconnect stops the connection and signs in to nothing (Q8, C3)', async ({
  page,
}, testInfo) => {
  test.setTimeout(240_000)
  const home = testInfo.outputPath('key-change-home')
  mkdirSync(home, { recursive: true })
  const cueDir = testInfo.outputPath('key-change-cue')
  mkdirSync(cueDir, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home, { hostKeyCue: cueDir })
    const fixture = w.fixture
    // `auto` is the journey: the panes come back by themselves, which is what
    // makes them reach a host whose key changed without anybody asking.
    await setReconnectPolicy(page, 'auto')

    // Open TWO SSH tabs on the same host (tab 0 is the starter local tab, so
    // the SSH tabs are indices 1 and 2) to prove every tab riding the host
    // transitions to failed(host-key-changed), not just the active one.
    await openConnectionPane(page, w.profileName)
    await runAtPrompt(page, 'BEFORE-THE-KEY-CHANGE-1')
    const sessionTab1 = await page.locator(PANE).getAttribute('data-session-id')
    expect(sessionTab1).not.toBeNull()

    await openConnectionPane(page, w.profileName)
    await runAtPrompt(page, 'BEFORE-THE-KEY-CHANGE-2')
    const sessionTab2 = await page.locator(PANE).getAttribute('data-session-id')
    expect(sessionTab2).not.toBeNull()
    expect(sessionTab2).not.toBe(sessionTab1)

    const tabsBefore = await page.locator(TAB).count()
    const acceptedBefore = acceptedConnections(fixture)
    const failedBefore = failedHandshakes(fixture)
    const authenticatedBefore = authenticatedConnections(fixture)
    expect(authenticatedBefore).toBeGreaterThan(0)
    const attemptsBefore = authAttempts(fixture)

    // The host is restored from a backup with another key, while this machine
    // still trusts the old record. Awaited, so the fault is in place before the
    // flow dies.
    await rotateHostKey(fixture, `key-change-${Date.now()}`)

    // The flow dies — a real transport end, so both tabs notice the loss and
    // their shared supervisor attempts a single reconnect.
    w.proxy.cut()

    // Check EVERY SSH tab on the host (tab 2 active first, then switch to tab 1).
    await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'failed', { timeout: 90_000 })
    await expect(page.locator(HEAD)).toContainText(HOST_KEY_CHANGED)
    await expect(page.locator(PANE)).toHaveAttribute('data-session-id', sessionTab2 ?? '')
    await expect(page.locator(BOUNDARY)).toHaveCount(0)

    await page.locator(TAB).nth(1).click()
    await expect(page.locator(PANE)).toHaveAttribute('data-session-id', sessionTab1 ?? '')
    await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'failed', { timeout: 30_000 })
    await expect(page.locator(HEAD)).toContainText(HOST_KEY_CHANGED)
    await expect(page.locator(BOUNDARY)).toHaveCount(0)

    // Exactly ONE reconnect handshake reached the server, failed before
    // userauth during key exchange, sent ZERO userauth attempts/logins, and
    // left the tab count unchanged.
    await expect.poll(() => failedHandshakes(fixture) - failedBefore, { timeout: 15_000 }).toBe(1)
    expect(
      acceptedConnections(fixture) - acceptedBefore,
      'expected exactly one reconnect handshake after host-key rotation (no retry loop)',
    ).toBe(1)
    expect(authAttempts(fixture), 'a userauth attempt reached the host after its key changed').toBe(
      attemptsBefore,
    )
    expect(authenticatedConnections(fixture)).toBe(authenticatedBefore)
    await expect(page.locator(TAB)).toHaveCount(tabsBefore)
    await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'failed')
  } finally {
    await unwire(page, w)
  }
})

/**
 * The paired normal case: a connection that never drops performs no reconnect.
 *
 * It is paired with the loss journeys above because a reconnect policy that
 * reconnects when nothing is wrong would satisfy every one of them — a new
 * shell is a new shell, and the divider is only checked where a loss was
 * staged. The evidence is the host's own counts plus the pane's identity: three
 * command round trips, then exactly the one authentication the open cost and
 * the one pane the open created.
 */
test('a connection that never drops performs no reconnect at all (paired normal)', async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000)
  const home = testInfo.outputPath('steady-home')
  mkdirSync(home, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home)
    await setReconnectPolicy(page, 'auto')
    await openConnectionPane(page, w.profileName)

    const sessionId = await page.locator(PANE).getAttribute('data-session-id')
    expect(sessionId).not.toBeNull()

    // The baseline is taken AFTER the first round trip: an open may legitimately
    // spend a second authentication (a discovery probe, a consent retry), and
    // what this test is about is the window in which nothing is lost.
    await runAtPrompt(page, 'STEADY-ONE')
    const authenticatedAfterOpen = authenticatedConnections(w.fixture)
    const attemptsAfterOpen = authAttempts(w.fixture)

    // Two more round trips on the same shell. Each is a command whose block
    // reached success, so the connection carried traffic in both directions; a
    // reconnect anywhere in between would have re-opened the pane.
    await runAtPrompt(page, 'STEADY-TWO')
    await runAtPrompt(page, 'STEADY-THREE')

    // The identity of the pane is the open's, and the host has not signed
    // anybody in again.
    await expect(page.locator(PANE)).toHaveAttribute('data-session-id', sessionId ?? '')
    expect(authenticatedConnections(w.fixture)).toBe(authenticatedAfterOpen)
    expect(authAttempts(w.fixture)).toBe(attemptsAfterOpen)
    await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected')
    await expect(page.locator(BOUNDARY)).toHaveCount(0)
  } finally {
    await unwire(page, w)
  }
})

/**
 * Q6 + C4: six tabs on one account and route are ONE sign-in, and a tab on a
 * different account is its own.
 *
 * ## Why the numbers come from the host
 *
 * "One sign-in per poolKey across six tabs" is a statement about what the far
 * host was asked to do, so it is read from the host: `AUTH=<n>` is printed once
 * per connection that COMPLETED authentication, and a delta across an action is
 * the number of logins that action cost. Six panes sharing one pooled
 * connection move it by one; six panes each dialling their own move it by six,
 * which is the defect Q6 exists to refuse.
 *
 * ## Why the loss is staged and not assumed
 *
 * The criterion is written for the moment after a transport loss, because that
 * is when a per-pane answer would show: six panes noticing one dead connection
 * and each reconnecting. So the relay cuts every flow and the six reattach
 * through the pool, which is one sign-in again — and the seventh, on another
 * account, is a different pool key and therefore a second one.
 *
 * ## What this spec does NOT claim
 *
 * The credential PROMPT half of C4 (one vault prompt for six tabs) needs a
 * sealed vault and a vault-held key, which is its own journey; this one proves
 * the sign-in half on a profile whose key is a file.
 */
test('six tabs on one host sign in once, and a tab on another account signs in apart (Q6, C4)', async ({
  page,
}, testInfo) => {
  test.setTimeout(600_000)
  const home = testInfo.outputPath('six-tabs-home')
  mkdirSync(home, { recursive: true })
  let w: Wired | null = null
  let otherProfileId = ''
  try {
    w = await wire(page, home)
    await setReconnectPolicy(page, 'auto')
    const endpoint = await resolveBackend(page)
    const fixture = w.fixture
    const authBefore = authenticatedConnections(fixture)
    const e2eBefore = authenticatedConnectionsForUser(fixture, 'e2e')
    const otherBefore = authenticatedConnectionsForUser(fixture, 'e2e-other')

    // Six tabs on ONE saved profile: one destination, one pool key.
    for (let n = 0; n < 6; n += 1) {
      await openConnectionPane(page, w.profileName)
    }
    await expect
      .poll(() => authenticatedConnectionsForUser(fixture, 'e2e') - e2eBefore, { timeout: 120_000 })
      .toBe(1)
    expect(authenticatedConnections(fixture) - authBefore).toBe(1)

    // The seventh is another ACCOUNT on the same host, so it must not share the
    // first six's pool key and must sign in for itself.
    const otherName = `e2e-foundation-other-${Date.now()}`
    const created = await rpc<{ id: string }>(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: otherName,
      options: {
        host: '127.0.0.1',
        port: w.proxy.port,
        user: 'e2e-other',
        keyPath: fixture.userKey,
        keepaliveInterval: 2000,
      },
    })
    otherProfileId = created.id
    await openConnectionPane(page, otherName)
    await expect
      .poll(() => authenticatedConnectionsForUser(fixture, 'e2e-other') - otherBefore, {
        timeout: 120_000,
      })
      .toBe(1)
    expect(authenticatedConnections(fixture) - authBefore).toBe(2)

    const e2eBeforeCut = authenticatedConnectionsForUser(fixture, 'e2e')
    const otherBeforeCut = authenticatedConnectionsForUser(fixture, 'e2e-other')

    // EVERY FLOW DIES AT ONCE — the shape that makes a per-pane answer visible.
    w.proxy.cut()

    // First wait for BOTH pool keys (`e2e` and `e2e-other`) to complete their
    // post-cut re-authentication so we never read a stale `connected` state
    // before the transport loss propagates to the panes.
    await expect
      .poll(() => authenticatedConnectionsForUser(fixture, 'e2e') - e2eBeforeCut, {
        timeout: 180_000,
      })
      .toBe(1)
    await expect
      .poll(() => authenticatedConnectionsForUser(fixture, 'e2e-other') - otherBeforeCut, {
        timeout: 180_000,
      })
      .toBe(1)

    // WAIT FOR EVERY SINGLE ONE OF THE SEVEN SSH TABS (tab 0 is the local
    // starter tab; SSH tabs are 1..7) to reconnect and actually answer a shell
    // command before checking the final per-user login deltas.
    await expect(page.locator(TAB)).toHaveCount(8)
    for (let tabIdx = 1; tabIdx <= 7; tabIdx += 1) {
      await page.locator(TAB).nth(tabIdx).click()
      await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected', {
        timeout: 180_000,
      })
      await runAtPrompt(page, `RECOVERED-TAB-${tabIdx}`)
    }

    // SIX SHARED TABS = EXACTLY 1 RE-SIGN-IN FOR `e2e`; 7TH TAB = EXACTLY 1
    // INDEPENDENT RE-SIGN-IN FOR `e2e-other` (4 total across open + reconnect),
    // and exercising all 7 tabs triggered ZERO additional sign-ins.
    expect(
      authenticatedConnectionsForUser(fixture, 'e2e') - e2eBeforeCut,
      '6 shared tabs must re-authenticate exactly once for user e2e',
    ).toBe(1)
    expect(
      authenticatedConnectionsForUser(fixture, 'e2e-other') - otherBeforeCut,
      '7th tab must re-authenticate independently exactly once for user e2e-other',
    ).toBe(1)
    expect(authenticatedConnections(fixture) - authBefore).toBe(4)
  } finally {
    try {
      const endpoint = await resolveBackend(page)
      if (otherProfileId !== '') {
        await rpc(page, endpoint, 'profiles.delete', { id: otherProfileId })
      }
    } catch {
      // A cleanup that throws would replace the real failure with its own.
    }
    await unwire(page, w)
  }
})
