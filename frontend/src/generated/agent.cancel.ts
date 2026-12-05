/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/agent.cancel.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Result of the agent.cancel JSON-RPC method (nocx-uvac6.2): the backend closes a live agent run after a person's stop request. Before terminalization it withdraws only the waits registered to that exact run; it sends no signal to the commands those waits were waiting on, so a command the assistant started may keep running after this answer, and a user-started or summoned host command is never touched. The cancelled flag is true only when this request closed a non-terminal run; an already-terminal or unknown run is answered with an error. The terminal state is persisted before this result is answered, and the run's already-recorded prose remains in the ledger. The optional presentation fields mirror agent.runState so this reserved response can close the renderer even when that notification is dropped.
 */
export interface AgentCancel {
  /**
   * The backend-minted run id that was stopped.
   */
  runId: number
  /**
   * The run state after the stop. A successful cancellation is the cancelled terminal state.
   */
  state: 'cancelled'
  /**
   * True because this request stopped the live run.
   */
  cancelled: true
  /**
   * Additional terminal presentation detail, present only when a wait registered to the run ended without confirming that its command stopped (for example, the host has no local process group to signal). A user-started host command is outside agent.cancel and never produces this field.
   */
  error?: string
  /**
   * The authoritative whole-run count of streamed chunks refused by the wire. Present only when non-zero so the reserved response preserves the same visible gap marker as agent.runState.
   */
  droppedDeltas?: number
  /**
   * The person's messages the cancelled turn's agent had queued for steering and dropped: nobody used them, so they are asked as this conversation's next questions (ADR-4khgzeyp decision 3). Present only when at least one was dropped; a message the agent had already delivered is never listed.
   *
   * @minItems 1
   */
  droppedSteers?: [string, ...string[]]
  /**
   * Human-readable sentences naming lease bounds that could not be armed because shell integration was unavailable. Present only when at least one bound did not apply; never null or empty.
   *
   * @minItems 1
   */
  unarmedBounds?: [string, ...string[]]
}
