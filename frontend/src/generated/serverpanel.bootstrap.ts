/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/serverpanel.bootstrap.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The serverpanel.bootstrap JSON-RPC result is what the renderer frames the server panel from (ALX-3108). The page is served by a loopback origin of its own, under the policy the isolation spike measured (spike/iframe-isolation/RESULTS.md): `frame-ancestors wails://localhost`, `no-store`, and a sandbox token list that keeps the page's own storage and script while refusing it the parent. The launcher returns a URL only after the authenticated panel handshake. A URL is good for exactly ONE page load; a reload asks for a new bootstrap. Exactly one of `url` and `reason` is present: `reason` and no `url` when the panel cannot show anything — an empty panel reads as "there are no services", which is a different and wrong answer.
 */
export type ServerpanelBootstrap = {
  /**
   * The nonce'd loopback URL to frame, `http://127.0.0.1:<port>/<nonce>/`. Present unless `reason` is. The nonce is 32 random bytes, it is consumed by the first page load, and it authorises the panel's RPC for its session and no longer.
   */
  url?: string
  /**
   * The `sandbox` attribute the frame element carries: `allow-scripts allow-same-origin allow-forms`. Sent rather than spelled by the renderer because it is a measured decision — without `allow-same-origin` the page's own storage and fetches are refused, and on WKWebView its script never runs at all; with no sandbox at all the dev-server shape lets the frame navigate the top window away.
   */
  sandbox: string
  /**
   * Why the panel has nothing to show, as one of the reasons the panel package declares ("helper required", "tool missing"). `davish not installed` means this machine has no launchable component and the panel may offer the download; `davish failed verification` means one is installed and its bytes no longer match the signed manifest, so the answer is a fresh download rather than an install. `davish incompatible` means the executable spoke a different bridge protocol, so its URL is withheld. `davish outdated` means the installed copy verified but is older than the component behaviour this build needs, so it is not launched and the panel offers the same signed download that replaces it. Present exactly when `url` is absent.
   */
  reason?:
    | 'davish not installed'
    | 'davish failed verification'
    | 'davish outdated'
    | 'davish incompatible'
    | 'helper required'
    | 'tool missing'
} & {
  [k: string]: unknown
}
