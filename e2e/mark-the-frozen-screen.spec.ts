/**
 * e2e: a line a person selects inside the FROZEN SCREEN of a running command
 * is offered to the question, and the question carries that line (ALX-3353).
 *
 * THE OWNER'S REPORT, on `0.10.0-nightly.202612080828` (darwin/arm64): a vpn
 * command running for 42 minutes, Ctrl+Enter, `Screen frozen while you ask`,
 * `Ask` in the composer. He dragged across one line of the output to put it
 * into the question — and no `Mark` offer appeared, so he retyped the line by
 * hand. The same gesture on a FINISHED block did work, which is the sentence
 * that says where the defect is: the frozen screen and a finished block are
 * two markable surfaces, and only one of them could be selected.
 *
 * WHY IT HAPPENED, in one line, because this file exists to keep it from
 * happening again: the frozen screen is a photograph built from DOM text
 * (`frame/display.ts`) and it is seated INSIDE `.terminal-live-container`, so
 * the pane's live-gesture reads its rows as live cells and cancels the press
 * (`painter/selection-gesture.ts`) — and a cancelled `pointerdown` takes the
 * browser's native selection with it. Nothing highlighted, nothing offered.
 * The unit test beside that gesture asserts the press is left to the browser;
 * this one asserts what a person can do with it.
 *
 * EVERY WAIT IS ON A STATE, NEVER ON A DURATION (AGENTS.md). The fixture holds
 * its command open until this file releases it through its own file, and every
 * observable is one the product produces: the running block, the fixture's
 * OSC 9, the freeze status, the offer, the chip, the turn's own outcome.
 */
import { expect, type Locator, type Page } from '@playwright/test'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import {
  standalone as base,
  answerPermission,
  appReadyForInput,
  ensureAssistantVault,
  bindEndpoint,
  settingsReady,
  promptReady,
  VaultBackend,
} from './harness'
import { readStand } from './stand'
import { FakeOpenAI } from './fake-openai'
import { configurePiHome } from './pi-home'
import { terminalContext, toolResults } from './ask-gesture'

const serverBin = () => readStand().server

const TITLE = '.nocx-tab-title'
const INPUT = '.pane.active .nocx-editor-input'
const GRID = '.pane.active .terminal-live-container'
const RUNNING_BLOCK = '.pane.active .cmd-block.cmd-block-running'
const FREEZE = '.pane.active .nocx-summon-header [role="status"]'
const FRAME = '.pane.active .nocx-freeze-frame'
const FRAME_ROW = '.pane.active .nocx-freeze-frame__row'
const OFFER = '.mark-affordance'
const OFFER_BUTTON = '.mark-affordance .ui-button'
const GRANT_CHIP = '.pane.active [data-control="grant"]'
const SETTINGS_POLICY_NAV = '.ui-grouped-nav__item[data-item="policy"]'

const test = base
const nonce = Date.now().toString(36)

/** The string that exists in exactly one place in this run: on the running
 *  command's screen, put there by a command that has not finished. It is never
 *  typed into a question, so the only route by which it can reach the model is
 *  a read of the frozen screen. */
const MARKER = `NOCX-MARKED-LINE-${nonce}`
/** The OSC 9 the fixture writes AFTER the marker — the ordering signal that
 *  says the marker is already on the grid. Never a delay. */
const READY = `frozen-mark-ready-${nonce}`

let backend: VaultBackend
let fake: FakeOpenAI
let endpoint: { port: number; token: string }
let fixtureDir = ''
let runningPath = ''
let releasePath = ''

test.beforeAll(async () => {
  fake = new FakeOpenAI()
  await fake.start()
  const root = mkdtempSync(join(tmpdir(), 'nocx-alx3353-e2e-'))
  backend = new VaultBackend(serverBin(), { root })
  endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))

  fixtureDir = mkdtempSync(join(tmpdir(), 'nocx-alx3353-job-'))
  runningPath = join(fixtureDir, 'running-job.sh')
  releasePath = join(fixtureDir, 'release')
  // AND ITS SCREEN IS FULL, which is the shape the owner's `mtsvpn` had and
  // the shape a row mark needs: a frozen screen whose rows do not fill the
  // grid is a photograph of a few lines, and the assistant's panel covers all
  // of it (`_syncFrozenScreenBox` gives up exactly the part the stack stands
  // on). The clear and the cursor home mean the first printed row is absolute
  // row zero, so the frame's own row index is the row session.read answers
  // with — the mark's window and the read's coordinates are the same number
  // and this spec can assert it. The marker sits in the middle of the screen,
  // above the panel the person types into.
  writeFileSync(
    runningPath,
    [
      `printf '\\033[2J\\033[H'`,
      `cols=$(stty size | cut -d' ' -f2)`,
      `i=1; while [ "$i" -le 20 ]; do`,
      `  if [ "$i" -eq 6 ]; then printf 'LINE %02d %s\\r\\n' "$i" '${MARKER}';`,
      `  else printf 'LINE %02d CSTP keepalive 10s\\r\\n' "$i"; fi`,
      `  i=$((i+1));`,
      `done`,
      `pad=$(printf '%*s' "$cols" '' | tr ' ' '#')`,
      `printf '%s' "$pad"`,
      `printf '\\033]9;%s\\007' '${READY}'`,
      `while [ ! -e '${releasePath}' ]; do sleep 0.1; done`,
      'exit 0',
      '',
    ].join('\n'),
  )
})

test.beforeEach(() => rmSync(releasePath, { force: true }))

test.afterAll(async () => {
  writeFileSync(releasePath, 'release\n')
  backend?.stop()
  await fake?.stop()
})

interface SpecRecord {
  raised: string[]
  /** What the renderer put into `agent.ask`: the attachment and its spans. */
  attached: { itemId?: string; start?: number; count?: number; automatic?: boolean }[][]
}
declare global {
  interface Window {
    __nocxMarkFrozenSpec?: SpecRecord
  }
}

async function recordFrames(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const rec: SpecRecord = { raised: [], attached: [] }
    window.__nocxMarkFrozenSpec = rec
    const send = WebSocket.prototype.send
    WebSocket.prototype.send = function (this: WebSocket, data: unknown) {
      if (typeof data === 'string') {
        try {
          const msg = JSON.parse(data) as {
            method?: string
            params?: { body?: string; attachedContent?: SpecRecord['attached'][number] }
          }
          if (msg.method === 'notify.raise' && typeof msg.params?.body === 'string') {
            rec.raised.push(msg.params.body)
          }
          if (msg.method === 'agent.ask' && Array.isArray(msg.params?.attachedContent)) {
            rec.attached.push(msg.params.attachedContent)
          }
        } catch {
          // Not ours; the data plane is binary and never lands here.
        }
      }
      return send.call(this, data as string)
    }
  })
}

async function recorded(page: Page): Promise<SpecRecord> {
  return page.evaluate(() => window.__nocxMarkFrozenSpec ?? { raised: [], attached: [] })
}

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

async function openApp(page: Page): Promise<void> {
  await recordFrames(page)
  await bindEndpoint(page, endpoint)
  await page.goto('/')
  await expect(page.locator(TITLE).first()).not.toHaveText('', { timeout: 15_000 })
  await appReadyForInput(page)
  await ensureAssistantVault(page, endpoint, `vault-pass-${nonce}`)
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await page.locator(SETTINGS_POLICY_NAV).click()
  // Screen reads through the same policy page a person uses: this spec is
  // about the span reaching the model, not about the approval prompt.
  await answerPermission(page, 'observe', 'Allowed')
  await page.locator(TITLE).first().click()
  await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
  await promptReady(page)
}

/** A REAL DRAG across one row of a surface, made with the mouse a person has:
 *  a synthetic Range would skip the very step this spec is about — the press
 *  whose default action starts the browser's selection. */
async function dragAcrossRow(row: Locator): Promise<void> {
  // THE LINE HAS TO BE ON SCREEN BEFORE IT CAN BE DRAGGED (nocx-qoins). The
  // frozen screen is taller than the room above the panel, so the transcript
  // scrolls it instead of clipping it, and after the summon its first rows sit
  // above the transcript's top edge. The running block's header pins at that
  // edge (measured: header 32px at the top of `.scrollback-area`, row 5 at y=49
  // while the area begins at y=53), so a press on those rows is the header's,
  // and no selection starts. A person scrolls to the line they mean before
  // dragging it; this is that step, and where the whole screen fits the
  // transcript has nothing to scroll and this moves nothing.
  await row.evaluate((el) => el.scrollIntoView({ block: 'center' }))
  const box = await row.boundingBox()
  expect(box, 'the row to select has no box to drag across').not.toBeNull()
  const y = box!.y + box!.height / 2
  const page = row.page()
  await page.mouse.move(box!.x + 2, y)
  await page.mouse.down()
  await page.mouse.move(box!.x + Math.min(box!.width - 4, 180), y, { steps: 12 })
  await page.mouse.up()
}

/** The frozen screen of a running command, up and in Ask — the state the owner
 *  was in when he tried to mark a line. */
async function summonOverRunningCommand(page: Page): Promise<void> {
  await useTarget(page, 'shell')
  await page.keyboard.type(`sh '${runningPath}'`)
  await page.keyboard.press('Enter')
  await expect(page.locator(RUNNING_BLOCK)).toHaveCount(1, { timeout: 20_000 })
  await expect
    .poll(async () => (await recorded(page)).raised.includes(READY), {
      timeout: 45_000,
      message: 'the running fixture never painted its screen (no OSC 9 followed the marker)',
    })
    .toBe(true)

  // Pressed where a person presses it: on the grid, which holds the keyboard
  // while a command runs.
  await page.locator(GRID).click()
  await page.keyboard.press('ControlOrMeta+Enter')
  await expect(page.locator(FREEZE)).toBeVisible({ timeout: 15_000 })
  await expect(page.locator(FRAME)).toBeVisible({ timeout: 10_000 })
  await expect(modeIndicator(page)).toHaveAttribute('data-target', 'agent', { timeout: 10_000 })
}

/** The frame row the marked text is on, and its index inside the frame — the
 *  span the product hands the model. */
async function markerRow(page: Page): Promise<{ row: Locator; index: number }> {
  const index = await page.evaluate((marker) => {
    const rows = Array.from(document.querySelectorAll<HTMLElement>('.nocx-freeze-frame__row'))
    return rows.findIndex((row) => (row.textContent ?? '').includes(marker))
  }, MARKER)
  expect(index, 'the marker is not on the frozen screen').toBeGreaterThanOrEqual(0)
  return { row: page.locator(FRAME_ROW).nth(index), index }
}

function answerBlock(page: Page, question: string) {
  return page.locator('.pane.active .cmd-block').filter({ hasText: question }).last()
}

/** The answer is derived from what the product actually sent, so it can only
 *  name the line if the tool result carried it. */
function answerFromTheToolResult(body: string): string[] {
  return toolResults(body).join('\n').includes(MARKER)
    ? ['The line says ', MARKER, '.']
    : ['I could not see the frozen screen.']
}

test.describe('marking a line of the frozen screen (ALX-3353)', () => {
  test.use({ viewport: { width: 1600, height: 900 } })

  test('a drag over a frozen row offers the line, and the question carries it', async ({
    page,
  }) => {
    test.setTimeout(180_000)
    await openApp(page)
    await summonOverRunningCommand(page)

    const { row, index } = await markerRow(page)
    await dragAcrossRow(row)

    // THE SENTENCE THE OWNER COULD NOT SAY: the line he dragged across is
    // offered to the question.
    const offer = page.locator(OFFER_BUTTON)
    await expect(offer, 'the frozen screen offered no way to mark the line').toBeVisible({
      timeout: 10_000,
    })
    await expect(offer, 'the offer names a different span than the line dragged').toHaveText(
      'Mark 1 line',
    )
    await offer.click()
    await expect(page.locator(GRANT_CHIP)).toHaveText('Marked · 1')

    const itemId = await page.evaluate(
      () =>
        document
          .querySelector('.pane.active .cmd-block.cmd-block-running')
          ?.getAttribute('data-entry-id') ?? '',
    )
    expect(itemId, 'the running block carries no item id').not.toBe('')

    // The question travels with the span as the facts, and the model reads
    // that span back. The tool call names only the item — the product applies
    // the mark's own window (`applyMarkedWindow`), which is what a model that
    // was told "start/count" may also legitimately pass.
    fake.setScript({ chunks: [], toolCalls: [{ name: 'session.read', arguments: { id: itemId } }] })
    fake.setScript({ chunks: (body: string) => answerFromTheToolResult(body) })

    const QUESTION = 'What does this line mean?'
    expect(QUESTION).not.toContain(MARKER)
    const before = fake.requests().length
    await page.locator(INPUT).fill(QUESTION)
    await page.keyboard.press('Enter')
    await expect(answerBlock(page, QUESTION), 'the question never finished').toHaveAttribute(
      'data-outcome',
      'success',
      { timeout: 60_000 },
    )
    await expect(answerBlock(page, QUESTION)).toContainText(MARKER)

    const requests = await fake.waitForRequests(before + 2, 60_000)
    const bodies = requests
      .map((request) => request.body)
      .filter((body) => body.includes('"messages"'))
    expect(bodies.length).toBeGreaterThanOrEqual(2)
    expect(
      terminalContext(bodies[0]),
      'the turn facts did not name the line the person marked',
    ).toContain(`- id: ${itemId}; state: running; start: ${index}; count: 1`)
    expect(
      toolResults(bodies[bodies.length - 1]).join('\n'),
      'the read of the frozen screen did not carry the marked line',
    ).toContain(MARKER)

    // And the ask the renderer actually sent names one attachment with that
    // span — not the whole screen with a row count the model has to guess.
    const asks = (await recorded(page)).attached
    expect(asks.length, 'the question was not sent as an ask').toBeGreaterThan(0)
    const sent = asks[asks.length - 1]
    expect(sent).toHaveLength(1)
    expect(sent[0]).toMatchObject({ itemId, start: index, count: 1 })

    writeFileSync(releasePath, 'release\n')
    await expect(page.locator(RUNNING_BLOCK)).toHaveCount(0, { timeout: 30_000 })
  })

  test('the same drag over a finished block still offers it (the control)', async ({ page }) => {
    test.setTimeout(180_000)
    await openApp(page)
    await useTarget(page, 'shell')
    const COMPLETED = `completed-${nonce}`
    await page.keyboard.type(`printf '%s\\n' '${COMPLETED}' 'second line' 'third line'`)
    await page.keyboard.press('Enter')
    const block = page
      .locator('.pane.active .cmd-block:not(.cmd-block-running)', { hasText: COMPLETED })
      .first()
    await expect(block).toBeVisible({ timeout: 20_000 })
    const row = block.locator('.cmd-output .term-grid-row').first()
    await expect(row).toBeVisible({ timeout: 15_000 })
    await useTarget(page, 'agent')

    await dragAcrossRow(row)
    const offer = page.locator(OFFER_BUTTON)
    await expect(offer, 'a finished block stopped offering its selection').toBeVisible({
      timeout: 10_000,
    })
    await offer.click()
    await expect(page.locator(GRANT_CHIP)).toHaveText('Marked · 1')
  })

  test('a drag made in Run offers nothing until the target changes to Ask', async ({ page }) => {
    test.setTimeout(180_000)
    await openApp(page)
    await useTarget(page, 'shell')
    const COMPLETED = `run-then-ask-${nonce}`
    await page.keyboard.type(`printf '%s\\n' '${COMPLETED}' 'another line'`)
    await page.keyboard.press('Enter')
    const block = page
      .locator('.pane.active .cmd-block:not(.cmd-block-running)', { hasText: COMPLETED })
      .first()
    await expect(block).toBeVisible({ timeout: 20_000 })
    const row = block.locator('.cmd-output .term-grid-row').first()
    await expect(row).toBeVisible({ timeout: 15_000 })
    await expect(modeIndicator(page)).toHaveAttribute('data-target', 'shell')

    // In Run the selection is ordinary selectable text and nothing is offered
    // (nocx-a7mw7.5): a target that routes to the shell has no question to put
    // it in.
    await page.locator(INPUT).click()
    await dragAcrossRow(row)
    await expect(page.locator(OFFER), 'Run offered a mark a shell cannot use').toBeHidden()

    // The same selection, the target changed by the real chord — no second
    // selection event (nocx-a7mw7.6). Pressed with the focus wherever the
    // press left it: a real mouse press on a block takes the keyboard off the
    // composer in both engines, and the chord is the pane's, not the editor's.
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(modeIndicator(page)).toHaveAttribute('data-target', 'agent', { timeout: 10_000 })
    await expect(
      page.locator(OFFER_BUTTON),
      'the offer did not appear over the selection the person already made',
    ).toBeVisible({ timeout: 10_000 })
  })
})
