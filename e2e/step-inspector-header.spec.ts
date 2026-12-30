/**
 * e2e: the step inspector's header survives a title it did not write
 * (nocx-gqsk9, ALX-3352).
 *
 * WHAT THIS FILE IS FOR. The inspector's title is now the tool call's own
 * sentence — `Read session · <the pane's name>` — and the panel it heads is
 * 240–420px wide and user-resizable. The title used to be `flex: 0 0 auto`
 * with no `min-width: 0` and no ellipsis, so a long one set the header's floor
 * and pushed the close button past the panel's right edge, where it was
 * clipped and unreachable: a person could open the panel and have no way to
 * close it with the control that says so.
 *
 * WHY THE BROWSER AND NOT THE UNIT SUITE. jsdom applies no stylesheet and
 * lays nothing out, so the rule can be asserted there only as text. The defect
 * is geometry — `right` edges — and only a laid-out page can report it.
 *
 * THE TITLE IS LONG BECAUSE A PERSON MADE IT SO. A session is named by its
 * pane, and a pane's name is whatever the person typed into Rename — the same
 * dialog tab-decoration.spec.ts drives. A 200-character name with no spaces
 * is the worst honest case: nothing to wrap at, nothing to break on.
 *
 * NOTHING HERE WAITS OUT A DURATION. The synchronisation point is the answer's
 * `data-outcome`, the run's terminal state, so the call has happened and the
 * row exists; then the row is clicked and the panel measured.
 */
import { expect, type Page } from '@playwright/test'
import { mkdtempSync } from 'node:fs'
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
import { configurePiHome, readScreenTool } from './pi-home'

const serverBin = () => readStand().server

const TITLE = '.nocx-tab-title'
const INPUT = '.pane.active .nocx-editor-input'
const SETTINGS_POLICY_NAV = '.ui-grouped-nav__item[data-item="policy"]'
const TAB = '.nocx-tab'
const MENU_ITEM = '.ui-context-menu__item'

const test = base

let backend: VaultBackend
let fake: FakeOpenAI
let endpoint: { port: number; token: string }

test.beforeAll(async () => {
  fake = new FakeOpenAI()
  await fake.start()
  const root = mkdtempSync(join(tmpdir(), 'nocx-gqsk9-e2e-'))
  backend = new VaultBackend(serverBin(), { root })
  endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))
})

test.afterAll(async () => {
  backend?.stop()
  await fake?.stop()
})

async function openApp(page: Page): Promise<void> {
  await bindEndpoint(page, endpoint)
  await page.goto('/')
  await expect(page.locator(TITLE).first()).not.toHaveText('', { timeout: 15_000 })
  await appReadyForInput(page)
  await ensureAssistantVault(page, endpoint, 'vault-pass-step-inspector')
  await page.locator(TITLE).first().click()
}

async function openSettings(page: Page, navSelector: string): Promise<void> {
  await page.keyboard.press('ControlOrMeta+,')
  await settingsReady(page)
  await page.locator(navSelector).click()
}

async function askFromPrompt(page: Page, question: string): Promise<void> {
  const input = page.locator(INPUT)
  await input.click()
  const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
  if ((await indicator.getAttribute('data-target')) !== 'agent') {
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(indicator).toHaveAttribute('data-target', 'agent', { timeout: 10_000 })
  }
  await input.fill(question)
  await page.keyboard.press('Enter')
}

/** Rename the tab through the surface a person uses: its own menu, then the
 *  name-and-colour dialog. The pane's name is what a session is CALLED
 *  (tool-call-title.ts reads it from here), so this is how a long step title
 *  is produced by a user action rather than by a fixture. */
async function renameTab(page: Page, name: string): Promise<void> {
  await page.locator(TAB).first().click({ button: 'right' })
  await expect(page.locator(MENU_ITEM).first()).toBeVisible({ timeout: 10_000 })
  await page.locator(MENU_ITEM, { hasText: 'Rename' }).first().click()
  const panel = page.locator('dialog[open] .nocx-dialog__panel')
  const field = panel.locator('.ui-text-field__input')
  await expect(field).toBeVisible({ timeout: 10_000 })
  await field.fill(name)
  await panel.locator('button', { hasText: 'Save' }).click()
  await expect(page.locator(TITLE).first()).toHaveText(name, { timeout: 10_000 })
}

test.describe('the step inspector’s header keeps its close button (nocx-gqsk9)', () => {
  // 240px is the sidebar's own width in the suite's reset document, and it is
  // the narrow case the rule exists for.
  test.use({ viewport: { width: 1280, height: 900 } })

  test('a 200-character title ellipsises and the close button stays inside the panel', async ({
    page,
  }) => {
    await openApp(page)
    await openSettings(page, SETTINGS_POLICY_NAV)
    // The same page the assistant's spec answers, so this spec cannot pass
    // because a different control happened to be in reach.
    await page.locator(SETTINGS_POLICY_NAV).click()
    await answerPermission(page, 'observe', 'Allowed')
    await page.locator(TITLE).first().click()
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })

    // A name with no spaces to wrap at: the harder of the two honest cases.
    const LONG_NAME = `session-${'x'.repeat(192)}`
    await renameTab(page, LONG_NAME)

    // A real tool-calling run is two model responses: the proposal, then the
    // answer written from the result.
    fake.setScript({ chunks: [], toolCalls: readScreenTool })
    fake.setScript({ chunks: ['Nothing on the screen.'] })
    const QUESTION = 'What is on my screen?'
    await askFromPrompt(page, QUESTION)

    const turn = page.locator('.cmd-block').filter({ hasText: QUESTION })
    await expect(turn).toHaveAttribute('data-outcome', 'success', { timeout: 30_000 })

    // THE ROW THE PERSON CLICKS: the call's own step, whose sentence is
    // `Read session · <the long name>`.
    const call = turn.locator(':scope > .cmd-children > .cmd-block[data-block-kind="tool"]')
    await expect(call.locator('.cmd-step-trigger')).toHaveCount(1)
    await call.locator('.cmd-step-trigger').click()

    const header = page.locator('#sidebar .ui-sidebar-view__header')
    const heading = header.locator('h2')
    const close = header.getByRole('button', { name: 'Close inspector' })
    await expect(heading).toBeVisible({ timeout: 10_000 })
    await expect(heading).toHaveText(`Read session · ${LONG_NAME}`)

    // The title is the part that gives way, and it says so: one line, cut
    // with an ellipsis rather than wrapped or spilled.
    expect(await heading.evaluate((el) => getComputedStyle(el).textOverflow)).toBe('ellipsis')
    expect(await heading.evaluate((el) => getComputedStyle(el).whiteSpace)).toBe('nowrap')
    expect(await heading.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true)

    const headingBox = (await heading.boundingBox())!
    const closeBox = (await close.boundingBox())!
    const headerBox = (await header.boundingBox())!
    // The defect itself: the cross must not be pushed past the panel's edge,
    // and the title must end before the cross begins.
    expect(headingBox.x + headingBox.width).toBeLessThanOrEqual(closeBox.x + 0.5)
    expect(closeBox.x + closeBox.width).toBeLessThanOrEqual(headerBox.x + headerBox.width + 0.5)

    // And it still does what it says: the click closes the INSPECTOR.
    //
    // `#sidebar` then falls back to the view it was showing before, and that
    // view has a `.ui-sidebar-view__header` of its own — so "the header is
    // gone" is a claim about the shell and was false the moment the panel had
    // anything to fall back to. What the click must take away is the
    // inspector's own surface: its close control, its sections, and the kind
    // badge only this panel places.
    await close.click()
    await expect(heading.filter({ hasText: LONG_NAME })).toHaveCount(0, { timeout: 10_000 })
    await expect(header.locator('.ui-tabs')).toHaveCount(0)
    await expect(page.locator('#sidebar .ui-sidebar-view__leading')).toHaveCount(0)
  })
})
