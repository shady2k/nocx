/**
 * A page reconnects to a restarted backend and reattaches its live pane
 * without a user action (nocx-xn63t.6.33).
 */
import { expect } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, unlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import {
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
  type SshdFixture,
} from './sshd-fixture'
import {
  standalone as test,
  VaultBackend,
  bindResolvableEndpoint,
  openControlPlane,
  promptReady,
  persistedActiveTab,
  type BackendEndpoint,
  type DisposableRoot,
} from './harness'
import { readStand } from './stand'
import { traceparentForTest } from './trace-context.mts'

const serverBin = () => readStand().server
/**
 * The program the pane runs, and it prints BOTH facts on every line: the tick,
 * which can only grow while it keeps running, and its own pid (`$$`), which is
 * what makes "the same program" checkable from the screen at any moment rather
 * than only while its first line happens to still be visible. The ticker this
 * is modelled on (e2e/local-session-reattach.spec.ts) prints the pid once, and
 * that spec answers the scroll problem by not comparing it at all after a
 * restart; printing it every time buys the comparison back.
 *
 * The marker is split across the shell's own string concatenation so the pty's
 * ECHO of the typed line cannot be mistaken for the program's output — the
 * same trick internal/app/local_pane_test.go uses, and for the same reason.
 */
const ticker =
  'echo "NOCXJOB=""$$"; i=0; while :; do i=$((i+1)); echo "NOCXTICK=""$i"" PID=""$$"; sleep 0.2; done'

interface LiveSession {
  sessionId: string
  paneId: string | null
}

async function screenText(page: import('@playwright/test').Page): Promise<string> {
  return (await page.locator('.pane.active .terminal-live-grid').textContent()) ?? ''
}

/** The highest tick on screen, and the pid the program printed beside it — the
 *  LAST such line, which is the newest byte the pane drew. Reading the pid off
 *  the newest tick rather than off the one-time `NOCXJOB=` line is what keeps
 *  this readable after the grid has scrolled. */
function progress(text: string): { pid: number; tick: number } {
  let pid = 0
  let tick = 0
  for (const match of text.matchAll(/NOCXTICK=(\d+) PID=(\d+)/g)) {
    tick = Math.max(tick, Number(match[1]))
    pid = Number(match[2])
  }
  return { pid, tick }
}

/** The pids of this machine's helper daemons started under one home. */
function daemonsFor(isolatedHome: string): number[] {
  try {
    return execFileSync('pgrep', ['-f', join(isolatedHome, '.nocx', 'helper')], {
      encoding: 'utf8',
    })
      .split('\n')
      .map((line) => Number(line.trim()))
      .filter((pid) => Number.isInteger(pid) && pid > 0)
  } catch {
    // pgrep exits non-zero when nothing matches, which is an answer.
    return []
  }
}

/** Whether every helper daemon under a home has gone, bounded by a deadline. */
async function daemonsGone(isolatedHome: string, withinMs: number): Promise<boolean> {
  const deadline = Date.now() + withinMs
  for (;;) {
    if (daemonsFor(isolatedHome).length === 0) return true
    if (Date.now() > deadline) return false
    const { promise, resolve: resume } = Promise.withResolvers<void>()
    setTimeout(resume, 50)
    await promise
  }
}

/**
 * End the helper daemons started under one home, the way the Go tests end
 * theirs — and for the same reason: the daemon is DETACHED by design (D1) and
 * nothing retires a generation yet, so a spec that stopped only its own
 * `nocx-server` would leave a process holding a PTY under a home the run is
 * finished with.
 *
 * SIGTERM FIRST AND SIGKILL ONLY FOR WHAT IGNORED IT, and each phase is WAITED
 * FOR on the OS's own answer — is this pid still there — rather than on a
 * duration, so a daemon that will not go is reported rather than left behind.
 * Same two steps, and the same reason, as e2e/local-session-reattach.spec.ts,
 * which is where they were bought.
 *
 * A FUNCTION RATHER THAN AN INLINE LOOP because `no-unsafe-finally` refuses a
 * literal `throw` in the caller's `finally`: written there it reads as a
 * deliberate replacement of whatever the body threw, and a leaked daemon is
 * not a verdict on this spec's subject. As a call, the cleanup's own failure
 * is reported as itself.
 */
async function endDaemonsUnder(isolatedHome: string): Promise<void> {
  if (isolatedHome === '') return
  for (const signal of ['SIGTERM', 'SIGKILL'] as const) {
    const survivors = daemonsFor(isolatedHome)
    if (survivors.length === 0) return
    for (const pid of survivors) {
      try {
        process.kill(pid, signal)
      } catch {
        /* already gone */
      }
    }
    if (await daemonsGone(isolatedHome, 15_000)) return
  }
  throw new Error(
    `this spec's helper daemon(s) ${daemonsFor(isolatedHome).join(', ')} outlived SIGTERM and SIGKILL`,
  )
}

function aliveFromTheOS(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch {
    return false
  }
}

test('reconnects and reattaches a live pane after backend restart without a click', async ({
  page,
}) => {
  test.setTimeout(120_000)
  const home: DisposableRoot = { root: mkdtempSync(join(tmpdir(), 'nocx-auto-reconnect-')) }
  const backend = new VaultBackend(serverBin(), home)
  let endpoint: BackendEndpoint | null = null
  let isolatedHome = ''
  try {
    endpoint = await backend.start()
    await bindResolvableEndpoint(page, async () => {
      if (!endpoint) {
        return {
          ok: false,
          kind: 'no-server',
          message: 'The backend is unavailable.',
          remedy: 'Retry when the backend is available.',
        }
      }
      return {
        ok: true,
        host: '127.0.0.1',
        port: endpoint.port,
        token: endpoint.token,
        kind: '',
        message: '',
        remedy: '',
      }
    })
    await page.goto('/')
    await promptReady(page)
    await expect(page.locator('.nocx-tab')).toHaveCount(1, { timeout: 30_000 })

    const firstWire = await openControlPlane(endpoint.port, endpoint.token)
    const live = (await firstWire.call('sessions.live', {})) as { sessions: LiveSession[] }
    expect(live.sessions).toHaveLength(1)
    const sessionId = live.sessions[0]!.sessionId
    const paneId = live.sessions[0]!.paneId
    firstWire.close()

    await page.keyboard.type(ticker)
    await page.keyboard.press('Enter')
    await expect
      .poll(async () => progress(await screenText(page)).pid, { timeout: 30_000 })
      .toBeGreaterThan(0)
    const before = progress(await screenText(page))
    expect(before.tick).toBeGreaterThan(0)
    expect(aliveFromTheOS(before.pid)).toBe(true)

    // Replace the coordinator while leaving the renderer and its socket open.
    endpoint = await backend.restart()

    // No click, Retry, reload or endpoint rebinding: the renderer's provider
    // returns the new endpoint on its own next automatic attempt.
    await expect(page.locator('dialog.ui-connection-overlay')).not.toHaveAttribute('open', {
      timeout: 30_000,
    })
    await expect
      .poll(async () => progress(await screenText(page)).tick, { timeout: 30_000 })
      .toBeGreaterThan(before.tick)
    // THE SAME PROGRAM IS STILL PRINTING. The pid rides every tick line, so
    // this is the pid beside the NEWEST tick — the one the poll above waited
    // for — and not a first line that happened to stay on screen. A pane that
    // had opened a fresh shell would print a different one, however alive the
    // old process still is on the helper.
    const after = progress(await screenText(page))
    expect(after.pid).toBe(before.pid)
    // And the OS agrees that pid is still there — the program was never
    // restarted, whatever the screen says.
    expect(aliveFromTheOS(before.pid)).toBe(true)
    await expect(page.locator('body')).not.toContainText(/The connection is gone/)

    // AND NOTHING THE PRODUCT SHOWS SAYS THIS SESSION ENDED. Two checks, one
    // per sentence an earlier coordinator restart produced over a shell that
    // was still running and was taken back by the replacement.

    // (1) THE UNRECONCILED NOTICE (nocx-xn63t.6.34): an open command carried
    // over from the previous coordinator used to wear "<n> in this tab:
    // neither running nor finished" until a later restart settled it. The
    // settle now runs off the replay a re-adoption performs, so it is gone
    // before this page draws it — and this is the only sentence the product
    // builds from those words (frontend/src/unreconciled-notice.tsx).
    await expect(page.locator('body')).not.toContainText(/neither running nor finished/)

    // (2) THE INTERRUPTION NOTIFICATIONS (nocx-xn63t.6.33): "Local session was
    // interrupted" and "Session on <host> was interrupted", which monitorExit
    // raised for a Stop. No legitimate surface prints "was interrupted" in
    // this scenario — the pane's own words for a loss are "The connection is
    // gone" (asserted above), and a frozen row whose status is `interrupted`
    // renders as unknown rather than as this phrase — so a match here is one
    // of those two notifications, for a local session here.
    await expect(page.locator('body')).not.toContainText(/was interrupted/)

    // THE SESSION THE REPLACEMENT RE-ADOPTED IS THE ONE THE PANE WAS THE PIPE
    // OF — same session id, same pane. The entry carries the whole identity
    // (instanceId, sessionEpoch, replayFrom, attached), and objectContaining
    // is how the two fields this spec is about are named without asserting the
    // rest of the backend's own answer.
    const secondWire = await openControlPlane(endpoint.port, endpoint.token)
    const adopted = (await secondWire.call('sessions.live', {})) as { sessions: LiveSession[] }
    expect(adopted.sessions as unknown[]).toContainEqual(
      expect.objectContaining({ sessionId, paneId }),
    )
    secondWire.close()
  } finally {
    backend.stop()
    try {
      isolatedHome = backend.isolatedHome
    } catch {
      // The backend did not start, so it started no helper daemon.
    }
    await endDaemonsUnder(isolatedHome)
  }
})

function buildPreviousCoordinator(root: string, bindRefusal: string): string {
  const overlay = join(root, 'embed-overlay.json')
  const server = join(root, 'previous-server')
  const platform = process.platform === 'darwin' ? 'darwin' : 'linux'
  const arch = process.arch === 'arm64' ? 'arm64' : 'amd64'
  const artifact = `nocx-helper-${platform}-${arch}.gz`
  const embedded = resolve('internal/helper/deploy/artifacts/bin/local', artifact)
  // Build a distinct artifact for the same helper protocol with the stand's
  // own recipe. The additional tag stamps the variant into Go's build info.
  const connectionSource = resolve('internal/helper/sshsvc/connection.go')
  const signature =
    'func (s *Service) connection(ctx context.Context, p proto.ConnectionParams) (proto.ConnectionResult, error) {'
  const original = readFileSync(connectionSource, 'utf8')
  if (!original.includes(signature))
    throw new Error('SSH binding fixture no longer matches its helper op')
  const switched = join(root, 'connection.go')
  const sshOverlay = join(root, 'ssh-overlay.json')
  // Only the old helper's pane bind can be refused. Its SSH transport, the
  // child's process and the coordinator's normal recovery path all stay real.
  writeFileSync(
    switched,
    original.replace('import (', 'import (\n\t"os"').replace(
      signature,
      `${signature}
    if _, err := os.Stat(${JSON.stringify(bindRefusal)}); p.PaneID != "" && err == nil {
        return proto.ConnectionResult{}, os.ErrPermission
    }`,
    ),
  )
  writeFileSync(sshOverlay, JSON.stringify({ Replace: { [connectionSource]: switched } }))
  execFileSync(
    'make',
    [
      'helper-local',
      `HELPER_LOCAL_DIR=${root}`,
      `HELPER_LOCAL_TARGETS=${platform}/${arch}`,
      'HELPER_LOCAL_TAGS=nocx_local_ssh,nocx_dev_bind',
    ],
    {
      env: {
        ...process.env,
        GOFLAGS: [process.env.GOFLAGS, `-overlay=${sshOverlay}`].filter(Boolean).join(' '),
      },
    },
  )
  writeFileSync(overlay, JSON.stringify({ Replace: { [embedded]: join(root, artifact) } }))
  execFileSync('go', [
    'build',
    '-buildvcs=false',
    '-overlay',
    overlay,
    '-tags',
    'nocx_dev_bind',
    '-o',
    server,
    './cmd/nocx-server',
  ])
  return server
}

// Set up before the page fixture so its modal report and snapshot run while
// the replacement is still serving. Stopping it raises Connection status.
interface HelperUpdate {
  previous: VaultBackend
  replacement: VaultBackend
  bindRefusal: string
  endpoint: BackendEndpoint
  fixture: SshdFixture
}

const updateTest = test.extend<{ update: HelperUpdate }>({
  update: [
    // eslint-disable-next-line no-empty-pattern
    async ({}, use, info) => {
      info.setTimeout(240_000)
      const root = mkdtempSync(
        join(process.platform === 'darwin' ? '/tmp' : tmpdir(), 'nocx-update-'),
      )
      const home: DisposableRoot = { root }
      const bindRefusal = join(root, 'refuse-old-helper-bind')
      const previous = new VaultBackend(buildPreviousCoordinator(root, bindRefusal), home)
      const replacement = new VaultBackend(serverBin(), home)
      let isolatedHome = ''
      let fixture: SshdFixture | undefined
      try {
        const endpoint = await previous.start()
        isolatedHome = previous.isolatedHome
        const remoteHome = join(root, 'ssh')
        mkdirSync(remoteHome)
        fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
        await use({ previous, replacement, bindRefusal, endpoint, fixture })
      } finally {
        replacement.stop()
        previous.stop({ preserveLogs: false })
        await endDaemonsUnder(isolatedHome)
        if (fixture) await stopSshd(fixture)
      }
    },
    { auto: true },
  ],
})

updateTest(
  'keeps the live SSH process and its command through a helper update',
  async ({ page, update }, info) => {
    const { previous, replacement, fixture, bindRefusal } = update
    const traceparent = traceparentForTest(info.testId)
    let endpoint = update.endpoint
    const isolatedHome = previous.isolatedHome
    const sshDir = join(isolatedHome, '.ssh')
    mkdirSync(sshDir, { recursive: true, mode: 0o700 })
    writeFileSync(join(sshDir, 'known_hosts'), fixture.knownHosts + '\n')

    await bindResolvableEndpoint(page, async () => ({
      ok: true,
      host: '127.0.0.1',
      ...endpoint,
      traceparent,
      kind: '',
      message: '',
      remedy: '',
    }))
    await page.goto('/')
    await promptReady(page)
    await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), 'script')
    const profile = 'Helper update SSH'
    await rpc(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: profile,
      options: {
        host: fixture.host,
        port: fixture.port,
        user: fixture.user,
        keyPath: fixture.userKey,
      },
    })
    const openProfile = async (): Promise<void> => {
      await page.keyboard.press('Control+Shift+P')
      const search = page.locator('.quick-connect__search input')
      await expect(search).toBeVisible()
      await search.fill(profile)
      await expect(page.locator('.quick-connect__item', { hasText: profile })).toBeVisible()
      await page.keyboard.press('Enter')
      await expect(page.locator('.pane.active').getByTestId('connection-head')).toHaveAttribute(
        'data-state',
        'connected',
        { timeout: 30_000 },
      )
      await promptReady(page)
    }
    await openProfile()
    const pane = page.locator('.pane.active')
    const sid = await pane.getAttribute('data-session-id')
    expect(sid).toBeTruthy()
    const live = await rpc<{ sessions: LiveSession[] }>(page, endpoint, 'sessions.live', {})
    const paneId = live.sessions.find((entry) => entry.sessionId === sid)?.paneId
    expect(paneId).toBeTruthy()
    const restored = page.locator(`.pane[data-session-id="${sid!}"]`)
    const head = restored.getByTestId('connection-head')
    const ticks = async () =>
      progress((await restored.locator('.terminal-live-grid').textContent()) ?? '')
    const inventory = async () => {
      const result = await rpc<{
        sessions: { hostSessionId: { session: string; generation: string } }[]
      }>(page, endpoint, 'sessions.inventory', {})
      return result.sessions
    }
    const commandRecord = async () => {
      const result = await rpc<{
        entries: { intent: string; status: string; unreconciled: string | null }[]
      }>(page, endpoint, 'ledger.query', { scope: 'everywhere', paneId })
      return result.entries.find((entry) => entry.intent.includes('NOCXTICK='))
    }
    const generation = (await inventory()).find((entry) => entry.hostSessionId.session === sid)
      ?.hostSessionId.generation
    expect(generation).toBeTruthy()

    await page.keyboard.type(ticker)
    await page.keyboard.press('Enter')
    await expect(restored.locator('.cmd-block-running')).toBeVisible({ timeout: 30_000 })
    await expect.poll(async () => (await ticks()).tick).toBeGreaterThan(0)
    const before = await ticks()
    const openRecord = { status: expect.stringMatching(/^(pending|running)$/), unreconciled: null }
    await expect.poll(commandRecord).toMatchObject(openRecord)

    // SIGKILL skips the debounced UI-state flush. A live ticker and an open
    // ledger record say nothing about which tab the replacement will show.
    await expect.poll(() => persistedActiveTab(previous)).toBe(paneId)
    await previous.crash()
    writeFileSync(bindRefusal, '')
    endpoint = await replacement.start()
    await page.reload()
    const reconnect = head.getByRole('button', { name: 'Reconnect', exact: true })
    await expect(reconnect).toBeVisible({ timeout: 45_000 })
    await expect(restored).toHaveClass(/\bactive\b/)
    await expect(restored).toContainText(/could not restore the SSH connection/)
    await expect.poll(async () => (await ticks()).tick).toBeGreaterThan(before.tick)
    const beforePress = await ticks()
    expect(beforePress.pid).toBe(before.pid)

    unlinkSync(bindRefusal)
    await reconnect.click()
    await expect(head).toHaveAttribute('data-state', 'connected', { timeout: 30_000 })
    await expect.poll(async () => (await ticks()).tick).toBeGreaterThan(beforePress.tick)
    expect((await ticks()).pid).toBe(before.pid)
    await expect.poll(commandRecord).toMatchObject(openRecord)
    await expect(restored).not.toContainText(/could not restore the SSH connection/)
    await expect(restored.locator('.nocx-unreconciled-notice')).toHaveCount(0)

    // Opening the same destination on the newly installed helper must not
    // replace the source the restored pane reads or stop its process.
    await openProfile()
    const freshSID = await page.locator('.pane.active').getAttribute('data-session-id')
    expect(freshSID).toBeTruthy()
    expect(freshSID).not.toBe(sid)
    const fresh = (await inventory()).find((entry) => entry.hostSessionId.session === freshSID)
    expect(fresh?.hostSessionId.generation).toBeTruthy()
    expect(fresh?.hostSessionId.generation).not.toBe(generation)
    const restoredElementId = await restored.getAttribute('id')
    expect(restoredElementId).toMatch(/^pane-\d+$/)
    await page.locator(`.nocx-tab[data-pane-id="${restoredElementId!.slice(5)}"]`).click()
    await expect(head).toHaveAttribute('data-state', 'connected')
    const afterSwitch = await ticks()
    await expect.poll(async () => (await ticks()).tick).toBeGreaterThan(afterSwitch.tick)
    expect((await ticks()).pid).toBe(before.pid)
    await expect(restored.locator('.nocx-unreconciled-notice')).toHaveCount(0)
  },
)
