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

for (const width of [1440, 640]) {
  test(`the animal keeps scrolled Ask usage readable at ${width}×900`, async ({ page }) => {
    const fake = new FakeOpenAI()
    await fake.start()
    const root = mkdtempSync(join(tmpdir(), 'nocx-agent-usage-pet-'))
    const backend = new VaultBackend(readStand().server, { root })
    const password = 'usage-e2e-vault-password'
    const endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))
    try {
      await page.setViewportSize({ width, height: 900 })
      await bindEndpoint(page, endpoint)
      await page.goto('/')
      await appReadyForInput(page)
      await ensureAssistantVault(page, endpoint, password)
      await page.locator('.nocx-tab-title').first().click()

      const hiddenLine = 'W'.repeat(140)
      const tallAnswer = 'A counted answer.\n'.repeat(60)
      fake.setScript({ chunks: [tallAnswer + '\n```\n' + hiddenLine + '\n```'] })
      await ask(page, 'Put a long line in this tab')
      const hiddenAnswer = page.getByText(hiddenLine, { exact: true })
      await expect(hiddenAnswer).toBeVisible()
      const tabs = page.locator('.nocx-tab')
      const tabCount = await tabs.count()
      await page.keyboard.press('Control+t')
      await expect(tabs).toHaveCount(tabCount + 1)
      await appReadyForInput(page)
      await expect(hiddenAnswer).toHaveCSS('visibility', 'hidden')

      fake.setScript({
        chunks: [tallAnswer],
        usage: {
          prompt_tokens: 1204511,
          completion_tokens: 39,
          total_tokens: 1204550,
          prompt_tokens_details: { cached_tokens: 1024000 },
        },
      })
      const first = 'How many tokens did this answer use?'
      const second = 'Show another long answer'
      await ask(page, first)
      await ask(page, second)
      const usage = turn(page, first).locator(USAGE)
      await expect(usage).toHaveText('180511 input · 39 output · 1024000 from cache')

      const area = page.locator('.pane.active .scrollback-area')
      const tail = await area.evaluate((el) => {
        el.scrollTop = el.scrollHeight
        return el.scrollTop
      })
      // Use the actual scrollport; placing a whole element in the viewport
      // can leave its glyphs clipped or above the pet's body.
      const scrollTop = await usage.evaluate((row) => {
        const area = row.closest<HTMLElement>('.scrollback-area')!
        const editor = row.closest('.pane')!.querySelector('.nocx-editor')!
        const range = document.createRange()
        range.selectNodeContents(row)
        const glyphBottom = range.getBoundingClientRect().bottom
        const bandBottom = editor.getBoundingClientRect().top - 8
        area.scrollTop += glyphBottom - (bandBottom - 2)
        return area.scrollTop
      })
      expect(scrollTop).toBeLessThan(tail)
      expect(scrollTop).toBeGreaterThan(0)
      const glyph = await usage.evaluate((row) => {
        const range = document.createRange()
        range.selectNodeContents(row)
        const { left, right, top, bottom } = range.getBoundingClientRect()
        const clip = row.closest('.scrollback-area')!.getBoundingClientRect()
        return { left, right, top, bottom, clipped: top < clip.top || bottom > clip.bottom }
      })
      expect(glyph.clipped).toBe(false)

      // Place the real window pet just above the sill, directly over the
      // first footer. Falling the last pixel exercises normal contact
      // without depending on which tab shelf the pet was wandering on.
      const sprite = page.locator('.pet-sprite')
      await expect(sprite).toBeVisible()
      const sill = await page.evaluate(async ({ left, right, top, bottom }) => {
        const windowModule = '/src/pets/window-pet.ts'
        const petModule = '/src/pets/pet.ts'
        const { windowPet } = await import(windowModule)
        const { newPet } = await import(petModule)
        const pet = windowPet()
        const host = document.querySelector('#app')!.getBoundingClientRect()
        const editor = document.querySelector('.pane.active .nocx-editor')!
        const y = editor.getBoundingClientRect().top - 8
        const inBand = top >= y - pet._height && bottom <= y
        pet._measure()
        pet._pet = newPet((left + right) / 2 - host.left, y - host.top - 1)
        return { y, inBand }
      }, glyph)
      expect(sill.inBand).toBe(true)
      await expect
        .poll(async () => {
          const body = await sprite.boundingBox()
          return {
            atSill: body !== null && Math.abs(body.y + body.height - sill.y) < 2,
            besideGlyphs:
              body !== null && (body.x >= glyph.right || body.x + body.width <= glyph.left),
          }
        })
        .toEqual({ atSill: true, besideGlyphs: true })
    } finally {
      await backend.stop()
      await fake.stop()
    }
  })
}
