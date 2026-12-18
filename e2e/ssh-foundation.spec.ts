/**
 * The SSH foundation's browser acceptance check (design §3, Q1–Q10).
 * The relay and cmd/e2e-sshd supply the faults and record what reached the
 * host. The browser drives the same tabs, composer and keyboard as a person.
 */
import { execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import type { Browser, BrowserContext } from '@playwright/test'

import type { SessionsLiveResult } from '../frontend/src/generated/sessions.live'

import { BASE_URL } from './base-url'
import {
  appReadyForInput,
  bindEndpoint,
  expectToast,
  openControlPlane,
  openHelperPaneAfterServing,
  promptReady,
  recordToasts,
  standalone,
  test,
  expect,
  resolveBackend,
  type BackendEndpoint,
  type DisposableRoot,
  type Page,
  VaultBackend,
} from './harness'
import { startFaultProxy, type FaultProxy } from './fault-proxy'
import { recordPaneConnections } from './pane-connections'
import { reboundPromptReady, type RebindFrame } from './ssh-foundation-rebind.mts'
import {
  acceptedConnections,
  assertSshdReady,
  authAttempts,
  authenticatedConnections,
  authenticatedConnectionsForUser,
  failedHandshakes,
  hostKeyFingerprint,
  recordHostMethod,
  rotateHostKey,
  startSshd,
  stopSshd,
  rpc,
  type SshdFixture,
} from './sshd-fixture'
import { readStand } from './stand'

const TAB = '.nocx-tab'
const EDITOR = '.pane.active .nocx-editor-input'
const HEAD = '.pane.active [data-testid="connection-head"]'
const RECONNECT = `${HEAD} .ui-button`
const GRID = '.pane.active .terminal-live-grid'
const LIVE = '.pane.active .terminal-live-container'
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

function trustHostKey(line: string, home = readStand().home): void {
  const sshDir = path.join(home, '.ssh')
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
  fixtureArgs?: string[]
  clientHome?: string
}

async function wire(page: Page, home: string, opts: WireOptions = {}): Promise<Wired> {
  const fixture = await startSshd({
    home,
    cwd: home,
    args: [
      ...(opts.fixtureArgs ?? []),
      ...(opts.hostKeyCue === undefined ? [] : ['-host-key-cue', opts.hostKeyCue]),
    ],
  })
  const proxy = await startFaultProxy(fixture.host, fixture.port)
  trustHostKey(knownHostsFor(fixture, proxy.port), opts.clientHome)

  await page.goto('/')
  await appReadyForInput(page)
  await expect(page.locator(TAB)).toHaveCount(1)

  const profileName = `e2e-foundation-${Date.now()}`
  const profileId = await seedScriptProfile(page, fixture, proxy.port, profileName)
  return { fixture, proxy, profileId, profileName }
}

async function seedScriptProfile(
  page: Page,
  fixture: SshdFixture,
  port: number,
  name: string,
  keepaliveInterval = 2000,
): Promise<string> {
  const endpoint = await resolveBackend(page)
  const created = await rpc<{ id: string }>(page, endpoint, 'profiles.create', {
    type: 'ssh',
    name,
    options: {
      host: fixture.host,
      port,
      user: 'e2e',
      keyPath: fixture.userKey,
      keepaliveInterval,
    },
  })
  // The method is the HOST's (ADR-727g63tr decision 1): recorded for the
  // machine this profile reaches, not carried on the profile.
  await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), 'script')
  return created.id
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
  await stopSshd(w.fixture)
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

async function openConnectionPane(page: Page, profileName: string): Promise<void> {
  const endpoint = await resolveBackend(page)
  const live = async (): Promise<string[]> =>
    (
      await rpc<{ sessions: { sessionId: string }[] }>(page, endpoint, 'sessions.live', {})
    ).sessions.map((session) => session.sessionId)
  const before = new Set(await live())
  await startConnection(page, profileName)
  // Observe the new pane binding in the browser before querying the backend.
  // Polling sessions.live first can see a ready pane almost a second late.
  await page.waitForFunction(
    ({ selector, previous }) => {
      const id = document.querySelector(selector)?.getAttribute('data-session-id')
      return typeof id === 'string' && !previous.includes(id)
    },
    { selector: PANE, previous: [...before] },
    { timeout: 180_000 },
  )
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
async function runAtPrompt(page: Page, marker: string, deadline?: number): Promise<void> {
  const left = (fallback: number): number =>
    deadline === undefined ? fallback : Math.max(1, deadline - performance.now())
  const editor = page.locator(EDITOR)
  await expect(editor).toBeVisible({ timeout: left(30_000) })
  const actionTimeout = (): { timeout?: number } =>
    deadline === undefined ? {} : { timeout: left(5_000) }
  await editor.click(actionTimeout())
  await editor.pressSequentially(`echo "NOCX""${marker}"`, actionTimeout())
  await editor.press('Enter', actionTimeout())
  // Check the active pane rather than only `.terminal-live-grid`: in Helper
  // mode, fast-completing commands seal into a `.cmd-block` and the live grid
  // clears before the assertion polls. Because the typed line splits the marker
  // across quotes (`"NOCX""${marker}"`), neither the composer nor echoed input
  // contains the concatenated `NOCX${marker}`.
  await expect(page.locator(PANE)).toContainText(`NOCX${marker}`, { timeout: left(45_000) })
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

/**
 * Type one command at the prompt and press Enter.
 *
 * The caller waits for what the command PRODUCES, never for the typed line:
 * the terminal echoes what was typed, so the echo proves the keystrokes
 * arrived and says nothing about the command's effect.
 */
async function runShellCommand(page: Page, command: string): Promise<void> {
  const editor = page.locator(EDITOR)
  await expect(editor).toBeVisible({ timeout: 30_000 })
  await editor.click()
  await editor.pressSequentially(command)
  await editor.press('Enter')
}

/**
 * The far shell's own statement about itself: the pid it wrote, read from the
 * file it put it in.
 *
 * THE GRID IS NOT A PLACE TO READ A PID. The terminal echoes the typed line,
 * so the shell's digits and the digits somebody typed are on the screen
 * together. The file is the shell's own record, it lives in a directory the
 * spec made, and the answer is read where the shell wrote it.
 */
async function readShellPid(page: Page, dir: string, name: string): Promise<string> {
  const file = path.join(dir, name)
  await runShellCommand(page, `echo $$ > "${file}"`)
  await expect
    .poll(() => (existsSync(file) ? readFileSync(file, 'utf8').trim() : ''), {
      timeout: 30_000,
      message: 'the shell never wrote its pid',
    })
    .not.toBe('')
  return readFileSync(file, 'utf8').trim()
}

/**
 * How many times the one-shot command ran: the marker's own line count.
 *
 * A command that ran twice leaves two lines, and that is the whole of C7 —
 * "commands are never re-run" — read from the file the command wrote rather
 * than from the screen that echoed it.
 */
function markerLines(file: string): number {
  if (!existsSync(file)) return 0
  return readFileSync(file, 'utf8')
    .split('\n')
    .filter((line) => line.trim() !== '').length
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

test('a cold SSH tab shows its stage before dialing and survives a five-minute banner hold (Q1, Q2)', async ({
  page,
}, testInfo) => {
  test.setTimeout(420_000)
  const home = testInfo.outputPath('foundation-banner-home')
  mkdirSync(home, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home)
    await promptReady(page)
    const { fixture, proxy, profileName } = w
    proxy.holdBanner()

    // Time the visible stage from Enter. At the open RPC, separately verify
    // that the head is already visible before the backend can start dialing.
    await page.evaluate(
      ({ head, search }) => {
        const timing: { enter?: number; stageAt?: number; atOpen?: number; text?: string } = {}
        Object.assign(window, { __foundationOpenTiming: timing })
        const visibleHead = (): HTMLElement | null => {
          const element = document.querySelector<HTMLElement>(head)
          return element?.getClientRects().length &&
            getComputedStyle(element).visibility === 'visible'
            ? element
            : null
        }
        const stage = new MutationObserver(() => {
          if (timing.enter === undefined || !visibleHead()?.textContent?.includes('Connecting'))
            return
          timing.stageAt = performance.now()
          stage.disconnect()
        })
        stage.observe(document.body, {
          subtree: true,
          childList: true,
          attributes: true,
          characterData: true,
        })
        document.addEventListener(
          'keydown',
          (event) => {
            if (
              event.key === 'Enter' &&
              event.target instanceof Element &&
              event.target.matches(search)
            ) {
              timing.enter = performance.now()
            }
          },
          { capture: true },
        )
        const send = WebSocket.prototype.send
        WebSocket.prototype.send = function (data) {
          if (
            typeof data === 'string' &&
            data.includes('"method":"open"') &&
            timing.atOpen === undefined
          ) {
            timing.atOpen = performance.now()
            timing.text = visibleHead()?.textContent ?? undefined
          }
          send.call(this, data)
        }
      },
      { head: HEAD, search: QUICK_CONNECT },
    )
    await startConnection(page, profileName)
    const head = page.locator(HEAD)
    await expect(head).toBeVisible({ timeout: 1_000 })
    const readOpenTiming = () =>
      page.evaluate(
        () =>
          (
            window as Window & {
              __foundationOpenTiming?: {
                enter?: number
                stageAt?: number
                atOpen?: number
                text?: string
              }
            }
          ).__foundationOpenTiming,
      )
    await expect.poll(readOpenTiming).toEqual({
      enter: expect.any(Number),
      stageAt: expect.any(Number),
      atOpen: expect.any(Number),
      text: expect.stringContaining('Connecting'),
    })
    const timing = await readOpenTiming()
    expect(timing!.stageAt! - timing!.enter!).toBeLessThan(1_000)
    expect(timing!.stageAt!).toBeLessThanOrEqual(timing!.atOpen!)

    await expect.poll(() => acceptedConnections(fixture)).toBe(1)
    await expect.poll(() => proxy.heldChunks()).toBeGreaterThan(0)
    // TCP is the latest proved stage until the carrier reads the first SSH
    // bytes. Use that stage's own clock as the cue to release the exchange.
    await expect(head).toHaveAttribute('data-stage', 'tcp', { timeout: 10_000 })
    await expect(head).toContainText(/Connecting.*5:\d{2}.*reaching the host/, { timeout: 320_000 })
    expect(acceptedConnections(fixture)).toBe(1)
    expect(authAttempts(fixture)).toBe(0)

    proxy.pass()
    await expect(head).toHaveAttribute('data-state', 'connected', { timeout: 60_000 })
    await runAtPrompt(page, 'AFTER-THE-BANNER')
    expect(acceptedConnections(fixture)).toBe(1)
    expect(authenticatedConnections(fixture)).toBe(1)
  } finally {
    await unwire(page, w)
  }
})

test('a silently cut link reads stalled within thirty seconds and keeps its shell (Q3)', async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000)
  const home = testInfo.outputPath('foundation-stalled-home')
  mkdirSync(home, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home)
    await openConnectionPane(page, w.profileName)
    await runAtPrompt(page, 'BEFORE-SILENCE')
    const pane = page.locator(PANE)
    const session = await pane.getAttribute('data-session-id')
    expect(session).toBeTruthy()

    w.proxy.silenceEstablished()
    await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'stalled', { timeout: 30_000 })
    await expect(pane).toHaveAttribute('data-session-id', session!)
    await expect(pane).toContainText('NOCXBEFORE-SILENCE')
    await expect(pane.locator(BOUNDARY)).toHaveCount(0)

    w.proxy.pass()
    await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected', { timeout: 20_000 })
    await runAtPrompt(page, 'AFTER-SILENCE')
    await expect(pane).toHaveAttribute('data-session-id', session!)
  } finally {
    await unwire(page, w)
  }
})

standalone('a wake rereads healthy and silent SSH tabs (Q4)', async ({ browser }, testInfo) => {
  standalone.setTimeout(180_000)
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-q4-'))
  const remoteHome = testInfo.outputPath('foundation-wake-home')
  mkdirSync(remoteHome, { recursive: true })
  const backend = new VaultBackend(readStand().server, { root })
  let busPid: number | undefined
  let fixture: SshdFixture | undefined
  let silent: FaultProxy | undefined
  let healthy: FaultProxy | undefined
  let context: BrowserContext | undefined
  try {
    // Both CI browsers run on Linux. The real helper listens to logind on
    // this private bus instead of receiving a lid event from the host.
    const [address, pid] = execFileSync(
      'dbus-daemon',
      ['--session', '--fork', '--print-address=1', '--print-pid=1'],
      { encoding: 'utf8', timeout: 5_000 },
    )
      .trim()
      .split('\n')
    busPid = Number(pid)
    const endpoint = await backend.start({ DBUS_SYSTEM_BUS_ADDRESS: address })
    fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
    silent = await startFaultProxy(fixture.host, fixture.port)
    healthy = await startFaultProxy(fixture.host, fixture.port)
    trustHostKey(
      [knownHostsFor(fixture, silent.port), knownHostsFor(fixture, healthy.port)].join('\n'),
      backend.isolatedHome,
    )
    const client = await createBackendPage(browser, endpoint)
    context = client.context
    const page = client.page
    await page.goto('/')
    await promptReady(page)
    await setReconnectPolicy(page, 'ask')
    // The periodic probes are due well after this test's wake evidence.
    await seedScriptProfile(page, fixture, healthy.port, 'Q4 healthy route', 120_000)
    await seedScriptProfile(page, fixture, silent.port, 'Q4 silent route', 120_000)
    await openConnectionPane(page, 'Q4 healthy route')
    await runAtPrompt(page, 'HEALTHY-ON-WAKE')
    await openConnectionPane(page, 'Q4 silent route')
    const silentSession = await page.locator(PANE).getAttribute('data-session-id')
    expect(silentSession).toBeTruthy()
    const silentPane = page.locator(`.pane[data-session-id="${silentSession!}"]`)
    const silentHead = silentPane.getByTestId('connection-head')

    // Hold the two existing links. The healthy one returns its probe as
    // soon as we see it. The other remains silent through the wake budget,
    // which includes delivering the backend's stalled observation to the UI.
    silent.silenceEstablished()
    healthy.silenceEstablished()
    const deadline = performance.now() + 5_000
    const left = (): number => Math.max(1, deadline - performance.now())
    execFileSync(
      'dbus-send',
      [
        `--bus=${address}`,
        '--sender=org.freedesktop.login1',
        '--type=signal',
        '/org/freedesktop/login1',
        'org.freedesktop.login1.Manager.PrepareForSleep',
        'boolean:false',
      ],
      { timeout: 2_000 },
    )
    const healthyProxy = healthy
    const silentProxy = silent
    await Promise.all([
      expect.poll(() => healthyProxy.heldChunks(), { timeout: left() }).toBeGreaterThan(0),
      expect.poll(() => silentProxy.heldChunks(), { timeout: left() }).toBeGreaterThan(0),
    ])
    healthy.pass()
    await Promise.all([
      expect(silentHead).toHaveAttribute('data-state', 'stalled', { timeout: left() }),
      (async () => {
        await page.locator(TAB).nth(1).click({ timeout: left() })
        await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected', {
          timeout: left(),
        })
        await runAtPrompt(page, 'HEALTHY-AFTER-WAKE', deadline)
      })(),
    ])
    expect(performance.now()).toBeLessThanOrEqual(deadline)
    await expect(silentPane.locator(BOUNDARY)).toHaveCount(0)
  } finally {
    await context?.close()
    backend.stop()
    if (busPid && busPid > 1) process.kill(busPid)
    await silent?.close()
    await healthy?.close()
    if (fixture) await stopSshd(fixture)
  }
})

test('a broken login integration leaves a raw terminal that takes input (Q7, C2)', async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000)
  const home = testInfo.outputPath('foundation-raw-home')
  const inputLogs = testInfo.outputPath('foundation-raw-input')
  mkdirSync(home, { recursive: true })
  mkdirSync(inputLogs, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home, { fixtureArgs: ['-bashrc', 'hang', '-input-log', inputLogs] })
    const { fixture, profileName } = w
    await startConnection(page, profileName)
    await expect(page.locator(TAB)).toHaveCount(2)
    await expect(page.locator(HEAD)).toHaveAttribute('data-attempt', /^plain:/, {
      timeout: 60_000,
    })
    await expect.poll(() => existsSync(path.join(home, '.e2e-sshd-bashrc-started'))).toBe(true)

    const line = 'echo "NOCX""-RAW-$((6*7))"'
    await page.locator(LIVE).click()
    await page.keyboard.type(line)
    await page.keyboard.press('Enter')
    await expect
      .poll(
        () => {
          const log = fixture.lines().find((entry) => /^INPUTLOG=.* KIND=shell$/.test(entry))
          const file = log?.slice('INPUTLOG='.length, -' KIND=shell'.length)
          return file && existsSync(file) ? readFileSync(file, 'utf8') : ''
        },
        { timeout: 30_000 },
      )
      .toContain(`${line}\r`)
    await expect(page.locator(PANE)).toContainText('NOCX""-RAW')
    await expect(page.locator(PANE)).not.toContainText('NOCX-RAW-42')
    await expect(page.locator(PANE).locator('.cmd-block')).toHaveCount(0)
    await expect(page.locator(HEAD)).not.toContainText('Blocks are ready')
  } finally {
    await unwire(page, w)
  }
})

standalone(
  'the saved profile and typed SSH present the same key, then exit restores the local shell (Q9, C8)',
  async ({ browser }, testInfo) => {
    standalone.setTimeout(240_000)
    const home = testInfo.outputPath('foundation-key-home')
    mkdirSync(home, { recursive: true })
    const root = mkdtempSync(path.join(tmpdir(), 'nocx-q9-'))
    const backend = new VaultBackend(readStand().server, { root })
    let context: BrowserContext | undefined
    let page: Page | undefined
    let w: Wired | null = null
    try {
      const client = await createBackendPage(browser, await backend.start())
      context = client.context
      page = client.page
      await recordToasts(page)
      w = await wire(page, home, { clientHome: backend.isolatedHome })
      await setReconnectPolicy(page, 'never')
      const { fixture, proxy, profileName } = w
      const tabs = page.locator(TAB)
      const activeTab = page.locator(`${TAB}[aria-selected="true"]`)
      const pane = page.locator(PANE)
      const head = page.locator(HEAD)
      const offers = (): string[] =>
        fixture
          .lines()
          .filter((line) => line.startsWith('KEY_OFFER='))
          .map((line) => line.slice('KEY_OFFER='.length))

      await promptReady(page)
      const localTab = await activeTab.getAttribute('data-pane-id')
      const localSession = await pane.getAttribute('data-session-id')
      expect(localTab).toBeTruthy()
      expect(localSession).toBeTruthy()
      // A shell variable survives a rebind, but disappears if the local shell
      // was replaced even if the new shell inherited the same working folder.
      await runShellCommand(page, 'q9_shell=local; printf "%s%s\\n" "$q9_shell" "-before"')
      await expect(pane).toContainText('local-before')

      await openConnectionPane(page, profileName)
      await runAtPrompt(page, 'SAVED-PROFILE')
      await expect.poll(() => authenticatedConnections(fixture)).toBe(1)
      const profileOffers = offers()
      expect(profileOffers).toEqual([expect.stringMatching(/^SHA256:/)])

      // Observe the first transport ending before the typed open. A pooled
      // channel would never present a key and could make a wrong choice pass.
      proxy.cut()
      await expect(head).toHaveAttribute('data-state', /^(ended|failed)$/, { timeout: 30_000 })
      await activeTab.getByRole('button', { name: 'Close tab', exact: true }).click()
      await expect(tabs).toHaveCount(1)
      await expect(pane).toHaveAttribute('data-session-id', localSession!)
      await promptReady(page)

      // The fixture uses an ephemeral port and a synthetic account. Neither
      // the line nor the local OpenSSH defaults supplies its private key.
      const host = fixture.host
      await runShellCommand(page, `ssh -p ${proxy.port} e2e@${host}`)
      await expect(head).toContainText(`ssh ${host}`)
      await expect(head).toHaveAttribute('data-state', 'connected', { timeout: 60_000 })
      await expect(activeTab).toHaveAttribute('data-pane-id', localTab!)
      await expect(tabs).toHaveCount(1)
      await expect(pane).toHaveAttribute(
        'data-session-id',
        new RegExp(`^(?!${localSession}$)[0-9a-f]{32}$`),
      )
      await runAtPrompt(page, 'TYPED-SSH')
      await expect.poll(() => authenticatedConnections(fixture)).toBe(2)
      expect(offers()).toEqual([...profileOffers, ...profileOffers])

      await runShellCommand(page, 'exit')
      await expect(head).toHaveCount(0)
      await expect(pane).toHaveAttribute('data-session-id', localSession!)
      await expect(activeTab).toHaveAttribute('data-pane-id', localTab!)
      await promptReady(page)
      await runShellCommand(page, 'printf "%s%s\\n" "$q9_shell" "-restored"')
      await expect(pane).toContainText('local-restored')

      // The paired branch executes the original line in the local shell and
      // explains why it was left with OpenSSH.
      await runShellCommand(page, `ssh -o ProxyCommand=false -p ${proxy.port} e2e@${host}`)
      await expectToast(page, 'Running with OpenSSH: The host uses ProxyCommand')
      const plainBlock = pane.locator('.cmd-block', { hasText: 'ProxyCommand=false' })
      // If false exits before OpenSSH sends its banner, the write hits a broken pipe.
      // If the write succeeds, reading the peer's banner reports a closed connection.
      await expect(plainBlock.locator('.cmd-output')).toContainText(
        /Connection closed by UNKNOWN port 65535\b|banner exchange: Connection to UNKNOWN port 65535: Broken pipe\b/,
      )
      await expect(pane).toHaveAttribute('data-session-id', localSession!)
      await expect(tabs).toHaveCount(1)
      expect(offers()).toEqual([...profileOffers, ...profileOffers])
    } finally {
      if (page) await unwire(page, w)
      await context?.close()
      backend.stop()
    }
  },
)

test('a healthy host paints blocks without raw fallback, including a repeat open at 50 ms RTT (Q10)', async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000)
  const home = testInfo.outputPath('foundation-blocks-home')
  mkdirSync(home, { recursive: true })
  let w: Wired | null = null
  try {
    w = await wire(page, home)
    await page.evaluate(() => {
      const attempts: string[] = []
      const painted = { raw: false }
      const observePaint = (): void => {
        for (const grid of document.querySelectorAll(
          '.pane.active .live-unstructured .terminal-live-grid',
        )) {
          const pane = grid.closest('.pane')
          if (
            pane?.querySelector('[data-testid="connection-head"]') &&
            grid.getClientRects().length > 0
          ) {
            painted.raw = true
          }
        }
        if (!painted.raw) requestAnimationFrame(observePaint)
      }
      requestAnimationFrame(observePaint)
      Object.assign(window, { __foundationAttempts: attempts, __foundationPainted: painted })
      new MutationObserver((records) => {
        for (const record of records) {
          const head = record.target
          if (!(head instanceof HTMLElement) || head.dataset.testid !== 'connection-head') continue
          attempts.push(record.oldValue ?? '', head.dataset.attempt ?? '')
        }
      }).observe(document.body, {
        subtree: true,
        attributes: true,
        attributeFilter: ['data-attempt'],
        attributeOldValue: true,
      })
    })
    const expectBlocks = async (marker: string): Promise<void> => {
      await runShellCommand(page, `printf "%s%s\\n" "NOCX" "${marker}"`)
      const block = page.locator(PANE).locator('.cmd-block', { hasText: marker }).first()
      await expect(block).toHaveAttribute('data-outcome', 'success', { timeout: 45_000 })
      await expect(block.locator(':scope > .cmd-output')).toContainText(`NOCX${marker}`)
    }

    await openConnectionPane(page, w.profileName)
    await expectBlocks('-COLD-BLOCK')
    w.proxy.slow(25)
    const repeatStart = performance.now()
    await openConnectionPane(page, w.profileName)
    const warmOpenMs = performance.now() - repeatStart
    testInfo.annotations.push({ type: 'warm-open-ms', description: warmOpenMs.toFixed(1) })
    expect(warmOpenMs).toBeLessThan(5_000)
    await expectBlocks('-WARM-BLOCK')
    const attempts = await page.evaluate(
      () => (window as Window & { __foundationAttempts?: string[] }).__foundationAttempts ?? [],
    )
    expect(attempts).toContain('integrated:none')
    expect(attempts.filter((attempt) => attempt.startsWith('plain:'))).toEqual([])
    expect(
      await page.evaluate(
        () =>
          (window as Window & { __foundationPainted?: { raw: boolean } }).__foundationPainted?.raw,
      ),
    ).toBe(false)
  } finally {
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
    await openConnectionPane(page, w.profileName)

    // THE HEALTHY HALF, first: typed input reaches a real shell.
    await runAtPrompt(page, 'HEALTHY-INPUT-OK')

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

function observeRebinds(page: Page): RebindFrame[] {
  const frames: RebindFrame[] = []
  page.on('websocket', (socket) => {
    if (new URL(socket.url()).pathname !== '/session') return
    socket.on('framereceived', ({ payload }) => {
      if (typeof payload !== 'string') return
      const frame = JSON.parse(payload) as RebindFrame
      if (frame.method === 'pane.opened' || frame.method === 'lifecycle.changed') {
        frames.push(frame)
      }
    })
  })
  return frames
}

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
    const frames = observeRebinds(page)
    w = await wire(page, home)
    await setReconnectPolicy(page, 'auto')
    const endpoint = await resolveBackend(page)
    const fixture = w.fixture
    const authBefore = authenticatedConnections(fixture)
    const e2eBefore = authenticatedConnectionsForUser(fixture, 'e2e')
    const otherBefore = authenticatedConnectionsForUser(fixture, 'e2e-other')

    const originalSessions: string[] = []
    const openTab = async (name: string): Promise<void> => {
      await openConnectionPane(page, name)
      const id = await page.locator(PANE).getAttribute('data-session-id')
      if (!id) throw new Error('SSH tab has no session before the cut')
      originalSessions.push(id)
    }
    // Six tabs on ONE saved profile: one destination, one pool key.
    for (let n = 0; n < 6; n += 1) {
      await openTab(w.profileName)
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
    await openTab(otherName)
    await expect
      .poll(() => authenticatedConnectionsForUser(fixture, 'e2e-other') - otherBefore, {
        timeout: 120_000,
      })
      .toBe(1)
    expect(authenticatedConnections(fixture) - authBefore).toBe(2)

    const e2eBeforeCut = authenticatedConnectionsForUser(fixture, 'e2e')
    const otherBeforeCut = authenticatedConnectionsForUser(fixture, 'e2e-other')

    // pane.opened names the backend pane, distinct from the tab strip's ID.
    const { sessions } = await rpc<{ sessions: { sessionId: string; paneId: string }[] }>(
      page,
      endpoint,
      'sessions.live',
      {},
    )
    const paneIds = originalSessions.map((id) => {
      const paneId = sessions.find((session) => session.sessionId === id)?.paneId
      if (!paneId) throw new Error(`No live pane for SSH session ${id}`)
      return paneId
    })
    expect(new Set(paneIds).size).toBe(7)
    // EVERY FLOW DIES AT ONCE — the shape that makes a per-pane answer visible.
    const cursor = frames.length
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
      // Connected can precede the bind. Enter on the old binding returns
      // the draft to the composer instead of sending it to another shell.
      const paneId = paneIds[tabIdx - 1]
      await expect
        .poll(
          async () => {
            const rendered = await page.locator(PANE).getAttribute('data-session-id')
            return reboundPromptReady(frames, cursor, paneId, rendered)
          },
          { message: `SSH tab ${tabIdx} never bound its recovered prompt` },
        )
        .toBe(true)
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

/**
 * A HELPER-MODE CONNECTION OVER THE RELAY — the stand Q5's journeys need.
 *
 * THE HELPER DIALS, NOT THE APP. A saved profile whose method is `script`
 * makes the APPLICATION run the user's `ssh` as a plain child, and a plain
 * shell is not what Q5 is about: it dies with the flow it rides, so there is
 * nothing to take back. Q5's shell is held by a HELPER, and the helper is the
 * party that dials the host — so the relay sits between the helper and the
 * fixture, and the profile answers the connect-time ask with "Helper".
 *
 * The backend is its own, over a disposable home, for the reason the C4
 * journey below gives: the vault that holds the password is part of this
 * stand, and the shared stand would carry its state into every other spec in
 * the run.
 */
interface HelperStand {
  endpoint: BackendEndpoint
  backend: VaultBackend
  fixture: SshdFixture
  proxy: FaultProxy
  context: BrowserContext
  page: Page
  rebindFrames: RebindFrame[]
  /** Disposable directory holding `remoteHome`, removed on teardown. */
  hostRoot: string
  /** The far account's home. The far host's filesystem IS this one, so the
   *  shell's own record of itself is a file here. */
  remoteHome: string
}

/** The vault passphrase for the Q5 stand, which is disposable with it. */
const Q5_PASSPHRASE = 'e2e-q5-vault-passphrase'
/** The password the far host accepts: cmd/e2e-sshd is spawned with
 *  `-password`, so the fixture refuses every key. */
const Q5_PASSWORD = 'e2e-q5-password-42'
const Q5_PROFILE = 'Q5 helper shell'

const plainC14 = [
  ['identity-agent', 'The host specifies an identity agent'],
  ['proxy-command', 'The host uses ProxyCommand'],
  ['proxy-jump-unresolvable', 'The jump route is configured in OpenSSH'],
  ['certificate-file', 'The host uses a certificate file'],
  ['pkcs11-provider', 'The host uses a PKCS#11 provider'],
  ['sk-identity-file', 'The host uses a security key'],
  ['typed-option', 'SSH forwarding or an option requires OpenSSH'],
] as const

function c14Certificate(sshDir: string, fixture: SshdFixture): string {
  const ca = path.join(sshDir, 'ca')
  const pub = path.join(sshDir, 'user.pub')
  execFileSync('ssh-keygen', ['-q', '-t', 'ed25519', '-N', '', '-f', ca])
  writeFileSync(pub, execFileSync('ssh-keygen', ['-y', '-f', fixture.userKey]))
  execFileSync('ssh-keygen', ['-q', '-s', ca, '-I', 'c14', '-n', fixture.user, pub])
  return path.join(sshDir, 'user-cert.pub')
}

async function c14RoundTrip(page: Page, marker: string): Promise<void> {
  await page.locator(`${PANE} .terminal-live-container`).click()
  await page.keyboard.type(`echo "NOCX""${marker}"`)
  await page.keyboard.press('Enter')
  await expect(page.locator(PANE)).toContainText(`NOCX${marker}`, { timeout: 30_000 })
}

for (const [reason, reasonText, locale = 'en'] of [
  ...plainC14,
  ['host-key-changed', '', 'en'],
  ['host-key-changed', '', 'ru'],
] as const) {
  const changedKey = reason === 'host-key-changed'
  const russian = locale === 'ru'
  standalone(
    changedKey
      ? `a changed key requires the plain SSH action and blocks sign-in on the plain carrier (C14${russian ? ', Russian' : ''})`
      : `a host requiring ${reason} opens a working plain SSH terminal (C14)`,
    async ({ browser }, testInfo) => {
      standalone.setTimeout(120_000)
      const remoteHome = testInfo.outputPath('remote-home')
      mkdirSync(remoteHome, { recursive: true })
      const backend = new VaultBackend(readStand().server, {
        root: mkdtempSync(path.join(tmpdir(), 'nocx-c14-')),
      })
      const fixture = await startSshd({
        home: remoteHome,
        cwd: remoteHome,
        args: changedKey ? ['-changed-host-key'] : [],
      })
      let context: BrowserContext | null = null
      let jump: SshdFixture | null = null
      try {
        const endpoint = await backend.start()
        if (russian) await ask(endpoint, 'settings.set', { key: 'ui.language', value: locale })
        const sshDir = path.join(backend.isolatedHome, '.ssh')
        const hosts = path.join(sshDir, 'known_hosts')
        const configPath = path.join(sshDir, 'config')
        mkdirSync(sshDir, { recursive: true, mode: 0o700 })
        const alias = 'nocx-c14-host'
        const lines = [
          `Host ${alias}`,
          `  HostName ${fixture.host}`,
          `  Port ${fixture.port}`,
          `  User ${fixture.user}`,
        ]
        switch (reason) {
          case 'identity-agent':
            lines.push(`  IdentityAgent "${path.join(sshDir, 'unused-agent.sock')}"`)
            break
          case 'proxy-command':
          case 'proxy-jump-unresolvable':
            jump = await startSshd({ home: remoteHome, cwd: remoteHome })
            lines.push(
              reason === 'proxy-command'
                ? `  ProxyCommand ssh -F "${configPath}" -W %h:%p nocx-c14-jump`
                : '  ProxyJump nocx-c14-jump',
              'Host nocx-c14-jump',
              `  HostName ${jump.host}`,
              `  Port ${jump.port}`,
              `  User ${jump.user}`,
              `  IdentityFile "${jump.userKey}"`,
              '  IdentitiesOnly yes',
            )
            break
          case 'certificate-file':
            lines.push(`  CertificateFile "${c14Certificate(sshDir, fixture)}"`)
            break
          case 'pkcs11-provider':
            lines.push(`  PKCS11Provider "${path.join(sshDir, 'unavailable-provider.so')}"`)
            break
          case 'sk-identity-file': {
            const key = path.join(sshDir, 'fixture_ed25519_sk')
            writeFileSync(key, '', { mode: 0o600 })
            lines.push(`  IdentityFile "${key}"`)
            break
          }
          case 'typed-option':
            lines.push(
              '  ControlMaster auto',
              `  ControlPath "${path.join(sshDir, 'master.sock')}"`,
              `Match originalhost ${alias} user ${fixture.user}`,
              `  LocalForward "${path.join(sshDir, 'forward.sock')}" ${fixture.host}:${fixture.port}`,
              '  ExitOnForwardFailure yes',
            )
            break
        }
        // The helper, proxy subprocess and target must use the same trust store.
        const trusted = jump === null ? [fixture.knownHosts] : [fixture.knownHosts, jump.knownHosts]
        writeFileSync(hosts, trusted.join('\n') + '\n', { mode: 0o600 })
        lines.push(
          'Host *',
          `  UserKnownHostsFile "${hosts}"`,
          '  GlobalKnownHostsFile none',
          '  StrictHostKeyChecking yes',
          '  BatchMode yes',
        )
        writeFileSync(configPath, lines.join('\n') + '\n', { mode: 0o600 })
        const name = 'C14 saved SSH host'
        await ask(endpoint, 'profiles.create', {
          type: 'ssh',
          name,
          options: {
            host: alias,
            keyPath: fixture.userKey,
            ...(changedKey ? { user: fixture.user, port: fixture.port } : {}),
          },
        })
        const client = await createBackendPage(browser, endpoint)
        context = client.context
        const page = client.page
        const sent = captureFrames(page)
        const observations: string[] = []
        page.on('websocket', (ws) => {
          if (!ws.url().includes('/session')) return
          ws.on('framereceived', ({ payload }) => {
            if (typeof payload === 'string' && payload.includes('"method":"pane.connection"')) {
              observations.push(payload)
            }
          })
        })
        await page.goto('/')
        await appReadyForInput(page)
        await startConnection(page, name)
        await expect(page.locator(TAB)).toHaveCount(2)
        const head = page.locator(HEAD)
        const openPlain = head.getByRole('button', {
          name: russian ? 'Открыть через системный SSH' : 'Open with plain ssh',
        })

        if (changedKey) {
          await expect(head).toHaveAttribute('data-state', 'failed', { timeout: 45_000 })
          await expect(head).toContainText(
            russian ? 'ключ хоста изменился, вход с новым ключом заблокирован' : HOST_KEY_CHANGED,
          )
          await expect(openPlain).toBeEnabled()
          await expect.poll(() => failedHandshakes(fixture)).toBe(1)
          expect(acceptedConnections(fixture)).toBe(1)
          expect(authAttempts(fixture)).toBe(0)
          expect(sent.filter((f) => f.includes('"action":"open-plain"'))).toHaveLength(0)
          expect(observations.filter((f) => f.includes('"state":"plain"'))).toHaveLength(0)

          const hostKeyDialog = page.getByRole('dialog', {
            name: russian ? 'Ключ хоста изменился' : 'Host key changed',
          })
          await expect(hostKeyDialog).toBeVisible()
          // A changed key is rejected while acquiring the SSH connection,
          // before the helper artifact probe can run.
          await expect
            .poll(() =>
              readFileSync(backend.logFile, 'utf8')
                .split('\n')
                .some(
                  (line) =>
                    line.includes('msg="open failed"') &&
                    line.includes('last_stage=connection-hold') &&
                    line.includes('detail="the SSH host key changed"'),
                ),
            )
            .toBe(true)
          await hostKeyDialog
            .getByRole('button', { name: russian ? 'Отмена' : 'Cancel', exact: true })
            .click()
          await expect(hostKeyDialog).toBeHidden()
          await expect(head).toHaveCount(1)
          await expect(page.locator(`${PANE} .ui-status-card`)).toHaveCount(0)
          await openPlain.click()
          // OpenSSH may exit before the renderer paints the intermediate
          // state. The notification still records the selected carrier.
          await expect
            .poll(() =>
              observations.some(
                (f) => f.includes('"state":"plain"') && f.includes('"reason":"user-requested"'),
              ),
            )
            .toBe(true)
          await expect.poll(() => failedHandshakes(fixture)).toBe(2)
          expect(acceptedConnections(fixture)).toBe(2)
          expect(sent.filter((f) => f.includes('"action":"open-plain"'))).toHaveLength(1)
          expect(authAttempts(fixture), 'OpenSSH must stop before user authentication').toBe(0)
          expect(authenticatedConnections(fixture)).toBe(0)
          await expect(head).toContainText(
            russian ? 'Системный SSH завершился с кодом 255' : 'System SSH exited with status 255',
          )
          await expect(page.locator(TAB)).toHaveCount(2)
          expect(readFileSync(hosts, 'utf8')).toBe(`${fixture.knownHosts}\n`)
        } else {
          await expect(head).toHaveAttribute('data-state', 'plain', { timeout: 45_000 })
          await expect(head).toContainText(reasonText)
          await expect(openPlain).toHaveCount(0)
          await expect.poll(() => authenticatedConnectionsForUser(fixture, fixture.user)).toBe(1)
          await c14RoundTrip(page, 'C14-PLAIN-ROUND-TRIP')
          if (jump !== null) {
            const proxy = jump
            await expect
              .poll(() => proxy.lines().includes(`TCPIP=${fixture.host}:${fixture.port}`))
              .toBe(true)
          }

          if (reason === 'identity-agent') {
            const pane = page.locator(PANE)
            await expect(pane).toHaveAttribute('data-session-id', /^[0-9a-f]{32}$/)
            const sid = (await pane.getAttribute('data-session-id')) ?? ''
            await context.close()
            context = null
            const restarted = await backend.restart()
            const replacement = await createBackendPage(browser, restarted)
            context = replacement.context
            const restored = replacement.page
            await restored.goto('/')
            await appReadyForInput(restored)
            await expect(restored.locator(TAB)).toHaveCount(2)
            await restored.locator(TAB).nth(1).click()
            await expect(restored.locator(PANE)).toHaveAttribute('data-session-id', sid)
            await c14RoundTrip(restored, 'C14-READOPTED-ROUND-TRIP')
            expect(authenticatedConnectionsForUser(fixture, fixture.user)).toBe(1)
            await restored.keyboard.type('exit 255')
            await restored.keyboard.press('Enter')
            await expect(restored.locator(HEAD)).toContainText('System SSH exited with status 255')
            await expect(restored.locator(TAB)).toHaveCount(2)
          }
        }
      } finally {
        await context?.close().catch(() => {})
        backend.stop()
        if (jump !== null) await stopSshd(jump)
        await stopSshd(fixture)
      }
    },
  )
}

async function startHelperStand(browser: Browser): Promise<HelperStand> {
  const hostRoot = mkdtempSync(path.join(tmpdir(), 'nocx-q5-host-'))
  const remoteHome = path.join(hostRoot, 'home')
  mkdirSync(remoteHome, { recursive: true, mode: 0o700 })

  let fixture: SshdFixture | null = null
  let proxy: FaultProxy | null = null
  let backend: VaultBackend | null = null
  let context: BrowserContext | null = null

  try {
    fixture = await startSshd({
      home: remoteHome,
      cwd: remoteHome,
      args: ['-password', Q5_PASSWORD],
    })
    proxy = await startFaultProxy(fixture.host, fixture.port)
    backend = new VaultBackend(readStand().server, {
      root: mkdtempSync(path.join(tmpdir(), 'nocx-q5-')),
    })
    const endpoint = await backend.start()

    // THE HOST KEY THE COORDINATOR TRUSTS, for the port the profile names: the
    // profile points at the relay, and the relay is in front of the fixture.
    const sshDir = path.join(backend.isolatedHome, '.ssh')
    mkdirSync(sshDir, { recursive: true, mode: 0o700 })
    writeFileSync(path.join(sshDir, 'known_hosts'), `${knownHostsFor(fixture, proxy.port)}\n`)

    await ask(endpoint, 'vault.setup', { passphrase: Q5_PASSPHRASE })
    const minted = await ask<{ row: string }>(endpoint, 'secrets.savePassword', {
      password: Q5_PASSWORD,
      name: `e2e@${fixture.host}:${proxy.port}`,
    })
    await ask(endpoint, 'profiles.create', {
      type: 'ssh',
      name: Q5_PROFILE,
      options: {
        host: fixture.host,
        port: proxy.port,
        user: 'e2e',
        auth: 'password',
        passwordSecret: minted.row,
        keepaliveInterval: 2000,
      },
    })

    const client = await createBackendPage(browser, endpoint)
    context = client.context
    const page = client.page
    const rebindFrames = observeRebinds(page)
    await page.goto('/')
    await promptReady(page)
    // The vault seals ten seconds after the last client leaves, and the seeding
    // above used short-lived control sockets.
    await c4UnsealIfSealed(endpoint, Q5_PASSPHRASE)
    await assertSshdReady(fixture)
    // THE RECONNECT IS UNAIDED, which is the whole claim: nobody presses
    // anything, so the pane has to come back by itself.
    await ask(endpoint, 'settings.set', { key: 'ssh.reconnect', value: 'auto' })
    return { endpoint, backend, fixture, proxy, context, page, rebindFrames, hostRoot, remoteHome }
  } catch (err) {
    if (backend !== null) backend.stop()
    if (fixture !== null) fixture.proc.kill('SIGKILL')
    if (proxy !== null) await proxy.close().catch(() => {})
    if (context !== null) await context.close().catch(() => {})
    rmSync(hostRoot, { recursive: true, force: true })
    throw err
  }
}

async function stopHelperStand(stand: HelperStand | null): Promise<void> {
  if (stand === null) return
  stand.backend.stop()
  stand.fixture.proc.kill('SIGKILL')
  await stand.proxy.close().catch(() => {})
  await stand.context.close().catch(() => {})
  rmSync(stand.hostRoot, { recursive: true, force: true })
}

/** Wait for the helper transport and the pane's entry in the backend session registry. */
async function waitForHelperSessionLive(stand: HelperStand): Promise<void> {
  await expect(stand.page.locator(HEAD)).toHaveAttribute('data-state', 'connected', {
    timeout: 180_000,
  })
  await expect(stand.page.locator(HEAD)).toHaveAttribute('data-helper', 'serving', {
    timeout: 120_000,
  })
  await expect(stand.page.locator(HEAD)).not.toHaveAttribute('data-condition', 'lost', {
    timeout: 60_000,
  })
  await expect(stand.page.locator(PANE)).toHaveAttribute('data-session-id', /^[0-9a-f]{32}$/, {
    timeout: 60_000,
  })
  await expect
    .poll(
      async () => {
        const sid = await stand.page.locator(PANE).getAttribute('data-session-id')
        if (sid === null) return false
        const live = (
          await ask<{ sessions: { sessionId: string }[] }>(stand.endpoint, 'sessions.live', {})
        ).sessions
        return live.some((s) => s.sessionId === sid)
      },
      { timeout: 60_000, message: 'the helper pane session never became live on the backend' },
    )
    .toBe(true)
}

async function waitForReboundPrompt(
  stand: HelperStand,
  paneId: string,
  cursor: number,
): Promise<void> {
  // Transport recovery can precede the renderer's new binding. Wait for the
  // browser's own open and prompt before sending the first command.
  await expect
    .poll(() => reboundPromptReady(stand.rebindFrames, cursor, paneId), {
      message: `pane ${paneId} never received a rebound shell and its ready prompt`,
    })
    .toBe(true)
  await expect(stand.page.locator(EDITOR)).toBeVisible()
}

/** Open a shell whose PTY is held by the far helper, not the SSH channel. */
async function openHelperPane(stand: HelperStand): Promise<string> {
  const { page, endpoint } = stand
  const tabs = page.locator(TAB)
  await expect(tabs).toHaveCount(1)
  await startConnection(page, Q5_PROFILE)
  // Choosing Helper grants deployment for this host key (ADR-0105).
  const helperAsk = page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' })
  await expect(helperAsk).toBeVisible({ timeout: 60_000 })
  await helperAsk.getByRole('radio', { name: 'Helper' }).click()
  await helperAsk.getByRole('button', { name: 'Continue' }).click()
  await expect(helperAsk).not.toBeVisible()
  await expect(tabs).toHaveCount(2)
  await waitForHelperSessionLive(stand)

  // The connection installed the helper without moving the first shell.
  // Reconnect tests need a helper-owned PTY and no ordinary shell on its link.
  const warmupTab = tabs.nth(1)
  await startConnection(page, Q5_PROFILE)
  await expect(tabs).toHaveCount(3)
  await waitForHelperSessionLive(stand)
  await warmupTab.hover()
  await warmupTab.getByRole('button', { name: 'Close tab' }).click()
  await expect(tabs).toHaveCount(2)

  const sessionId = await page.locator(PANE).getAttribute('data-session-id')
  // Inventory reports a local PTY launch only for the helper that forked it.
  // A pane that still rides an SSH shell channel reports `remoteLaunch` instead.
  const { sessions } = await ask<{
    sessions: { hostSessionId: { session: string }; launch?: { pid: number } }[]
  }>(endpoint, 'sessions.inventory', {})
  const launch = sessions.find((entry) => entry.hostSessionId.session === sessionId)?.launch
  expect(launch?.pid, 'the new SSH pane must have a PTY on the far helper').toBeGreaterThan(0)

  // Match wire notifications with the durable pane ID associated with this
  // session. The tab's data-pane-id belongs to the renderer's tab strip.
  const live = await ask<SessionsLiveResult>(endpoint, 'sessions.live', {})
  const paneId = live.sessions.find((session) => session.sessionId === sessionId)?.paneId
  if (!paneId) throw new Error('the active helper session has no registered pane ID')
  return paneId
}

/**
 * Q5 + C7: A HOST THAT GOES AWAY AND COMES BACK LEAVES THE SHELL ALONE.
 *
 * ## What is being claimed
 *
 * The far helper holds this pane's shell, and it keeps it while the host is
 * unreachable: the flow stops answering, the tab reads `stalled`, and when the
 * host answers again the tab is in the SAME shell — the same process, the same
 * pid — with no divider drawn over it. Nothing is re-run: the marker file the
 * shell appended to once still has one line.
 *
 * ## Why the fault is a blackhole and not a cut
 *
 * A cut is the LOUD loss: the socket dies, the far side sees it, and the
 * shell that rode it cannot survive it. The blackhole is the QUIET one: the
 * flow stays open and the host simply stops answering, which is what a busy
 * host or a suspended laptop looks like from this side. The difference is the
 * whole point of the case, and a spec that used the loud loss would be
 * measuring the other one.
 *
 * ## What the assertions are read from
 *
 * The pid is the shell's own: it writes `$$` into a file on the far host's
 * filesystem, which is this machine's, and the spec reads the file. The
 * marker count is the command's own: one line means it ran once. The divider
 * is the product's: `[data-reconnect-boundary]` is drawn only for a shell that
 * was replaced, so its absence is the product saying the shell never ended.
 */
standalone(
  'a host that goes away and comes back leaves the shell alone (Q5, C7)',
  async ({ browser }) => {
    standalone.setTimeout(900_000)
    let stand: HelperStand | null = null
    try {
      stand = await startHelperStand(browser)
      const markerFile = path.join(stand.remoteHome, 'nocx-q5-marker')
      const paneId = await openHelperPane(stand)

      // THE SHELL'S OWN PID, AND A ONE-SHOT COMMAND THAT MUST NOT RUN TWICE.
      const pidBefore = await readShellPid(stand.page, stand.remoteHome, 'nocx-q5-pid-before')
      await runShellCommand(stand.page, `echo nocx-marker >> "${markerFile}"`)
      await expect.poll(() => markerLines(markerFile), { timeout: 30_000 }).toBe(1)

      // THE HOST GOES AWAY. The flow stays open and stops answering.
      stand.proxy.blackhole()
      await expect(stand.page.locator(HEAD)).toHaveAttribute('data-state', 'stalled', {
        timeout: 120_000,
      })

      // THE HOST COMES BACK. Nothing was pressed and nothing was asked for.
      const rebindCursor = stand.rebindFrames.length
      stand.proxy.pass()
      await waitForHelperSessionLive(stand)
      await waitForReboundPrompt(stand, paneId, rebindCursor)

      // THE SAME SHELL: the pid it reports now is the pid it reported before.
      const pidAfter = await readShellPid(stand.page, stand.remoteHome, 'nocx-q5-pid-after')
      expect(pidAfter, 'the tab came back into a different shell').toBe(pidBefore)
      // AND THE ONE-SHOT COMMAND DID NOT RUN AGAIN.
      expect(markerLines(markerFile), 'the one-shot command ran more than once').toBe(1)
      // AND NO DIVIDER WAS DRAWN: the shell never ended, so there is nothing to
      // warn about.
      await expect(stand.page.locator(BOUNDARY)).toHaveCount(0)
      // AND THE SHELL ANSWERS.
      await runAtPrompt(stand.page, 'AFTER-THE-HOST-CAME-BACK')
    } finally {
      await stopHelperStand(stand)
    }
  },
)

/**
 * Q5 + C7: A HOST THAT REBOOTS BEHIND A DEAD FLOW RETURNS INTO THE SAME LIVE
 * SHELL WITHIN A MINUTE.
 *
 * Unlike the confirmed-absence journey below, the far shell survives the dead
 * flow on the far helper. The relay confirms the old flow is genuinely silent
 * (`heldChunks() > 0`), then stages `reboot()` so the next keepalive/nudge
 * draws a TCP reset while new connections pass. Under the 60-second budget,
 * the shipped supervisor must reconnect unaided and reattach the SAME `$$`
 * with marker count 1 and zero new-shell dividers.
 */
standalone(
  'a host that reboots behind a dead flow returns into the same live shell within a minute (Q5, C7)',
  async ({ browser }) => {
    standalone.setTimeout(900_000)
    let stand: HelperStand | null = null
    try {
      stand = await startHelperStand(browser)
      const proxy = stand.proxy
      const fixture = stand.fixture
      const markerFile = path.join(stand.remoteHome, 'nocx-q5-deadflow-marker')
      const paneId = await openHelperPane(stand)

      const pidBefore = await readShellPid(stand.page, stand.remoteHome, 'nocx-q5-deadflow-before')
      await runShellCommand(stand.page, `echo nocx-marker >> "${markerFile}"`)
      await expect.poll(() => markerLines(markerFile), { timeout: 30_000 }).toBe(1)
      const sessionBefore = await stand.page.locator(PANE).getAttribute('data-session-id')
      expect(sessionBefore).not.toBeNull()

      // Confirm the established flow is genuinely silenced and holding bytes
      // before staging the reboot reset (while the far shell stays alive).
      const authBeforeReboot = authenticatedConnectionsForUser(fixture, 'e2e')
      proxy.silenceEstablished()
      await expect
        .poll(() => proxy.heldChunks(), {
          timeout: 30_000,
          message: 'silenced flow never buffered a keepalive/probe chunk before reboot',
        })
        .toBeGreaterThan(0)

      const rebindCursor = stand.rebindFrames.length
      const rebootedAt = Date.now()
      proxy.reboot()

      // Confirm on the far host that the reset actually forced a brand-new SSH
      // transport login (deterministic even when loopback reconnect completes
      // faster than a DOM poll can catch `reconnecting`), then wait for the
      // pane and helper to return to serving.
      await expect
        .poll(() => authenticatedConnectionsForUser(fixture, 'e2e') - authBeforeReboot, {
          timeout: 60_000,
          message: 'dead-flow reboot never triggered a reconnect authentication on the far host',
        })
        .toBe(1)
      await waitForHelperSessionLive(stand)
      await waitForReboundPrompt(stand, paneId, rebindCursor)

      const pidAfter = await readShellPid(stand.page, stand.remoteHome, 'nocx-q5-deadflow-after')
      await runAtPrompt(stand.page, 'AFTER-DEAD-FLOW-REBOOT')

      expect(
        Date.now() - rebootedAt,
        'helper-owned shell did not recover and answer within 60 s after dead-flow reboot',
      ).toBeLessThanOrEqual(60_000)
      expect(pidAfter, 'dead-flow reboot replaced a live helper-owned shell').toBe(pidBefore)
      await expect(stand.page.locator(PANE)).toHaveAttribute('data-session-id', sessionBefore ?? '')
      expect(markerLines(markerFile), 'the one-shot command ran more than once').toBe(1)
      await expect(stand.page.locator(BOUNDARY)).toHaveCount(0)
    } finally {
      await stopHelperStand(stand)
    }
  },
)

/**
 * Q5 + C7: A HOST THAT REALLY LOST THE SHELL IS REPLACED, AND SAYS SO.
 *
 * ## The difference from the case above
 *
 * A host that comes back has not forgotten anything: the flow was deaf, not
 * dead, and the shell it was carrying is still there. A host that was REBOOTED
 * behind the flow has forgotten: it holds no state for the byte the client
 * sends, and it answers that byte with a reset. The shell is gone — the far
 * side killed it with the connection — and the reconnect finds a helper that
 * ANSWERED and does not hold it, which is the one answer that justifies
 * another shell.
 *
 * ## What the assertions are read from
 *
 * The divider is the product's own statement that this is a new shell and
 * that what the old one started may still be running. The pid is the shell's:
 * a new shell has a new one, and a divider without a new pid would be the
 * product drawing a warning over a shell that is still the same.
 */
standalone(
  'a host that was rebooted behind the flow replaces the shell and says so (Q5, C7)',
  async ({ browser }) => {
    standalone.setTimeout(900_000)
    let stand: HelperStand | null = null
    try {
      stand = await startHelperStand(browser)
      const fixture = stand.fixture
      const markerFile = path.join(stand.remoteHome, 'nocx-q5-reboot-marker')
      const paneId = await openHelperPane(stand)

      const pidBefore = await readShellPid(stand.page, stand.remoteHome, 'nocx-q5-reboot-before')
      await runShellCommand(stand.page, `echo nocx-marker >> "${markerFile}"`)
      await expect.poll(() => markerLines(markerFile), { timeout: 30_000 }).toBe(1)
      const sessionBefore = await stand.page.locator(PANE).getAttribute('data-session-id')
      expect(sessionBefore).not.toBeNull()

      // THE HOST IS REBOOTED BEHIND THE FLOW. The silence holds what the flow
      // was holding, and the reboot answers the next byte with a reset — what a
      // host that lost the flow's state does to a byte it no longer has state
      // for.
      const authBeforeReboot = authenticatedConnectionsForUser(fixture, 'e2e')
      stand.proxy.silenceEstablished()
      const rebindCursor = stand.rebindFrames.length
      stand.proxy.reboot()

      // AND THE FAR SHELL GOES WITH IT. The fixture's shell can outlive the
      // flow it rode, so the shell is ended BY NAME — the pid the shell wrote
      // is the process — and it is ended WHILE THE LINK IS DEAF, which is the
      // case the criterion is about: the helper has to find a shell that is
      // gone, not one it never lost.
      const farPid = Number(pidBefore)
      if (farPid > 0) {
        try {
          process.kill(farPid, 'SIGKILL')
        } catch {
          // The host had already taken the shell with the flow; that is the
          // same fact, and the assertion below reads it either way.
        }
      }

      // THE HOST COMES BACK. The bytes the silence held — the shell's own
      // end among them — are delivered, and the flow that was rebooted is
      // finished.
      stand.proxy.pass()

      // Confirm on the far host that the reset forced a fresh SSH login, then
      // wait for the pane's transport, helper, replacement session ID, and
      // new-shell divider to settle BEFORE typing into the replacement shell
      // (in Helper mode `data-state="connected"` updates before the replacement
      // shell finishes binding to the pane).
      await expect
        .poll(() => authenticatedConnectionsForUser(fixture, 'e2e') - authBeforeReboot, {
          timeout: 60_000,
          message: 'dead-flow reboot never triggered a reconnect authentication on the far host',
        })
        .toBe(1)
      await expect(stand.page.locator(PANE)).not.toHaveAttribute(
        'data-session-id',
        sessionBefore ?? '',
        { timeout: 60_000 },
      )
      await waitForHelperSessionLive(stand)
      // AND THE PRODUCT SAID SO: the divider is what tells the person that
      // this is a new shell and that what the old one started may still be
      // running.
      await expect(stand.page.locator(BOUNDARY)).toHaveCount(1, { timeout: 60_000 })
      await waitForReboundPrompt(stand, paneId, rebindCursor)
      // IT REALLY IS A DIFFERENT SHELL: the replacement shell answers with a
      // distinct pid, and the one-shot command from the old shell ran only once.
      const pidAfter = await readShellPid(stand.page, stand.remoteHome, 'nocx-q5-reboot-after')
      expect(pidAfter, 'the replacement shell kept the old pid').not.toBe(pidBefore)
      expect(markerLines(markerFile), 'the one-shot command ran more than once').toBe(1)
      await runAtPrompt(stand.page, 'AFTER-THE-REBOOT')
    } finally {
      await stopHelperStand(stand)
    }
  },
)

/**
 * C4: SIX TABS ON ONE SEALED VAULT ASK ONCE AND SIGN IN ONCE.
 *
 * ## What is being claimed
 *
 * Six tabs on one principal and one route share one pooled connection, so a
 * lost transport brings all six back at once — and every one of them needs the
 * key that lives in the vault. The vault is sealed at that moment, because a
 * vault is always sealed right after a start. So the product is asked the same
 * question six times at the same moment, and the answer must be ONE prompt
 * and ONE sign-in.
 *
 * ## Why the count is read from the control plane
 *
 * A dialog is not a count: the renderer's own layer would show one dialog for
 * one prompt and could not tell a second prompt from the first. The prompt
 * itself is a `vault.unlockRequest` notification, and six of them would be six
 * notifications with six request ids. The spec counts the notifications the
 * app's own socket received.
 *
 * ## Why the backend is its own
 *
 * The vault is the thing under test, so the backend that owns it is a
 * disposable one with its own home: the shared stand would carry this vault's
 * sealed state into every other spec in the run.
 */

/** The vault passphrase for THIS spec's own backend, which is disposable with
 *  it. Not the harness's shared constant. */
const C4_PASSPHRASE = 'e2e-c4-vault-passphrase'
const C4_PROFILE = 'C4 six tabs'

/** One JSON-RPC call on a socket of the test's own. */
async function ask<T>(ep: BackendEndpoint, method: string, params: unknown): Promise<T> {
  const wire = await openControlPlane(ep.port, ep.token)
  try {
    return (await wire.call(method, params)) as T
  } finally {
    wire.close()
  }
}

/** Every `vault.unlockRequest` the app's own socket received, counted as they
 *  arrive. The listener is installed BEFORE the page navigates, because the
 *  socket is opened by the first load. */
function countUnlockPrompts(page: Page): () => number {
  let prompts = 0
  page.on('websocket', (ws) => {
    ws.on('framereceived', (frame) => {
      const text = typeof frame === 'string' ? frame : String(frame.payload)
      if (text.includes('vault.unlockRequest')) prompts += 1
    })
  })
  return () => prompts
}

/** A vault that sealed while nobody was attached is opened again, the way
 *  the other specs do it: the seal is the PRODUCT's, and a surface that meets
 *  a locked vault raises an unlock sheet over whatever the spec is driving. */
async function c4UnsealIfSealed(ep: BackendEndpoint, passphrase: string): Promise<void> {
  const status = await ask<{ state: string }>(ep, 'vault.status', {})
  if (status.state === 'sealed') {
    await ask(ep, 'vault.unseal', { means: 'passphrase', secret: passphrase })
  }
}

/** Open a page on a context of its own, bound to this backend. */
async function createBackendPage(
  browser: Browser,
  ep: BackendEndpoint,
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await browser.newContext({ baseURL: BASE_URL })
  try {
    const page = await context.newPage()
    await bindEndpoint(page, ep)
    return { context, page }
  } catch (err) {
    await context.close().catch(() => {})
    throw err
  }
}

standalone('six tabs on a sealed vault ask once and sign in once (C4)', async ({ browser }) => {
  standalone.setTimeout(900_000)
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-c4-'))
  const hostRoot = mkdtempSync(path.join(tmpdir(), 'nocx-c4-host-'))
  const remoteHome = path.join(hostRoot, 'home')
  mkdirSync(remoteHome, { recursive: true, mode: 0o700 })
  const home: DisposableRoot = { root }
  const backend = new VaultBackend(readStand().server, home)
  let fixture: SshdFixture | null = null
  let proxy: FaultProxy | null = null
  let context: BrowserContext | null = null
  try {
    fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
    proxy = await startFaultProxy(fixture.host, fixture.port)
    const endpoint = await backend.start()

    // THE HOST KEY THE COORDINATOR TRUSTS, for the port the profile names:
    // the profile points at the relay, and the relay is in front of the
    // fixture, so the known_hosts line names the relay's port.
    const sshDir = path.join(backend.isolatedHome, '.ssh')
    mkdirSync(sshDir, { recursive: true, mode: 0o700 })
    writeFileSync(path.join(sshDir, 'known_hosts'), `${knownHostsFor(fixture, proxy.port)}\n`)

    await ask(endpoint, 'vault.setup', { passphrase: C4_PASSPHRASE })
    // THE KEY LIVES IN THE VAULT, which is what makes the vault part of the
    // reconnect: the coordinator signs with it and has to ask for it.
    const minted = await ask<{ row: string }>(endpoint, 'secrets.saveKeyMaterial', {
      keyText: readFileSync(fixture.userKey, 'utf8'),
      name: 'C4 ssh key',
    })
    await ask(endpoint, 'profiles.create', {
      type: 'ssh',
      name: C4_PROFILE,
      options: {
        host: fixture.host,
        port: proxy.port,
        user: 'e2e',
        auth: 'publicKey',
        keySecret: minted.row,
      },
    })

    const client = await createBackendPage(browser, endpoint)
    context = client.context
    const page = client.page
    const unlockPrompts = countUnlockPrompts(page)
    recordPaneConnections(page)
    await page.goto('/')
    await promptReady(page)

    // THE VAULT SEALS TEN SECONDS AFTER THE LAST CLIENT LEAVES, and the
    // seeding above used short-lived control sockets. Restore the same
    // prerequisite the other specs restore, before the first open reads the
    // key: a vault sealed at that moment would raise an unlock prompt of its
    // own, and this spec counts prompts.
    await c4UnsealIfSealed(endpoint, C4_PASSPHRASE)

    // SIX TABS ON THAT ONE PROFILE. The first open asks how to connect and
    // deploys the helper; waiting for it to finish serving before opening tabs
    // 2..6 avoids racing five cold opens against the initial helper upload.
    for (let n = 1; n <= 6; n += 1) {
      await startConnection(page, C4_PROFILE)
      if (n === 1) {
        const helperAsk = page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' })
        await expect(helperAsk).toBeVisible({ timeout: 60_000 })
        await helperAsk.getByRole('radio', { name: 'Helper' }).click()
        await helperAsk.getByRole('button', { name: 'Continue' }).click()
        await expect(helperAsk).not.toBeVisible()
        await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected', {
          timeout: 180_000,
        })
        await expect(page.locator(HEAD)).toHaveAttribute('data-helper', 'serving', {
          timeout: 120_000,
        })
        await openHelperPaneAfterServing(page, C4_PROFILE)
      }
      await expect(page.locator(TAB)).toHaveCount(n + 1)
    }
    // EVERY TAB IS UP BEFORE THE LOSS, so what follows is the loss and
    // nothing else. `data-state="connected"` and `data-helper="serving"` are
    // connection-level and can already be true from tab 1's pooled transport
    // while tabs 2..6 are still finishing `open` / shell spawn — waiting for
    // each pane's own `data-session-id` and verifying all six are live on the
    // backend guarantees `proxy.cut()` never lands mid-open.
    const openedPanes = new Map<string, string>()
    const tabForPane = (paneId: string) => page.locator(`${TAB}[data-pane-id="${paneId}"]`)
    const scrollback = page.locator(`${PANE} .scrollback-inner`)
    for (let tabIdx = 1; tabIdx <= 6; tabIdx += 1) {
      const tab = page.locator(TAB).nth(tabIdx)
      const paneId = await tab.getAttribute('data-pane-id')
      if (paneId === null) throw new Error(`SSH tab ${tabIdx} has no pane ID`)
      await tab.click()
      await expect(tab).toHaveAttribute('aria-selected', 'true')
      await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected', {
        timeout: 180_000,
      })
      await expect(page.locator(HEAD)).toHaveAttribute('data-helper', 'serving', {
        timeout: 120_000,
      })
      await expect(page.locator(HEAD)).not.toHaveAttribute('data-condition', 'lost', {
        timeout: 120_000,
      })
      await expect(page.locator(PANE)).toHaveAttribute('data-session-id', /^[0-9a-f]{32}$/, {
        timeout: 120_000,
      })
      const sid = await page.locator(PANE).getAttribute('data-session-id')
      if (sid === null) throw new Error(`SSH pane ${paneId} has no session ID`)
      openedPanes.set(paneId, sid)
      await runAtPrompt(page, `C4-BEFORE-CUT-${paneId}`)
      await expect(scrollback).toContainText(`NOCXC4-BEFORE-CUT-${paneId}`)
    }
    expect(openedPanes.size, 'expected six distinct SSH panes before the cut').toBe(6)
    expect(new Set(openedPanes.values()).size, 'expected six distinct SSH sessions').toBe(6)
    const expectOriginalTabs = async () => {
      const paneIds = [...openedPanes.keys()]
      await expect
        .poll(
          () =>
            page
              .locator(TAB)
              .evaluateAll((tabs) => tabs.map((tab) => tab.getAttribute('data-pane-id'))),
          { message: 'all six original SSH tab IDs must still be present' },
        )
        .toEqual(expect.arrayContaining(paneIds))
    }
    await expect
      .poll(
        async () => {
          const live = new Set(
            (
              await ask<{ sessions: { sessionId: string }[] }>(endpoint, 'sessions.live', {})
            ).sessions.map((s) => s.sessionId),
          )
          return [...openedPanes.values()].every((sid) => live.has(sid))
        },
        { timeout: 60_000, message: 'not all six SSH sessions were live before the cut' },
      )
      .toBe(true)

    // THE COUNT THE RECONNECT COSTS, and a count is a DELTA: the far host's
    // own counter of connections that completed authentication, read before
    // the loss and after the return. What the SIX TABS' OWN OPEN costs is the
    // file-key journey's claim (Q6, `six tabs on one host sign in once`); this
    // one is about what the vault costs the six when they all come back.
    const authBefore = authenticatedConnectionsForUser(fixture, 'e2e')

    // THE VAULT IS SEALED and the transport is lost: the six reconnects come
    // back at once, and every one of them needs the key.
    await ask(endpoint, 'vault.seal', {})
    await ask(endpoint, 'settings.set', { key: 'ssh.reconnect', value: 'auto' })
    proxy.cut()

    await expect.poll(() => unlockPrompts(), { timeout: 300_000 }).toBeGreaterThan(0)

    // ONE PROMPT, ANSWERED ONCE.
    const dialog = page.getByRole('dialog').filter({ hasText: 'Unlock the vault' })
    await expect(dialog).toBeVisible({ timeout: 60_000 })
    await expectOriginalTabs()
    await page.locator('#vault-unlock-passphrase').fill(C4_PASSPHRASE)
    await page.getByRole('dialog').getByRole('button', { name: 'Unlock', exact: true }).click()
    await expect(dialog).not.toBeVisible()
    await expectOriginalTabs()

    // ALL SIX COME BACK, and every single one answers a real shell command
    // before checking the prompt and sign-in counters (matching Q6).
    for (const paneId of openedPanes.keys()) {
      const tab = tabForPane(paneId)
      await tab.click()
      await expect(tab).toHaveAttribute('aria-selected', 'true')
      await expect(page.locator(HEAD)).toHaveAttribute('data-state', 'connected', {
        timeout: 300_000,
      })
      await expect(page.locator(HEAD)).toHaveAttribute('data-helper', 'serving', {
        timeout: 120_000,
      })
      await expect(page.locator(HEAD)).not.toHaveAttribute('data-condition', 'lost', {
        timeout: 120_000,
      })
      await expect(page.locator(PANE)).toHaveAttribute('data-session-id', /^[0-9a-f]{32}$/, {
        timeout: 120_000,
      })
      await expect
        .poll(
          async () => {
            const sid = await page.locator(PANE).getAttribute('data-session-id')
            if (sid === null) return false
            const live = (
              await ask<{ sessions: { sessionId: string }[] }>(endpoint, 'sessions.live', {})
            ).sessions
            return live.some((s) => s.sessionId === sid)
          },
          {
            timeout: 120_000,
            message: `pane ${paneId}'s session was not live after vault unlock`,
          },
        )
        .toBe(true)
      await runAtPrompt(page, `C4-RECOVERED-TAB-${paneId}`)
      await expect(scrollback).toContainText(`NOCXC4-BEFORE-CUT-${paneId}`)
    }

    // THE COUNTS, read after the storm: one prompt and one sign-in.
    expect(unlockPrompts(), 'six tabs raised more than one vault prompt').toBe(1)
    expect(
      authenticatedConnectionsForUser(fixture, 'e2e') - authBefore,
      'six tabs signed in more than once after the loss',
    ).toBe(1)
  } finally {
    backend.stop()
    if (fixture !== null) fixture.proc.kill('SIGKILL')
    if (proxy !== null) await proxy.close().catch(() => {})
    if (context !== null) await context.close().catch(() => {})
    rmSync(hostRoot, { recursive: true, force: true })
  }
})

/**
 * C15: OPEN WITH PLAIN SSH IS THE ESCAPE HATCH, AND A VAULT SECRET DOES NOT TAKE
 * IT AWAY.
 *
 * ## What the owner met
 *
 * A saved profile whose credential is a password in the Vault failed its
 * sign-in, and the one action that exists for exactly that moment — the head's
 * `Open with plain ssh` — answered `system SSH cannot use the connection's vault
 * credential` instead of starting `ssh`. The escape hatch refused on the
 * credential it exists to work around, so a person whose Vault password was
 * wrong had nothing left to press (ALX-3630).
 *
 * ## What this proves
 *
 * The profile's Vault password is the wrong one for the host, and the host
 * refuses it — the pane really is `failed · auth-rejected`, read from the
 * backend's own `pane.connection` frame. The machine's `~/.ssh/config` names a
 * key the host accepts, so the system's ssh CAN get in while ours cannot. The
 * press then reaches a working shell, and the fixture's own count says who
 * signed in: one authenticated connection, the system ssh's.
 *
 * ## Why the backend is its own
 *
 * The vault that holds the refused password is this spec's stand; the shared
 * one would carry its sealed state and its profile into every other spec.
 */
const C15_PASSPHRASE = 'e2e-c15-vault-passphrase'
const C15_PROFILE = 'C15 vault password refused'
/** Deliberately not the host's: the sign-in this spec starts must fail. */
const C15_REFUSED_PASSWORD = 'c15-not-the-password'

standalone(
  'a refused Vault password does not take Open with plain ssh away (C15)',
  async ({ browser }) => {
    standalone.setTimeout(300_000)
    const hostRoot = mkdtempSync(path.join(tmpdir(), 'nocx-c15-host-'))
    const remoteHome = path.join(hostRoot, 'home')
    mkdirSync(remoteHome, { recursive: true, mode: 0o700 })
    const backend = new VaultBackend(readStand().server, {
      root: mkdtempSync(path.join(tmpdir(), 'nocx-c15-')),
    })
    let fixture: SshdFixture | null = null
    let context: BrowserContext | null = null
    try {
      // KEY AUTH ONLY: the fixture refuses every key on `-password` and refuses
      // every password without it, so each carrier has exactly one way in.
      fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
      const endpoint = await backend.start()
      const sshDir = path.join(backend.isolatedHome, '.ssh')
      mkdirSync(sshDir, { recursive: true, mode: 0o700 })
      const hosts = path.join(sshDir, 'known_hosts')
      const configPath = path.join(sshDir, 'config')
      const alias = 'nocx-c15-vault-host'
      writeFileSync(hosts, `${fixture.knownHosts}\n`, { mode: 0o600 })
      // THE MACHINE'S OWN CONFIGURATION is the whole escape route: no identity on
      // the profile, so the system's ssh signs with the key named here — and the
      // agent is switched off, which is the directive that keeps coming back.
      writeFileSync(
        configPath,
        [
          `Host ${alias}`,
          `  HostName ${fixture.host}`,
          `  Port ${fixture.port}`,
          '  User e2e',
          `  IdentityFile "${fixture.userKey}"`,
          '  IdentitiesOnly yes',
          'Host *',
          '  IdentityAgent none',
          `  UserKnownHostsFile "${hosts}"`,
          '  GlobalKnownHostsFile none',
          '  StrictHostKeyChecking yes',
          '  BatchMode yes',
        ].join('\n') + '\n',
        { mode: 0o600 },
      )

      await ask(endpoint, 'vault.setup', { passphrase: C15_PASSPHRASE })
      const minted = await ask<{ row: string }>(endpoint, 'secrets.savePassword', {
        password: C15_REFUSED_PASSWORD,
        name: `e2e@${fixture.host}:${fixture.port}`,
      })
      await ask(endpoint, 'profiles.create', {
        type: 'ssh',
        name: C15_PROFILE,
        options: {
          host: alias,
          port: fixture.port,
          user: 'e2e',
          auth: 'password',
          passwordSecret: minted.row,
        },
      })

      const client = await createBackendPage(browser, endpoint)
      context = client.context
      const page = client.page
      const observations: string[] = []
      page.on('websocket', (ws) => {
        if (!ws.url().includes('/session')) return
        ws.on('framereceived', ({ payload }) => {
          if (typeof payload === 'string' && payload.includes('"method":"pane.connection"')) {
            observations.push(payload)
          }
        })
      })
      await page.goto('/')
      await appReadyForInput(page)
      await startConnection(page, C15_PROFILE)

      const head = page.locator(HEAD)
      const openPlain = head.getByRole('button', { name: 'Open with plain ssh' })
      // THE FAILURE IS THE PRECONDITION, read from the backend's own word: a
      // refused sign-in, not a timeout, a lost channel or a changed host key.
      await expect(head).toHaveAttribute('data-state', 'failed', { timeout: 60_000 })
      await expect
        .poll(() => observations.some((f) => f.includes('"cause":"auth-rejected"')), {
          message: 'the pane never reported an auth-rejected connection',
        })
        .toBe(true)
      await expect(openPlain).toBeEnabled()
      // AND NOBODY SIGNED IN YET: the Vault password was the only credential our
      // dial offered, and the host refused it. The action below is therefore the
      // ONLY way this host is reachable from here.
      expect(
        authenticatedConnectionsForUser(fixture, 'e2e'),
        'the refused Vault password must not have signed in',
      ).toBe(0)

      await openPlain.click()
      await expect
        .poll(
          () =>
            observations.some(
              (f) => f.includes('"state":"plain"') && f.includes('"reason":"user-requested"'),
            ),
          { message: 'the press never reached the plain carrier' },
        )
        .toBe(true)
      await expect(head).toHaveAttribute('data-state', 'plain', { timeout: 60_000 })
      // AND THE RECOVERED PANE WEARS NONE OF THE FAILURE (review finding on the
      // first cut of this fix): the card said the terminal did not start, and
      // it did. The transport leaving `failed` also takes the plain offer with
      // it, which is what a cover derived from the offer would read — so the
      // card has to go and the head has to stay uncovered, or a working
      // terminal keeps a red band over it and a hidden connection state for the
      // rest of its life. The old assertion above could not see either: it
      // reads an attribute `display: none` does not change.
      await expect(page.locator(`${PANE} [data-testid="pane-start-error"]`)).toBeHidden()
      await expect(head).not.toHaveAttribute('data-covered', 'true')
      // A WORKING SHELL, not merely a launched process: the marker is echoed by a
      // command the far shell ran.
      await page.locator(`${PANE} .terminal-live-container`).click()
      await page.keyboard.type('echo "NOCX""C15-PLAIN-ROUND-TRIP"')
      await page.keyboard.press('Enter')
      await expect(page.locator(PANE)).toContainText('NOCXC15-PLAIN-ROUND-TRIP', {
        timeout: 60_000,
      })
      // WHO SIGNED IN: the system's ssh, with the configuration's key. How many
      // connections it opened is OpenSSH's business — the pane's own probes ride
      // the same config — so the claim is the sign-in itself, which the refused
      // Vault credential had made impossible.
      expect(
        authenticatedConnectionsForUser(fixture, 'e2e'),
        'the plain open reached a shell without the host ever accepting a sign-in',
      ).toBeGreaterThan(0)
    } finally {
      await context?.close().catch(() => {})
      backend.stop()
      if (fixture !== null) fixture.proc.kill('SIGKILL')
      rmSync(hostRoot, { recursive: true, force: true })
    }
  },
)
