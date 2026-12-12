/**
 * AN OPEN ORDER IS READY WHEN THE PANE IS BOUND TO THE SHELL IT ADOPTED — not
 * when the head says so (nocx-o7knq).
 *
 * The head and the bind are two different facts about one ssh open, and the
 * gap between them is where PR #1099's and PR #1105's WebKit shards typed:
 * `data-attempt` read `integrated:none` while the composer still belonged to
 * the plain shell. The renderer learns which shell to show from a
 * `pane.connection` observation, but the quiet swap that follows asks the
 * backend for the live sessions (`sessions.live`) and then claims the one the
 * observation named; only that claim's bind writes the pane's
 * `data-session-id` (frontend/src/terminal-content.ts, `markAsFileDropTarget`).
 * A line typed at the composer in between belongs to the bind it was typed
 * into and reaches neither shell: the swap settles the old bind, and the line
 * comes back to the composer as the person's own draft rather than running
 * (`_settleDeferredShellSubmissions`). Nothing appears on the far side, so a
 * spec waiting for the command's block waits for a command nobody executed.
 *
 * This spec makes that gap as wide as it likes and then reads the helper
 * through it:
 *
 *  1. the far shell's own `.zshrc` waits for a file ONLY in the integrated
 *     candidate (`NOCX_SESSION_ID` is the launcher's variable; a bare login
 *     shell has none), so the candidate cannot prove its prompt inside the
 *     order's pause and the plain half is shown — the race the shards lost,
 *     made deterministic instead of hoped for;
 *  2. the spec holds the backend's answer to `sessions.live` — the first of the
 *     two network waits in `_adoptPromotedShell` — so the window stays open
 *     while it looks;
 *  3. with the head at `integrated:none` and the pane's `data-session-id` still
 *     the replaced shell's, `promptReadyForOpenedShell` must NOT be finished;
 *  4. released, the helper finishes, the pane is bound to the adopted session,
 *     and the first command typed at that composer produces its block.
 *
 * Point 3 is the one the first version of the fix failed: it waited for the
 * head alone.
 */
import { mkdirSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'

import {
  appReadyForInput,
  expect,
  promptReadyForOpenedShell,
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

const PANE = '.pane.active'
const HEAD = `${PANE} [data-testid="connection-head"]`
const EDITOR = `${PANE} .nocx-editor-input`
const COMMAND = 'echo after-the-bind'

/** A remote home of this spec's own, under the stand's disposable home. */
function remoteHome(): string {
  const home = path.join(path.dirname(readStand().home), `open-order-bind-${Date.now()}`)
  mkdirSync(home, { recursive: true, mode: 0o700 })
  return home
}

/** What one routed frame says, or null for anything this spec does not read. */
function frameOf(
  payload: string,
): { id?: string | number; method?: string; params?: unknown } | null {
  try {
    const parsed = JSON.parse(payload) as unknown
    if (typeof parsed !== 'object' || parsed === null) return null
    return parsed as { id?: string | number; method?: string; params?: unknown }
  } catch {
    return null
  }
}

test('the open order is ready only once the pane is bound to the shell it adopted', async ({
  page,
}) => {
  test.setTimeout(240_000)
  const home = remoteHome()
  const candidateRelease = path.join(home, '.candidate-release')
  // THE CANDIDATE'S STARTUP IS THE GATE, and only the candidate's: the launcher
  // exports NOCX_SESSION_ID into the shell it execs, and a bare login shell has
  // no such variable. Blocking here keeps channel 1 unproven past the order's
  // pause, so the plain half is what the person is shown — the state the shards
  // reached by luck (design §5.2: fallback, then a late proof becomes the quiet
  // swap).
  writeFileSync(
    path.join(home, '.zshrc'),
    [
      'if [ -n "${NOCX_SESSION_ID:-}" ]; then',
      `  while [ ! -e "${candidateRelease}" ]; do sleep 0.05; done`,
      'fi',
      '',
    ].join('\n'),
  )
  const fixture: SshdFixture = await startSshd({
    home,
    cwd: home,
    args: ['-shell', '/bin/zsh'],
  })
  let profileId: string | null = null

  // THE ADOPTION'S OWN ANSWER, HELD AT THE WIRE. `sessions.live` is the first
  // thing `_adoptPromotedShell` asks, and the bind is written only after the
  // session is claimed on top of it — so holding this answer holds the window
  // the head already opened. Nothing here is a delay: the answer is released
  // when this spec decides, and every round trip in between is an assertion on
  // the state the product is in.
  let armed = false
  let adopted: string | null = null
  const heldRequests = new Set<string | number>()
  const heldAnswers: Array<() => void> = []
  let announceHeld!: () => void
  const answerHeld = new Promise<void>((resolve) => {
    announceHeld = resolve
  })
  /** Deliver every held answer — ONCE, whichever path reaches it: the end of
   *  the test, or the moment the barrier lets the swap finish. */
  let released = false
  const releaseHeldAnswers = (): void => {
    if (released) return
    released = true
    for (const deliver of heldAnswers) deliver()
  }

  try {
    await page.routeWebSocket('**/session*', (socket) => {
      const server = socket.connectToServer()
      socket.onMessage((message) => {
        if (typeof message === 'string') {
          const request = frameOf(message)
          if (armed && request?.method === 'sessions.live' && request.id !== undefined) {
            heldRequests.add(request.id)
          }
        }
        server.send(message)
      })
      server.onMessage((message) => {
        if (typeof message !== 'string') {
          socket.send(message)
          return
        }
        const frame = frameOf(message)
        if (frame?.method === 'pane.connection') {
          const params = frame.params as
            { sessionId?: unknown; attempt?: { shown?: unknown } } | undefined
          if (params?.attempt?.shown === 'integrated' && typeof params.sessionId === 'string') {
            // The observation that announces the adopted shell: the renderer is
            // about to ask which session holds the pane, and that is what this
            // spec holds.
            adopted = params.sessionId
            armed = true
          }
        }
        if (frame?.id !== undefined && heldRequests.has(frame.id)) {
          heldRequests.delete(frame.id)
          heldAnswers.push(() => socket.send(message))
          announceHeld()
          return
        }
        socket.send(message)
      })
    })
    const sshDir = path.join(readStand().home, '.ssh')
    mkdirSync(sshDir, { recursive: true, mode: 0o700 })
    writeFileSync(path.join(sshDir, 'known_hosts'), `${fixture.knownHosts}\n`)

    await page.goto('/')
    await appReadyForInput(page)
    const endpoint = await resolveBackend(page)
    const profileName = `e2e-open-order-${Date.now()}`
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
    profileId = created.id
    await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), 'script')

    await page.keyboard.press('Control+Shift+P')
    const search = page.locator('.quick-connect__search input')
    await expect(search).toBeVisible({ timeout: 30_000 })
    await search.fill(profileName)
    await expect(page.locator('.quick-connect__item', { hasText: profileName })).toBeVisible({
      timeout: 10_000,
    })
    await page.keyboard.press('Enter')

    // THE PLAIN HALF IS WHAT THE ORDER SHOWED, and it is bound: the candidate
    // is still sitting in the far shell's gated rc, so the pause expired.
    const head = page.locator(HEAD)
    const pane = page.locator(PANE)
    await expect(head).toHaveAttribute('data-attempt', /^plain:/, { timeout: 90_000 })
    await expect(pane).toHaveAttribute('data-session-id', /^[0-9a-f]{32}$/, { timeout: 60_000 })
    const shownBefore = await pane.getAttribute('data-session-id')

    // ONLY NOW may the candidate prove itself.
    writeFileSync(candidateRelease, '')
    await answerHeld
    expect(adopted, 'the observation announced no adopted session').not.toBeNull()
    expect(adopted).not.toBe(shownBefore)

    // THE HEAD IS THERE, THE BIND IS NOT — the exact moment the shards typed
    // into, held open by the answer this spec has not delivered.
    await expect(head).toHaveAttribute('data-attempt', 'integrated:none')
    expect(await pane.getAttribute('data-session-id')).not.toBe(adopted)

    // THE BARRIER IS THE FIRST OF TWO FACTS, AND IT IS NOT A PAUSE. While the
    // answer is held exactly two things can arrive, and whichever comes first
    // decides this test: the helper finishing, or the window read back off the
    // page. A helper that waits for the bind cannot finish at all — the swap is
    // blocked on the answer this spec holds — so for it the window is the only
    // outcome there is; a helper that read only the head has nothing to wait
    // for and finishes, which is the defect. A duration cannot say either of
    // those things, because on a loaded machine it decides for the helper.
    const helper = promptReadyForOpenedShell(page)
    const firstOutcome = await Promise.race([
      helper.then(() => 'helper-finished' as const),
      (async () => {
        await expect(head).toHaveAttribute('data-attempt', 'integrated:none')
        expect(await pane.getAttribute('data-session-id')).not.toBe(adopted)
        return 'window-old' as const
      })(),
    ])
    expect(
      firstOutcome,
      'the helper finished while the pane was still bound to the shell the observation replaced',
    ).toBe('window-old')

    // RELEASED: the claim completes and this time the bind moves.
    releaseHeldAnswers()
    await helper
    // READ ONCE, AT THE MOMENT THE HELPER FINISHED. No waiting matcher above or
    // below may fetch the bind for it: waiting is exactly what would hide a
    // helper that returned before the pane was bound.
    expect(
      await pane.getAttribute('data-session-id'),
      'the helper finished with the pane still bound to the shell it replaced',
    ).toBe(adopted)

    // THE FIRST COMMAND AT THAT COMPOSER RUNS THERE, which is what the shards
    // waited thirty seconds for and never saw.
    await page.locator(EDITOR).click()
    await page.keyboard.type(COMMAND)
    await page.keyboard.press('Enter')
    const block = page.locator(`${PANE} .cmd-block`, { hasText: COMMAND })
    await expect(block.first()).toBeVisible({ timeout: 30_000 })
    await expect(block.first()).toContainText(COMMAND)
  } finally {
    releaseHeldAnswers()
    if (profileId !== null) {
      try {
        const endpoint = await resolveBackend(page)
        await rpc(page, endpoint, 'profiles.delete', { id: profileId })
      } catch {
        // The tab is gone with the stand; a cleanup may not replace the failure.
      }
    }
    try {
      await stopSshd(fixture)
    } catch {
      // Same rule as the profile above.
    }
    // THE REMOTE HOME IS THIS SPEC'S OWN (e2e/stand.ts removes only the stand's
    // `home`), so it goes after the fixtures that were writing into it.
    try {
      rmSync(home, { recursive: true, force: true })
    } catch {
      // Same rule again.
    }
  }
})
