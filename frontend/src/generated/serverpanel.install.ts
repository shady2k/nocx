/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/serverpanel.install.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The serverpanel.install JSON-RPC result is what the panel shows after it offered the component download. The install fetches the signed manifest of the panel's fork, checks the signature against the pinned component keyring, checks the compatibility identity and the declared SHA-256, and only then activates the copy by renaming a whole verified directory into the profile's cache (internal/update). `status` is the closed pair "installed" and "refused": a version is sent exactly when one was activated, and a reason exactly when none was. Every reason is a different next step for the person reading the panel: wait for the running install, try again on the network, or (in this build) nothing can be downloaded at all.
 */
export type ServerpanelInstall = {
  [k: string]: unknown
} & {
  /**
   * `installed` means a verified component is now active and the panel may bootstrap again; `refused` means nothing was activated and the cache is exactly as it was.
   */
  status: 'installed' | 'refused'
  /**
   * The activated component's version, taken from its signed manifest. Present exactly when `status` is `installed`.
   */
  version?: string
  /**
   * Why nothing was activated. `no delivery channel` is a build compiled without a component channel or keyring (ALX-3202): there is nowhere to download from. `install already running` is the idempotent answer to a second request while one install is in flight — wait for the first, do not start a second. `download unavailable` is a channel that could not be reached or did not serve what the manifest described. `component refused` is bytes that arrived and failed their signature or SHA-256 check: the answer is a fresh download, not a retry of the same bytes. `component incompatible` is a signed component whose declared protocol or version is incompatible with this build of nocx (for example, the channel still serves an older component).
   */
  reason?:
    | 'no delivery channel'
    | 'install already running'
    | 'download unavailable'
    | 'component refused'
    | 'component incompatible'
    | 'local installation failed'
    | 'cached component conflict'
    | 'component marker write failed'
}
