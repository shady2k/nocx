/**
 * A COMMAND'S HEADER AND ITS OUTPUT START ON ONE COLUMN (nocx-4y82c.1.13).
 *
 * The owner, on nightly v0.8.1-nightly.202611091128 (main 313866933, after
 * PR #752): a running local command showed its output on the transcript's left
 * gutter while the running header's chevron and command started about one cell
 * further right. "The output now looks right; the command is what moved."
 *
 * WHICH EDGE IS THE RULE, decided from the frozen card and ADR-92zzg2y2: the
 * column's left edge is `--pane-inline-padding` from the pane, and the frozen
 * card puts two things on it — the header's chevron and the body's first output
 * column. The command TEXT begins one chevron-and-gap after that edge, in the
 * frozen card and in the running one alike; it is not itself the column.
 * ADR-92zzg2y2 decision 1 says the running body and the frozen body both wear
 * `--pane-inline-padding`, so the rule asserted here is: chevron == output's
 * first column == the gutter, for a running block and for the frozen card, and
 * the header keeps that x when the command ends.
 *
 * THE COMPOSER IS NOT ON THIS COLUMN, and it is not supposed to be: the
 * composer is an inset card on its own fixed numbers (ADR-my0wd0za, which
 * supersedes the one line of ADR-92zzg2y2 that put it here).
 *
 * WHY THE RUNNING HEADER WAS ONE GUTTER RIGHT: PR #752 stopped the running
 * block from cancelling the stack's row gutter (`nocx-9bpeq.8` — every row of
 * `.scrollback-inner` wears `--pane-inline-padding`), which is what fixed the
 * output. The running header had kept an inline padding of its own from
 * ADR-3kqrem7v, when the running block paid no gutter at all, so it paid the
 * gutter twice: 48px against the output's 24px. Nothing in the frozen card
 * pays it twice.
 *
 * THE SECOND SEAT IS A COMMAND NESTED IN A TURN (PR #781 review, P2). An
 * assistant's `run` call opens an ordinary command block inside the turn's
 * `.cmd-children`, and while it runs the controller widens that block to the
 * pane (`_sizeRunningSeat`, ADR-3kqrem7v: placement only, never the desired
 * PTY size) so the live grid is drawn at the pane's column width. The widening
 * cancels the turn's insets, so that seat pays the transcript's gutter itself:
 * its content box is the column the grid is fitted into — the same box a
 * top-level running command has — and its header's chevron is on the same edge
 * as its own output. Its frozen card keeps the turn's indent (the turn indents
 * its children, ADR-3kqrem7v's accepted consequence), and the header is on its
 * output's edge there too.
 *
 * The scenario is a command that prints two marked rows and then waits, so the
 * same rows are measurable while the block runs (in the live region) and after
 * it freezes (in the block's own body). Ctrl+C is the end of the command, and
 * every wait is on a row the command printed — never on a duration.
 */
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import type { Page } from '@playwright/test'
import {
  test,
  standalone,
  expect,
  promptReady,
  clickIntoEditor,
  resolveBackend,
  answerPermission,
  appReadyForInput,
  ensureAssistantVault,
  bindEndpoint,
  settingsReady,
  VaultBackend,
} from './harness'
import { hostKeyFingerprint, recordHostMethod, startSshd, stopSshd, rpc } from './sshd-fixture'
import { readStand } from './stand'
import { FakeOpenAI } from './fake-openai'
import { configurePiHome } from './pi-home'

/** The two rows the measurement is taken from, and a wait long enough to look
 *  at them before Ctrl+C ends the command. */
const COMMAND = "printf 'COL-A\\nCOL-B\\n'; sleep 300"
const FIRST_ROW = 'COL-A'

/** The ledger's inset, as the stylesheet names it; the column's own left edge. */
const GUTTER_TOKEN = '--pane-inline-padding'
/** Sub-pixel layout: a fractional x is still one column. */
const TOLERANCE = 1

interface Columns {
  /** The header's chevron box: the first glyph of the header's row. */
  chevron: number
  /** The command text, one chevron and one gap after the chevron. */
  command: number
  /** The first output column of the row the command printed. */
  output: number
  /** The pane's own left edge, for the rule's absolute statement. */
  paneLeft: number
  /** `--pane-inline-padding` as the stylesheet computes it here. */
  gutter: number
  /** The row the output column was read from, so a failure names it. */
  rowText: string
}

/**
 * Read one block's three columns. `running` selects the running block, the
 * other reads the frozen card that replaced it; both are read in the SAME
 * viewport, so a difference is the product's and not the pane's.
 */
async function columns(page: Page, running: boolean): Promise<Columns | null> {
  return page.evaluate(
    ({ runningNow, firstRow, gutterToken }) => {
      const pane = document.querySelector<HTMLElement>('.pane.active')
      if (!pane) return null
      const block = runningNow
        ? pane.querySelector<HTMLElement>('.cmd-block.cmd-block-running')
        : ([...pane.querySelectorAll<HTMLElement>('.scrollback-inner > .cmd-block')].find(
            (candidate) => !candidate.classList.contains('cmd-block-running'),
          ) ?? null)
      if (!block) return null
      const header = block.querySelector<HTMLElement>(':scope > .cmd-header')
      const chevron = header?.querySelector<HTMLElement>('.cmd-header-sigil') ?? null
      const text = header?.querySelector<HTMLElement>('.cmd-header-text') ?? null
      const rows = [...block.querySelectorAll<HTMLElement>('.term-grid-row')]
      const row =
        rows.find((candidate) => (candidate.textContent ?? '').trim() === firstRow) ?? null
      if (!chevron || !text || !row) return null
      const r2 = (value: number): number => Math.round(value * 100) / 100
      const gutter = parseFloat(
        getComputedStyle(pane.querySelector<HTMLElement>('.scrollback-area')!).getPropertyValue(
          gutterToken,
        ),
      )
      return {
        chevron: r2(chevron.getBoundingClientRect().left),
        command: r2(text.getBoundingClientRect().left),
        output: r2(row.getBoundingClientRect().left),
        paneLeft: r2(pane.getBoundingClientRect().left),
        gutter: r2(gutter),
        rowText: (row.textContent ?? '').trim(),
      }
    },
    { runningNow: running, firstRow: FIRST_ROW, gutterToken: GUTTER_TOKEN },
  )
}

/** Wait until the running block has painted the command's first row. */
async function runningReady(page: Page): Promise<void> {
  await expect
    .poll(async () => (await columns(page, true))?.rowText ?? '', { timeout: 30_000 })
    .toBe(FIRST_ROW)
}

/** Wait until the frozen card has painted the same row. */
async function frozenReady(page: Page): Promise<void> {
  await expect
    .poll(async () => (await columns(page, false))?.rowText ?? '', { timeout: 30_000 })
    .toBe(FIRST_ROW)
}

/**
 * The whole claim, for one session: the running header sits on the column, the
 * frozen card sits on it, and the header does not move when the command ends.
 */
async function expectOneColumn(page: Page, where: string): Promise<void> {
  await clickIntoEditor(page)
  await page.keyboard.type(COMMAND)
  await page.keyboard.press('Enter')
  await runningReady(page)
  const running = await columns(page, true)
  expect(
    running,
    `${where}: the running block has a header and the command's first row`,
  ).not.toBeNull()

  // THE COMMAND IS OVER: the block freezes with the rows it printed.
  await page.keyboard.press('Control+C')
  await promptReady(page)
  await frozenReady(page)
  const frozen = await columns(page, false)
  expect(frozen, `${where}: the frozen card has the same header and row`).not.toBeNull()

  const said = `${where}: running ${JSON.stringify(running)}, frozen ${JSON.stringify(frozen)}`

  // THE RULE, FROM THE FROZEN CARD: the chevron and the output's first column
  // sit on the transcript's gutter, and they sit on the SAME edge.
  expect(
    Math.abs(frozen!.chevron - (frozen!.paneLeft + frozen!.gutter)),
    `${said} -- the frozen chevron is on the gutter`,
  ).toBeLessThanOrEqual(TOLERANCE)
  expect(
    Math.abs(frozen!.chevron - frozen!.output),
    `${said} -- the frozen card puts its chevron and its output on one column`,
  ).toBeLessThanOrEqual(TOLERANCE)
  // The command text follows the chevron, in the frozen card and in the
  // running one: the column is the chevron's edge, not the text's.
  const frozenAdvance = frozen!.command - frozen!.chevron
  expect(frozenAdvance, `${said} -- the frozen command text follows its chevron`).toBeGreaterThan(0)

  // THE RUNNING BLOCK IS THE SAME COLUMN, and its command text begins at the
  // same offset from it.
  expect(
    Math.abs(running!.chevron - running!.output),
    `${said} -- a running block's chevron and its output are on one column`,
  ).toBeLessThanOrEqual(TOLERANCE)
  expect(
    Math.abs(running!.chevron - (running!.paneLeft + running!.gutter)),
    `${said} -- the running chevron is on the gutter`,
  ).toBeLessThanOrEqual(TOLERANCE)
  expect(
    Math.abs(running!.command - running!.chevron - frozenAdvance),
    `${said} -- the running command text follows its chevron exactly as the frozen one does`,
  ).toBeLessThanOrEqual(TOLERANCE)

  // NOTHING MOVES WHEN THE COMMAND ENDS: the same header, on the same x, over
  // the same first column.
  expect(
    Math.abs(running!.chevron - frozen!.chevron),
    `${said} -- the header does not move when the block freezes`,
  ).toBeLessThanOrEqual(TOLERANCE)
  expect(
    Math.abs(running!.command - frozen!.command),
    `${said} -- the command text does not move when the block freezes`,
  ).toBeLessThanOrEqual(TOLERANCE)
  expect(
    Math.abs(running!.output - frozen!.output),
    `${said} -- the output's first column does not move when the block freezes`,
  ).toBeLessThanOrEqual(TOLERANCE)
}

test('a running local command’s header is on the column its output is on', async ({ page }) => {
  test.setTimeout(120_000)
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/')
  await promptReady(page)
  await expectOneColumn(page, 'local')
})

test('a composer completion can be picked where it overlaps a command header', async ({
  page,
}, testInfo) => {
  const directory = testInfo.outputPath('completion-choices')
  const choices = Array.from({ length: 8 }, (_, index) => `layer-choice-${index}`)
  for (const choice of choices) mkdirSync(path.join(directory, choice), { recursive: true })

  await page.setViewportSize({ width: 900, height: 640 })
  await page.goto('/')
  await promptReady(page)
  const pane = page.locator('.pane.active')
  const input = pane.locator('.nocx-editor-input')
  const area = pane.locator('.scrollback-area')
  const headers = area.locator('.scrollback-inner > .cmd-block > .cmd-header')
  for (const command of [`cd ${JSON.stringify(directory)}`, 'echo Layer-A', 'echo Layer-B']) {
    await input.fill(command)
    await input.press('Enter')
    await expect(headers.filter({ hasText: command })).toBeVisible()
    await promptReady(page)
  }
  await expect(area).not.toHaveClass(/\bis-settling\b/)

  await input.pressSequentially('cd ./layer-choice-')
  await input.press('Tab')
  const panel = pane.locator('.ui-floating-panel[data-variant="completion"]')
  await expect(panel.getByRole('option')).toHaveCount(choices.length)
  const point = await panel.evaluate((root, names) => {
    const list = root.querySelector('.ui-floating-panel__list')!.getBoundingClientRect()
    const scrollback = root.closest('.pane')!.querySelector('.scrollback-area')!
    const viewport = scrollback.getBoundingClientRect()
    const headers = scrollback.querySelectorAll('.scrollback-inner > .cmd-block > .cmd-header')
    for (const row of root.querySelectorAll('[role="option"]')) {
      const name = names.find((candidate) => row.textContent?.includes(candidate))
      if (!name) continue
      const option = row.getBoundingClientRect()
      for (const header of headers) {
        const block = header.getBoundingClientRect()
        const left = Math.max(option.left, block.left, list.left, viewport.left)
        const right = Math.min(option.right, block.right, list.right, viewport.right)
        const top = Math.max(option.top, block.top, list.top, viewport.top)
        const bottom = Math.min(option.bottom, block.bottom, list.bottom, viewport.bottom)
        if (right - left < 4 || bottom - top < 4) continue
        const x = (left + right) / 2
        const y = (top + bottom) / 2
        return { name, x, y, optionReceivesPointer: row.contains(document.elementFromPoint(x, y)) }
      }
    }
    return null
  }, choices)
  expect(point, 'a visible completion row crosses a visible transcript header').not.toBeNull()
  expect(point, 'the completion row receives the pointer at their intersection').toMatchObject({
    optionReceivesPointer: true,
  })
  await page.mouse.click(point!.x, point!.y)
  await expect(input).toHaveText(`cd ./${point!.name}/`)
  await expect(panel).toBeHidden()
})

test('a running ssh command’s header is on the column its output is on', async ({ page }) => {
  test.setTimeout(240_000)
  const remoteHome = mkdtempSync(path.join(tmpdir(), 'header-column-remote-'))
  const remoteCwd = mkdtempSync(path.join(tmpdir(), 'header-column-cwd-'))
  const fixture = await startSshd({ home: remoteHome, cwd: remoteCwd })
  let createdId: string | null = null
  try {
    // The far host's key, trusted in the home the BACKEND runs under.
    const sshDir = path.join(readStand().home, '.ssh')
    mkdirSync(sshDir, { recursive: true, mode: 0o700 })
    writeFileSync(path.join(sshDir, 'known_hosts'), `${fixture.knownHosts}\n`)
    await page.setViewportSize({ width: 1280, height: 800 })
    await page.goto('/')
    await promptReady(page)
    const info = await resolveBackend(page)
    const profileName = `header-column-${Date.now()}`
    const created = await rpc<{ id: string }>(page, info, 'profiles.create', {
      type: 'ssh',
      name: profileName,
      options: {
        host: fixture.host,
        port: fixture.port,
        user: fixture.user,
        keyPath: fixture.userKey,
      },
    })
    createdId = created.id
    // Shell integration, so the remote command is a block like a local one:
    // the report is about a command's header, and a markerless shell has no
    // block at all. The method is the HOST's (ADR-727g63tr decision 1).
    await recordHostMethod(page, info, hostKeyFingerprint(fixture.knownHosts), 'script')
    await page.keyboard.press('Control+Shift+P')
    const search = page.locator('.quick-connect__search input')
    await expect(search).toBeVisible({ timeout: 30_000 })
    await search.fill(profileName)
    await expect(page.locator('.quick-connect__item', { hasText: profileName })).toBeVisible({
      timeout: 30_000,
    })
    await page.keyboard.press('Enter')
    // The composer is the product's statement that the remote shell reached
    // an authenticated, integrated prompt.
    await expect(page.locator('.pane.active .nocx-editor-input')).toBeVisible({ timeout: 180_000 })
    await expectOneColumn(page, 'ssh')
  } finally {
    try {
      const info = await resolveBackend(page)
      if (createdId !== null) await rpc(page, info, 'profiles.delete', { id: createdId })
    } catch {
      // A cleanup that throws would replace the real failure with its own.
    }
    fixture.proc.kill('SIGKILL')
  }
})

// ── The same column for a command nested in a turn ────────────────────────

const agentTest = standalone
const AGENT_TITLE = '.nocx-tab-title'
/** The approval prompt's accessible name (ui/README.md, the one question). */
const APPROVAL_TITLE = 'This action needs your approval'
const AGENT_INPUT = '.pane.active .nocx-editor-input'
const SETTINGS_POLICY_NAV = '.ui-grouped-nav__item[data-item="policy"]'

const agentNonce = Date.now().toString(36)
/** One per run of the nested test, so a repeat is a fresh run. */
let agentRun = 0
/** A one-turn dialogue asked first only to let the product's own mechanics
 *  settle the session the run call executes in (ADR-7). */
const AGENT_CONFIRM = `Are you there, ${agentNonce}?`
/** The turn under test; its header is this question. */
const AGENT_QUESTION = `What is on the disk, ${agentNonce}?`
const NESTED_ROW = 'NEST-A'
const NEXT_NESTED_ROW = 'NEST-B'
/** Every effect `session.run` can reach, answered Allowed so the call executes
 *  rather than raising the approval sheet. `privilege-change` and `disclose`
 *  are not on the page's list. */
const ALLOWED_EFFECTS = [
  'observe',
  'mutate-reversible',
  'mutate-destructive',
  'cross-boundary',
  'delegate',
] as const

interface NestedColumns {
  chevron: number
  command: number
  output: number
  /** The header's CONTENT box: where the chevron and the command begin. */
  headerContentLeft: number
  headerContentRight: number
  /** The block's own content box — the frozen card's column. */
  blockContentLeft: number
  /** The live region's BOX and its CONTENT box. The box still spans the pane
   *  (ADR-3kqrem7v's placement); its content is the column the grid is fitted
   *  into. Null on the frozen card, which has no live region. */
  liveBoxLeft: number | null
  liveBoxWidth: number | null
  liveContentLeft: number | null
  liveContentRight: number | null
  paneLeft: number
  paneRight: number
  areaWidth: number
  gutter: number
  rowText: string
}

/**
 * Read the running (or frozen) `run` child of the turn: the same three columns
 * as `columns`, plus the content box the header and the grid share.
 */
async function nestedColumns(
  page: Page,
  running: boolean,
  question: string,
): Promise<NestedColumns | null> {
  return page.evaluate(
    ({ runningNow, question, row, gutterToken }) => {
      const pane = document.querySelector<HTMLElement>('.pane.active')
      if (!pane) return null
      const turn = [...pane.querySelectorAll<HTMLElement>('.cmd-block')].find(
        (candidate) =>
          (candidate.querySelector(':scope > .cmd-header .cmd-header-text')?.textContent ?? '') ===
          question,
      )
      const block =
        turn?.querySelector<HTMLElement>(
          ':scope > .cmd-children > .cmd-block[data-block-kind="command"]',
        ) ?? null
      if (!block) return null
      if (block.classList.contains('cmd-block-running') !== runningNow) return null
      const header = block.querySelector<HTMLElement>(':scope > .cmd-header')
      const chevron = header?.querySelector<HTMLElement>('.cmd-header-sigil') ?? null
      const text = header?.querySelector<HTMLElement>('.cmd-header-text') ?? null
      const painted =
        [...block.querySelectorAll<HTMLElement>('.term-grid-row')].find(
          (candidate) => (candidate.textContent ?? '').trim() === row,
        ) ?? null
      if (!chevron || !text || !painted || !header) return null
      const r2 = (value: number): number => Math.round(value * 100) / 100
      const box = block.getBoundingClientRect()
      const headerBox = header.getBoundingClientRect()
      const headerStyle = getComputedStyle(header)
      const paneBox = pane.getBoundingClientRect()
      const area = pane.querySelector<HTMLElement>('.scrollback-area')!
      const live = block.querySelector<HTMLElement>(':scope > .terminal-live-container')
      const liveBox = live ? live.getBoundingClientRect() : null
      const liveStyle = live ? getComputedStyle(live) : null
      const gutter = parseFloat(getComputedStyle(area).getPropertyValue(gutterToken))
      return {
        chevron: r2(chevron.getBoundingClientRect().left),
        command: r2(text.getBoundingClientRect().left),
        output: r2(painted.getBoundingClientRect().left),
        headerContentLeft: r2(headerBox.left + parseFloat(headerStyle.paddingLeft)),
        headerContentRight: r2(headerBox.right - parseFloat(headerStyle.paddingRight)),
        blockContentLeft: r2(box.left + parseFloat(getComputedStyle(block).paddingLeft)),
        liveBoxLeft: liveBox ? r2(liveBox.left) : null,
        liveBoxWidth: liveBox ? r2(liveBox.width) : null,
        liveContentLeft:
          liveBox && liveStyle ? r2(liveBox.left + parseFloat(liveStyle.paddingLeft)) : null,
        liveContentRight:
          liveBox && liveStyle ? r2(liveBox.right - parseFloat(liveStyle.paddingRight)) : null,
        paneLeft: r2(paneBox.left),
        paneRight: r2(paneBox.right),
        areaWidth: area.clientWidth,
        gutter: r2(gutter),
        rowText: (painted.textContent ?? '').trim(),
      }
    },
    { runningNow: running, question, row: NESTED_ROW, gutterToken: GUTTER_TOKEN },
  )
}

/** Every `agent.ask` this page sends, as it went over the socket. */
function recordAskSessions(page: Page): string[] {
  const ids: string[] = []
  page.on('websocket', (ws) => {
    ws.on('framesent', (event) => {
      const payload = event.payload
      if (typeof payload !== 'string' || !payload.includes('"method":"agent.ask"')) return
      const message = JSON.parse(payload) as { params?: { sessionId?: string } }
      if (message.params?.sessionId) ids.push(message.params.sessionId)
    })
  })
  return ids
}

/** Toggle the composer if needed, then submit the draft with Enter. */
async function submitFromPrompt(
  page: Page,
  draft: string,
  target: 'agent' | 'shell',
): Promise<void> {
  const input = page.locator(AGENT_INPUT)
  await input.click()
  const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
  if ((await indicator.getAttribute('data-target')) !== target) {
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(indicator).toHaveAttribute('data-target', target, { timeout: 10_000 })
  }
  await input.fill(draft)
  await page.keyboard.press('Enter')
}

/** The turn's own block, the one whose header IS the question. */
function turnBlock(page: Page, question: string) {
  return page.locator('.pane.active .cmd-block').filter({ hasText: question })
}

async function completed(page: Page, question: string): Promise<void> {
  await expect(turnBlock(page, question)).toHaveAttribute('data-outcome', 'success', {
    timeout: 30_000,
  })
}

async function openAgentSettings(page: Page, navSelector: string): Promise<void> {
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await page.locator(navSelector).click()
}

async function configureAssistant(page: Page): Promise<void> {
  await openAgentSettings(page, SETTINGS_POLICY_NAV)
  for (const effect of ALLOWED_EFFECTS) {
    await answerPermission(page, effect, 'Allowed')
  }
  await page.locator(AGENT_TITLE).first().click()
  await expect(page.locator(AGENT_INPUT)).toBeVisible({ timeout: 10_000 })
}

agentTest.describe('a running command nested in a turn', () => {
  let backend: VaultBackend
  let fake: FakeOpenAI
  let endpoint: { port: number; token: string }

  agentTest.beforeAll(async () => {
    fake = new FakeOpenAI()
    await fake.start()
    const root = mkdtempSync(path.join(tmpdir(), 'nh-'))
    backend = new VaultBackend(readStand().server, { root })
    endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))
  })

  agentTest.afterAll(async () => {
    backend?.stop()
    await fake?.stop()
  })

  agentTest('keeps the pinned Ask legible over its nested SSH command', async ({ page }) => {
    agentTest.setTimeout(240_000)
    const remoteHome = realpathSync(mkdtempSync(path.join(tmpdir(), 'nr-')))
    const sshd = await startSshd({ home: remoteHome, cwd: remoteHome })
    let shellExited = false
    try {
      const sshDir = path.join(backend.isolatedHome, '.ssh')
      mkdirSync(sshDir, { recursive: true, mode: 0o700 })
      const knownHosts = path.join(sshDir, 'known_hosts')
      writeFileSync(knownHosts, `${sshd.knownHosts}\n`, { flag: 'a' })
      await bindEndpoint(page, endpoint)
      await page.goto('/')
      await appReadyForInput(page)
      await ensureAssistantVault(page, endpoint, `vault-pass-${agentNonce}`)
      await page.locator(AGENT_TITLE).first().click()
      await configureAssistant(page)

      const profileName = `Header over SSH ${++agentRun}`
      await rpc(page, endpoint, 'profiles.create', {
        type: 'ssh',
        name: profileName,
        options: { host: sshd.host, port: sshd.port, user: sshd.user, keyPath: sshd.userKey },
      })
      await recordHostMethod(page, endpoint, hostKeyFingerprint(sshd.knownHosts), 'script')
      await page.keyboard.press('Control+Shift+P')
      const search = page.locator('.quick-connect__search input')
      await expect(search).toBeVisible()
      await search.fill(profileName)
      await expect(page.locator('.quick-connect__item', { hasText: profileName })).toBeVisible()
      await page.keyboard.press('Enter')
      await expect(
        page.getByRole('tab', { selected: true }).filter({ hasText: profileName }),
      ).toBeVisible({ timeout: 45_000 })
      await promptReady(page)
      await expect(
        page.locator('.pane.active').getByRole('status', { name: 'Checking this shell…' }),
      ).toHaveCount(0, { timeout: 30_000 })

      fake.setScript({ chunks: ['Remote agent ready.'] })
      const confirm = `${AGENT_CONFIRM} ${agentRun}`
      await submitFromPrompt(page, confirm, 'agent')
      await completed(page, confirm)

      const question = 'Show the output from the remote command'
      const marker = 'NESTED-SSH-OUTPUT'
      const command = `printf '${marker}\\n'`
      fake.setScript({
        chunks: [],
        toolCalls: [{ name: 'session.run', id: 'call_ssh', arguments: { command } }],
      })
      fake.setScript({
        chunks: [
          Array.from({ length: 28 }, (_, i) => `Remote output detail ${i + 1}.`).join('\n\n'),
        ],
      })
      await submitFromPrompt(page, question, 'agent')
      await completed(page, question)
      const turn = page.locator('.pane.active .cmd-block[data-block-kind="ask"]').filter({
        has: page.locator('.cmd-header-text', { hasText: question }),
      })
      const nested = turn.locator('.cmd-block[data-block-kind="command"]')
      await expect(nested.locator('.cmd-output')).toContainText(marker)
      await expect(nested.locator('.ui-prompt-context [data-part="host"]')).toBeVisible()

      for (const viewport of [
        { width: 1440, height: 900 },
        { width: 900, height: 640 },
      ]) {
        await agentTest.step(`${viewport.width}x${viewport.height}`, async () => {
          await page.setViewportSize(viewport)
          const paint = await turn.evaluate((ask) => {
            const area = ask.closest<HTMLElement>('.scrollback-area')!
            const askHeader = ask.querySelector(':scope > .cmd-header')!
            const question = askHeader.querySelector('.cmd-header-text')!
            const commandHeader = ask.querySelector(
              '.cmd-block[data-block-kind="command"] > .cmd-header',
            )!
            const host = commandHeader.querySelector('.ui-prompt-context [data-part="host"]')!
            const textBox = (element: Element): DOMRect => {
              const range = document.createRange()
              range.selectNodeContents(element)
              return range.getBoundingClientRect()
            }
            const midpoint = (box: DOMRect): number => (box.top + box.bottom) / 2
            const viewportTop = area.getBoundingClientRect().top
            area.scrollTop += ask.getBoundingClientRect().top - viewportTop
            const before = textBox(host)
            const commandVisibleBefore = commandHeader.contains(
              document.elementFromPoint((before.left + before.right) / 2, midpoint(before)),
            )

            // Scroll the SSH host label through the pinned question, then
            // inspect which header actually owns a point on both text rows.
            area.scrollTop += midpoint(before) - midpoint(textBox(question))
            const questionBox = textBox(question)
            const hostBox = textBox(host)
            const left = Math.max(questionBox.left, hostBox.left)
            const right = Math.min(questionBox.right, hostBox.right)
            const top = Math.max(questionBox.top, hostBox.top)
            const bottom = Math.min(questionBox.bottom, hostBox.bottom)
            return {
              commandVisibleBefore,
              pinned: Math.abs(askHeader.getBoundingClientRect().top - viewportTop) <= 1,
              textRowsIntersect: right - left > 1 && bottom - top > 1,
              askPaintsInFront: askHeader.contains(
                document.elementFromPoint((left + right) / 2, (top + bottom) / 2),
              ),
            }
          })
          expect.soft(paint).toEqual({
            commandVisibleBefore: true,
            pinned: true,
            textRowsIntersect: true,
            askPaintsInFront: true,
          })
        })
      }
      await promptReady(page)
      const exitsBefore = sshd.lines().filter((line) => line === 'PTY_EXIT').length
      await submitFromPrompt(page, 'exit', 'shell')
      await expect
        .poll(() => sshd.lines().filter((line) => line === 'PTY_EXIT').length)
        .toBeGreaterThan(exitsBefore)
      shellExited = true
    } finally {
      await stopSshd(sshd)
      // The shell can still write its history while the fixture is shutting down.
      if (shellExited) rmSync(remoteHome, { recursive: true, force: true })
    }
  })

  agentTest('aligns and inspects a nested CMD', async ({ page }, testInfo) => {
    agentTest.setTimeout(240_000)
    // A repeat uses fresh turn text, so earlier blocks cannot satisfy it.
    const run = ++agentRun
    const confirm = `${AGENT_CONFIRM} ${run}`
    const question = `${AGENT_QUESTION} ${run}`
    const release = testInfo.outputPath('release-command')
    mkdirSync(path.dirname(release), { recursive: true })
    // Produce the second row only after the inspector has opened on the first.
    const line = `df -h; printf '${NESTED_ROW}\\n'; while [ ! -f ${JSON.stringify(release)} ]; do sleep 1; done; printf '${NEXT_NESTED_ROW}\\n'; sleep 300`
    const asks = recordAskSessions(page)
    await page.setViewportSize({ width: 1280, height: 800 })
    await bindEndpoint(page, endpoint)
    await page.addInitScript(() => {
      let copied = ''
      Object.defineProperty(navigator, 'clipboard', {
        value: {
          readText: async () => copied,
          writeText: async (text: string) => {
            copied = text
          },
        },
      })
    })
    await page.goto('/')
    await expect(page.locator(AGENT_TITLE).first()).not.toHaveText('', { timeout: 15_000 })
    await appReadyForInput(page)
    await ensureAssistantVault(page, endpoint, `vault-pass-${agentNonce}`)
    await page.locator(AGENT_TITLE).first().click()
    await configureAssistant(page)

    const previous = `previous-cmd-${run}`
    await promptReady(page)
    await clickIntoEditor(page)
    await page.keyboard.type(`echo ${previous}`)
    await page.keyboard.press('Enter')
    await expect(
      page.locator('.pane.active .cmd-output').filter({ hasText: previous }),
    ).toBeVisible()

    // The confirming turn settles the session; the real turn's run call then
    // executes in it, exactly as agent-turn.spec.ts drives it.
    fake.setScript({ chunks: ['Yes, I am here.'] })
    await submitFromPrompt(page, confirm, 'agent')
    await completed(page, confirm)
    await expect.poll(() => asks.length, { timeout: 15_000 }).toBeGreaterThan(0)

    fake.setScript({
      chunks: [],
      toolCalls: [{ name: 'session.run', id: 'call_run', arguments: { command: line } }],
    })
    fake.setScript({ chunks: ['The disk reads fine.'] })
    await submitFromPrompt(page, question, 'agent')

    // THE COMMAND IS COMPOUND, and the policy answers such a line EVERY time
    // even with every row Allowed: parts joined by `;` and a `while` cannot be
    // read statically as one simple command, and a line whose meaning changes
    // between executions gets no standing answer (AskEveryTime,
    // nocx-e6kmg.36 rule 3; ADR-a4t8x1pd decision 3). The question is part of
    // the product here, not an accident of this fixture, so this spec — which
    // is about the nested header's geometry — answers it once, the way a
    // person does, instead of deciding the policy silently. The command itself
    // stays as it is: it prints its first row, waits for this test's file and
    // then its second, which is what makes the two readings of one block
    // possible.
    const approval = page.getByRole('dialog', { name: APPROVAL_TITLE })
    await expect(approval).toBeVisible({ timeout: 60_000 })
    await expect(approval).toContainText('df -h')
    await approval.getByRole('button', { name: /^Allow once/ }).click()
    await expect(approval).toHaveCount(0)

    // THE RUNNING SEAT: the run child is the running block, and its command has
    // printed the marked row into the live region.
    await expect
      .poll(async () => (await nestedColumns(page, true, question))?.rowText ?? '', {
        timeout: 60_000,
      })
      .toBe(NESTED_ROW)
    const running = await nestedColumns(page, true, question)
    expect(running, 'the turn has a running command block').not.toBeNull()

    const command = page.locator('.cmd-block[data-block-kind="command"]').filter({
      has: page.locator('.cmd-header-text', { hasText: line }),
    })
    const trigger = command.getByRole('button', { name: 'Cmd · Command' })
    const inspector = page.locator('#sidebar')
    await trigger.click()
    await expect(inspector.getByText('Running', { exact: true })).toBeVisible()
    // THE OUTPUT LIVES BEHIND ITS OWN TAB (nocx-gqsk9). The inspector states
    // what happened on `Summary` and the command's output on `Output`, so the
    // output is read through the section a person selects — not as "the last
    // code block in the panel", which is what the fixed column used to be.
    await inspector.getByRole('tab', { name: 'Output' }).click()
    const result = inspector.locator('#ui-tabpanel-output .ui-code-block-wrap')
    await expect(result.locator('pre')).toContainText(NESTED_ROW)
    await expect(result.locator('pre')).not.toContainText(previous)
    await expect(result.locator('pre')).not.toContainText('sleep 300')
    await expect(result.locator('pre')).not.toContainText(NEXT_NESTED_ROW)
    writeFileSync(release, '')
    await expect(result.locator('pre')).toContainText(NEXT_NESTED_ROW)
    // The status is `Summary`'s fact, and an inactive panel is out of the
    // accessibility tree and out of layout while another tab is open — so the
    // claim that the run STILL reads as running is made on the tab that says
    // it, not on the one a person happens to be reading.
    await inspector.getByRole('tab', { name: 'Summary' }).click()
    await expect(inspector.getByText('Running', { exact: true })).toBeVisible()
    await inspector.getByRole('tab', { name: 'Output' }).click()
    await result.getByRole('button', { name: 'Copy code' }).click()
    await expect
      .poll(() => page.evaluate(() => navigator.clipboard.readText()))
      .toBe(await result.locator('pre').textContent())

    // THE COMMAND IS OVER: the block freezes with the rows it printed.
    await command.locator('[data-control="interrupt"]').click()
    await expect
      .poll(async () => (await nestedColumns(page, false, question))?.rowText ?? '', {
        timeout: 60_000,
      })
      .toBe(NESTED_ROW)
    const frozen = await nestedColumns(page, false, question)
    expect(frozen, 'the turn has a frozen command block with the same row').not.toBeNull()
    await expect(inspector.getByText('Running', { exact: true })).toHaveCount(0)
    await expect
      .poll(async () =>
        (await result.locator('pre').textContent())
          ?.split('\n')
          .map((row) => row.trim())
          .filter((row) => row === NESTED_ROW || row === NEXT_NESTED_ROW),
      )
      .toEqual([NESTED_ROW, NEXT_NESTED_ROW])
    await expect(result.locator('pre')).not.toContainText(previous)

    const said = `nested: running ${JSON.stringify(running)}, frozen ${JSON.stringify(frozen)}`

    // THE RUNNING SEAT'S CONTENT PAYS THE GUTTER. The controller widens the
    // block to the pane so the active rectangle spans it (ADR-3kqrem7v's
    // placement); that widening cancels the turn's insets, so the content of
    // each part pays the gutter itself, and that content is exactly the column
    // the grid is fitted into.
    expect(
      Math.abs(running!.headerContentLeft - (running!.paneLeft + running!.gutter)),
      `${said} -- the running header's content starts on the transcript's gutter`,
    ).toBeLessThanOrEqual(TOLERANCE)
    expect(
      running!.paneRight - running!.headerContentRight,
      `${said} -- and it stops short of the pane's right edge`,
    ).toBeGreaterThanOrEqual(running!.gutter - TOLERANCE)
    expect(
      Math.abs(running!.chevron - running!.headerContentLeft),
      `${said} -- the chevron is the first thing in the header's content`,
    ).toBeLessThanOrEqual(TOLERANCE)
    expect(
      Math.abs(running!.chevron - running!.output),
      `${said} -- the running chevron and its own output are one column`,
    ).toBeLessThanOrEqual(TOLERANCE)
    // The active rectangle still spans the pane, and the grid is drawn inside
    // its content — the column, not the pane's edge.
    expect(
      running!.liveBoxLeft,
      `${said} -- the live region's box starts at the pane`,
    ).not.toBeNull()
    expect(
      Math.abs(running!.liveBoxLeft! - running!.paneLeft),
      `${said} -- the live region's box still spans the pane`,
    ).toBeLessThanOrEqual(TOLERANCE)
    expect(
      Math.abs(running!.liveBoxWidth! - running!.areaWidth),
      `${said} -- and its width is the scroller's`,
    ).toBeLessThanOrEqual(TOLERANCE)
    expect(
      Math.abs(running!.liveContentLeft! - running!.chevron),
      `${said} -- the grid's column is the header's column`,
    ).toBeLessThanOrEqual(TOLERANCE)
    expect(
      running!.paneRight - running!.liveContentRight!,
      `${said} -- and the grid stops short of the pane's right edge`,
    ).toBeGreaterThanOrEqual(running!.gutter - TOLERANCE)

    // THE FROZEN CARD KEEPS THE TURN'S INDENT — the turn indents its children —
    // and is one column there too, with both edges clear of the pane.
    expect(
      frozen!.blockContentLeft - frozen!.paneLeft,
      `${said} -- the frozen card keeps an inset from the pane's left edge`,
    ).toBeGreaterThanOrEqual(frozen!.gutter - TOLERANCE)
    expect(
      frozen!.paneRight - frozen!.headerContentRight,
      `${said} -- and stops short of the pane's right edge`,
    ).toBeGreaterThanOrEqual(frozen!.gutter - TOLERANCE)
    expect(
      Math.abs(frozen!.chevron - frozen!.output),
      `${said} -- the frozen chevron and its own output are one column`,
    ).toBeLessThanOrEqual(TOLERANCE)
    expect(
      Math.abs(frozen!.chevron - frozen!.blockContentLeft),
      `${said} -- the frozen chevron is the first thing in the card's column`,
    ).toBeLessThanOrEqual(TOLERANCE)

    // The command text follows the chevron by the same advance in both seats.
    const runningAdvance = running!.command - running!.chevron
    const frozenAdvance = frozen!.command - frozen!.chevron
    expect(frozenAdvance, `${said} -- the frozen command text follows its chevron`).toBeGreaterThan(
      0,
    )
    expect(
      Math.abs(runningAdvance - frozenAdvance),
      `${said} -- the running command text follows its chevron the same way`,
    ).toBeLessThanOrEqual(TOLERANCE)
  })
})
