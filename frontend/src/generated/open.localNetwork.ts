/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/open.localNetwork.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * A direct SSH TCP dial on macOS 15 or later found the LAN host unreachable. The system permission state is unknown.
 */
export interface OpenLocalNetwork {
  code: -32016
  message: string
  data: {
    reason: 'local-network-unreachable'
  }
}
