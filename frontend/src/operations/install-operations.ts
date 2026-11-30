// Install operations — the Operations source for a helper installation the
// backend started by itself (ADR-tyekqwf3, nocx-oalo1.8.6).
//
// ## Why a row exists here at all
//
// An install below a connection is work a person is watching: the first
// connection to a host copies a 15 MB helper before the host can serve Git,
// Files or Ports, and nothing else on screen says why. The row is a fact of
// the BACKEND (it belongs to the connection, not to the tab that opened it),
// so the renderer learns it from `operation.row` rather than from a call it
// made — the same shape a transfer's row arrives in, through a source.
//
// ## What this source deliberately does not own
//
// No Cancel. Stopping this work means changing the host's mode or the
// machine's consent, and both are decisions of the connection, not of a row
// (ADR-tyekqwf3, superseding §8's "one cancel each item owns" for this work).
// No finished entry either: the install's outcome is the connection's own
// axis (`pane.connection`'s helper), so a row that stayed behind to say "Done"
// would be a second report of it.
//
// ## The two rules a frame must pass
//
// A `progress` is drawn only for a live operationId and a revision newer than
// the one applied — the backend coalesces frames, and a socket can be handed
// a replay after a frame it has already drawn. `started` is the replay as well
// as the beginning, so it replaces the row it names. On a socket break this
// source clears itself: the next registration replays the live rows, and a
// row kept from the dead socket would be a second row for one attempt.

import { createSignal } from 'solid-js'
import type { Dispatcher } from '../dispatcher'
import type { OperationRow } from '../generated/operation.row'
import type { Operation, OperationSource } from './operations'

/** The one notification this source reads. */
const METHOD = 'operation.row'

export interface InstallOperations {
  /** The Operations source, read by the model. */
  source: OperationSource
  /** Stop observing. */
  dispose: () => void
}

/** The slice of the dispatcher this source needs, so a test can hand it a
 *  fake without constructing a socket. */
export type OperationRowSubscriber = Pick<Dispatcher, 'subscribe' | 'onDisconnect'>

export function installOperations(dispatcher: OperationRowSubscriber): InstallOperations {
  const [rows, setRows] = createSignal<Operation[]>([])

  // The newest revision applied per live attempt, and when its row appeared.
  // The map is the whole of the "live id" rule; a row is live from `started`
  // to `ended` and nothing else may move it.
  const live = new Map<string, { revision: number; startedAt: number }>()

  const rowID = (operationId: string): string => `install:${operationId}`

  const remove = (operationId: string): void => {
    if (!live.delete(operationId)) return
    const id = rowID(operationId)
    setRows((previous) => previous.filter((row) => row.id !== id))
  }

  const onRow = (params: unknown): void => {
    const row = params as OperationRow | null
    if (row === null || typeof row !== 'object') return
    if (typeof row.operationId !== 'string' || row.operationId === '') return

    if (row.event === 'ended') {
      remove(row.operationId)
      return
    }
    if (row.event !== 'started' && row.event !== 'progress') return

    if (typeof row.revision !== 'number') return

    const held = live.get(row.operationId)
    if (row.event === 'progress') {
      // Only a live row may move, and only forwards: a frame the backend
      // coalesced away is stale, and a replay is not a move at all.
      if (held === undefined || typeof row.revision !== 'number' || row.revision <= held.revision) {
        return
      }
    }

    // The counters say what the stage can measure. total 0 is the wire's word
    // for "not measurable" (a verification read), which the row draws as no
    // measurement rather than as a zero-size bar.
    const measurable = row.total > 0
    const operation: Operation = {
      id: rowID(row.operationId),
      kind: 'install',
      title: row.title,
      // An install has no destination path; the machine is the whole of where
      // this work is, and a path must not reach the row at all.
      destination: '',
      machine: row.machine,
      phase: 'running',
      done: measurable ? row.done : null,
      total: measurable ? row.total : null,
      speedBytesPerSecond: null,
      error: null,
      startedAt: held?.startedAt ?? Date.now(),
      endedAt: null,
      cancel: null,
    }
    live.set(row.operationId, { revision: row.revision, startedAt: operation.startedAt ?? 0 })
    setRows((previous) => {
      const at = previous.findIndex((entry) => entry.id === operation.id)
      if (at < 0) return [...previous, operation]
      const next = previous.slice()
      next[at] = operation
      return next
    })
  }

  // Registered HERE, before the caller starts the dispatcher: a notification
  // that arrives while the socket is opening must not be dropped for want of
  // a handler (main.tsx builds every source before dispatcher.start()).
  const unsubscribe = dispatcher.subscribe(METHOD, onRow)
  const offDisconnect = dispatcher.onDisconnect(() => {
    live.clear()
    setRows([])
  })

  return {
    source: rows,
    dispose: () => {
      unsubscribe()
      offDisconnect()
      live.clear()
      setRows([])
    },
  }
}
