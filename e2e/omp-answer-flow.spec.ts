/**
 * e2e: the real omp connector answers the selected model and a tool call
 * waits for approval under its ask turn (nocx-a62cl.7.1).
 *
 * The Settings choice and the turn both go through the product's single
 * answer path: select omp's model in Settings → Agents, make omp the answering
 * connector, ask a question, observe omp's streamed prose and approval prompt,
 * allow the safe command once, and read its output and the model's follow-up
 * sentence from the same turn. The provider is the suite's FakeOpenAI with
 * omp's disposable home configured before the backend starts.
 */
import { expect, type Locator, type Page } from '@playwright/test'
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import {
  appReadyForInput,
  bindEndpoint,
  ensureAssistantVault,
  standalone as base,
  VaultBackend,
} from './harness'
import { readStand } from './stand'
import { FakeOpenAI } from './fake-openai'
import { askFromPrompt, INPUT, toolResults } from './ask-gesture'

const test = base

const TITLE = '.nocx-tab-title'
const NAV = '.ui-grouped-nav__item[data-item="agent-installed"] button'
const OMP_ROW = '[data-agent="omp"]'
const APPROVAL_TITLE = 'This action needs your approval'
/** The declared bound of `agentRecords.catalogue`, which includes the login
 * shell and every connector's model subprocess. */
const CATALOGUE_BOUND_MS = 35_000

const nonce = Date.now().toString(36)
const RUN_CMD = `echo omp-approved-${nonce}`
const RUN_MARKER = `omp-approved-${nonce}`

let backend: VaultBackend
let fake: FakeOpenAI
let endpoint: { port: number; token: string }

test.beforeAll(async () => {
  fake = new FakeOpenAI()
  const baseUrl = await fake.start()
  const root = mkdtempSync(join(tmpdir(), 'nocx-a62cl-7-1-e2e-'))
  // VaultBackend's boundary owns <root>/home. Configure omp before backend
  // startup so the first catalogue request sees only this local provider.
  const agentDir = join(root, 'home', '.omp', 'agent')
  mkdirSync(agentDir, { recursive: true })
  writeFileSync(
    join(agentDir, 'models.yml'),
    JSON.stringify({
      providers: {
        'nocx-e2e': {
          baseUrl,
          api: 'openai-completions',
          apiKey: 'disposable-e2e-key',
          models: [
            {
              id: 'e2e-model',
              name: 'Disposable OMP model',
              reasoning: false,
              contextWindow: 128000,
              maxTokens: 4096,
              cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
            },
          ],
        },
      },
    }),
    { mode: 0o600 },
  )
  backend = new VaultBackend(readStand().server, { root })
  endpoint = await backend.start({ PI_CODING_AGENT_DIR: agentDir })
})

test.afterAll(async () => {
  backend?.stop()
  await fake?.stop()
})

async function openAgentSection(page: Page): Promise<void> {
  await bindEndpoint(page, endpoint)
  await page.goto('/')
  await expect(page.locator(TITLE).first()).not.toHaveText('', { timeout: 15_000 })
  await appReadyForInput(page)
  await ensureAssistantVault(page, endpoint, `vault-pass-${nonce}`)
  await page.locator(NAV).click()
}

function turn(page: Page, question: string): Locator {
  return page.locator('.pane.active .cmd-block').filter({ hasText: question })
}

function approvalPrompt(page: Page): Locator {
  return page.getByRole('dialog', { name: APPROVAL_TITLE })
}

function commandBlock(page: Page, question: string): Locator {
  return turn(page, question).locator(
    ':scope > .cmd-children > .cmd-block[data-block-kind="command"]',
  )
}

function chatRequests(from: number) {
  return fake
    .requests()
    .slice(from)
    .filter((request) => request.body.includes('"messages"'))
}

test.describe('real omp answers through Settings and asks before a tool runs (nocx-a62cl.7.1)', () => {
  test.use({ viewport: { width: 1280, height: 900 } })

  test('selects omp and its model, streams the answer, and approves one safe call', async ({
    page,
  }) => {
    test.setTimeout(180_000)
    await openAgentSection(page)

    const omp = page.locator(OMP_ROW)
    await expect(omp).toContainText('Ready', { timeout: CATALOGUE_BOUND_MS })
    const answering = omp.getByRole('combobox', { name: 'Answering' })
    await expect(answering).toBeEnabled({ timeout: 20_000 })
    await answering.click()
    await expect(answering).toHaveAttribute('aria-expanded', 'true')
    await page.getByRole('option', { name: 'Disposable OMP model (nocx-e2e/e2e-model)' }).click()
    await expect(answering).toHaveValue('Disposable OMP model (nocx-e2e/e2e-model)')

    // Saving the model also selects the answering connector. Wait for the
    // backend-confirmed badge, not the field's optimistic display value.
    await expect(omp.locator('.ui-badge').filter({ hasText: /^Answering$/ })).toBeVisible({
      timeout: CATALOGUE_BOUND_MS,
    })

    await page.locator(TITLE).first().click()
    await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })

    const base = fake.requests().length
    fake.setScript({
      chunks: ['I will check the shell through omp.'],
      toolCalls: [{ name: 'no_such_tool', id: 'call_rejected', arguments: {} }],
    })
    fake.setScript({
      chunks: ['I will retry with the available tool.'],
      toolCalls: (body) => {
        const request = JSON.parse(body) as {
          tools?: { function: { name: string } }[]
        }
        const names = (request.tools ?? []).map((tool) => tool.function.name)
        const server = names
          .find((name) => name.startsWith('mcp__nocx_') && name.endsWith('_session_run'))
          ?.slice(0, -'session_run'.length)
        if (!server) {
          throw new Error(`omp did not advertise session.run: ${names.join(', ')}`)
        }
        if (!names.every((name) => name.startsWith(server))) {
          throw new Error(`omp exposed a tool outside ${server}: ${names.join(', ')}`)
        }
        return [
          {
            name: `${server}session_run`,
            id: 'call_omp_run',
            arguments: { command: RUN_CMD },
          },
        ]
      },
    })
    fake.setScript({
      chunks: (body) =>
        toolResults(body).some((result) => result.includes(RUN_MARKER))
          ? [`The shell printed ${RUN_MARKER}.`]
          : [`The shell did not report ${RUN_MARKER}.`],
    })

    const QUESTION = `What does ${RUN_CMD} print, ${nonce}?`
    await askFromPrompt(page, QUESTION)

    const ask = turn(page, QUESTION)
    await expect(ask).toContainText('I will check the shell through omp.', {
      timeout: 60_000,
    })
    const prompt = approvalPrompt(page)
    await expect(prompt).toBeVisible({ timeout: 60_000 })
    await expect(prompt).toContainText(RUN_CMD)
    await expect(commandBlock(page, QUESTION)).toHaveCount(0)
    const beforeApproval = chatRequests(base)
    expect(beforeApproval).toHaveLength(2)
    expect(toolResults(beforeApproval[1].body).join(' ')).toContain('no_such_tool')

    await prompt.getByRole('button', { name: 'Allow once' }).click()
    await expect(prompt).toHaveCount(0, { timeout: 15_000 })

    const block = commandBlock(page, QUESTION)
    await expect(block).toHaveCount(1, { timeout: 60_000 })
    await expect(block.locator('.cmd-header-text')).toContainText(RUN_CMD)
    await expect(block.locator('.cmd-output')).toContainText(RUN_MARKER, {
      timeout: 30_000,
    })
    await expect(block).toHaveAttribute('data-outcome', 'success', { timeout: 30_000 })

    await expect(ask).toHaveAttribute('data-outcome', 'success', { timeout: 60_000 })
    await expect(ask).toHaveAttribute('data-answered-by', 'nocx-e2e/e2e-model')
    await expect(ask.locator('.cmd-output[data-answer-body]').last()).toContainText(
      `The shell printed ${RUN_MARKER}.`,
    )
    await expect(commandBlock(page, QUESTION)).toHaveCount(1)

    const requests = chatRequests(base)
    expect(requests).toHaveLength(3)
    expect(JSON.parse(requests[0].body) as { model?: string }).toMatchObject({
      model: 'e2e-model',
    })
  })
})
