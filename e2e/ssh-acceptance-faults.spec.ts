/**
 * e2e: the shell faults of design §10 — a terminal that takes input while
 * integration is broken, and no block over a domain nobody accepted
 * (Q7, C2, C9, C15; nocx-oalo1.8.5).
 *
 * # What each row proves, and how
 *
 * Each `test` is one line of design §10's "Shell:" fault list. The floor every
 * row asserts is §3's Q7 and §9's C2: whatever integration does, the terminal
 * in front of the person accepts what they type. That floor is a POSITIVE fact
 * recorded by the far side — the bytes its pty accepted, in `cmd/e2e-sshd`'s
 * `-input-log` — never the absence of a block, because an empty screen says
 * nothing about where a keystroke went.
 *
 * The C15 half is the other side of the same sentence: a block is drawn only
 * over a domain that reached `prompt_ready`, so a shell that never had one
 * must show none, and the connection head must never claim blocks it does not
 * have.
 *
 * # Why the far side is the witness
 *
 * `cmd/e2e-sshd -input-log` appends to `<dir>/shell-<n>.bytes` exactly what its
 * pty master accepted, one file per session channel, announcing each as
 * `INPUTLOG=<path> KIND=<shell|exec>`. `kind=shell` is a plain login shell
 * (`exec bash -i`), `kind=exec` a command channel — the integrated attempt's
 * launcher or a panel's exec. Nothing on this side of the socket can say the
 * keystroke ARRIVED at a program.
 *
 * # The rows
 *
 * 1. a hung `.bashrc` — the plain shell takes the line, no block (Q7, C2);
 * 2. a noisy `.bashrc` — the raw lane runs the command, no block (C15);
 * 3. a legacy loader that cannot be retired — the shell still runs (C15);
 * 4. a full disk — the background install fails, the shell runs (Q7, C2);
 * 5. a noexec home — the far side refuses the helper's exec, the shell runs;
 * 6. a slow host — no install at all, the shell runs (C9);
 * 7. design §10's "MaxSessions" line — one slot, so the integrated attempt and
 *    the plain fallback contend for it. The person gets a shell either way: the
 *    plain one when the fallback opens, or `failed(no-channel)` with the
 *    server's refusal and a Reconnect that opens one (nocx-oalo1.8.8).
 *
 * # Nothing is waited out
 *
 * No `waitForTimeout` and no retry-by-time. A wait is on a file the far side
 * wrote (the rc marker, the input log), a product state (the connection head,
 * the integration notice, the live grid), or an output the command produced.
 */
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import {
  appReadyForInput,
  expect,
  promptReady,
  resolveBackend,
  showSidebarView,
  test,
  type Page,
} from './harness'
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
const EDITOR = `${PANE} .nocx-editor-input`
const HEAD = `${PANE} [data-testid="connection-head"]`
const LIVE = `${PANE} .terminal-live-container`
const BLOCKS = `${PANE} .cmd-block`
const QUICK_CONNECT = '.quick-connect__search input'
/** The Operations row a background helper install draws (nocx-oalo1.8.6). */
const INSTALL_SENTENCE = 'Installing the helper on this host'

/** One input log the fixture announced: the file, and the channel KIND that
 *  fills it (`shell` for a plain login shell, `exec` for a pty exec — the
 *  integrated attempt's launcher or a panel's lane). */
interface InputLog {
  readonly file: string
  readonly kind: string
}

/** The fixture's own account of the session channels it started, in arrival
 *  order. A caller polls it: the lines array is live. */
function inputLogs(fixture: SshdFixture): InputLog[] {
  return fixture
    .lines()
    .filter((line) => line.startsWith('INPUTLOG='))
    .map((line) => {
      const rest = line.slice('INPUTLOG='.length)
      const [file, kindField] = rest.split(' ')
      return { file, kind: (kindField ?? '').replace('KIND=', '') }
    })
}

/** The latest input log of one KIND, or undefined while the fixture has not
 *  started such a channel yet. */
function lastLogOf(fixture: SshdFixture, kind: string): InputLog | undefined {
  return inputLogs(fixture)
    .filter((log) => log.kind === kind)
    .at(-1)
}

/** The bytes a log holds, or '' while the fixture has not created it yet. */
function logBytes(file: string): string {
  return existsSync(file) ? readFileSync(file).toString('utf8') : ''
}

interface Stand {
  readonly root: string
  /** The disposable account home the fixture serves. */
  readonly home: string
  /** Where `-input-log` writes, when the row asked for it. */
  readonly logRoot: string
  readonly sshd: SshdFixture
}

/** Start a fixture on its own disposable home, with the row's fault switches. */
async function startStand(args: string[], options: { inputLog?: boolean } = {}): Promise<Stand> {
  const root = mkdtempSync(path.join(tmpdir(), 'nocx-fault-row-'))
  const home = path.join(root, 'home')
  mkdirSync(home, { recursive: true, mode: 0o700 })
  const logRoot = path.join(root, 'input')
  mkdirSync(logRoot, { recursive: true, mode: 0o700 })
  const sshd = await startSshd({
    home,
    cwd: home,
    args: [...(options.inputLog === true ? ['-input-log', logRoot] : []), ...args],
  })
  return { root, home, logRoot, sshd }
}

/**
 * Put the fixture's host key where the backend reads it.
 *
 * REPLACED, never appended: every spawn mints a fresh key, and the stand's home
 * is shared by every spec in the run. `dialPort` is the port the profile will
 * actually reach, which is the relay when a row puts one in front.
 */
function trustHostKey(fixture: SshdFixture, dialPort: number): void {
  const rest = fixture.knownHosts.slice(fixture.knownHosts.indexOf(' ') + 1)
  const sshDir = path.join(readStand().home, '.ssh')
  mkdirSync(sshDir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(sshDir, 'known_hosts'), `[127.0.0.1]:${dialPort} ${rest}\n`)
}

/** Create the saved connection the row opens. */
async function createProfile(
  page: Page,
  options: { name: string; port: number; keyPath: string },
): Promise<string> {
  const endpoint = await resolveBackend(page)
  const created = await rpc<{ id: string }>(page, endpoint, 'profiles.create', {
    type: 'ssh',
    name: options.name,
    options: {
      host: '127.0.0.1',
      port: options.port,
      user: 'e2e',
      keyPath: options.keyPath,
    },
  })
  return created.id
}

/** The live sessions the backend holds, by id. */
async function liveSessions(page: Page): Promise<string[]> {
  const endpoint = await resolveBackend(page)
  const answer = await rpc<{ sessions: { sessionId: string }[] }>(
    page,
    endpoint,
    'sessions.live',
    {},
  )
  return answer.sessions.map((session) => session.sessionId)
}

/**
 * Record the host's integration method the way a person's answer to the
 * connect-time ask does (ADR-727g63tr decision 1), and end the ask: a recorded
 * method means the open never asks.
 */
async function answerHostMethod(
  page: Page,
  fixture: SshdFixture,
  method: 'raw' | 'script' | 'helper',
): Promise<void> {
  const endpoint = await resolveBackend(page)
  await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), method)
}

/** Select the saved connection in Quick Connect to open its pane. */
async function selectSavedProfile(page: Page, name: string): Promise<void> {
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
}

/** Wait for the selected profile to open a live session in the active pane. */
async function openSavedProfile(page: Page, name: string): Promise<string> {
  const before = new Set(await liveSessions(page))
  await selectSavedProfile(page, name)
  await expect
    .poll(
      async () => {
        const fresh = (await liveSessions(page)).filter((id) => !before.has(id))
        if (fresh.length === 0) return ''
        const active = await page
          .locator(PANE)
          .getAttribute('data-session-id')
          .catch(() => null)
        return active !== null && fresh.includes(active) ? active : ''
      },
      { timeout: 120_000, message: 'the saved connection never opened a pane of its own' },
    )
    .not.toBe('')
  return (await page.locator(PANE).getAttribute('data-session-id')) ?? ''
}

/**
 * Record every sentence the active pane's connection head showed, from now on.
 *
 * A single read cannot say "it never claimed blocks": a fault row is about the
 * whole open, including the moment the attempt gives up.
 */
async function recordHeadTexts(page: Page): Promise<void> {
  await page.evaluate(() => {
    const seen: string[] = []
    ;(window as unknown as { __faultHeadTexts: string[] }).__faultHeadTexts = seen
    const record = (): void => {
      const head = document.querySelector<HTMLElement>(
        '.pane.active [data-testid="connection-head"]',
      )
      if (head === null) return
      const text = head.textContent ?? ''
      if (seen[seen.length - 1] !== text) seen.push(text)
    }
    record()
    const observer = new MutationObserver(record)
    observer.observe(document.body, {
      subtree: true,
      childList: true,
      attributes: true,
      characterData: true,
    })
    ;(window as unknown as { __faultHeadObserver: MutationObserver }).__faultHeadObserver = observer
  })
}

async function headTexts(page: Page): Promise<string[]> {
  return page.evaluate(
    () => (window as unknown as { __faultHeadTexts?: string[] }).__faultHeadTexts ?? [],
  )
}

async function stopRecordingHeadTexts(page: Page): Promise<void> {
  await page.evaluate(() => {
    ;(
      window as unknown as { __faultHeadObserver?: MutationObserver }
    ).__faultHeadObserver?.disconnect()
  })
}

/**
 * Record whether the Operations panel ever showed a row for the helper
 * install, over the whole test.
 *
 * "The row never appeared" is a fact about the interval, not about the moment a
 * test happens to look: the panel is mounted for the whole run of a row and
 * every mutation is read, so a row that appeared and left is remembered.
 */
async function openOperationsAndRecord(page: Page): Promise<void> {
  await showSidebarView(page, 'operations')
  await page.evaluate((sentence: string) => {
    const state = { appeared: 0, seen: [] as string[] }
    ;(window as unknown as { __faultOperations: typeof state }).__faultOperations = state
    const record = (): void => {
      for (const row of document.querySelectorAll<HTMLElement>('.ui-operation-row')) {
        const text = row.textContent ?? ''
        if (!text.includes(sentence)) continue
        state.appeared++
        if (state.seen[state.seen.length - 1] !== text) state.seen.push(text)
      }
    }
    record()
    const observer = new MutationObserver(record)
    observer.observe(document.body, { subtree: true, childList: true, characterData: true })
    ;(
      window as unknown as { __faultOperationsObserver: MutationObserver }
    ).__faultOperationsObserver = observer
  }, INSTALL_SENTENCE)
}

interface OperationsRecord {
  /** How many times a row carrying the install sentence was observed. */
  readonly appeared: number
}

async function operationsRecord(page: Page): Promise<OperationsRecord> {
  return page.evaluate(
    () =>
      (window as unknown as { __faultOperations?: OperationsRecord }).__faultOperations ?? {
        appeared: 0,
      },
  )
}

async function stopRecordingOperations(page: Page): Promise<void> {
  await page.evaluate(() => {
    ;(
      window as unknown as { __faultOperationsObserver?: MutationObserver }
    ).__faultOperationsObserver?.disconnect()
  })
}

/**
 * Type one line into the live terminal — the grid a plain shell is shown on —
 * and press Enter.
 *
 * The grid is waited for, not assumed: a session whose integration has not
 * settled keeps its startup composer over the grid for the startup bound, and
 * typing at that moment would be typing into the composer.
 */
async function typeIntoLiveTerminal(page: Page, line: string): Promise<void> {
  await expect(page.locator(LIVE)).toBeVisible({ timeout: 60_000 })
  await page.locator(LIVE).click()
  await page.keyboard.type(line)
  await page.keyboard.press('Enter')
}

/**
 * Show the Operations panel and leave it on screen.
 *
 * `showSidebarView` reads the activity bar's `aria-selected`, and that flag is
 * false while the panel is COLLAPSED — a new tab arrives with its own panel
 * state (`sidebar.tsx`'s showPanel), so the view can be the active one and the
 * panel still be shut. The icon click is the product's own "show this view"
 * (handleViewClick expands a collapsed rail), so the wait is on the panel it
 * produces, and a click is repeated only while the panel is absent.
 */
async function showOperationsPanel(page: Page): Promise<void> {
  const panel = page.getByTestId('operations-panel')
  const button = page.locator('.activity-bar button[data-view="operations"]')
  await expect(button).toBeVisible({ timeout: 15_000 })
  await expect
    .poll(
      async () => {
        if (await panel.isVisible().catch(() => false)) return true
        await button.click().catch(() => {})
        return panel.isVisible().catch(() => false)
      },
      { timeout: 20_000, message: 'the Operations panel never opened' },
    )
    .toBe(true)
}

/**
 * Type one line at the shell the open order gave the person, on the surface
 * that shell has (design §5.2).
 *
 * `data-attempt` is the pane's own statement of which half of the order moved:
 * `plain` means a raw login shell is on screen and its grid owns the keyboard;
 * `integrated` means the composer is that shell's line and a submitted line
 * becomes a block. Choosing by what the product says beats guessing from
 * visibility: a plain shell keeps a startup composer over its live grid for the
 * startup bound, and a line typed into THAT composer is held for a prompt that
 * will never come.
 */
async function typeAtShownShell(page: Page, line: string): Promise<'plain' | 'integrated'> {
  const head = page.locator(HEAD)
  await expect
    .poll(() => head.getAttribute('data-attempt').catch(() => null), {
      timeout: 120_000,
      message: 'the open order never published which shell the pane shows',
    })
    .toMatch(/^(plain|integrated):/)
  const shown = ((await head.getAttribute('data-attempt')) ?? '').split(':')[0]
  if (shown === 'plain') {
    await typeIntoLiveTerminal(page, line)
    return 'plain'
  }
  await promptReady(page)
  const editor = page.locator(EDITOR)
  await editor.click()
  await editor.pressSequentially(line)
  await editor.press('Enter')
  return 'integrated'
}

/** Wait until the far side's pty accepted `line` and its Enter. */
async function expectInputLogged(
  fixture: SshdFixture,
  kind: string,
  line: string,
): Promise<string> {
  let file = ''
  await expect
    .poll(
      () => {
        const log = lastLogOf(fixture, kind)
        if (log === undefined) return ''
        file = log.file
        return logBytes(log.file)
      },
      {
        timeout: 90_000,
        message: `no ${kind} channel took the typed line; the fixture announced ${JSON.stringify(
          inputLogs(fixture),
        )}`,
      },
    )
    .toContain(`${line}\r`)
  return file
}

/** Delete the profile and end the fixture. Never lets a cleanup throw over the
 *  failure that caused it. */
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

/**
 * The far side's COMPLETE helper installs: `deploy`'s `<version>-<goos>-<goarch>-
 * <hash>` directory, its `nocx-helper` binary, and the `.install-complete`
 * marker that makes the directory usable (`install.go`: a directory without
 * the marker is never used). A failed attempt leaves a markerless directory,
 * which is not an install and is not counted here.
 */
function installedHelpers(home: string): string[] {
  const root = path.join(home, '.nocx', 'helper')
  if (!existsSync(root)) return []
  const found: string[] = []
  for (const entry of readdirSync(root, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue
    const dir = path.join(root, entry.name)
    if (
      existsSync(path.join(dir, 'nocx-helper')) &&
      existsSync(path.join(dir, '.install-complete'))
    ) {
      found.push(path.join(dir, 'nocx-helper'))
    }
  }
  return found
}

test.use({ viewport: { width: 1280, height: 800 } })

/**
 * Design §10's Shell row, "hung `.bashrc`", and Q7/C2.
 *
 * The fault: the account's `.bashrc` writes its marker and blocks. bash has
 * not reached the tty, so the terminal echoes what it is given and executes
 * none of it — exactly the state Q7 is stated in. `-bashrc hang` plants the
 * file, and `<home>/.e2e-sshd-bashrc-started` is the far side's own proof bash
 * sourced it.
 *
 * The script method makes this the OPEN ORDER's fault too (§5.2): the
 * launcher's rcfile sources the user's `.bashrc` first, so channel 1 hangs as
 * well; the pause expires and the plain shell is shown. The fixture records
 * both channels — `KIND=exec` for the launcher, `KIND=shell` for the plain
 * login shell — and the typed bytes must appear in the `shell` one. That is
 * the positive fact this row is built on; "no block appeared" would be
 * satisfiable by an empty pane.
 */
test('a hung .bashrc leaves a terminal that takes input and paints no block (Q7, C2)', async ({
  page,
}) => {
  test.setTimeout(180_000)
  const name = `e2e-fault-hang-${Date.now()}`
  let stand: Stand | null = null
  let profileId: string | null = null
  try {
    stand = await startStand(['-bashrc', 'hang'], { inputLog: true })
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'script')
    await openSavedProfile(page, name)

    const marker = path.join(stand.home, '.e2e-sshd-bashrc-started')
    await expect
      .poll(() => (existsSync(marker) ? readFileSync(marker, 'utf8') : ''), {
        timeout: 60_000,
        message: 'bash never sourced the planted .bashrc',
      })
      .toContain('started')

    // The plain shell the open order shows when channel 1 has not proved
    // itself inside the pause. Its KIND is the fixture's own statement of which
    // channel took the person's input below.
    await expect
      .poll(() => inputLogs(stand!.sshd).filter((log) => log.kind === 'shell').length, {
        timeout: 90_000,
        message: `the open order never showed a plain shell; channels: ${JSON.stringify(
          inputLogs(stand!.sshd),
        )}`,
      })
      .toBeGreaterThan(0)

    const typed = 'echo "NOCX""-HANG-$((6*7))"'
    await typeIntoLiveTerminal(page, typed)
    await expectInputLogged(stand.sshd, 'shell', typed)
    // The tty echoed the typed line — the terminal accepted the keystrokes.
    await expect(page.locator(PANE)).toContainText('NOCX""-HANG', { timeout: 30_000 })
    // And NOTHING ran: the command's own marker is the concatenated string,
    // which neither the composer nor the tty's echo contains.
    await expect(page.locator(PANE)).not.toContainText('NOCX-HANG-42')

    // No block over a domain nobody accepted, and no head sentence claiming
    // one (§5.2: "attempt fails → raw stays").
    await expect(page.locator(BLOCKS)).toHaveCount(0)
    expect(await headTexts(page)).not.toContain('Blocks are ready')
  } finally {
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand)
  }
})

/**
 * Design §10's Shell row, "noisy `.bashrc`", and C15.
 *
 * The fault: the account's rc announces itself at startup and then returns, so
 * the shell works while nothing it printed is an accepted domain. A block is
 * drawn only over a domain that reached `prompt_ready`, so none may be painted
 * over this shell's output — startup chatter is the account's own text, not an
 * accept.
 *
 * The lane is stated by the fixture: the method is `raw`, which is the host
 * answer "nothing is added to the far side", and the fixture announces exactly
 * one channel, `KIND=shell`. Measured on this tree, the same rc under `script`
 * does integrate (the launcher sources it and then installs its hooks; a
 * `prompt_ready` arrives in about 200 ms), and a block there is the accepted
 * domain's legitimate answer — so C15's "no block without a domain" is stated
 * in the lane that has no domain at all, and the KIND record names it.
 */
test('a noisy .bashrc is not an accepted domain, so no block is painted (C15)', async ({
  page,
}) => {
  test.setTimeout(180_000)
  const name = `e2e-fault-noisy-${Date.now()}`
  let stand: Stand | null = null
  let profileId: string | null = null
  try {
    stand = await startStand(['-bashrc', 'noisy'], { inputLog: true })
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'raw')
    await openSavedProfile(page, name)

    const marker = path.join(stand.home, '.e2e-sshd-bashrc-started')
    await expect
      .poll(() => (existsSync(marker) ? readFileSync(marker, 'utf8') : ''), { timeout: 60_000 })
      .toContain('started')

    const typed = 'echo "NOCX""-NOISY-$((6*7))"'
    await typeIntoLiveTerminal(page, typed)
    await expectInputLogged(stand.sshd, 'shell', typed)
    // The command RAN: its output is the concatenated marker, which the tty's
    // echo of the typed line cannot contain.
    await expect(page.locator(PANE)).toContainText('NOCX-NOISY-42', { timeout: 60_000 })

    await expect(page.locator(BLOCKS)).toHaveCount(0)
    expect(await headTexts(page)).not.toContain('Blocks are ready')
  } finally {
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand)
  }
})

/**
 * Design §10's Shell row, "an installer-era loader that is not retired"
 * (`-legacy-integration`), and C15's floor.
 *
 * WHAT IS STAGED, AND WHAT IS NOT. `-legacy-integration` plants generation 43's
 * loader and its rc gates through the production installer, and the loader's
 * accept uses the retired bearer rule. The retirement of that loader is a
 * bundle publish — SFTP writes, never an exec — so `-install-fault noexec` does
 * NOT prevent it (measured: the file becomes the neutralised stub and the open
 * integrates, so this row's state cannot be staged by noexec; the finding is in
 * the task's report). `-install-fault disk-full` is the fixture's write
 * failure, and it does: the publish is refused, the file is left as generation
 * 43, the bootstrap stops before the shell's rc runs, and the open order shows
 * the plain shell at the pause.
 *
 * So this row proves the FALLBACK half of C15 for a host whose legacy loader
 * was not retired: the person's shell takes input, and no block is painted
 * over a domain nobody accepted. The HELLO-then-refused-acceptance half is not
 * observable in that state — the failed publish stops the bootstrap before the
 * rc that would emit it — and that is stated rather than papered over.
 */
test('an unretired legacy loader leaves a fallback that takes input (C15)', async ({ page }) => {
  test.setTimeout(180_000)
  const name = `e2e-fault-legacy-${Date.now()}`
  let stand: Stand | null = null
  let profileId: string | null = null
  try {
    stand = await startStand(['-legacy-integration', '-install-fault', 'disk-full'], {
      inputLog: true,
    })
    // The fixture's own guard that the generation it claims is the one planted.
    expect(stand.sshd.lines()).toContain('LEGACY_INTEGRATION=43')
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'script')
    await openSavedProfile(page, name)

    await expect
      .poll(() => inputLogs(stand!.sshd).filter((log) => log.kind === 'shell').length, {
        timeout: 90_000,
        message: `no plain shell was shown; channels: ${JSON.stringify(inputLogs(stand!.sshd))}`,
      })
      .toBeGreaterThan(0)

    const typed = 'echo "NOCX""-LEGACY-$((6*7))"'
    expect(await typeAtShownShell(page, typed)).toBe('plain')
    await expectInputLogged(stand.sshd, 'shell', typed)
    await expect(page.locator(PANE)).toContainText('NOCX-LEGACY-42', { timeout: 60_000 })

    // THE RETIREMENT DID NOT HAPPEN, from the file the rc gate sources — the
    // difference from e2e/ssh-legacy-integration.spec.ts, where the same open
    // leaves a neutralised stub behind.
    const legacyFile = path.join(stand.home, '.nocx', 'shell-integration.bash')
    expect(existsSync(legacyFile)).toBe(true)
    const legacy = readFileSync(legacyFile, 'utf8')
    expect(legacy).toContain('__nocx_script_version=43')
    expect(legacy).not.toContain('neutralised by generation')

    await expect(page.locator(BLOCKS)).toHaveCount(0)
    expect(await headTexts(page)).not.toContain('Blocks are ready')
  } finally {
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand)
  }
})

/**
 * A host whose installer-era loader cannot be retired (`-legacy-integration`
 * plus `-install-fault refuse-retire`), and what the product does with it.
 *
 * WHAT THE FIXTURE STAGES, and the far side proves: the publishing open TRIES to
 * neutralise the old loader and the write/rename of `<home>/.nocx/
 * shell-integration.*` is refused as a read-only path — `INSTALLFAULTREFUSED`
 * counts up — so the file the rc gate sources is still generation 43 after the
 * open. That is the difference from `e2e/ssh-legacy-integration.spec.ts`, where
 * the same open leaves a neutralised stub behind.
 *
 * WHAT THE PRODUCT DOES WITH IT, measured: the shell integrates through the
 * launcher's OWN hooks anyway (the rcfile sources `.bashrc` with
 * `__nocx_loaded=launcher` set, and the old loader returns at its first guard —
 * it opens no lifecycle channel and sends no HELLO), so the person's command
 * runs and its block is the accepted domain's. There is no fallback and no
 * HELLO in this state, which is why this row does NOT claim C15's
 * "HELLO-then-refused leaves the plain shell": the report records that the
 * product cannot produce that state behind the launcher guard, and the row
 * asserts the state it does produce, with the far side's refusal as the
 * premise and the command's own output as the positive fact.
 */
test('a legacy loader that cannot be retired still leaves a shell that runs (C15)', async ({
  page,
}) => {
  test.setTimeout(180_000)
  const name = `e2e-fault-retire-${Date.now()}`
  let stand: Stand | null = null
  let profileId: string | null = null
  try {
    stand = await startStand(['-legacy-integration', '-install-fault', 'refuse-retire'], {
      inputLog: true,
    })
    // The fixture's own guards that the state it claims is the state it made.
    expect(stand.sshd.lines()).toContain('LEGACY_INTEGRATION=43')
    expect(stand.sshd.lines()).toContain('INSTALLFAULT=refuse-retire')
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'script')
    await openSavedProfile(page, name)

    // THE RETIREMENT WAS ATTEMPTED AND REFUSED, in the far side's own record.
    await expect
      .poll(
        () => stand!.sshd.lines().filter((line) => line.startsWith('INSTALLFAULTREFUSED=')).length,
        { timeout: 60_000, message: 'the open never tried to retire the legacy loader' },
      )
      .toBeGreaterThan(0)

    // THE SHELL THE PERSON HAS RUNS THEIR LINE, and the lane is the integrated
    // one the launcher's hooks proved — asserted as exactly that.
    const typed = 'echo "NOCX""-RETIRE-$((6*7))"'
    expect(await typeAtShownShell(page, typed)).toBe('integrated')
    await expect(page.locator(PANE)).toContainText('NOCX-RETIRE-42', { timeout: 60_000 })
    const block = page.locator(BLOCKS).first()
    await expect(block).toHaveAttribute('data-outcome', 'success', { timeout: 30_000 })
    await expect(block.locator(':scope > .cmd-output')).toContainText('NOCX-RETIRE-42')
    // One block, and it is the command's: nothing was painted by the refused
    // retirement or by the old loader.
    await expect(page.locator(BLOCKS)).toHaveCount(1)
    expect(await headTexts(page)).not.toContain('Blocks are ready')

    // THE LOADER IS STILL GENERATION 43 — not retired, not neutralised.
    const legacyFile = path.join(stand.home, '.nocx', 'shell-integration.bash')
    expect(existsSync(legacyFile)).toBe(true)
    const legacy = readFileSync(legacyFile, 'utf8')
    expect(legacy).toContain('__nocx_script_version=43')
    expect(legacy).not.toContain('neutralised by generation')
  } finally {
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand)
  }
})

/**
 * Design §10's Shell row, "full disk", and Q7/C2 with C9's neighbourhood: the
 * account's own install cannot happen while its shell still can.
 *
 * `-install-fault disk-full` answers every SFTP write as ENOSPC, between the
 * paced channel and the server. The helper install's bundle never lands, and
 * the shell bundle publish fails with it — so channel 1 never proves itself
 * and the open order shows the plain shell at the pause (the fixture records
 * `KIND=exec` then `KIND=shell`). The head's own sentence names the install's
 * outcome, which is the positive fact that the attempt ran and failed; the
 * person's terminal is unaffected, and the Operations row the install draws is
 * gone, with no finished entry left in its place.
 */
test('a full disk fails the install in the background and leaves the shell working (Q7, C2)', async ({
  page,
}) => {
  test.setTimeout(180_000)
  const name = `e2e-fault-diskfull-${Date.now()}`
  let stand: Stand | null = null
  let profileId: string | null = null
  try {
    stand = await startStand(['-install-fault', 'disk-full'], { inputLog: true })
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    await openOperationsAndRecord(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'helper')
    await openSavedProfile(page, name)

    // The plain lane the failed publish leaves behind.
    await expect
      .poll(() => inputLogs(stand!.sshd).filter((log) => log.kind === 'shell').length, {
        timeout: 90_000,
        message: `no plain shell was shown; channels: ${JSON.stringify(inputLogs(stand!.sshd))}`,
      })
      .toBeGreaterThan(0)
    // The install was ATTEMPTED and failed, in the product's own words.
    await expect(page.locator(HEAD)).toContainText(
      'The nocx helper could not be installed on this host',
      { timeout: 60_000 },
    )

    const typed = 'echo "NOCX""-DISK-$((6*7))"'
    await typeIntoLiveTerminal(page, typed)
    await expectInputLogged(stand.sshd, 'shell', typed)
    await expect(page.locator(PANE)).toContainText('NOCX-DISK-42', { timeout: 60_000 })

    await expect(page.locator(BLOCKS)).toHaveCount(0)
    expect(await headTexts(page)).not.toContain('Blocks are ready')
    // The row the install drew is gone, and it left no finished record.
    await showOperationsPanel(page)
    await expect(
      page.locator('.ui-operation-row').filter({ hasText: INSTALL_SENTENCE }),
    ).toHaveCount(0)
    await expect(page.getByTestId('operations-panel')).toContainText('Nothing is running')
    await stopRecordingOperations(page)
    // Evidence for the report: whether the row was ever observable at this
    // speed. The assertion above is the row's own claim, not this count.
    console.log('DISKFULL install row observations', JSON.stringify(await operationsRecord(page)))
  } finally {
    await stopRecordingOperations(page).catch(() => {})
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand)
  }
})

/**
 * Design §10's Shell row, "noexec", and Q7/C2 — with the far side's refusal as
 * the signal.
 *
 * `-install-fault noexec` refuses to execute anything under `<home>/.nocx`, as
 * a noexec mount does, and answers `INSTALLFAULTEXEC=<path>`: the install's
 * verification exec of the helper binary is refused, so the helper never
 * becomes runnable here. The script integration is unaffected — it is sourced,
 * not executed — so the lane is the integrated one (`KIND=exec`) and the
 * person's command runs.
 *
 * A block is the accepted domain's own answer in that lane (C15 asks for
 * blocks only after an accepted domain, and this one reached `prompt_ready`),
 * so the row asserts the install's failure paints nothing and leaves nothing:
 * no block before anything is typed, no Operations row, no finished record.
 *
 * The head's sentence is NOT asserted, deliberately: which step of the install
 * fails first decides the words (the verification exec answers "refused to
 * run the nocx helper"; a copy that times out under a loaded box answers "could
 * not be installed"), and the row's fact is the far side's `INSTALLFAULTEXEC`
 * plus the axis reading `unavailable`. Measured both ways on this box.
 */
test('a noexec home refuses the helper at exec and leaves the shell working (Q7, C2)', async ({
  page,
}) => {
  test.setTimeout(180_000)
  const name = `e2e-fault-noexec-${Date.now()}`
  let stand: Stand | null = null
  let profileId: string | null = null
  try {
    stand = await startStand(['-install-fault', 'noexec'], { inputLog: true })
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    await openOperationsAndRecord(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'helper')
    await openSavedProfile(page, name)

    // THE FAR SIDE'S OWN REFUSAL, not silence: the fixture names the program
    // the mount would not execute. A run where the flag did not take would
    // never print it, and this assertion is what fails then.
    await expect
      .poll(() => stand!.sshd.lines().filter((line) => line.startsWith('INSTALLFAULTEXEC=')), {
        timeout: 90_000,
        message: `the fixture never refused the helper's exec; lines: ${JSON.stringify(
          stand!.sshd.lines(),
        )}`,
      })
      .not.toHaveLength(0)
    // AND THE HEAD SAYS THE HELPER IS NOT SERVING — the axis, not a sentence:
    // which STEP of the install failed first decides the sentence ("refused to
    // run" for the verification exec, "could not be installed" when the copy
    // timed out under load), and the far side's refusal above is the fact this
    // row is about. `unavailable` is the product's own statement that no helper
    // serves this host, whatever the step.
    await expect(page.locator(HEAD)).toHaveAttribute('data-helper', 'unavailable', {
      timeout: 60_000,
    })
    // Nothing was painted by the failed install.
    await expect(page.locator(BLOCKS)).toHaveCount(0)

    // The shell the person has still runs their command, on the surface the
    // open order says it shows.
    const typed = 'echo "NOCX""-NOEXEC-$((6*7))"'
    expect(await typeAtShownShell(page, typed)).toBe('integrated')
    await expect(page.locator(PANE)).toContainText('NOCX-NOEXEC-42', { timeout: 60_000 })
    await expect(page.locator(BLOCKS).first()).toBeVisible({ timeout: 60_000 })

    await showOperationsPanel(page)
    await expect(
      page.locator('.ui-operation-row').filter({ hasText: INSTALL_SENTENCE }),
    ).toHaveCount(0)
    await expect(page.getByTestId('operations-panel')).toContainText('Nothing is running')
  } finally {
    await stopRecordingOperations(page).catch(() => {})
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand)
  }
})

/**
 * C9 — no helper install while `quality.slow`, and none on the way to a shell.
 *
 * `startFaultProxy(...).slow(600)` puts 600 ms of latency on every chunk in
 * both directions BEFORE the open, which is `quality.slow` (≥500 ms,
 * `internal/hostconn/quality.go`). The host's method is `helper`, so consent is
 * granted and the background install would run on a fast link; at slow quality
 * it must not, and the far side's own home must hold no installed binary when
 * the test ends. The shell still opens and still takes input, because the open
 * path never carries an install.
 */
test('a slow host opens a shell that takes input and installs no helper (C9)', async ({ page }) => {
  test.setTimeout(180_000)
  const name = `e2e-fault-slow-${Date.now()}`
  let stand: Stand | null = null
  let proxy: FaultProxy | null = null
  let profileId: string | null = null
  try {
    stand = await startStand([], { inputLog: true })
    proxy = await startFaultProxy(stand.sshd.host, stand.sshd.port)
    // BEFORE the open: the decision reads quality while the attempt runs.
    proxy.slow(600)
    trustHostKey(stand.sshd, proxy.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    await openOperationsAndRecord(page)
    profileId = await createProfile(page, {
      name,
      port: proxy.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'helper')
    const openedAt = Date.now()
    await openSavedProfile(page, name)

    // Whatever half of the open order the slow link leaves, the person's
    // terminal takes input on the surface that shell has.
    const typed = 'echo "NOCX""-SLOW-$((6*7))"'
    const lane = await typeAtShownShell(page, typed)
    // The far side's own account, on whichever lane it serves.
    await expect
      .poll(
        () =>
          inputLogs(stand!.sshd)
            .map((log) => logBytes(log.file))
            .find((b) => b.includes(typed)) ?? '',
        {
          timeout: 90_000,
          message: `no channel took the line; ${JSON.stringify(inputLogs(stand!.sshd))}`,
        },
      )
      .toContain(`${typed}\r`)
    await expect(page.locator(PANE)).toContainText('NOCX-SLOW-42', { timeout: 60_000 })
    console.log(
      'SLOW open ms',
      Date.now() - openedAt,
      'lane',
      lane,
      'channels',
      JSON.stringify(inputLogs(stand.sshd)),
    )

    // NO INSTALL, on three independent witnesses:
    //   - no Operations row for it was drawn at any moment of the test;
    //   - nothing complete is installed under the account's home;
    //   - the head never carried an install OUTCOME, which only an attempt
    //     produces.
    await stopRecordingOperations(page)
    expect((await operationsRecord(page)).appeared).toBe(0)
    await expect(
      page.locator('.ui-operation-row').filter({ hasText: INSTALL_SENTENCE }),
    ).toHaveCount(0)
    expect(installedHelpers(stand.home)).toEqual([])
    // An OUTCOME, not the axis's "Preparing the nocx helper" (that is the
    // decision being made, and a slow link may take a while to decide).
    const installOutcomes = (await headTexts(page)).filter(
      (text) =>
        text.includes('could not be installed on this host') ||
        text.includes('refused to run the nocx helper'),
    )
    expect(installOutcomes).toEqual([])
  } finally {
    await stopRecordingOperations(page).catch(() => {})
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand, proxy)
  }
})

/**
 * Design §5.2's "Second channel refused (MaxSessions)", with Q7/C2 and C15.
 *
 * `-max-sessions 1` gives the nocx connection one session channel at a time and
 * the host's method is `helper`, so channel 1 and the plain fallback contend for
 * the same slot. `-bashrc hang` keeps the plain shell from ever finishing
 * starting (the integrated attempt's own rcfile does not read `.bashrc`, so a
 * shell that does start is the launcher's), and `-install-fault noexec` keeps
 * the far helper from being runnable here.
 *
 * THE ROW'S FLOOR IS DESIGN §5.2's SENTENCE, NOT ONE ENDING. Losing the slot
 * race leaves the person one of two states, and both are the design's:
 *
 *  - a PLAIN shell (`data-attempt` reads `plain:*`) that takes the typed line,
 *    with the far side's `KIND=shell` channel holding those bytes; or
 *  - `failed(no-channel)` — both asks refused in the same instant — which says
 *    the server's own refusal on the head and offers Reconnect, and the press
 *    opens a shell the person can type into.
 *
 * WHICH ENDING THE SERVER CHOSE IS THE SERVER'S, and the row reads it from the
 * pane's own statement rather than asserting one. A run that reached neither is
 * a bare error with nothing to press, which is the defect this row exists to
 * keep out (nocx-oalo1.8.8): a failed first open used to arrive as an RPC
 * `-32603` and leave the head counting "Connecting".
 */
test('MaxSessions leaves a shell the person can use, or a no-channel offer whose Reconnect opens one (C2, C15)', async ({
  page,
}) => {
  test.setTimeout(240_000)
  const name = `e2e-fault-maxsessions-${Date.now()}`
  let stand: Stand | null = null
  let profileId: string | null = null
  try {
    stand = await startStand(
      ['-max-sessions', '1', '-install-fault', 'noexec', '-bashrc', 'hang'],
      { inputLog: true },
    )
    expect(stand.sshd.lines()).toContain('INSTALLFAULT=noexec')
    expect(stand.sshd.lines().some((line) => line.startsWith('BASHRC='))).toBe(true)
    trustHostKey(stand.sshd, stand.sshd.port)
    await page.goto('/')
    await appReadyForInput(page)
    await recordHeadTexts(page)
    profileId = await createProfile(page, {
      name,
      port: stand.sshd.port,
      keyPath: stand.sshd.userKey,
    })
    await answerHostMethod(page, stand.sshd, 'helper')
    const starter = await page.locator(PANE).getAttribute('id')
    const before = new Set(await liveSessions(page))
    await selectSavedProfile(page, name)

    const pane = page.locator(`${PANE}:not([id="${starter}"])`)
    const head = pane.getByTestId('connection-head')
    const plain = pane.filter({
      has: page.locator('[data-testid="connection-head"][data-attempt^="plain:"]'),
    })
    const failed = head.and(page.locator('[data-state="failed"]')).filter({ hasText: 'no-channel' })
    const readyReconnect = failed
      .getByRole('button', { name: 'Reconnect' })
      .and(page.locator('button:enabled'))

    type Ending = 'plain' | 'pending' | { refusedGeneration: string }
    const waitForEnding = async (message: string, previousGeneration?: string): Promise<Ending> => {
      let outcome: Ending = 'pending'
      await expect
        .poll(
          async () => {
            const sid = await plain.evaluateAll(([pane]) => pane?.getAttribute('data-session-id'))
            if (sid && !before.has(sid) && (await liveSessions(page)).includes(sid)) {
              outcome = 'plain'
            } else {
              // Other connection events can repeat a refusal. A new
              // refusal has a different open generation.
              const generation = await readyReconnect.evaluateAll(([button]) =>
                button
                  ?.closest('[data-connection-generation]')
                  ?.getAttribute('data-connection-generation'),
              )
              outcome =
                generation && generation !== previousGeneration
                  ? { refusedGeneration: generation }
                  : 'pending'
            }
            return outcome
          },
          { timeout: 180_000, message },
        )
        .not.toBe('pending')
      await expect(pane.locator('[data-testid="pane-start-error"]')).toHaveCount(0)
      return outcome
    }

    let outcome = await waitForEnding('the saved connection never reached a shell or Reconnect')
    // One press starts one attempt. If that attempt is refused, the new
    // offer lets the person press again.
    for (let press = 0; press < 2 && typeof outcome === 'object'; press++) {
      await readyReconnect.click()
      outcome = await waitForEnding(
        'Reconnect never reached a shell or a fresh refusal',
        outcome.refusedGeneration,
      )
    }
    expect(outcome).toBe('plain')

    // THE PERSON'S SHELL TAKES THE LINE. `$((6*7))` rather than a literal: the
    // echo of the typed line carries the formula, so the answer can only appear
    // if a shell executed it.
    const typed = 'echo "NOCX""-MAXSESS-$((6*7))"'
    const shown = await typeAtShownShell(page, typed)
    // THE SHOWN SID IS A LIVE SESSION, whether it won as plain or came back
    // through the no-channel offer's Reconnect. A hidden candidate must never
    // be what "pane never opened" waited on (ALX-2174).
    const shownSID = await page.locator(PANE).getAttribute('data-session-id')
    expect(shownSID).not.toBeNull()
    expect(await liveSessions(page)).toContain(shownSID)
    await expectInputLogged(stand.sshd, shown === 'plain' ? 'shell' : 'exec', typed)
    if (shown === 'plain') {
      // The hung rc keeps bash inside itself: the line is echoed and never
      // executed, which is the state Q7 is stated in.
      await expect(page.locator(PANE)).toContainText('NOCX""-MAXSESS')
      await expect(page.locator(PANE)).not.toContainText('NOCX-MAXSESS-42')
      await expect(page.locator(BLOCKS)).toHaveCount(0)
      expect(await headTexts(page)).not.toContain('Blocks are ready')
    } else {
      // The integrated shell's rcfile does not read `.bashrc`, so it runs.
      const block = page.locator(BLOCKS, { hasText: 'NOCX-MAXSESS-42' }).first()
      await expect(block).toHaveAttribute('data-outcome', 'success', { timeout: 60_000 })
      await expect(block.locator(':scope > .cmd-output')).toContainText('NOCX-MAXSESS-42')
    }
  } finally {
    await stopRecordingHeadTexts(page).catch(() => {})
    await closeRow(page, profileId, stand)
  }
})
