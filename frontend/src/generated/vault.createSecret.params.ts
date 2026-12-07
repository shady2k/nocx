/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/vault.createSecret.params.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Params for vault.createSecret.
 */
export type VaultCreateSecretParams = {
  [k: string]: unknown
} & {
  /**
   * Display name for the secret; braces and control characters are not allowed.
   */
  name: string
  kind:
    | 'password'
    | 'sudo-password'
    | 'key-passphrase'
    | 'private-key'
    | 'public-key'
    | 'otp-seed'
    | 'api-token'
  /**
   * Secret material to store; never log or echo it.
   */
  value?: string
  path?: string
  resolve?: boolean
  sudoBinding?: {
    host: string
    port: number
    account: string
  }
}
