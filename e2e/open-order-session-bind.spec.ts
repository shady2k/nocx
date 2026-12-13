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
 *     the replaced shell's, `promptReadyForOpenedShell` must observe the
 *     mismatch before it can finish;
 *  4. released, the helper finishes, the pane is bound to the adopted session,
 *     and the first command typed at that composer produces its block.
 *
 * Point 3 is the one the first version of the fix failed: it waited for the
 * head alone.
 *
 * THE WINDOW IS NOT A COMPOSER DEADLINE, and this spec runs it in both states
 * the plain half is in when the swap lands (nocx-20oz5). Nothing asserts the
 * composer is on screen inside the window: the plain half owns one only while
 * its own startup window is open — ten seconds, after which the transport
 * settles it `conventional`, and a conventional shell is a terminal — so an
 * assertion there measures how fast this run's page reads were, not what the
 * product promises. Run 49088134209 spent 9.50 s in one `getAttribute`, released
 * the candidate after the bound had run out, and failed waiting for the composer.
 * The composer the swap must leave usable is asserted where it IS a fact: the
 * first command typed at it, after the adoption lands.
 *
 * EVERY FACT HERE IS PER PANE, SO THE PANE IS NAMED (ALX-3882). The page has a
 * local tab before this spec opens one, and its observation is an integrated
 * shell too, so "the newest integrated observation" and ".pane.active" both
 * answer about whichever pane happens to be first or newest — not about the one
 * this spec opened. Measured on CI (run 49034479087): the `adopted` this spec
 * had latched was a `kind=local` session opened forty seconds earlier, the
 * helper's `expected` was that same local session, and the assertion reported
 * its "Received" from a pane this spec never opened. Both are pinned to the
 * wire id of the pane under test now, so a tab that closes fails the read it
 * invalidates instead of answering with a neighbour's session.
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

const ACTIVE = '.pane.active'
const HEAD_IN = (selector: string): string => `${selector} [data-testid="connection-head"]`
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

// THE PLAIN HALF IS IN ONE OF TWO STATES WHEN THE SWAP LANDS, and this spec runs
// both rather than whichever one the machine happens to be fast enough for. The
// plain half owns an app composer only while its own startup window is open:
// ten seconds after it opened nothing has proved its shell, the transport
// settles it `conventional` (`expireIntegrationStartup`, bound =
// `lifecycle.HelloTimeout`), and a conventional shell is a terminal — keys go to
// the grid — so the composer is gone and the pane waits for the swap as a bare
// terminal. Both states happen in the product by itself, so both are exercised
// here; ALX-3941 is what it cost to learn that the second one existed
// (nocx-20oz5).
for (const plainHalf of ['waiting', 'settled'] as const) {
  test(`the open order is ready only once the pane is bound to the shell it adopted (the plain half ${plainHalf})`, async ({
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
    let adopted: string | null = null
    /** Every session the transport settled `conventional`, by id — the wire's own
     *  answer about the plain half, which this spec reads instead of waiting out. */
    const settledConventional = new Set<string>()
    // WHICH PANE THIS SPEC IS ABOUT, as the protocol names it. Learned once the
    // plain half is bound (below) and used from then on to scope both the
    // observation the spec waits for and every locator it reads.
    let sshPaneId: string | null = null
    // THE OTHER EVENT OF THIS SWAP: the order closes the shell it replaced, right
    // after it publishes the winner (`internal/panedriver/order.go`, `watch`:
    // `Show`, then `close(plain)`), and the page is told with an ordinary `exit`
    // notification for the session the pane still shows. Not a timer and not a
    // guess: this is the backend's own statement that the shell is gone, and the
    // spec waits for it before it lets the adoption finish.
    let replacedSession: string | null = null
    let replacedEnded = false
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
        const heldRequests = new Set<string | number>()
        let armed = false
        socket.onMessage((message) => {
          if (typeof message === 'string') {
            const request = frameOf(message)
            if (
              !released &&
              armed &&
              request?.method === 'sessions.live' &&
              request.id !== undefined
            ) {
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
          if (frame?.method === 'session.integrationChanged') {
            const changed = frame.params as { sessionId?: unknown; status?: unknown } | undefined
            if (typeof changed?.sessionId === 'string' && changed.status === 'conventional') {
              settledConventional.add(changed.sessionId)
            }
          }
          if (!released && frame?.method === 'pane.connection') {
            const params = frame.params as
              { paneId?: unknown; sessionId?: unknown; attempt?: { shown?: unknown } } | undefined
            if (
              sshPaneId !== null &&
              params?.paneId === sshPaneId &&
              params.attempt?.shown === 'integrated' &&
              typeof params.sessionId === 'string'
            ) {
              // The observation that announces the adopted shell: the renderer is
              // about to ask which session holds the pane, and that is what this
              // spec holds. IT MUST BE THIS PANE'S OWN: the local tab publishes
              // the same shape, and its session is not the one this open adopted.
              adopted = params.sessionId
              armed = true
            }
          }
          if (
            frame?.method === 'exit' &&
            replacedSession !== null &&
            (frame.params as { sessionId?: unknown } | undefined)?.sessionId === replacedSession
          ) {
            // The order ended the shell this pane is still showing.
            replacedEnded = true
          }
          if (frame?.id !== undefined && heldRequests.delete(frame.id) && !released) {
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
      await expect(page.locator(HEAD_IN(ACTIVE))).toHaveAttribute('data-attempt', /^plain:/, {
        timeout: 90_000,
      })
      const activePane = page.locator(ACTIVE)
      await expect(activePane).toHaveAttribute('data-session-id', /^[0-9a-f]{32}$/, {
        timeout: 60_000,
      })
      const shownBefore = await activePane.getAttribute('data-session-id')

      // FROM HERE THE PANE IS NAMED, NEVER `active` (ALX-3882). `.pane.active`
      // follows the tab strip: the moment this tab closes, the class lands on its
      // neighbour and every later read answers about a pane this spec never
      // opened. The id is the same one the pane's observations carry, so the
      // locator, the held observation and the helper all name one subject.
      const paneName = await activePane.getAttribute('data-pane-wire-id')
      expect(paneName, 'the pane under test is not named by its wire id').not.toBeNull()
      sshPaneId = paneName as string
      replacedSession = shownBefore
      const pane = page.locator(`.pane[data-pane-wire-id="${sshPaneId}"]`)
      const head = pane.locator('[data-testid="connection-head"]')
      const editor = pane.locator('.nocx-editor-input')

      if (plainHalf === 'settled') {
        // WAIT FOR THE PLAIN HALF'S OWN WINDOW TO CLOSE, on the frame that says
        // so rather than on the clock that closed it: the transport publishes
        // `session.integrationChanged(status=conventional)` for the session this
        // pane is bound to, and only then is the plain half the bare terminal
        // that every slow host reaches by itself.
        await expect
          .poll(() => settledConventional.has(shownBefore as string), {
            timeout: 60_000,
            message:
              'the plain half was never settled conventional, so the swap never met a bare terminal',
          })
          .toBe(true)
      }

      // ONLY NOW may the candidate prove itself.
      writeFileSync(candidateRelease, '')
      await answerHeld
      expect(adopted, 'the observation announced no adopted session').not.toBeNull()
      expect(adopted).not.toBe(shownBefore)

      // THE HEAD IS THERE, THE BIND IS NOT — the exact moment the shards typed
      // into, held open by the answer this spec has not delivered.
      //
      // AND THE COMPOSER IS NOT ASSERTED READY IN THIS WINDOW (ALX-3941), because
      // in this window the product does not promise it is there at all. The plain
      // half owns an app composer only while its own startup window is open: ten
      // seconds after it opened, nothing has proved its shell, and the transport
      // settles it `conventional` (internal/transport/ws_integration.go,
      // `expireIntegrationStartup`, bound = `lifecycle.HelloTimeout`). A
      // conventional shell is a terminal — keys go to the grid — so
      // terminal-content.ts's ownership projection takes the composer down, and a
      // spec that waits for it here waits out its whole timeout for a state the
      // product never promised to hold.
      //
      // THIS SPEC'S OWN CLOCK IS NOT ITS TO BOUND. The release that lets the
      // candidate prove is gated behind the page reads that name the pane, and on
      // a loaded WebKit shard those cost seconds: run 49088134209 spent 9.50 s in
      // one `getAttribute('data-pane-wire-id')`, so the plain half opened at
      // 09:34:42.236, the bound ran out at 09:34:52.239 (`session integration
      // degraded: no transport proved this session's shell inside the startup
      // bound`, status=conventional) and the candidate was released just after
      // it — with the composer already gone by design. Requiring it here is
      // requiring it to arrive inside a duration, which is the one thing these
      // specs may not do.
      //
      // NOTHING IS LOST BY NOT READING IT: the window is still held and still
      // read — the head already says `integrated:none` while the bind has not
      // moved — and the composer the swap must leave usable is asserted where it
      // is a fact, at the command typed below.
      await expect(head).toHaveAttribute('data-attempt', 'integrated:none')
      await expect(editor).toHaveCount(1)
      expect(await pane.getAttribute('data-session-id')).toBe(shownBefore)

      // Release only after the helper's own poll sees the old bind. A helper
      // that skips the poll returns while the adoption's reply is still held.
      let announceMismatch!: (ids: { actual: string | null; expected: string }) => void
      const mismatch = new Promise<{ actual: string | null; expected: string }>((resolve) => {
        announceMismatch = resolve
      })
      const helper = promptReadyForOpenedShell(
        page,
        (actual, expected) => {
          announceMismatch({ actual, expected })
        },
        sshPaneId,
      )
      const observed = await Promise.race([
        mismatch,
        helper.then(() => {
          throw new Error(
            'the helper returned before observing the old bind while the sessions.live reply was held',
          )
        }),
      ])
      expect(observed).toEqual({ actual: shownBefore, expected: adopted })

      // AND THE SWAP ENDS THE SHELL IT REPLACED WHILE THIS PANE STILL SHOWS IT
      // (ALX-3882). The order publishes the winner and then closes the plain one
      // (`Order.watch`), so the pane is told its own session ended before any
      // client could have bound the winner — the answer above is still held.
      // `close(plain)` on a hosted shell is a round trip to the helper, so the
      // notification is not a moment's slip but an event with a cause: the spec
      // waits for the backend's own `exit` frame for the session it is holding
      // open, never for a duration.
      expect(replacedSession, 'the spec never learned which shell it was holding').toBe(shownBefore)
      await expect
        .poll(() => replacedEnded, {
          timeout: 60_000,
          message: 'the order never ended the shell the pane was bound to',
        })
        .toBe(true)

      // THE REPLACED SHELL'S END IS NOT THE PANE'S END. Its exit is the swap's own
      // bookkeeping and arrives before this pane can have bound the winner, so a
      // pane that closes here closes a tab the person never closed — with the
      // line they typed at it. The pane is still on screen, still bound to that
      // shell, until the adoption completes below.
      await expect(pane, 'the swap closed the pane it was replacing').toHaveCount(1)
      expect(
        await pane.getAttribute('data-session-id'),
        'the replaced shell ended and the pane stopped showing it before the adoption landed',
      ).toBe(shownBefore)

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
      await editor.click()
      await page.keyboard.type(COMMAND)
      await page.keyboard.press('Enter')
      const block = pane.locator('.cmd-block', { hasText: COMMAND })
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
}
