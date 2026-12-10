/**
 * e2e: a tool step's preview is cut by its ROW, with the ellipsis the
 * stylesheet draws, and never by the wire mid-word (nocx-gqsk9.1).
 *
 * WHAT WAS WRONG, and why this is a browser check rather than a Go one. The
 * preview is a bounded prefix of the result (`content.StepPreviewRunes`,
 * internal/content/action_summary.go), and `.cmd-tool-preview` already asked
 * CSS to cut what does not fit (`overflow: hidden; text-overflow: ellipsis;
 * white-space: nowrap`, command-block-frame.css). CSS can only draw that
 * ellipsis where the text is WIDER than its box: at 96 code points the prefix
 * was shorter than a desktop row, so nothing overflowed, the box ended at the
 * 96th character — mid-word, with empty space beside it — and the row never
 * got the chance to cut. Go can prove which code points crossed the wire; only
 * a laid-out row can prove where the text stopped on screen, so the assertion
 * here is geometry (`scrollWidth` against `clientWidth`) and not a reading of
 * the stylesheet.
 *
 * THE FIXTURE IS LONGER THAN BOTH CUTS. `BODY` is ~420 characters, so it
 * outruns the wire's 256 code points and is far wider than this viewport's
 * row. `TAIL` sits after both cuts, so its presence is evidence about where a
 * person can read the text: not in the preview, where a row ends a line, but
 * in the step the person opens, which reads the recorded result itself.
 *
 * THE WIRE DRAWS NO GLYPH. `…` is a display fact, so the prefix that crossed
 * the wire must not carry one; the ellipsis a person sees is CSS's.
 *
 * THE WINDOW IS NOT THE ROW. The first version of this check measured only a
 * 1320 px window, and a review found the hole in it: `.cmd-step-title` takes
 * its width from the pane, so one pane on a 2560 px window made the cell
 * wider than the 256-code-point prefix again — no overflow, no ellipsis, and
 * the wire silently the cut once more (ALX-3362). The cell therefore stops at
 * the step row's own width (`--step-row-max-width`), and this spec measures
 * both: the desktop window and one pane at 2560 px. It also checks the narrow
 * container-query layout, where a long preview must not push the status group
 * out of the row.
 */
import { expect, type Locator, type Page } from '@playwright/test'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import {
  standalone as base,
  answerPermission,
  bindEndpoint,
  ensureAssistantVault,
  settingsReady,
  VaultBackend,
} from './harness'
import { readStand } from './stand'
import { configurePiHome } from './pi-home'
import { FakeOpenAI } from './fake-openai'
import { toolResults } from './ask-gesture'

const test = base
const nonce = Date.now().toString(36)
const TITLE = '.nocx-tab-title'
const INPUT = '.pane.active .nocx-editor-input'
const QUESTION = `Read the log file for me, ${nonce}.`

/** Past the wire's bound (256 code points) and past a desktop row's width. */
const TAIL = `END-OF-THE-RESULT-${nonce}`
const BODY = `${'0123456789'.repeat(40)} ${TAIL}\n`
const FILE = 'r.log'

let backend: VaultBackend
let target = ''
let fake: FakeOpenAI
let endpoint: { port: number; token: string }

test.beforeAll(async () => {
  fake = new FakeOpenAI()
  await fake.start()
  const root = mkdtempSync(join(tmpdir(), 'pv-'))
  backend = new VaultBackend(readStand().server, { root })
  endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))
  // The shell starts in the isolated home (resolveCwd falls back to it), and
  // that is where the pane's own reader is pointed.
  target = join(backend.isolatedHome, FILE)
  writeFileSync(target, BODY)
})

test.afterAll(async () => {
  backend?.stop()
  await fake?.stop()
})

async function openApp(page: Page): Promise<void> {
  await bindEndpoint(page, endpoint)
  await page.goto('/')
  await expect(page.locator(TITLE).first()).not.toHaveText('', { timeout: 15_000 })
}

async function configureAssistant(page: Page): Promise<void> {
  await ensureAssistantVault(page, endpoint, `vault-pass-${nonce}`)
  await page.locator(TITLE).first().click()
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await page.locator('.ui-grouped-nav__item[data-item="policy"]').click()
  // Reading a file is `observe`. Answering the row here is what makes the run
  // deterministic: a default of "ask" would put a dialog in front of the tool
  // call and this spec measures the row, not the permission prompt.
  await answerPermission(page, 'observe', 'Allowed')

  await page.locator(TITLE).first().click()
  await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
}

async function askFromPrompt(page: Page): Promise<void> {
  const input = page.locator(INPUT)
  await input.click()
  const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
  if ((await indicator.getAttribute('data-target')) !== 'agent') {
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(indicator).toHaveAttribute('data-target', 'agent', { timeout: 10_000 })
  }
  await input.fill(QUESTION)
  await page.keyboard.press('Enter')
}

test.describe('a tool step preview is cut by the row (nocx-gqsk9.1)', () => {
  test.use({ viewport: { width: 1320, height: 900 } })
  test.setTimeout(120_000)

  test('draws the ellipsis the row asks for at every width, and keeps the whole result in the step', async ({
    page,
  }) => {
    await openApp(page)
    await configureAssistant(page)

    fake.setScript({
      chunks: [],
      toolCalls: [{ name: 'files.read', id: 'call_read_long', arguments: { path: target } }],
    })
    fake.setScript({ chunks: [`I read ${FILE}.`] })

    const before = fake.requests().length
    await askFromPrompt(page)
    const requests = await fake.waitForRequests(before + 2)
    const delivered = toolResults(requests[before + 1].body).join('\n')
    expect(delivered).toContain(TAIL)
    const turn = page.locator('.pane.active .cmd-block').filter({ hasText: QUESTION }).first()
    await expect(turn).toHaveAttribute('data-outcome', 'success', { timeout: 30_000 })

    const toolRow = turn
      .locator(':scope > .cmd-children > .cmd-block[data-block-kind="tool"]')
      .first()
    await expect(toolRow).toHaveAttribute('data-tool', 'files.read')
    await expect(toolRow).toHaveAttribute('data-tool-outcome', 'success', { timeout: 30_000 })
    const preview = toolRow.locator('.cmd-tool-preview')
    await expect(preview).toBeVisible()

    // THE DESKTOP WINDOW. What the row does with the text it was given: the
    // prefix is wider than the cell CSS gave it, so the cell overflows and
    // the declared ellipsis is what a person sees. A wire bound shorter than
    // the row fails here by construction — nothing overflows, and the box
    // ends on a character.
    const desktop = await assertTheRowCuts(preview, 'at 1320 px')
    await page.screenshot({
      path: `test-results/tool-step-preview-1320-${nonce}.png`,
      fullPage: true,
    })

    // ONE PANE ON A WIDE WINDOW. The cell must stop at the step row's own
    // width (`--step-row-max-width`) rather than grow with the pane: a cell
    // that took the whole window would hand a 1378 px prefix a 2000 px box,
    // the ellipsis would never be drawn, and the wire's 256 code points would
    // be the visible cut again (ALX-3362).
    await page.setViewportSize({ width: 2560, height: 900 })
    await expect(page.locator('.pane:visible')).toHaveCount(1)
    const wide = await assertTheRowCuts(preview, 'one pane at 2560 px')
    const cap = await preview.evaluate((el) => getComputedStyle(el).maxInlineSize)
    expect(cap, 'the cell carries its own width cap').not.toBe('none')
    // The cap is what keeps the cell under the text, so the overflow above is
    // the row's cut and not the pane's edge.
    expect(parseFloat(cap), `cap ${cap} against ${wide.scrollWidth} px of text`).toBeLessThan(
      wide.scrollWidth,
    )
    await page.screenshot({
      path: `test-results/tool-step-preview-2560-${nonce}.png`,
      fullPage: true,
    })

    // THE NARROW LAYOUT, where the container query moves the status group to
    // its own row. A capped preview must neither push that group out of the
    // block nor overflow the row horizontally.
    await page.setViewportSize({ width: 720, height: 900 })
    const right = toolRow.locator(':scope > .cmd-header > .cmd-header-right')
    await expect(right).toBeVisible()
    const rowOverflow = await toolRow
      .locator('.cmd-step-title')
      .evaluate((el) => el.scrollWidth - el.clientWidth)
    expect(rowOverflow, 'the step row does not overflow horizontally').toBeLessThanOrEqual(1)
    const [blockBox, rightBox] = await Promise.all([toolRow.boundingBox(), right.boundingBox()])
    expect(blockBox, 'the tool row is laid out').not.toBeNull()
    expect(rightBox, 'the status group is laid out').not.toBeNull()
    expect(rightBox!.x + rightBox!.width).toBeLessThanOrEqual(blockBox!.x + blockBox!.width + 1)

    // AND THE WHOLE RESULT IS STILL ONE GESTURE AWAY: opening the step and
    // reading its `Result` section reads the recorded body, whose tail never
    // fitted in the preview.
    //
    // THE RESULT LIVES BEHIND ITS OWN TAB (nocx-gqsk9). The inspector opens on
    // `Summary` — what happened, and why when a result is missing — and the
    // body is on `Result`, so the body is read through the section a person
    // selects, the same way the command's output is (block-header-column.spec.ts).
    // This spec used to demand the body from whichever tab happened to be
    // showing, which it never set: the step's tabs landed before the
    // assertion and the assertion was green only where the shard did not run
    // it (nocx-qoins.1).
    await toolRow.locator('.cmd-step-trigger').click()
    const inspector = page.locator('.ui-sidebar-view')
    await expect(inspector).toBeVisible({ timeout: 15_000 })
    await inspector.getByRole('tab', { name: 'Result' }).click()
    const result = inspector.locator('#ui-tabpanel-result .ui-code-block').filter({ hasText: TAIL })
    await expect(result).toBeVisible({ timeout: 15_000 })
    const shown = await result.innerText()
    expect([...shown].length).toBeGreaterThan([...desktop.text].length)
  })
})

interface PreviewCut {
  text: string
  clientWidth: number
  scrollWidth: number
  textOverflow: string
  whiteSpace: string
}

/** Assert that the row, not the wire, decided where this preview ends. */
async function assertTheRowCuts(preview: Locator, where: string): Promise<PreviewCut> {
  const cut = await preview.evaluate((el) => {
    const style = getComputedStyle(el)
    return {
      text: el.textContent ?? '',
      clientWidth: el.clientWidth,
      scrollWidth: el.scrollWidth,
      textOverflow: style.textOverflow,
      whiteSpace: style.whiteSpace,
    }
  })
  expect(cut.textOverflow, `text-overflow ${where}`).toBe('ellipsis')
  expect(cut.whiteSpace, `white-space ${where}`).toBe('nowrap')
  expect(cut.clientWidth, `a laid-out cell ${where}`).toBeGreaterThan(0)
  expect(cut.scrollWidth, `the text overflows its cell ${where}`).toBeGreaterThan(cut.clientWidth)
  // The glyph belongs to the row, not to the wire.
  expect(cut.text, `no wire glyph ${where}`).not.toContain('…')
  return cut
}
