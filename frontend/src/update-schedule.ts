/**
 * update-schedule — WHEN the update check runs (nocx-1ebrs.66.1.1).
 *
 * Before this module the check ran at startup and every 24 hours, so a window
 * kept open for days could sit through a whole release without hearing about
 * it: the person who needs an update most is the one who never closes the app.
 * The owner decided the rule: startup, on wake from sleep and on window focus —
 * at most once an hour — plus every four hours.
 *
 * ONE MECHANISM, NOT TWO. "At most once an hour" is stated as an interval
 * since the last check, and every trigger asks the same question through it:
 * the startup call, the wake signal, the four-hourly tick. A rule written as
 * two (a throttle for focus and an interval for the timer) is two rules that
 * agree until somebody changes one; this way the four-hour tick is simply a
 * trigger that always finds the hour elapsed.
 *
 * A FAILED CHECK IS STILL A CHECK. The timestamp is taken before the call, so
 * a broken network is not re-probed on every focus and every wake. What
 * happened is not lost: `update-check.ts` owns that outcome and shows it in
 * About and in the log.
 *
 * ONE CHECK IN FLIGHT. A focus arriving while a download-sized check is still
 * running must not start a second one — the second answer would race the first
 * into the same announcement.
 *
 * NOTHING IS CHECKED BEFORE THE WINDOW CAN REACH ITS BACKEND (review of
 * nocx-vh2hr.1.35, major 1). The startup call ran before `dispatcher.start()`,
 * so the stored channel could not be read and the check failed on its own
 * settings read; the connection that followed found the saved channel equal to
 * the one already known and never checked again, so a quiet window sat without
 * hearing about a release until the four-hour tick. Readiness is therefore a
 * DEPENDENCY of the schedule, not something the composition root guesses at:
 * the first check runs when the control plane is online, and a focus or a tick
 * that arrives before that burns neither the hour nor a check.
 */
import { log } from './log'
import type { ConnectionState } from './dispatcher'
import { documentWakeSource, type WakeSource } from './wake-source'

/** An hour between automatic checks, from whichever trigger fires first. */
export const HOUR_MS = 60 * 60 * 1000

/** The floor: even a window nobody touches checks again this often. */
export const PERIOD_MS = 4 * HOUR_MS

/** The two timer calls this module needs. Injected so a test drives time
 *  without waiting for it (the repository's rule: no test depends on timing —
 *  which this module's own behaviour is entirely about). */
export interface UpdateScheduleTimers {
  setInterval(handler: () => void, ms: number): unknown
  clearInterval(handle: unknown): void
}

const globalTimers: UpdateScheduleTimers = {
  setInterval: (handler, ms) => globalThis.setInterval(handler, ms),
  clearInterval: (handle) => globalThis.clearInterval(handle as ReturnType<typeof setInterval>),
}

export interface UpdateScheduleDeps {
  /** One update check — `updateCheck.run()`. It owns its own outcome, so a
   *  failure it reports never reaches this module as a rejection. A plain
   *  value is allowed as well as a promise: the schedule waits for whichever
   *  it gets, so a caller with a synchronous check needs no wrapper. */
  check: () => unknown
  /** Where "the machine came back" comes from. Defaults to the document's own
   *  signal, which the pane wake reporter reads through the same owner. */
  wake?: WakeSource
  /** Resolves once the window can reach its backend — [connectedOnce] on the
   *  dispatcher. Absent, the first check is due immediately (a test's own
   *  answer, and an embedding with no socket to wait for). */
  ready?: Promise<void>
  timers?: UpdateScheduleTimers
  now?: () => number
  /** Overridable for tests; production takes the two constants above. */
  throttleMs?: number
  periodMs?: number
}

/**
 * Start the schedule and return its stop function.
 *
 * The first check is due immediately: the timestamp starts at negative
 * infinity rather than at zero, because zero is a real reading on an injected
 * clock and would swallow the startup check on a machine whose clock is young.
 */
export function startUpdateSchedule(deps: UpdateScheduleDeps): () => void {
  const wake = deps.wake ?? documentWakeSource
  const timers = deps.timers ?? globalTimers
  const now = deps.now ?? (() => Date.now())
  const throttleMs = deps.throttleMs ?? HOUR_MS
  const periodMs = deps.periodMs ?? PERIOD_MS

  let lastCheck = Number.NEGATIVE_INFINITY
  let inFlight = false
  let stopped = false
  /** False until the window can reach its backend; no trigger checks before. */
  let armed = deps.ready === undefined

  const runDue = (): void => {
    if (stopped || inFlight || !armed) return
    const at = now()
    if (at - lastCheck < throttleMs) return
    // Taken BEFORE the call: a check that fails is a check that happened.
    lastCheck = at
    inFlight = true
    void (async () => {
      try {
        await deps.check()
      } catch (err) {
        // `check` owns its own failures, so this is only reachable when the
        // check threw before it could record anything. Never swallow it: a
        // schedule that quietly stopped working is a soft degrade nobody sees.
        log.warn('update schedule: the check threw outside its outcome owner', {
          reason: err instanceof Error ? err.message : String(err),
        })
      } finally {
        inFlight = false
      }
    })()
  }

  runDue()
  // The first check, once the window has a control plane to ask (review of
  // nocx-vh2hr.1.35, major 1). A readiness promise that never resolves simply
  // means this window never reaches its backend, and nothing is due.
  if (deps.ready) {
    void deps.ready.then(() => {
      if (stopped) return
      armed = true
      runDue()
    })
  }
  const unsubscribe = wake.subscribe(runDue)
  const handle = timers.setInterval(runDue, periodMs)

  return () => {
    if (stopped) return
    stopped = true
    unsubscribe()
    timers.clearInterval(handle)
  }
}

/** The connection surface this needs: the dispatcher's own state, named
 *  structurally so a test needs no socket. */
export interface ConnectionSurface {
  readonly connectionState: ConnectionState
  onConnectionStateChange: (handler: (state: ConnectionState) => void) => () => void
}

/** A promise that resolves the FIRST time the window is online — the moment
 *  its control plane can answer, which is what a check needs before it reads
 *  `update.channel` (review of nocx-vh2hr.1.35, major 1). Already online
 *  answers at once, and the subscription is dropped either way, so nothing
 *  stays registered for the life of the window. */
export function connectedOnce(connection: ConnectionSurface): Promise<void> {
  if (connection.connectionState.kind === 'online') return Promise.resolve()
  return new Promise((resolve) => {
    const off = connection.onConnectionStateChange((state) => {
      if (state.kind !== 'online') return
      off()
      resolve()
    })
  })
}
