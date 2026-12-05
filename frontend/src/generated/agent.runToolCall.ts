/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/agent.runToolCall.schema.json
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */

/**
 * Params of the agent.runToolCall server-to-client notification (nocx-shxv0, ALX-2838), a CLOSED union of the two phases one TOOL step has. `started` is the announcement: the assistant is about to DO something, announced where it happens — a child of the turn, at the seat the turn had reached, never a top-level block of its own and never an inference from a stray blob in the answer text. Sent once per execution, immediately before the tool runs: a call that was refused, malformed or escalated has not happened, and an escalated one already has a surface of its own (agent.approvalRequested). `settled` is the same step's closing frame, sent at most ONCE, after the assistant recorded the attempt's final outcome in the ask's own stream — never at a harness finish, never for a temporary attempt settlement while an approval is pending, and never for a terminal runState. It carries only the identity the announcement carried plus the RECORDED account of the attempt, so the row a person is already reading updates in place (keyed by runId + entryId + actionEntryId), keeps its seat and never reappears at the end of the turn. runId AND entryId are both here for the same reason they are on agent.runDelta — the renderer routes by entryId while two overlapping asks stream concurrently. There is no seq: unlike a delta this is not persisted and not replayed, so arrival order over the one socket is its only order. The tool's full RESULT is deliberately absent: it has an owner already — the action entry's own body (nocx-hp8p2.13), masked by the durable path's masker and kept only if retention, sensitivity and criticality allow — and the renderer reads it back through actionEntryId when a person opens the call. What `settled` carries instead is a BOUNDED PREFIX of that same retained body, already masked before it was cut, so a row can say something useful without opening anything and without a second egress path: the body the model saw is screened for the provider, and this preview is screened for the record. The ARGUMENTS ride the announcement because the derived resource is the readable half only while it DIFFERS between calls — the defect ADR-0040 was written against, where one turn drew four announcements of one pane.
 */
export type AgentRunToolCall = AgentRunToolCallStarted | AgentRunToolCallSettled

/**
 * The announcement, unchanged from its first version except for the required `phase` discriminator.
 */
export interface AgentRunToolCallStarted {
  /**
   * The discriminator. `started` announces a call that is about to run; `settled` closes one that has.
   */
  phase: 'started'
  /**
   * The backend-minted run id the call belongs to.
   */
  runId: number
  /**
   * The TURN the call is an element of — agent.ask result's entryId, the same routing key agent.runDelta carries. Not the ledger entry the attempt was recorded under; that is actionEntryId.
   */
  entryId: string
  /**
   * The model's own id for this call. The renderer keys on it, so a call announced twice — an approved egress resume passes the same call through the pipeline again — renders once.
   */
  callId: string
  /**
   * The declared tool name the model called, e.g. 'files.read'.
   */
  tool: string
  /**
   * What the model asked for, as the tool's own schema validated it — the object the call really ran on, never the raw string. This is what tells two calls of one tool apart, and the renderer names the call from it: `blocks.read sessionId=… blockId=3` and `blocks.read sessionId=… blockId=4` are one tool, one resource and two different acts. Open by construction (`additionalProperties: true`): the shape is the TOOL's, declared in internal/agenttools and different for every one of them, so a contract that closed it here would be a second copy of every tool schema in the repo. Always present, and `{}` for a tool that takes no arguments — absent and empty are the same sentence about a call, and a reader should not have to tell them apart. Whether an argument may be SHOWN is not this field's question: the gate already refused, escalated or permitted the call before it is announced, and what is announced is what ran.
   */
  args: {
    [k: string]: unknown
  }
  /**
   * The effect class the policy gate decided on — the ledger's vocabulary. Sent by the backend because the renderer must never derive an effect from a tool name (ADR-0028 decision 4).
   */
  effect:
    | 'observe'
    | 'mutate-reversible'
    | 'mutate-destructive'
    | 'privilege-change'
    | 'disclose'
    | 'cross-boundary'
    | 'delegate'
  /**
   * Whether this call's work becomes a TOP-LEVEL BLOCK of its own (nocx-9sqii) — true for `run` alone, which submits a command through the same orchestration a person's line takes. It decides WHAT the call is drawn as: a call that opens a block IS that block, standing in its own seat among the turn's children, and no announcement is drawn beside it — a second child restating the command, the output and the exit status the block already owns is the empty half of two positions one command used to occupy. A call that opens none is drawn as a child of its own, named by its tool and its arguments, which is then the only thing that says it occurred. Sent by the backend for the reason the effect is (ADR-0028 decision 4): it is a fact of the tool table (internal/agenttools Declaration.OpensBlock), and a renderer holding its own list of which tools open blocks would be a second copy of that table, disagreeing the day a tool is added. It also decides whether a `settled` frame can ever follow: the block is that call's account, so no TOOL row exists to close.
   */
  opensBlock: boolean
  /**
   * The LEDGER action entry the attempt was recorded under (design §6.4). The thread joining question, run, attempt and answer — the handle a later 'show me what it returned' reaches through, and the key the `settled` frame closes this row with.
   */
  actionEntryId: string
  /**
   * What the call named, or null when the tool names no resource in its parameters at all (git.status's repository IS the grant's path scope). The ONE derivation, shared with the policy's scope check and the approval ask.
   */
  resource?: {
    /**
     * The resource kind, from the ledger's closed set.
     */
    kind:
      'path' | 'session' | 'environment' | 'credential' | 'destination' | 'content' | 'workspace'
    /**
     * The resource's id.
     */
    id: string
  } | null
}
/**
 * The closing frame of one TOOL step: the identity the announcement carried, plus what the step's OWN RECORD says. Nothing about the outcome is remembered by the process that ran the call — the ledger is asked, and a restored turn asks it in the same words (ledger.get's caused[].summary), so a step cannot say one thing live and another after a restart.
 */
export interface AgentRunToolCallSettled {
  /**
   * The discriminator. See the `started` branch.
   */
  phase: 'settled'
  /**
   * The run id the announcement carried — the same routing key, so two overlapping turns cannot close each other's rows.
   */
  runId: number
  /**
   * The TURN the announcement carried.
   */
  entryId: string
  /**
   * The action entry the announcement carried. Together with runId and entryId it names exactly one row, which is why the renderer updates that row rather than adding one: a lost announcement is a GAP, never permission to append a late row at the end of the turn.
   */
  actionEntryId: string
  summary: AgentToolSummary
}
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
