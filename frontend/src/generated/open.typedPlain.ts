/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/open.typedPlain.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * An interactive typed SSH open that hands the original command back to its local shell.
 */
export interface OpenTypedPlain {
  code: -32015
  message: string
  data: {
    reason:
      | 'typed-option'
      | 'proxy-command'
      | 'proxy-jump-unresolvable'
      | 'certificate-file'
      | 'pkcs11-provider'
      | 'identity-agent'
      | 'sk-identity-file'
      | 'local-integration-required'
      | 'no-saved-profile'
      | 'ambiguous-profiles'
      | 'typed-config-unavailable'
  }
}
