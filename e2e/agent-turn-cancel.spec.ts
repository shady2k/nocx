/**
 * e2e: cancelling the assistant's turn stops the tool call it is running, and
 * nothing follows it (nocx-a62cl.4.1, ADR-anntnxdj §3 "Cancel reaches the
 * call", §4 and quality scenario 3).
 *
 * WHAT THIS FILE IS FOR. Every layer under it is green in its own tests — the
 * pipeline refuses a call whose turn ended, the kernel closes the attempt as
 * the person's stop, the transport cancels the drive — and none of that is
 * evidence that a person pressing Stop on a running turn gets their terminal
 * back. The sentence this stage is judged on is one journey through the real
 * backend:
 *
 *   A person asks for something that runs a long command. The assistant
 *   proposes it, they answer the approval, the command runs — and while it is
 *   running they press Stop on the answer's own block. The block reads
 *   `stopped`, no event about that turn follows, and the next question in the
 *   same pane completes normally. Its model request carries the cancelled
 *   call's result: the person cancelled, not command output or a transport error.
 *
 * THE CALL IS REAL AND LONG. `session.run` with `sleep 60` is proposed by the
 * scripted model; the renderer types it into the pane exactly as a person
 * would, so the backend's `run` tool is blocked inside its executor waiting for
 * a command that will not finish on its own. The Stop is pressed while that
 * block is on screen and running (`.cmd-block-running`), which is the state the
 * stage is about — a call already executing, not one still being decided.
 *
 * The answer Stop cancels the tool call. The command's own Stop is a
 * separate gesture the person can use once the answer is cancelled.
 *
 * "NOTHING ARRIVES AFTER" IS ASSERTED OVER A CLOSED INTERVAL. Every frame the
 * page receives is recorded in arrival order. The interval opens at the
 * turn's `cancelled` runState and closes at the NEXT turn's `completed`
 * runState, so a late delta, a late tool call or a second state for the
 * stopped run would be inside the window rather than racing an arbitrary
 * sleep. The cancelled turn never resumes the model. The next turn resumes
 * pi's persisted conversation with the explicit cancellation result for the
 * stopped call (ADR-4khgzeyp §§3–4), never the interrupted command's output or
 * the socket closing as a transport error.
 */
import { expect, type Page } from '@playwright/test'
import { mkdtempSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import {
  standalone as base,
  ensureAssistantVault,
  appReadyForInput,
  VaultBackend,
  bindEndpoint,
} from './harness'
import { readStand } from './stand'
import { FakeOpenAI, type FakeRequest } from './fake-openai'
import { configurePiHome } from './pi-home'
import { terminalContext } from './ask-gesture'

const serverBin = () => readStand().server

const TITLE = '.nocx-tab-title'
const INPUT = '.pane.active .nocx-editor-input'
const APPROVAL_TITLE = 'This action needs your approval'

const test = base
const nonce = Date.now().toString(36)

/** The command the assistant proposes, and the marker the running block is
 *  found by. Sixty seconds is long enough that nothing but the person's Stop
 *  can end it inside this test. */
const COMMAND = 'sleep 60'
const CANCELLED_CALL =
  'The person cancelled this call before it finished. Do not repeat it unless they ask.'

let backend: VaultBackend
let fake: FakeOpenAI
let endpoint: { port: number; token: string }

// Each scenario starts with an empty persisted pi conversation.
test.beforeEach(async () => {
  fake = new FakeOpenAI()
  await fake.start()
  const root = mkdtempSync(join(tmpdir(), 'nocx-a62cl-4-1-e2e-'))
  backend = new VaultBackend(serverBin(), { root })
  endpoint = await backend.start(configurePiHome(root, fake.baseUrl()))
})

test.afterEach(async () => {
  backend?.stop()
  await fake?.stop()
})

async function openApp(page: Page): Promise<void> {
  await bindEndpoint(page, endpoint)
  await page.goto('/')
  await expect(page.locator(TITLE).first()).not.toHaveText('', { timeout: 15_000 })
  await appReadyForInput(page)
  await ensureAssistantVault(page, endpoint, `vault-pass-${nonce}`)
  await page.locator(TITLE).first().click()
}

/** Send a question through the ordinary editor after selecting the agent
 *  target — the same gesture a person makes. */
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

function answerBlock(page: Page, question: string) {
  return page.locator('.pane.active .cmd-block').filter({ hasText: question })
}

/** The answer block's settled state: `data-outcome`, and the word too when the
 *  outcome states one — `completed` is silent, so it asserts only the
 *  attribute. */
async function answerState(page: Page, question: string, word: string): Promise<void> {
  const outcome = word === 'completed' ? 'success' : word === 'stopped' ? 'cancelled' : 'failure'
  const block = answerBlock(page, question)
  await expect(block).toHaveAttribute('data-outcome', outcome, { timeout: 30_000 })
  if (outcome === 'success') return
  await expect(
    block.locator(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
  ).toHaveText(word, { timeout: 30_000 })
}

async function backToTerminal(page: Page): Promise<void> {
  await page.locator(TITLE).first().click()
  await expect(page.locator(INPUT)).toBeVisible({ timeout: 10_000 })
}

/** Chat-completion requests after `from`; model-discovery GETs have no
 *  messages and must not count as an ask round. */
function chatRequests(fake: FakeOpenAI, from: number): FakeRequest[] {
  return fake
    .requests()
    .slice(from)
    .filter((request) => request.body.includes('"messages"')) as FakeRequest[]
}

/** All model-facing tool messages, including prior turns: pi must persist
 * the cancelled call's result and carry it into the next question. */
function toolMessages(body: string): string[] {
  const parsed = JSON.parse(body) as {
    messages?: { role?: string; content?: string | { type?: string; text?: string }[] }[]
  }
  return (parsed.messages ?? [])
    .filter((message) => message.role === 'tool')
    .map((message) => {
      if (typeof message.content === 'string') return message.content
      return (message.content ?? [])
        .filter((part) => part.type === 'text')
        .map((part) => part.text ?? '')
        .join('\n')
    })
}

interface HeldAgentSubmit {
  attemptId: string
  requestId: string
  cancelled: boolean
  answered: boolean
  intents: Array<{ kind: string; payload: string }>
  release(): void
}

async function holdAgentSubmit(page: Page, command: string, holdRequest: boolean): Promise<void> {
  await page.addInitScript(
    ({ firstCommand, holdRequest }) => {
      const state: HeldAgentSubmit = {
        attemptId: '',
        requestId: '',
        cancelled: false,
        answered: false,
        intents: [],
        release() {
          const release = held
          held = null
          release?.()
        },
      }
      Object.assign(window, { heldAgentSubmit: state })
      let held: (() => void) | null = null
      const Native = window.WebSocket
      window.WebSocket = class extends Native {
        private submitId?: number

        constructor(url: string | URL, protocols?: string | string[]) {
          super(url, protocols)
          this.addEventListener('message', (event: MessageEvent) => {
            if (typeof event.data !== 'string') return
            const frame = JSON.parse(event.data) as {
              id?: number
              method?: string
              params?: { requestId?: string }
              result?: { id?: string }
            }
            if (frame.method === 'agent.runCancel' && frame.params?.requestId === state.requestId) {
              state.cancelled = true
            }
            if (this.submitId === undefined || frame.id !== this.submitId || state.answered) return
            state.answered = true
            state.attemptId = frame.result?.id ?? ''
            if (!holdRequest && state.attemptId) {
              held = () => this.dispatchEvent(new MessageEvent('message', { data: event.data }))
              event.stopImmediatePropagation()
            }
          })
        }

        override send(data: Parameters<WebSocket['send']>[0]): void {
          if (typeof data === 'string') {
            const frame = JSON.parse(data) as {
              id?: number
              method?: string
              params?: { command?: string; requestId?: string; kind?: string; payload?: string }
            }
            if (
              frame.method === 'lifecycle.submitAttempt' &&
              frame.params?.command === firstCommand
            ) {
              this.submitId = frame.id
              state.requestId = frame.params.requestId ?? ''
              if (holdRequest) {
                held = () => super.send(data)
                return
              }
            }
            if (this.submitId !== undefined && frame.method === 'session.intent') {
              const kind = frame.params?.kind ?? ''
              const payload = atob(frame.params?.payload ?? '')
              if (kind === 'paste' || (kind === 'key' && payload === 'enter')) {
                state.intents.push({ kind, payload })
              }
            }
          }
          super.send(data)
        }
      }
    },
    { firstCommand: command, holdRequest },
  )
}

async function approveCommand(page: Page, command: string): Promise<void> {
  const prompt = page.getByRole('dialog', { name: APPROVAL_TITLE })
  await expect(prompt).toContainText(command, { timeout: 30_000 })
  await prompt.getByRole('button', { name: /^Allow once/ }).click()
}

for (const holdRequest of [false, true]) {
  test(
    holdRequest
      ? 'Stop before submit arrives leaves the original prompt ready (nocx-ga6gu)'
      : 'Stop releases an accepted command whose submit reply is withheld (nocx-ga6gu)',
    async ({ page }) => {
      test.setTimeout(90_000)
      const first = 'printf "cancelled-%s\\n" command'
      const next = 'printf "next-%s\\n" command'
      const firstQuestion = `Run the first command ${nonce}`
      const nextQuestion = `Run the next command ${nonce}`
      const held = () =>
        page.evaluate(() => {
          const state = (window as unknown as { heldAgentSubmit: HeldAgentSubmit }).heldAgentSubmit
          return {
            requestId: state.requestId,
            attemptId: state.attemptId,
            cancelled: state.cancelled,
            answered: state.answered,
            intents: state.intents,
          }
        })
      await holdAgentSubmit(page, first, holdRequest)
      await openApp(page)
      await backToTerminal(page)
      fake.setScript({
        chunks: [],
        toolCalls: [{ name: 'session.run', id: 'call_before_send', arguments: { command: first } }],
      })
      await askFromPrompt(page, firstQuestion)
      await approveCommand(page, first)
      if (holdRequest) {
        await expect.poll(async () => (await held()).requestId).not.toBe('')
      } else {
        await expect.poll(async () => (await held()).attemptId).not.toBe('')
      }
      await answerBlock(page, firstQuestion)
        .locator(':scope > .cmd-header [data-block-actions]')
        .click()
      await page.locator('.ui-context-menu__item[data-item-id="stop"]').click()
      await expect.poll(async () => (await held()).cancelled).toBe(true)
      await answerState(page, firstQuestion, 'stopped')
      expect((await held()).intents).toEqual([])
      if (holdRequest) {
        await page.evaluate(() => {
          ;(window as unknown as { heldAgentSubmit: HeldAgentSubmit }).heldAgentSubmit.release()
        })
        await expect.poll(async () => (await held()).answered).toBe(true)
        expect((await held()).attemptId).toBe('')
      }

      fake.setScript({
        chunks: [],
        toolCalls: [{ name: 'session.run', id: 'call_after_cancel', arguments: { command: next } }],
      })
      await expect(
        page.locator(INPUT),
        'the same prompt is available after withdrawal',
      ).toBeVisible()
      await askFromPrompt(page, nextQuestion)
      await approveCommand(page, next)
      await answerState(page, nextQuestion, 'completed')
      expect((await held()).intents, 'only the next command should reach the session').toEqual([
        { kind: 'paste', payload: next },
        { kind: 'key', payload: 'enter' },
      ])
      await expect(
        page.locator('.pane.active .cmd-output').filter({ hasText: 'next-command' }),
      ).toBeVisible()
    },
  )
}

interface WireEvent {
  readonly method: string
  readonly runId: number
  readonly state: string
  readonly error?: string
  readonly at: number
}

/** Every frame the page receives, in arrival order: the `agent.ask` run ids
 *  the backend minted and every notification that named a run. This is the
 *  only place "nothing arrived after" can be read from. */
function recordWire(page: Page): { asks: number[]; events: WireEvent[] } {
  const asks: number[] = []
  const events: WireEvent[] = []
  page.on('websocket', (ws) => {
    ws.on('framereceived', (event) => {
      const payload = event.payload
      if (typeof payload !== 'string') return
      let frame: {
        method?: string
        params?: { runId?: number; state?: string; error?: string }
        result?: { runId?: number }
      }
      try {
        frame = JSON.parse(payload) as typeof frame
      } catch {
        return
      }
      if (typeof frame.method === 'string') {
        if (typeof frame.params?.runId === 'number') {
          events.push({
            method: frame.method,
            runId: frame.params.runId,
            state: frame.params.state ?? '',
            error: frame.params.error,
            at: Date.now(),
          })
        }
        return
      }
      if (typeof frame.result?.runId === 'number') asks.push(frame.result.runId)
    })
  })
  return { asks, events }
}

test.describe('cancelling a turn stops the call it is running (nocx-a62cl.4.1)', () => {
  test.use({ viewport: { width: 1280, height: 900 } })

  test('Answer Stop reports uncertainty and a manual command Stop restores the pane', async ({
    page,
  }) => {
    test.setTimeout(180_000)
    const wire = recordWire(page)
    await openApp(page)
    await backToTerminal(page)

    // The first ask's scripted response proposes the long command; the
    // approval the default matrix asks for is answered on the prompt, so the
    // call really executes and really blocks.
    const QUESTION = `Run a long job and tell me when it ends, ${nonce}?`
    const base = fake.requests().length
    fake.setScript({
      chunks: [],
      toolCalls: [{ name: 'session.run', id: 'call_long', arguments: { command: COMMAND } }],
    })
    await askFromPrompt(page, QUESTION)

    const prompt = page.getByRole('dialog', { name: APPROVAL_TITLE })
    await expect(prompt).toBeVisible({ timeout: 60_000 })
    await expect(prompt).toContainText(COMMAND)
    // ONE ANSWER FOR ONE CALL. A standing answer is not offered for this
    // proposal (no rule can express "this sleep"), and none is needed: the
    // call runs once, which is the call the person then stops.
    await prompt.getByRole('button', { name: /^Allow once/ }).click()
    await expect(prompt).toHaveCount(0)

    // THE CALL IS RUNNING: the renderer typed the command into the pane and
    // its block is on screen, still running.
    const running = page.locator('.pane.active .cmd-block-running').filter({ hasText: COMMAND })
    await expect(running).toHaveCount(1, { timeout: 30_000 })
    await expect.poll(() => wire.asks.length, { timeout: 15_000 }).toBeGreaterThan(0)
    const runId = wire.asks[0]
    expect(runId).toBeGreaterThan(0)

    // ── THE PERSON STOPS THE ANSWER, from its own block, while the call runs.
    const answer = answerBlock(page, QUESTION)
    // THE TURN'S OWN header control: the command block inside it has one too,
    // and the child's is not the answer's Stop.
    const overflow = answer.locator(':scope > .cmd-header [data-block-actions]')
    await expect(overflow).toBeVisible()
    await overflow.click()
    const stop = page.locator('.ui-context-menu__item[data-item-id="stop"]')
    await expect(stop).toBeVisible()
    await expect(stop).toBeEnabled()
    const stopClickedAt = Date.now()
    await stop.click()

    // The answer cancels while its unbound command is still running.
    await expect(answer).toHaveAttribute('data-outcome', 'cancelled', { timeout: 2000 })
    await expect(
      answer.locator(':scope > .cmd-header .cmd-header-right > .ui-meta:not([data-column])'),
    ).toHaveText('stopped', { timeout: 2000 })

    await expect
      .poll(
        () =>
          wire.events.find(
            (event) =>
              event.method === 'agent.runState' &&
              event.runId === runId &&
              event.state === 'cancelled',
          )?.error,
      )
      .toContain('may still be running')
    await expect(running).toHaveCount(1)
    const commandActions = running.locator(':scope > .cmd-header [data-block-actions]')
    await expect(commandActions).toBeVisible()
    await commandActions.click()
    await expect(stop).toBeEnabled()
    await stop.click()

    await expect(
      page.locator('.pane.active .cmd-block-running').filter({ hasText: COMMAND }),
    ).toHaveCount(0, {
      timeout: 10_000,
    })

    // ── THE NEXT QUESTION IN THE SAME PANE WORKS. This is also the end of the
    //    observation window: every frame between the stop and this turn's
    //    completion has been recorded.
    const NEXT = `Now answer this normally, ${nonce}?`
    fake.setScript({ chunks: ['The next answer completed normally.'] })
    await askFromPrompt(page, NEXT)
    await answerState(page, NEXT, 'completed')
    await expect(answerBlock(page, NEXT).locator('.cmd-output[data-answer-body]')).toContainText(
      'The next answer completed normally.',
    )

    // ── NOTHING FOLLOWED THE STOP, over the closed interval.
    const stoppedAt = wire.events.findIndex(
      (event) =>
        event.method === 'agent.runState' && event.runId === runId && event.state === 'cancelled',
    )
    expect(stoppedAt, 'the stopped run published no cancelled state').toBeGreaterThanOrEqual(0)
    // The measured cost, so a reader of the run knows what the ladder bought
    // rather than guessing from a passing test.
    test.info().annotations.push({
      type: 'cancel-latency',
      description: `Stop → cancelled runState: ${wire.events[stoppedAt].at - stopClickedAt} ms`,
    })
    const nextRunId = wire.asks[wire.asks.length - 1]
    const closedAt = wire.events.findIndex(
      (event) =>
        event.method === 'agent.runState' &&
        event.runId === nextRunId &&
        event.state === 'completed',
    )
    expect(closedAt, 'the next turn never completed').toBeGreaterThan(stoppedAt)
    const after = wire.events
      .slice(stoppedAt + 1, closedAt)
      .filter((event) => event.runId === runId)
    expect(
      after,
      `events for the stopped run after its cancelled state: ${JSON.stringify(after)}`,
    ).toEqual([])

    // pi may begin a model continuation after receiving the tool result but
    // before processing abort. The next question must resume that result from
    // disk, regardless of whether that intermediate round started.
    const requests = chatRequests(fake, base)
    expect(toolMessages(requests[0].body)).toEqual([])
    const nextRequests = requests.filter((request) => terminalContext(request.body).includes(NEXT))
    expect(nextRequests).toHaveLength(1)
    const nextRequest = nextRequests[0]
    expect(
      toolMessages(nextRequest.body),
      'the resumed conversation must record the person cancelling, not command output or a transport error',
    ).toEqual([CANCELLED_CALL])
    const resumed = JSON.parse(nextRequest.body) as {
      messages: { role: string; tool_call_id?: string }[]
    }
    expect(resumed.messages.filter((message) => message.role === 'tool')).toEqual([
      expect.objectContaining({ tool_call_id: 'call_long' }),
    ])
  })
})
