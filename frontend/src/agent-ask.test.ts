// @vitest-environment jsdom

import { describe, it, expect, vi } from 'vitest'
import { AgentInputTarget, type AgentAskSeams } from './agent-ask'
import { CommandSnapshotStore } from './command-snapshot'
import type { Caused } from './generated/ledger.get'
import type { AgentCancel } from './generated/agent.cancel'
import type { GrantBlock } from './ask-entry'
import { BlockManager, type AnswerBlockHandle, type RunningBlockActions } from './scrollback/blocks'
import { BlockNotice } from './ui/block-notice'
import { PersonMessage, type PersonMessageState } from './ui/person-message'

class FakeDispatcher {
  calls: { method: string; params: unknown }[] = []
  /** What agent.steer answers: into the turn, or kept for the next question. */
  steerOutcome: 'steered' | 'next_question' = 'steered'
  /** When true, agent.steer answers only when the test releases it. */
  holdSteer = false
  private steerWaiters: ((outcome: 'steered' | 'next_question') => void)[] = []

  /** Answer the oldest held agent.steer. */
  releaseSteer(outcome: 'steered' | 'next_question'): void {
    this.steerWaiters.shift()?.(outcome)
  }

  /** When true, agent.ask answers only when the test releases it — the
   *  window in which the block is on screen and the backend has not yet
   *  named the run. */
  holdAsk = false
  private askWaiters: (() => void)[] = []

  /** Accept the oldest held agent.ask, naming its run id then. */
  releaseAsk(): void {
    this.askWaiters.shift()?.()
  }
  private subs = new Map<string, (params: unknown) => void>()
  private refusals = new Map<string, string>()
  next = { run: 7, answerEntry: 'answer-1' }
  caused: Caused[] = []

  /** The next call of `method` answers with an error, as a backend refusal. */
  refuse(method: string, message: string): void {
    this.refusals.set(method, message)
  }

  call<T = unknown>(method: string, params: unknown): Promise<T> {
    this.calls.push({ method, params })
    const refusal = this.refusals.get(method)
    if (refusal !== undefined) {
      this.refusals.delete(method)
      return Promise.reject(new Error(refusal))
    }
    if (method === 'agent.steer') {
      const { runId } = params as { runId: number }
      if (!this.holdSteer) {
        return Promise.resolve({ runId, outcome: this.steerOutcome }) as Promise<T>
      }
      // A HELD steer: the test decides when (and with what) its reply lands,
      // which is how a reply that arrives after the terminal is exercised.
      return new Promise<{ runId: number; outcome: 'steered' | 'next_question' }>((resolve) => {
        this.steerWaiters.push((outcome) => resolve({ runId, outcome }))
      }) as Promise<T>
    }
    if (method === 'agent.ask') {
      const accept = (): { runId: number; entryId: string } & Record<string, unknown> => {
        const res = {
          runId: this.next.run,
          entryId: this.next.answerEntry,
          state: 'prepared',
          ingestSeq: 1,
          replayed: false,
          model: 'qwen3',
        }
        this.next.run += 1
        this.next.answerEntry = `answer-${this.next.run}`
        return res
      }
      if (!this.holdAsk) return Promise.resolve(accept()) as Promise<T>
      // A HELD ask: the block exists and nothing has named its run yet — the
      // exact window a person's Stop can land in.
      return new Promise<Record<string, unknown>>((resolve) => {
        this.askWaiters.push(() => resolve(accept()))
      }) as Promise<T>
    }
    if (method === 'ledger.get') {
      return Promise.resolve({
        entry: { id: (params as { id: string }).id },
        caused: this.caused,
      }) as Promise<T>
    }
    return Promise.reject(new Error(`unexpected call ${method}`))
  }

  subscribe(method: string, handler: (params: unknown) => void): () => void {
    this.subs.set(method, handler)
    return () => this.subs.delete(method)
  }

  emit(method: string, params: unknown): void {
    this.subs.get(method)?.(params)
  }
}

function grant(
  itemId: string,
  command: string,
  state: GrantBlock['state'] = 'exited',
  window?: { start: number; count: number },
): GrantBlock {
  const blockEl = document.createElement('div')
  blockEl.className = state === 'running' ? 'cmd-block cmd-block-running' : 'cmd-block'
  blockEl.dataset.entryId = itemId
  return { itemId, blockEl, command, state, ...window }
}

function makeTarget(grants: GrantBlock[] = [], seams: Partial<AgentAskSeams> = {}) {
  const dispatcher = new FakeDispatcher()
  // The lines the turn drew for the person's messages, in the order they were
  // sent: the surface restates exactly these when a cancel drops one.
  const steeredLines: PersonMessage[] = []
  const handle: AnswerBlockHandle = {
    id: 1,
    el: document.createElement('div'),
    append: vi.fn(),
    toolCall: vi.fn(),
    settleTool: vi.fn(() => false),
    hasRunningTools: vi.fn(() => false),
    finishTools: vi.fn(),
    reasoning: vi.fn(),
    notice: vi.fn(() => new BlockNotice({ text: '' })),
    steer: vi.fn((text: string, state: PersonMessageState = 'steered') => {
      const line = new PersonMessage(
        text,
        { label: 'You', aria: 'your message', queued: 'asked when this answer ends' },
        state,
      )
      steeredLines.push(line)
      return line
    }),
    close: vi.fn(),
  }
  const onRefusal = vi.fn()
  const consumeGrants = vi.fn()
  const openAnswer = vi.fn(() => handle)
  const target = new AgentInputTarget({
    dispatcher: dispatcher as never,
    cancel: vi.fn(() =>
      Promise.resolve({ runId: 0, state: 'cancelled' as const, cancelled: true as const }),
    ),
    steer: (runId: number, text: string) => dispatcher.call('agent.steer', { runId, text }),
    sessionId: () => 'session-a',
    cwd: () => '/repo',
    grants: () => grants,
    consumeGrants,
    openAnswer,
    onRefusal,
    ...seams,
  })
  return { dispatcher, handle, openAnswer, onRefusal, consumeGrants, steeredLines, target }
}

describe('AgentInputTarget', () => {
  it('updates the announced TOOL step in place and ignores duplicate or stale frames', async () => {
    const container = document.body.appendChild(document.createElement('div'))
    const manager = new BlockManager(
      container,
      container.appendChild(document.createElement('div')),
      {
        snapshotStore: new CommandSnapshotStore(),
      },
    )
    try {
      const turn = manager.addAnswerBlock('question', '/repo')
      const { dispatcher, target } = makeTarget([], { openAnswer: () => turn })
      await target.submit('question')
      const identity = { runId: 7, entryId: 'answer-1', actionEntryId: 'action-1' }
      const started = {
        ...identity,
        phase: 'started',
        callId: 'shared',
        tool: 'files.read',
        args: {},
        effect: 'observe',
        opensBlock: false,
      }
      const ended = {
        ...identity,
        phase: 'settled',
        summary: {
          outcome: 'success',
          startedAt: 0,
          durationMs: 0,
          preview: 'saved text',
          truncated: null,
        },
      }
      dispatcher.emit('agent.runToolCall', started)
      dispatcher.emit('agent.runDelta', {
        runId: 7,
        entryId: 'answer-1',
        blockId: 'prose',
        text: 'next',
      })
      const row = turn.el.querySelector('[data-block-kind="tool"]')!
      const next = row.nextElementSibling
      expect(row.querySelector('[aria-label="Running"]')).not.toBeNull()
      dispatcher.emit('agent.runToolCall', { ...ended, runId: 8 })
      dispatcher.emit('agent.runToolCall', { ...ended, entryId: 'another-turn' })
      expect(row.textContent).not.toContain('saved text')
      dispatcher.emit('agent.runToolCall', ended)
      dispatcher.emit('agent.runToolCall', started)
      dispatcher.emit('agent.runToolCall', ended)
      expect(turn.el.querySelectorAll('[data-block-kind="tool"]')).toHaveLength(1)
      expect(turn.el.querySelector('[data-block-kind="tool"]')).toBe(row)
      expect(row.nextElementSibling).toBe(next)
      expect(row.textContent).toContain('saved text')
      expect(row.textContent).toContain('0ms')
      expect(row.querySelector('[aria-label="Running"]')).toBeNull()
      dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })
      expect(dispatcher.calls.map((call) => call.method)).toEqual(['agent.ask'])
    } finally {
      manager.dispose()
      container.remove()
    }
  })

  it.each([false, true])(
    'repairs a terminal turn with one read (unavailable: %s)',
    async (unavailable) => {
      const container = document.body.appendChild(document.createElement('div'))
      const manager = new BlockManager(
        container,
        container.appendChild(document.createElement('div')),
        {
          snapshotStore: new CommandSnapshotStore(),
        },
      )
      try {
        const turn = manager.addAnswerBlock('question', '/repo')
        const { dispatcher, target } = makeTarget([], { openAnswer: () => turn })
        await target.submit('question')
        const identity = { runId: 7, entryId: 'answer-1' }
        const summary = {
          outcome: 'success',
          startedAt: null,
          durationMs: null,
          preview: 'recorded',
          truncated: null,
        } as const
        const tool: Caused = {
          entryId: 'lost',
          position: 1,
          kind: 'action',
          source: 'assistant',
          intent: 'files.read',
          effect: 'observe',
          opensBlock: false,
          args: {},
          resource: null,
          summary,
        }
        const before: Caused = {
          ...tool,
          entryId: 'before',
          position: 0,
          kind: 'text',
          intent: '',
          effect: null,
          args: null,
          summary: null,
        }
        dispatcher.caused = [before, tool, { ...before, entryId: 'after', position: 2 }]
        if (unavailable) dispatcher.refuse('ledger.get', 'ledger unavailable')

        dispatcher.emit('agent.runDelta', { ...identity, blockId: 'before', text: 'before' })
        dispatcher.emit('agent.runToolCall', {
          ...identity,
          phase: 'settled',
          actionEntryId: 'lost',
          summary,
        })
        dispatcher.emit('agent.runDelta', { ...identity, blockId: 'after', text: 'after' })
        dispatcher.emit('agent.runToolCall', {
          ...identity,
          phase: 'started',
          actionEntryId: 'pending',
          callId: 'same',
          tool: 'files.read',
          args: {},
          effect: 'observe',
          opensBlock: false,
        })
        const pending = turn.el.querySelector('[data-entry-id="pending"]')!
        expect(turn.el.querySelector('[data-entry-id="lost"]')).toBeNull()
        expect(pending.querySelector('[aria-label="Running"]')).not.toBeNull()
        expect(dispatcher.calls.map((call) => call.method)).toEqual(['agent.ask'])
        dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })
        dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })

        await vi.waitFor(() => expect(pending.textContent).toContain('Outcome unknown'))
        expect(pending.querySelector('[aria-label="Running"]')).toBeNull()
        expect(dispatcher.calls.filter((call) => call.method === 'ledger.get')).toEqual([
          { method: 'ledger.get', params: { id: 'answer-1' } },
        ])
        const order = Array.from(
          turn.el.querySelectorAll(':scope > .cmd-children > [data-entry-id]'),
        )
        expect(order.map((node) => node.getAttribute('data-entry-id'))).toEqual(
          unavailable ? ['before', 'after', 'pending'] : ['before', 'lost', 'after', 'pending'],
        )
        if (!unavailable) expect(order[1].textContent).toContain('recorded')
      } finally {
        manager.dispose()
        container.remove()
      }
    },
  )

  it('forwards terminal usage facts without deriving counts', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')
    const usage = { input: 104, output: 27, cacheRead: 40, cacheWrite: 8 }
    dispatcher.emit('agent.runState', { runId: 7, state: 'completed', usage })
    expect(handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', usage)
  })

  it('sends whole-block and row-window grant facts on the ask payload', async () => {
    const { dispatcher, handle, consumeGrants, target } = makeTarget([
      grant('item-1', 'git status', 'running'),
      grant('item-2', 'npm test', 'exited', { start: 4, count: 3 }),
    ])
    await target.submit('what does this screen mean?')

    expect(dispatcher.calls.some((call) => call.method === 'agent.captureFrame')).toBe(false)
    const ask = dispatcher.calls.find((call) => call.method === 'agent.ask')
    const params = ask!.params as {
      question: string
      attachedContent: {
        itemId: string
        command: string
        state: string
        start?: number
        count?: number
      }[]
    }
    expect(params.question).toBe('what does this screen mean?')
    expect(params.attachedContent).toEqual([
      { itemId: 'item-1', command: 'git status', state: 'running' },
      { itemId: 'item-2', command: 'npm test', state: 'exited', start: 4, count: 3 },
    ])
    expect(ask!.params).not.toHaveProperty('rows')
    expect(handle.el.dataset.entryId).toBe('answer-1')
    // The question carried the marks, so it takes them: the chip a person
    // sees before pressing Enter is spent by the question that used it.
    expect(consumeGrants).toHaveBeenCalledTimes(1)
  })
  it('preserves automatic frozen-frame provenance on the ask payload', async () => {
    const frozen = { ...grant('frame-1', 'top', 'running'), automatic: true as const }
    const { dispatcher, target } = makeTarget([frozen])

    await target.submit('what is on this frozen screen?')

    const ask = dispatcher.calls.find((call) => call.method === 'agent.ask')
    expect((ask!.params as { attachedContent: unknown[] }).attachedContent).toEqual([
      { itemId: 'frame-1', command: 'top', state: 'running', automatic: true },
    ])
  })

  it('sends an explicit empty grant list for a general question', async () => {
    const { dispatcher, target } = makeTarget()
    await target.submit('what is the capital of France?')

    expect(dispatcher.calls.some((call) => call.method === 'agent.captureFrame')).toBe(false)
    const ask = dispatcher.calls.find((call) => call.method === 'agent.ask')
    expect((ask!.params as { attachedContent: unknown[] }).attachedContent).toEqual([])
  })

  it('routes runDelta to the run’s block by runId and entryId', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')
    dispatcher.emit('agent.runDelta', {
      runId: 7,
      entryId: 'answer-1',
      blockId: 'text-1',
      seq: 0,
      text: 'hello',
    })
    expect(handle.append).toHaveBeenCalledWith('hello', 'text-1')
  })

  it('routes runDelta to the run’s block by runId and entryId', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')

    dispatcher.emit('agent.runDelta', {
      runId: 7,
      entryId: 'answer-1',
      blockId: 'text-1',
      seq: 0,
      text: 'hello',
    })
    dispatcher.emit('agent.runDelta', {
      runId: 7,
      entryId: 'answer-1',
      blockId: 'text-1',
      seq: 1,
      text: ' world',
    })
    expect(handle.append).toHaveBeenCalledTimes(2)
    expect(handle.append).toHaveBeenNthCalledWith(1, 'hello', 'text-1')
    expect(handle.append).toHaveBeenNthCalledWith(2, ' world', 'text-1')
  })

  it('hands on the BLOCK the chunk belongs to, so the renderer never cuts prose itself', async () => {
    // The boundary between two runs of prose is the BACKEND's (ADR-0040):
    // it opens a `text` child on the first delta after a call and seals it
    // when the next call arrives. The renderer's only job is to notice that
    // the id changed — which it cannot do if the id never reaches it.
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')

    dispatcher.emit('agent.runDelta', {
      runId: 7,
      entryId: 'answer-1',
      blockId: 'text-1',
      seq: 0,
      text: 'before',
    })
    dispatcher.emit('agent.runDelta', {
      runId: 7,
      entryId: 'answer-1',
      blockId: 'text-2',
      seq: 1,
      text: 'after',
    })
    expect(handle.append).toHaveBeenNthCalledWith(1, 'before', 'text-1')
    expect(handle.append).toHaveBeenNthCalledWith(2, 'after', 'text-2')
  })

  it('routes a tool call to the run’s block, ahead of the deltas written from it', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('what went wrong?')

    // The order the backend emits is the order the block is driven in — the
    // whole point of putting the call on the wire (nocx-shxv0).
    dispatcher.emit('agent.runToolCall', {
      phase: 'started',
      runId: 7,
      entryId: 'answer-1',
      callId: 'call_1',
      tool: 'files.read',
      args: { path: '/repo/a.txt', start: 3 },
      effect: 'observe',
      actionEntryId: 'entry-action-1',
      resource: { kind: 'path', id: '/repo/a.txt' },
    })
    dispatcher.emit('agent.runDelta', {
      runId: 7,
      entryId: 'answer-1',
      blockId: 'text-1',
      seq: 0,
      text: 'line 3',
    })

    // The ARGUMENTS come with it: they are what tells two calls of one tool
    // apart, and the block that draws the call is named from them
    // (ADR-0040).
    expect(handle.toolCall).toHaveBeenCalledWith({
      callId: 'call_1',
      tool: 'files.read',
      args: { path: '/repo/a.txt', start: 3 },
      effect: 'observe',
      resource: { kind: 'path', id: '/repo/a.txt' },
      // And the LEDGER handle: the call's expansion reaches its result
      // through this entry rather than through a second copy of the bytes
      // on this wire (nocx-hp8p2.13).
      actionEntryId: 'entry-action-1',
      opensBlock: undefined,
    })
    const callOrder = (handle.toolCall as ReturnType<typeof vi.fn>).mock.invocationCallOrder[0]
    const deltaOrder = (handle.append as ReturnType<typeof vi.fn>).mock.invocationCallOrder[0]
    expect(callOrder).toBeLessThan(deltaOrder)
  })

  it('a call that named no resource is handed on as absent, never as an empty one', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('is the tree clean?')

    dispatcher.emit('agent.runToolCall', {
      phase: 'started',
      runId: 7,
      entryId: 'answer-1',
      callId: 'call_9',
      tool: 'git.status',
      args: {},
      effect: 'observe',
      actionEntryId: 'entry-action-9',
      resource: null,
    })
    expect(handle.toolCall).toHaveBeenCalledWith({
      callId: 'call_9',
      tool: 'git.status',
      args: {},
      effect: 'observe',
      resource: undefined,
      actionEntryId: 'entry-action-9',
      opensBlock: undefined,
    })
  })

  // The closing frame of a step is not a second call (ALX-2838). `settled`
  // carries the identity the announcement already used and the RECORDED
  // account of the attempt; drawing a row from it would seat one step twice.
  it('does not draw a second row from a step\u2019s closing frame', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('what is in the file?')

    dispatcher.emit('agent.runToolCall', {
      phase: 'settled',
      runId: 7,
      entryId: 'answer-1',
      actionEntryId: 'entry-action-1',
      summary: {
        outcome: 'success',
        startedAt: 1700000000000,
        durationMs: 12,
        preview: 'hello',
        truncated: null,
      },
    })

    expect(handle.toolCall).not.toHaveBeenCalled()
    expect(handle.append).not.toHaveBeenCalled()
  })

  it('routes reasoning to the run’s block, and never through append', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('why?')

    dispatcher.emit('agent.runReasoning', { runId: 7, entryId: 'answer-1', text: 'thinking...' })
    expect(handle.reasoning).toHaveBeenCalledWith('thinking...')
    expect(handle.append).not.toHaveBeenCalled()
  })

  it('ignores a tool call and a reasoning chunk whose entryId does not match', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')

    dispatcher.emit('agent.runToolCall', {
      phase: 'started',
      runId: 7,
      entryId: 'some-other-answer',
      callId: 'call_1',
      tool: 'files.read',
      effect: 'observe',
      actionEntryId: 'entry-action-1',
    })
    dispatcher.emit('agent.runReasoning', {
      runId: 7,
      entryId: 'some-other-answer',
      text: 'stale',
    })
    expect(handle.toolCall).not.toHaveBeenCalled()
    expect(handle.reasoning).not.toHaveBeenCalled()
  })

  it('ignores a delta whose entryId does not match the run’s answer entry', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')

    dispatcher.emit('agent.runDelta', {
      runId: 7,
      entryId: 'some-other-answer',
      seq: 0,
      text: 'stale',
    })
    expect(handle.append).not.toHaveBeenCalled()
  })

  it('passes Stop to agent.cancel and closes from its reserved response without runState', async () => {
    const dispatcher = new FakeDispatcher()
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    let actions: RunningBlockActions | undefined
    const cancel = vi.fn(() =>
      Promise.resolve({
        runId: 7,
        state: 'cancelled' as const,
        cancelled: true as const,
        error: 'no local process group to signal — the execution keeps running',
        droppedDeltas: 2,
      }),
    )
    const onTurnEnd = vi.fn()
    const target = new AgentInputTarget({
      dispatcher: dispatcher as never,
      sessionId: () => 'session-a',
      cwd: () => '/repo',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer: vi.fn(
        (_question: string, _cwd: string, provided?: RunningBlockActions): AnswerBlockHandle => {
          actions = provided
          return handle
        },
      ),
      cancel,
      onRefusal: vi.fn(),
      onTurnEnd,
    })

    await target.submit('stop this turn')
    actions?.stop()
    await Promise.resolve()

    expect(cancel).toHaveBeenCalledTimes(1)
    expect(cancel).toHaveBeenCalledWith(7)
    expect(dispatcher.calls.some((call) => call.method === 'agent.cancel')).toBe(false)
    await vi.waitFor(() => expect(handle.close).toHaveBeenCalledTimes(1))
    expect(handle.append).toHaveBeenCalledWith(
      '— 2 chunks of the answer were dropped while streaming; the full answer was saved —',
    )
    expect(handle.close).toHaveBeenCalledWith(
      'cancelled',
      'no local process group to signal — the execution keeps running',
      undefined,
      undefined,
    )
    expect(onTurnEnd).toHaveBeenCalledTimes(1)
    dispatcher.emit('agent.runState', { runId: 7, state: 'cancelled' })
    expect(handle.close).toHaveBeenCalledTimes(1)
    expect(onTurnEnd).toHaveBeenCalledTimes(1)
  })

  it('a Stop pressed before the backend named the run is applied when it is', async () => {
    // The block is on screen the moment the question is handed over, and the
    // backend names the run a round trip later. A person who presses Stop in
    // that window is looking at a turn that IS running: the stop is reserved
    // and applied to the run when it appears, rather than refused because
    // there is no id to name yet (ALX-3359, 2026-12-09 11:46 MSK).
    const dispatcher = new FakeDispatcher()
    dispatcher.holdAsk = true
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    let actions: RunningBlockActions | undefined
    const cancel = vi.fn((runId: number) =>
      Promise.resolve({ runId, state: 'cancelled' as const, cancelled: true as const }),
    )
    const target = new AgentInputTarget({
      dispatcher: dispatcher as never,
      sessionId: () => 'session-a',
      cwd: () => '/repo',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer: vi.fn(
        (_q: string, _cwd: string, provided?: RunningBlockActions): AnswerBlockHandle => {
          actions = provided
          return handle
        },
      ),
      cancel,
      onRefusal: vi.fn(),
      onTurnEnd: vi.fn(),
    })

    const submitting = target.submit('stop before the run is named')
    // The block is on screen and reads as running, even with no run id yet —
    // this is what every Stop door (Escape, the ⋮ menu, the header's `□`)
    // asks before it will act.
    expect(actions).toBeDefined()
    expect(actions!.isActive(handle.el)).toBe(true)

    actions!.stop()
    expect(cancel).not.toHaveBeenCalled()

    dispatcher.releaseAsk()
    await submitting

    await vi.waitFor(() => expect(cancel).toHaveBeenCalledTimes(1))
    expect(cancel).toHaveBeenCalledWith(7)
    await vi.waitFor(() =>
      expect(handle.close).toHaveBeenCalledWith('cancelled', undefined, undefined, undefined),
    )
    expect(handle.close).toHaveBeenCalledTimes(1)
  })

  it('a running turn stays active until its terminal, and one Stop is one request', async () => {
    // Escape and the header's `□` are two doors to the SAME action object, and
    // the person can press both — or the same one twice — before the reply
    // lands. One run, one agent.cancel.
    const dispatcher = new FakeDispatcher()
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    let actions: RunningBlockActions | undefined
    const cancel = vi.fn((runId: number) =>
      Promise.resolve({ runId, state: 'cancelled' as const, cancelled: true as const }),
    )
    const target = new AgentInputTarget({
      dispatcher: dispatcher as never,
      sessionId: () => 'session-a',
      cwd: () => '/repo',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer: vi.fn(
        (_q: string, _cwd: string, provided?: RunningBlockActions): AnswerBlockHandle => {
          actions = provided
          return handle
        },
      ),
      cancel,
      onRefusal: vi.fn(),
      onTurnEnd: vi.fn(),
    })

    await target.submit('stop me')
    expect(actions!.isActive(handle.el)).toBe(true)
    actions!.stop()
    actions!.stop()
    expect(cancel).toHaveBeenCalledTimes(1)

    await vi.waitFor(() => expect(handle.close).toHaveBeenCalledTimes(1))
    // The turn is no longer shown in flight: every Stop door is closed, and
    // the header's button is gone with the running header.
    expect(actions!.isActive(handle.el)).toBe(false)
    actions!.stop()
    expect(cancel).toHaveBeenCalledTimes(1)
  })

  it('a turn whose stop is already sent is not active, so the next key is not swallowed', async () => {
    // `isActive` answers the question a Stop door asks before it acts on a KEY:
    // would stopping do anything now? While the stop is in flight the answer is
    // no — `stop()` is a no-op — and the keyboard has to hear that, or the
    // second Escape that was meant for the draft is eaten by a stop that never
    // runs. It is not the id question (a pre-ack turn is active) and it is not
    // the header's question (its `□` is deliberately ungated).
    const dispatcher = new FakeDispatcher()
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    let actions: RunningBlockActions | undefined
    const replies: { resolve: (value: AgentCancel) => void; reject: (e: Error) => void }[] = []
    const cancel = vi.fn(
      () =>
        new Promise<AgentCancel>((resolve, reject) => {
          replies.push({ resolve, reject })
        }),
    )
    const target = new AgentInputTarget({
      dispatcher: dispatcher as never,
      sessionId: () => 'session-a',
      cwd: () => '/repo',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer: vi.fn(
        (_q: string, _cwd: string, provided?: RunningBlockActions): AnswerBlockHandle => {
          actions = provided
          return handle
        },
      ),
      cancel,
      onRefusal: vi.fn(),
      onTurnEnd: vi.fn(),
    })

    await target.submit('stop me and hand Escape back')
    expect(actions!.isActive(handle.el)).toBe(true)
    actions!.stop()
    expect(cancel).toHaveBeenCalledTimes(1)
    // The request is out; the turn is still shown running, but there is no
    // second stop to make, so no door may claim the key.
    expect(actions!.isActive(handle.el)).toBe(false)
    expect(handle.close).not.toHaveBeenCalled()

    // A refusal is the one thing that gives the door back: the run was not
    // stopped, so Stop is live again.
    replies.shift()!.reject(new Error('the request was refused'))
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(actions!.isActive(handle.el)).toBe(true)
  })

  it('a refused stop leaves the turn shown as running and the Stop retryable', async () => {
    // The backend refused the request (a dropped socket, an unknown run):
    // nothing was stopped, so the block must keep claiming the turn is running
    // and its Stop must stay a live door — the person's only way out.
    const dispatcher = new FakeDispatcher()
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    let actions: RunningBlockActions | undefined
    // The test drives each reply, so "the request was refused" is a fact it
    // has delivered rather than a race it hopes to have won.
    const replies: { resolve: (value: AgentCancel) => void; reject: (e: Error) => void }[] = []
    const cancel = vi.fn(
      () =>
        new Promise<AgentCancel>((resolve, reject) => {
          replies.push({ resolve, reject })
        }),
    )
    const target = new AgentInputTarget({
      dispatcher: dispatcher as never,
      sessionId: () => 'session-a',
      cwd: () => '/repo',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer: vi.fn(
        (_q: string, _cwd: string, provided?: RunningBlockActions): AnswerBlockHandle => {
          actions = provided
          return handle
        },
      ),
      cancel,
      onRefusal: vi.fn(),
      onTurnEnd: vi.fn(),
    })

    await target.submit('stop me twice')
    actions!.stop()
    expect(cancel).toHaveBeenCalledTimes(1)
    replies.shift()!.reject(new Error('the request was refused'))
    // The refusal is handled on the promise's own microtask chain, which this
    // turn lets finish before asking the surface whether it is retryable:
    // nothing on screen changes when a stop is refused (the turn was running
    // and still is), so the handled refusal is the only fact to wait for.
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(actions!.isActive(handle.el)).toBe(true)
    expect(handle.close).not.toHaveBeenCalled()

    actions!.stop()
    expect(cancel).toHaveBeenCalledTimes(2)
    expect(cancel).toHaveBeenLastCalledWith(7)
    replies.shift()!.resolve({ runId: 7, state: 'cancelled', cancelled: true })
    await vi.waitFor(() => expect(handle.close).toHaveBeenCalledTimes(1))
    expect(actions!.isActive(handle.el)).toBe(false)
  })

  it('terminalizes once when runState wins the cancel-response race', async () => {
    const dispatcher = new FakeDispatcher()
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    let actions: RunningBlockActions | undefined
    let resolveCancel!: (value: {
      runId: number
      state: 'cancelled'
      cancelled: true
      droppedDeltas?: number
    }) => void
    const cancel = vi.fn(
      () =>
        new Promise<{ runId: number; state: 'cancelled'; cancelled: true; droppedDeltas?: number }>(
          (resolve) => {
            resolveCancel = resolve
          },
        ),
    )
    const onTurnEnd = vi.fn()
    const target = new AgentInputTarget({
      dispatcher: dispatcher as never,
      sessionId: () => 'session-a',
      cwd: () => '/repo',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer: vi.fn(
        (_q: string, _cwd: string, provided?: RunningBlockActions): AnswerBlockHandle => {
          actions = provided
          return handle
        },
      ),
      cancel,
      onRefusal: vi.fn(),
      onTurnEnd,
    })

    await target.submit('race the stop')
    actions?.stop()
    dispatcher.emit('agent.runState', { runId: 7, state: 'cancelled', droppedDeltas: 1 })
    resolveCancel({ runId: 7, state: 'cancelled', cancelled: true, droppedDeltas: 1 })
    await Promise.resolve()

    expect(handle.append).toHaveBeenCalledTimes(1)
    expect(handle.close).toHaveBeenCalledTimes(1)
    expect(onTurnEnd).toHaveBeenCalledTimes(1)
  })

  it('closes the block completed on the terminal state; failed carries the renderable reason', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')

    dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })
    expect(handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', undefined)
    expect(handle.close).toHaveBeenCalledTimes(1)

    await target.submit('q2')
    dispatcher.emit('agent.runState', {
      runId: 8,
      state: 'failed',
      error: 'the model returned no text',
    })
    expect(handle.close).toHaveBeenLastCalledWith(
      'failure',
      'the model returned no text',
      undefined,
      undefined,
    )

    await target.submit('q3')
    dispatcher.emit('agent.runState', { runId: 9, state: 'cancelled' })
    expect(handle.close).toHaveBeenLastCalledWith('cancelled', undefined, undefined, undefined)
  })

  it('closes the block on a runState with NO prior delta (failure before any text)', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')
    dispatcher.emit('agent.runState', {
      runId: 7,
      state: 'failed',
      error: 'the connection was lost',
    })
    expect(handle.close).toHaveBeenCalledWith(
      'failure',
      'the connection was lost',
      undefined,
      undefined,
    )
  })
})

describe('AgentInputTarget waiting seam (nocx-ex636)', () => {
  it('opens the answer block BEFORE the ask resolves, so the wait covers the run-start RPC', async () => {
    const dispatcher = new FakeDispatcher()
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    const openAnswer = vi.fn(() => handle)
    const target = new AgentInputTarget({
      dispatcher: dispatcher as never,
      cancel: vi.fn(() =>
        Promise.resolve({ runId: 0, state: 'cancelled' as const, cancelled: true as const }),
      ),
      sessionId: () => 's',
      cwd: () => '/',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer,
      onRefusal: vi.fn(),
    })
    // The ask is still in flight the moment submit returns its promise:
    // the block already exists — a slow run start is not silence.
    const pending = target.submit('q')
    expect(openAnswer).toHaveBeenCalledTimes(1)
    await pending
  })
  it('a refusal removes the speculative block — no run, no entry, no phantom question', async () => {
    const failDispatcher = {
      calls: [] as { method: string; params: unknown }[],
      call<T = unknown>(method: string): Promise<T> {
        if (method === 'agent.captureFrame') {
          return Promise.resolve({ frameId: 'frame-1' }) as Promise<T>
        }
        const err = new Error('no endpoint configured') as Error & { code?: number }
        err.code = -32603
        return Promise.reject(err)
      },
      subscribe: () => () => {},
    }
    const el = document.createElement('div')
    document.body.appendChild(el)
    const handle: AnswerBlockHandle = {
      id: 1,
      el,
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    const openAnswer = vi.fn(() => handle)
    const onRefusal = vi.fn()
    const target = new AgentInputTarget({
      dispatcher: failDispatcher as never,
      cancel: vi.fn(() =>
        Promise.resolve({ runId: 0, state: 'cancelled' as const, cancelled: true as const }),
      ),
      sessionId: () => 's',
      cwd: () => '/',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer,
      onRefusal,
    })
    await expect(target.submit('q')).rejects.toThrow('no endpoint configured')
    expect(openAnswer).toHaveBeenCalledTimes(1)
    expect(onRefusal).toHaveBeenCalledWith('no endpoint configured', handle.el)
    // The block that was opened in case the ask succeeded is gone.
    expect(el.isConnected).toBe(false)
  })
})

describe('AgentInputTarget refusal', () => {
  it('surfaces a no-endpoint refusal through onRefusal — the renderable condition, not a silent throw', async () => {
    const failDispatcher = {
      calls: [] as { method: string; params: unknown }[],
      call<T = unknown>(method: string): Promise<T> {
        if (method === 'agent.captureFrame') {
          return Promise.resolve({ frameId: 'frame-1' }) as Promise<T>
        }
        const err = new Error('no endpoint configured') as Error & { code?: number }
        err.code = -32603
        return Promise.reject(err)
      },
      subscribe: () => () => {},
    }
    const handle: AnswerBlockHandle = {
      id: 1,
      el: document.createElement('div'),
      append: vi.fn(),
      toolCall: vi.fn(),
      settleTool: vi.fn(() => false),
      hasRunningTools: vi.fn(() => false),
      finishTools: vi.fn(),
      reasoning: vi.fn(),
      notice: vi.fn(() => new BlockNotice({ text: '' })),
      steer: vi.fn(),
      close: vi.fn(),
    }
    const onRefusal = vi.fn()
    const target = new AgentInputTarget({
      dispatcher: failDispatcher as never,
      cancel: vi.fn(() =>
        Promise.resolve({ runId: 0, state: 'cancelled' as const, cancelled: true as const }),
      ),
      sessionId: () => 's',
      cwd: () => '/',
      steer: vi.fn(() => Promise.resolve({ runId: 0, outcome: 'steered' as const })),
      grants: () => [],
      consumeGrants: vi.fn(),
      openAnswer: () => handle,
      onRefusal,
    })
    await expect(target.submit('q')).rejects.toThrow('no endpoint configured')
    expect(onRefusal).toHaveBeenCalledWith('no endpoint configured', handle.el)
  })
})

describe('AgentInputTarget approval routing', () => {
  it('awaiting_approval keeps the block open and routable; the resume closes it (nocx-z9hj4)', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('will this need approval?')
    const runId = dispatcher.next.run - 1 // the run the ask minted
    expect(handle.el.dataset.entryId).toBe('answer-1')

    // The run suspends: the block stays OPEN (nothing closed) and the run
    // stays routable — the question is being decided elsewhere.
    dispatcher.emit('agent.runState', { runId, state: 'awaiting_approval' })
    expect(handle.close).not.toHaveBeenCalled()

    // The person approves; the resumed run streams into the SAME block —
    // a run deleted at awaiting_approval would drop these deltas.
    dispatcher.emit('agent.runDelta', {
      runId,
      entryId: 'answer-1',
      blockId: 'text-1',
      seq: 0,
      text: 'approved answer',
    })
    expect(handle.append).toHaveBeenCalledWith('approved answer', 'text-1')

    // The run completes: the block closes once.
    dispatcher.emit('agent.runState', { runId, state: 'completed' })
    expect(handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', undefined)
  })
})

describe('AgentInputTarget dropped-delta gap (nocx-dw3.1)', () => {
  it('marks the block when the terminal state names dropped chunks, then closes with the run’s earned state', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('will the stream hold?')
    const runId = dispatcher.next.run - 1 // the run the ask minted

    // Some deltas got through…
    dispatcher.emit('agent.runDelta', {
      runId,
      entryId: 'answer-1',
      seq: 0,
      text: 'partial answer',
    })

    // …and the terminal state names the count. The block marks the gap —
    // the full answer is saved, the live view is the incomplete part — and
    // closes SUCCESS: a dropped live delta is a visible bound, never a
    // reason to fail a run whose durable answer is whole (nocx-dw3.1).
    dispatcher.emit('agent.runState', { runId, state: 'completed', droppedDeltas: 2 })
    expect(handle.append).toHaveBeenCalledWith(
      '— 2 chunks of the answer were dropped while streaming; the full answer was saved —',
    )
    expect(handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', undefined)
  })

  it('names a single dropped chunk in the singular, and a clean close marks nothing', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')
    const runId = dispatcher.next.run - 1
    dispatcher.emit('agent.runState', { runId, state: 'completed', droppedDeltas: 1 })
    expect(handle.append).toHaveBeenCalledWith(
      '— part of the answer was dropped while streaming; the full answer was saved —',
    )

    // A completed run with no drops keeps the happy path's shape: no
    // marker, no body change — the gap sentence must never appear on an
    // intact stream.
    const clean = makeTarget()
    await clean.target.submit('clean')
    clean.dispatcher.emit('agent.runState', {
      runId: clean.dispatcher.next.run - 1,
      state: 'completed',
    })
    expect(clean.handle.append).not.toHaveBeenCalled()
    expect(clean.handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', undefined)
  })

  it('marks the gap on a failed run too — the reason and the gap are both facts', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('q')
    const runId = dispatcher.next.run - 1
    dispatcher.emit('agent.runState', {
      runId,
      state: 'failed',
      error: 'the model stopped mid-answer',
      droppedDeltas: 1,
    })
    expect(handle.append).toHaveBeenCalledWith(
      '— part of the answer was dropped while streaming; the full answer was saved —',
    )
    expect(handle.close).toHaveBeenCalledWith(
      'failure',
      'the model stopped mid-answer',
      undefined,
      undefined,
    )
  })
  it('shows named unavailable lease bounds while preserving a successful run', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('run without shell integration')
    const runId = dispatcher.next.run - 1

    dispatcher.emit('agent.runState', {
      runId,
      state: 'completed',
      unarmedBounds: [
        'the inactivity bound is not active because shell integration is unavailable',
        'the output bound is not active because shell integration is unavailable',
      ],
    })

    expect(handle.append).toHaveBeenCalledWith(
      '— the inactivity bound is not active because shell integration is unavailable; the output bound is not active because shell integration is unavailable; only the wall-clock deadline remains active —',
    )
    expect(handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', undefined)
  })
  /**
   * What the RUN says about ITSELF (nocx-4yjwk.1, design §5.3). Repeated
   * scope-widening asks are capped, and a run that stopped asking must say
   * so: a bound that goes quiet and reports nothing is the soft degrade
   * AGENTS.md forbids — the person is left to infer it from questions that
   * never arrive.
   */
  it('shows the notices a settled run states about itself', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('read every file under /repo')
    const runId = dispatcher.next.run - 1

    dispatcher.emit('agent.runState', {
      runId,
      state: 'completed',
      notices: ['this run stopped asking to widen a scope after three asks'],
    })

    expect(handle.append).toHaveBeenCalledWith(
      '— this run stopped asking to widen a scope after three asks —',
    )
    expect(handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', undefined)
  })

  it('says nothing extra when a run states no notices', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('a quiet run')
    const runId = dispatcher.next.run - 1

    dispatcher.emit('agent.runState', { runId, state: 'completed' })

    expect(handle.append).not.toHaveBeenCalled()
    expect(handle.close).toHaveBeenCalledWith('success', undefined, 'qwen3', undefined)
  })

  /**
   * Two different facts, two lines. A bound that could not be ARMED and a
   * bound the run stopped ASKING about are not the same sentence, and a
   * joined one would state the wrong one of them.
   */
  it('keeps notices and unarmed bounds as separate lines', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('a run with both')
    const runId = dispatcher.next.run - 1

    dispatcher.emit('agent.runState', {
      runId,
      state: 'completed',
      notices: ['this run stopped asking to widen a scope after three asks'],
      unarmedBounds: [
        'the inactivity bound is not active because shell integration is unavailable',
      ],
    })

    const lines = (handle.append as unknown as { mock: { calls: unknown[][] } }).mock.calls.map(
      (c) => c[0] as string,
    )
    expect(lines).toHaveLength(2)
    expect(lines).toContain('— this run stopped asking to widen a scope after three asks —')
    expect(lines).toContain(
      '— the inactivity bound is not active because shell integration is unavailable; only the wall-clock deadline remains active —',
    )
  })
})

describe('AgentInputTarget standing-answer receipt routing (nocx-2019q)', () => {
  const saved = (over: Record<string, unknown> = {}) => ({
    runId: '7',
    entryId: 'answer-1',
    approved: true,
    scope: 'always',
    rule: 'df -h',
    effect: 'observe',
    ruleId: 'rule-42',
    ...over,
  })

  it('draws the receipt on the turn that asked the question', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('will this need approval?')
    const runId = dispatcher.next.run - 1
    handle.el.dataset.entryId = 'answer-1'

    dispatcher.emit('agent.standingAnswerSaved', saved({ runId: String(runId) }))

    expect(handle.notice).toHaveBeenCalledTimes(1)
  })

  it('drops a receipt for a run this pane does not hold', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('will this need approval?')

    // Another pane's run. Routed by id exactly as a delta is, so it lands
    // where the question was asked and nowhere else.
    dispatcher.emit('agent.standingAnswerSaved', saved({ runId: '999' }))

    expect(handle.notice).not.toHaveBeenCalled()
  })

  /**
   * An empty entry is not a wildcard. The contract requires a non-empty one
   * (minLength 1) and the backend refuses to send a receipt without it, so
   * anything arriving with none is off-contract — and drawing it on whatever
   * block the run id found is the wrong block exactly as often as the right
   * one.
   */
  it('drops a receipt that names no entry at all', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('will this need approval?')
    const runId = dispatcher.next.run - 1
    handle.el.dataset.entryId = 'answer-1'

    dispatcher.emit('agent.standingAnswerSaved', saved({ runId: String(runId), entryId: '' }))

    expect(handle.notice).not.toHaveBeenCalled()
  })

  it('drops a receipt whose entry names a different block', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('will this need approval?')
    const runId = dispatcher.next.run - 1

    // A stale or misrouted notification: the same guard the deltas use, and
    // for the same reason — it must never be drawn on the wrong turn.
    dispatcher.emit(
      'agent.standingAnswerSaved',
      saved({ runId: String(runId), entryId: 'answer-elsewhere' }),
    )

    expect(handle.notice).not.toHaveBeenCalled()
  })
})

it('opens immediately, waits only for the model choice write, and steers without a preflight', async () => {
  let finishWrite!: () => void
  const pendingWrite = new Promise<void>((resolve) => {
    finishWrite = resolve
  })
  const beforeAsk = vi.fn(() => pendingWrite)
  const { target, dispatcher, handle, openAnswer } = makeTarget([], { beforeAsk })
  const sending = target.submit('help')
  expect(openAnswer).toHaveBeenCalledOnce()
  expect(beforeAsk).toHaveBeenCalledOnce()
  expect(dispatcher.calls).toEqual([])
  finishWrite()
  await sending
  await target.submit('more detail')
  expect(beforeAsk).toHaveBeenCalledOnce()
  expect(dispatcher.calls.map(({ method }) => method)).toEqual(['agent.ask', 'agent.steer'])
  dispatcher.emit('agent.runState', { runId: 7, state: 'completed', model: 'provider/actual' })
  expect(handle.close).toHaveBeenCalledWith('success', undefined, 'provider/actual', undefined)
})

describe('AgentInputTarget steering (nocx-a62cl.6.1)', () => {
  it('sends a message typed while the turn runs as agent.steer, not a second ask', async () => {
    const { dispatcher, handle, consumeGrants, target } = makeTarget()
    await target.submit('what is in the log?')
    // The question spent the marks it carried; from here the pane is clear,
    // so anything taken below was taken by the steer.
    consumeGrants.mockClear()

    await target.submit('also check the second log')

    const steer = dispatcher.calls.find((call) => call.method === 'agent.steer')
    expect(steer!.params).toEqual({ runId: 7, text: 'also check the second log' })
    expect(dispatcher.calls.filter((call) => call.method === 'agent.ask')).toHaveLength(1)
    // The same turn shows it: no second answer block, and the message lands in
    // the block that is still being written.
    expect(handle.steer).toHaveBeenCalledWith('also check the second log', 'steered')
    // The marks the person made belong to their next QUESTION: this submit
    // carried none of them, so dropping them would throw away a choice
    // nothing used.
    expect(consumeGrants).not.toHaveBeenCalled()
  })

  it('asks again once the turn has ended', async () => {
    const { dispatcher, target } = makeTarget()
    await target.submit('first question')
    dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })

    await target.submit('second question')

    expect(dispatcher.calls.filter((call) => call.method === 'agent.ask')).toHaveLength(2)
    expect(dispatcher.calls.some((call) => call.method === 'agent.steer')).toBe(false)
  })

  it('says so when the message could not be delivered, and does not draw it', async () => {
    const { dispatcher, handle, onRefusal, target } = makeTarget()
    await target.submit('what is in the log?')
    dispatcher.refuse('agent.steer', 'harness: the turn is not running')

    await expect(target.submit('too late')).rejects.toThrow('the turn is not running')

    expect(onRefusal).toHaveBeenCalledWith('harness: the turn is not running')
    expect(handle.steer).not.toHaveBeenCalled()
  })
})

describe('AgentInputTarget and a message the turn could not take (nocx-a62cl.6.3)', () => {
  it('draws it as kept, and asks it as the next question when the turn ends', async () => {
    const { dispatcher, handle, target } = makeTarget()
    await target.submit('what is in the log?')
    dispatcher.steerOutcome = 'next_question'

    await target.submit('ask me the other thing instead')

    // The message is drawn where the person sent it, marked as kept — this
    // answer will not be its answer.
    expect(handle.steer).toHaveBeenCalledWith('ask me the other thing instead', 'next_question')
    // Nothing asked it yet: the conversation still has the turn that could not
    // take it.
    expect(dispatcher.calls.filter((call) => call.method === 'agent.ask')).toHaveLength(1)

    dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })

    // Its question opens a block of its own, after the turn it could not join.
    await expect
      .poll(() => dispatcher.calls.filter((call) => call.method === 'agent.ask').length)
      .toBe(2)
    const next = dispatcher.calls.filter((call) => call.method === 'agent.ask')[1]
    expect((next.params as { question: string }).question).toBe('ask me the other thing instead')
  })

  it('asks it after a cancelled turn too — the message is not lost', async () => {
    const { dispatcher, target } = makeTarget()
    await target.submit('what is in the log?')
    dispatcher.steerOutcome = 'next_question'
    await target.submit('ask me the other thing instead')

    dispatcher.emit('agent.runState', { runId: 7, state: 'cancelled' })

    await expect
      .poll(() => dispatcher.calls.filter((call) => call.method === 'agent.ask').length)
      .toBe(2)
  })

  it('keeps the order of several kept messages', async () => {
    const { dispatcher, target } = makeTarget()
    await target.submit('first question')
    dispatcher.steerOutcome = 'next_question'
    await target.submit('one')
    await target.submit('two')

    dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })

    await expect
      .poll(() => dispatcher.calls.filter((call) => call.method === 'agent.ask').length)
      .toBeGreaterThanOrEqual(2)
    const questions = dispatcher.calls
      .filter((call) => call.method === 'agent.ask')
      .map((call) => (call.params as { question: string }).question)
    expect(questions[1]).toBe('one')
  })
})

describe('a message the agent took and the cancel dropped (nocx-a62cl.6.3)', () => {
  it('restates its line as waiting and asks it as the next question', async () => {
    const { dispatcher, handle, steeredLines, target } = makeTarget()
    await target.submit('what is in the log?')
    await target.submit('ask me the other thing instead')
    expect(handle.steer).toHaveBeenCalledWith('ask me the other thing instead', 'steered')
    const line = steeredLines[0]
    const markQueued = vi.spyOn(line, 'markQueued')

    // The agent had it queued; the cancel dropped it and named it.
    dispatcher.emit('agent.runState', {
      runId: 7,
      state: 'cancelled',
      droppedSteers: ['ask me the other thing instead'],
    })

    // The line already on screen says so now — the same words, marked — and
    // the message is asked as the conversation's next question.
    expect(markQueued).toHaveBeenCalledTimes(1)
    await expect
      .poll(() => dispatcher.calls.filter((call) => call.method === 'agent.ask').length)
      .toBe(2)
    const next = dispatcher.calls.filter((call) => call.method === 'agent.ask')[1]
    expect((next.params as { question: string }).question).toBe('ask me the other thing instead')
  })

  it('asks a dropped message it did not draw — it is still the person\u2019s', async () => {
    const { dispatcher, target } = makeTarget()
    await target.submit('what is in the log?')

    dispatcher.emit('agent.runState', {
      runId: 7,
      state: 'cancelled',
      droppedSteers: ['an extension queued this'],
    })

    await expect
      .poll(() => dispatcher.calls.filter((call) => call.method === 'agent.ask').length)
      .toBe(2)
    const next = dispatcher.calls.filter((call) => call.method === 'agent.ask')[1]
    expect((next.params as { question: string }).question).toBe('an extension queued this')
  })
})

describe('I1 — one disposition per message, whatever the order of events (nocx-a62cl.6.1)', () => {
  it('asks a message whose next_question reply lands AFTER the turn ended', async () => {
    const { dispatcher, target } = makeTarget()
    await target.submit('what is in the log?')
    dispatcher.holdSteer = true
    const steering = target.submit('ask me the other thing instead')

    // The run terminalizes first: the renderer's queue was empty when it did.
    dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })
    // ...and only then does the backend say the message was kept.
    dispatcher.releaseSteer('next_question')
    await steering

    await expect
      .poll(() => dispatcher.calls.filter((call) => call.method === 'agent.ask').length)
      .toBe(2)
    const next = dispatcher.calls.filter((call) => call.method === 'agent.ask')[1]
    expect((next.params as { question: string }).question).toBe('ask me the other thing instead')
  })

  it('keeps one question in flight when several kept replies arrive together', async () => {
    const { dispatcher, target } = makeTarget()
    await target.submit('what is in the log?')
    dispatcher.holdSteer = true
    const first = target.submit('one')
    const second = target.submit('two')

    // The run is gone, and both replies land without a turn to queue behind.
    dispatcher.emit('agent.runState', { runId: 7, state: 'completed' })
    dispatcher.releaseSteer('next_question')
    dispatcher.releaseSteer('next_question')
    await Promise.all([first, second])

    // One question is asked — the conversation cannot run two — and the other
    // waits for it.
    await expect
      .poll(() => dispatcher.calls.filter((call) => call.method === 'agent.ask').length)
      .toBe(2)
    const asked = dispatcher.calls
      .filter((call) => call.method === 'agent.ask')
      .map((call) => (call.params as { question: string }).question)
    expect(asked[1]).toBe('one')
  })
})
