// The disposable projections (ADR-0024 §5–§7, bead nocx-u7uh.7): the
// command ledger, history persistence and the block model consume the
// kernel — the published-fact state machine in lifecycle/state.ts — and
// hold no lifecycle state of their own. This module is the one observer:
// it subscribes to kernel changes and drives the projections from the
// kernel's current state. The byte stream reaches none of them; the eslint
// Rule 9 boundary keeps the parsing surface out of this directory.
//
// The attempt is the authority everywhere. The ledger binds its pending
// app-owned record to the published attempt and completes it only from the
// attempt (exit status exactly once; an abandoned attempt is `unknown` and
// never successful). History persistence is invoked only for a COMPLETED
// attempt and only when an app-owned record exists — a shell-originated
// attempt opens no record, so its command text, which may carry a literal
// password, persists nowhere (the command-text decision this bead owns:
// authenticated origin makes the completion trustworthy, never the line).
// The block model opens on an attempt and freezes on its completion — the
// VISUAL freeze may wait for the render fence (u7uh.8), but this module
// never does: logical completion (ledger, history) lands on the event alone.
// The DOM half is a port (BlockProjectionPort): the composition root
// (terminal-content) implements it over the scrollback controller; this
// module never touches the DOM, which is what makes it testable without a
// renderer and keeps stream parsing out of the authority path.

import { CommandLedger } from '../command-ledger'
import type { CommandRecord } from '../command-ledger'
import type { ExecutionAttempt, LifecycleKernel } from './state'

/** The block-model half of the projection, implemented by the composition
 *  root over the scrollback controller. Each operation is attempt-keyed:
 *  the DOM freeze only ever acts on the block bound to the attempt. */
export interface BlockProjectionPort {
  /** Bind the running block (opened at the app-owned submit) to the
   *  published attempt. */
  bindBlock(attempt: ExecutionAttempt): void
  /** Open a running block for a shell-originated attempt — no pending app
   *  record exists, so the block is the structure the attempt earns
   *  (ADR-0024 §5), and nothing of it persists. */
  openBlock(attempt: ExecutionAttempt): void
  /** Freeze the bound block with the attempt's authenticated exit status.
   *  The port defers the VISUAL freeze until the backend's block.closed
   *  (nocx-2v80t.3.27); the projection never waits for that — the ledger
   *  and history land on this event alone. */
  freezeBlock(attempt: ExecutionAttempt): void
  /** Freeze the bound block as abandoned — the attempt went `unknown`.
   *  `sessionGone` when the pane itself let the session go (reset): nothing
   *  will send block.closed for it to this pane any more. */
  abandonBlock(attempt: ExecutionAttempt, sessionGone?: boolean): void
  /** The session is gone: close every block still waiting for a
   *  block.closed that can no longer reach this pane (nocx-2v80t.3.30). */
  settleWithoutBackend(): void
  /** Freeze the running block that never bound to an attempt at all: it was
   *  opened at the app-owned submit and the domain it was submitted under
   *  has ended, so nothing can ever complete it. */
  abandonPending(): void
  /** Freeze the running block as ENTERED: a child domain took the lane, so
   *  the command that opened it — the `ssh` line — has done its local job
   *  and the running slot belongs to the far host's blocks now. No exit
   *  status: the process is still alive and reports its own at the local D
   *  (nocx-95kt). */
  enterBlock(): void
  /** The pane's editor is ready again while this attempt stays OPEN: the
   *  kernel refuses to settle an attempt nobody reported the outcome of, so
   *  the block must stop presenting as running WITHOUT claiming one
   *  (ALX-2804). The record keeps its `running` status — the attempt is
   *  still the authority for how it ends — while the header drops the
   *  spinner, the in-progress word and the signal controls, which answer
   *  only for the block that owns the running slot. */
  parkBlock(attempt: ExecutionAttempt): void
  /** The attempt's `running` fact arrived again after its editor had already
   *  come back — the delayed start the kernel kept the open attempt for. The
   *  SAME block returns to its running dress; nothing opens a second one. */
  unparkBlock(attempt: ExecutionAttempt): void
}

/** Notifies the transport that an app-owned attempt reached its authenticated
 * running boundary. The callback is invoked once per attempt, after the local
 * record is bound and never from stream parsing. */
export type AttemptBindPort = (record: CommandRecord, attempt: ExecutionAttempt) => void

/** One command whose authenticated fact reached the projections and found no
 *  ledger record to carry it (nocx-2vb9y).
 *
 *  This is NOT the shell-originated case, which is a design outcome and stays
 *  silent: a line typed at the native prompt opens no record on purpose, and
 *  reporting every one of them would bury the signal in the ordinary. It is
 *  the case where the attempt itself claims app authority — the backend
 *  echoed a submit token, or named the origin `app` — and nothing matched.
 *
 *  It exists because the loss is otherwise invisible from BOTH ends. The
 *  block still freezes with its exit status, so the terminal says the command
 *  finished; and the backend lifecycle writer could not bind the app-owned
 *  record, so there is no durable row or receipt to show. Two occurrences of
 *  exactly that were diagnosed by reading rather than by evidence, and still
 *  did not settle which route they took — hence `at`, which says how far the
 *  command got. */
export interface UnattributedCommand {
  /** `bind` — the running fact found no record. `complete` — the completion
   *  did, which is the one that loses a finished command. Both can fire for
   *  one attempt, and that pair is itself the diagnosis: the record was
   *  missing from the start rather than consumed in between.
   *
   *  `abandon` is the other door, and it is why this reports a record rather
   *  than only an attempt. A submitted command whose domain ended is
   *  abandoned unread — it persists nothing, by design — and that is also
   *  how the record a LATER completion needed can already be gone. Without
   *  it, the loss that goes through this door reports nothing at all: the
   *  completion that follows carries no app authority (the shell's own
   *  start has no token), so the two branches above stay silent. */
  readonly at: 'bind' | 'complete' | 'abandon'
  /** Empty for `abandon`: nothing was attempting it. */
  readonly attemptId: string
  /** The backend echoed the token a submit minted, so an app submit really
   *  happened and the record that carried it is gone. */
  readonly hadSubmitId: boolean
  readonly origin: 'app' | 'shell' | 'unknown'
  readonly exitCode: number | null
  /** Records the ledger still holds as running. Zero says the record was
   *  never opened or is already closed; more than zero says one is pending
   *  and this attempt could not claim it. */
  readonly runningRecords: number
}

/** Reports an UnattributedCommand. Optional: the projections are usable
 *  without it, and a test that does not pass one asserts nothing about it. */
export type UnattributedPort = (report: UnattributedCommand) => void

/** One observer that drives the ledger, history and block projections from
 *  the kernel. It holds no lifecycle state: the per-attempt `_bound` and
 *  `_done` sets are idempotency bookkeeping, not a second model — each
 *  published fact still changes exactly the kernel, and the projections
 *  re-read it on every change. */
export class LifecycleProjections {
  /** Attempt ids the projections already bound a record/block to. */
  private readonly _bound = new Set<string>()
  /** Attempt ids already terminal-processed (completed or abandoned) —
   *  an attempt's exit status is applied exactly once. */
  private readonly _done = new Set<string>()
  /** Attempt ids whose block this projection PARKED: the pane's editor came
   *  back while the attempt stayed open, so the block stopped presenting as
   *  running (ALX-2804). Bookkeeping of what was told to the port, like
   *  `_bound` — the parked state itself belongs to the block, and the fact
   *  that produced it to the kernel. */
  private readonly _parked = new Set<string>()
  /** The kernel's ended-domain count as of the last pump. A change means a
   *  domain ended since — the moment an unbound submit became unfinishable. */
  private _endedSeen = 0
  /** The lane's domain-stack depth as of the last pump. A GROWTH is an
   *  environment entry — a child took the lane — which is the moment the
   *  command that opened it stops being the pane's running block. */
  private _depthSeen = 0
  private _unsub: (() => void) | null = null

  constructor(
    private readonly kernel: LifecycleKernel,
    private readonly ledger: CommandLedger,
    private readonly blocks: BlockProjectionPort,
    private readonly bindAttempt?: AttemptBindPort,
    private readonly unattributed?: UnattributedPort,
  ) {}

  /** Report a command the ledger could not carry — see UnattributedCommand.
   *  An attempt with neither a submit token nor an `app` origin is the
   *  shell-originated case and is deliberately not reported. */
  private reportUnattributed(at: 'bind' | 'complete', attempt: ExecutionAttempt): void {
    const token = attempt.submitId
    const hadSubmitId = typeof token === 'string' && token !== ''
    if (!hadSubmitId && attempt.origin !== 'app') return
    this.unattributed?.({
      at,
      attemptId: attempt.id,
      hadSubmitId,
      origin: attempt.origin ?? 'unknown',
      exitCode: attempt.exitCode ?? null,
      runningRecords: this.ledger.records().filter((r) => r.status === 'running').length,
    })
  }

  /** Subscribe to kernel changes and drive the projections once with the
   *  current state (a no-op until the first fact). */
  attach(): void {
    if (this._unsub !== null) return
    this._unsub = this.kernel.onChange(() => this.pump())
    this.pump()
  }

  detach(): void {
    this._unsub?.()
    this._unsub = null
  }

  /** Finalize app-owned work before the kernel forgets the old session. */
  reset(): void {
    for (const id of this._bound) {
      if (this._done.has(id)) continue
      const attempt = this.kernel.attempt(id)
      if (attempt === undefined || attempt.state !== 'open') continue
      const abandoned: ExecutionAttempt = { ...attempt, state: 'unknown' }
      this._done.add(id)
      this.ledger.complete(abandoned)
      this.blocks.abandonBlock(abandoned, true)
    }
    if (this.ledger.abandonPending() !== null) this.blocks.abandonPending()
    this.blocks.settleWithoutBackend()
    this._bound.clear()
    this._done.clear()
    this._parked.clear()
    this._endedSeen = 0
    this._depthSeen = 0
  }

  /** Reconcile the projections with the kernel's current state. The ONLY
   *  input is kernel state; a stream event can never reach this method. */
  pump(): void {
    const state = this.kernel.state
    // Close out every bound attempt the kernel concluded while some OTHER
    // domain held the lane. Two paths reach it: a lane that fell to Lost
    // abandoned all of them (decision 8), and a nested domain that closed
    // abandoned its own — the shell that would have sent `exit`'s
    // completion is the one `exit` destroyed, so the kernel unknowns the
    // attempt as the domain closes and the lane moves straight on to the
    // parent (nocx-mlyu). Reading only the lane's current attempt left that
    // block with a running dot that could never stop.
    this.reconcileBound(state.kind === 'running' ? state.attempt.id : null)
    // A domain ended. Anything submitted under it that never reached an
    // attempt can be completed by nobody: measured against a real sshd, the
    // far shell's start frame for `exit` never leaves — the command destroys
    // the shell that would have sent it — so the block opened at the submit
    // has no attempt to go unknown with, and used to climb forever
    // (nocx-mlyu). A suspension is not an ending and touches none of this:
    // the parent's own block outlives the whole nested session.
    if (this.kernel.endedDomains !== this._endedSeen) {
      this._endedSeen = this.kernel.endedDomains
      if (this.ledger.abandonPending() !== null) {
        // A command the person submitted, ended by the domain rather than by
        // an outcome: it persists nothing, which is correct, and it is also
        // the moment a record a later completion would have needed stops
        // existing. Reported for that second reason (nocx-2vb9y).
        this.unattributed?.({
          at: 'abandon',
          attemptId: '',
          hadSubmitId: false,
          origin: 'app',
          exitCode: null,
          runningRecords: this.ledger.records().filter((r) => r.status === 'running').length,
        })
        this.blocks.abandonPending()
      }
    }
    // A child domain took the lane: the remote session has begun, so the
    // local `ssh` block ends HERE rather than waiting for a completion that
    // will not come until the far session is over (nocx-95kt, nocx-z5k9).
    // Suspension alone is deliberately not enough — the stack does not grow
    // until the child is live, so a handshake that fails freezes nothing.
    // Only growth counts: a parent reclaiming the lane shrinks the stack and
    // must not freeze anything a second time.
    // Depth 1 is the FIRST domain of the lane integrating, which is not an
    // entry into anything — there is no command below it that opened it.
    const depth = this.kernel.domainStack.length
    if (depth >= 2 && depth > this._depthSeen) this.blocks.enterBlock()
    this._depthSeen = depth
    // A READY EDITOR OVER AN OPEN ATTEMPT IS NOT A RUNNING COMMAND
    // (ALX-2804). The kernel keeps that attempt open on purpose, so a
    // delayed authenticated start can still attach to it
    // (`pendingAttemptId`), and the pane has already taken the editor back —
    // so the block it is bound to must stop claiming to run, without an
    // outcome nobody reported. Idempotent on the block's side, so every
    // later pump in this state parks nothing twice.
    if (state.kind === 'prompt_ready' && state.pendingAttemptId !== null) {
      const pending = this.kernel.attempt(state.pendingAttemptId)
      if (pending !== undefined && this._bound.has(pending.id) && !this._parked.has(pending.id)) {
        this._parked.add(pending.id)
        this.blocks.parkBlock(pending)
      }
    }
    if (state.kind !== 'running') return
    const attempt = state.attempt
    if (attempt.state === 'open') {
      if (this._bound.has(attempt.id)) {
        // The delayed start of an attempt whose editor had already come back:
        // the SAME block puts its running dress on again (ALX-2804).
        if (this._parked.delete(attempt.id)) this.blocks.unparkBlock(attempt)
        return
      }
      this._bound.add(attempt.id)
      const rec = this.ledger.bindAttempt(attempt)
      if (rec === null) {
        // Shell-originated: the attempt's line is the shell's own, which
        // may carry a literal password — no ledger record, no history.
        this.reportUnattributed('bind', attempt)
        this.blocks.openBlock(attempt)
      } else {
        this.bindAttempt?.(rec, attempt)
        this.blocks.bindBlock(attempt)
      }
      return
    }

    // Terminal: completed or unknown. Process exactly once. A parked block is
    // settled by this, so it must never be unparked afterwards (ALX-2804).
    if (this._done.has(attempt.id)) return
    this._done.add(attempt.id)
    this._parked.delete(attempt.id)

    const rec = this.ledger.complete(attempt)
    if (attempt.state === 'completed') {
      if (rec === null) this.reportUnattributed('complete', attempt)
      this.blocks.freezeBlock(attempt)
    } else {
      this.blocks.abandonBlock(attempt)
    }
  }
  /** Abandon every bound attempt the kernel has already concluded as
   *  `unknown` — a lane that fell to Lost, or a domain that closed under
   *  the attempt. `current` is skipped: pump() processes the lane's own
   *  attempt in order below, so each attempt reaches the ledger and the
   *  block exactly once, in the order the kernel produced it. */
  private reconcileBound(current: string | null): void {
    for (const id of this._bound) {
      if (id === current || this._done.has(id)) continue
      const attempt = this.kernel.attempt(id)
      if (attempt === undefined || attempt.state !== 'unknown') continue
      this._done.add(id)
      this._parked.delete(id)
      this.ledger.complete(attempt)
      this.blocks.abandonBlock(attempt)
    }
  }
}
