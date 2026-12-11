/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/connections.passwordRequest.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Params of the connections.passwordRequest server-to-client notification. The backend asks the renderer for a credential a connection needs from a person, naming which connection and account it is asking about (nocx-s8jn — every password prompt must say which password it is asking for) and WHAT kind of answer it wants: a connection password, or the passphrase of a config-named encrypted private key that is being used for one attempt (ADR-zb1e12cx). The renderer turns this into the connection-password prompt or the key-passphrase prompt and answers via connections.passwordResolved. The same notification marks a withdrawn request as closed.
 */
export interface ConnectionsPasswordRequest {
  /**
   * Server-assigned opaque id that the connections.passwordResolved response echoes back.
   */
  requestId: string
  /**
   * True when the operation withdrew this request. Dismiss the matching prompt by requestId. An answer that races the withdrawal is acknowledged and discarded.
   */
  closed?: true
  /**
   * The saved profile's display name the prompt is asking for. Empty for a DIRECT-HOST open (nocx-1ebrs.44): the connect UI's unsaved entry names no saved connection, there is nothing for a remember to bind to, and the renderer shows no remember checkbox for an ask that carries no connection name.
   */
  connection: string
  /**
   * The account on the host the password belongs to. The same host with a different user is a different password.
   */
  user: string
  /**
   * The resolved host the password will authenticate against.
   */
  host: string
  /**
   * The resolved port the credential authenticates against; display data for the ask, like host. Absent on the old wire, which carried no port.
   */
  port?: number
  /**
   * Why the ask is being raised: no password is stored for the connection, the stored one was rejected, or the key the configuration names is encrypted and nobody stored its passphrase. A human-readable sentence, never a code.
   */
  reason: string
  /**
   * What the person is being asked for. `password` is the connection's password rung; `passphrase` is the passphrase of an encrypted private key the configuration names, asked once for the attempt that is using it and never stored (ADR-zb1e12cx).
   */
  kind: 'password' | 'passphrase'
  /**
   * For `passphrase`: the private key file the passphrase belongs to, as the coordinator named it to the helper. Empty for `password`, which belongs to an account rather than to a key.
   */
  key?: string
  /**
   * For `passphrase`: the SHA256 fingerprint of the key's public half (RFC 4716 / OpenSSH spelling), so two keys at one path are visibly different ask. Empty for `password`.
   */
  keyFingerprint?: string
}
