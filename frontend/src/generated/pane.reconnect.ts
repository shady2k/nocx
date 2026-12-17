/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/pane.reconnect.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Acknowledges ordinary reconnect registration, or completion of a soft reattach or an explicit system SSH open. The new pane binding is delivered by pane.opened.
 */
export interface PaneReconnect {
  paneId: string
  registered: true
}
