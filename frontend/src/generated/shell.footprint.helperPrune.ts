/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/shell.footprint.helperPrune.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Outcome of explicit retirement of old remote helper generations for one installation directory.
 */
export interface ShellFootprintHelperPruneResult {
  removed: number
  busy: number
}
