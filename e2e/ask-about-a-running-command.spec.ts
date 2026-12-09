/**
 * e2e: a person asks the assistant about a command that is STILL RUNNING,
 * and gets an answer while it runs (nocx-92gfl).
 *
 * THIS IS THE SENTENCE THE BEAD EXISTS FOR, and it is the one thing no unit
 * test can report. The units around it are green either way: the summon is a
 * flag and a visibility call, the ask is an RPC, the tool call is a broker
 * round trip. What none of them can say is that the whole chain holds while
 * a command has the pty — that the editor comes back at all, that the
 * question reaches the model without the busy shell being in the way, and
 * that the answer is written from what is on the screen AT THAT MOMENT
 * rather than from a transcript of something finished.
 *
 * Why it needs so little product, and why that is the point: asking is not a
 * shell command. `agent.ask` travels the control plane and never touches the
 * pty, so a busy shell is no obstacle to it — the only thing in the way was
 * that the editor is hidden while a command runs, with no way to bring it
 * back. ⌘/Ctrl+Enter is that way, and this watches a person use it.
 *
 * THE ANSWER IS DERIVED, NOT SCRIPTED. The fake model's second response is a
 * function of the request body it is answering (fake-openai.ts StreamScript
 * chunks), so it can only name the marker if the marker actually reached the
 * model in the tool result. A fixed script would say it because this file
 * typed it into the fixture, which would be a test of the fixture.
 *
 * WHAT IS ON THE SCREEN, AND WHY IT STAYS THERE. Unlike
 * agent-reads-the-screen.spec.ts — which had to arrange for output to arrive
 * AFTER a freeze, because a finished command's rows leave the grid at its
 * freeze — this spec's command has not finished. Its output is on the live
 * grid because it is live. The job prints the marker, raises an OSC 9, and
 * then blocks on a file this spec creates only at the end, so:
 *
 *  - THE MARKER IS ON THE GRID BEFORE THE ASK. The OSC 9 follows the marker
 *    on the same byte stream through the same parser, so the notify.raise
 *    the renderer sends for it cannot precede the cells it follows. The
 *    raise is the signal — an ordering fact, not a duration.
 *  - THE COMMAND IS STILL RUNNING AFTER THE ANSWER. Nothing can end it but
 *    the flag file, and this spec does not write one until every assertion
 *    has been made. So "still running" is a fact about the fixture, not a
 *    race this test happens to win.
 *
 * Nothing here sleeps and nothing waits out a clock (AGENTS.md: "a test may
 * not depend on timing").
 */
import { expect, type Page } from '@playwright/test'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import {
  standalone as base,
  answerPermission,
  appReadyForInput,
  ensureAssistantVault,
  bindEndpoint,
  settingsReady,
  VaultBackend,
} from './harness'
import { readStand } from './stand'
import { FakeOpenAI } from './fake-openai'
import { configurePiHome } from './pi-home'
import { toolResults } from './ask-gesture'

const serverBin = () => readStand().server

const TITLE = '.nocx-tab-title'
const INPUT = '.pane.active .nocx-editor-input'
const GRID = '.pane.active .terminal-live-container'
const RUNNING_BLOCK = '.pane.active .cmd-block.cmd-block-running'
const SETTINGS_POLICY_NAV = '.ui-grouped-nav__item[data-item="policy"]'

const test = base
const nonce = Date.now().toString(36)

/** The string that exists in exactly one place in this run: on that pane's
 *  live screen, put there by a command that has not finished. It is never
 *  typed into a question, so the only route by which it can reach the model
 *  is a frame the renderer captured while the command was running. */
const MARKER = `NOCX-RUNNING-${nonce}`
/** The OSC 9 body the job writes AFTER the marker — the ordering signal that
 *  says the marker is on the grid. Never a delay. */
const SIGNAL = `running-ready-${nonce}`
/** The same ordering signal for the screen-filling job below. */
const FLOOD_SIGNAL = `flood-ready-${nonce}`

let backend: VaultBackend
let fake: FakeOpenAI
let endpoint: { port: number; token: string }
let fixtureDir = ''
let scriptPath = ''
let flagPath = ''
let floodPath = ''
let floodFlagPath = ''
let chipPath = ''
let chipFlagPath = ''

test.beforeAll(async () => {
  fake = new FakeOpenAI()
  await fake.start()
  const root = mkdtempSync(join(tmpdir(), 'nocx-92gfl-e2e-'))
  backend = new VaultBackend(serverBin(), { root })
  endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))

  fixtureDir = mkdtempSync(join(tmpdir(), 'nocx-92gfl-job-'))
  scriptPath = join(fixtureDir, 'slow-job.sh')
  flagPath = join(fixtureDir, 'finish')
  // POSIX sh installs the test's premise first: Ctrl+C is delivered but this
  // command deliberately keeps running, so command and turn remain independently
  // usable. It prints the marker with no trailing newline, then waits on a
  // condition this spec releases only after every assertion.
  //
  // The trap is what makes this spec about the TURN rather than about the
  // command, and it is the reason this spec is not evidence about signal
  // delivery: a real command dies here. That contract is proven where it
  // belongs, against real process groups — internal/transport's
  // TestSessionSignal_InterruptReachesTheRunningCommand for an independent
  // group and TestSessionSignal_StopsAProgramInsideTheLauncherShellsGroup for
  // the shell's own.
  writeFileSync(
    scriptPath,
    [
      `trap '' INT`,
      `printf '%s' '${MARKER}'`,
      `printf '\\033]9;%s\\007' '${SIGNAL}'`,
      `while [ ! -e '${flagPath}' ]; do sleep 1; done`,
      '',
    ].join('\n'),
  )

  // THE SHAPE THE OWNER PHOTOGRAPHED (nocx-qoins): a command whose output
  // fills the pane and then keeps running. Its printed rows reach the bottom
  // of the screen, so the frozen photograph of that screen is taller than
  // the room left above the assistant's panel — which is the state in which
  // the frame used to grow a scrollbar of its own beside the transcript's.
  floodPath = join(fixtureDir, 'screen-filling-job.sh')
  floodFlagPath = join(fixtureDir, 'flood-finish')
  writeFileSync(
    floodPath,
    [
      `trap '' INT`,
      `i=0`,
      `while [ $i -lt 120 ]; do printf 'filling row %s\\n' "$i"; i=$((i+1)); done`,
      `printf '\\033]9;%s\\007' '${FLOOD_SIGNAL}'`,
      `while [ ! -e '${floodFlagPath}' ]; do sleep 1; done`,
      '',
    ].join('\n'),
  )

  // A command of its own for the chip's keyboard test: two tests share this
  // file's flags otherwise, and the first one writes its flag at the end.
  chipPath = join(fixtureDir, 'chip-job.sh')
  chipFlagPath = join(fixtureDir, 'chip-finish')
  writeFileSync(
    chipPath,
    [
      `trap '' INT`,
      `printf 'chip job ready\\n'`,
      `while [ ! -e '${chipFlagPath}' ]; do sleep 1; done`,
      '',
    ].join('\n'),
  )
})

test.afterAll(async () => {
  // Let the jobs go even if a test failed before releasing them, so the shell
  // is not left with a foreground process for the backend's teardown.
  writeFileSync(flagPath, 'go\n')
  writeFileSync(floodFlagPath, 'go\n')
  writeFileSync(chipFlagPath, 'go\n')
  backend?.stop()
  await fake?.stop()
})

/** Observable ask and command-signal traffic recorded from the app's socket. */
interface SpecRecord {
  asks: string[]
  cancels: number[]
  signals: string[]
  raised: string[]
}

declare global {
  interface Window {
    __nocxRunningAskSpec?: SpecRecord
  }
}

/** Record the ask and command-signal requests made on the app's own socket. */
async function recordFrames(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__nocxRunningAskSpec = { asks: [], cancels: [], signals: [], raised: [] }
    const send = WebSocket.prototype.send
    WebSocket.prototype.send = function (this: WebSocket, data: Parameters<typeof send>[0]) {
      if (typeof data === 'string') {
        try {
          const msg = JSON.parse(data) as { method?: string; params?: Record<string, unknown> }
          const rec = window.__nocxRunningAskSpec!
          if (msg.method === 'agent.ask' && typeof msg.params?.sessionId === 'string') {
            rec.asks.push(msg.params.sessionId)
          }
          if (msg.method === 'agent.cancel' && typeof msg.params?.runId === 'number') {
            rec.cancels.push(msg.params.runId)
          }
          if (msg.method === 'session.signal' && typeof msg.params?.signal === 'string') {
            rec.signals.push(msg.params.signal)
          }
          if (msg.method === 'notify.raise' && typeof msg.params?.body === 'string') {
            rec.raised.push(msg.params.body)
          }
        } catch {
          // Not JSON, or not ours. The data plane is binary and never lands
          // here.
        }
      }
      return send.call(this, data)
    }
  })
}

async function recorded(page: Page): Promise<SpecRecord> {
  return page.evaluate(
    () =>
      window.__nocxRunningAskSpec ?? {
        asks: [],
        cancels: [],
        signals: [],
        raised: [],
      },
  )
}

async function openApp(page: Page): Promise<void> {
  await bindEndpoint(page, endpoint)
  await page.goto('/')
  await expect(page.locator(TITLE).first()).not.toHaveText('', { timeout: 15_000 })
  await appReadyForInput(page)
  await ensureAssistantVault(page, endpoint, `vault-pass-${nonce}`)
  await page.locator(TITLE).first().click()
}

async function openSettings(page: Page, navSelector: string): Promise<void> {
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await page.locator(navSelector).click()
}

async function backToTerminal(page: Page): Promise<void> {
  await page.locator(TITLE).first().click()
  await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
}

/** The mode indicator, which is the product's own account of where Enter
 *  goes. `:visible` because CM6 keeps a hidden measurement spacer carrying an
 *  identical button (agent-ask.spec.ts records this). */
function modeIndicator(page: Page) {
  return page.locator('.pane.active .ui-mode-indicator:visible')
}

async function useTarget(page: Page, target: 'shell' | 'agent'): Promise<void> {
  const input = page.locator(INPUT)
  await input.click()
  const indicator = modeIndicator(page)
  if ((await indicator.getAttribute('data-target')) !== target) {
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(indicator).toHaveAttribute('data-target', target, { timeout: 10_000 })
  }
}

function answerBlock(page: Page, question: string) {
  return page.locator('.cmd-block').filter({ hasText: question })
}

async function answerFinished(page: Page, question: string): Promise<void> {
  // Success is silent (spec 2026-09-14 §3.1): the outcome attribute is the
  // observable, the word `completed` never reaches the DOM.
  await expect(answerBlock(page, question)).toHaveAttribute('data-outcome', 'success', {
    timeout: 30_000,
  })
}

async function configureAssistant(page: Page): Promise<void> {
  await openSettings(page, SETTINGS_POLICY_NAV)
  // Allow screen reads through the same policy page a person uses.
  await answerPermission(page, 'observe', 'Allowed')
}

/**
 * The answer the fake model writes FROM the request it is answering.
 *
 * It looks for the marker only in what the PRODUCT told the model — every
 * message that is not the system prompt and not the person's own words — so
 * a marker found there arrived in a tool result and nowhere else.
 */
function answerFromWhatTheModelWasSent(body: string): string[] {
  const seen = toolResults(body).join('\n')
  return seen.includes(MARKER)
    ? ['The command is showing ', MARKER, '.']
    : ['I could not see the screen.']
}

test.describe('asking about a command that is still running (nocx-92gfl)', () => {
  test.use({ viewport: { width: 1280, height: 900 } })

  test('Ctrl+C interrupts the command, Escape stops its held answer, and both remain independently usable', async ({
    page,
  }) => {
    // A configured pi home, a policy row, a real shell command
    // and two asks — each a wait on an observable state, none of them a
    // clock. The number is a hang detector for a run that has already gone
    // wrong, never an expectation about how fast the machine is.
    test.setTimeout(120_000)
    await recordFrames(page)
    await openApp(page)
    await configureAssistant(page)
    await backToTerminal(page)

    // ── The session the question is asked in ─────────────────────────────
    // Learned from the product's own frame, never invented: session.read's
    // sessionId is matched for exact identity against the run's grant, so an
    // invented id is refused before the call can run at all.
    const FIRST = 'Are you there?'
    await useTarget(page, 'agent')
    await page.locator(INPUT).fill(FIRST)
    await page.keyboard.press('Enter')
    await answerFinished(page, FIRST)
    await expect.poll(async () => (await recorded(page)).asks.length).toBeGreaterThan(0)
    const sessionId = (await recorded(page)).asks.at(-1)!
    expect(sessionId).not.toBe('')

    // ── Start the command, and leave it running ──────────────────────────
    await useTarget(page, 'shell')
    await page.keyboard.type(`sh ${scriptPath}`)
    await page.keyboard.press('Enter')

    // Two facts, and neither is a duration. The block is running, so the
    // pane has an execution; and the marker's OSC 9 has arrived, so the
    // marker itself is already on the grid ahead of it.
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1, { timeout: 20_000 })
    await expect
      .poll(async () => (await recorded(page)).raised.includes(SIGNAL), {
        timeout: 45_000,
        message: 'the marker never reached the terminal (no OSC 9 followed it)',
      })
      .toBe(true)

    // THE STATE THE BEAD IS ABOUT: the editor is gone, and until this change
    // there was nothing a person could do about it.
    await expect(page.locator(INPUT)).toBeHidden()

    // ── The summon ───────────────────────────────────────────────────────
    // Pressed where a person presses it: on the grid, which is what holds
    // the keyboard while a command runs.
    await page.locator(GRID).click()
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
    // In ASK mode, and that is the whole of "no second command can be
    // started over a running one": the shell target is not reachable from
    // here, so there is no state in which Enter would run something.
    await expect(modeIndicator(page)).toHaveAttribute('data-target', 'agent', { timeout: 10_000 })

    // Ctrl+C in the summoned composer still addresses the running command,
    // but the question draft belongs to the composer and survives intact.
    const HALF_TYPED = 'A half-typed question must stay'
    await page.locator(INPUT).fill(HALF_TYPED)
    await page.keyboard.press('Control+C')
    await expect(page.locator(INPUT)).toHaveText(HALF_TYPED)
    await expect.poll(async () => (await recorded(page)).signals).toEqual(['interrupt'])
    expect((await recorded(page)).cancels).toHaveLength(0)

    // ── The question, while it is still running ──────────────────────────
    // Two model responses, because a real tool-calling run is two: the
    // proposal, then the answer written from the result. The second is
    // DERIVED — it can only name the marker if the marker reached the model.
    // NO ITEM ID, and that is the whole point of this file: `session.read`
    // without one is "the screen now" (contracts/tools/session.read.schema
    // .json), which for a RUNNING command is its live grid rather than a
    // transcript of something finished.
    fake.setScript({ chunks: [], toolCalls: [{ name: 'session.read', arguments: {} }] })
    fake.setScript({ chunks: answerFromWhatTheModelWasSent, holdAfter: 2 })

    const QUESTION = 'What is this command showing right now?'
    expect(QUESTION).not.toContain(MARKER)
    const firstRequestOfTheRun = fake.requests().length
    await page.locator(INPUT).fill(QUESTION)
    await page.keyboard.press('Enter')

    const turn = answerBlock(page, QUESTION)
    const body = turn.locator('[data-answer-body]')
    // The final model response is held after the marker chunk. The answer is
    // visibly partial and the fake's request remains streaming until a real
    // stop gesture reaches it.
    await expect(body).toContainText(MARKER, { timeout: 30_000 })
    const heldRequests = await fake.waitForRequests(firstRequestOfTheRun + 2)
    const held = heldRequests
      .slice(firstRequestOfTheRun)
      .filter((request) => request.body.includes('"messages"'))
      .at(-1)
    if (!held) throw new Error('fake-openai: held final response was not recorded')
    await fake.waitForState(held.id, 'streaming')
    await expect(page.locator(INPUT)).toBeVisible()
    await expect(page.locator(INPUT)).toBeFocused()

    // 1. THE ANSWER A PERSON READS names what is on the screen of the
    //    command they asked about, before the stream closes.
    expect((await body.locator('.term-line').allTextContents()).join('\n')).toContain(MARKER)
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1)

    // 2. The user-visible tool block proves session.read ran, and the
    //    model's second request proves its answer was grounded in that screen:
    //    the marker was absent from the question and present after the read.
    const call = turn.locator(':scope > .cmd-children > .cmd-block[data-block-kind="tool"]')
    await expect(call).toHaveCount(1)
    await expect(call).toHaveAttribute('data-tool', 'session.read')
    // The row reads as an action and the pane it read (nocx-gqsk9); the
    // wire's `session.read` is no longer what a person is shown.
    await expect(call.locator('.cmd-header-text')).toContainText('Read session')

    // 3. The model learned the marker only from the tool result.
    const runBodies = fake
      .requests()
      .slice(firstRequestOfTheRun)
      .filter((r) => r.body.includes('"messages"'))
      .map((r) => r.body)
    expect(runBodies.length).toBeGreaterThanOrEqual(2)
    expect(runBodies[0]).not.toContain(MARKER)
    expect(runBodies[1]).toContain(MARKER)

    // 4. Ctrl+C still belongs only to the command while the answer is up.
    //    Focus a real pane control so the existing global owner emits the
    //    ordinary session.signal intent; the answer remains streaming and no
    //    agent.cancel frame exists. Focused grid delivery is already the
    //    xterm/raw path and is covered separately.
    await turn.locator(':scope > .cmd-header [data-block-actions]').focus()
    await page.keyboard.press('Control+C')
    await expect
      .poll(async () => (await recorded(page)).signals)
      .toEqual(['interrupt', 'interrupt'])
    expect((await recorded(page)).cancels).toHaveLength(0)
    await fake.waitForState(held.id, 'streaming')
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1)

    // 5. Escape belongs only to the streaming turn. The same Stop seam as
    //    the answer menu emits one agent.cancel; arrived prose survives under
    //    stopped (never failed), the frozen summon closes, and the trapped
    //    command is still running.
    await page.locator(INPUT).focus()
    await page.keyboard.press('Escape')
    await expect.poll(async () => (await recorded(page)).cancels.length).toBe(1)
    await expect(
      turn.locator(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
    ).toHaveText('stopped', {
      timeout: 30_000,
    })
    await expect(body).toContainText(MARKER)
    await expect(turn).not.toHaveAttribute('data-outcome', 'failure')
    await expect(page.locator(INPUT)).toBeHidden({ timeout: 10_000 })
    await expect(page.locator('.pane.active .nocx-freeze-frame')).toHaveCount(0)
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1)

    // 6. The answer overlay remains readable after thaw. Its focused pane
    //    still owns the summon chord, so the command can be asked again
    //    without a pointer click through that overlay.
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
    await expect(modeIndicator(page)).toHaveAttribute('data-target', 'agent', { timeout: 10_000 })
    const NEXT = 'Can I ask again after stopping only that answer?'
    fake.setScript({ chunks: ['Yes. The next answer completed normally.'] })
    await page.locator(INPUT).fill(NEXT)
    await page.keyboard.press('Enter')
    await answerFinished(page, NEXT)

    // A settled-turn Escape is dismiss-only, so the cancel count stays one.
    await page.keyboard.press('Escape')
    await expect(page.locator(INPUT)).toBeHidden({ timeout: 10_000 })
    expect((await recorded(page)).cancels).toHaveLength(1)

    // Finally release the command through its own fixture condition.
    writeFileSync(flagPath, 'go\n')
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(0, { timeout: 30_000 })
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 20_000 })
    await expect(modeIndicator(page)).toHaveAttribute('data-target', 'shell', { timeout: 10_000 })
  })

  /** ONE SCROLLBAR OVER THE FROZEN SCREEN (nocx-qoins).
   *
   *  The owner's photograph: a command fills the pane, the question gesture
   *  freezes the screen and the assistant's panel stands on part of it — and
   *  two vertical bars stood side by side, the frozen frame's own and the
   *  transcript's.
   *
   *  This is measured, never restated from CSS: a box is scrollable when the
   *  engine says it has content past its client box, and the frozen screen is
   *  "reachable" when its last row lands above the panel after the person
   *  scrolls that one box to the end. Nothing here waits on a clock. */
  test('one scrollbar owns the frozen screen while a command fills the pane (nocx-qoins)', async ({
    page,
  }) => {
    test.setTimeout(120_000)
    const FRAME = '.pane.active .nocx-freeze-frame'
    const AREA = '.pane.active .scrollback-area'
    const STACK = '.pane.active .nocx-summon-stack'

    /** Every box inside the active pane that can scroll vertically right now,
     *  named by class so the answer says which one it is. */
    const scrollableBoxes = () =>
      page.evaluate(() => {
        const pane = document.querySelector('.pane.active')
        if (pane === null) return []
        const found: string[] = []
        for (const node of [pane, ...pane.querySelectorAll<HTMLElement>('*')]) {
          const style = getComputedStyle(node)
          if (!/(auto|scroll)/.test(style.overflowY)) continue
          if (node.scrollHeight - node.clientHeight > 1) found.push(node.className)
        }
        return found
      })

    /** Where the frozen screen's last row is, against the panel that stands on
     *  it and the box that is supposed to show it. */
    const frozenGeometry = () =>
      page.evaluate(
        ({ frameSel, areaSel, stackSel }) => {
          const box = (el: Element | null) => {
            if (el === null) return null
            const r = el.getBoundingClientRect()
            return { top: r.top, bottom: r.bottom, height: r.height }
          }
          const frame = document.querySelector(frameSel)
          const rows = frame?.querySelectorAll('.nocx-freeze-frame__row') ?? []
          return {
            frame: box(frame),
            area: box(document.querySelector(areaSel)),
            stack: box(document.querySelector(stackSel)),
            firstRow: box(rows[0] ?? null),
            lastRow: box(rows[rows.length - 1] ?? null),
            rows: rows.length,
          }
        },
        { frameSel: FRAME, areaSel: AREA, stackSel: STACK },
      )

    await recordFrames(page)
    await openApp(page)
    await configureAssistant(page)
    await backToTerminal(page)

    // ── A command that fills the pane and keeps running ──────────────────
    await useTarget(page, 'shell')
    await page.keyboard.type(`sh ${floodPath}`)
    await page.keyboard.press('Enter')
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1, { timeout: 20_000 })
    // The job's own OSC 9 follows its last row on the same byte stream, so
    // "the screen is full" is an ordering fact, not a duration.
    await expect
      .poll(async () => (await recorded(page)).raised.includes(FLOOD_SIGNAL), {
        timeout: 45_000,
        message: 'the filling job never reached the screen (no OSC 9 followed it)',
      })
      .toBe(true)
    await expect(page.locator(INPUT)).toBeHidden()

    // ── The summon, over that screen ─────────────────────────────────────
    // The live rows' own box, before a question changes it: the frozen screen
    // borrows this seat and has to give it back.
    const liveSeat = await page.evaluate(
      () =>
        document.querySelector<HTMLElement>('.pane.active .terminal-live-container')?.style
          .height ?? '',
    )
    expect(liveSeat).not.toBe('')
    await page.locator(GRID).click()
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
    await expect(modeIndicator(page)).toHaveAttribute('data-target', 'agent', { timeout: 10_000 })
    await expect(page.locator(FRAME)).toBeVisible()
    await expect(page.locator(`${FRAME} .nocx-freeze-frame__row`).last()).toBeAttached()

    // THE PREMISE, and without it a single scrollbar would prove nothing: the
    // frozen screen is taller than the room the panel leaves above it, so its
    // bottom rows can only be read by scrolling something.
    const filled = await frozenGeometry()
    expect(filled.firstRow).not.toBeNull()
    expect(filled.lastRow).not.toBeNull()
    expect(filled.stack).not.toBeNull()
    expect(filled.area).not.toBeNull()
    expect(filled.rows).toBeGreaterThan(10)
    // Scroll-invariant: the two rects move together, so their distance is the
    // photograph's own height however the transcript is positioned.
    const photograph = filled.lastRow!.bottom - filled.firstRow!.top
    const roomAboveThePanel = filled.stack!.top - filled.area!.top
    expect(photograph).toBeGreaterThan(roomAboveThePanel)

    // 1. ONE BOX SCROLLS. The frame used to be the second one: a view of the
    //    whole screen squeezed into the room above the panel.
    await expect
      .poll(async () => (await scrollableBoxes()).map((name) => name.split(' ')[0]), {
        timeout: 10_000,
        message: 'the pane still scrolls in more than one box',
      })
      .toEqual(['scrollback-area'])

    // 2. AND EVERY ROW IS STILL REACHABLE through it. Scrolled to the end, the
    //    frozen screen's last row is inside the transcript's box and clear of
    //    the panel — which is exactly what the frame's own scrollbar was for.
    await page.evaluate(() => {
      const area = document.querySelector<HTMLElement>('.pane.active .scrollback-area')
      if (area !== null) area.scrollTop = area.scrollHeight
    })
    await expect
      .poll(
        async () => {
          const now = await frozenGeometry()
          if (now.lastRow === null || now.stack === null || now.area === null) return false
          return now.lastRow.bottom <= now.stack.top + 1 && now.lastRow.top >= now.area.top - 1
        },
        {
          timeout: 10_000,
          message: "the frozen screen's last row never became visible above the panel",
        },
      )
      .toBe(true)

    // 3. AND THE PROGRAM'S OWN ROWS GET THE SEAT BACK. The photograph owned the
    //    box only while the question was up; dismissing it returns the live
    //    height, so the running command owns the pane again.
    await page.locator(INPUT).focus()
    await page.keyboard.press('Escape')
    await expect(page.locator(FRAME)).toHaveCount(0, { timeout: 10_000 })
    await expect
      .poll(
        async () =>
          page.evaluate(
            () =>
              document.querySelector<HTMLElement>('.pane.active .terminal-live-container')?.style
                .height ?? '',
          ),
        { timeout: 10_000, message: 'the frozen screen never gave the live seat back' },
      )
      .toBe(liveSeat)

    // The command is still running under all of it — the freeze is a view, and
    // nothing above resized the program to make room.
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1)
  })

  /** THE WAY BACK INTO A HIDDEN CHAT KEEPS THE KEYBOARD (ALX-3374, review of
   *  PR #1056). The chip is repainted every time the background answer moves —
   *  `thinking` → a count, `thinking` → `error`. A repaint that REPLACED the
   *  button took the person's focus with the old node: they had tabbed onto
   *  it from the running block's controls, the answer finished, and the next
   *  Enter went to the program instead of the chat they were about to open.
   *  Only a real browser can say this, because the activation that has to
   *  survive is the browser's own. */
  test('the chip that brings a hidden chat back keeps the keyboard when the answer ends (ALX-3374)', async ({
    page,
  }) => {
    test.setTimeout(150_000)
    await recordFrames(page)
    await openApp(page)
    await configureAssistant(page)
    // A TAB OF ITS OWN. The specs above leave their command running in the
    // pane they used (the scrollbar test releases it only in afterAll), so this
    // test asks for a fresh shell instead of depending on which ran first.
    await page.locator('[aria-label="New tab"]').click()
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 15_000 })

    // A command that keeps running until this test is done with it.
    await useTarget(page, 'shell')
    await page.keyboard.type(`sh ${chipPath}`)
    await page.keyboard.press('Enter')
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1, { timeout: 20_000 })

    // Summon the drawer and ask, holding the answer open at its last chunk.
    await page.locator(GRID).click()
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
    fake.setScript({ chunks: ['The chip job is ', 'still running.'], holdAfter: 1 })
    const base = fake.requests().length
    const QUESTION = 'Is the chip job still running?'
    await page.locator(INPUT).fill(QUESTION)
    await page.keyboard.press('Enter')
    const held = (await fake.waitForRequests(base + 1)).at(-1)!
    await fake.waitForState(held.id, 'streaming', 30_000)

    // Hide the drawer while the answer is still being written: the chat waits
    // behind the chip, and the terminal has the keyboard again.
    await page.locator(INPUT).focus()
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(page.locator(INPUT)).toBeHidden({ timeout: 10_000 })
    const chip = page.locator('.pane.active .nocx-summon-chip .ui-button')
    await expect(chip).toHaveText('Chat · thinking')
    await expect(chip).toHaveAttribute('data-block-control', 'summon-chat')

    // Reached the way the header promises: Alt+F10 puts the keyboard on the
    // running block's controls, and Shift+Tab steps back past Interrupt onto
    // the chip, which sits first in the group.
    await page.locator(GRID).click()
    await page.keyboard.press('Alt+F10')
    await expect(
      page.locator('.pane.active .cmd-block-running [data-block-control="interrupt"]'),
    ).toBeFocused({ timeout: 10_000 })
    await page.keyboard.press('Shift+Tab')
    await expect(chip).toBeFocused({ timeout: 10_000 })

    // THE NARROW COLUMN (spec §3.4, 390px): the state word is what yields, so
    // `Chat · thinking` reads `Chat` while the fact, the spinner and the
    // control itself stay. Measured from the rendered box, because a rule in a
    // stylesheet is not a product — and measured in BOTH directions, so a
    // one-way flag that never came back would not pass.
    const chipWidthWide = (await chip.boundingBox())!.width
    await page.setViewportSize({ width: 390, height: 900 })
    const suffix = chip.locator('.ui-button__suffix')
    await expect(suffix).toHaveCount(1)
    await expect(suffix).toBeHidden()
    // AND THE ROOM COMES BACK. Hiding a word that was already clipped would
    // free nothing; the compact column exists so the control itself gets
    // narrower and the running command's own words keep their place.
    const chipWidthNarrow = (await chip.boundingBox())!.width
    expect(chipWidthNarrow).toBeLessThan(chipWidthWide - 20)
    await page.setViewportSize({ width: 1280, height: 900 })
    await expect(suffix).toBeVisible()
    expect((await chip.boundingBox())!.width).toBeGreaterThan(chipWidthNarrow + 20)

    // The background answer ends. The chip turns into the count it is...
    fake.release(held.id)
    await expect(chip).toHaveText('Chat · 1', { timeout: 30_000 })
    // ...and the keyboard is still on it: the label, the tone and the glyph
    // changed under the person's fingers, the control did not.
    await expect(chip).toBeFocused()

    // Enter is the browser's own activation of the focused button, and it
    // opens the very drawer the answer was written into.
    await page.keyboard.press('Enter')
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
    await expect(page.locator('.pane.active .nocx-summon-stack')).not.toHaveAttribute(
      'data-concealed',
      'true',
    )

    writeFileSync(chipFlagPath, 'go\n')
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(0, { timeout: 30_000 })
  })
})
