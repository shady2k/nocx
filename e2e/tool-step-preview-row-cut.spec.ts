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
 */
import { expect, type Page } from '@playwright/test'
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

  test('draws the ellipsis the row asks for, and keeps the whole result in the step', async ({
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

    // WHAT THE ROW DOES WITH THE TEXT IT WAS GIVEN: the prefix is wider than
    // the box CSS gave it, so the box overflows and the declared ellipsis is
    // what a person sees. A wire bound shorter than the row fails here by
    // construction — nothing overflows, and the box ends on a character.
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
    expect(cut.textOverflow).toBe('ellipsis')
    expect(cut.whiteSpace).toBe('nowrap')
    expect(cut.clientWidth).toBeGreaterThan(0)
    expect(cut.scrollWidth).toBeGreaterThan(cut.clientWidth)
    // The glyph belongs to the row, not to the wire.
    expect(cut.text).not.toContain('…')

    await page.screenshot({ path: `test-results/tool-step-preview-${nonce}.png`, fullPage: true })

    // AND THE WHOLE RESULT IS STILL ONE GESTURE AWAY: opening the step reads
    // the recorded body, whose tail never fitted in the preview.
    await toolRow.locator('.cmd-step-trigger').click()
    const inspector = page.locator('.ui-sidebar-view')
    await expect(inspector).toBeVisible({ timeout: 15_000 })
    const result = inspector.locator('.ui-code-block').filter({ hasText: TAIL })
    await expect(result).toBeVisible({ timeout: 15_000 })
    const shown = await result.innerText()
    expect([...shown].length).toBeGreaterThan([...cut.text].length)
  })
})
