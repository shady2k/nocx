import { describe, expect, it, vi } from 'vitest'
import { mountRunCommandHandler, type AgentRunCompletion } from './run-command'
import type { Dispatcher } from './dispatcher'

// The renderer half of the run tool (nocx-tjppv): the backend asks
// (agent.runRequest), the renderer submits the command through the SAME
// submit path a person uses — block, ledger entry, attempt, artifact — and
// answers (agent.runResolved) with the completed run body. These tests
// verify the renderer-initiated request seam: it routes by session and answers
// honestly when the content cannot submit.

function scriptedDispatcher() {
  const handlers = new Map<string, (params: unknown) => void>()
  const calls: { method: string; params: unknown }[] = []
  const dispatcher = {
    subscribe: (method: string, handler: (params: unknown) => void) => {
      handlers.set(method, handler)
      return () => handlers.delete(method)
    },
    call: vi.fn((method: string, params: unknown) => {
      calls.push({ method, params })
      return Promise.resolve({ refused: true })
    }),
  }
  return {
    ...dispatcher,
    handlers,
    calls,
  }
}

const completion: AgentRunCompletion = {
  entryId: 'entry-7',
  exitCode: 0,
  status: 'success',
  stopped: false,
  total: 2,
  start: 0,
  end: 2,
  text: 'file1\nfile2',
}

describe('mountRunCommandHandler — the renderer half of the run tool', () => {
  it('submits the command through the content seam and resolves completed with the run body', async () => {
    const d = scriptedDispatcher()
    const submitAgentCommand = vi.fn(() => Promise.resolve(completion))
    const content = { sessionId: () => 'session-a', submitAgentCommand }
    mountRunCommandHandler(d as unknown as Dispatcher, (sid) =>
      sid === 'session-a' ? content : null,
    )

    const origin = { runId: 7, turnEntryId: 'turn-1', actionEntryId: 'act-1' }
    d.handlers.get('agent.runRequest')!({
      requestId: 'req-1',
      sessionId: 'session-a',
      command: 'ls -la',
      origin,
    })

    // The action the request named reaches the submit untouched: it is the
    // step the block may be seated in, and only the content that holds the
    // submission can prove it (ALX-2838).
    await vi.waitFor(() =>
      expect(submitAgentCommand).toHaveBeenCalledWith(
        'ls -la',
        'req-1',
        expect.any(AbortSignal),
        origin,
      ),
    )
    await vi.waitFor(() => expect(d.call).toHaveBeenCalled())
    expect(d.calls[0].method).toBe('agent.runResolved')
    const params = d.calls[0].params as Record<string, unknown>
    expect(params.requestId).toBe('req-1')
    expect(params.outcome).toBe('completed')
    expect(params.entryId).toBe('entry-7')
    expect(params.exitCode).toBe(0)
    expect(params.status).toBe('success')
    expect(params.stopped).toBe(false)
    expect(params.text).toBe('file1\nfile2')
  })

  it('answers failed honestly when no tab holds the session', async () => {
    const d = scriptedDispatcher()
    mountRunCommandHandler(d as unknown as Dispatcher, () => null)

    d.handlers.get('agent.runRequest')!({ requestId: 'req-2', sessionId: 'gone', command: 'ls' })

    await vi.waitFor(() => expect(d.call).toHaveBeenCalled())
    const params = d.calls[0].params as Record<string, unknown>
    expect(d.calls[0].method).toBe('agent.runResolved')
    expect(params.outcome).toBe('failed')
    expect(params.stopped).toBe(false)
  })

  it('answers failed honestly when the submission itself fails', async () => {
    const d = scriptedDispatcher()
    const submitAgentCommand = vi.fn(() =>
      Promise.reject(new Error('the agent lane is not prompt-ready')),
    )
    mountRunCommandHandler(d as unknown as Dispatcher, () => ({
      sessionId: () => 'session-a',
      submitAgentCommand,
    }))

    d.handlers.get('agent.runRequest')!({
      requestId: 'req-3',
      sessionId: 'session-a',
      command: 'ls',
    })

    await vi.waitFor(() => expect(d.call).toHaveBeenCalled())
    const params = d.calls[0].params as Record<string, unknown>
    expect(d.calls[0].method).toBe('agent.runResolved')
    expect(params.outcome).toBe('failed')
    expect(params.stopped).toBe(false)
  })
  it('withdraws a submission before its renderer writes and stays silent', async () => {
    const d = scriptedDispatcher()
    let release!: () => void
    let wrote = false
    const submitAgentCommand = vi.fn(
      (_command: string, _requestId: string, signal?: AbortSignal) =>
        new Promise<AgentRunCompletion>((resolve, reject) => {
          release = () => {
            if (signal?.aborted) {
              reject(new Error('submission withdrawn'))
              return
            }
            wrote = true
            resolve(completion)
          }
        }),
    )
    mountRunCommandHandler(d as unknown as Dispatcher, () => ({
      sessionId: () => 'session-a',
      submitAgentCommand,
    }))

    d.handlers.get('agent.runRequest')!({
      requestId: 'req-cancel',
      sessionId: 'session-a',
      command: 'touch pid',
    })
    await vi.waitFor(() => expect(submitAgentCommand).toHaveBeenCalled())

    d.handlers.get('agent.runCancel')!({ requestId: 'req-cancel' })
    release()
    await Promise.resolve()
    await Promise.resolve()

    expect(wrote).toBe(false)
    expect(d.call).not.toHaveBeenCalled()
  })

  it('does not submit the same pending broker request a second time', async () => {
    const d = scriptedDispatcher()
    let finish!: (result: AgentRunCompletion) => void
    const pending = new Promise<AgentRunCompletion>((resolve) => {
      finish = resolve
    })
    const submitAgentCommand = vi.fn(() => pending)
    const dispose = mountRunCommandHandler(d as unknown as Dispatcher, () => ({
      sessionId: () => 'session-a',
      submitAgentCommand,
    }))
    try {
      const request = { requestId: 'req-duplicate', sessionId: 'session-a', command: 'pwd' }
      d.handlers.get('agent.runRequest')!(request)
      d.handlers.get('agent.runRequest')!(request)
      expect(submitAgentCommand).toHaveBeenCalledOnce()
      finish(completion)
      await vi.waitFor(() => expect(d.call).toHaveBeenCalledOnce())
    } finally {
      dispose()
    }
  })

  it('ignores a malformed request (no requestId, sessionId or command)', async () => {
    const d = scriptedDispatcher()
    const submitAgentCommand = vi.fn()
    mountRunCommandHandler(d as unknown as Dispatcher, () => ({
      sessionId: () => 'session-a',
      submitAgentCommand,
    }))

    d.handlers.get('agent.runRequest')!({ requestId: 'req-4' })
    d.handlers.get('agent.runRequest')!({ sessionId: 'session-a' })
    d.handlers.get('agent.runRequest')!({ requestId: 'req-5', sessionId: 'session-a' })

    // Flush the microtask queue: a malformed request must schedule nothing,
    // so no waitFor is possible — the flush proves no async work was started.
    await Promise.resolve()
    await Promise.resolve()
    expect(submitAgentCommand).not.toHaveBeenCalled()
    expect(d.call).not.toHaveBeenCalled()
  })
})
