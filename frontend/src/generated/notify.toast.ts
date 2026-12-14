/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/notify.toast.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Params of the notify.toast server-to-client notification: one transient in-window message the renderer presents with the kit's existing toast (frontend/src/ui/toast.tsx). It is the wire half of the toast SINK (ADR-0047, plan D2) — a toast is not a special case the pipeline routes around but a sink like any other, reached through a port the transport satisfies, so the router stays the only holder of 'where'. Title and body are untrusted presentation data written by whatever the user ran (ADR-0047 Section 2.3): they are rendered as text and never spliced into any other syntax. Level is stamped by nocx, never by the program — a program cannot forge danger — and its four values are the toast kit's own levels, so the renderer maps them without inventing a fifth. Denial is present only on a refusal nocx itself decided, and it is a CODE rather than the sentence in body: the renderer draws title and body from the catalogue by that code, falling back to a translated generic sentence for a code it does not know, because free-form English prose minted by the backend can never be reached by a catalogue (nocx-e6kmg.48, the mechanism nocx-0mvpy.10 established for the approval prompt).
 */
export interface NotifyToast {
  /**
   * The notification's title. Empty for an OSC 9 request, which carries one field: the renderer then presents the body alone rather than inventing a title the terminal did not send. On a refusal carrying a denial, this is the English prose for the log: a renderer that knows the code states the title in its own words and never shows this.
   */
  title: string
  /**
   * The notification's body. May be empty. On a refusal carrying a denial this is the backend's English sentence, which a renderer with a catalogue replaces by the words its own language has for the code.
   */
  body: string
  /**
   * The severity nocx stamped, in the toast kit's own vocabulary.
   */
  level: 'info' | 'success' | 'warning' | 'danger'
  /**
   * The refusal this toast reports, as the two halves of one code: which decision refused the operation, and why. Absent on every toast a program asked for — an OSC 9 sequence carries no code and none is invented for it. A renderer that knows the reason states title and body from the catalogue; a renderer that meets a reason it does not know says so in a translated generic sentence rather than showing the prose.
   */
  denial?: {
    /**
     * 'refuse' for a policy answer, 'conflict' for an operation id that was already submitted.
     */
    decision: 'refuse' | 'conflict'
    /**
     * The stable name of the refusal's sentence, from internal/assistant's DenialCode, and the list is that package's closed set rather than a second copy of it. 'confirm': a standing rule of the policy requires confirmation and the operation was not approved. 'unmatched': no standing rule covers the operation at all, so the row's own answer asked and nobody approved it. 'prohibited': a policy row refuses this effect. 'scope': the effect is allowed, the resource it reaches is not. 'floor': an immutable bound no permit and no standing rule widens. 'duplicate': the operation id was submitted twice. 'unattributed': no policy decision was reached at all.
     */
    reason:
      'confirm' | 'unmatched' | 'prohibited' | 'scope' | 'floor' | 'duplicate' | 'unattributed'
  }
}
