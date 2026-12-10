/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/serverpanel.installProgress.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The serverpanel.installProgress JSON-RPC notification: how far one component install has got. It carries the `installId` of the serverpanel.install request that started it, and that is the whole of its routing: one install runs at a time per process (update.ErrInstallInProgress), but two tabs of the same window share one socket, so a subscription that matched only the socket would draw another tab's download — and, after a cancel and an immediate retry, a frame left over from the cancelled attempt would repaint the one that replaced it. A subscriber whose own id does not match ignores the frame; that is the ordinary case, not an error. It is an INDICATOR and never a ledger — frames may be dropped or coalesced, consecutive ones may skip arbitrarily far ahead, and a receiver must treat `done` as the current value, never as an increment. In-flight state comes from serverpanel.install's own result; the notification only says where the install already is. The bytes are the verified cache's size, never a path: nothing here names a file, a URL or an error.
 */
export interface ServerpanelInstallProgress {
  /**
   * Which request advanced — the `installId` the renderer sent with serverpanel.install, a UUIDv7 minted per attempt. A subscriber with a different id has nothing to draw and ignores the frame; a second tab on the same socket is exactly that case. It names a request, never the install: the retry after a cancel carries a new one.
   */
  installId: string
  /**
   * What the install is doing, in internal/update's own two phases. `downloading` moves counted bytes; `verifying` is the signature, compatibility and SHA-256 read over the bytes that already arrived and counts nothing. The renderer words each one — `Downloading…`, `Verifying signature and SHA-256…` — rather than printing the wire's token.
   */
  phase: 'downloading' | 'verifying'
  /**
   * How many bytes of the artifact have arrived, or the artifact's whole size during `verifying`. It starts at zero — the size is named before the first byte moves — and can sit still for as long as one network read takes.
   */
  done: number
  /**
   * The artifact's declared size, repeated on every frame on purpose: a panel that missed every earlier notification can still draw a complete bar from the one frame it did receive. It is the size the signed manifest declared, never a running guess.
   */
  total: number
}
