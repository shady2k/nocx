/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/session.sudoPasswordRequested.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

export interface SessionSudoPasswordRequested {
  requestId: string
  /**
   * Terminal attempt IDs identify a running block. A server-issued panel- prefix routes the same password card to the window prompt.
   */
  attemptId: string
  host: string
  account?: string
  command: string
  sessionId: string
  /**
   * Present only when a stored sudo password may be released for this exact challenge. Its account is the stored row's binding, shown as the expectation the person confirms.
   */
  savedPassword?: {
    account: string
    host: string
    port: number
  }
}
