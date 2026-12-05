/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/agent.runRequest.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Params of the agent.runRequest notification (nocx-tjppv, design §4.1): the server asks the renderer to run a command through the same submit path a person uses. The backend never writes to the PTY (design §2.1) — the renderer submits through its ordinary orchestration (block, ledger entry, attempt, output artifact), waits for the completion, and answers agent.runResolved. requestId is the broker-minted correlation id the renderer echoes back in agent.runResolved; sessionId is the lane the command runs in — already narrowed by the run's grant before the request was sent; command is exactly what a person would type. origin names the exact Ask action that requested the command (ALX-2838): the renderer seats the command's block in that step's place once the authenticated lifecycle proves the start, and never by position or by the first block that opens.
 */
export interface AgentRunRequest {
  /**
   * The broker-minted request id; echoed back in the resolution.
   */
  requestId: string
  /**
   * The session (the lane) the command runs in, inside the run's grant.
   */
  sessionId: string
  /**
   * The command to submit, exactly as a person would type it.
   */
  command: string
  /**
   * The Ask action this command belongs to, or explicit null for a request that is genuinely not bound to any Ask action. The three ids come from the kernel's recorded attempt — never from model arguments, a model call id or the last call the renderer saw. runId is the run agent.ask minted; turnEntryId is the turn the call is an element of (agent.runToolCall's entryId); actionEntryId is the ledger action entry that same announcement named. The broker still mints requestId, and this field never replaces it: requestId addresses the request, origin addresses the STEP the renderer may seat the command's block in. A missing or contradictory bound identity is refused by the server before the request reaches the broker, so a bound Ask never arrives with null.
   */
  origin: {
    /**
     * The backend-minted run id (agent.ask result's runId).
     */
    runId: number
    /**
     * The TURN the call belongs to — agent.runToolCall's entryId, the same routing key agent.runDelta carries.
     */
    turnEntryId: string
    /**
     * The ledger action entry the announcement named in agent.runToolCall's actionEntryId.
     */
    actionEntryId: string
  } | null
}
