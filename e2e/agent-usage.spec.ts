/** Real pi reports provider usage; the run keeps it through a backend restart. */
import { expect, type Locator, type Page } from '@playwright/test'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  standalone as test,
  appReadyForInput,
  bindEndpoint,
  ensureAssistantVault,
  VaultBackend,
} from './harness'
import { FakeOpenAI } from './fake-openai'
import { configurePiHome } from './pi-home'
import { readStand } from './stand'

const INPUT = '.pane.active .nocx-editor-input'
const USAGE = '.cmd-agent-usage'

function turn(page: Page, question: string) {
  return page
    .locator('.pane.active .cmd-block[data-block-kind="ask"]')
    .filter({ hasText: question })
}

async function ask(page: Page, question: string): Promise<void> {
  const input = page.locator(INPUT)
  await input.click()
  const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
  if ((await indicator.getAttribute('data-target')) !== 'agent') {
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(indicator).toHaveAttribute('data-target', 'agent')
  }
  await input.fill(question)
  await page.keyboard.press('Enter')
  await expect(turn(page, question)).toHaveAttribute('data-outcome', 'success', {
    timeout: 30_000,
  })
}

const cases = [
  {
    name: 'pi token counts remain visible after a backend restart',
    answer: 'The counted answer.',
    usage: {
      prompt_tokens: 144,
      completion_tokens: 27,
      total_tokens: 171,
      prompt_tokens_details: { cached_tokens: 40 },
    },
    expected: '104 input · 27 output · 40 from cache',
  },
  {
    name: 'an answer whose provider stated no usage shows none, live and after restart',
    answer: 'The provider omitted usage.',
    usage: undefined,
    expected: null,
  },
]

async function expectUsage(block: Locator, expected: string | null): Promise<void> {
  if (expected === null) {
    await expect(block.locator(USAGE)).toHaveCount(0)
    return
  }
  await expect(block.locator(USAGE)).toHaveText(expected)
}

for (const scenario of cases) {
  test(scenario.name, async ({ page }) => {
    const fake = new FakeOpenAI()
    await fake.start()
    const root = mkdtempSync(join(tmpdir(), 'nocx-agent-usage-'))
    const backend = new VaultBackend(readStand().server, { root })
    const password = 'usage-e2e-vault-password'
    let endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))
    const question = 'How many tokens did this answer use?'
    try {
      await bindEndpoint(page, endpoint)
      await page.goto('/')
      await appReadyForInput(page)
      await ensureAssistantVault(page, endpoint, password)
      await page.locator('.nocx-tab-title').first().click()

      // OpenAI prompt tokens include cache reads. Pi separates the uncached input.
      // Pi 1.5.2 fills zeros when the provider omits usage; the pi connector reads
      // all-zero usage as not stated, so the block shows no usage at all.
      fake.setScript({ chunks: [scenario.answer], usage: scenario.usage })
      await ask(page, question)
      await expect(turn(page, question)).toContainText(scenario.answer)
      await expectUsage(turn(page, question), scenario.expected)

      endpoint = await backend.restart()
      await bindEndpoint(page, endpoint)
      await page.reload()
      await appReadyForInput(page)
      await ensureAssistantVault(page, endpoint, password)
      await page.locator('.nocx-tab-title').first().click()
      await expect(turn(page, question)).toHaveAttribute('data-restored', 'true')
      await expect(turn(page, question)).toContainText(scenario.answer)
      await expectUsage(turn(page, question), scenario.expected)
    } finally {
      await backend.stop()
      await fake.stop()
    }
  })
}

test('the animal leaves the usage row readable, wide, narrow and after a scroll', async ({
  page,
}) => {
  test.setTimeout(120_000)
  // nocx-2aa9o. The bug the owner reported was a cat standing on the ground
  // under an assistant turn, with the turn's `N input · N output · N from
  // cache` footer in the space its body occupies. The row here is the real
  // `.cmd-agent-usage`, drawn by the shipped renderer from a local answer — no
  // model is called.
  const fake = new FakeOpenAI()
  await fake.start()
  const root = mkdtempSync(join(tmpdir(), 'nocx-agent-usage-pet-'))
  const backend = new VaultBackend(readStand().server, { root })
  const password = 'usage-e2e-vault-password'
  const endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))
  const question = 'How many tokens did this answer use?'
  try {
    await bindEndpoint(page, endpoint)
    // NARROW FIRST, because this is the width the owner saw the cat paint
    // over the row: at 640 the footer takes most of the pane, so a ground that
    // keeps its whole edge puts the animal's body on the row. The tab strip is
    // the highest ledge in the window, so the animal dropped in from above
    // always lands there; it is hidden for this test, which is about the
    // ground the transcript hands down.
    await page.setViewportSize({ width: 640, height: 900 })
    await page.goto('/')
    await appReadyForInput(page)
    await ensureAssistantVault(page, endpoint, password)
    await page.locator('.nocx-tab-title').first().click()

    // A tall answer pushes the turn's own top edge off the pane, so the ground
    // the animal may stand on under the footer is the block that follows it.
    fake.setScript({
      chunks: ['A counted answer.\n'.repeat(60)],
      usage: {
        prompt_tokens: 1204511,
        completion_tokens: 39,
        total_tokens: 1204550,
        prompt_tokens_details: { cached_tokens: 1024000 },
      },
    })
    await ask(page, question)
    const usage = turn(page, question).locator(USAGE)
    // The owner's shape: a long footer, a third of a narrow pane wide.
    await expect(usage).toHaveText('180511 input · 39 output · 1024000 from cache')

    // NARROW, and then take the shelf away so the animal has to come down into
    // the transcript: the tab strip is the highest ledge in the window, so a
    // pet dropped in from above always lands there and would never meet the
    // row at all. The turn is the last thing in the pane, so the ground it
    // comes down to is the sill above the composer — the one whose band
    // carries the row. At this width the row is as wide as the pane, which is
    // where the owner saw the cat paint over it.
    await page.setViewportSize({ width: 400, height: 900 })
    await page.addStyleTag({
      content: 'html.pet-shelf-away .tabbar { display: none !important; }',
    })
    await page.evaluate(() => document.documentElement.classList.add('pet-shelf-away'))
    await expect
      .poll(
        async () =>
          Math.round(
            await page.evaluate(
              () => document.querySelector('.pet-sprite')?.getBoundingClientRect().bottom ?? 0,
            ),
          ),
        { timeout: 20_000 },
      )
      .toBeGreaterThan(100)

    /** The glyphs of the usage row the animal's body covers, if any.
     *
     *  The row is the subject: it is the line the owner lost, and it is read
     *  from its own ink rather than from its element box, because the element
     *  is a full-width block and the words in it are what a person reads. */
    const covered = () =>
      page.evaluate(() => {
        const sprite = document.querySelector('.pet-sprite')
        const row = document.querySelector('.pane.active .cmd-agent-usage')
        if (!sprite) return ['no sprite']
        if (!row) return ['no usage row']
        const body = sprite.getBoundingClientRect()
        const out: string[] = []
        const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const text = node.textContent?.trim() ?? ''
          if (text === '') continue
          const range = document.createRange()
          range.selectNodeContents(node)
          for (const rect of range.getClientRects()) {
            if (rect.width === 0 || rect.height === 0) continue
            if (rect.right <= body.left || rect.left >= body.right) continue
            if (rect.bottom <= body.top || rect.top >= body.bottom) continue
            out.push(text.slice(0, 60))
          }
        }
        return out
      })

    /** The row is drawn and nothing of it is under the animal. */
    const readable = async (): Promise<string[]> => {
      await expect(usage).toBeVisible()
      return covered()
    }

    // Polled, not sampled once: the ground is re-measured on a sweep, so a
    // stance is judged once the animal has come to rest against it.
    await expect.poll(readable, { timeout: 20_000 }).toEqual([])

    // WIDE. The row half-fills the pane: the animal keeps the part of the
    // ground beside it, and the row stays readable.
    await page.setViewportSize({ width: 1440, height: 900 })
    await expect.poll(readable, { timeout: 20_000 }).toEqual([])

    // SCROLLED. A person scrolls the transcript under the animal; the row has
    // to stay readable from both ends of the pane.
    const pane = page.locator('.pane.active')
    await pane.hover()
    await page.mouse.wheel(0, -400)
    await expect.poll(readable, { timeout: 20_000 }).toEqual([])
    await page.mouse.wheel(0, 400)
    await expect.poll(readable, { timeout: 20_000 }).toEqual([])
    await expect(page.locator('.pet-sprite')).toBeAttached()
  } finally {
    await backend.stop()
    await fake.stop()
  }
})
