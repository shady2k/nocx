// The renderer half of the run tool (nocx-tjppv): the backend asks
// (agent.runRequest), the renderer submits the command through the SAME
// submit path a person uses — the terminal content's own orchestration
// (block, ledger entry, attempt, output artifact — all minted at submit,
// with the agent's author, design §3.1) — waits for the completion, and
// answers (agent.runResolved) with the entry id, the exit status and a
// window of the output. The backend never writes to the PTY (design §2.1):
// session.Write exists and is the shortest path, and it is deliberately
// not used, because a byte written straight to the pty would exist with no
// entry — a second input surface, and an invisible one.
//
// The session the request names has already been narrowed by the run's
// grant before it left the backend; the renderer's only job is to submit
// through its own lane's ordinary path or answer honestly why it cannot (a
// session it does not know, a submission refused). The renderer never
// learns the word "grant" (design §2.2) — it cannot widen anything, only
// answer.

import type { Dispatcher } from './dispatcher'
import type { AgentRunRequest } from './generated/agent.runRequest'
import type { AgentRunResolved } from './generated/agent.runResolved'

/** The Ask action a run request belongs to (contracts/agent.runRequest): the
 *  three ids the backend's recorded attempt carries. It addresses the STEP a
 *  command's block may be seated in — never the request itself, which the
 *  broker's requestId addresses, and never execution, which the sessionId
 *  addresses. */
export type RunRequestOrigin = NonNullable<AgentRunRequest['origin']>

/** The renderer-side clamp on one run resolution's output text (the Go
 *  transport's maxRunOutputWindowChars is the same bound, stated on its
 *  side of the wire): the model reads this much output per command, and the
 *  window statement says how much more the block holds. The output budget
 *  of the lease (ADR-0020 decision 2) is its own bead; this is the wire
 *  bound that exists today. */
export const MAX_RUN_OUTPUT_WINDOW_CHARS = 64 << 10 // 64 KiB of output text

/** The completed run body a submitted command resolves with: the entry id
 *  the command was accepted under (minted at submit by the ordinary path),
 *  the exit status of the completed block (null when it froze without one —
 *  an entered environment), total (the block's output line count), the span
 *  of the window actually returned and its text. The window is clamped by
 *  the renderer: a long output is answered honestly, never truncated
 *  silently — the total tells the model how much more the block holds. The
 *  stopped fact is explicit renderer evidence and is never inferred from
 *  the exit code. */
export interface AgentRunCompletion {
  entryId: string
  exitCode: number | null
  status: 'success' | 'failure' | 'entered' | 'unknown'
  stopped: boolean
  total: number
  start: number
  end: number
  text: string
}

/** The seam the handler submits through: the terminal content that owns the
 *  lane's session. submitAgentCommand runs the SAME submit orchestration a
 *  person's Enter runs — the ledger record, the running block, the
 *  lifecycle attempt, the paste+CR delivery — with the agent's author, and
 *  resolves when the block freezes. The signal is aborted when the broker
 *  withdraws this request before execution. */
export interface RunCommandContent {
  sessionId(): string
  submitAgentCommand(
    command: string,
    requestId: string,
    signal?: AbortSignal,
    /** The Ask action that asked, as the wire stated it; null for a request
     *  genuinely bound to no Ask action. */
    origin?: RunRequestOrigin | null,
  ): Promise<AgentRunCompletion>
}

/** Mount the run pull handler on the app's dispatcher. Returns the
 *  unsubscribe function. findContent resolves a session id to the terminal
 *  content that owns its lane; null when no tab holds the session (a closed
 *  tab, a viewer tab), which is answered honestly as a failed submission. */
export function mountRunCommandHandler(
  dispatcher: Dispatcher,
  findContent: (sessionId: string) => RunCommandContent | null,
): () => void {
  const cancelled = new Set<string>()
  const active = new Map<string, AbortController>()
  const unsubscribeCancel = dispatcher.subscribe('agent.runCancel', (params) => {
    const p = params as { requestId?: unknown }
    if (!p || typeof p.requestId !== 'string' || p.requestId === '') return
    cancelled.add(p.requestId)
    active.get(p.requestId)?.abort()
  })
  const unsubscribeRequest = dispatcher.subscribe('agent.runRequest', (params) => {
    const p = params as AgentRunRequest
    if (!p || !p.requestId || !p.sessionId || !p.command || active.has(p.requestId)) return
    const controller = new AbortController()
    active.set(p.requestId, controller)
    void answerRun(dispatcher, findContent, p, controller, cancelled, active)
  })
  return () => {
    unsubscribeRequest()
    unsubscribeCancel()
    for (const controller of active.values()) controller.abort()
    active.clear()
    cancelled.clear()
  }
}

async function answerRun(
  dispatcher: Dispatcher,
  findContent: (sessionId: string) => RunCommandContent | null,
  p: AgentRunRequest,
  controller: AbortController,
  cancelled: Set<string>,
  active: Map<string, AbortController>,
): Promise<void> {
  const isCancelled = (): boolean => controller.signal.aborted || cancelled.has(p.requestId)
  try {
    if (isCancelled()) return
    const content = findContent(p.sessionId)
    if (!content) {
      if (!isCancelled()) {
        resolve(dispatcher, {
          requestId: p.requestId,
          outcome: 'failed',
          stopped: false,
          error: `no such session: ${p.sessionId}`,
        })
      }
      return
    }
    const run = await content.submitAgentCommand(
      p.command,
      p.requestId,
      controller.signal,
      p.origin,
    )
    if (isCancelled()) return
    resolve(dispatcher, {
      requestId: p.requestId,
      outcome: 'completed',
      entryId: run.entryId,
      exitCode: run.exitCode,
      status: run.status,
      stopped: run.stopped,
      total: run.total,
      start: run.start,
      end: run.end,
      text: run.text,
    })
  } catch (err) {
    if (isCancelled()) return
    // An honest "failed": the submission could not be made or completed.
    // The backend answers the pending request with the sentence rather than
    // hanging the run.
    const reason = err instanceof Error ? err.message : String(err)
    resolve(dispatcher, {
      requestId: p.requestId,
      outcome: 'failed',
      stopped: false,
      error: reason,
    })
  } finally {
    active.delete(p.requestId)
  }
}

function resolve(dispatcher: Dispatcher, params: AgentRunResolved): void {
  dispatcher.call('agent.runResolved', params).catch(() => {
    // The broker refused the resolution (a stale request id — the request
    // timed out or was dropped while the command ran). That is the server's
    // honest answer to a request that is gone; nothing to do here but stop.
    console.warn('nocx: run resolution refused (stale request?)')
  })
}
