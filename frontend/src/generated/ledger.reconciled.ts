/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/ledger.reconciled.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Notification that lifecycle replay settled carried-over commands in a pane. The renderer can refresh the pane's reconciliation notice from ledger.query.
 */
export interface LedgerReconciled {
  paneId: string
}
