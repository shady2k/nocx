/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/agent.toolSummary.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * The recorded account of one TOOL step, in the shape a row shows before anybody opens it (ALX-2838). ONE schema for both readers on purpose: a live turn gets it in agent.runToolCall's `settled` phase the moment the attempt closes, and a restored turn gets the same object in ledger.get's `caused[].summary` — because a second derivation is a second answer, and the whole point of this step is that a step says the same thing before and after a restart. Everything here is READ from the record rather than remembered by the process that ran the call: the outcome is the ACTION entry's own status, the interval is the attempt's own recorded start and end, and the preview is a bounded prefix of the body the durable path already masked and kept. The full result is NOT here and never becomes here: it stays behind the existing artifact read a person makes by opening the step, and a row that showed it would be a second egress path with neither the mask nor the retention rule in front of it.
 */
export interface AgentToolSummary {
  /**
   * How the step ended, from the ACTION entry's recorded status and nothing else. It is independent of the preview, of the returned text, of the turn's own outcome and of a command's exit status: a call that succeeded and left no readable body is a success with nothing to show, and a body that cannot be read is not a failed call. `unknown` is also what an unsettled record answers — a row must never spin for ever on a record nobody closed, and an unsettled record is not evidence that the call is still running.
   */
  outcome: 'success' | 'failure' | 'interrupted' | 'unknown'
  /**
   * The recorded start of the attempt that produced the outcome, in Unix milliseconds. Null when the store has none: an absent instant and an instant of zero are different facts, and a client-side clock or the entry's submission time would be a second answer to a question the record already answers.
   */
  startedAt: number | null
  /**
   * The recorded interval of that same attempt, in milliseconds. Null when either end is missing or the interval is not valid. A real zero survives: it says the attempt took no measurable time, which is not the same sentence as an interval nobody recorded. Never a client timer and never `submittedAt`.
   */
  durationMs: number | null
  /**
   * A one-line prefix of the step's retained, masked result, at most 96 Unicode code points (the width the block-subject cap uses; the renderer may cut further to fit). Empty string when there is nothing to show — an empty result, a capture that was refused or failed, an evicted body, retention off, a sensitive entry or a critical environment — and the renderer says so in its own sentence rather than this field inventing one. It is derived only from the attempt's retained `text/plain` body, after the same masking that stored it, and it is cut AFTER masking so a secret crossing the cut cannot survive it.
   */
  preview: string
  /**
   * The retained artifact's own incompleteness marker, from the ledger's closed set: `cap` (a bound dropped the middle), `gap` (a range was lost), `suppressed` (capture was refused by policy). Null when the body is whole OR when there is no body at all. It survives eviction, because retention cannot make an already-incomplete body whole. A missing marker proves nothing — the row's display ellipsis is not this fact.
   */
  truncated: 'cap' | 'gap' | 'suppressed' | null
}
