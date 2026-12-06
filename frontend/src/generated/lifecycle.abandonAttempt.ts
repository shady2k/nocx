/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/lifecycle.abandonAttempt.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The withdrawal settled the exact open attempt. False leaves lifecycle unchanged, including repeated, foreign, and already started attempts. Prompt readiness comes from lifecycle.changed.
 */
export interface LifecycleAbandonAttempt {
  abandoned: boolean
}
